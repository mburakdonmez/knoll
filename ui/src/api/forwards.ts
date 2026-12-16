import type { ApiClient } from './client'

export type ForwardMode = 'persistent' | 'ephemeral'
export type ForwardState = 'listening' | 'stopped' | 'waiting' | 'disabled' | 'error'
export type ForwardBy = 'ui' | 'cli' | 'mcp'

/** The local address of a forward without one. */
export const DEFAULT_BIND = '127.0.0.1'
/** The local address that accepts connections from other devices. */
export const ALL_INTERFACES = '0.0.0.0'

/** A local port of this machine that the local hub forwards to a den port (GET /api/v1/local/forwards). */
export interface Forward {
  id: string
  /** Node ref, as in /api/v1/nodes/{ref} (not escaped). */
  node: string
  /** Den id. */
  den: string
  den_name?: string
  remote_port: number
  /** tcp or udp; absent from hubs older than 0.2.21 (tcp). */
  protocol?: string
  /** Local address: 127.0.0.1, 0.0.0.0, ... */
  bind: string
  local_port: number
  mode: ForwardMode
  state: ForwardState
  /** Why the forward waits, stopped on its own or failed. */
  message?: string
  /** Open connections now. */
  connections: number
  /** Open UDP flows now (hub feature udp). */
  flows?: number
  /** From the den, since the start of the hub. */
  bytes_in: number
  /** To the den. */
  bytes_out: number
  created_by: ForwardBy
  /** CLI and MCP ephemeral forwards: the process that owns the forward. */
  owner_pid?: number
  created_at: string
}

/** Body of POST /api/v1/local/forwards. */
export interface ForwardRequest {
  node: string
  den: string
  remote_port: number
  /** Absent: tcp. udp needs the hub feature udp and the node feature udp. */
  protocol?: string
  /** 0 or absent: the remote port when it is free, else the next free port. */
  local_port?: number
  /** Absent: 127.0.0.1. */
  bind?: string
  /** Absent: ephemeral. */
  mode?: ForwardMode
  created_by?: ForwardBy
}

/** Body of PATCH /api/v1/local/forwards/{id}. local_port and bind change only while the forward is stopped. */
export interface ForwardPatch {
  /** True starts the forward. False stops it: a stopped ephemeral forward is removed. */
  running?: boolean
  local_port?: number
  bind?: string
  mode?: ForwardMode
}

const seg = encodeURIComponent
const BASE = '/api/v1/local/forwards'

/** Local hub only. `node` and `den` filter the list. */
export async function listForwards(client: ApiClient, filter: { node?: string; den?: string } = {}, signal?: AbortSignal) {
  const q = new URLSearchParams()
  if (filter.node) q.set('node', filter.node)
  if (filter.den) q.set('den', filter.den)
  const query = q.toString() ? `?${q.toString()}` : ''
  return (await client.request<Forward[] | null>('GET', `${BASE}${query}`, { signal })) ?? []
}

/** Answers after the listen worked. 409 port_in_use carries a suggested port. */
export function createForward(client: ApiClient, req: ForwardRequest) {
  return client.request<Forward>('POST', BASE, { body: req, timeoutMs: 60_000 })
}

export function updateForward(client: ApiClient, id: string, patch: ForwardPatch) {
  return client.request<Forward>('PATCH', `${BASE}/${seg(id)}`, { body: patch, timeoutMs: 60_000 })
}

export function removeForward(client: ApiClient, id: string) {
  return client.request<void>('DELETE', `${BASE}/${seg(id)}`, { accept: 'none' })
}
