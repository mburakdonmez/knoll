import { randomBytes } from 'node:crypto'
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { WebSocket } from 'ws'
import type {
  Den,
  DenKind,
  Capacity,
  CreateDenRequest,
  DefaultResources,
  Engine,
  EngineAction,
  EngineActionRequest,
  ExecRequest,
  ExecResult,
  ImageActionRequest,
  ImageSource,
  Job,
  MetricsList,
  NodeEngine,
  NodeInfo,
  NodeUsageEntry,
  PrepareRequest,
  PrepareResponse,
  Resources,
  DenSecretsRequest,
  SecretRef,
  SecretUseRequest,
  SecretUseResult,
  UpdateMode,
  UpgradeRequest,
  UpgradeResponse,
} from '../src/api/types.ts'
import { HttpError, MockEngines } from './engines.ts'
import { portsApi } from './ports.ts'
import { MockImages, MockPrepare } from './images.ts'
import { MockJobs, type JobSpec } from './jobs.ts'
import { denUsage, metricsRoute, nodeUsage } from './metrics.ts'
import { FEATURE_SINCE } from '../src/lib/features.ts'
import { REMOTE_UPGRADE_MS, remoteProgress } from './updates.ts'
import { desktopFrame, FakeDesktop } from './rfb.ts'
import { MockRecordings, recordingsApi } from './recordings.ts'
import { cloneApi } from './clones.ts'

// Mock nodes and their Node API. A den created through a relay link
// carries the label knoll.link=<link id> and is visible only through that
// link (and on the node's local hub).

export const LINK_LABEL = 'knoll.link'

/**
 * Node API features of a current node: every key of FEATURE_SINCE (src/lib/features.ts), and the node
 * features that the UI does not gate on a version (NodeFeatureSince in internal/model/features.go).
 */
export const NODE_FEATURES = [...Object.keys(FEATURE_SINCE), 'human_input', 'motion', 'root_helper', 'typing'].sort()

type StaticInfo = Omit<NodeInfo, 'dens' | 'default_engine' | 'engines' | 'ready' | 'images'> & {
  /** Version text of the Docker engine of the machine. */
  engine: string
  /** Hints of the Docker engine. */
  hints?: string[]
}

export interface MockNode {
  info: StaticInfo
  online: boolean
  /** The node of this mock local hub. */
  local: boolean
  lastSeen: string
  /** CPUs, memory and free disk of the machine. */
  host: Capacity
  engines: MockEngines
  images: MockImages
  jobs: MockJobs
  prepare: MockPrepare
  /** image_update_mode and image_source of the node (the local node: the hub settings). */
  settings: { image_update_mode: UpdateMode; image_source: ImageSource }
  dens: Map<string, Den>
  files: Map<string, Map<string, Buffer>>
  desktops: Map<string, FakeDesktop>
  /** Desktop dens show the screenshot of a real desktop den (mock/assets/desktop.png), not the drawn one. */
  realDesktop?: boolean
  /** Node recordings and record folders. */
  recordings: MockRecordings
  /** The container of each den in the state error, by den id. No entry: exited. */
  failed: Map<string, 'running' | 'exited' | 'gone'>
}

const ADJ = ['quiet', 'brave', 'sunny', 'mossy', 'swift', 'amber']
const ANIMALS = ['rabbit', 'badger', 'otter', 'fox', 'mole', 'hare']
const NO_RUNTIME = 'No runtime on this node. Prepare it first.'
const ENGINE_IDS = ['docker', 'builtin'] as const

export function hex(n: number) {
  return randomBytes(n).toString('hex').slice(0, n)
}

export function iso(minutesAgo: number) {
  return new Date(Date.now() - minutesAgo * 60_000).toISOString()
}

const DEFAULT_HOST: Capacity = { cpus: 12, memory_mb: 15872, disk_free_mb: 412_000 }

/** Limits of a new den before the cap at the capacity (internal/runner/resources.go). */
const KIND_DEFAULTS: Record<DenKind, Resources> = {
  desktop: { cpus: 2, memory_mb: 4096 },
  shell: { cpus: 1, memory_mb: 2048 },
}

