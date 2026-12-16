import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { ApiClient } from './api/client'
import type { EntranceSettings } from './api/entrances'
import { RelayApi } from './api/relay'
import { SESSION_TOKEN_KEY } from './api/token'
import type { AdminTeam, Me, RelayInfo, Team } from './api/types'
import { EntrancesCard } from './components/relay/EntrancesCard'
import { TeamsTab } from './components/relay/TeamsTab'
import { describeLimits, limitsForm, parseLimits, portRangeError } from './lib/entranceLimits'
import type { RelayView } from './lib/relays'
import { json, mockFetch, type Routes } from './test/helpers'

const FEATURES = ['manage', 'routes', 'relay_ports', 'connect', 'entrance_limits']

const info = (features: string[] = FEATURES): RelayInfo =>
  ({ name: 'r', version: '0.2.21', signup: 'open', plans: { enabled: false }, email_login: false, device_login: true, api_features: features }) as unknown as RelayInfo

const SETTINGS: EntranceSettings = {
  modes: ['connect', 'link', 'public', 'team'],
  routes_url: 'https://apps.relay.example.org',
  routes_url_flag: 'https://apps.relay.example.org',
  relay_ports: '27000-27099',
  relay_ports_flag: '27000-27099',
  limits: { bandwidth_bps: 10_000_000, connections: 50, requests_per_min: 600 },
}

const ME = { id: 'u1', email: 'op@example.org', email_verified: true }

const team = (over: Partial<AdminTeam> = {}): AdminTeam =>
  ({
    id: 't1',
    slug: 'lab',
    name: 'Lab',
    role: 'owner',
    plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
    usage: { members: 2, nodes: 1, dens: 1 },
    settings: { member_node_actions: ['view'], member_den_actions: ['view'] },
    created_at: '2026-10-01T10:00:00Z',
    owners: [ME],
    ...over,
  }) as AdminTeam

function view(features: string[] = FEATURES): RelayView {
  const api = new RelayApi(new ApiClient({ getToken: () => 't' }), 'https://relay.example.org')
  return { url: 'https://relay.example.org', api, info: info(features), accounts: [{ api, me: { context: 'relay', version: 't', user: ME, operator: true } as Me }] }
}

const patches = (calls: { method: string; path: string; body?: Record<string, unknown> }[], path: string) =>
  calls.filter((c) => c.method === 'PATCH' && c.path === path).map((c) => c.body)

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.history.replaceState(null, '', '/')
})

describe('entrance limits lib', () => {
  it('reads MB/s, connections and requests; empty and 0 are no limit', () => {
    expect(limitsForm(SETTINGS.limits)).toEqual({ bandwidth: '10', connections: '50', requests: '600' })
    expect(limitsForm(null)).toEqual({ bandwidth: '', connections: '', requests: '' })
    expect(parseLimits({ bandwidth: '2.5', connections: '', requests: '0' })).toEqual({ bandwidth_bps: 2_500_000, connections: 0, requests_per_min: 0 })
    expect(() => parseLimits({ bandwidth: '', connections: '1.5', requests: '' })).toThrow(/Connections must be a whole number/)
    expect(() => parseLimits({ bandwidth: '-1', connections: '', requests: '' })).toThrow(/Bandwidth/)
    expect(describeLimits(SETTINGS.limits)).toBe('10 MB/s · 50 connections · 600 requests/min')
    expect(describeLimits({ bandwidth_bps: 0, connections: 0, requests_per_min: 0 })).toBe('No limits')
  })

  it('checks the relay port range a-b', () => {
    expect(portRangeError('')).toBeNull()
    expect(portRangeError('20000-20099')).toBeNull()
    expect(portRangeError('1-65535')).toBeNull()
    for (const bad of ['0-10', '10-5', '20000', '1-65536', 'a-b', '20000-']) expect(portRangeError(bad)).toMatch(/a-b/)
  })
})

