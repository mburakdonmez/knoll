import type { ApiClient } from './client'

/** One forwarded TCP or UDP port of a den (GET .../dens/{id}/ports). */
export interface Port {
  port: number
  /** tcp or udp. */
  protocol: string
  name?: string
  /** Only HTTP ports answer on the HTTP proxy path and through port URLs. */
  http: boolean
  enabled: boolean
  /** Open tunnel and HTTP proxy connections, or UDP flows. */
  connections: number
  /** User id that added the port through a relay, or "local". */
  created_by?: string
  created_at: string
}

/** Body of PUT .../ports/{port}. An absent field keeps the current value. A new port starts enabled, not HTTP. */
export interface PortRequest {
  name?: string
  http?: boolean
  enabled?: boolean
}

/** A TCP or UDP port with a listening socket inside a running den (UDP with all). */
export interface ListeningPort {
  port: number
  protocol: string
  /** Bound address: 0.0.0.0, 127.0.0.1, ::, ... */
  address: string
  /** Command name of the owner, when the node can tell. */
  process?: string
}

/** Body of POST /api/v1/port-urls. `node` is the node ref, not escaped. */
export interface PortURLRequest {
  node: string
  den: string
  port: number
}

/** A link to the HTTP proxy of one den port. The URL carries a port token. */
export interface PortURL {
  url: string
  /** The link for a browser tab: its own origin on a local hub, else `url`. */
  browser_url: string
  expires_at: string
}

const seg = encodeURIComponent

function portsPath(nodeId: string, denId: string) {
  return `/api/v1/nodes/${seg(nodeId)}/api/v1/dens/${seg(denId)}`
}

export async function listPorts(client: ApiClient, nodeId: string, denId: string, signal?: AbortSignal) {
  return (await client.request<Port[] | null>('GET', `${portsPath(nodeId, denId)}/ports`, { signal })) ?? []
}

/** `?protocol=udp` for a UDP port: only for nodes with the feature udp (an old node takes it as TCP). */
function protocolQuery(protocol?: string) {
  return protocol === 'udp' ? '?protocol=udp' : ''
}

export function savePort(client: ApiClient, nodeId: string, denId: string, port: number, req: PortRequest, protocol?: string) {
  return client.request<Port>('PUT', `${portsPath(nodeId, denId)}/ports/${port}${protocolQuery(protocol)}`, { body: req })
}

export function removePort(client: ApiClient, nodeId: string, denId: string, port: number, protocol?: string) {
  return client.request<void>('DELETE', `${portsPath(nodeId, denId)}/ports/${port}${protocolQuery(protocol)}`, { accept: 'none' })
}

/** Answers 409 when the den does not run. `all` adds UDP sockets (node feature udp). */
export async function listListening(client: ApiClient, nodeId: string, denId: string, signal?: AbortSignal, all = false) {
  const q = all ? '?protocol=all' : ''
  return (await client.request<ListeningPort[] | null>('GET', `${portsPath(nodeId, denId)}/listening${q}`, { signal })) ?? []
}

/** Hub API of the local hub or the relay, like GET /api/v1/nodes. */
export function createPortURL(client: ApiClient, req: PortURLRequest) {
  return client.request<PortURL>('POST', '/api/v1/port-urls', { body: req })
}

/** The answer of the relay: a link through the relay. */
export interface RelayPortURL {
  url: string
  expires_at?: string
}

/**
 * Port URL through the relay, for a relay node ref `<profile>:<team id>:<node id>`.
 * A local hub calls the relay through the profile; a relay-served UI (no profile) calls its own API.
 */
export function createRelayPortURL(client: ApiClient, ref: RelayNodeRef, den: string, port: number) {
  const body: PortURLRequest = { node: ref.node, den, port }
  if (ref.profile === undefined) return client.request<RelayPortURL>('POST', '/api/v1/port-urls', { body })
  return client.request<RelayPortURL>('POST', `/api/v1/profiles/${seg(ref.profile)}/relay/api/v1/port-urls`, {
    body,
    headers: { 'X-Knoll-Team': ref.team },
    // A dead profile session must not send the local UI back to its boot page.
    quiet401: true,
  })
}

/** The parts of a relay node ref. `profile` is undefined in a relay-served UI. */
export interface RelayNodeRef {
  profile?: string
  team: string
  node: string
}

/** The parts of a node ref `<profile>:<team id>:<node id>` of a local hub; null for other refs. */
export function parseRelayRef(ref: string): RelayNodeRef | null {
  // The profile can hold ':' (a relay port): split from the right, as the hub does.
  const i = ref.lastIndexOf(':')
  const j = i > 0 ? ref.lastIndexOf(':', i - 1) : -1
  if (j <= 0) return null
  const team = ref.slice(j + 1, i)
  const node = ref.slice(i + 1)
  return team && node ? { profile: ref.slice(0, j), team, node } : null
}
