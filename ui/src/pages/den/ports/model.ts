import type { AccessWho, Entrance, EntranceKind, EntranceMode, RouteOptions } from '../../../api/entrances'
import { ROUTE_DEFAULTS } from '../../../api/entrances'
import type { Forward } from '../../../api/forwards'
import { DEFAULT_BIND } from '../../../api/forwards'
import type { NodeSummary, RelayInfo } from '../../../api/types'
import { can } from '../../../lib/allowed'
import { FEATURE_SINCE, HUB_FEATURE_SINCE, RELAY_FEATURE_SINCE, relayHasFeature } from '../../../lib/features'

export const KIND_LABEL: Record<EntranceKind, string> = {
  machine: 'This machine',
  den: 'Another den',
  route: 'Route',
  relay_port: 'Relay port',
  connect: 'Connect',
}

/** One sentence per kind: where the entrance listens. */
export const KIND_HELP: Record<EntranceKind, string> = {
  machine: 'A port on this machine. Apps here connect to it.',
  den: 'A port inside another den, on this node or on a node of the same relay team.',
  route: 'An HTTPS address of its own on the relay. HTTP and WebSocket only.',
  relay_port: 'A TCP or UDP port of the relay. Anyone on the internet can connect.',
  connect: 'Team members run knoll connect and get a local port, after they sign in.',
}

export const WHO_LABEL: Record<AccessWho, string> = {
  team: 'Team',
  users: 'Some members',
  link: 'Secret link',
  public: 'Public',
}

export const WHO_HELP: Record<AccessWho, string> = {
  team: 'Team members, after they sign in to the relay.',
  users: 'The members and groups that you pick, after they sign in.',
  link: 'Anyone with the secret link. The link shows one time.',
  public: 'Anyone on the internet. No sign-in.',
}

export const BY_LABEL: Record<string, string> = { ui: 'UI', cli: 'CLI', mcp: 'MCP' }

/** A limit hit shows for this long after limit.at. */
export const LIMIT_SHOW_MS = 60_000

/** Whether a gate allows something; reason says why not. */
export interface Gate {
  ok: boolean
  reason?: string
}

const OK: Gate = { ok: true }
const no = (reason: string): Gate => ({ ok: false, reason })

/** What the page knows about the hub, the node, the relay and the permissions. */
export interface PortsEnv {
  context: 'local' | 'relay'
  /** Local hub features. */
  hubForwards: boolean
  hubEntrances: boolean
  hubUDP: boolean
  node?: NodeSummary
  /** The relay of the target node is known (a team node, or the relay UI). */
  relay: boolean
  relayInfo?: RelayInfo | null
  relayError?: unknown
  /** den.allowed: absent on a local node (no checks). */
  allowed?: readonly string[]
}

export function nodeUDP(env: PortsEnv): boolean {
  return !!env.node && hasNode(env.node, 'udp')
}

function hasNode(node: NodeSummary, feature: string): boolean {
  const list = node.api_features
  return Array.isArray(list) && list.includes(feature)
}

function needsNode(env: PortsEnv, feature: string): Gate {
  if (!env.node || hasNode(env.node, feature)) return OK
  return no(`Needs Knoll v${FEATURE_SINCE[feature]} on ${env.node.name}`)
}

function relayGate(env: PortsEnv, feature: string): Gate {
  if (env.context === 'local' && !env.hubEntrances) return no(`Needs Knoll v${HUB_FEATURE_SINCE.entrances} on this machine`)
  if (!env.relay) return no('Needs a node of a relay team')
  if (env.relayError) return no('The relay does not answer')
  if (!env.relayInfo) return no('Loading the relay…')
  if (!relayHasFeature(env.relayInfo, feature)) return no(`Needs Knoll v${RELAY_FEATURE_SINCE[feature]} on the relay`)
  return OK
}

function modeOn(env: PortsEnv, mode: EntranceMode): boolean {
  return env.relayInfo?.entrances?.modes.includes(mode) ?? false
}