export function makeNode(
  info: StaticInfo,
  online: boolean,
  local: boolean,
  dockerRuntimes: string[] | null,
  host: Capacity = DEFAULT_HOST,
): MockNode {
  const engines = new MockEngines(info.os, dockerRuntimes, info.arch, host)
  const dens = new Map<string, Den>()
  const jobs = new MockJobs(info.id)
  const images = new MockImages(engines, jobs, (engine, kind) =>
    [...dens.values()].filter((b) => b.engine === engine && b.kind === kind).map((b) => b.name),
  )
  const n: MockNode = {
    info,
    online,
    local,
    lastSeen: online ? iso(0) : iso(60 * 26),
    host,
    engines,
    images,
    jobs,
    prepare: new MockPrepare(engines, images, jobs, (engine, action, pe) =>
      runtimeJob(n, engine, { action, resources: pe?.resources }),
    ),
    settings: { image_update_mode: 'ask', image_source: 'release' },
    dens,
    files: new Map(),
    desktops: new Map(),
    recordings: new MockRecordings(`${info.os === 'darwin' ? '/Users/me' : '/home/me'}/.knoll/recordings`, jobs),
    failed: new Map(),
  }
  engines.jobOf = (id) => jobs.find('runtime', id)?.id
  // A node with Docker ran dens before: its images are there.
  if (dockerRuntimes) images.seed('docker', ['desktop', 'shell'])
  engines.counts = (id) => {
    const on = [...dens.values()].filter((b) => b.engine === id)
    return { running: on.filter((b) => b.state === 'running').length, total: on.length }
  }
  engines.elsewhere = (id) => [...dens.values()].filter((b) => b.engine === id && b.engine_other).length
  engines.onHome = () => {
    for (const b of dens.values()) if (b.engine_other) Object.assign(b, { state: 'running', error: undefined, engine_other: undefined })
  }
  engines.onRemove = (engine) => {
    for (const [id, b] of dens) {
      if (b.engine !== engine) continue
      dens.delete(id)
      n.desktops.delete(id)
    }
  }
  return n
}

/** What an engine offers dens: the VM of the builtin engine (macOS), else the machine. */
function capacity(n: MockNode, engine: string): Capacity | undefined {
  if (!n.engines.ready(engine)) return undefined
  const vm = engine === 'builtin' ? n.engines.resources('builtin') : undefined
  return {
    cpus: vm?.cpus ?? n.host.cpus,
    memory_mb: vm?.memory_mb ?? n.host.memory_mb,
    disk_free_mb: n.host.disk_free_mb,
  }
}

function kindDefault(kind: DenKind, c: Capacity): Resources {
  const d = KIND_DEFAULTS[kind]
  return { cpus: Math.min(d.cpus!, c.cpus), memory_mb: Math.min(d.memory_mb!, c.memory_mb) }
}

function defaultResources(c: Capacity | undefined): DefaultResources | undefined {
  return c && { desktop: kindDefault('desktop', c), shell: kindDefault('shell', c) }
}

export function nodeInfo(n: MockNode, dens = [...n.dens.values()]): NodeInfo {
  const def = n.engines.defaultId
  const rows = n.engines.list()
  const engines: NodeEngine[] = rows.map((e) => {
    const ready = n.engines.ready(e.id)
    const c = capacity(n, e.id)
    const on = dens.filter((b) => b.engine === e.id)
    return {
      id: e.id,
      name: e.name,
      default: e.default,
      ready,
      // Like the server: "docker <server version> (<product>)".
      engine: ready
        ? e.id === 'builtin'
          ? 'docker 29.9.2 (Knoll built-in)'
          : `docker ${n.info.engine.includes('Desktop') ? '28.5.1' : '28.4.0'} (${n.info.engine.replace(/\s+[\d.]+$/, '')})`
        : undefined,
      os: ready ? 'linux' : undefined,
      arch: ready ? n.info.arch : undefined,
      isolations: n.engines.isolations(e.id),
      default_isolation: n.engines.defaultIsolation(e.id),
      kinds: ready ? ['desktop', 'shell'] : [],
      hints: ready && e.id === 'docker' ? n.info.hints : undefined,
      capacity: c,
      default_resources: defaultResources(c),
      dens: { running: on.filter((b) => b.state === 'running').length, total: on.length },
    }
  })
  const defReady = def !== '' && n.engines.ready(def)
  const images = defReady ? n.images.list(def).map((i) => ({ kind: i.kind, status: i.status })) : []
  const { id, name, os, arch, version, backend, max_dens } = n.info
  return {
    id,
    name,
    os,
    arch,
    version,
    backend,
    max_dens,
    dens: { running: dens.filter((b) => b.state === 'running').length, total: dens.length },
    default_engine: def,
    engines,
    ready: defReady && images.every((i) => i.status === 'ready' || i.status === 'outdated'),
    images,
    image_update_mode: n.settings.image_update_mode,
    image_source: n.settings.image_source,
    api_features: n.info.api_features ?? NODE_FEATURES,
    update: n.info.update,
  }
}

const RUNTIME_TITLE: Partial<Record<EngineAction, string>> = { install: 'Install', start: 'Start', set_default: 'Set up' }

/** The runtime job of install, start or set_default: it runs the engine action and copies its progress. */
export function runtimeSpec(n: MockNode, engine: string, req: EngineActionRequest): JobSpec {
  const e = n.engines.get(engine)
  const final = req.action === 'install' ? 'stopped' : 'running'
  return {
    kind: 'runtime',
    title: `${RUNTIME_TITLE[req.action] ?? req.action} ${e.name.replace(/ \(.*\)$/, '')} runtime`,
    engine,
    target: req.action,
    heavy: true,
    start: () => void n.engines.act(engine, req),
    tick: (report) => {
      if (e.progress) report(e.progress)
      if (e.status === 'error') throw new Error(e.detail ?? `${e.name} did not start`)
      return e.status === final
    },
    onCancel: () => {
      if (e.status === 'installing' || e.status === 'starting') n.engines.act(engine, { action: 'cancel' })
    },
  }
}

