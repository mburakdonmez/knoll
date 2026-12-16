import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY, SESSION_TOKEN_KEY } from './api/token'
import type { Profile, RelayInfo, Secret, Team } from './api/types'
import { json, mockFetch, type Routes } from './test/helpers'

const PLANS: RelayInfo['plans'] = {
  enabled: false,
  free_members: 0,
  free_nodes: 0,
  free_dens: 0,
  free_seats: 0,
  seat_members: 0,
  seat_nodes: 0,
  seat_dens: 0,
  seat_price_usd: 0,
  billing: false,
}
const OLD: RelayInfo = { name: 'r', version: '0.2.3', signup: 'open', plans: PLANS, email_login: false, device_login: true, api_features: ['upgrade'] }
const NEW: RelayInfo = { ...OLD, version: '0.2.12', api_features: ['secret_use', 'secrets', 'upgrade'], secrets: { enabled: true } }
const USER = { id: 'u1', email: 'demo@x.org', email_verified: true }
const DAY = 864e5

const team = (over: Partial<Team> = {}): Team => ({
  id: 't1',
  slug: 'acme',
  name: 'Acme',
  role: 'owner',
  plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
  usage: { members: 2, nodes: 0, dens: 0 },
  settings: { member_node_actions: ['view', 'create'], member_den_actions: ['view'], member_secret_actions: ['list', 'use'] },
  ...over,
})
const T1 = team()
const T2 = team({ id: 't2', slug: 'side', name: 'Side', role: 'member' })

const secret = (over: Partial<Secret> = {}): Secret => ({
  id: 's1',
  name: 'db-password',
  description: 'Postgres',
  tags: ['prod'],
  version: 2,
  versions: 2,
  size: 12,
  binary: false,
  created_at: new Date(Date.now() - 10 * DAY).toISOString(),
  updated_at: new Date(Date.now() - DAY).toISOString(),
  allowed: ['list', 'use', 'read', 'write', 'delete', 'manage'],
  usable_by: 2,
  ...over,
})

const LISTS: Routes = {
  'GET /api/v1/teams/t1/secrets': () => json(200, [secret()]),
  'GET /api/v1/teams/t2/secrets': () => json(200, [secret({ id: 's2', name: 'api-token', description: '', tags: ['ci'], allowed: ['list', 'use'] })]),
}

function relayApp(path: string, routes: Routes, info: RelayInfo = NEW, operator = false) {
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  const me = { context: 'relay', user: USER, team: T1, teams: [T1, T2], version: 't', operator }
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, me),
    'GET /api/v1/relay/info': () => json(200, info),
    'GET /api/v1/teams/t1': () => json(200, T1),
    'GET /api/v1/nodes': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

const nav = () => screen.findByRole('navigation', { name: 'Main' })

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.history.replaceState(null, '', '/')
})

