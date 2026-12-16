import type { ApiClient } from './client'
import type { MetricHistory, MetricsCurrent, MetricsList, ProcessList } from './types'

const seg = encodeURIComponent

/** The time range of a history request. `from` and `to` are unix seconds, `step` is seconds. */
export interface HistoryQuery {
  from: number
  to: number
  step: number
}

function metricsPath(nodeRef: string) {
  return `/api/v1/nodes/${seg(nodeRef)}/api/v1/metrics`
}

function historyQuery(q: HistoryQuery) {
  return `?from=${Math.floor(q.from)}&to=${Math.floor(q.to)}&step=${q.step}`
}

function withLists(h: MetricHistory): MetricHistory {
  return { ...h, points: h.points ?? [], notes: h.notes ?? [] }
}

/** GET /api/v1/metrics/current of a node: the node and every den in the scope of the caller. */
export async function nodeCurrent(client: ApiClient, nodeRef: string, signal?: AbortSignal): Promise<MetricsCurrent> {
  const c = await client.request<MetricsCurrent>('GET', `${metricsPath(nodeRef)}/current`, { signal })
  return { node: { ...c.node, engines: c.node.engines ?? [], notes: c.node.notes ?? [] }, dens: c.dens ?? [] }
}

/** GET /api/v1/metrics/node: the history of the node. */
export async function nodeHistory(client: ApiClient, nodeRef: string, q: HistoryQuery, signal?: AbortSignal) {
  return withLists(await client.request<MetricHistory>('GET', `${metricsPath(nodeRef)}/node${historyQuery(q)}`, { signal }))
}

/** GET /api/v1/metrics/dens/{id}: the history of a den. */
export async function denHistory(client: ApiClient, nodeRef: string, denId: string, q: HistoryQuery, signal?: AbortSignal) {
  return withLists(
    await client.request<MetricHistory>('GET', `${metricsPath(nodeRef)}/dens/${seg(denId)}${historyQuery(q)}`, { signal }),
  )
}

/** GET /api/v1/metrics/dens/{id}/processes. Needs "use". Answers 409 when the den does not run. */
export async function denProcesses(client: ApiClient, nodeRef: string, denId: string, limit = 20, signal?: AbortSignal) {
  const p = await client.request<ProcessList>('GET', `${metricsPath(nodeRef)}/dens/${seg(denId)}/processes?limit=${limit}`, {
    signal,
  })
  return { ...p, processes: p.processes ?? [] }
}

/** GET /api/v1/metrics/current of the hub or the relay: the usage of every node and den. */
export async function hubCurrent(client: ApiClient, signal?: AbortSignal): Promise<MetricsList> {
  const l = await client.request<MetricsList | null>('GET', '/api/v1/metrics/current', { signal })
  return { nodes: l?.nodes ?? [], dens: l?.dens ?? [], errors: l?.errors ?? [] }
}