/** Queues install, start or set_default of an engine as a heavy runtime job. */
export function runtimeJob(n: MockNode, engine: string, req: EngineActionRequest): Job {
  n.engines.validate(engine, req)
  return n.jobs.enqueue(runtimeSpec(n, engine, req))
}

/** POST /engines/{id}: actions that take time answer at once with the job_id of their runtime job. */
function engineAction(n: MockNode, engine: string, req: EngineActionRequest): Engine {
  const queued = n.jobs.find('runtime', engine)
  if (req.action === 'cancel' && queued) {
    n.jobs.cancel(queued.id)
    return n.engines.list().find((e) => e.id === engine)!
  }
  if (!n.engines.needsJob(engine, req.action)) return n.engines.act(engine, req)
  if (!queued) runtimeJob(n, engine, req)
  return n.engines.list().find((e) => e.id === engine)!
}

/** Fills zero fields with the kind default and checks them against the capacity, like the runner. */
function createResources(n: MockNode, engine: string, kind: DenKind, r: Resources = {}): Resources {
  const c = capacity(n, engine)!
  const d = kindDefault(kind, c)
  const out = { cpus: r.cpus || d.cpus, memory_mb: r.memory_mb || d.memory_mb }
  if (out.cpus! > c.cpus) throw new HttpError(400, 'bad_request', `cpus ${out.cpus} is more than the ${c.cpus} CPUs of this node`)
  if (out.memory_mb! > c.memory_mb)
    throw new HttpError(400, 'bad_request', `memory_mb ${out.memory_mb} is more than the ${c.memory_mb} MB of this node`)
  return out
}

export function addDen(
  node: MockNode,
  req: CreateDenRequest,
  state: Den['state'],
  minutesAgo = 0,
  labels?: Record<string, string>,
  /** A fixed id (seeding), for links that stay the same. */
  id = hex(12),
): Den {
  const engine = req.engine || node.engines.defaultId || 'docker'
  const available = node.engines.isolations(engine)
  const isolation =
    req.isolation && req.isolation !== 'auto' ? req.isolation : (node.engines.defaultIsolation(engine) ?? (available.includes('runsc') ? 'runsc' : 'runc'))
  const b: Den = {
    id,
    name: req.name || `${ADJ[Math.floor(Math.random() * ADJ.length)]}-${ANIMALS[Math.floor(Math.random() * ANIMALS.length)]}`,
    node_id: node.info.id,
    kind: req.kind,
    engine,
    isolation,
    image: req.image || `knoll/${req.kind}:7`,
    state,
    resources: req.resources ?? {},
    display: req.kind === 'desktop' ? (req.display ?? { width: 1280, height: 800 }) : undefined,
    vnc_password: req.kind === 'desktop' ? hex(8) : undefined,
    created_at: iso(minutesAgo),
    labels: { ...req.labels, ...labels },
  }
  node.dens.set(b.id, b)
  node.files.set(b.id, new Map([['/home/knoll/notes.txt', Buffer.from(`Notes for ${b.name}\n`)]]))
  return b
}

/** A custom image: the den pulls it while it is creating, with progress. */
function pull(n: MockNode, b: Den) {
  const total = 340_000_000
  let done = 0
  const timer = setInterval(() => {
    if (n.dens.get(b.id) !== b || b.state !== 'creating') return clearInterval(timer)
    done = Math.min(total, done + 9_000_000)
    const speed = 36_000_000
    b.progress = {
      step: 'Pull the image',
      percent: (done / total) * 100,
      bytes_done: done,
      bytes_total: total,
      bytes_per_sec: speed,
      eta_sec: Math.ceil((total - done) / speed),
    }
    if (done >= total) {
      clearInterval(timer)
      b.progress = undefined
      b.state = 'running'
    }
  }, 250)
}

/** POST start and restart: the rules of internal/runner/ops.go. The den becomes ready after a short wait. */
async function startDen(n: MockNode, b: Den, restart: boolean) {
  if (b.state === 'creating') throw new HttpError(409, 'conflict', `den ${b.name} is still being created`)
  if (b.state === 'running' && !restart) return
  const container = b.state === 'running' ? 'running' : b.state === 'error' ? (n.failed.get(b.id) ?? 'exited') : 'exited'
  if (!restart && b.delete_on_stop && container !== 'running') {
    n.dens.delete(b.id)
    throw new HttpError(404, 'not_found', `den ${b.name} was deleted when it stopped (Delete when stopped)`)
  }
  if (container === 'gone')
    throw new HttpError(409, 'conflict', `den ${b.name}: the container was removed outside knoll; delete it and create it again`)
  if (restart && container === 'running') Object.assign(b, { state: 'stopped', error: undefined })
  if (restart || b.state === 'error') await new Promise((ok) => setTimeout(ok, 1500))
  n.failed.delete(b.id)
  Object.assign(b, { state: 'running', error: undefined })
}

