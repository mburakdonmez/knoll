import type {
  AgentInstallRequest,
  AgentList,
  AgentResult,
  Den,
  DenKind,
  DenList,
  DenSecretsRequest,
  CloneCheckRequest,
  ClonePlan,
  CloneRequest,
  CloneResponse,
  CloneSource,
  CreateDenRequest,
  DesktopCLIStatus,
  DesktopLoginStatus,
  Engine,
  EngineActionRequest,
  ErrorCode,
  ErrorDetailKind,
  ExecRequest,
  ExecResult,
  ImageActionRequest,
  ImageStatus,
  InputRequest,
  InputResult,
  LatestReleases,
  LinkList,
  LinkRequest,
  LostLink,
  Me,
  NodeInfo,
  NodeLink,
  NodeLinks,
  NodeSummary,
  Job,
  PrepareRequest,
  PrepareResponse,
  Profile,
  ProfileLoginPollRequest,
  ProfileLoginRequest,
  ProfileLoginResponse,
  SecretUseRequest,
  SecretUseResult,
  Settings,
  UpdateDenRequest,
  UpdateStatus,
  UpgradeAll,
  UpgradeResponse,
} from './types'
import { ERROR_CODES } from './types'
import { FEATURE_SINCE, hasFeature } from '../lib/features'

const DEFAULT_TIMEOUT_MS = 30_000
/**
 * Start and restart: longer than the node needs (3 min for the secrets, the stop and the start, then 3 min until a
 * desktop den is ready), so the node decides the result. Stop and delete end a start that runs; a node of v0.3.2 or older
 * lets them wait for it.
 */
const LIFECYCLE_TIMEOUT_MS = 7 * 60_000

/** Finer reason of an error: which image or engine blocks the request. */
export interface ErrorExtra {
  detail?: ErrorDetailKind
  kind?: DenKind
  engine?: string
  /** manual_update: what to run on that machine. */
  command?: string
  /** manual_update: a GitHub token on the target lets it upgrade from here. */
  needsToken?: boolean
  /** manual_update: root access set up once on the target lets it upgrade from here. */
  rootSetup?: boolean
  /** port_in_use: a free local port. */
  suggestedPort?: number
  /** missing_permission: the action that the caller needs. */
  permission?: string
}

export class ApiError extends Error {
  readonly status: number
  readonly code: ErrorCode
  readonly detail?: ErrorDetailKind
  readonly kind?: DenKind
  readonly engine?: string
  readonly command?: string
  readonly needsToken?: boolean
  readonly rootSetup?: boolean
  readonly suggestedPort?: number
  readonly permission?: string

  constructor(status: number, code: ErrorCode, message: string, extra: ErrorExtra = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.detail = extra.detail
    this.kind = extra.kind
    this.engine = extra.engine
    this.command = extra.command
    this.needsToken = extra.needsToken
    this.rootSetup = extra.rootSetup
    this.suggestedPort = extra.suggestedPort
    this.permission = extra.permission
  }
}

export function isApiError(err: unknown, code?: ErrorCode): err is ApiError {
  return err instanceof ApiError && (code === undefined || err.code === code)
}

/** The kind and engine of a create that failed because the knoll image is not ready. */
/** Why an upgrade cannot run on that installation now (409 manual_update), and what removes the reason. */
export interface UpgradeRefusal {
  reason: string
  /** A GitHub token on the target removes the reason. */
  needsToken?: boolean
  /** Root access set up once on the target removes the reason. */
  rootSetup?: boolean
}

/** The refusal of an upgrade (409 manual_update); null for other errors. */
export function upgradeRefusal(err: unknown): UpgradeRefusal | null {
  if (!isApiError(err) || err.detail !== 'manual_update') return null
  return { reason: err.message, needsToken: err.needsToken, rootSetup: err.rootSetup }
}

/** The free port that a port_in_use error suggests; null for other errors. */
export function suggestedPort(err: unknown): number | null {
  if (!isApiError(err) || err.detail !== 'port_in_use') return null
  return err.suggestedPort ?? null
}

