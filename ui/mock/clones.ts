import type {
  Den,
  CloneCheckRequest,
  ClonePlan,
  CloneProblem,
  CloneRequest,
  CloneResponse,
  CloneSource,
  Progress,
  ProgressStep,
} from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import { addDen, LINK_LABEL, type MockNode, type Scope } from './nodes.ts'
import { portSettings, setPorts } from './ports.ts'

// Den clone of the mock (internal/runner/clone*.go): GET dens/{id}/clone/source, POST clones/check
// and POST dens/{id}/clone with a den_clone job on the source node.

const MB = 1_000_000
/** Raw sizes of a clone source by kind: writable layer, image, home. */
const SIZES = { desktop: [420 * MB, 1_040 * MB, 180 * MB], shell: [60 * MB, 310 * MB, 40 * MB] } as const
/** Copy speed of the mock job in bytes per second (the local disk; the link for another node). */
const LOCAL_SPEED = 160 * MB
const LINK_SPEED = 11 * MB

const engineLabel = (id: string) => (id === 'builtin' ? 'Built-in' : 'Docker')

export function cloneSource(n: MockNode, b: Den): CloneSource {
  const [rootfs, image, home] = SIZES[b.kind]
  return {
    den: b,
    link_scoped: !!b.labels?.[LINK_LABEL],
    arch: n.info.arch,
    home_volume: true,
    rootfs_bytes: rootfs,
    image_bytes: image,
    home_bytes: home,
    ports: portSettings(b, ''),
    secret_files: 0,
  }
}

/** The check of target node dst (internal/runner/clone.go CheckClone, short). */
export function clonePlan(dst: MockNode, s: CloneSource, req: CloneRequest): ClonePlan {
  const b = s.den
  const same = !req.node || req.node === b.node_id
  const blockers: CloneProblem[] = []
  const warnings: CloneProblem[] = []
  const engine = req.engine || (same ? b.engine : dst.engines.defaultId || 'docker')
  const isolations = dst.engines.isolations(engine)
  const isolation = req.isolation && req.isolation !== 'auto' ? req.isolation : isolations.includes(b.isolation) ? b.isolation : (dst.engines.defaultIsolation(engine) ?? isolations[0] ?? b.isolation)
  const taken = (name: string) => [...dst.dens.values()].some((x) => x.name === name)
  let name = req.name ?? ''
  if (!name) {
    name = `${b.name}-copy`.slice(0, 40)
    for (let i = 2; taken(name); i++) name = `${b.name.slice(0, 40 - `-copy-${i}`.length)}-copy-${i}`
  } else if (taken(name)) blockers.push({ code: 'name_taken', message: `${dst.info.name} already has a den ${name}. Choose another name.` })
  const keep = req.root_fs !== 'drop'
  if (b.state === 'creating' || b.clone) blockers.push({ code: 'state', message: `${b.name} is ${b.clone ? 'being copied for another clone' : 'still being created'}.` })
  if (!same && !s.link_scoped) blockers.push({ code: 'needs_relay', message: 'This den is local to this machine. Clone it on this machine, or create it through a team.' })
  if (!dst.engines.ready(engine)) blockers.push({ code: 'engine_not_ready', message: `The ${engineLabel(engine)} runtime of ${dst.info.name} does not run.`, engine })
  else if (req.isolation && req.isolation !== 'auto' && !isolations.includes(req.isolation))
    blockers.push({ code: 'isolation', message: `The ${engineLabel(engine)} runtime of ${dst.info.name} has no ${req.isolation}.` })
  if (keep && s.arch !== dst.info.arch)
    blockers.push({
      code: 'arch_mismatch',
      message: `The files outside /home/knoll are for ${s.arch}, and ${dst.info.name} runs ${dst.info.arch}. Only /home/knoll can go: select Do not copy.`,
    })
  if (!keep && dst.engines.ready(engine)) {
    const st = dst.images.status(engine, b.kind)
    if (st !== 'ready' && st !== 'outdated')
      blockers.push({ code: 'image_missing', message: `The ${b.kind} image is not on the ${engineLabel(engine)} runtime of ${dst.info.name}.`, kind: b.kind, engine })
  }

  const home = Math.max(s.home_bytes, 0)
  const otherEngine = same && engine !== b.engine
  // A stop deletes a source with delete_on_stop: it is always copied while it runs.
  const stopCopy = b.state === 'running' && !req.live && !b.delete_on_stop
  const steps: string[] = []
  if (stopCopy) steps.push('stop')
  if (keep) steps.push('commit')
  steps.push('home')
  if (stopCopy) steps.push('start-source')
  if (!same) steps.push('prepare', ...(keep ? ['send-image'] : []), 'send-home', 'finish')
  else if (otherEngine && keep) steps.push('image')
  steps.push('create', 'cleanup')
  const transfer = home + (keep && (!same || otherEngine) ? s.image_bytes + s.rootfs_bytes : 0)
  const downtime = stopCopy ? 10 + Math.round((home + (keep ? s.rootfs_bytes : 0)) / (100 * MB)) + (b.kind === 'desktop' ? 30 : 10) : 0
  if (downtime) warnings.push({ code: 'downtime', message: `${b.name} stops for about ${downtime} s while Knoll copies it.` })
  if (b.state === 'running' && b.delete_on_stop)
    warnings.push({ code: 'temporary', message: `${b.name} has Delete when stopped: a stop would delete it, so Knoll copies it while it runs.` })
  if (b.state === 'running' && !stopCopy)
    warnings.push({ code: 'live', message: 'Files in /home/knoll can change during the copy: a file that a program writes (a browser profile, a database) can be damaged in the clone.' })
  warnings.push({ code: 'not_copied', message: 'The clone gets no forwards, entrances, routes or secrets. Port settings are copied.' })
  if (!keep) warnings.push({ code: 'root_fs_drop', message: 'Files outside /home/knoll are not copied: the clone starts from the image.' })
  return { engine, isolation, name, transfer_bytes: transfer, downtime_sec: downtime, steps, blockers, warnings }
}