export function desktopOf(n: MockNode, b: Den) {
  let d = n.desktops.get(b.id)
  if (!d) {
    d = new FakeDesktop(b.display?.width ?? 1280, b.display?.height ?? 800, n.realDesktop ? desktopFrame() : undefined)
    n.desktops.set(b.id, d)
  }
  return d
}

export function getDen(n: MockNode, id: string) {
  const b = n.dens.get(id)
  if (!b) throw new HttpError(404, 'not_found', `den ${id} not found`)
  return b
}

export async function readBody(req: IncomingMessage): Promise<Buffer> {
  const chunks: Buffer[] = []
  for await (const c of req) chunks.push(c as Buffer)
  return Buffer.concat(chunks)
}

export async function json<T>(req: IncomingMessage): Promise<T> {
  const raw = await readBody(req)
  try {
    return JSON.parse(raw.toString('utf8') || '{}') as T
  } catch {
    throw new HttpError(400, 'bad_request', 'invalid JSON body')
  }
}

export function sendJson(res: ServerResponse, status: number, body?: unknown) {
  if (status === 204 || body === undefined) {
    res.writeHead(status)
    res.end()
    return
  }
  const data = JSON.stringify(body)
  res.writeHead(status, { 'Content-Type': 'application/json' })
  res.end(data)
}

/** How a caller sees one node: which dens, with what decoration, and what create adds. */
export interface Scope {
  /** Only these dens exist for the caller. */
  visible: (b: Den) => boolean
  /** Adds relay fields (tags, created_by, allowed) to a den response. */
  decorate: (b: Den) => Den
  /** Labels for dens created in this scope. */
  labels?: Record<string, string>
  /** Called after a den is created in this scope. */
  onCreate?: (b: Den) => void
  /** Refuses a create over the plan limit. */
  checkCreate?: () => void
  /** Relay scope: checks the secrets of a create or PUT (use on each). Absent: a local den, no secrets. */
  checkSecrets?: (refs: SecretRef[]) => void
  /** Relay scope: the user of the call. */
  user?: string
  /** Relay scope: checks use on the secret, logs the use and gives the value (a code: its kind and seconds left). Absent: a local den. */
  useSecret?: (b: Den, req: SecretUseRequest, path: string) => { version: number; value: Buffer; kind?: SecretUseRequest['value']; expiresIn?: number }
  /** Relay scope: the node of a clone to another node, after the checks of the relay (team, create, online). */
  cloneTarget?: (nodeId: string) => MockNode
  /** Relay scope: copies the team metadata (tags) of a den to its clone. */
  onClone?: (from: Den, to: Den) => void
}

const LOCAL_SECRETS = 'Secrets come from a team on a relay. This den is local.'

export const LOCAL_SCOPE: Scope = { visible: () => true, decorate: (b) => b }

const USE_SINCE = FEATURE_SINCE.secret_use
const RUN_DIR = '/run/knoll/secrets/'

/** POST /dens/{id}/secrets/use: the checks of the node, then the value from the relay into the clipboard, a file or the display. */
function secretUse(n: MockNode, scope: Scope, b: Den, req: SecretUseRequest): SecretUseResult {
  if (!scope.useSecret) throw new HttpError(409, 'conflict', LOCAL_SECRETS)
  if (!(n.info.api_features ?? NODE_FEATURES).includes('secret_use'))
    throw new HttpError(409, 'conflict', `This node runs Knoll ${n.info.version}. Using a secret in a running den needs Knoll ${USE_SINCE} on the node.`)
  if (b.state !== 'running') throw new HttpError(409, 'conflict', 'the den is not running')
  if (!['clipboard', 'file', 'type'].includes(req.action)) throw new HttpError(400, 'bad_request', 'action must be clipboard, file or type')
  if (req.action !== 'file' && b.kind !== 'desktop') throw new HttpError(409, 'conflict', `${req.action} needs a desktop den`)
  for (const d of [req.delete_after_sec, req.clear_after_sec])
    if (d && (d < 5 || d > 86400)) throw new HttpError(400, 'bad_request', 'a delay is 0 or 5 to 86400 seconds')
  const path = req.action === 'file' ? (req.path || `/tmp/knoll-secret-${req.secret}`) : ''
  if (path && (path.split('/').includes('..') || !(path.startsWith('/tmp/') || path.startsWith('/home/knoll/') || path.startsWith(RUN_DIR))))
    throw new HttpError(400, 'bad_request', 'path must be in /tmp, /home/knoll or /run/knoll/secrets')
  const { version, value, kind, expiresIn } = scope.useSecret(b, req, path)
  // A code goes at its expiry when that is sooner than the delay (nodes from 0.2.15).
  const delay = (sec?: number) => (sec && expiresIn ? Math.min(sec, expiresIn) : sec)
  const at = (sec?: number) => (sec ? new Date(Date.now() + sec * 1000).toISOString() : undefined)
  const out: SecretUseResult = { secret: req.secret, version, action: req.action, value: kind, expires_at: at(expiresIn) }
  if (req.action !== 'file') {
    if (value.includes(0)) throw new HttpError(409, 'conflict', `secret ${req.secret} is not text`)
    if (req.action === 'type') return { ...out, keys: value.toString('utf8').length }
    return { ...out, clear_at: at(delay(req.clear_after_sec)) }
  }
  const files = n.files.get(b.id)
  files?.set(path, Buffer.from(value))
  const del = delay(req.delete_after_sec)
  if (del) setTimeout(() => files?.delete(path), del * 1000).unref?.()
  return { ...out, path, mode: '0600', owner: 'knoll', delete_at: at(del) }
}

