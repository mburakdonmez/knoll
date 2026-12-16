import type { ApiClient } from './client.ts'
import type { ForwardBy, ForwardMode, ForwardState } from './forwards.ts'
import type { User } from './types.ts'

/** Where a forward accepts traffic for its target (internal/model/entrance.go). */
export type EntranceKind = 'machine' | 'den' | 'route' | 'relay_port' | 'connect'
export const ENTRANCE_KINDS: readonly EntranceKind[] = ['machine', 'den', 'route', 'relay_port', 'connect']

/** Who may use a relay entrance. */
export type AccessWho = 'team' | 'users' | 'link' | 'public'

/** Modes of the operator ceiling (EntranceSettings.modes). Who "users" counts as "team". */
export type EntranceMode = 'team' | 'link' | 'public' | 'port' | 'connect'
export const ENTRANCE_MODES: readonly EntranceMode[] = ['team', 'link', 'public', 'port', 'connect']

export interface EntranceAccess {
  who: AccessWho
  /** Request: ids or emails. Answer: ids. */
  users?: string[]
  /** Group ids. */
  groups?: string[]
  /** CIDRs; empty: every address. */
  allow_ips?: string[]
  expires_at?: string
  /** The relay moves expires_at to now + this on use. 0 or absent: no idle expiry. */
  idle_expiry_sec?: number
  /** Answer only: the secret URL, one time (after create or new_link). */
  link?: string
  /** PATCH only: make a new secret; the old link stops. */
  new_link?: boolean
}

export interface PathRewrite {
  /** RE2 syntax. */
  match: string
  replace: string
}

export type HeaderOpKind = 'add' | 'set' | 'remove'

export interface HeaderOp {
  op: HeaderOpKind
  name: string
  value: string
}

/** Options of a route. Answers fill every default. */
export interface RouteOptions {
  strip_prefix?: boolean
  add_prefix?: string
  rewrites?: PathRewrite[]
  /** "": the routes host. */
  host_header?: string
  origin_scheme?: 'http' | 'https'
  /** SNI; "": localhost. */
  origin_server_name?: string
  no_tls_verify?: boolean
  request_headers?: HeaderOp[]
  response_headers?: HeaderOp[]
  redirect_rewrite?: boolean
  cookie_path_rewrite?: boolean
  connect_timeout_sec?: number
  idle_timeout_sec?: number
  websocket?: boolean
  /** Absolute paths of the app (/assets/x, fetch('/api')) find the route. Needs strip_prefix. */
  path_fallback?: boolean
}

/** The defaults of RouteOptions (section 3 of the ports design). */
export const ROUTE_DEFAULTS: Required<Omit<RouteOptions, 'rewrites' | 'request_headers' | 'response_headers'>> = {
  strip_prefix: true,
  add_prefix: '',
  host_header: '',
  origin_scheme: 'http',
  origin_server_name: '',
  no_tls_verify: true,
  redirect_rewrite: true,
  cookie_path_rewrite: true,
  connect_timeout_sec: 30,
  idle_timeout_sec: 3600,
  websocket: true,
  path_fallback: true,
}

export type LimitKind = 'bandwidth' | 'connections' | 'requests'

/** The last time a team limit stopped traffic of the entrance. */
export interface EntranceLimitHit {
  kind: LimitKind
  at: string
  count: number
}

/** Limits of public and link entrances of a team. 0: no limit. */
export interface EntranceLimits {
  bandwidth_bps: number
  connections: number
  requests_per_min: number
}

/** One way into a target port of a den (GET /api/v1/entrances). */
export interface Entrance {
  /** Opaque: PATCH and DELETE /api/v1/entrances/{ref}. */
  ref: string
  id: string
  kind: EntranceKind
  /** Target node ref (hub) or node id (relay). */
  node: string
  den: string
  den_name?: string
  remote_port: number
  protocol: 'tcp' | 'udp'
  /** machine, den. */
  bind?: string
  /** machine: local port. den: port in the listen den. relay_port: relay port. */
  port?: number
  listen_node?: string
  listen_den?: string
  listen_den_name?: string
  team_id?: string
  /** route, relay_port, connect. */
  name?: string
  /** Route URL, tcp://host:port, udp://host:port, or "knoll connect <team>/<name>". */
  url?: string
  mode: ForwardMode
  state: ForwardState
  message?: string
  idle_timeout_sec: number
  /** TCP connections, or HTTP requests in flight. */
  connections: number
  /** UDP flows. */
  flows: number
  bytes_in: number
  bytes_out: number
  access?: EntranceAccess
  route?: RouteOptions
  limit?: EntranceLimitHit
  created_by: ForwardBy
  owner?: User
  owner_pid?: number
  created_at: string
}

