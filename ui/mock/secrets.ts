import type {
  Role,
  Rule,
  RuleRequest,
  Secret,
  SecretAccess,
  SecretAuditEntry,
  SecretAuditAction,
  SecretCreateRequest,
  SecretEncoding,
  SecretKind,
  SecretOTP,
  SecretUseAction,
  SecretUseValue,
  SecretRef,
  SecretUpdateRequest,
  SecretVersion,
  TeamSettings,
  TOTPInfo,
  User,
} from '../src/api/types.ts'
import { createHmac } from 'node:crypto'
import { SECRET_ACTIONS } from '../src/api/types.ts'
import { SECRET_NAME_RE, TAG_RE } from '../src/lib/rules.ts'
import { decodeSeed, parseTOTP } from '../src/lib/totp.ts'
import { subjectMatches, type Caller } from './authz.ts'
import { HttpError } from './engines.ts'
import { hex } from './nodes.ts'
import { MockSecretsStore } from './secretsStore.ts'

// Team secrets of the mock relay: values in memory (never in list answers),
// versions, per-secret rules and the audit log. A small copy of the relay
// rules in internal/relay; the real code is Go.

const MAX_VALUE = 64 << 10
const KEEP = 10
const DEFAULT_ACTIONS = ['list', 'use']
const ENV_RE = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/

interface Version {
  version: number
  value: Buffer
  created_at: string
  created_by: string
  /** totp: value is the normalized otpauth URI. Absent: plain. */
  totp?: TOTPInfo
}

interface Row {
  id: string
  name: string
  description: string
  tags: string[]
  versions: Version[]
  expires_at?: string
  created_at: string
  created_by: string
  updated_at: string
  updated_by: string
}

/** What the secrets need from the relay team. */
export interface SecretsTeam {
  id: string
  settings: TeamSettings
  rules: Rule[]
  members: Map<string, { role: Role }>
  groups: { id: string; members: string[] }[]
}

export class MockSecrets {
  private readonly teams = new Map<string, Row[]>()
  private readonly audit: SecretAuditEntry[] = []
  private nextAudit = 1

  private readonly userOf: (id: string) => User | undefined
  /** The master key store and its operator endpoints (/api/v1/admin/secrets…). */
  readonly store = new MockSecretsStore(() => {
    const rows = [...this.teams.values()].flat()
    return { secrets: rows.length, versions: rows.reduce((n, r) => n + r.versions.length, 0) }
  })

  constructor(userOf: (id: string) => User | undefined) {
    this.userOf = userOf
  }

  // Seeding

  add(teamId: string, name: string, value: string | Buffer, by: string, over: Partial<Omit<Row, 'versions'>> = {}, minutesAgo = 60 * 24) {
    const at = new Date(Date.now() - minutesAgo * 60_000).toISOString()
    const row: Row = {
      id: `s-${hex(8)}`,
      name,
      description: '',
      tags: [],
      versions: [{ version: 1, value: Buffer.from(value), created_at: at, created_by: by }],
      created_at: at,
      created_by: by,
      updated_at: at,
      updated_by: by,
      ...over,
    }
    this.list(teamId).push(row)
    this.log(teamId, row.name, 'create', by, { version: 1, at })
    return row
  }

  /** Adds a version (seeding). */
  bump(teamId: string, name: string, value: string, by: string, minutesAgo: number) {
    const row = this.list(teamId).find((r) => r.name === name)!
    const at = new Date(Date.now() - minutesAgo * 60_000).toISOString()
    row.versions.push({ version: this.current(row).version + 1, value: Buffer.from(value), created_at: at, created_by: by })
    row.updated_at = at
    row.updated_by = by
    this.log(teamId, name, 'version', by, { version: this.current(row).version, at })
  }

  /** Adds a TOTP secret (seeding): an otpauth URI or a base32 seed. */
  addTOTP(teamId: string, name: string, value: string, by: string, over: Partial<Omit<Row, 'versions'>> = {}, minutesAgo = 60 * 24) {
    const t = totpValue(value)
    const row = this.add(teamId, name, t.value, by, over, minutesAgo)
    row.versions[0].totp = t.totp
    return row
  }