/** First bytes of a den archive of the mock; a real archive starts with the zstd magic. */
const MOCK_ARCHIVE_MAGIC = Buffer.from('KNOLL-MOCK-DEN\n')
const ZSTD_MAGIC = Buffer.from([0x28, 0xb5, 0x2f, 0xfd])

/** POST /imports: a den from an archive of the mock (GET dens/{id}/export) or any zstd file, after a short load. */
async function importArchive(n: MockNode, scope: Scope, url: URL, req: IncomingMessage): Promise<Den> {
  const body = await readBody(req)
  let from: Pick<Den, 'name' | 'kind'> & Partial<Pick<Den, 'resources' | 'display'>> = { name: 'imported', kind: 'shell' }
  if (body.subarray(0, MOCK_ARCHIVE_MAGIC.length).equals(MOCK_ARCHIVE_MAGIC)) {
    from = JSON.parse(body.subarray(MOCK_ARCHIVE_MAGIC.length).toString('utf8')) as typeof from
  } else if (!body.subarray(0, 4).equals(ZSTD_MAGIC)) {
    throw new HttpError(400, 'bad_request', 'the file is not a den archive: it is not a zstd stream')
  }
  const name = url.searchParams.get('name') ?? ''
  if (name && !/^[a-z0-9-]{1,40}$/.test(name)) throw new HttpError(400, 'bad_request', `name must match [a-z0-9-]{1,40} (got "${name}")`)
  const taken = (x: string) => [...n.dens.values()].some((b) => b.name === x)
  if (name && taken(name)) throw new HttpError(409, 'conflict', `a den named ${name} already exists on this node`)
  const engine = url.searchParams.get('runtime') || n.engines.defaultId
  if (!engine || !n.engines.ready(engine)) throw new HttpError(409, 'conflict', `the ${engine || 'default'} runtime does not answer`, { detail: 'engine_not_ready', engine })
  scope.checkCreate?.()
  await new Promise((ok) => setTimeout(ok, 2500))
  const finalName = name || (taken(from.name) ? `${from.name}-copy` : from.name)
  const b = addDen(n, { kind: from.kind, name: finalName, engine, resources: from.resources, display: from.display }, 'running', 0, scope.labels)
  scope.onCreate?.(b)
  return b
}

/** Adds the usage of a node and its dens to GET /api/v1/metrics/current of the hub or the relay. */
export function addUsage(list: MetricsList, n: MockNode, dens: Den[], place: Omit<NodeUsageEntry, 'node' | 'node_name'>) {
  if (!(n.info.api_features ?? NODE_FEATURES).includes('metrics')) {
    const since = FEATURE_SINCE.metrics
    list.errors!.push({ node_ref: place.node_ref, node_name: n.info.name, error: `Needs Knoll v${since} on the node`, needs_version: since })
    return
  }
  list.nodes!.push({ ...place, node: nodeUsage(n, dens), node_name: n.info.name })
  for (const b of dens) list.dens!.push({ ...place, usage: denUsage(n, b), node_id: n.info.id, node_name: n.info.name })
}