/** The mode of the operator ceiling and the permission that a Who of a route or connect entrance needs. */
export function whoNeeds(who: AccessWho): { mode: EntranceMode; action: string } {
  if (who === 'link') return { mode: 'link', action: 'expose.link' }
  if (who === 'public') return { mode: 'public', action: 'expose.public' }
  return { mode: 'team', action: 'expose.team' }
}

const MODE_TEXT: Record<EntranceMode, string> = { team: 'team access', link: 'secret links', public: 'public access', port: 'relay ports', connect: 'connect' }

function modeGate(env: PortsEnv, mode: EntranceMode): Gate {
  return modeOn(env, mode) ? OK : no(`The relay operator turned ${MODE_TEXT[mode]} off`)
}

function permGate(env: PortsEnv, action: string): Gate {
  return can(env.allowed, action) ? OK : no(`You need the permission ${action}`)
}

const first = (...gates: Gate[]): Gate => gates.find((g) => !g.ok) ?? OK

/** The Who choices of a kind. */
export function whoChoices(kind: EntranceKind): AccessWho[] {
  if (kind === 'route') return ['team', 'users', 'link', 'public']
  if (kind === 'connect') return ['team', 'users']
  if (kind === 'relay_port') return ['public']
  return []
}

/** Whether the user may set `who` on an entrance of `kind`. */
export function whoGate(env: PortsEnv, kind: EntranceKind, who: AccessWho): Gate {
  if (kind === 'relay_port') return first(modeGate(env, 'port'), permGate(env, 'expose.port'))
  const need = whoNeeds(who)
  return first(kind === 'connect' ? modeGate(env, 'connect') : OK, modeGate(env, need.mode), permGate(env, need.action))
}

/** Whether a kind tab of the Add dialog works, and why not. */
export function kindGate(env: PortsEnv, kind: EntranceKind): Gate {
  switch (kind) {
    case 'machine':
      if (env.context === 'relay') return no('Needs the Knoll app or knoll serve on this machine')
      if (!env.hubForwards) return no(`Needs Knoll v${HUB_FEATURE_SINCE.forwards} on this machine`)
      return permGate(env, 'forward')
    case 'den': {
      const side: Gate =
        env.context === 'local'
          ? env.hubEntrances
            ? OK
            : no(`Needs Knoll v${HUB_FEATURE_SINCE.entrances} on this machine`)
          : relayHasFeature(env.relayInfo, 'entrance_dial')
            ? OK
            : no(`Needs Knoll v${RELAY_FEATURE_SINCE.entrance_dial} on the relay`)
      return first(side, needsNode(env, 'entrances'), permGate(env, 'forward'))
    }
    case 'route': {
      const g = relayGate(env, 'routes')
      if (!g.ok) return g
      if (!env.relayInfo?.entrances?.routes) {
        const off = env.relayInfo?.entrances?.routes_off
        return no(off ? `Routes are off: ${off}` : 'The relay has no routes host: ask the operator to set one')
      }
      const whos = whoChoices('route').map((w) => whoGate(env, 'route', w))
      return whos.find((w) => w.ok) ?? whos[0]
    }
    case 'relay_port': {
      const g = relayGate(env, 'relay_ports')
      if (!g.ok) return g
      if (!env.relayInfo?.entrances?.relay_ports) return no('The relay has no relay port range: ask the operator to set one')
      return whoGate(env, 'relay_port', 'public')
    }
    case 'connect':
      return first(relayGate(env, 'connect'), whoGate(env, 'connect', 'team'))
  }
}

/** The protocols that a kind carries. */
export function kindProtocols(env: PortsEnv, kind: EntranceKind): ('tcp' | 'udp')[] {
  if (kind === 'route') return ['tcp']
  const udp = nodeUDP(env) && (kind !== 'machine' || env.hubUDP)
  return udp ? ['tcp', 'udp'] : ['tcp']
}

/** Anyone on the internet can reach it. */
export function isPublic(e: Pick<Entrance, 'kind' | 'access'>): boolean {
  return e.kind === 'relay_port' || e.access?.who === 'public'
}