  /** An audit entry (seeding and the relay). */
  log(teamId: string, secret: string, action: SecretAuditAction, userId: string, more: Partial<SecretAuditEntry> = {}) {
    this.audit.push({
      id: this.nextAudit++,
      at: new Date().toISOString(),
      team_id: teamId,
      secret,
      action,
      user: userId ? this.userOf(userId) : undefined,
      ...more,
    })
  }

  forgetTeam(teamId: string) {
    this.teams.delete(teamId)
  }

  // Access

  private list(teamId: string): Row[] {
    let l = this.teams.get(teamId)
    if (!l) this.teams.set(teamId, (l = []))
    return l
  }

  private current(r: Row): Version {
    return r.versions[r.versions.length - 1]
  }

  private caller(t: SecretsTeam, userId: string): Caller {
    return { userId, role: t.members.get(userId)!.role, groups: t.groups.filter((g) => g.members.includes(userId)).map((g) => g.id) }
  }

  private matches(resource: string, name: string, tags: string[]): boolean {
    return resource === 'secret:*' || resource === `secret:${name}` || tags.some((tag) => resource === `secret-tag:${tag}`)
  }

  private decide(t: SecretsTeam, c: Caller, name: string, tags: string[], action: string): boolean {
    if (c.role === 'owner' || c.role === 'manager') return true
    const hit = t.rules.filter((r) => r.actions.includes(action) && subjectMatches(r.subject, c) && this.matches(r.resource, name, tags))
    if (hit.some((r) => r.effect === 'deny')) return false
    if (hit.some((r) => r.effect === 'allow')) return true
    if (c.role === 'viewer') return false
    return (t.settings.member_secret_actions ?? DEFAULT_ACTIONS).includes(action)
  }

  private allowed(t: SecretsTeam, userId: string, name: string, tags: string[]): string[] {
    const c = this.caller(t, userId)
    return SECRET_ACTIONS.filter((a) => this.decide(t, c, name, tags, a))
  }

  private view(t: SecretsTeam, userId: string, r: Row): Secret {
    const cur = this.current(r)
    return {
      id: r.id,
      name: r.name,
      description: r.description,
      tags: r.tags,
      version: cur.version,
      versions: r.versions.length,
      size: cur.value.length,
      binary: isBinary(cur.value),
      expires_at: r.expires_at,
      created_at: r.created_at,
      updated_at: r.updated_at,
      created_by: this.userOf(r.created_by),
      updated_by: this.userOf(r.updated_by),
      allowed: this.allowed(t, userId, r.name, r.tags),
      usable_by: [...t.members.keys()].filter((id) => this.decide(t, this.caller(t, id), r.name, r.tags, 'use')).length,
      kind: cur.totp ? 'totp' : 'plain',
      totp: cur.totp,
    }
  }

  /** The secret, or 404 when the caller may do nothing with it. */
  private find(t: SecretsTeam, userId: string, name: string, need?: string): Row {
    const r = this.list(t.id).find((x) => x.name === name)
    const allowed = r ? this.allowed(t, userId, r.name, r.tags) : []
    if (!r || allowed.length === 0) throw new HttpError(404, 'not_found', `secret ${name} not found`)
    if (need && !allowed.includes(need)) throw new HttpError(403, 'forbidden', `your role or the team rules do not allow ${need} on secret ${name}`)
    return r
  }

  /** Checks the refs of a den create or PUT, like the relay proxy. */
  checkRefs(t: SecretsTeam, userId: string, refs: SecretRef[]) {
    const envs = new Set<string>()
    const files = new Set<string>()
    for (const ref of refs) {
      const r = this.find(t, userId, ref.secret, 'use')
      if (ref.version && !r.versions.some((v) => v.version === ref.version))
        throw new HttpError(400, 'bad_request', `secret ${ref.secret} has no version ${ref.version}`)
      if (!!ref.env === !!ref.file) throw new HttpError(400, 'bad_request', `secret ${ref.secret}: set env or file`)
      if (ref.env) {
        if (!ENV_RE.test(ref.env) || ref.env.startsWith('KNOLL_')) throw new HttpError(400, 'bad_request', `env ${ref.env} is not valid`)
        if (envs.has(ref.env)) throw new HttpError(400, 'bad_request', `env ${ref.env} is twice in the list`)
        envs.add(ref.env)
      } else {
        if (!SECRET_NAME_RE.test(ref.file!)) throw new HttpError(400, 'bad_request', `file ${ref.file} is not valid`)
        if (files.has(ref.file!)) throw new HttpError(400, 'bad_request', `file ${ref.file} is twice in the list`)
        files.add(ref.file!)
      }
    }
    for (const ref of refs) this.log(t.id, ref.secret, 'attach', userId, { detail: 'attached' })
  }