/** The Node API of one mock node, rooted at its "/api/v1". */
export async function nodeApi(
  n: MockNode,
  scope: Scope,
  method: string,
  rest: string,
  url: URL,
  req: IncomingMessage,
  res: ServerResponse,
) {
  const send = (status: number, body?: unknown) => sendJson(res, status, body)
  const visible = () => [...n.dens.values()].filter(scope.visible)
  if (rest === '/node' && method === 'GET') return send(200, nodeInfo(n, visible()))
  const metrics = metricsRoute(n, visible(), method, rest, url)
  if (metrics !== undefined) return send(200, metrics)
  if (rest === '/upgrade' && method === 'POST' && n.info.update) return send(202, upgradeNode(n, await json<UpgradeRequest>(req)))
  if (rest === '/root-helper/setup' && method === 'POST' && n.info.update) {
    n.info.update = { ...n.info.update, root_setup: undefined, root_helper: { state: 'ready', version: n.info.version } }
    return send(200, n.info.update.root_helper)
  }
  if (rest === '/engines' && method === 'GET') return send(200, n.engines.list())
  const em = rest.match(/^\/engines\/([^/]+)$/)
  if (em && method === 'POST') return send(200, engineAction(n, decodeURIComponent(em[1]), await json<EngineActionRequest>(req)))
  if (rest === '/images' && method === 'GET') {
    const engine = url.searchParams.get('engine') || n.engines.defaultId
    if (!engine) throw new HttpError(409, 'conflict', 'this node has no default runtime', { detail: 'engine_not_ready' })
    return send(200, n.images.list(engine))
  }
  const im = rest.match(/^\/images\/([^/]+)$/)
  if (im && method === 'POST') {
    const body = await json<ImageActionRequest>(req)
    return send(200, n.images.act(body.engine || n.engines.defaultId, decodeURIComponent(im[1]) as DenKind, body, n.settings.image_source))
  }
  if (rest === '/prepare' && method === 'POST') {
    return send(202, { jobs: n.prepare.start(await json<PrepareRequest>(req), n.settings.image_source) } satisfies PrepareResponse)
  }
  if (rest === '/jobs' && method === 'GET') return send(200, n.jobs.list())
  const jm = rest.match(/^\/jobs\/([^/]+)(\/retry)?$/)
  if (jm && method === 'DELETE' && !jm[2]) return send(200, n.jobs.cancel(decodeURIComponent(jm[1])))
  if (jm && method === 'POST' && jm[2]) return send(200, n.jobs.retry(decodeURIComponent(jm[1])))
  const rec = await recordingsApi(
    n.recordings,
    method,
    rest,
    url,
    (id) => {
      const b = getDen(n, id)
      if (!scope.visible(b)) throw new HttpError(404, 'not_found', `den ${id} not found`)
      return b
    },
    <T>() => json<T>(req),
  )
  if (rec) return send(rec.status, rec.body)
  if (rest.startsWith('/dens') && !ENGINE_IDS.some((id) => n.engines.ready(id))) throw new HttpError(503, 'unavailable', NO_RUNTIME)
  const cl = await cloneApi(n, scope, method, rest, <T,>() => json<T>(req))
  if (cl) return send(cl.status, cl.body)
  if (rest === '/dens' && method === 'GET') {
    const list = visible().map((b) =>
      n.engines.ready(b.engine)
        ? b
        : { ...b, state: 'stopped' as const, error: `This den runs on the ${b.engine} runtime, which does not run.` },
    )
    return send(200, list.map(scope.decorate))
  }
  if (rest === '/dens' && method === 'POST') {
    const body = await json<CreateDenRequest>(req)
    if (body.kind !== 'desktop' && body.kind !== 'shell') throw new HttpError(400, 'bad_request', 'kind must be desktop or shell')
    if (body.name && !/^[a-z0-9-]{1,40}$/.test(body.name)) throw new HttpError(400, 'bad_request', 'name must match [a-z0-9-]{1,40}')
    if (body.name && [...n.dens.values()].some((b) => b.name === body.name))
      throw new HttpError(409, 'conflict', `a den named ${body.name} already exists on this node`)
    const engine = body.engine || n.engines.defaultId
    if (!engine || !n.engines.ready(engine)) {
      throw new HttpError(409, 'conflict', `the ${engine || 'default'} runtime does not answer`, { detail: 'engine_not_ready', engine })
    }
    if (body.isolation && body.isolation !== 'auto' && !n.engines.isolations(engine).includes(body.isolation))
      throw new HttpError(400, 'bad_request', `isolation ${body.isolation} is not installed on the ${engine} runtime`)
    const imgStatus = n.images.status(engine, body.kind)
    if (!body.image && imgStatus !== 'ready' && imgStatus !== 'outdated') {
      throw new HttpError(409, 'conflict', `the ${body.kind} image is not prepared on the ${engine} runtime. Prepare it, then create again`, {
        detail: 'image_missing',
        kind: body.kind,
        engine,
      })
    }
    scope.checkCreate?.()
    const refs = body.secrets ?? []
    if (refs.length) {
      if (!scope.checkSecrets) throw new HttpError(400, 'bad_request', LOCAL_SECRETS)
      scope.checkSecrets(refs)
    }
    const b = addDen(n, { ...body, engine, resources: createResources(n, engine, body.kind, body.resources) }, 'creating', 0, scope.labels)
    scope.onCreate?.(b)
    if (refs.length) {
      b.secrets = refs
      b.secrets_by = scope.user
    }
    if (body.image) pull(n, b)
    else
      setTimeout(() => {
        if (n.dens.get(b.id) === b && b.state === 'creating') b.state = 'running'
      }, 2500)
    return send(201, scope.decorate(b))
  }
  if (rest === '/imports' && method === 'POST') return send(201, scope.decorate(await importArchive(n, scope, url, req)))
  const su = rest.match(/^\/dens\/([^/]+)\/secrets\/use$/)
  if (su && method === 'POST') {
    const b = getDen(n, su[1])
    if (!scope.visible(b)) throw new HttpError(404, 'not_found', `den ${su[1]} not found`)
    return send(200, secretUse(n, scope, b, await json<SecretUseRequest>(req)))
  }
  const pm = rest.match(/^\/dens\/([^/]+)\/(ports|listening)(?:\/(\d+))?$/)
  if (pm) {
    const b = getDen(n, pm[1])
    if (!scope.visible(b)) throw new HttpError(404, 'not_found', `den ${pm[1]} not found`)
    const r = await portsApi(b, method, pm[2], pm[3], url, req)
    if (r) return send(r.status, r.body)
  }
  const m = rest.match(/^\/dens\/([^/]+)(\/[a-z]+)?$/)
  if (!m) throw new HttpError(404, 'not_found', `no route ${method} ${rest}`)
  const b = getDen(n, m[1])
  if (!scope.visible(b)) throw new HttpError(404, 'not_found', `den ${m[1]} not found`)
  const action = m[2] ?? ''
  // A clone job copies the source: lifecycle calls wait (internal/runner notSnapshotting). Delete of the clone cancels its job.
  if (b.clone?.role === 'source' && ['POST /start', 'POST /stop', 'POST /restart', 'DELETE '].includes(`${method} ${action}`))
    throw new HttpError(409, 'conflict', `den ${b.name} is being copied for a clone (job ${b.clone.job_id})`)
  if (b.clone?.role === 'target' && method === 'DELETE' && !action && !b.clone.node && b.clone.job_id) {
    n.jobs.cancel(b.clone.job_id)
    return send(204)
  }
  // Like the server: nothing uses or deletes a den whose container is in another engine, and forget is only for such a den.
  const forget = method === 'DELETE' && url.searchParams.get('forget') === 'true'
  if (b.engine_other && !forget && !(method === 'GET' && !action)) {
    throw new HttpError(409, 'conflict', `den ${b.name}: ${b.error}`, { detail: 'engine_other', engine: b.engine })
  }
  if (forget && !b.engine_other) throw new HttpError(409, 'conflict', `den ${b.name} is not in another engine`)
  switch (`${method} ${action}`) {
    case 'GET ':
      return send(200, scope.decorate(b))
    case 'DELETE ':
      n.dens.delete(b.id)
      n.desktops.delete(b.id)
      return send(204)
    case 'PUT /secrets': {
      if (!scope.checkSecrets) throw new HttpError(400, 'bad_request', LOCAL_SECRETS)
      const refs = (await json<DenSecretsRequest>(req)).secrets ?? []
      scope.checkSecrets(refs)
      b.secrets = refs.length ? refs : undefined
      b.secrets_by = refs.length ? scope.user : undefined
      return send(200, scope.decorate(b))
    }
    case 'POST /start':
    case 'POST /restart':
      await startDen(n, b, action === '/restart')
      return send(200, scope.decorate(b))
    case 'POST /stop':
      if (b.state === 'creating') throw new HttpError(409, 'conflict', 'the den is still starting')
      if (n.failed.get(b.id) === 'gone' && !b.delete_on_stop)
        throw new HttpError(409, 'conflict', `den ${b.name}: the container was removed outside knoll`)
      n.failed.delete(b.id)
      Object.assign(b, { state: 'stopped', error: undefined })
      if (b.delete_on_stop) {
        n.dens.delete(b.id)
        n.desktops.delete(b.id)
        return send(200, { ...scope.decorate(b), deleted: true })
      }
      return send(200, scope.decorate(b))
    case 'POST /exec': {
      if (b.state !== 'running') throw new HttpError(409, 'conflict', 'the den is not running')
      const body = await json<ExecRequest>(req)
      const cmd = body.shell ?? (body.cmd ?? []).join(' ')
      if (!cmd.trim()) throw new HttpError(400, 'bad_request', 'cmd or shell is required')
      const started = Date.now()
      const r = fakeShell(cmd, b)
      const result: ExecResult = {
        exit_code: r.code,
        stdout: r.code === 0 ? r.out : '',
        stderr: r.code === 0 ? '' : r.out,
        duration_ms: Date.now() - started + 12,
      }
      return send(200, result)
    }
    case 'GET /export': {
      const live = url.searchParams.get('live') === 'true'
      // A running den stops for the copy unless live (internal/runner/denarchive.go).
      const wasRunning = b.state === 'running' && !live && !b.delete_on_stop
      if (wasRunning) b.state = 'stopped'
      await new Promise((ok) => setTimeout(ok, 1500))
      if (wasRunning) b.state = 'running'
      const body = Buffer.concat([MOCK_ARCHIVE_MAGIC, Buffer.from(JSON.stringify({ name: b.name, kind: b.kind, resources: b.resources, display: b.display }))])
      res.writeHead(200, {
        'Content-Type': 'application/zstd',
        'Content-Disposition': `attachment; filename="${b.name}.den.tar.zst"`,
        'Content-Length': body.length,
      })
      res.end(body)
      return
    }
    case 'GET /files': {
      const path = url.searchParams.get('path') ?? ''
      const data = n.files.get(b.id)?.get(path)
      if (!data) throw new HttpError(404, 'not_found', `${path}: no such file`)
      res.writeHead(200, { 'Content-Type': 'application/octet-stream', 'Content-Length': data.length })
      res.end(data)
      return
    }
    case 'PUT /files': {
      const path = url.searchParams.get('path') ?? ''
      if (!path.startsWith('/')) throw new HttpError(400, 'bad_request', 'path must be absolute')
      n.files.get(b.id)?.set(path, await readBody(req))
      return send(204)
    }
    case 'GET /screenshot': {
      if (b.kind !== 'desktop') throw new HttpError(409, 'conflict', 'shell dens have no display')
      if (b.state !== 'running') throw new HttpError(409, 'conflict', 'the den is not running')
      const png = desktopOf(n, b).png()
      res.writeHead(200, { 'Content-Type': 'image/png', 'Content-Length': png.length })
      res.end(png)
      return
    }
    case 'POST /input':
      if (b.kind !== 'desktop') throw new HttpError(409, 'conflict', 'shell dens have no display')
      await readBody(req)
      return send(204)
    case 'GET /logs': {
      const tail = Number(url.searchParams.get('tail') ?? 200)
      const lines = Array.from({ length: Math.min(tail, 40) }, (_, i) =>
        `${new Date(Date.parse(b.created_at) + i * 1000).toISOString()} knoll-init: ${i === 0 ? 'starting' : b.kind === 'desktop' && i === 1 ? 'Xvnc :1 listening on 5900' : `step ${i} ok`}`,
      )
      res.writeHead(200, { 'Content-Type': 'text/plain; charset=utf-8' })
      res.end(lines.join('\n') + '\n')
      return
    }
  }
  throw new HttpError(404, 'not_found', `no route ${method} ${rest}`)
}