/** Body of POST /api/v1/entrances. */
export interface EntranceRequest {
  kind: EntranceKind
  node: string
  den: string
  remote_port: number
  /** Absent: tcp. */
  protocol?: 'tcp' | 'udp'
  bind?: string
  /** 0 or absent: automatic. */
  port?: number
  listen_node?: string
  listen_den?: string
  name?: string
  /** Absent: ephemeral. */
  mode?: ForwardMode
  /** 0 or absent: the default of the protocol. */
  idle_timeout_sec?: number
  access?: EntranceAccess
  route?: RouteOptions
  created_by?: ForwardBy
  /** public and relay_port: the den name. */
  confirm?: string
  /** The one-click relay link of a port: a link route with an automatic name and an idle expiry of a day, reused for the same user and port. */
  quick?: boolean
}

/** Body of PATCH /api/v1/entrances/{ref}. An absent field keeps the value. */
export interface EntrancePatch {
  running?: boolean
  port?: number
  bind?: string
  mode?: ForwardMode
  idle_timeout_sec?: number
  access?: EntranceAccess
  route?: RouteOptions
  /** A change to public needs the den name. */
  confirm?: string
}

export interface EntranceListError {
  /** Node ref, or relay URL and team. */
  where: string
  name: string
  error: string
  needs_version?: string
}

export interface EntranceList {
  entrances: Entrance[]
  errors: EntranceListError[]
}

/** GET and PATCH /api/v1/admin/entrances of a relay. */
export interface EntranceSettings {
  /** The modes that apply now. */
  modes: EntranceMode[]
  /** The routes host that applies now; "": no routes. */
  routes_url: string
  /** The --routes-url flag. */
  routes_url_flag: string
  /** The form of routes_url: a host or a port for each route, or one shared origin (one team only). */
  routes_mode?: 'wildcard' | 'ports' | 'shared'
  /** The relay port range that applies now ("20000-20099"); "": no relay ports. */
  relay_ports: string
  relay_ports_flag: string
  /** Default limits of public and link entrances of every team. */
  limits: EntranceLimits
}

/** Body of PATCH /api/v1/admin/entrances. "" for routes_url or relay_ports clears the stored value: the flag applies. */
export interface EntranceSettingsRequest {
  modes?: EntranceMode[]
  routes_url?: string
  relay_ports?: string
  limits?: EntranceLimits
}

/** RelayInfo.entrances: what the operator allows. */
export interface RelayEntrances {
  modes: EntranceMode[]
  /** Routes can run now. */
  routes: boolean
  /** Why routes cannot run now: no routes URL, or one shared origin on a relay with several teams. */
  routes_off?: string
  /** The relay port range; absent: no relay ports. */
  relay_ports?: string
}

export interface EntranceFilter {
  node?: string
  /** Target den. */
  den?: string
  /** Den entrances that listen in this den. */
  listen_den?: string
  kind?: EntranceKind
  protocol?: 'tcp' | 'udp'
}

const seg = encodeURIComponent
const BASE = '/api/v1/entrances'

/** Local hub (feature entrances) or relay (feature routes). */
export async function listEntrances(client: ApiClient, filter: EntranceFilter = {}, signal?: AbortSignal): Promise<EntranceList> {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(filter)) if (v) q.set(k, v)
  const query = q.toString() ? `?${q.toString()}` : ''
  const list = await client.request<EntranceList | null>('GET', `${BASE}${query}`, { signal })
  return { entrances: list?.entrances ?? [], errors: list?.errors ?? [] }
}

/** Answers after the entrance listens. 409 port_in_use carries a suggested port. */
export function createEntrance(client: ApiClient, req: EntranceRequest) {
  return client.request<Entrance>('POST', BASE, { body: req, timeoutMs: 60_000 })
}

export function updateEntrance(client: ApiClient, ref: string, patch: EntrancePatch) {
  return client.request<Entrance>('PATCH', `${BASE}/${seg(ref)}`, { body: patch, timeoutMs: 60_000 })
}

export function removeEntrance(client: ApiClient, ref: string) {
  return client.request<void>('DELETE', `${BASE}/${seg(ref)}`, { accept: 'none', timeoutMs: 60_000 })
}