  /**
   * The value for a running den (POST /dens/{id}/secrets/use): use on the secret, a ready store, an audit
   * entry. A TOTP secret gives its current code (value otp, the default) or the stored URI (value secret).
   */
  useValue(
    t: SecretsTeam,
    userId: string,
    name: string,
    action: SecretUseAction,
    want: SecretUseValue | undefined,
    more: Partial<SecretAuditEntry>,
  ): { version: number; value: Buffer; kind?: SecretUseValue; expiresIn?: number } {
    if (want && want !== 'otp' && want !== 'secret') throw new HttpError(400, 'bad_request', 'value must be otp or secret')
    const r = this.find(t, userId, name, 'use')
    if (!this.store.ready) throw new HttpError(503, 'unavailable', 'the secret store of the relay is locked or off')
    const v = this.current(r)
    if (!v.totp) {
      this.log(t.id, name, `use_${action}`, userId, { version: v.version, ...more })
      return { version: v.version, value: v.value }
    }
    const kind = want ?? 'otp'
    const detail = action === 'file' ? `${more.detail ?? ''} (${kind})` : kind
    this.log(t.id, name, `use_${action}`, userId, { version: v.version, ...more, detail })
    if (kind === 'secret') return { version: v.version, value: v.value, kind }
    const otp = totpCode(v.value.toString('utf8'), Date.now())
    return { version: v.version, value: Buffer.from(otp.code), kind, expiresIn: otp.expiresIn }
  }

  // HTTP: rest is the path after /api/v1/teams/{team}.