function fakeShell(cmd: string, den: Den): { out: string; code: number } {
  const [bin, ...args] = cmd.trim().split(/\s+/)
  switch (bin) {
    case '':
      return { out: '', code: 0 }
    case 'help':
      return { out: 'Mock shell. Try: ls, uname -a, whoami, date, echo, pwd, clear, exit\n', code: 0 }
    case 'ls':
      return { out: 'Desktop  Documents  Downloads  notes.txt\n', code: 0 }
    case 'uname':
      return { out: `Linux ${den.name} 6.8.0-knoll #1 SMP x86_64 GNU/Linux\n`, code: 0 }
    case 'whoami':
      return { out: 'knoll\n', code: 0 }
    case 'pwd':
      return { out: '/home/knoll\n', code: 0 }
    case 'date':
      return { out: `${new Date().toUTCString()}\n`, code: 0 }
    case 'echo':
      return { out: `${args.join(' ')}\n`, code: 0 }
    default:
      return { out: `bash: ${bin}: command not found\n`, code: 127 }
  }
}

export function serveTerminal(ws: WebSocket, den: Den) {
  const prompt = `\x1b[32mknoll@${den.name}\x1b[0m:\x1b[34m~\x1b[0m$ `
  let line = ''
  const write = (s: string) => ws.send(Buffer.from(s, 'utf8'))
  write(`Welcome to the Knoll mock shell. Type "help".\r\n${prompt}`)
  ws.on('message', (data: Buffer, isBinary: boolean) => {
    if (!isBinary) return
    for (const ch of data.toString('utf8')) {
      if (ch === '\r') {
        write('\r\n')
        if (line.trim() === 'exit') {
          ws.close(1000, 'exit')
          return
        }
        if (line.trim() === 'clear') write('\x1b[2J\x1b[H')
        else write(fakeShell(line, den).out.replace(/\n/g, '\r\n'))
        line = ''
        write(prompt)
      } else if (ch === '\x7f') {
        if (line) {
          line = line.slice(0, -1)
          write('\b \b')
        }
      } else if (ch >= ' ') {
        line += ch
        write(ch)
      }
    }
  })
}