describe('relay admin: Entrances card', () => {
  function card(routes: Routes = {}, features?: string[]) {
    const calls = mockFetch({ 'GET /api/v1/admin/entrances': () => json(200, SETTINGS), ...routes })
    const onChanged = vi.fn()
    render(<EntrancesCard view={view(features)} onChanged={onChanged} />)
    return { calls, onChanged }
  }

  it('loads the modes, the flag values and the default limits', async () => {
    card()
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    const box = (name: RegExp) => within(form).getByRole('checkbox', { name }) as HTMLInputElement
    expect(box(/^Team/).checked).toBe(true)
    expect(box(/^Public/).checked).toBe(true)
    expect(box(/^Relay ports/).checked).toBe(false)
    expect(box(/^Relay ports/).closest('label')!.textContent).toContain('Anyone on the internet can reach them.')
    expect(box(/^Team/).closest('label')!.textContent).not.toContain('Anyone on the internet')
    const routes = within(form).getByLabelText(/^Routes URL/) as HTMLInputElement
    expect(routes.value).toBe('')
    expect(routes.placeholder).toBe('https://apps.relay.example.org')
    expect(within(form).getByText(/Empty: the --routes-url flag applies/)).toBeTruthy()
    expect((within(form).getByLabelText(/^Relay port range/) as HTMLInputElement).placeholder).toBe('27000-27099')
    expect((within(form).getByLabelText('Bandwidth (MB/s)') as HTMLInputElement).value).toBe('10')
    expect((within(form).getByLabelText('Connections') as HTMLInputElement).value).toBe('50')
    expect((within(form).getByLabelText('Requests per minute') as HTMLInputElement).value).toBe('600')
    expect((within(form).getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('hides the fields of features the relay does not have', async () => {
    card({}, ['manage', 'routes'])
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    // relay_ports is set now, so its field stays; port and connect modes stay only when on.
    expect(within(form).queryByRole('checkbox', { name: /^Relay ports/ })).toBeNull()
    expect(within(form).getByRole('checkbox', { name: /^Connect/ })).toBeTruthy()
    expect(within(form).queryByLabelText('Bandwidth (MB/s)')).toBeNull()
  })

  it('warns about one shared routes address', async () => {
    card({ 'GET /api/v1/admin/entrances': () => json(200, { ...SETTINGS, routes_mode: 'shared' }) })
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    expect(within(form).getByRole('alert').textContent).toContain('Routes run only while the relay has one team')
  })

  it('has no warning for a host for each route', async () => {
    card({ 'GET /api/v1/admin/entrances': () => json(200, { ...SETTINGS, routes_url: 'https://*.apps.relay.example.org', routes_mode: 'wildcard' }) })
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    expect(within(form).queryByRole('alert')).toBeNull()
  })

  it('saves only the changed fields', async () => {
    const next: EntranceSettings = { ...SETTINGS, modes: ['connect', 'link', 'port', 'public', 'team'], limits: { ...SETTINGS.limits, connections: 0 } }
    const { calls, onChanged } = card({ 'PATCH /api/v1/admin/entrances': () => json(200, next) })
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    fireEvent.click(within(form).getByRole('checkbox', { name: /^Relay ports/ }))
    fireEvent.change(within(form).getByLabelText('Connections'), { target: { value: '' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(patches(calls, '/api/v1/admin/entrances')).toHaveLength(1))
    expect(patches(calls, '/api/v1/admin/entrances')[0]).toEqual({
      modes: ['team', 'link', 'public', 'port', 'connect'],
      limits: { bandwidth_bps: 10_000_000, connections: 0, requests_per_min: 600 },
    })
    expect(await within(form).findByText('Saved.')).toBeTruthy()
    expect(onChanged).toHaveBeenCalled()
    expect((within(form).getByRole('checkbox', { name: /^Relay ports/ }) as HTMLInputElement).checked).toBe(true)
  })

  it('sends a new routes URL and port range, and refuses a bad range', async () => {
    const { calls } = card({ 'PATCH /api/v1/admin/entrances': () => json(200, SETTINGS) })
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    fireEvent.change(within(form).getByLabelText(/^Relay port range/), { target: { value: '30000-29999' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    expect((await within(form).findByRole('alert')).textContent).toContain('1 ≤ a ≤ b ≤ 65535')
    expect(patches(calls, '/api/v1/admin/entrances')).toHaveLength(0)

    fireEvent.change(within(form).getByLabelText(/^Relay port range/), { target: { value: '30000-30009' } })
    fireEvent.change(within(form).getByLabelText(/^Routes URL/), { target: { value: 'https://apps.example.com' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(patches(calls, '/api/v1/admin/entrances')).toHaveLength(1))
    expect(patches(calls, '/api/v1/admin/entrances')[0]).toEqual({ routes_url: 'https://apps.example.com', relay_ports: '30000-30009' })
  })

  it('shows the error of the relay', async () => {
    card({ 'PATCH /api/v1/admin/entrances': () => json(400, { error: { code: 'bad_request', message: 'routes_url: want https://host' } }) })
    const form = await screen.findByRole('form', { name: 'Entrance settings' })
    fireEvent.change(within(form).getByLabelText(/^Routes URL/), { target: { value: 'https://x.example/path' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    expect((await within(form).findByRole('alert')).textContent).toContain('Routes_url: want https://host')
  })
})

describe('relay admin: team limits', () => {
  function tab(teams: AdminTeam[], routes: Routes = {}, features?: string[]) {
    const calls = mockFetch({
      'GET /api/v1/admin/teams': () => json(200, teams),
      'GET /api/v1/admin/entrances': () => json(200, SETTINGS),
      ...routes,
    })
    render(<TeamsTab view={view(features)} manage onChanged={() => {}} />)
    return calls
  }
  const menu = async (name: string) => {
    fireEvent.click(await screen.findByLabelText(`Actions for ${name}`))
    const details = screen.getByLabelText(`Actions for ${name}`).closest('details') as HTMLElement
    fireEvent.click(within(details).getByRole('button', { name: 'Entrance limits' }))
    return screen.findByRole('dialog', { name: `Entrance limits of ${name}` })
  }

  it('marks a team with an override and sets an override', async () => {
    const own = { bandwidth_bps: 2_000_000, connections: 10, requests_per_min: 120 }
    const calls = tab([team(), team({ id: 't2', name: 'Ops', entrance_limits: own })], {
      'PATCH /api/v1/admin/teams/t1': () => json(200, team({ entrance_limits: own })),
    })
    const table = await screen.findByRole('table', { name: 'Teams of the relay' })
    const chips = within(table).getAllByText('Limits')
    expect(chips).toHaveLength(1)
    expect(chips[0].getAttribute('title')).toBe('Own entrance limits: 2 MB/s · 10 connections · 120 requests/min')
    expect(chips[0].closest('tr')!.textContent).toContain('Ops')

    const dialog = await menu('Lab')
    expect(await within(dialog).findByText(/10 MB\/s · 50 connections · 600 requests\/min/)).toBeTruthy()
    expect((within(dialog).getByRole('button', { name: 'Save limits' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Own limits for this team' }))
    fireEvent.change(within(dialog).getByLabelText('Bandwidth (MB/s)'), { target: { value: '2' } })
    fireEvent.change(within(dialog).getByLabelText('Connections'), { target: { value: '10' } })
    fireEvent.change(within(dialog).getByLabelText('Requests per minute'), { target: { value: '120' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save limits' }))
    await waitFor(() => expect(patches(calls, '/api/v1/admin/teams/t1')).toEqual([{ entrance_limits: own }]))
  })

  it('clears an override with null', async () => {
    const own = { bandwidth_bps: 2_000_000, connections: 10, requests_per_min: 120 }
    const calls = tab([team({ entrance_limits: own })], { 'PATCH /api/v1/admin/teams/t1': () => json(200, team()) })
    const dialog = await menu('Lab')
    expect((within(dialog).getByLabelText('Connections') as HTMLInputElement).value).toBe('10')
    fireEvent.click(within(dialog).getByRole('radio', { name: /^Use the relay defaults/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save limits' }))
    await waitFor(() => expect(patches(calls, '/api/v1/admin/teams/t1')).toEqual([{ entrance_limits: null }]))
  })

  it('has no limits action or chip without the entrance_limits feature', async () => {
    tab([team({ entrance_limits: { bandwidth_bps: 1, connections: 0, requests_per_min: 0 } })], {}, ['manage'])
    const table = await screen.findByRole('table', { name: 'Teams of the relay' })
    expect(within(table).queryByText('Limits')).toBeNull()
    fireEvent.click(screen.getByLabelText('Actions for Lab'))
    expect(screen.queryByRole('button', { name: 'Entrance limits' })).toBeNull()
  })
})

describe('team settings and rules: entrance actions', () => {
  const T: Team = team({ settings: { member_node_actions: ['view'], member_den_actions: ['view', 'expose.port'] } })

  function teamApp(path: string, features: string[], routes: Routes = {}) {
    localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
    window.history.replaceState(null, '', path)
    return mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'relay', user: ME, team: T, teams: [T], version: 't' }),
      'GET /api/v1/relay/info': () => json(200, info(features)),
      'GET /api/v1/teams/t1': () => json(200, T),
      'GET /api/v1/teams/t1/rules': () => json(200, []),
      'GET /api/v1/teams/t1/members': () => json(200, []),
      'GET /api/v1/teams/t1/groups': () => json(200, []),
      'GET /api/v1/teams/t1/nodes': () => json(200, []),
      'GET /api/v1/nodes': () => json(200, []),
      ...routes,
    })
  }

  it('member defaults show the new den actions with the help of the rule editor', async () => {
    teamApp('/teams/t1/settings', FEATURES)
    render(<App />)
    const form = await screen.findByRole('form', { name: 'Team settings' })
    const group = within(form).getByRole('group', { name: 'On dens of other members' })
    await waitFor(() => expect(within(group).getByRole('checkbox', { name: /^expose\.public / })).toBeTruthy())
    const names = within(group)
      .getAllByRole('checkbox')
      .map((c) => c.closest('label')!.textContent)
    expect(names).toContain('forward (forward ports (use gives it too, unless a rule denies forward))')
    expect(names).toContain('expose.team (share a port as a relay route with team members (the creator has it))')
    expect(names).toContain('expose.link (share a port as a relay route with a secret link (the creator has it))')
    expect(names).toContain('expose.port (share a port as a public TCP or UDP port of the relay (needs a rule, or a manager))')
    expect(names).toContain('connect (open a connect entrance with knoll connect (who may view it has it, unless a rule denies it))')
  })

  it('an older relay shows forward, and a stored feature action, but not the other new actions', async () => {
    teamApp('/teams/t1/settings', ['manage', 'secrets'])
    render(<App />)
    const form = await screen.findByRole('form', { name: 'Team settings' })
    const group = within(form).getByRole('group', { name: 'On dens of other members' })
    await waitFor(() => expect(within(group).getByRole('checkbox', { name: /^forward / })).toBeTruthy())
    expect((within(group).getByRole('checkbox', { name: /^expose\.port / }) as HTMLInputElement).checked).toBe(true)
    expect(within(group).queryByRole('checkbox', { name: /^expose\.team / })).toBeNull()
    expect(within(group).queryByRole('checkbox', { name: /^connect / })).toBeNull()
  })

  it('the rule editor offers each new action only with its relay feature', async () => {
    teamApp('/teams/t1/rules', ['manage', 'routes'])
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Add a rule' }))
    const form = await screen.findByRole('form', { name: 'New rule' })
    fireEvent.change(within(form).getByLabelText('What'), { target: { value: 'dens' } })
    await waitFor(() => expect(within(form).getByRole('checkbox', { name: /^expose\.public / })).toBeTruthy())
    expect(within(form).getByRole('checkbox', { name: /^forward / })).toBeTruthy()
    expect(within(form).queryByRole('checkbox', { name: /^expose\.port / })).toBeNull()
    expect(within(form).queryByRole('checkbox', { name: /^connect / })).toBeNull()
  })
})
