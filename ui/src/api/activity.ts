// The activity log of a den (see internal/model/activity.go).
// Node endpoints go through the hub: /api/v1/nodes/{ref}/api/v1/...

import { denPath, type ApiClient } from './client'
import type { ActivityPage, ActivitySettings, ActivitySettingsRequest, ActivityStatus, ActivityVerify, SavedFile } from './types'

const seg = encodeURIComponent

/** The node defaults when GET /api/v1/activity/defaults does not answer. */
export const ACTIVITY_DEFAULTS: ActivitySettings = {
  mode: 'basic',
  basic_retention_days: 30,
  basic_max_mb: 50,
  detailed_retention_days: 7,
  detailed_max_mb: 1024,
}

/** Filters and cursors of GET .../activity. */
export interface ActivityQuery {
  before?: number
  after?: number
  limit?: number
  since?: string
  until?: string
  group?: readonly string[]
  actor?: string
  q?: string
  session?: string
  /** Include detailed entries (needs manage). */
  detailed?: boolean
  /** Long poll in seconds (0–30, with `after`). */
  wait?: number
}

export type ActivityFormat = 'jsonl' | 'csv'

function activityPath(nodeRef: string, denId: string) {
  return `${denPath(nodeRef, denId)}/activity`
}

/** The query string of an activity request, "" without values. */
export function activityQuery(q: ActivityQuery): string {
  const p = new URLSearchParams()
  const set = (k: string, v: string | number | undefined) => {
    if (v !== undefined && v !== '') p.set(k, String(v))
  }
  set('before', q.before)
  set('after', q.after)
  set('limit', q.limit)
  set('since', q.since)
  set('until', q.until)
  if (q.group?.length) p.set('group', q.group.join(','))
  set('actor', q.actor)
  set('q', q.q)
  set('session', q.session)
  if (q.detailed) p.set('detailed', '1')
  set('wait', q.wait)
  const s = p.toString()
  return s ? `?${s}` : ''
}

/** Entries newest first. With `wait` the call answers when newer entries exist or the wait ends. */
export async function listActivity(client: ApiClient, nodeRef: string, denId: string, q: ActivityQuery, signal?: AbortSignal) {
  const timeoutMs = q.wait ? (q.wait + 15) * 1000 : undefined
  const page = await client.request<ActivityPage>('GET', activityPath(nodeRef, denId) + activityQuery(q), { signal, timeoutMs })
  return { ...page, events: page?.events ?? [] }
}

export function activityStatus(client: ApiClient, nodeRef: string, denId: string, signal?: AbortSignal) {
  return client.request<ActivityStatus>('GET', `${activityPath(nodeRef, denId)}/status`, { signal })
}

/** Needs manage on the den. */
export function saveActivitySettings(client: ApiClient, nodeRef: string, denId: string, req: ActivitySettingsRequest) {
  return client.request<ActivityStatus>('PUT', `${activityPath(nodeRef, denId)}/settings`, { body: req })
}

/** Checks the hash chains of the log. */
export async function verifyActivity(client: ApiClient, nodeRef: string, denId: string) {
  const v = await client.request<ActivityVerify>('GET', `${activityPath(nodeRef, denId)}/verify`, { timeoutMs: 120_000 })
  return { ...v, chains: v.chains ?? [] }
}

/** Deletes every entry except the log entries. `confirm` must be the den name. Needs manage. */
export function deleteActivity(client: ApiClient, nodeRef: string, denId: string, confirm: string) {
  return client.request<ActivityStatus>('POST', `${activityPath(nodeRef, denId)}/delete`, { body: { confirm }, timeoutMs: 60_000 })
}

/** Starts the export, oldest first; the body streams. */
export function exportActivityResponse(client: ApiClient, nodeRef: string, denId: string, format: ActivityFormat, detailed: boolean) {
  const q = new URLSearchParams({ format })
  if (detailed) q.set('detailed', '1')
  return client.response('GET', `${activityPath(nodeRef, denId)}/export?${q}`, { accept: 'blob', timeoutMs: 0 })
}

/** The node defaults for new dens. */
export function activityDefaults(client: ApiClient, nodeRef: string, signal?: AbortSignal) {
  return client.request<ActivitySettings>('GET', `/api/v1/nodes/${seg(nodeRef)}/api/v1/activity/defaults`, { signal })
}

/** Local hub only: writes the export to a file on this machine. */
export function exportActivityToLocal(
  client: ApiClient,
  req: { node: string; den: string; format: ActivityFormat; detailed: boolean; path: string },
) {
  return client.request<SavedFile>('POST', '/api/v1/local/activity-exports', { body: req, timeoutMs: 0 })
}
