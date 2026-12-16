import type {
  ClockCheck,
  SecretsBackup,
  SecretsHealth,
  SecretsStoreOption,
  SecretsStoreRequest,
  SecretsStoreStatus,
} from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import { hex } from './nodes.ts'

// The master key store of the mock relay (a Linux host). No real crypto: a
// backup remembers its passphrase in memory. The real code is internal/secrets.

const FLAG = 'auto'
/** The store that auto picks on this host. */
const AUTO_PICKS = 'secret-service'
const MIN_PASSPHRASE = 12
const UNLOCK_TRIES = 5

const LOCATION: Record<string, string> = {
  'secret-service': 'The login keyring of the knoll user (Secret Service).',
  file: '/var/lib/knoll/secrets.key, sealed with a passphrase.',
  'file:plain': '/var/lib/knoll/secrets.key, without encryption.',
  'systemd-creds': '/var/lib/knoll/credstore/secrets.key, sealed with the host key of systemd-creds.',
}

const OK_DETAIL: Record<string, string> = {
  'secret-service': 'The master key is in the login keyring of the relay host.',
  file: 'The master key file is sealed with a passphrase. The relay keeps the key only in memory.',
  'file:plain': 'WARNING: the master key is stored without encryption. Use it for tests only.',
  'systemd-creds': 'The master key is sealed with the host key of systemd-creds.',
}

const SYSTEMD_STEPS = {
  text: 'systemd-creds needs a host key and a folder for the knoll user. Run these commands one time on the relay host, then check again.',
  commands: 'sudo systemd-creds setup\nsudo install -d -m 0700 -o knoll -g knoll /var/lib/knoll/credstore',
}

/**
 * The clock check of the relay (relay feature totp). KNOLL_MOCK_CLOCK_SKEW=<seconds> sets the offset (above 5 s
 * the card warns), KNOLL_MOCK_CLOCK_SKEW=error makes the check fail. Default: 0.4 s, in order.
 */
function clockCheck(): ClockCheck {
  const env = process.env.KNOLL_MOCK_CLOCK_SKEW ?? ''
  const checked_at = new Date(Date.now() - 4 * 60_000).toISOString()
  const source = 'api.github.com'
  if (env === 'error') return { checked_at, source, offset_ms: 0, ok: false, error: 'GET https://api.github.com: dial tcp: i/o timeout' }
  const offset_ms = env ? Math.round(Number(env) * 1000) || 0 : 400
  return { checked_at, source, offset_ms, ok: Math.abs(offset_ms) <= 5000 }
}

interface Key {
  id: string
  made: string
}

export class MockSecretsStore {
  /** The stored choice; null uses the flag. */
  private stored: string | null = null
  private store = AUTO_PICKS
  private health: SecretsHealth = 'ok'
  /** The key ring; empty when no key is loaded. */
  private ring: Key[]
  /** The sealed key file of the file store; it stays on disk while another store has no loaded key. */
  private keyFile: { ring: Key[]; passphrase: string } | null = null
  private firstMade: string
  private rotated?: string
  private unlockTries: number[] = []
  /** Stores list loads; systemd-creds works after the operator checks again (as if the host steps ran). */
  private storeChecks = 0
  private readonly backups = new Map<string, { passphrase: string; ring: Key[] }>()
  private readonly counts: () => { secrets: number; versions: number }

  constructor(counts: () => { secrets: number; versions: number }) {
    this.counts = counts
    this.firstMade = new Date(Date.now() - 30 * 864e5).toISOString()
    this.ring = [{ id: `k-${hex(6)}`, made: this.firstMade }]
  }

  /** A master key is loaded: values can be read and written. */
  get ready(): boolean {
    return this.health === 'ok'
  }

  /** Seeding: a relay without a secret store (the no-store banner of the Secrets page). */
  turnOff() {
    this.ring = []
    this.health = 'off'
  }

  /** Throws when no master key is loaded: values cannot be read or written. */
  requireKey() {
    if (this.health === 'locked') throw new HttpError(409, 'conflict', 'the secrets are locked: the relay operator unlocks them on the relay page')
    if (this.health !== 'ok') throw new HttpError(409, 'conflict', 'the secret store has no master key')
  }