/** The limit hit of e while it shows (60 s), else null. */
export function activeLimit(e: Pick<Entrance, 'limit'>, now = Date.now()) {
  if (!e.limit) return null
  const at = Date.parse(e.limit.at)
  return Number.isNaN(at) || now - at > LIMIT_SHOW_MS ? null : e.limit
}

/** The text of an entrance address, for its own row. `into`: the row is in "Ports into other dens". */
export function addressOf(e: Entrance, into = false): string {
  switch (e.kind) {
    case 'machine':
      return `${e.bind ?? DEFAULT_BIND}:${e.port ?? 0}`
    case 'den':
      return into ? `${e.bind ?? DEFAULT_BIND}:${e.port ?? 0}` : `${e.listen_den_name || e.listen_den || '?'}:${e.port ?? 0}`
    default:
      return e.url || e.name || e.id
  }
}

/** Live connections, or flows for UDP. */
export function liveOf(e: Pick<Entrance, 'protocol' | 'connections' | 'flows'>): number {
  return e.protocol === 'udp' ? (e.flows ?? 0) : e.connections
}

/** Whether the entrance runs or tries to run. */
export function started(e: Pick<Entrance, 'state'>): boolean {
  return e.state !== 'stopped' && e.state !== 'disabled'
}

/** A machine forward of a hub without /api/v1/entrances, as an entrance. */
export function fromForward(f: Forward): Entrance {
  return {
    ref: `m:${f.id}`,
    id: f.id,
    kind: 'machine',
    node: f.node,
    den: f.den,
    den_name: f.den_name,
    remote_port: f.remote_port,
    protocol: f.protocol === 'udp' ? 'udp' : 'tcp',
    bind: f.bind,
    port: f.local_port,
    mode: f.mode,
    state: f.state,
    message: f.message,
    idle_timeout_sec: 0,
    connections: f.connections,
    flows: f.flows ?? 0,
    bytes_in: f.bytes_in,
    bytes_out: f.bytes_out,
    created_by: f.created_by,
    owner_pid: f.owner_pid,
    created_at: f.created_at,
  }
}

/** The route options that differ from the defaults: the request sends only these. */
export function routeDiff(o: RouteOptions): RouteOptions | undefined {
  const out: RouteOptions = {}
  for (const [k, v] of Object.entries(ROUTE_DEFAULTS) as [keyof typeof ROUTE_DEFAULTS, unknown][]) {
    const cur = o[k]
    if (cur !== undefined && cur !== v) (out as Record<string, unknown>)[k] = cur
  }
  if (o.rewrites?.length) out.rewrites = o.rewrites
  if (o.request_headers?.length) out.request_headers = o.request_headers
  if (o.response_headers?.length) out.response_headers = o.response_headers
  return Object.keys(out).length ? out : undefined
}

/** CIDRs or addresses from a text with commas, spaces or new lines. */
export function parseIPs(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

/** An entrance name: 1 to 40 of a-z, 0-9 and -. */
export const NAME_RE = /^[a-z0-9-]{1,40}$/

/** A name from a den name and port that fits NAME_RE. */
export function suggestName(denName: string, port: number): string {
  const base = denName.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '') || 'app'
  return `${base.slice(0, 33)}-${port}`.replace(/-+/g, '-')
}

/** "2026-11-17T10:00" (datetime-local) from an ISO time, in local time. */
export function toLocalInput(iso: string | undefined): string {
  if (!iso) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())}T${pad(t.getHours())}:${pad(t.getMinutes())}`
}

/** An ISO time from a datetime-local value; undefined for "". */
export function fromLocalInput(v: string): string | undefined {
  if (!v) return undefined
  const t = new Date(v)
  return Number.isNaN(t.getTime()) ? undefined : t.toISOString()
}

/** The default Who of a kind: the first one that the user may set. */
export function defaultWho(env: PortsEnv, kind: EntranceKind): AccessWho {
  const choices = whoChoices(kind)
  return choices.find((w) => whoGate(env, kind, w).ok) ?? choices[0] ?? 'team'
}
