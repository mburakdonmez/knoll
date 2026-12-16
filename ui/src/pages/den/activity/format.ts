import type { ActivityActor, ActivityEstimate, ActivityEvent, ActivityGroup, ActivitySettings } from '../../../api/types'

/** The short warning of detailed mode, without a measured estimate. */
export const DETAILED_WARNING = 'Detailed mode stores typed text and uses more disk. Passwords typed in the den are stored too.'

const mbText = (n: number) => (n >= 10 ? String(Math.round(n)) : n.toFixed(1))

/** The measured disk use of detailed mode, or null when the node has no estimate. */
export function estimateText(e: ActivityEstimate | undefined): string | null {
  if (!e || (!e.desktop_mb_per_hour && !e.terminal_mb_per_hour)) return null
  return `About ${mbText(e.desktop_mb_per_hour)} MB per hour of desktop use and ${mbText(e.terminal_mb_per_hour)} MB per hour of terminal use.`
}

/** How long detailed entries stay and the cap. */
export function detailedLimitText(s: ActivitySettings): string {
  return `Detailed entries stay ${s.detailed_retention_days} days, up to ${s.detailed_max_mb} MB. At the cap, detailed logging pauses.`
}

/** How long basic entries stay and the cap. */
export function basicLimitText(s: ActivitySettings): string {
  return `Basic entries stay ${s.basic_retention_days} days, up to ${s.basic_max_mb} MB. At the cap, the oldest go first.`
}

export const MB = 1024 * 1024

export const GROUP_LABELS: Record<ActivityGroup, string> = {
  lifecycle: 'Lifecycle',
  commands: 'Commands',
  files: 'Files',
  ports: 'Ports',
  display: 'Display',
  secrets: 'Secrets',
  input: 'Input',
  log: 'Log',
}

/** Fill level of a size bar: ok, warn from 80 %, full at the cap. */
export function sizeLevel(used: number, cap: number): 'ok' | 'warn' | 'full' {
  if (cap <= 0) return 'ok'
  const pct = used / cap
  return pct >= 1 ? 'full' : pct >= 0.8 ? 'warn' : 'ok'
}

/** "12.3 MB" with one decimal; small values in KB. */
export function megabytes(n: number): string {
  if (n < MB) return `${Math.round(n / 1024)} KB`
  return `${(n / MB).toFixed(1)} MB`
}

/** Up to two letters for the avatar of an actor. */
export function actorInitials(a: ActivityActor): string {
  if (a.kind === 'node') return 'N'
  if (a.kind === 'relay') return 'R'
  const base = a.email ? a.email.split('@')[0] : a.kind === 'local' ? 'Local' : a.label
  return (base.replace(/[^A-Za-z0-9]/g, '').slice(0, 2) || '?').toUpperCase()
}

/** The tooltip of an actor: label, email, token, client and agent. */
export function actorTitle(a: ActivityActor): string {
  const parts = [a.label]
  if (a.email && !a.label.includes(a.email)) parts.push(a.email)
  if (a.token) parts.push(`token ${a.token}`)
  if (a.client) parts.push(`client ${a.client}`)
  if (a.agent) parts.push(`agent ${a.agent}`)
  return parts.join(' · ')
}

/** A detail value as one line of text. */
export function detailText(v: unknown): string {
  if (v === null || v === undefined) return ''
  if (typeof v === 'string') return v
  if (typeof v === 'number' || typeof v === 'boolean') return String(v)
  return JSON.stringify(v)
}

/** Key and value rows of the details expander. */
export function detailRows(e: ActivityEvent): [string, string][] {
  const rows: [string, string][] = [
    ['Action', e.action],
    ['Entry', `#${e.seq}`],
  ]
  const add = (k: string, v: string | undefined) => {
    if (v) rows.push([k, v])
  }
  add('Target', e.target)
  add('Via', e.via)
  add('Relay', e.relay)
  add('IP', e.ip)
  add('Request id', e.request_id)
  add('Session', e.session)
  add('Error', e.error)
  for (const [k, v] of Object.entries(e.details ?? {})) {
    // Display input items show in the session view.
    if (e.action === 'display.input' && k === 'items') continue
    rows.push([k, detailText(v)])
  }
  add('Hash', e.hash)
  return rows
}

/** One display input item: [t_ms, kind, ...]. */
export type InputItem = [number, string, ...(string | number)[]]

export type InputKind = 'key' | 'click' | 'release' | 'move' | 'scroll'

const ITEM_KINDS: Record<string, InputKind> = { k: 'key', c: 'click', u: 'release', m: 'move', s: 'scroll' }

/** A display input item at its absolute time. */
export interface TimedInput {
  at: number
  kind: InputKind
  text: string
}

/** Expands the `items` of display.input entries, oldest first. */
export function displayInputs(events: readonly ActivityEvent[]): TimedInput[] {
  const out: TimedInput[] = []
  for (const e of events) {
    if (e.action !== 'display.input') continue
    const base = Date.parse(e.time)
    const items = e.details?.items
    if (!Array.isArray(items)) continue
    for (const raw of items) {
      if (!Array.isArray(raw) || typeof raw[0] !== 'number') continue
      const [t, code, ...rest] = raw as InputItem
      const kind = ITEM_KINDS[code]
      if (!kind) continue
      out.push({ at: base + t, kind, text: inputText(kind, rest) })
    }
  }
  return out.sort((a, b) => a.at - b.at)
}

function inputText(kind: InputKind, rest: (string | number)[]): string {
  switch (kind) {
    case 'key':
      return `Key ${rest[0]}`
    case 'click':
      return `Press ${rest[0]} at ${rest[1]}, ${rest[2]}`
    case 'release':
      return `Release ${rest[0]} at ${rest[1]}, ${rest[2]}`
    case 'move':
      return `Move to ${rest[0]}, ${rest[1]}`
    case 'scroll':
      return `Scroll ${rest[0]} at ${rest[1]}, ${rest[2]}`
  }
}

/** "+1:05.3" from the start of a session. */
export function offset(ms: number): string {
  const s = Math.max(0, ms) / 1000
  const m = Math.floor(s / 60)
  return `+${m}:${(s - m * 60).toFixed(1).padStart(4, '0')}`
}