  status(): SecretsStoreStatus {
    const { secrets, versions } = this.counts()
    const ok = this.health === 'ok'
    const cur = this.ring[this.ring.length - 1]
    return {
      enabled: ok,
      store: this.store,
      setting: this.stored ?? FLAG,
      setting_flag: FLAG,
      setting_stored: this.stored !== null,
      health: this.health,
      detail: this.detail(secrets),
      location: LOCATION[this.store],
      unlock: this.store === 'file',
      key_id: cur?.id ?? '',
      keys: this.ring.length,
      created_at: cur?.made,
      key_made_at: this.firstMade,
      rotated_at: this.rotated,
      secrets,
      versions,
      clock: clockCheck(),
    }
  }

  private detail(secrets: number): string {
    if (this.health === 'locked') return 'The secrets are locked. Type the passphrase of the file store to unlock them.'
    if (this.health === 'missing_key')
      return `relay.db has ${secrets} secrets, but ${this.store} has no master key. Restore a backup of the key, or choose the store that has it.`
    return OK_DETAIL[this.store] ?? ''
  }

  private options(): SecretsStoreOption[] {
    const systemd = this.storeChecks > 1
    return [
      { kind: 'auto', available: true, picks: AUTO_PICKS, note: 'The relay picks the best store that works on this host.' },
      {
        kind: 'file',
        available: true,
        passphrase: true,
        note: 'A key file sealed with a passphrase. After each restart, an operator unlocks the secrets.',
      },
      { kind: 'file:plain', available: true, note: 'A key file without encryption. For tests only.' },
      { kind: 'keychain', available: false, reason: 'Only on macOS.' },
      { kind: 'dpapi', available: false, reason: 'Only on Windows.' },
      { kind: 'secret-service', available: true, note: 'The login keyring of the knoll user. It needs a running Secret Service.' },
      systemd
        ? { kind: 'systemd-creds', available: true, note: 'Sealed with the host key, and with the TPM when the host has one.' }
        : {
            kind: 'systemd-creds',
            available: false,
            reason: 'The relay host has no host key for systemd-creds. Run the commands below one time.',
            host_steps: SYSTEMD_STEPS,
          },
    ]
  }

  async route(method: string, p: string, body: <T>() => Promise<T>, send: (s: number, b?: unknown) => void): Promise<void> {
    if (p === '/api/v1/admin/secrets' && method === 'GET') return send(200, this.status())
    if (p === '/api/v1/admin/secrets/stores' && method === 'GET') {
      this.storeChecks++
      return send(200, { stores: this.options() })
    }
    if (p === '/api/v1/admin/secrets/store' && method === 'POST') return send(200, this.choose(await body<SecretsStoreRequest>()))
    if (p === '/api/v1/admin/secrets/unlock' && method === 'POST') {
      const { passphrase } = await body<{ passphrase?: string }>()
      return send(200, this.unlock(passphrase ?? ''))
    }
    if (p === '/api/v1/admin/secrets/lock' && method === 'POST') {
      await confirmed(body)
      if (this.store !== 'file') throw new HttpError(409, 'conflict', 'only the file store with a passphrase can lock')
      if (this.health !== 'ok') throw new HttpError(409, 'conflict', 'the secrets are not unlocked')
      this.ring = []
      this.health = 'locked'
      return send(200, this.status())
    }
    if (p === '/api/v1/admin/secrets/rotate-key' && method === 'POST') {
      await confirmed(body)
      this.requireKey()
      const now = new Date().toISOString()
      this.load([...this.ring, { id: `k-${hex(6)}`, made: now }])
      this.rotated = now
      return send(200, this.status())
    }
    if (p === '/api/v1/admin/secrets/export' && method === 'POST') {
      const { passphrase } = await body<{ passphrase?: string }>()
      this.requireKey()
      if ((passphrase ?? '').length < MIN_PASSPHRASE) throw new HttpError(400, 'bad_request', `the passphrase needs ${MIN_PASSPHRASE} or more characters`)
      const b = backup(this.ring)
      this.backups.set(b.ciphertext, { passphrase: passphrase!, ring: [...this.ring] })
      return send(200, b)
    }
    if (p === '/api/v1/admin/secrets/import' && method === 'POST') {
      const b = await body<{ backup?: SecretsBackup; passphrase?: string }>()
      if (this.health === 'locked') throw new HttpError(409, 'conflict', 'unlock the secrets first')
      if (!b.backup?.format?.startsWith('knoll-secrets-backup-')) throw new HttpError(400, 'bad_request', 'the file is not a Knoll secrets backup')
      const saved = this.backups.get(b.backup.ciphertext)
      if (!saved || saved.passphrase !== b.passphrase) throw new HttpError(400, 'bad_request', 'the passphrase is not correct, or the backup is damaged')
      const ids = new Set(this.ring.map((k) => k.id))
      this.load([...this.ring, ...saved.ring.filter((k) => !ids.has(k.id))])
      return send(200, this.status())
    }
    throw new HttpError(404, 'not_found', `no route ${method} ${p}`)
  }