/** Seconds each step of a mock clone takes. */
function stepSeconds(step: string, s: CloneSource, same: boolean): number {
  const speed = same ? LOCAL_SPEED : LINK_SPEED
  switch (step) {
    case 'commit':
      return s.rootfs_bytes / LOCAL_SPEED
    case 'home':
      return s.home_bytes / LOCAL_SPEED
    case 'send-image':
    case 'image':
      return (s.image_bytes + s.rootfs_bytes) / speed
    case 'send-home':
      return s.home_bytes / speed
    case 'stop':
      return 3
    case 'start-source':
      return s.den.kind === 'desktop' ? 6 : 2
    default:
      return 1.5
  }
}

const STEP_LABEL: Record<string, string> = {
  stop: 'Stop the den',
  commit: 'Save the files outside /home/knoll',
  home: 'Copy /home/knoll',
  'start-source': 'Start the den again',
  image: 'Load the files on the runtime',
  prepare: 'Prepare the clone on the target node',
  'send-image': 'Send the files outside /home/knoll',
  'send-home': 'Send /home/knoll',
  finish: 'Finish on the target node',
  create: 'Create and start the clone',
  cleanup: 'Clean up',
}

/**
 * Starts a clone of b (on src) to dst: the clone record in state creating, the den_clone job on src.
 * pace stretches the job (1: the copy speeds above); ranSec starts it that far in (screenshots).
 */
