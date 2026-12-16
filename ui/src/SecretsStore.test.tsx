import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from './api/client'
import { RelayApi } from './api/relay'
import type { RelayInfo, SecretsBackup, SecretsStoreOption, SecretsStoreStatus } from './api/types'
import { AppContext } from './app-context'
import { SettingsTab } from './components/relay/SettingsTab'
import { SecretsStoreCard } from './components/SecretsStoreCard'
import { backupFileName, passphraseStrength } from './lib/secretsStore'
import { json, mockFetch, type Routes } from './test/helpers'

const PASS = 'correct horse battery'

const status = (over: Partial<SecretsStoreStatus> = {}): SecretsStoreStatus => ({
  enabled: true,
  store: 'secret-service',
  setting: 'auto',
  setting_flag: 'auto',
  setting_stored: false,
  health: 'ok',
  detail: 'The master key is in the login keyring of the relay host.',
  location: 'The login keyring of the knoll user.',
  unlock: false,
  key_id: 'k1',
  keys: 1,
  created_at: '2026-10-01T10:00:00Z',
  secrets: 3,
  versions: 5,
  ...over,
})

const STORES: SecretsStoreOption[] = [
  { kind: 'auto', available: true, picks: 'secret-service', note: 'The relay picks the best store.' },
  { kind: 'file', available: true, passphrase: true, note: 'A key file sealed with a passphrase.' },
  { kind: 'file:plain', available: true, note: 'For tests only.' },
  { kind: 'keychain', available: false, reason: 'Only on macOS.' },
  { kind: 'secret-service', available: true },
  {
    kind: 'systemd-creds',
    available: false,
    reason: 'The relay host has no host key.',
    host_steps: { text: 'Run these commands one time.', commands: 'sudo systemd-creds setup' },
  },
]

const BACKUP: SecretsBackup = {
  format: 'knoll-secrets-backup-1',
  created_at: '2026-10-30T10:00:00Z',
  key_ids: ['k1'],
  kdf: 'argon2id',
  time: 3,
  memory_kib: 65536,
  threads: 4,
  salt: 'c2FsdA==',
  nonce: 'bm9uY2U=',
  ciphertext: 'Y2lwaGVy',
}

const relay = () => new RelayApi(new ApiClient({ getToken: () => 't' }), 'https://relay.example.org')

function card(s: SecretsStoreStatus, routes: Routes = {}, manage = true) {
  const calls = mockFetch({
    'GET /api/v1/admin/secrets': () => json(200, s),
    'GET /api/v1/admin/secrets/stores': () => json(200, { stores: STORES }),
    ...routes,
  })
  render(<SecretsStoreCard relay={relay()} manage={manage} relayName="relay.example.org" />)
  return calls
}

const count = (calls: { method: string; path: string }[], method: string, path: string) =>
  calls.filter((c) => c.method === method && c.path === path).length