  async route(
    t: SecretsTeam,
    uid: string,
    method: string,
    rest: string,
    body: <T>() => Promise<T>,
    send: (s: number, b?: unknown) => void,
    from: string,
  ): Promise<void> {
    const role = t.members.get(uid)!.role
    if (rest === '/secrets-audit' && method === 'GET') {
      if (role !== 'owner' && role !== 'manager') throw new HttpError(403, 'forbidden', 'only owners and managers may do this')
      return send(200, this.entries(t.id))
    }
    if (rest === '/secrets' && method === 'GET') {
      if (this.store.status().health === 'off') throw new HttpError(503, 'unavailable', 'secrets are off on this relay')
      const out = this.list(t.id)
        .map((r) => this.view(t, uid, r))
        .filter((s) => (s.allowed ?? []).length > 0)
        .sort((a, b) => a.name.localeCompare(b.name))
      return send(200, out)
    }
    if (rest === '/secrets' && method === 'POST') {
      const b = await body<SecretCreateRequest>()
      if (!SECRET_NAME_RE.test(b.name ?? '')) throw new HttpError(400, 'bad_request', 'name must match [A-Za-z0-9_.-]{1,64}')
      const kind = checkKind(b.kind)
      const tags = checkTags(b.tags ?? [])
      if (!this.decide(t, this.caller(t, uid), b.name, tags, 'write')) throw new HttpError(403, 'forbidden', 'your role or the team rules do not allow write on this secret')
      if (this.list(t.id).some((r) => r.name === b.name)) throw new HttpError(409, 'conflict', `a secret named ${b.name} exists`)
      const totp = kind === 'totp' ? totpValue(b.value ?? '') : undefined
      const value = totp?.value ?? decode(b.value, b.encoding)
      this.store.requireKey()
      checkExpiry(b.expires_at)
      const row = this.add(t.id, b.name, value, uid, { description: (b.description ?? '').slice(0, 500), tags, expires_at: b.expires_at }, 0)
      row.versions[0].totp = totp?.totp
      return send(201, this.view(t, uid, row))
    }
    const m = rest.match(/^\/secrets\/([^/]+)(\/.*)?$/)
    if (!m) throw new HttpError(404, 'not_found', `no route ${method} ${rest}`)
    const name = decodeURIComponent(m[1])
    const sub = m[2] ?? ''
    if (sub === '' && method === 'GET') return send(200, this.view(t, uid, this.find(t, uid, name)))
    if (sub === '' && method === 'PATCH') {
      const r = this.find(t, uid, name, 'write')
      const b = await body<SecretUpdateRequest>()
      if (b.kind && b.value === undefined) throw new HttpError(400, 'bad_request', 'kind needs a value')
      const kind = checkKind(b.kind) ?? (this.current(r).totp ? 'totp' : 'plain')
      const totp = b.value !== undefined && kind === 'totp' ? totpValue(b.value) : undefined
      if (b.value !== undefined) this.store.requireKey()
      if (b.tags) {
        const tags = checkTags(b.tags)
        if (!this.decide(t, this.caller(t, uid), name, tags, 'write')) throw new HttpError(403, 'forbidden', 'the new tags take away your write right')
        r.tags = tags
      }
      if (b.description !== undefined) r.description = b.description.slice(0, 500)
      if (b.clear_expiry) r.expires_at = undefined
      else if (b.expires_at) {
        checkExpiry(b.expires_at)
        r.expires_at = b.expires_at
      }
      r.updated_at = new Date().toISOString()
      r.updated_by = uid
      if (b.value !== undefined) {
        r.versions.push({
          version: this.current(r).version + 1,
          value: totp?.value ?? decode(b.value, b.encoding),
          created_at: r.updated_at,
          created_by: uid,
          totp: totp?.totp,
        })
        r.versions = r.versions.slice(-KEEP)
        this.log(t.id, name, 'version', uid, { version: this.current(r).version, from })
      } else this.log(t.id, name, 'update', uid, { from })
      return send(200, this.view(t, uid, r))
    }
    if (sub === '' && method === 'DELETE') {
      const r = this.find(t, uid, name, 'delete')
      this.teams.set(t.id, this.list(t.id).filter((x) => x !== r))
      this.log(t.id, name, 'delete', uid, { from })
      return send(204)
    }
    if (sub === '/reveal' && method === 'POST') {
      const r = this.find(t, uid, name, 'read')
      this.store.requireKey()
      const { version } = await body<{ version?: number }>()
      const v = version ? r.versions.find((x) => x.version === version) : this.current(r)
      if (!v) throw new HttpError(404, 'not_found', `secret ${name} has no version ${version}`)
      this.log(t.id, name, 'reveal', uid, { version: v.version, from })
      const binary = isBinary(v.value)
      const encoding: SecretEncoding = binary ? 'base64' : 'text'
      return send(200, { name, version: v.version, encoding, value: binary ? v.value.toString('base64') : v.value.toString('utf8') })
    }
    if (sub === '/otp' && method === 'POST') {
      const r = this.find(t, uid, name, 'use')
      this.store.requireKey()
      const v = this.current(r)
      if (!v.totp) throw new HttpError(409, 'conflict', `secret ${name} is not a TOTP secret`)
      // Like the relay: fewer than 3 s left gives the code of the next period (the relay waits for it).
      let now = Date.now()
      let otp = totpCode(v.value.toString('utf8'), now)
      const waited = otp.expiresIn < 3
      if (waited) {
        now += otp.expiresIn * 1000
        otp = totpCode(v.value.toString('utf8'), now)
      }
      this.log(t.id, name, 'otp_show', uid, { version: v.version, from })
      const out: SecretOTP = {
        name,
        version: v.version,
        code: otp.code,
        expires_in: otp.expiresIn,
        expires_at: new Date(otp.expiresAt).toISOString(),
        period: v.totp.period,
        digits: v.totp.digits,
        waited: waited || undefined,
      }
      return send(200, out)
    }
    if (sub === '/versions' && method === 'GET') {
      const r = this.find(t, uid, name)
      const cur = this.current(r).version
      const out: SecretVersion[] = [...r.versions].reverse().map((v) => ({
        version: v.version,
        size: v.value.length,
        binary: isBinary(v.value),
        current: v.version === cur,
        created_at: v.created_at,
        created_by: this.userOf(v.created_by),
        kind: v.totp ? 'totp' : 'plain',
      }))
      return send(200, out)
    }
    const rv = sub.match(/^\/versions\/(\d+)\/restore$/)
    if (rv && method === 'POST') {
      const r = this.find(t, uid, name, 'write')
      const old = r.versions.find((v) => v.version === Number(rv[1]))
      if (!old) throw new HttpError(404, 'not_found', `secret ${name} has no version ${rv[1]}`)
      r.updated_at = new Date().toISOString()
      r.updated_by = uid
      r.versions.push({ version: this.current(r).version + 1, value: Buffer.from(old.value), created_at: r.updated_at, created_by: uid, totp: old.totp })
      r.versions = r.versions.slice(-KEEP)
      this.log(t.id, name, 'restore', uid, { version: this.current(r).version, detail: `from version ${old.version}`, from })
      return send(200, this.view(t, uid, r))
    }
    if (sub === '/access' && method === 'GET') {
      const r = this.find(t, uid, name)
      const out: SecretAccess = {
        rules: t.rules.filter((x) => this.matches(x.resource, r.name, r.tags)),
        members: [...t.members.entries()].map(([id, m]) => ({
          user: this.userOf(id)!,
          role: m.role,
          groups: t.groups.filter((g) => g.members.includes(id)).map((g) => g.id),
          actions: this.allowed(t, id, r.name, r.tags),
        })),
        defaults: t.settings.member_secret_actions ?? DEFAULT_ACTIONS,
      }
      return send(200, out)
    }
    if (sub === '/rules' && method === 'POST') {
      this.find(t, uid, name, 'manage')
      const req = checkRule(await body<RuleRequest>(), name)
      const rule: Rule = { ...req, id: `r-${hex(6)}`, created_by: uid, created_at: new Date().toISOString() }
      t.rules.push(rule)
      this.log(t.id, name, 'rule_add', uid, { detail: `${rule.subject}: ${rule.effect} ${rule.actions.join(', ')}`, from })
      return send(201, rule)
    }
    const rr = sub.match(/^\/rules\/([^/]+)$/)
    if (rr) {
      this.find(t, uid, name, 'manage')
      const i = t.rules.findIndex((x) => x.id === rr[1] && x.resource === `secret:${name}`)
      if (i < 0) throw new HttpError(404, 'not_found', 'rule not found')
      if (method === 'DELETE') {
        const [gone] = t.rules.splice(i, 1)
        this.log(t.id, name, 'rule_remove', uid, { detail: `${gone.subject}: ${gone.effect} ${gone.actions.join(', ')}`, from })
        return send(204)
      }
      if (method === 'PUT') {
        t.rules[i] = { ...t.rules[i], ...checkRule(await body<RuleRequest>(), name) }
        this.log(t.id, name, 'rule_change', uid, { from })
        return send(200, t.rules[i])
      }
    }
    if (sub === '/audit' && method === 'GET') {
      this.find(t, uid, name, 'manage')
      return send(200, this.entries(t.id, name))
    }
    throw new HttpError(404, 'not_found', `no route ${method} ${rest}`)
  }

