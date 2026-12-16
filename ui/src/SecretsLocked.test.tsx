import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Me, Profile, RelayInfo, SecretsInfo, SecretsStoreStatus, Team } from './api/types'
import { DISMISS_KEY } from './components/SecretsLockedBanner'
import { announceSecretsStore } from './lib/secrets'
import { json, mockFetch, type Routes } from './test/helpers'

const USER = { id: 'u1', email: 'me@example.com', email_verified: true }
const TEAM = {
  id: 't1',
  slug: 'lab',
  name: 'Lab',
  role: 'owner',
  plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
  usage: { members: 1, nodes: 0, dens: 0 },
  settings: { member_node_actions: ['view'], member_den_actions: ['view'] },
} as Team

const info = (secrets: SecretsInfo | undefined, version = '0.2.17'): RelayInfo => ({
  name: 'r',
  version,
  signup: 'invite',
  plans: { enabled: false } as never,
  email_login: false,
  device_login: true,
  api_features: ['manage', 'secret_use', 'secrets', 'secrets_admin', 'upgrade'],
  secrets,
})

const ON: SecretsInfo = { enabled: true }
const OFF: SecretsInfo = { enabled: false }
const LOCKED: SecretsInfo = { enabled: false, locked: true }
/** What the operator gets from a locked relay. */
const LOCKED_OP: SecretsInfo = { enabled: false, locked: true, store: 'file', health: 'locked', detail: 'Type the passphrase.' }

interface RelaySpec {
  host: string
  operator: boolean
  /** The relay info; a function reads the current state. */
  secrets: () => SecretsInfo | undefined
  version?: string
}

const prefix = (host: string) => `/api/v1/profiles/me%40${host}/relay/api/v1`

/** Local hub with one profile for each relay. */
function hubApp(path: string, relays: RelaySpec[], routes: Routes = {}) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const profiles: Profile[] = relays.map((r) => ({ name: `me@${r.host}`, relay_url: `https://${r.host}`, user: USER, current: false, valid: true }))
  const relayRoutes: Routes = {}
  for (const r of relays) {
    const P = prefix(r.host)
    const me: Me = { context: 'relay', version: '0.2.17', user: USER, teams: [TEAM], team: TEAM, operator: r.operator }
    relayRoutes[`GET ${P}/me`] = () => json(200, me)
    relayRoutes[`GET ${P}/relay/info`] = () => json(200, info(r.secrets(), r.version))
  }
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.17' }),
    'GET /api/v1/settings': () => json(200, { node_name: 'x', default_runtime: 'auto', onboarded: true }),
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, profiles),
    ...relayRoutes,
    ...routes,
  })
  render(<App />)
  return calls
}

const banner = () => screen.queryByRole('region', { name: 'Locked secrets' })
const findBanner = () => screen.findByRole('region', { name: 'Locked secrets' })
/** Every relay answered its info call at least once. */
const infoAsked = async (calls: { path: string }[], hosts: string[]) =>
  waitFor(() => expect(hosts.every((h) => calls.some((c) => c.path === `${prefix(h)}/relay/info`))).toBe(true))

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
  sessionStorage.removeItem(DISMISS_KEY)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.history.replaceState(null, '', '/')
})