const dialog = (name: string) => screen.findByRole('dialog', { name })

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('secret store card: gating', () => {
  it('stays read-only without secrets_admin and makes no admin calls', async () => {
    const old = status()
    delete old.setting_flag
    const calls = card(old, {}, false)
    expect(await screen.findByText('Ready')).toBeTruthy()
    expect(screen.getByText(/to rotate, move or back up the key/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Rotate key' })).toBeNull()
    expect(screen.queryByText('Key store')).toBeNull()
    expect(count(calls, 'GET', '/api/v1/admin/secrets/stores')).toBe(0)
  })

  it('read-only on a 0.2.5 relay points to the relay details page', async () => {
    card(status(), {}, false)
    expect(await screen.findByText(/Manage the key on the relay details page/)).toBeTruthy()
  })

  it('Settings tab: manages the store only on a relay with secrets_admin', async () => {
    mockFetch({
      'GET /api/v1/admin/secrets': () => json(200, { ...status(), setting_flag: undefined }),
      'GET /api/v1/admin/secrets/stores': () => json(200, { stores: STORES }),
    })
    const info = (features: string[]): RelayInfo =>
      ({ name: 'r', version: '0.2.5', signup: 'open', email_login: false, device_login: true, api_features: features }) as unknown as RelayInfo
    const view = (features: string[]) => ({ url: 'https://relay.example.org', api: relay(), info: info(features), accounts: [] })
    const app = {
      client: new ApiClient({ getToken: () => 't' }),
      me: { context: 'local' as const, version: 'test' },
      reloadMe: async () => {},
      signOut: async () => {},
      relay: null,
      relayInfo: null,
      switchTeam: async () => {},
    }
    const tab = (features: string[]) => (
      <AppContext.Provider value={app}>
        <SettingsTab view={view(features)} manage={false} onChanged={() => {}} />
      </AppContext.Provider>
    )
    const { unmount } = render(tab(['secrets', 'upgrade']))
    expect(await screen.findByText(/to rotate, move or back up the key/)).toBeTruthy()
    unmount()
    render(tab(['secrets', 'secrets_admin', 'upgrade']))
    expect(await screen.findByRole('button', { name: 'Rotate key' })).toBeTruthy()
    expect(screen.queryByText(/to rotate, move or back up the key/)).toBeNull()
  })
})

describe('secret store card: status and actions', () => {
  it('shows the facts of the store', async () => {
    card(status({ setting_stored: true, setting: 'secret-service', rotated_at: undefined }))
    const facts = await screen.findByText('Setting')
    const dl = facts.closest('dl')!
    expect(within(dl).getByText(/Stored on the relay\. It replaces the --secrets-store flag/)).toBeTruthy()
    expect(within(dl).getByText('Never')).toBeTruthy()
    expect(within(dl).getByText('3 secrets · 5 versions')).toBeTruthy()
    expect(within(dl).getByText('The login keyring of the knoll user.')).toBeTruthy()
  })

  it('rotates the key after the confirm', async () => {
    const calls = card(status(), {
      'POST /api/v1/admin/secrets/rotate-key': () => json(200, status({ key_id: 'k2', keys: 2, rotated_at: '2026-11-01T09:00:00Z' })),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
    const d = await dialog('Rotate the master key')
    expect(within(d).getByText(/Old backups stop working/)).toBeTruthy()
    fireEvent.click(within(d).getByRole('button', { name: 'Rotate key' }))
    await waitFor(() => expect(count(calls, 'POST', '/api/v1/admin/secrets/rotate-key')).toBe(1))
    expect(calls.find((c) => c.path.endsWith('/rotate-key'))!.body).toEqual({ confirm: true })
    await waitFor(() => expect(screen.queryByText('Never')).toBeNull())
  })

  it('Lock now only with the unlock model', async () => {
    card(status())
    await screen.findByRole('button', { name: 'Rotate key' })
    expect(screen.queryByRole('button', { name: 'Lock now' })).toBeNull()
  })

  it('locks after the confirm', async () => {
    const calls = card(status({ store: 'file', unlock: true }), {
      'POST /api/v1/admin/secrets/lock': () => json(200, status({ store: 'file', unlock: true, enabled: false, health: 'locked' })),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Lock now' }))
    const d = await dialog('Lock the secrets')
    fireEvent.click(within(d).getByRole('button', { name: 'Lock now' }))
    expect(await screen.findByText('Locked')).toBeTruthy()
    expect(calls.find((c) => c.path.endsWith('/lock'))!.body).toEqual({ confirm: true })
    expect(screen.getByRole('button', { name: 'Unlock' })).toBeTruthy()
  })

  it('backup: refuses passphrases that are not the same', async () => {
    const calls = card(status())
    fireEvent.click(await screen.findByRole('button', { name: 'Back up key' }))
    const d = await dialog('Back up the master key')
    expect(within(d).getByText('Keep the file and its passphrase apart.')).toBeTruthy()
    fireEvent.change(within(d).getByLabelText('Backup passphrase'), { target: { value: PASS } })
    fireEvent.change(within(d).getByLabelText('Type the passphrase again'), { target: { value: `${PASS}!` } })
    fireEvent.click(within(d).getByRole('button', { name: 'Save backup' }))
    expect((await within(d).findByRole('alert')).textContent).toContain('The two passphrases are not the same.')
    expect(count(calls, 'POST', '/api/v1/admin/secrets/export')).toBe(0)
  })

  it('backup: saves the file with the relay name and the date', async () => {
    const names: string[] = []
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      names.push(this.download)
    })
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() })
    const calls = card(status(), { 'POST /api/v1/admin/secrets/export': () => json(200, BACKUP) })
    fireEvent.click(await screen.findByRole('button', { name: 'Back up key' }))
    const d = await dialog('Back up the master key')
    fireEvent.change(within(d).getByLabelText('Backup passphrase'), { target: { value: PASS } })
    fireEvent.change(within(d).getByLabelText('Type the passphrase again'), { target: { value: PASS } })
    fireEvent.click(within(d).getByRole('button', { name: 'Save backup' }))
    await waitFor(() => expect(names).toEqual([backupFileName('relay.example.org')]))
    expect(calls.find((c) => c.path.endsWith('/export'))!.body).toEqual({ passphrase: PASS })
  })

  it('restore: needs the typed confirm when the relay has secrets', async () => {
    const calls = card(status({ health: 'missing_key', enabled: false, detail: 'relay.db has 3 secrets.' }), {
      'POST /api/v1/admin/secrets/import': () => json(200, status()),
    })
    expect(screen.queryByRole('button', { name: 'Rotate key' })).toBeNull()
    fireEvent.click(await screen.findByRole('button', { name: 'Restore from backup' }))
    const d = await dialog('Restore from backup')
    const file = new File([JSON.stringify(BACKUP)], 'relay.backup', { type: 'application/json' })
    fireEvent.change(within(d).getByLabelText('Backup file'), { target: { files: [file] } })
    await within(d).findByText(/1 key/)
    fireEvent.change(within(d).getByLabelText('Backup passphrase'), { target: { value: PASS } })
    const restore = within(d).getByRole('button', { name: 'Restore' }) as HTMLButtonElement
    expect(restore.disabled).toBe(true)
    fireEvent.change(within(d).getByLabelText('Type restore to confirm'), { target: { value: 'restore' } })
    expect(restore.disabled).toBe(false)
    fireEvent.click(restore)
    await waitFor(() => expect(count(calls, 'POST', '/api/v1/admin/secrets/import')).toBe(1))
    expect(calls.find((c) => c.path.endsWith('/import'))!.body).toEqual({ backup: BACKUP, passphrase: PASS })
    expect(await screen.findByText('Ready')).toBeTruthy()
  })

  it('restore: refuses a file that is not a backup', async () => {
    card(status())
    fireEvent.click(await screen.findByRole('button', { name: 'Restore from backup' }))
    const d = await dialog('Restore from backup')
    fireEvent.change(within(d).getByLabelText('Backup file'), { target: { files: [new File(['{"a":1}'], 'x.json')] } })
    expect((await within(d).findByRole('alert')).textContent).toContain('not a Knoll secrets backup')
  })
})

describe('secret store card: unlock', () => {
  const locked = status({ store: 'file', setting: 'file', setting_stored: true, enabled: false, health: 'locked', unlock: true })

  it('shows the Unlock form and the error of a wrong passphrase', async () => {
    const calls = card(locked, {
      'POST /api/v1/admin/secrets/unlock': () => json(400, { error: { code: 'bad_request', message: 'The passphrase is not correct.' } }),
    })
    expect(await screen.findByText('Locked')).toBeTruthy()
    expect(screen.getByText(/Dens that use secrets do not start until you unlock/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Back up key' })).toBeNull()
    fireEvent.change(screen.getByLabelText('Passphrase'), { target: { value: 'wrong passphrase' } })
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }))
    expect((await screen.findByRole('alert')).textContent).toBe('The passphrase is not correct.')
    expect(calls.find((c) => c.path.endsWith('/unlock'))!.body).toEqual({ passphrase: 'wrong passphrase' })
  })

  it('shows the text of a 429 answer and unlocks with the right passphrase', async () => {
    let tries = 0
    card(locked, {
      'POST /api/v1/admin/secrets/unlock': () =>
        ++tries === 1
          ? json(429, { error: { code: 'unavailable', message: 'too many attempts, try again later' } })
          : json(200, { ...locked, enabled: true, health: 'ok' }),
    })
    fireEvent.change(await screen.findByLabelText('Passphrase'), { target: { value: PASS } })
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }))
    expect((await screen.findByRole('alert')).textContent).toBe('Too many attempts, try again later.')
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }))
    expect(await screen.findByText('Ready')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Unlock' })).toBeNull()
  })
})