  private entries(teamId: string, secret?: string): SecretAuditEntry[] {
    return this.audit.filter((e) => e.team_id === teamId && (!secret || e.secret === secret)).reverse().slice(0, 200)
  }
}

function isBinary(b: Buffer): boolean {
  if (b.includes(0)) return true
  try {
    new TextDecoder('utf-8', { fatal: true }).decode(b)
    return false
  } catch {
    return true
  }
}

function decode(value: string | undefined, encoding: string | undefined): Buffer {
  if (value === undefined || value === '') throw new HttpError(400, 'bad_request', 'value is required')
  const out = encoding === 'base64' ? Buffer.from(value, 'base64') : Buffer.from(value, 'utf8')
  if (out.length > MAX_VALUE) throw new HttpError(400, 'bad_request', 'the value is larger than 64 KiB')
  return out
}

function checkTags(tags: string[]): string[] {
  if (tags.length > 16) throw new HttpError(400, 'bad_request', 'at most 16 tags')
  for (const t of tags) if (!TAG_RE.test(t)) throw new HttpError(400, 'bad_request', `tag ${t} must match [a-z0-9-]{1,32}`)
  return [...new Set(tags)]
}

function checkExpiry(at: string | undefined) {
  if (at && !(Date.parse(at) > Date.now())) throw new HttpError(400, 'bad_request', 'the expiry must be in the future')
}