export function imageMissing(err: unknown): { kind: DenKind; engine: string } | null {
  if (!isApiError(err) || err.detail !== 'image_missing' || !err.kind) return null
  return { kind: err.kind, engine: err.engine ?? '' }
}

export interface ClientOptions {
  /** Origin and path prefix of the server, for example "" (same origin) or "http://127.0.0.1:7777". */
  baseUrl?: string
  getToken: () => string | null
  /** Relay context: the current team, sent as X-Knoll-Team (and ?team= on WebSockets). */
  getTeam?: () => string | null
  fetch?: typeof fetch
  /** Called after any 401, so the app can return to sign-in. */
  onUnauthorized?: () => void
}

interface RequestOptions {
  body?: unknown
  raw?: BodyInit
  signal?: AbortSignal
  /** 0 disables the timeout. */
  timeoutMs?: number
  accept?: 'json' | 'text' | 'blob' | 'none'
  /** Do not call onUnauthorized on 401 (bootstrap probes). */
  quiet401?: boolean
  /** Extra headers; they win over the defaults (for example X-Knoll-Team). */
  headers?: Record<string, string>
}

type WsChannel = 'vnc' | 'terminal' | 'audio/speaker' | 'audio/microphone'

export class ApiClient {
  private readonly baseUrl: string
  private readonly getToken: () => string | null
  private readonly getTeam: () => string | null
  private readonly fetchImpl: typeof fetch
  private readonly onUnauthorized?: () => void

  constructor(opts: ClientOptions) {
    this.baseUrl = (opts.baseUrl ?? '').replace(/\/+$/, '')
    this.getToken = opts.getToken
    this.getTeam = opts.getTeam ?? (() => null)
    this.fetchImpl = opts.fetch ?? globalThis.fetch.bind(globalThis)
    this.onUnauthorized = opts.onUnauthorized
  }