describe('secret store card: key store choice', () => {
  it('lists the stores, and Check again loads the stores and the status again', async () => {
    const calls = card(status())
    const group = await screen.findByRole('radiogroup', { name: 'Key store' })
    const flag = within(group).getByRole('radio', { name: 'Use the --secrets-store flag (auto)' }) as HTMLInputElement
    expect(flag.checked).toBe(true)
    expect(flag.getAttribute('aria-describedby')).toBeTruthy()
    expect(within(group).getByRole('radio', { name: 'auto (picks secret-service)' })).toBeTruthy()
    const inUse = within(group).getByRole('radio', { name: 'secret-service' }).closest('.store-option') as HTMLElement
    expect(within(inUse).getByText('In use')).toBeTruthy()
    expect(within(inUse).getByText('Available')).toBeTruthy()
    expect(within(group).getByText('Only on macOS.')).toBeTruthy()
    expect(within(group).getByText('sudo systemd-creds setup')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Use this store' }) as HTMLButtonElement).disabled).toBe(true)

    fireEvent.click(within(group).getByRole('radio', { name: 'systemd-creds' }))
    expect((screen.getByRole('button', { name: 'Use this store' }) as HTMLButtonElement).disabled).toBe(true)

    const stores = count(calls, 'GET', '/api/v1/admin/secrets/stores')
    const st = count(calls, 'GET', '/api/v1/admin/secrets')
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }))
    await waitFor(() => expect(count(calls, 'GET', '/api/v1/admin/secrets/stores')).toBe(stores + 1))
    await waitFor(() => expect(count(calls, 'GET', '/api/v1/admin/secrets')).toBe(st + 1))
  })

  it('file asks the new passphrase two times and moves the key with confirm', async () => {
    const calls = card(status(), {
      'POST /api/v1/admin/secrets/store': () => json(200, status({ store: 'file', setting: 'file', setting_stored: true, unlock: true })),
    })
    fireEvent.click(await screen.findByRole('radio', { name: 'file' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use this store' }))
    const d = await dialog('Change the key store')
    expect(within(d).getByText(/The relay moves the master key from secret-service to file\./)).toBeTruthy()
    expect(within(d).getByText(/The relay keeps this passphrase only in memory/)).toBeTruthy()
    fireEvent.change(within(d).getByLabelText('New passphrase'), { target: { value: PASS } })
    fireEvent.change(within(d).getByLabelText('Type the passphrase again'), { target: { value: PASS } })
    fireEvent.click(within(d).getByRole('button', { name: 'Use file' }))
    await waitFor(() => expect(count(calls, 'POST', '/api/v1/admin/secrets/store')).toBe(1))
    expect(calls.find((c) => c.path.endsWith('/store'))!.body).toEqual({ store: 'file', passphrase: PASS, confirm: true })
    expect(await screen.findByRole('button', { name: 'Lock now' })).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Change the key store' })).toBeNull())
  })

  it('file: a short passphrase stays in the dialog', async () => {
    const calls = card(status())
    fireEvent.click(await screen.findByRole('radio', { name: 'file' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use this store' }))
    const d = await dialog('Change the key store')
    fireEvent.change(within(d).getByLabelText('New passphrase'), { target: { value: 'short' } })
    fireEvent.change(within(d).getByLabelText('Type the passphrase again'), { target: { value: 'short' } })
    fireEvent.submit(within(d).getByRole('form', { name: 'Change the key store' }))
    expect((await within(d).findByRole('alert')).textContent).toContain('Use 12 or more characters.')
    expect(count(calls, 'POST', '/api/v1/admin/secrets/store')).toBe(0)
  })

  it('file:plain needs the typed confirm', async () => {
    const calls = card(status(), { 'POST /api/v1/admin/secrets/store': () => json(200, status({ store: 'file:plain' })) })
    fireEvent.click(await screen.findByRole('radio', { name: 'file:plain' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use this store' }))
    const d = await dialog('Change the key store')
    expect(within(d).getByText(/The master key is stored without encryption/)).toBeTruthy()
    const use = within(d).getByRole('button', { name: 'Use file:plain' }) as HTMLButtonElement
    expect(use.disabled).toBe(true)
    fireEvent.change(within(d).getByLabelText('Type file:plain to confirm'), { target: { value: 'file:plain' } })
    expect(use.disabled).toBe(false)
    fireEvent.click(use)
    await waitFor(() => expect(count(calls, 'POST', '/api/v1/admin/secrets/store')).toBe(1))
    expect(calls.find((c) => c.path.endsWith('/store'))!.body).toEqual({ store: 'file:plain', confirm_plain: 'file:plain', confirm: true })
  })

  it('without a loaded key: says to restore a backup after, and shows the API error', async () => {
    const calls = card(status({ enabled: false, health: 'error', store: '', detail: 'The keyring does not open.' }), {
      'POST /api/v1/admin/secrets/store': () => json(409, { error: { code: 'conflict', message: 'the store does not work' } }),
    })
    fireEvent.click(await screen.findByRole('radio', { name: 'auto (picks secret-service)' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use this store' }))
    const d = await dialog('Change the key store')
    expect(within(d).getByText(/The relay has 3 secrets but no loaded key\./)).toBeTruthy()
    fireEvent.click(within(d).getByRole('button', { name: 'Use auto' }))
    expect((await within(d).findByRole('alert')).textContent).toContain('The store does not work.')
    expect(calls.find((c) => c.path.endsWith('/store'))!.body).toEqual({ store: 'auto', confirm: true })
  })
})

describe('passphrase strength', () => {
  it('rates by length and character classes', () => {
    expect(passphraseStrength('short')).toBe('too short')
    expect(passphraseStrength('abcdefghijkl')).toBe('weak')
    expect(passphraseStrength('Abcdefghijk1')).toBe('fair')
    expect(passphraseStrength('Correct horse battery 9')).toBe('strong')
  })
})

describe('secret store card: clock check', () => {
  const clock = { checked_at: '2026-11-02T10:00:00Z', source: 'api.github.com', offset_ms: 0 }

  it('warns when the relay clock is off', async () => {
    card(status({ clock: { ...clock, offset_ms: -12_400, ok: false } }))
    const note = await screen.findByRole('note')
    expect(note.textContent).toContain('The relay clock is off by 12 s compared with api.github.com (behind).')
    expect(note.textContent).toContain('TOTP codes of the relay can fail.')
  })

  it('shows a quiet line when the check failed', async () => {
    card(status({ clock: { ...clock, ok: false, error: 'dial tcp: i/o timeout' } }))
    expect(await screen.findByText('Clock check failed: dial tcp: i/o timeout')).toBeTruthy()
    expect(screen.queryByText(/The relay clock is off/)).toBeNull()
  })

  it('says nothing when the clock is in order', async () => {
    card(status({ clock: { ...clock, offset_ms: 300, ok: true } }), {}, false)
    await screen.findByText('Ready')
    expect(screen.queryByText(/clock/i)).toBeNull()
  })
})
