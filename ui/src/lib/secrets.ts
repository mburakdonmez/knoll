// Team secrets: values from files and the generator, expiry state, and the
// rows of secrets that a den gets (create dialog and den page).

import type { NodeSummary, RelayInfo, Secret, SecretAuditAction, SecretEncoding, SecretRef } from '../api/types'
import { hasFeature, relayHasFeature } from './features'
import { SECRET_NAME_RE, TAG_RE } from './rules'

/** Bytes of one value (internal/model SecretMaxValue). */
export const SECRET_MAX_VALUE = 64 << 10
/** Secrets on one den (SecretMaxRefs). */
export const SECRET_MAX_REFS = 64
/** Seconds that a revealed value stays on the screen. */
export const REVEAL_SECONDS = 30
/** An expiry closer than this many days shows a warning. */
export const EXPIRY_WARN_DAYS = 14

const MAX_TAGS = 16

export const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/

/** URL-safe base64 without padding. */
export function base64Url(bytes: Uint8Array): string {
  return bytesToBase64(bytes).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function bytesToBase64(bytes: Uint8Array): string {
  let s = ''
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(s)
}

/** A random value: `size` bytes from crypto.getRandomValues, URL-safe base64. */
export function generateSecret(size = 32): string {
  const bytes = new Uint8Array(size)
  crypto.getRandomValues(bytes)
  const out = base64Url(bytes)
  bytes.fill(0)
  return out
}

/** Text is valid UTF-8 without NUL. Everything else goes as base64. */
export function bytesToValue(bytes: Uint8Array): { value: string; encoding: SecretEncoding } {
  if (!bytes.includes(0)) {
    try {
      return { value: new TextDecoder('utf-8', { fatal: true }).decode(bytes), encoding: 'text' }
    } catch {
      // Not UTF-8: binary.
    }
  }
  return { value: bytesToBase64(bytes), encoding: 'base64' }
}

/** Reads an uploaded file as a value. Throws when the file is too large. */
export async function fileToValue(file: Blob): Promise<{ value: string; encoding: SecretEncoding; size: number }> {
  if (file.size > SECRET_MAX_VALUE) throw new Error(`A secret has at most ${SECRET_MAX_VALUE / 1024} KB. This file has ${Math.ceil(file.size / 1024)} KB.`)
  const bytes = new Uint8Array(await file.arrayBuffer())
  const out = { ...bytesToValue(bytes), size: bytes.length }
  bytes.fill(0)
  return out
}

/** Bytes of a value as the relay counts them. */
export function valueSize(value: string, encoding: SecretEncoding): number {
  if (encoding === 'base64') {
    const clean = value.replace(/\s/g, '')
    return Math.floor((clean.length * 3) / 4) - (clean.endsWith('==') ? 2 : clean.endsWith('=') ? 1 : 0)
  }
  return new TextEncoder().encode(value).length
}

export type ExpiryState = 'none' | 'ok' | 'soon' | 'past'

export function expiryState(expiresAt: string | undefined, now = Date.now()): ExpiryState {
  if (!expiresAt) return 'none'
  const t = Date.parse(expiresAt)
  if (Number.isNaN(t)) return 'none'
  if (t <= now) return 'past'
  return t - now <= EXPIRY_WARN_DAYS * 864e5 ? 'soon' : 'ok'
}

/** "2027-01-01" from an RFC 3339 time, in local time, for <input type="date">. */
export function dateInput(iso: string | undefined): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** The start of a local date ("2027-01-01") as RFC 3339; "" for an empty field. */
export function dateToIso(date: string): string {
  if (!date) return ''
  const [y, m, d] = date.split('-').map(Number)
  return new Date(y, m - 1, d).toISOString()
}

export function canSecret(s: Pick<Secret, 'allowed'>, action: string): boolean {
  return (s.allowed ?? []).includes(action)
}

/** Why a den on this node cannot get secrets, or null when it can. */
export interface SecretsGate {
  reason: string
  /** The Knoll version that the node or the relay needs. */
  needs?: 'node' | 'relay'
}

/**
 * The secret store of the relay is set up and waits for the passphrase of the
 * operator. Relays from 0.2.17 tell everyone (locked). Older relays tell only
 * the operator (health).
 */
export function secretsLocked(info: Pick<RelayInfo, 'secrets'> | null | undefined): boolean {
  return !!info?.secrets && (info.secrets.locked === true || info.secrets.health === 'locked')
}

/**
 * Secrets come from a team on a relay: a local node has none. The node and
 * the relay must both have the feature, and the relay must have it on.
 */
export function secretsGate(
  node: (Pick<NodeSummary, 'via' | 'team_id'> & { version?: string; api_features?: string[] | null }) | undefined,
  linked: boolean,
  info: Pick<RelayInfo, 'version' | 'api_features' | 'secrets'> | null | undefined,
): SecretsGate | null {
  if (!node || node.via === 'local' || !linked) return { reason: 'Secrets need a team on a relay.' }
  if (!hasFeature(node, 'secrets')) return { reason: 'This node cannot get secrets.', needs: 'node' }
  if (!info) return { reason: 'Loading the relay…' }
  if (!relayHasFeature(info, 'secrets')) return { reason: 'This relay has no secrets.', needs: 'relay' }
  if (secretsLocked(info)) return { reason: 'Secrets are locked on this relay. The relay operator unlocks them in the relay settings.' }
  if (info.secrets && !info.secrets.enabled) return { reason: 'Secrets are off on this relay. Ask the relay operator.' }
  return null
}

/** One row of the secrets editor of a den. */
export interface SecretRow {
  secret: string
  /** 0: the current version at each start. */
  version: number
  target: 'env' | 'file'
  /** The variable or the file name. */
  name: string
}

/** "db-password" → "DB_PASSWORD". */
export function defaultEnvName(secret: string): string {
  const s = secret.toUpperCase().replace(/[^A-Z0-9_]/g, '_')
  const name = /^[A-Z_]/.test(s) ? s : `S_${s}`
  return name.startsWith('KNOLL_') ? `S_${name}` : name.slice(0, 128)
}

export function newRow(secret: string): SecretRow {
  return { secret, version: 0, target: 'env', name: secret ? defaultEnvName(secret) : '' }
}

export function rowsFromRefs(refs: readonly SecretRef[] | undefined): SecretRow[] {
  return (refs ?? []).map((r) => ({
    secret: r.secret,
    version: r.version ?? 0,
    target: r.file ? 'file' : 'env',
    name: r.file ?? r.env ?? '',
  }))
}

export function refsFromRows(rows: readonly SecretRow[]): SecretRef[] {
  return rows.map((r) => {
    const ref: SecretRef = { secret: r.secret }
    if (r.version > 0) ref.version = r.version
    if (r.target === 'env') ref.env = r.name.trim()
    else ref.file = r.name.trim()
    return ref
  })
}

/** The first problem of the rows as a sentence, or null. Same checks as the relay. */
export function checkRows(rows: readonly SecretRow[]): string | null {
  if (rows.length > SECRET_MAX_REFS) return `A den has at most ${SECRET_MAX_REFS} secrets.`
  const envs = new Set<string>()
  const files = new Set<string>()
  for (const r of rows) {
    if (!r.secret) return 'Select a secret in each row.'
    const name = r.name.trim()
    if (r.target === 'env') {
      if (!ENV_NAME_RE.test(name)) return `"${name}" is not a valid variable name. Use letters, digits and "_", not a digit first.`
      if (name.startsWith('KNOLL_')) return `${name}: names that start with KNOLL_ are for Knoll.`
      if (envs.has(name)) return `The variable ${name} is in two rows.`
      envs.add(name)
    } else {
      if (!SECRET_NAME_RE.test(name)) return `"${name}" is not a valid file name. Use letters, digits, "_", "." and "-".`
      if (files.has(name)) return `The file ${name} is in two rows.`
      files.add(name)
    }
  }
  return null
}

/** Where a ref goes, for example "env DB_PASSWORD" or "file /run/knoll/secrets/tls.key". */
export function refTarget(r: SecretRef): string {
  return r.file ? `file /run/knoll/secrets/${r.file}` : `env ${r.env ?? ''}`
}

export function refVersion(r: Pick<SecretRef, 'version'>): string {
  return r.version ? `version ${r.version}` : 'current version'
}

/** "a, b c" → ["a", "b", "c"]. Throws on a bad tag. */
export function parseTags(text: string): string[] {
  const tags = [...new Set(text.split(/[\s,]+/).map((t) => t.trim().toLowerCase()).filter(Boolean))]
  for (const t of tags) if (!TAG_RE.test(t)) throw new Error(`"${t}" is not a valid tag. A tag has 1 to 32 characters: lowercase letters, digits and "-".`)
  if (tags.length > MAX_TAGS) throw new Error(`At most ${MAX_TAGS} tags.`)
  return tags
}

/** One piece of an audit detail: text, or a user that a `user:<id>` token names. */
export type AuditPart = string | { id: string; email: string; name: string; deleted: boolean }

/**
 * Splits an audit detail and replaces each `user:<id>` with the member it
 * names. An id that is not a member any more becomes a deleted user.
 */
export function auditDetailParts(detail: string, members: { user: { id: string; email: string; name?: string } }[]): AuditPart[] {
  const byId = new Map(members.map((m) => [m.user.id, m.user]))
  const out: AuditPart[] = []
  let last = 0
  for (const m of detail.matchAll(/user:([0-9a-f]{8,64})/g)) {
    if (m.index! > last) out.push(detail.slice(last, m.index))
    const u = byId.get(m[1])
    out.push(u ? { id: u.id, email: u.email, name: u.name ?? '', deleted: false } : { id: m[1], email: '', name: '', deleted: true })
    last = m.index! + m[0].length
  }
  if (last < detail.length) out.push(detail.slice(last))
  return out
}

/** Short words for each audit action. The raw action shows on hover. An action of a newer relay shows as it is. */
export const AUDIT_LABELS: Partial<Record<SecretAuditAction, string>> = {
  create: 'Created',
  update: 'Changed',
  version: 'New version',
  restore: 'Restored',
  reveal: 'Revealed',
  use: 'Used at start',
  use_denied: 'Use denied',
  delete: 'Deleted',
  attach: 'Attached',
  rule_add: 'Rule added',
  rule_change: 'Rule changed',
  rule_remove: 'Rule removed',
  use_clipboard: 'To clipboard',
  use_file: 'To file',
  use_type: 'Typed',
  otp_show: 'Showed code',
}

// Secret use in a running den (node and relay feature secret_use).

/** The default file of the file action: this prefix and the secret name (SecretUseFilePrefix). */
export const SECRET_USE_PREFIX = '/tmp/knoll-secret-'
/** The memory file system of a den for secret files. */
export const SECRET_RUN_DIR = '/run/knoll/secrets/'
const SECRET_USE_MAX_PATH = 256
/** The relay answers 409 with this text for a den without a relay. */
export const LOCAL_DEN_SECRETS = 'Secrets come from a team on a relay. This den is local.'

export function defaultUsePath(secret: string): string {
  return SECRET_USE_PREFIX + secret
}

/** "db-password" → "DB_PASSWORD", "1key" → "_1KEY": the variable of the shell snippet. */
export function secretVarName(secret: string): string {
  const s = secret.toUpperCase().replace(/[^A-Z0-9_]/g, '_')
  return /^[0-9]/.test(s) ? `_${s}` : s
}

/** The shell line that reads a secret file into a variable. */
export function exportSnippet(secret: string, path: string): string {
  return `export ${secretVarName(secret)}="$(cat ${path})"`
}

/** The problem of a typed file path as a sentence, or null. Same rules as the node. */
export function checkUsePath(path: string): string | null {
  const p = path.trim()
  if (!p.startsWith('/')) return 'Type an absolute path, for example /tmp/db-password.'
  if (new TextEncoder().encode(p).length > SECRET_USE_MAX_PATH) return `A path has at most ${SECRET_USE_MAX_PATH} bytes.`
  if (p.split('/').some((x) => x === '..' || x === '.')) return 'A path cannot contain "." or "..".'
  if (p.endsWith('/')) return 'Type the path of a file, not of a folder.'
  if (p.startsWith(SECRET_RUN_DIR)) {
    return SECRET_NAME_RE.test(p.slice(SECRET_RUN_DIR.length)) ? null : `In ${SECRET_RUN_DIR} use a file name of letters, digits, "_", "." and "-".`
  }
  if (p.startsWith('/tmp/') || p.startsWith('/home/knoll/')) return null
  return `Use a path in /tmp/, in /home/knoll/ or in ${SECRET_RUN_DIR}.`
}

/** The page of one secret. `relay` is the profile name on a local hub, "relay" in the relay web UI. */
export function secretHref(relay: string, team: string, name: string): string {
  return `/secrets/${encodeURIComponent(relay)}/${encodeURIComponent(team)}/${encodeURIComponent(name)}`
}

/** The <relay> segment of secretHref for an API: its profile, or "relay". */
export const RELAY_SEGMENT = 'relay'

/** Filters of the Secrets page, kept in the query string. `team` is "<relay>|<team id>". */
export interface SecretFilters {
  q: string
  team: string
  tag: string
}

const SECRET_FILTER_KEYS = ['q', 'team', 'tag'] as const

export function parseSecretFilters(search: string): SecretFilters {
  const p = new URLSearchParams(search)
  return { q: p.get('q') ?? '', team: p.get('team') ?? '', tag: p.get('tag') ?? '' }
}

/** The query string of filters, without "?"; empty values are left out. */
export function secretFiltersQuery(f: SecretFilters): string {
  const p = new URLSearchParams()
  for (const k of SECRET_FILTER_KEYS) if (f[k]) p.set(k, f[k])
  return p.toString()
}

/** The value of the team filter for a team of a relay. */
export function teamFilterKey(relay: string, team: string): string {
  return `${relay}|${team}`
}

const STORE_CHANGED = 'knoll:secrets-store-changed'

/** Tells the locked-secrets banner that a secret store changed (unlock, lock, store choice). */
export function announceSecretsStore() {
  window.dispatchEvent(new Event(STORE_CHANGED))
}

/** Runs fn after announceSecretsStore. Returns the function that stops it. */
export function onSecretsStoreChange(fn: () => void): () => void {
  window.addEventListener(STORE_CHANGED, fn)
  return () => window.removeEventListener(STORE_CHANGED, fn)
}