  async request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
    const accept = opts.accept ?? 'json'
    const res = await this.response(method, path, opts)
    if (res.status === 204 || accept === 'none') return undefined as T
    if (accept === 'blob') return (await res.blob()) as T
    if (accept === 'text') return (await res.text()) as T
    const text = await res.text()
    if (!text) return undefined as T
    try {
      return JSON.parse(text) as T
    } catch {
      throw new ApiError(res.status, 'internal', 'The server sent a response that is not valid JSON.')
    }
  }

  /**
   * Sends a request and gives the raw Response: for response headers, Range reads and streamed downloads.
   * Throws ApiError when the status is not 2xx. Use timeoutMs 0 to read a long body.
   */
  async response(method: string, path: string, opts: RequestOptions = {}): Promise<Response> {
    const headers = new Headers(this.authHeaders())
    // The node logs the program of the call in the activity log.
    headers.set('X-Knoll-Client', 'ui')
    for (const [k, v] of Object.entries(opts.headers ?? {})) headers.set(k, v)
    let body: BodyInit | undefined
    if (opts.raw !== undefined) {
      body = opts.raw
      headers.set('Content-Type', 'application/octet-stream')
    } else if (opts.body !== undefined) {
      body = JSON.stringify(opts.body)
      headers.set('Content-Type', 'application/json')
    }
    const accept = opts.accept ?? 'json'
    if (accept === 'json') headers.set('Accept', 'application/json')

    const timeoutMs = opts.timeoutMs ?? DEFAULT_TIMEOUT_MS
    const signals: AbortSignal[] = []
    if (opts.signal) signals.push(opts.signal)
    const timeout = timeoutMs > 0 ? AbortSignal.timeout(timeoutMs) : undefined
    if (timeout) signals.push(timeout)
    const signal = signals.length > 1 ? AbortSignal.any(signals) : signals[0]

    let res: Response
    try {
      res = await this.fetchImpl(this.baseUrl + path, { method, headers, body, signal })
    } catch (err) {
      if (timeout?.aborted && !opts.signal?.aborted) {
        throw new ApiError(0, 'unavailable', `The server did not answer within ${Math.round(timeoutMs / 1000)} s.`)
      }
      if (opts.signal?.aborted) throw err
      throw new ApiError(0, 'unavailable', 'Cannot reach the Knoll server. Check that it is running.')
    }

    if (!res.ok) {
      const err = await errorFromResponse(res)
      if (res.status === 401 && !opts.quiet401) this.onUnauthorized?.()
      throw err
    }
    return res
  }

  /** Full URL of an API path, for XMLHttpRequest. */
  url(path: string): string {
    return this.baseUrl + path
  }

  /** Authorization and X-Knoll-Team: the headers that go with every request. */
  authHeaders(): Record<string, string> {
    const headers: Record<string, string> = {}
    const token = this.getToken()
    if (token) headers.Authorization = `Bearer ${token}`
    const team = this.getTeam()
    if (team) headers['X-Knoll-Team'] = team
    return headers
  }

  /** ApiError of a failed answer that did not come through request(), for example an XMLHttpRequest upload. */
  async errorOf(res: Response): Promise<ApiError> {
    const err = await errorFromResponse(res)
    if (res.status === 401) this.onUnauthorized?.()
    return err
  }

  /** WebSocket URL of a den channel, with the token as `?token=`. */
  wsUrl(nodeId: string, denId: string, channel: WsChannel, params: Record<string, string | number> = {}): string {
    const url = new URL(this.baseUrl + denPath(nodeId, denId) + '/' + channel, window.location.href)
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
    for (const [k, v] of Object.entries(params)) url.searchParams.set(k, String(v))
    const team = this.getTeam()
    if (team) url.searchParams.set('team', team)
    const token = this.getToken()
    if (token) url.searchParams.set('token', token)
    return url.toString()
  }

  // Hub API

  me(opts: Pick<RequestOptions, 'signal' | 'quiet401'> = {}) {
    return this.request<Me>('GET', '/api/v1/me', opts)
  }
  async nodes(signal?: AbortSignal) {
    return (await this.request<NodeSummary[] | null>('GET', '/api/v1/nodes', { signal })) ?? []
  }
  /** The dens of every node; `node` keeps one node ref. */
  async allDens(node?: string, signal?: AbortSignal): Promise<DenList> {
    const q = node ? `?node=${seg(node)}` : ''
    const list = await this.request<DenList | null>('GET', `/api/v1/dens${q}`, { signal })
    return { dens: list?.dens ?? [], errors: list?.errors ?? [] }
  }

  // Local hub only

  settings() {
    return this.request<Settings>('GET', '/api/v1/settings')
  }
  saveSettings(s: Settings) {
    return this.request<Settings>('PUT', '/api/v1/settings', { body: s })
  }
  async profiles(signal?: AbortSignal) {
    return (await this.request<Profile[] | null>('GET', '/api/v1/profiles', { signal })) ?? []
  }
  profileLogin(req: ProfileLoginRequest) {
    return this.request<ProfileLoginResponse>('POST', '/api/v1/profiles/login', { body: req, timeoutMs: 60_000 })
  }
  /** Device login: 428 while the user has not approved yet. */
  profileLoginPoll(req: ProfileLoginPollRequest) {
    return this.request<ProfileLoginResponse>('POST', '/api/v1/profiles/login/poll', { body: req, timeoutMs: 60_000 })
  }
  useProfile(name: string) {
    return this.request<Profile>('POST', `/api/v1/profiles/${seg(name)}/use`)
  }
  /** counted: see removeLink. */
  removeProfile(name: string, counted: string[] | null) {
    return this.request<void>('DELETE', `/api/v1/profiles/${seg(name)}${densQuery(counted)}`, { timeoutMs: 60_000 })
  }
  async links(signal?: AbortSignal) {
    return (await this.request<NodeLink[] | null>('GET', '/api/v1/links', { signal })) ?? []
  }
  /** The links, and the team of this machine on the relay in the process of the hub. An older hub answers only the links. */
  async linkList(signal?: AbortSignal): Promise<LinkList> {
    const r = await this.request<LinkList | NodeLink[]>('GET', '/api/v1/links?host=true', { signal })
    return Array.isArray(r) ? { links: r } : r
  }
  createLink(req: LinkRequest) {
    return this.request<NodeLink>('POST', '/api/v1/links', { body: req, timeoutMs: 60_000 })
  }
  /** Moves a link to a new URL of the same relay; it keeps its dens. */
  setLinkUrl(id: string, relayUrl: string) {
    return this.request<NodeLink>('PATCH', `/api/v1/links/${seg(id)}`, { body: { relay_url: relayUrl }, timeoutMs: 60_000 })
  }
  /** counted: the ids of the dens that the user saw. With another den the hub answers 409 and removes nothing. null: not known. */
  removeLink(id: string, counted: string[] | null) {
    return this.request<void>('DELETE', `/api/v1/links/${seg(id)}${densQuery(counted)}`, { timeoutMs: 60_000 })
  }
  async lostLinks(signal?: AbortSignal) {
    return (await this.request<LostLink[] | null>('GET', '/api/v1/lost-links', { signal })) ?? []
  }
  /** Moves all dens of a lost link to a link of this machine, or makes them local (to null). */
  moveLinkDens(id: string, to: string | null) {
    return this.request<{ dens: number }>('POST', `/api/v1/lost-links/${seg(id)}/move`, { body: to === null ? { local: true } : { to }, timeoutMs: 60_000 })
  }
  /** Desktop app only; 404 elsewhere. */
  desktopCli(signal?: AbortSignal) {
    return this.request<DesktopCLIStatus>('GET', '/api/v1/desktop/cli', { signal })
  }
  /** Desktop app only; 404 elsewhere. Applies start_at_login first. */
  desktopLogin(signal?: AbortSignal) {
    return this.request<DesktopLoginStatus>('GET', '/api/v1/desktop/start-at-login', { signal })
  }
  /** macOS desktop app: opens System Settings → General → Login Items. */
  openLoginItems() {
    return this.request<void>('POST', '/api/v1/desktop/start-at-login/open-settings', { accept: 'none' })
  }
  /** AI agents of this machine (local listener only). */
  agents(signal?: AbortSignal) {
    return this.request<AgentList>('GET', '/api/v1/agents', { signal })
  }
  installAgent(id: string, req: AgentInstallRequest = {}) {
    return this.request<AgentResult>('POST', `/api/v1/agents/${seg(id)}/install`, { body: req, timeoutMs: 60_000 })
  }
  removeAgent(id: string) {
    return this.request<AgentResult>('DELETE', `/api/v1/agents/${seg(id)}`, { timeoutMs: 60_000 })
  }
  updateAgents() {
    return this.request<AgentResult>('POST', '/api/v1/agents/update', { timeoutMs: 60_000 })
  }
  /** Self-update status. The relay listener answers 404. */
  updates(signal?: AbortSignal) {
    return this.request<UpdateStatus>('GET', '/api/v1/updates', { signal })
  }
  /** The newest version of each channel that the hub reads; null without a local hub updater (404). */
  async latestReleases(signal?: AbortSignal): Promise<LatestReleases | null> {
    try {
      return await this.request<LatestReleases>('GET', '/api/v1/updates/releases', { signal })
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) return null
      throw err
    }
  }
  /** Answers when the check ends (up to about 30 s). */
  checkUpdates() {
    return this.request<UpdateStatus>('POST', '/api/v1/updates/check', { timeoutMs: 60_000 })
  }
  /** Starts the update; the status answers at once. Method "self" restarts the server soon after. */
  applyUpdate() {
    return this.request<UpdateStatus>('POST', '/api/v1/updates/apply', { timeoutMs: 60_000 })
  }
  /** What an upgrade of all would do now: every node, relay host and this machine, with the reason of each skipped one. */
  upgradeAllPlan(signal?: AbortSignal) {
    return this.request<UpgradeAll>('GET', '/api/v1/updates/all/plan', { signal, timeoutMs: 90_000 })
  }
  /** The running or the last upgrade of all; 404 before the first one. */
  upgradeAllRun(signal?: AbortSignal) {
    return this.request<UpgradeAll>('GET', '/api/v1/updates/all', { signal })
  }
  /** Starts the upgrade of all: the nodes, then the relay hosts, then this machine. */
  startUpgradeAll() {
    return this.request<UpgradeAll>('POST', '/api/v1/updates/all', { body: { confirm: true }, timeoutMs: 90_000 })
  }
  /** Cancels the targets of the upgrade of all that did not start yet. */
  cancelUpgradeAll() {
    return this.request<UpgradeAll>('POST', '/api/v1/updates/all/cancel')
  }
  /** Runs a failed or canceled target of the last upgrade of all again. */
  retryUpgradeAll(id: string) {
    return this.request<UpgradeAll>('POST', '/api/v1/updates/all/retry', { body: { id } })
  }
  /** True when the server answers GET /healthz. */
  async healthy(): Promise<boolean> {
    try {
      await this.request<string>('GET', '/healthz', { accept: 'text', timeoutMs: 3000, quiet401: true })
      return true
    } catch {
      return false
    }
  }

  // Node API through the hub

  node(nodeId: string, signal?: AbortSignal) {
    return this.request<NodeInfo>('GET', `${nodePath(nodeId)}/node`, { signal })
  }
  nodeDens(nodeId: string, signal?: AbortSignal) {
    return this.request<Den[]>('GET', `${nodePath(nodeId)}/dens`, { signal })
  }
  den(nodeId: string, id: string, signal?: AbortSignal) {
    return this.request<Den>('GET', denPath(nodeId, id), { signal })
  }
  createDen(nodeId: string, req: CreateDenRequest) {
    return this.request<Den>('POST', `${nodePath(nodeId)}/dens`, { body: req, timeoutMs: 120_000 })
  }
  deleteDen(nodeId: string, id: string) {
    return this.request<void>('DELETE', denPath(nodeId, id), { timeoutMs: LIFECYCLE_TIMEOUT_MS })
  }
  /**
   * Removes a den whose container is in another engine from Knoll only: nothing in an engine is deleted. It asks the
   * node for the feature den_forget first, because an older node would delete the den.
   */
  async forgetDen(nodeId: string, id: string) {
    const node = await this.node(nodeId)
    if (!hasFeature(node, 'den_forget')) {
      throw new Error(`The node ${node.name} needs Knoll v${FEATURE_SINCE.den_forget} or newer to remove a den from Knoll only`)
    }
    return this.request<void>('DELETE', `${denPath(nodeId, id)}?forget=true`, { timeoutMs: LIFECYCLE_TIMEOUT_MS })
  }
  startDen(nodeId: string, id: string) {
    return this.request<Den>('POST', `${denPath(nodeId, id)}/start`, { timeoutMs: LIFECYCLE_TIMEOUT_MS })
  }
  /** Stops a den. A den with delete_on_stop is deleted: the answer has deleted set. */
  stopDen(nodeId: string, id: string) {
    return this.request<Den>('POST', `${denPath(nodeId, id)}/stop`, { timeoutMs: LIFECYCLE_TIMEOUT_MS })
  }
  /** Stops and starts a den as one action: a den with delete_on_stop stays (node feature delete_on_stop). */
  restartDen(nodeId: string, id: string) {
    return this.request<Den>('POST', `${denPath(nodeId, id)}/restart`, { timeoutMs: LIFECYCLE_TIMEOUT_MS })
  }
  /** Changes the settings of a den (node feature delete_on_stop). */
  updateDen(nodeId: string, id: string, req: UpdateDenRequest) {
    return this.request<Den>('PATCH', denPath(nodeId, id), { body: req })
  }
  /** Replaces the attached team secrets. They apply on the next start. */
  setDenSecrets(nodeId: string, id: string, req: DenSecretsRequest) {
    return this.request<Den>('PUT', `${denPath(nodeId, id)}/secrets`, { body: req })
  }
  /** Puts one team secret into the running den (node feature secret_use). The answer never holds the value. */
  secretUse(nodeId: string, id: string, req: SecretUseRequest) {
    return this.request<SecretUseResult>('POST', `${denPath(nodeId, id)}/secrets/use`, { body: req, timeoutMs: 60_000 })
  }
  exec(nodeId: string, id: string, req: ExecRequest, signal?: AbortSignal) {
    const timeoutMs = req.timeout_sec ? (req.timeout_sec + 15) * 1000 : 0
    return this.request<ExecResult>('POST', `${denPath(nodeId, id)}/exec`, { body: req, signal, timeoutMs })
  }
  screenshot(nodeId: string, id: string) {
    return this.request<Blob>('GET', `${denPath(nodeId, id)}/screenshot`, { accept: 'blob' })
  }
  input(nodeId: string, id: string, req: InputRequest) {
    return this.request<InputResult | undefined>('POST', `${denPath(nodeId, id)}/input`, { body: req })
  }
  logs(nodeId: string, id: string, tail: number, signal?: AbortSignal) {
    return this.request<string>('GET', `${denPath(nodeId, id)}/logs?tail=${tail}`, { accept: 'text', signal })
  }

  // Den clone (node feature clone)

  /** What a clone of the den would copy: sizes, home volume, ports. */
  cloneSource(nodeId: string, id: string, signal?: AbortSignal) {
    return this.request<CloneSource>('GET', `${denPath(nodeId, id)}/clone/source`, { signal, timeoutMs: 60_000 })
  }
  /** The plan of the target node for a clone. It advises; cloneDen decides. */
  checkClone(nodeId: string, req: CloneCheckRequest, signal?: AbortSignal) {
    return this.request<ClonePlan>('POST', `${nodePath(nodeId)}/clones/check`, { body: req, signal, timeoutMs: 60_000 })
  }
  /** Starts the den_clone job on the source node. The clone is creating until the job ends. */
  cloneDen(nodeId: string, id: string, req: CloneRequest) {
    return this.request<CloneResponse>('POST', `${denPath(nodeId, id)}/clone`, { body: req, timeoutMs: 120_000 })
  }

  // Engines (shown as "runtimes" in the UI)

  async engines(nodeId: string, signal?: AbortSignal) {
    return (await this.request<Engine[] | null>('GET', `${nodePath(nodeId)}/engines`, { signal })) ?? []
  }
  engineAction(nodeId: string, engineId: string, req: EngineActionRequest) {
    return this.request<Engine>('POST', `${nodePath(nodeId)}/engines/${seg(engineId)}`, { body: req, timeoutMs: 60_000 })
  }

  // Knoll images and node preparation

  /** The knoll images of one engine; engine "" is the default engine. */
  async images(nodeId: string, engine = '', signal?: AbortSignal) {
    const q = engine ? `?engine=${seg(engine)}` : ''
    return (await this.request<ImageStatus[] | null>('GET', `${nodePath(nodeId)}/images${q}`, { signal })) ?? []
  }
  /** Prepare answers at once with status queued; poll images() or jobs() for progress. */
  imageAction(nodeId: string, kind: DenKind, req: ImageActionRequest) {
    return this.request<ImageStatus>('POST', `${nodePath(nodeId)}/images/${seg(kind)}`, { body: req, timeoutMs: 60_000 })
  }
  /** Queues the jobs of a prepare and answers at once with them. */
  async prepare(nodeId: string, req: PrepareRequest) {
    const res = await this.request<PrepareResponse>('POST', `${nodePath(nodeId)}/prepare`, { body: req, timeoutMs: 60_000 })
    return res?.jobs ?? []
  }

  /** Updates the node's Knoll: one app_update job; the node restarts into the new version. version: the newest that the caller knows. */
  upgradeNode(nodeId: string, version?: string) {
    return this.request<UpgradeResponse>('POST', `${nodePath(nodeId)}/upgrade`, { body: version ? { version } : {}, timeoutMs: 60_000 })
  }
  /** Sets up root access on the node (feature root_helper): its root steps then run without a password. */
  setupRootHelper(nodeId: string) {
    return this.request<unknown>('POST', `${nodePath(nodeId)}/root-helper/setup`, { timeoutMs: 120_000 })
  }

  // Jobs of a node

  async jobs(nodeId: string, signal?: AbortSignal) {
    return (await this.request<Job[] | null>('GET', `${nodePath(nodeId)}/jobs`, { signal })) ?? []
  }
  cancelJob(nodeId: string, id: string) {
    return this.request<Job>('DELETE', `${nodePath(nodeId)}/jobs/${seg(id)}`, { timeoutMs: 60_000 })
  }
  retryJob(nodeId: string, id: string) {
    return this.request<Job>('POST', `${nodePath(nodeId)}/jobs/${seg(id)}/retry`, { timeoutMs: 60_000 })
  }
  /** Where a node is shared, cut to what the caller may see. */
  nodeLinks(nodeId: string, signal?: AbortSignal) {
    return this.request<NodeLinks>('GET', `${nodePath(nodeId)}/links`, { signal })
  }
  /** Shares a node with another team through the node's own link API (the owner of its link, with a pairing code). */
  shareNode(nodeId: string, req: LinkRequest) {
    return this.request<NodeLink>('POST', `${nodePath(nodeId)}/links`, { body: req, timeoutMs: 60_000 })
  }
  unshareNode(nodeId: string, id: string) {
    return this.request<void>('DELETE', `${nodePath(nodeId)}/links/${seg(id)}`, { timeoutMs: 60_000 })
  }
}