describe('locked secrets banner', () => {
  it('stays away when no relay is locked, also for a store that is off', async () => {
    const calls = hubApp('/dens', [
      { host: 'one.example', operator: true, secrets: () => ON },
      { host: 'two.example', operator: true, secrets: () => ({ ...OFF, health: 'off' }) },
    ])
    await infoAsked(calls, ['one.example', 'two.example'])
    await screen.findByRole('navigation', { name: 'Main' })
    expect(banner()).toBeNull()
  })

  it('one locked relay: the operator gets Unlock to the relay settings', async () => {
    hubApp('/dens', [
      { host: 'one.example', operator: true, secrets: () => LOCKED_OP },
      { host: 'two.example', operator: false, secrets: () => ON },
    ])
    const b = await findBanner()
    expect(b.textContent).toContain('Secrets are locked on one.example. Dens that use secrets do not start.')
    expect(b.textContent).not.toContain('Ask the')
    expect(within(b).getByRole('link', { name: 'Unlock' }).getAttribute('href')).toBe('/relays/one.example/settings#unlock')
  })

  it('two locked relays: one banner, Unlock for the operator relay, ask for the other', async () => {
    hubApp('/nodes', [
      { host: 'one.example', operator: true, secrets: () => LOCKED_OP },
      { host: 'two.example', operator: false, secrets: () => LOCKED },
    ])
    const b = await findBanner()
    expect(b.textContent).toContain('Secrets are locked on 2 relays: one.example and two.example.')
    expect(b.textContent).toContain('Ask the operator of two.example to unlock them.')
    const links = within(b).getAllByRole('link')
    expect(links.map((l) => l.textContent)).toEqual(['Unlock one.example'])
    expect(screen.getAllByRole('region', { name: 'Locked secrets' })).toHaveLength(1)
  })

  it('a member: no Unlock, ask the relay operator', async () => {
    hubApp('/relays', [
      { host: 'one.example', operator: false, secrets: () => LOCKED },
      { host: 'two.example', operator: false, secrets: () => LOCKED },
    ])
    const b = await findBanner()
    expect(b.textContent).toContain('Ask the relay operator to unlock them.')
    expect(within(b).queryByRole('link')).toBeNull()
    // The Relays table shows the lock to the member too.
    const row = await screen.findByRole('row', { name: 'one.example' })
    expect(within(row.querySelector('td.c-secrets') as HTMLElement).getByText('Locked')).toBeTruthy()
  })

  it('an older relay tells only its operator: locked from the health', async () => {
    hubApp('/dens', [
      { host: 'one.example', operator: true, version: '0.2.16', secrets: () => ({ enabled: false, store: 'file', health: 'locked' }) },
      { host: 'two.example', operator: false, version: '0.2.16', secrets: () => OFF },
    ])
    const b = await findBanner()
    expect(b.textContent).toContain('Secrets are locked on one.example.')
    expect(b.textContent).not.toContain('two.example')
  })

  it('dismiss hides it for the session, and it comes back when the list changes', async () => {
    let two: SecretsInfo = ON
    hubApp('/dens', [
      { host: 'one.example', operator: true, secrets: () => LOCKED_OP },
      { host: 'two.example', operator: true, secrets: () => two },
    ])
    const b = await findBanner()
    fireEvent.click(within(b).getByRole('button', { name: 'Dismiss' }))
    expect(banner()).toBeNull()
    expect(sessionStorage.getItem(DISMISS_KEY)).toBe('https://one.example')

    two = LOCKED_OP
    act(() => announceSecretsStore())
    expect((await findBanner()).textContent).toContain('2 relays')
  })

  it('Unlock opens the passphrase field, and the banner goes after the unlock', async () => {
    let one: SecretsInfo = LOCKED_OP
    const locked: SecretsStoreStatus = {
      enabled: false,
      store: 'file',
      setting: 'file',
      setting_stored: true,
      health: 'locked',
      detail: 'Type the passphrase.',
      unlock: true,
      keys: 0,
      key_id: '',
      secrets: 1,
      versions: 1,
    }
    const P = prefix('one.example')
    const calls = hubApp('/dens', [{ host: 'one.example', operator: true, secrets: () => one }], {
      [`GET ${P}/admin/usage`]: () => json(200, { users: 1, teams: 1, nodes: 0, online_nodes: 0, dens: 0, paid_teams: 0, paid_seats: 0 }),
      [`GET ${P}/admin/settings`]: () => json(200, { signup: 'invite', signup_flag: 'invite', signup_stored: false, public_url: '', owner_email: '', plans: false }),
      [`GET ${P}/admin/secrets`]: () => json(200, locked),
      [`GET ${P}/admin/secrets/stores`]: () => json(200, { stores: [] }),
      [`POST ${P}/admin/secrets/unlock`]: () => {
        one = ON
        return json(200, { ...locked, enabled: true, health: 'ok', detail: '', keys: 1, key_id: 'k1' })
      },
    })
    fireEvent.click(within(await findBanner()).getByRole('link', { name: 'Unlock' }))
    expect(window.location.pathname + window.location.hash).toBe('/relays/one.example/settings#unlock')
    const field = await screen.findByLabelText('Passphrase')
    await waitFor(() => expect(document.activeElement).toBe(field))

    fireEvent.change(field, { target: { value: 'correct horse battery' } })
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }))
    await waitFor(() => expect(banner()).toBeNull())
    expect(calls.some((c) => c.method === 'POST' && c.path === `${P}/admin/secrets/unlock`)).toBe(true)
    expect(sessionStorage.getItem(DISMISS_KEY)).toBeNull()
  })
})