  /** Loads a key ring and saves it in the store in use. */
  private load(ring: Key[]) {
    this.ring = ring
    this.health = 'ok'
    if (this.store === 'file' && this.keyFile) this.keyFile.ring = ring
  }

  private unlock(passphrase: string): SecretsStoreStatus {
    if (this.health !== 'locked' || !this.keyFile) throw new HttpError(409, 'conflict', 'the secrets are not locked')
    const now = Date.now()
    this.unlockTries = this.unlockTries.filter((t) => now - t < 60_000)
    if (this.unlockTries.length >= UNLOCK_TRIES) throw new HttpError(429, 'unavailable', 'too many attempts, try again later')
    this.unlockTries.push(now)
    if (passphrase !== this.keyFile.passphrase) throw new HttpError(400, 'bad_request', 'The passphrase is not correct.')
    this.unlockTries = []
    this.load(this.keyFile.ring)
    return this.status()
  }

  private choose(req: SecretsStoreRequest): SecretsStoreStatus {
    const target = !req.store || req.store === 'auto' ? AUTO_PICKS : req.store
    const option = this.options().find((o) => o.kind === (req.store || FLAG))
    if (!option) throw new HttpError(400, 'bad_request', `unknown store ${req.store}`)
    if (!option.available) throw new HttpError(409, 'conflict', option.reason ?? `${req.store} does not work on this host`)
    if (target === 'file:plain' && req.confirm_plain !== 'file:plain')
      throw new HttpError(400, 'bad_request', 'type file:plain to choose the store without encryption')
    const passphrase = req.passphrase ?? ''
    if (target === 'file' && passphrase.length < MIN_PASSPHRASE)
      throw new HttpError(400, 'bad_request', `the file store needs a passphrase of ${MIN_PASSPHRASE} or more characters`)
    const { secrets } = this.counts()
    const loaded = this.health === 'ok'

    // A sealed key file and no loaded key: the passphrase opens the file (same as unlock).
    if (target === 'file' && !loaded && this.keyFile?.ring.length) {
      if (passphrase !== this.keyFile.passphrase) throw new HttpError(400, 'bad_request', 'The passphrase is not correct.')
      this.stored = req.store || null
      this.store = 'file'
      this.load(this.keyFile.ring)
      return this.status()
    }
    if ((loaded || secrets > 0) && !req.confirm) throw new HttpError(400, 'bad_request', 'confirm the change of the key store')

    const ring = loaded ? this.ring : secrets > 0 ? [] : [{ id: `k-${hex(6)}`, made: new Date().toISOString() }]
    if (loaded && this.store === 'file') this.keyFile = null
    if (target === 'file') this.keyFile = { ring, passphrase }
    this.stored = req.store || null
    this.store = target
    if (ring.length) this.load(ring)
    else {
      this.ring = []
      this.health = 'missing_key'
    }
    return this.status()
  }
}

async function confirmed(body: <T>() => Promise<T>) {
  const b = await body<{ confirm?: boolean }>()
  if (b.confirm !== true) throw new HttpError(400, 'bad_request', 'confirm is required')
}

function backup(ring: Key[]): SecretsBackup {
  const b64 = (n: number) => Buffer.from(hex(n * 2), 'hex').toString('base64')
  return {
    format: 'knoll-secrets-backup-1',
    created_at: new Date().toISOString(),
    key_ids: ring.map((k) => k.id),
    kdf: 'argon2id',
    time: 3,
    memory_kib: 65536,
    threads: 4,
    salt: b64(16),
    nonce: b64(12),
    ciphertext: b64(32 + 48 * ring.length),
  }
}