const seg = encodeURIComponent
const densQuery = (ids: string[] | null) => (ids ? `?dens=${seg(ids.join(','))}` : '')

function nodePath(nodeId: string) {
  return `/api/v1/nodes/${seg(nodeId)}/api/v1`
}

/** API path of a den through the hub: /api/v1/nodes/{node}/api/v1/dens/{id}. */
export function denPath(nodeId: string, id: string) {
  return `${nodePath(nodeId)}/dens/${seg(id)}`
}

async function errorFromResponse(res: Response): Promise<ApiError> {
  let text = ''
  try {
    text = await res.text()
  } catch {
    // The body is optional for errors.
  }
  if (text) {
    try {
      const parsed: unknown = JSON.parse(text)
      const detail = (parsed as { error?: Record<string, unknown> } | null)?.error
      if (detail && typeof detail.message === 'string') {
        const code = typeof detail.code === 'string' && (ERROR_CODES as readonly string[]).includes(detail.code)
          ? (detail.code as ErrorCode)
          : codeForStatus(res.status)
        const str = (v: unknown) => (typeof v === 'string' && v ? v : undefined)
        return new ApiError(res.status, code, detail.message, {
          detail: str(detail.detail) as ErrorDetailKind | undefined,
          kind: str(detail.kind) as DenKind | undefined,
          engine: str(detail.engine),
          command: str(detail.command),
          needsToken: detail.needs_token === true || undefined,
          rootSetup: detail.root_setup === true || undefined,
          suggestedPort: typeof detail.suggested_port === 'number' && detail.suggested_port > 0 ? detail.suggested_port : undefined,
          permission: str(detail.permission),
        })
      }
    } catch {
      // Not JSON: use the text below.
    }
  }
  const message = text.trim().slice(0, 300) || res.statusText || `HTTP ${res.status}`
  return new ApiError(res.status, codeForStatus(res.status), message)
}

export function codeForStatus(status: number): ErrorCode {
  switch (status) {
    case 400:
    case 413:
    case 422:
      return 'bad_request'
    case 401:
      return 'unauthorized'
    case 403:
      return 'forbidden'
    case 404:
      return 'not_found'
    case 409:
      return 'conflict'
    case 429:
      return 'quota_exceeded'
    case 502:
    case 503:
    case 504:
      return 'unavailable'
    default:
      return status >= 400 && status < 500 ? 'bad_request' : 'internal'
  }
}