export function startClone(src: MockNode, b: Den, dst: MockNode, req: CloneRequest, scope: Scope, pace = 1, ranSec = 0): CloneResponse {
  const s = cloneSource(src, b)
  const plan = clonePlan(dst, s, req)
  const first = plan.blockers?.[0]
  if (first) {
    const status = first.code === 'needs_relay' || first.code === 'other_team' ? 400 : 409
    throw new HttpError(status, status === 400 ? 'bad_request' : 'conflict', first.message, {
      detail: first.code,
      ...(first.kind ? { kind: first.kind } : {}),
      ...(first.engine ? { engine: first.engine } : {}),
    })
  }
  scope.checkCreate?.()
  const same = dst === src
  const clone = addDen(
    dst,
    { kind: b.kind, name: plan.name, engine: plan.engine, isolation: plan.isolation, image: b.image, display: b.display, resources: { ...b.resources, ...req.resources } },
    'creating',
    0,
    b.labels?.[LINK_LABEL] ? { [LINK_LABEL]: b.labels[LINK_LABEL] } : undefined,
  )
  if (req.delete_on_stop) clone.delete_on_stop = true // never the setting of the source
  scope.onCreate?.(clone)
  scope.onClone?.(b, clone)
  setPorts(clone, portSettings(b, scope.user ?? 'local'))
  const files = src.files.get(b.id)
  if (files) dst.files.set(clone.id, new Map(files))

  const steps = plan.steps ?? []
  const secs = steps.map((st) => stepSeconds(st, s, same) * pace)
  const total = secs.reduce((a, x) => a + x, 0)
  const wasRunning = b.state === 'running'
  let begun = 0
  const settle = () => {
    b.clone = undefined
    if (wasRunning && b.state === 'stopped') b.state = 'running'
  }
  const title = `Clone ${b.name} to ${clone.name}${clone.engine !== b.engine ? ` on ${engineLabel(clone.engine)}` : ''}${same ? '' : ` on ${dst.info.name}`}`
  const job = src.jobs.enqueue({
    kind: 'den_clone',
    title,
    engine: plan.engine,
    target: clone.id,
    denId: b.id,
    heavy: false,
    noRetry: true,
    start: () => {
      begun = Date.now() - ranSec * 1000
    },
    tick: (report) => {
      const t = (Date.now() - begun) / 1000
      let at = 0
      let active = steps.length
      for (let i = 0, acc = 0; i < steps.length; i++) {
        if (t < acc + secs[i]) {
          active = i
          at = secs[i] ? (t - acc) / secs[i] : 1
          break
        }
        acc += secs[i]
      }
      const stepList: ProgressStep[] = steps.map((st, i) => {
        const w = total ? (secs[i] / total) * 100 : 100 / steps.length
        const bytes = st === 'home' || st === 'send-home' ? s.home_bytes : st === 'send-image' || st === 'image' ? s.image_bytes + s.rootfs_bytes : 0
        const state = i < active ? 'done' : i === active ? 'active' : 'pending'
        return {
          id: st,
          label: STEP_LABEL[st] ?? st,
          state,
          weight: w,
          ...(bytes ? { bytes_total: bytes, bytes_done: state === 'done' ? bytes : state === 'active' ? Math.round(bytes * at) : 0 } : {}),
        }
      })
      const stopped = steps.indexOf('stop')
      const restarted = steps.indexOf('start-source')
      if (stopped >= 0 && active >= stopped && active <= restarted) b.state = 'stopped'
      else if (wasRunning && b.state === 'stopped') b.state = 'running'
      const cur = stepList[active]
      const progress: Progress = {
        step: cur?.label ?? 'Done',
        percent: total ? Math.min(100, (t / total) * 100) : 100,
        steps: stepList,
        ...(cur?.bytes_total ? { bytes_done: cur.bytes_done, bytes_total: cur.bytes_total, bytes_per_sec: Math.round((same ? LOCAL_SPEED : LINK_SPEED) / pace), eta_sec: Math.ceil(total - t) } : {}),
      }
      report(progress)
      clone.progress = progress
      if (active < steps.length) return false
      clone.state = 'running'
      clone.progress = undefined
      clone.clone = undefined
      settle()
      return true
    },
    onCancel: () => {
      dst.dens.delete(clone.id)
      settle()
    },
    onFail: () => {
      dst.dens.delete(clone.id)
      settle()
    },
  })
  clone.clone = { role: 'target', job_id: job.id, peer: b.id, node: same ? undefined : src.info.id }
  b.clone = { role: 'source', job_id: job.id, peer: clone.id, node: same ? undefined : dst.info.id }
  return { job, clone: scope.decorate(clone) }
}

/** ?mock=clone: notebook on gpu-box copies for notebook-copy (a slow job in its home step); gpu-box has no Desktop image on Docker. */
export function seedClone(nodes: Map<string, MockNode>) {
  const gpu = nodes.get('n-gpu')
  const notebook = gpu && [...gpu.dens.values()].find((b) => b.name === 'notebook')
  if (!gpu || !notebook) return
  gpu.images.seed('docker', ['desktop'], 'missing')
  notebook.state = 'running'
  startClone(gpu, notebook, gpu, {}, { visible: () => true, decorate: (b) => b }, 40, 240)
}

/** The clone routes of the Node API of n. Null: not a clone path. */
export async function cloneApi(
  n: MockNode,
  scope: Scope,
  method: string,
  rest: string,
  body: <T>() => Promise<T>,
): Promise<{ status: number; body: unknown } | null> {
  const visible = (id: string) => {
    const b = n.dens.get(id)
    if (!b || !scope.visible(b)) throw new HttpError(404, 'not_found', `den ${id} not found`)
    return b
  }
  const src = rest.match(/^\/dens\/([^/]+)\/clone(\/source)?$/)
  if (src && method === 'GET' && src[2]) return { status: 200, body: cloneSource(n, scope.decorate(visible(src[1]))) }
  if (src && method === 'POST' && !src[2]) {
    const b = visible(src[1])
    const req = await body<CloneRequest>()
    const dst = !req.node || req.node === n.info.id ? n : scope.cloneTarget?.(req.node)
    if (!dst) throw new HttpError(400, 'bad_request', 'This den is local to this machine. Clone it on this machine, or create it through a team.', { detail: 'needs_relay' })
    return { status: 202, body: startClone(n, b, dst, req, scope) }
  }
  if (rest === '/clones/check' && method === 'POST') {
    const req = await body<CloneCheckRequest>()
    return { status: 200, body: clonePlan(n, req.source, req.request) }
  }
  return null
}
