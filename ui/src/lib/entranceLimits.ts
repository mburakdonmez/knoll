// Entrance settings of a relay in forms: limits of public and link
// entrances, and the relay port range.

import type { EntranceLimits } from '../api/entrances.ts'

/** The UI shows bandwidth in MB/s: 1 MB is 1,000,000 bytes. */
const MB = 1_000_000

/** The text fields of a limits form. "" is no limit. */
export interface LimitsForm {
  /** MB/s. */
  bandwidth: string
  connections: string
  requests: string
}

export const NO_LIMITS: EntranceLimits = { bandwidth_bps: 0, connections: 0, requests_per_min: 0 }

const field = (n: number) => (n > 0 ? String(n) : '')

export function limitsForm(l: EntranceLimits | null | undefined): LimitsForm {
  const v = l ?? NO_LIMITS
  return { bandwidth: field(Math.round((v.bandwidth_bps / MB) * 1000) / 1000), connections: field(v.connections), requests: field(v.requests_per_min) }
}

function count(s: string, label: string, integer: boolean): number {
  const t = s.trim()
  if (t === '') return 0
  const n = Number(t)
  if (!Number.isFinite(n) || n < 0 || (integer && !Number.isInteger(n))) {
    throw new Error(`${label} must be ${integer ? 'a whole number' : 'a number'}, 0 or more (0 or empty: no limit)`)
  }
  return n
}

/** Checks the form and gives the limits. Throws an Error with a message for the user. */
export function parseLimits(f: LimitsForm): EntranceLimits {
  return {
    bandwidth_bps: Math.round(count(f.bandwidth, 'Bandwidth', false) * MB),
    connections: count(f.connections, 'Connections', true),
    requests_per_min: count(f.requests, 'Requests per minute', true),
  }
}

export function sameLimits(a: EntranceLimits, b: EntranceLimits): boolean {
  return a.bandwidth_bps === b.bandwidth_bps && a.connections === b.connections && a.requests_per_min === b.requests_per_min
}

/** For example "10 MB/s · 50 connections · 600 requests/min", or "No limits". */
export function describeLimits(l: EntranceLimits | null | undefined): string {
  const v = l ?? NO_LIMITS
  const parts: string[] = []
  if (v.bandwidth_bps > 0) parts.push(`${Math.round((v.bandwidth_bps / MB) * 1000) / 1000} MB/s`)
  if (v.connections > 0) parts.push(`${v.connections} connections`)
  if (v.requests_per_min > 0) parts.push(`${v.requests_per_min} requests/min`)
  return parts.length ? parts.join(' · ') : 'No limits'
}

/** Checks a relay port range "a-b" with 1 ≤ a ≤ b ≤ 65535. "" is valid: the flag applies. Gives the error, or null. */
export function portRangeError(s: string): string | null {
  const t = s.trim()
  if (t === '') return null
  const m = /^(\d{1,5})-(\d{1,5})$/.exec(t)
  const a = m ? Number(m[1]) : 0
  const b = m ? Number(m[2]) : 0
  if (!m || a < 1 || b > 65535 || a > b) return 'Write the port range as a-b, for example 20000-20099, with 1 ≤ a ≤ b ≤ 65535.'
  return null
}