function checkRule(r: RuleRequest, name: string): RuleRequest {
  if (r.resource !== `secret:${name}`) throw new HttpError(400, 'bad_request', `resource must be secret:${name}`)
  if (!r.actions?.length || r.actions.some((a) => !(SECRET_ACTIONS as readonly string[]).includes(a)))
    throw new HttpError(400, 'bad_request', `actions must be some of ${SECRET_ACTIONS.join(', ')}`)
  if (r.effect !== 'allow' && r.effect !== 'deny') throw new HttpError(400, 'bad_request', 'effect must be allow or deny')
  return { subject: r.subject, resource: r.resource, actions: r.actions, effect: r.effect, note: r.note }
}

function checkKind(kind: string | undefined): SecretKind | undefined {
  if (!kind) return undefined
  if (kind !== 'plain' && kind !== 'totp') throw new HttpError(400, 'bad_request', 'kind must be plain or totp')
  return kind
}

const B32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

/** The stored value of a TOTP secret: the normalized otpauth URI, like internal/totp Key.URI. 400 with the relay text. */
function totpValue(value: string): { value: Buffer; totp: TOTPInfo } {
  let info: TOTPInfo
  let seed: Uint8Array
  try {
    const p = parseTOTP(value)
    seed = decodeSeed(p.uri ? (new URL(value.trim()).searchParams.get('secret') ?? '') : value)
    info = { issuer: p.issuer || undefined, account: p.account || undefined, algorithm: p.algorithm, digits: p.digits, period: p.period }
  } catch (err) {
    throw new HttpError(400, 'bad_request', err instanceof Error ? err.message : String(err))
  }
  let bits = 0
  let acc = 0
  let b32 = ''
  for (const byte of seed) {
    acc = ((acc << 8) | byte) & 0xffff
    bits += 8
    while (bits >= 5) {
      bits -= 5
      b32 += B32[(acc >> bits) & 31]
    }
  }
  if (bits > 0) b32 += B32[(acc << (5 - bits)) & 31]
  const label = (info.issuer ? `${encodeURIComponent(info.issuer)}:` : '') + encodeURIComponent(info.account ?? '')
  const issuer = info.issuer ? `&issuer=${encodeURIComponent(info.issuer)}` : ''
  const uri = `otpauth://totp/${label}?secret=${b32}${issuer}&algorithm=${info.algorithm}&digits=${info.digits}&period=${info.period}`
  return { value: Buffer.from(uri), totp: info }
}

/** The RFC 6238 code of a stored otpauth URI at `now` (ms), and its expiry. */
function totpCode(uri: string, now: number): { code: string; expiresAt: number; expiresIn: number } {
  const p = parseTOTP(uri)
  const seed = decodeSeed(new URL(uri).searchParams.get('secret') ?? '')
  const counter = Math.floor(now / 1000 / p.period)
  const msg = Buffer.alloc(8)
  msg.writeBigUInt64BE(BigInt(counter))
  const sum = createHmac(p.algorithm.toLowerCase(), seed).update(msg).digest()
  const bin = sum.readUInt32BE(sum[sum.length - 1] & 0x0f) & 0x7fffffff
  const code = String(bin % 10 ** p.digits).padStart(p.digits, '0')
  const expiresAt = (counter + 1) * p.period * 1000
  return { code, expiresAt, expiresIn: Math.ceil((expiresAt - now) / 1000) }
}