describe('Secrets in the main navigation', () => {
  it('shows Secrets after Nodes on a relay with secrets', async () => {
    relayApp('/dens', { 'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }) })
    const links = within(await nav()).getAllByRole('link').map((a) => a.textContent)
    expect(links.slice(0, 4)).toEqual(['Dens', 'Nodes', 'Secrets', 'Relays'])
  })

  it('has no Secrets on a relay without the feature', async () => {
    relayApp('/dens', { 'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }) }, OLD)
    const n = await nav()
    expect(within(n).getByRole('link', { name: 'Nodes' })).toBeTruthy()
    expect(within(n).queryByRole('link', { name: 'Secrets' })).toBeNull()
  })

  it('shows Secrets on a local hub when the relay of a profile has secrets', async () => {
    const p: Profile = { name: 'me@relay', relay_url: 'https://relay.test', user: USER, current: true, valid: true }
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes')
    mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () => json(200, []),
      'GET /api/v1/profiles': () => json(200, [p]),
      'GET /api/v1/profiles/me%40relay/relay/api/v1/relay/info': () => json(200, NEW),
    })
    render(<App />)
    expect(await within(await nav()).findByRole('link', { name: 'Secrets' })).toBeTruthy()
  })
})

describe('Secrets page', () => {
  it('lists the secrets of every team with what the user can do', async () => {
    relayApp('/secrets', LISTS)
    const table = await screen.findByRole('table', { name: 'Secrets' })
    const [, first, second] = within(table).getAllByRole('row')
    expect(within(first).getByRole('link', { name: 'db-password' }).getAttribute('href')).toBe('/secrets/relay/t1/db-password')
    expect(within(first).getByText('Acme')).toBeTruthy()
    expect(within(within(first).getByLabelText('You can on db-password')).getAllByText(/./).map((c) => c.textContent)).toEqual([
      'use',
      'read',
      'write',
      'manage',
    ])
    expect(within(second).getByText('Side')).toBeTruthy()
    expect(within(within(second).getByLabelText('You can on api-token')).getAllByText(/./).map((c) => c.textContent)).toEqual(['use'])
  })

  it('filters by tag, team and text in the query string', async () => {
    relayApp('/secrets', LISTS)
    const table = await screen.findByRole('table', { name: 'Secrets' })
    await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(3))
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'ci' } })
    expect(window.location.search).toBe('?tag=ci')
    await waitFor(() => expect(within(table).queryByRole('link', { name: 'db-password' })).toBeNull())
    expect(within(table).getByRole('link', { name: 'api-token' })).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('Team'), { target: { value: 'relay|t1' } })
    expect(new URLSearchParams(window.location.search).get('team')).toBe('relay|t1')
    await waitFor(() => expect(within(table).queryByRole('link', { name: 'api-token' })).toBeNull())
    fireEvent.change(screen.getByLabelText('Search secrets'), { target: { value: 'nothing-like-this' } })
    expect(await screen.findByText(/No secret matches/)).toBeTruthy()
  })

  it('creates a secret in the team that the user picks', async () => {
    const calls = relayApp('/secrets', { ...LISTS, 'POST /api/v1/teams/t2/secrets': () => json(201, secret({ name: 'new-key' })) })
    await screen.findByRole('table', { name: 'Secrets' })
    fireEvent.click(screen.getByRole('button', { name: 'New secret' }))
    const picker = await screen.findByRole('form', { name: 'Choose a team' })
    fireEvent.change(within(picker).getByLabelText(/^Team/), { target: { value: '1' } })
    fireEvent.click(within(picker).getByRole('button', { name: 'Continue' }))
    const dialog = await screen.findByRole('dialog', { name: 'New secret' })
    await waitFor(() => expect(within(dialog).queryByLabelText('Value')).toBeTruthy())
    fireEvent.change(within(dialog).getByLabelText(/^Name/), { target: { value: 'new-key' } })
    fireEvent.change(within(dialog).getByLabelText('Value'), { target: { value: 's3cret' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create secret' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/teams/t2/secrets')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).toMatchObject({ name: 'new-key', value: 's3cret' })
  })

  it('opens the details of a secret as a page', async () => {
    relayApp('/secrets', {
      ...LISTS,
      'GET /api/v1/teams/t1/secrets/db-password': () => json(200, secret()),
      'GET /api/v1/teams/t1/secrets/db-password/versions': () =>
        json(200, [{ version: 2, size: 12, binary: false, current: true, created_at: new Date().toISOString() }]),
    })
    fireEvent.click(await screen.findByRole('link', { name: 'db-password' }))
    expect(window.location.pathname).toBe('/secrets/relay/t1/db-password')
    expect(await screen.findByRole('heading', { name: 'db-password' })).toBeTruthy()
    expect(await screen.findByRole('table', { name: 'Versions' })).toBeTruthy()
    expect(screen.getByRole('tab', { name: 'Audit' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Reveal' })).toBeTruthy()
  })

  it('links the rows of the team Secrets tab to the same page', async () => {
    relayApp('/teams/t1/secrets', LISTS)
    const link = await screen.findByRole('link', { name: 'Details of db-password' })
    expect(link.getAttribute('href')).toBe('/secrets/relay/t1/db-password')
    expect(screen.getByRole('link', { name: 'Versions and access of db-password' }).getAttribute('href')).toBe('/secrets/relay/t1/db-password')
  })

  it('explains secrets when there are none', async () => {
    relayApp('/secrets', { 'GET /api/v1/teams/t1/secrets': () => json(200, []), 'GET /api/v1/teams/t2/secrets': () => json(200, []) })
    expect(await screen.findByRole('heading', { name: 'No secrets yet' })).toBeTruthy()
    expect(screen.getByText(/Attach a secret to a den when you create it/)).toBeTruthy()
  })

  it('shows a banner with the relay settings link when the store is off', async () => {
    relayApp('/secrets', {}, { ...NEW, secrets: { enabled: false, health: 'off' } }, true)
    const banner = await screen.findByRole('alert')
    expect(banner.textContent).toContain('Secrets are off on')
    const link = within(banner).getByRole('link', { name: 'Set up the secret store' })
    expect(link.getAttribute('href')).toMatch(/^\/relays\/[^/]+\/settings$/)
  })

  it('says locked, not off, when the store is locked: the operator gets the unlock link', async () => {
    relayApp('/secrets', {}, { ...NEW, secrets: { enabled: false, locked: true, store: 'file', health: 'locked' } }, true)
    const banner = await screen.findByRole('alert')
    expect(banner.textContent).toContain('Secrets are locked on')
    expect(banner.textContent).not.toContain('off')
    const link = within(banner).getByRole('link', { name: 'Unlock them in the relay settings' })
    expect(link.getAttribute('href')).toMatch(/^\/relays\/[^/]+\/settings#unlock$/)
    expect(within(banner).queryByRole('link', { name: 'Set up the secret store' })).toBeNull()
  })

  it('says locked to the operator of an older relay without the locked field', async () => {
    relayApp('/secrets', {}, { ...NEW, secrets: { enabled: false, store: 'file', health: 'locked' } }, true)
    expect((await screen.findByRole('alert')).textContent).toContain('Secrets are locked on')
  })

  it('says locked to a member: ask the relay operator to unlock them', async () => {
    relayApp('/secrets', {}, { ...NEW, secrets: { enabled: false, locked: true } })
    const banner = await screen.findByRole('alert')
    expect(banner.textContent).toContain('Secrets are locked on')
    expect(banner.textContent).toContain('Ask the relay operator to unlock them.')
    expect(within(banner).queryByRole('link')).toBeNull()
    // The banner on every page says the same.
    expect((await screen.findByRole('region', { name: 'Locked secrets' })).textContent).toContain('Ask the relay operator to unlock them.')
  })

  it('shows the banner when the team lists answer 503', async () => {
    const off = () => json(503, { error: { code: 'unavailable', message: 'secrets are locked' } })
    relayApp('/secrets', { 'GET /api/v1/teams/t1/secrets': off, 'GET /api/v1/teams/t2/secrets': off })
    expect((await screen.findByRole('alert')).textContent).toContain('Ask the relay operator.')
  })
})

describe('TOTP secret on the Secrets page', () => {
  const TOTP: RelayInfo = { ...NEW, version: '0.2.15', api_features: ['secret_use', 'secrets', 'totp', 'upgrade'] }
  const github = secret({ name: 'github-2fa', description: '', kind: 'totp', totp: { issuer: 'GitHub', account: 'ops', algorithm: 'SHA1', digits: 6, period: 30 } })

  it('has Show code in the list and on the page, Reveal seed, and the audit label', async () => {
    const calls = relayApp(
      '/secrets',
      {
        ...LISTS,
        'GET /api/v1/teams/t1/secrets': () => json(200, [github]),
        'GET /api/v1/teams/t1/secrets/github-2fa': () => json(200, github),
        'GET /api/v1/teams/t1/secrets/github-2fa/versions': () =>
          json(200, [{ version: 2, size: 90, binary: false, current: true, created_at: new Date().toISOString(), kind: 'totp' }]),
        'GET /api/v1/teams/t1/secrets/github-2fa/audit': () =>
          json(200, [{ id: 1, at: new Date().toISOString(), team_id: 't1', secret: 'github-2fa', action: 'otp_show', version: 2, user: USER }]),
        'GET /api/v1/teams/t1/members': () => json(200, []),
        'POST /api/v1/teams/t1/secrets/github-2fa/otp': () =>
          json(200, { name: 'github-2fa', version: 2, code: '654321', expires_in: 20, expires_at: new Date(Date.now() + 20_000).toISOString(), period: 30, digits: 6 }),
      },
      TOTP,
    )
    const table = await screen.findByRole('table', { name: 'Secrets' })
    expect(within(table).getByText('GitHub · ops')).toBeTruthy()
    expect(within(table).getByRole('button', { name: 'Show code of github-2fa' })).toBeTruthy()

    fireEvent.click(within(table).getByRole('link', { name: 'github-2fa' }))
    expect(await screen.findByRole('heading', { name: 'github-2fa' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Reveal seed' })).toBeTruthy()
    const versions = await screen.findByRole('table', { name: 'Versions' })
    expect(within(versions).getByRole('button', { name: 'Reveal version 2' }).textContent).toBe('Reveal seed')

    fireEvent.click(screen.getByRole('button', { name: 'Show code' }))
    const dialog = await screen.findByRole('dialog', { name: 'Code of github-2fa' })
    expect((await within(dialog).findByLabelText('Current code')).textContent).toBe('654 321')
    expect(within(dialog).getByRole('timer').textContent).toBe('Expires in 20 s')
    expect(calls.filter((c) => c.path.endsWith('/otp'))).toHaveLength(1)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }))

    fireEvent.click(screen.getByRole('tab', { name: 'Audit' }))
    const log = await screen.findByRole('table', { name: 'Audit log' })
    expect(within(log).getByText('Showed code').getAttribute('title')).toBe('otp_show')
  })
})