/**
 * POST /api/v1/upgrade of a mock node: the refusals of the real one (no GitHub token for private releases,
 * no root access, no desktop login) or an app_update job that runs for REMOTE_UPGRADE_MS.
 */
function upgradeNode(n: MockNode, b: UpgradeRequest): UpgradeResponse {
  const u = n.info.update!
  const refuse = (msg: string, extra: Record<string, string | boolean>) => {
    throw new HttpError(409, 'conflict', msg, { detail: 'manual_update', ...extra })
  }
  if (u.auth_required) refuse('Knoll cannot read the releases without a GitHub token (GitHub limits requests without a token, or the release source is private), and this Knoll has no token', { needs_token: true })
  if (u.root_setup) refuse('Installing the package needs root, and sudo asks for a password', { root_setup: true })
  if (u.detail?.startsWith('Nobody is logged in'))
    refuse('Nobody is logged in to the desktop of that Mac as the user of Knoll, so the app cannot start again after the upgrade: log in there, then try again', {})
  const to = b.version || u.latest || n.info.version
  const from = n.info.version
  const begun = Date.now()
  const job = n.jobs.enqueue({
    kind: 'app_update',
    title: `Update Knoll to ${to}`,
    target: to,
    heavy: false,
    noRetry: true,
    tick: (report) => {
      const f = Math.min(1, (Date.now() - begun) / REMOTE_UPGRADE_MS)
      report(remoteProgress(f, to))
      if (f < 1) return false
      n.info.version = to
      n.info.update = { ...u, current: to, latest: to, state: 'idle', error: undefined, auth_required: undefined }
      return true
    },
  })
  return { status: { ...u, current: from, latest: to, state: 'downloading' }, job }
}
