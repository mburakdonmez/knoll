import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import css from './styles.css?raw'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { AdminSettings, AdminTeam, AdminUser, AdminUserDetail, Me, NodeSummary, Profile, RelayInfo, Team } from './api/types'
import { json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const P = '/api/v1/profiles/me%40relay/relay/api/v1'
const UNLIMITED = { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' }
const ME = { id: 'u1', email: 'me@example.com', email_verified: true }

const team = (over: Partial<AdminTeam> = {}): AdminTeam =>
  ({
    id: 't1',
    slug: 'lab',
    name: 'Lab',
    role: 'owner',
    plan: UNLIMITED,
    usage: { members: 2, nodes: 3, dens: 1 },
    settings: { member_node_actions: ['view'], member_den_actions: ['view'] },
    created_at: '2026-10-01T10:00:00Z',
    ...over,
  }) as AdminTeam

const info = (over: Partial<RelayInfo> = {}): RelayInfo => ({
  name: 'relay.example',
  version: '0.2.4',
  signup: 'invite',
  plans: { enabled: false } as never,
  email_login: false,
  device_login: true,
  api_features: ['upgrade', 'manage'],
  ...over,
})

const adminUser = (id: string, email: string, over: Partial<AdminUser> = {}): AdminUser => ({
  user: { id, email, email_verified: true, created_at: '2026-10-01T10:00:00Z' },
  disabled: false,
  operator: false,
  teams: 1,
  ...over,
})

const node = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  team_id: 't1',
  team_name: 'Lab',
  name: 'gpu-box',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: false,
  via: 'relay',
  dens: { running: 1, total: 2 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  version: '0.2.4',
  ...over,
})

const SETTINGS: AdminSettings = {
  signup: 'invite',
  signup_flag: 'open',
  signup_stored: true,
  public_url: 'https://relay.example',
  owner_email: 'me@example.com',
  plans: false,
}

/** Local hub with one profile on relay.example. */
function relayApp(path: string, opts: { operator: boolean; info?: RelayInfo; teams?: Team[]; profiles?: Profile[] }, routes: Routes = {}) {
  const profile: Profile = { name: 'me@relay', relay_url: 'https://relay.example', user: ME, current: true, valid: true }
  const teams = opts.teams ?? [team()]
  const me: Me = { context: 'relay', version: '0.2.4', user: ME, teams, team: teams[0], operator: opts.operator }
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.4' }),
    'GET /api/v1/settings': () => json(200, { node_name: 'x', default_runtime: 'auto', onboarded: true }),
    'GET /api/v1/nodes': () => json(200, [node({ ref: 'me@relay:t1:n1', profile: 'me@relay' })]),
    'GET /api/v1/profiles': () => json(200, opts.profiles ?? [profile]),
    [`GET ${P}/me`]: () => json(200, me),
    [`GET ${P}/relay/info`]: () => json(200, opts.info ?? info()),
    [`GET ${P}/admin/usage`]: () => json(200, { users: 2, teams: 1, nodes: 3, online_nodes: 2, dens: 5, paid_teams: 0, paid_seats: 0 }),
    [`GET ${P}/admin/users`]: () => json(200, [adminUser('u1', 'me@example.com', { operator: true }), adminUser('u2', 'ann@example.com')]),
    [`GET ${P}/admin/teams`]: () => json(200, [team({ owners: [ME] }), team({ id: 't2', slug: 'ops', name: 'Ops', role: 'owner', owners: [] })]),
    [`GET ${P}/admin/nodes`]: () => json(200, [node()]),
    [`GET ${P}/admin/settings`]: () => json(200, SETTINGS),
    ...routes,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

/** The drop-down of one table row. */
const rowMenu = (label: string) => screen.getByLabelText(label).closest('details') as HTMLElement

describe('relays table', () => {
  it('shows one line per relay: name, state, role, version, signup, totals, accounts and secrets', async () => {
    relayApp('/relays', { operator: true })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    expect(screen.getByRole('table', { name: 'Relays' }).className).toBe('table compact-table relays-table')
    expect(row.className).toBe('item')
    const name = within(row).getByText('relay.example', { selector: '.row-name' })
    expect(name.getAttribute('title')).toBe('relay.example\nhttps://relay.example\nSignup: invite')
    expect(within(row).getByRole('button', { name: 'Copy relay URL' })).toBeTruthy()
    expect(within(row).getByText('Online')).toBeTruthy()
    expect(within(row).getByText('Operator')).toBeTruthy()
    const cell = (c: string) => row.querySelector(`td.${c}`) as HTMLElement
    expect(within(cell('c-signup')).getByText('invite')).toBeTruthy()
    expect(within(cell('c-signup')).getByRole('tooltip').textContent).toBe('Only people with an invite may sign up.')
    const tips = within(cell('c-counts'))
      .getAllByRole('tooltip')
      .map((t) => t.textContent)
    expect(tips).toEqual(['2 users', '1 team · Yours: Lab (owner)', '2/3 nodes online', '5 dens'])
    const accounts = within(cell('c-accounts')).getAllByRole('tooltip').map((t) => t.textContent)
    expect(accounts).toEqual(['me@example.com'])
    expect(within(row).queryByText(/plan/i)).toBeNull()
    expect(within(row).getByRole('link', { name: 'Details' })).toBeTruthy()
    expect(within(row).getByRole('button', { name: 'Open in browser' })).toBeTruthy()
    expect(within(row).getByRole('button', { name: 'Add account' })).toBeTruthy()
    expect(within(row).queryByRole('button', { name: 'Sign in' })).toBeNull()
  })

  it('a member sees the totals of their teams, no secrets column and no admin calls', async () => {
    const calls = relayApp('/relays', { operator: false })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    expect(await within(row).findByText('Member')).toBeTruthy()
    const tips = within(row.querySelector('td.c-counts') as HTMLElement)
      .getAllByRole('tooltip')
      .map((t) => t.textContent)
    expect(tips).toEqual(['1 team: Lab (owner)', '3 nodes in your teams', '1 den in your teams'])
    expect(screen.queryByRole('columnheader', { name: 'Secrets' })).toBeNull()
    expect(calls.some((c) => c.path.includes('/admin/'))).toBe(false)
  })

  it('the operator sees the state of the secrets store', async () => {
    relayApp('/relays', { operator: true, info: info({ secrets: { enabled: true, store: 'file', health: 'locked' } }) })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    expect(await screen.findByRole('columnheader', { name: 'Secrets' })).toBeTruthy()
    const chip = within(row.querySelector('td.c-secrets') as HTMLElement).getByText('Locked')
    expect(chip.className).toContain('warn-chip')
    expect(within(chip).getByRole('tooltip').textContent).toBe('Secrets store file')
  })

  it('an expired account is marked and gets Sign in instead of Add account', async () => {
    relayApp('/relays', { operator: false }, { [`GET ${P}/me`]: () => json(401, { error: { code: 'unauthorized', message: 'session expired' } }) })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    expect(await within(row).findByRole('button', { name: 'Sign in' })).toBeTruthy()
    expect(within(row).queryByRole('button', { name: 'Add account' })).toBeNull()
    const avatar = row.querySelector('td.c-accounts .avatar') as HTMLElement
    expect(avatar.className).toBe('avatar expired')
    expect(within(row.querySelector('td.c-accounts') as HTMLElement).getByRole('tooltip').textContent).toBe('me@relay · signed out')
    expect(within(row.querySelector('td.c-role') as HTMLElement).getByText('—')).toBeTruthy()
  })

  it('names the page button "Add a relay" and Details opens the relay page', async () => {
    relayApp('/relays', { operator: true })
    expect(await screen.findByRole('button', { name: 'Add a relay' })).toBeTruthy()
    expect(screen.queryByText('Sign in to a relay')).toBeNull()
    const card = await screen.findByRole('row', { name: 'relay.example' })
    fireEvent.click(within(card).getByRole('link', { name: 'Details' }))
    expect(await screen.findByRole('tab', { name: 'Users' })).toBeTruthy()
    expect(window.location.pathname).toBe('/relays/relay.example')
  })

  it('says "Add a relay" in the empty state', async () => {
    relayApp('/relays', { operator: false, profiles: [] })
    expect(await screen.findByText('Add a relay to reach the nodes of your teams from here.')).toBeTruthy()
  })

  it('Add account opens at the login step with the card relay and logs in to it', async () => {
    const calls = relayApp('/relays', { operator: true }, {
      'POST /api/v1/profiles/login': () =>
        json(200, { profile: { name: 'ann@relay', relay_url: 'https://relay.example', user: ME, current: false, valid: true } }),
    })
    const card = await screen.findByRole('row', { name: 'relay.example' })
    fireEvent.click(within(card).getByRole('button', { name: 'Add account' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add an account on relay.example' })
    expect(within(dialog).queryByLabelText('Relay URL')).toBeNull()
    expect(within(dialog).getByText('https://relay.example')).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: 'Change' })).toBeNull()
    fireEvent.click(within(dialog).getByRole('tab', { name: 'One-time token' }))
    fireEvent.change(within(dialog).getByLabelText('One-time login token'), { target: { value: 'wl_abc' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign in with the token' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST' && c.path === '/api/v1/profiles/login')?.body).toMatchObject({
        relay_url: 'https://relay.example',
        method: 'token',
        token: 'wl_abc',
      }),
    )
  })

  it('Add a relay still starts at the URL step', async () => {
    relayApp('/relays', { operator: true })
    const card = await screen.findByRole('row', { name: 'relay.example' })
    fireEvent.click(within(card).getByRole('button', { name: 'Add account' }))
    fireEvent.click(within(await screen.findByRole('dialog', { name: 'Add an account on relay.example' })).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Add a relay' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a relay account' })
    expect((within(dialog).getByPlaceholderText('https://relay.example.org') as HTMLInputElement).value).toBe('')
    expect(within(dialog).queryByRole('tab', { name: 'Browser' })).toBeNull()
  })
})

describe('relays table width', () => {
  /** Table width at each squeeze level: jsdom has no layout, so the test gives the widths. */
  const WIDTHS = [1300, 1250, 1200, 1150, 1100, 1050]
  let room = 2000
  beforeEach(() => {
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe() {}
        disconnect() {}
      },
    )
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('compact-wrap') ? room : 0
    })
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('relays-table') ? WIDTHS[Number(this.dataset.squeeze ?? 0)] : 0
    })
  })
  afterEach(() => vi.restoreAllMocks())

  const table = () => screen.getByRole('table', { name: 'Relays' })
  const level = () => Number(table().dataset.squeeze)
  const counts = (row: HTMLElement) =>
    within(row.querySelector('td.c-counts') as HTMLElement)
      .getAllByRole('tooltip')
      .map((t) => t.textContent)

  it('drops signup, the current version, the Add account text and two counts before the page gets too wide', async () => {
    room = WIDTHS[4]
    relayApp('/relays', { operator: true, info: info({ latest: '0.2.5' }) })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    await waitFor(() => expect(level()).toBe(4))
    expect(screen.queryByRole('columnheader', { name: 'Signup' })).toBeNull()
    expect(row.querySelector('td.c-signup')).toBeNull()
    expect(within(row).queryByText('v0.2.4')).toBeNull()
    expect(within(row).getByText('v0.2.5').closest('.version-update')?.getAttribute('title')).toBe('Knoll v0.2.4. Update available: v0.2.5')
    expect(within(row).getByRole('button', { name: 'Add account' }).textContent).toBe('')
    expect(counts(row)).toEqual(['2 users', '2/3 nodes online'])
    expect(within(row).getByRole('link', { name: 'Details' }).textContent).toBe('Details')
    expect(table().closest('.compact-wrap')?.hasAttribute('data-scroll')).toBe(false)
  })

  it('past the last level the table scrolls in its card, not the page', async () => {
    room = 900
    relayApp('/relays', { operator: true })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    await waitFor(() => expect(table().closest('.compact-wrap')?.hasAttribute('data-scroll')).toBe(true))
    expect(level()).toBe(5)
    expect(within(row).getByRole('link', { name: 'Details' }).textContent).toBe('')
  })

  it('the name keeps a minimum width and the card scrolls only with data-scroll', () => {
    const rule = (selector: string) => css.match(new RegExp(`(?:^|\\n)${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')} \\{([^}]*)\\}`))?.[1] ?? ''
    expect(rule('.relays-table .c-name')).toMatch(/min-width: 12rem/)
    expect(rule('.node-table .c-name')).toMatch(/min-width: 9rem/)
    expect(rule('.compact-wrap[data-scroll]')).toMatch(/overflow-x: auto/)
    // No note or progress row under a relay: errors and remedies live in the upgrade dialog.
    expect(css).not.toMatch(/detail-row|upgrade-refusal|relay-upgrade-panel/)
    expect(css).not.toMatch(/\.relays-table \.c-signup \{\s*display: none/)
  })
})

describe('relay page, operator', () => {
  it('Users: lists, searches and adds a user with a one-time link', async () => {
    const calls = relayApp('/relays/relay.example/users', { operator: true }, {
      [`POST ${P}/admin/users`]: () =>
        json(201, { user: adminUser('u3', 'bob@example.com'), login_link: 'https://relay.example/login/email?token=x', expires_at: '2026-11-07T10:00:00Z' }),
    })
    const table = await screen.findByRole('table', { name: 'Users of the relay' })
    expect(within(table).getByText('ann@example.com')).toBeTruthy()
    // The operator row has no actions.
    expect(within(table).queryByRole('group', { name: /Actions for me@example.com/ })).toBeNull()
    expect(screen.queryByLabelText('Actions for me@example.com')).toBeNull()
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search users' }), { target: { value: 'ann' } })
    expect(within(table).queryByText('me@example.com')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Add user' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a user' })
    fireEvent.change(within(dialog).getByLabelText('Email'), { target: { value: 'bob@example.com' } })
    fireEvent.change(within(dialog).getByLabelText('Name (optional)'), { target: { value: 'Bob' } })
    await within(dialog).findByRole('option', { name: 'Ops' })
    fireEvent.change(within(dialog).getByLabelText('Team'), { target: { value: 't2' } })
    fireEvent.change(within(dialog).getByLabelText('Role'), { target: { value: 'manager' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Add user' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST' && c.path.endsWith('/admin/users'))?.body).toEqual({
        email: 'bob@example.com',
        name: 'Bob',
        team: 't2',
        role: 'manager',
      }),
    )
    const shown = await screen.findByRole('dialog', { name: 'Sign-in link for bob@example.com' })
    expect(within(shown).getByLabelText('Sign-in link').textContent).toBe('https://relay.example/login/email?token=x')
    expect(within(shown).getByText(/works one time and stays valid for 7 days/)).toBeTruthy()
  })

  it('Users: reset login shows the new link', async () => {
    const calls = relayApp('/relays/relay.example/users', { operator: true }, {
      [`POST ${P}/admin/users/u2/reset`]: () => json(200, { login_link: 'https://relay.example/login/email?token=r', expires_at: '2026-11-07T10:00:00Z' }),
    })
    await screen.findByText('ann@example.com')
    fireEvent.click(screen.getByLabelText('Actions for ann@example.com'))
    fireEvent.click(screen.getByRole('button', { name: 'Reset login' }))
    const confirm = await screen.findByRole('dialog', { name: 'Reset the login of ann@example.com' })
    expect(within(confirm).getByText(/The old password stops working/)).toBeTruthy()
    fireEvent.click(within(confirm).getByRole('button', { name: 'Reset login' }))
    const shown = await screen.findByRole('dialog', { name: 'Sign-in link for ann@example.com' })
    expect(within(shown).getByText(/Every session of the user ended/)).toBeTruthy()
    expect(within(shown).getByLabelText('Sign-in link').textContent).toBe('https://relay.example/login/email?token=r')
    expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/admin/users/u2/reset'))).toBe(true)
  })

  it('Users: delete names the teams and stays blocked while the user is the last owner of a shared team', async () => {
    const detail = (teams: AdminUserDetail['teams']): AdminUserDetail => ({ ...adminUser('u2', 'ann@example.com'), no_password: false, teams, dens: 3 })
    let blocked = true
    const calls = relayApp('/relays/relay.example/users', { operator: true }, {
      [`GET ${P}/admin/users/u2`]: () =>
        json(
          200,
          detail([
            { id: 't3', slug: 'solo', name: 'Solo', role: 'owner', members: 1, nodes: 0, dens: 0, on_delete: 'delete' },
            { id: 't1', slug: 'lab', name: 'Lab', role: 'member', members: 2, nodes: 3, dens: 1, on_delete: 'leave' },
            ...(blocked ? [{ id: 't4', slug: 'big', name: 'Big', role: 'owner' as const, members: 5, nodes: 1, dens: 0, on_delete: 'blocked' as const }] : []),
          ]),
        ),
      [`DELETE ${P}/admin/users/u2`]: () => new Response(null, { status: 204 }),
    })
    await screen.findByText('ann@example.com')
    fireEvent.click(screen.getByLabelText('Actions for ann@example.com'))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    let dialog = await screen.findByRole('dialog', { name: 'Delete ann@example.com' })
    expect(await within(dialog).findByText('These teams have no other members. Knoll deletes them too: Solo.')).toBeTruthy()
    expect(within(dialog).getByText('The user leaves these teams: Lab.')).toBeTruthy()
    expect(within(dialog).getByText(/3 dens of the user keep running on their nodes/)).toBeTruthy()
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'ann@example.com' } })
    const del = within(dialog).getByRole('button', { name: 'Delete user' }) as HTMLButtonElement
    expect(del.disabled).toBe(true)
    expect(del.title).toBe('Transfer the ownership of Big first.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))

    blocked = false
    fireEvent.click(screen.getByLabelText('Actions for ann@example.com'))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    dialog = await screen.findByRole('dialog', { name: 'Delete ann@example.com' })
    await within(dialog).findByText('The user leaves these teams: Lab.')
    const del2 = within(dialog).getByRole('button', { name: 'Delete user' }) as HTMLButtonElement
    expect(del2.disabled).toBe(true)
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'ann@example.com' } })
    await waitFor(() => expect(del2.disabled).toBe(false))
    fireEvent.click(del2)
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path.endsWith('/admin/users/u2'))).toBe(true))
  })

  it('Teams: lists owners, links own teams, renames and deletes with a typed confirm', async () => {
    const calls = relayApp('/relays/relay.example/teams', { operator: true }, {
      [`PATCH ${P}/admin/teams/t2`]: () => json(200, team({ id: 't2', name: 'Ops 2' })),
      [`DELETE ${P}/admin/teams/t2`]: () => new Response(null, { status: 204 }),
    })
    const table = await screen.findByRole('table', { name: 'Teams of the relay' })
    expect(within(table).getByRole('link', { name: 'Lab' }).getAttribute('href')).toBe('/profiles/me%40relay/teams/t1')
    expect(within(table).queryByRole('link', { name: 'Ops' })).toBeNull()
    expect(within(table).getByText('me@example.com')).toBeTruthy()
    expect(within(table).queryByRole('columnheader', { name: 'Plan' })).toBeNull()

    fireEvent.click(screen.getByLabelText('Actions for Ops'))
    fireEvent.click(within(rowMenu('Actions for Ops')).getByRole('button', { name: 'Rename' }))
    const rename = await screen.findByRole('dialog', { name: 'Rename Ops' })
    fireEvent.change(within(rename).getByLabelText('Team name'), { target: { value: 'Ops 2' } })
    fireEvent.click(within(rename).getByRole('button', { name: 'Rename team' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PATCH' && c.path.endsWith('/admin/teams/t2'))?.body).toEqual({ name: 'Ops 2' }))

    fireEvent.click(screen.getByLabelText('Actions for Ops'))
    fireEvent.click(within(rowMenu('Actions for Ops')).getByRole('button', { name: 'Delete' }))
    const del = await screen.findByRole('dialog', { name: 'Delete the team Ops' })
    expect(within(del).getByText(/3 nodes get unlinked, and their tunnels close\. 2 members lose access\./)).toBeTruthy()
    fireEvent.change(within(del).getByRole('textbox'), { target: { value: 'Ops' } })
    fireEvent.click(within(del).getByRole('button', { name: 'Delete team' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path.endsWith('/admin/teams/t2'))).toBe(true))
  })

  it('Teams: a Plan column only with plans on', async () => {
    relayApp('/relays/relay.example/teams', { operator: true, info: info({ plans: { enabled: true } as never }) })
    const table = await screen.findByRole('table', { name: 'Teams of the relay' })
    expect(within(table).getByRole('columnheader', { name: 'Plan' })).toBeTruthy()
  })

  it('Teams: New team with an owner picked by email, and the new row shows up', async () => {
    let teams = [team({ owners: [ME] })]
    const calls = relayApp('/relays/relay.example/teams', { operator: true, info: info({ version: '0.2.5', api_features: ['upgrade', 'manage', 'teams_admin'] }) }, {
      [`GET ${P}/admin/users`]: () =>
        json(200, [
          adminUser('u1', 'me@example.com', { operator: true }),
          adminUser('u2', 'ann@example.com'),
          adminUser('u3', 'bob@example.com'),
          adminUser('u4', 'off@example.com', { disabled: true }),
        ]),
      [`GET ${P}/admin/teams`]: () => json(200, teams),
      [`POST ${P}/admin/teams`]: () => {
        const t = team({ id: 't9', slug: 'data-lab', name: 'Data Lab', owners: [{ id: 'u2', email: 'ann@example.com' } as never] })
        teams = [...teams, t]
        return json(201, t)
      },
    })
    await screen.findByRole('table', { name: 'Teams of the relay' })
    fireEvent.click(screen.getByRole('button', { name: 'New team' }))
    const dialog = await screen.findByRole('dialog', { name: 'New team' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Data Lab!' } })
    expect((within(dialog).getByLabelText(/^Slug/) as HTMLInputElement).value).toBe('data-lab')
    const owner = within(dialog).getByLabelText('Owner') as HTMLSelectElement
    await within(owner).findByRole('option', { name: 'ann@example.com' })
    expect(within(owner).getByRole('option', { name: 'Me (me@example.com)' })).toBeTruthy()
    expect(within(owner).queryByRole('option', { name: 'off@example.com' })).toBeNull()
    fireEvent.change(within(dialog).getByLabelText('Search users by email'), { target: { value: 'ann' } })
    expect(within(owner).queryByRole('option', { name: 'bob@example.com' })).toBeNull()
    fireEvent.change(owner, { target: { value: 'u2' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create team' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path.endsWith('/admin/teams'))?.body).toEqual({ name: 'Data Lab!', owner_id: 'u2' }))
    expect(await screen.findByText(/Created the team Data Lab for ann@example\.com\./)).toBeTruthy()
    const table = screen.getByRole('table', { name: 'Teams of the relay' })
    expect(await within(table).findByText('Data Lab')).toBeTruthy()
  })

  it('Teams: on an older relay New team has no owner picker and uses POST /teams', async () => {
    const calls = relayApp('/relays/relay.example/teams', { operator: true }, {
      [`POST ${P}/teams`]: () => json(201, team({ id: 't9', slug: 'mine', name: 'Mine' })),
    })
    await screen.findByRole('table', { name: 'Teams of the relay' })
    fireEvent.click(screen.getByRole('button', { name: 'New team' }))
    const dialog = await screen.findByRole('dialog', { name: 'New team' })
    expect(within(dialog).queryByLabelText('Owner')).toBeNull()
    expect(within(dialog).getByText('Owner: you (me@example.com)')).toBeTruthy()
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Mine' } })
    fireEvent.change(within(dialog).getByLabelText(/^Slug/), { target: { value: 'my-slug' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create team' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === `${P}/teams`)?.body).toEqual({ name: 'Mine', slug: 'my-slug' }))
    expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/admin/teams'))).toBe(false)
    expect(await screen.findByRole('link', { name: 'Open the team' })).toBeTruthy()
  })

  it('Teams: a duplicate slug shows the relay error', async () => {
    relayApp('/relays/relay.example/teams', { operator: true, info: info({ api_features: ['manage', 'teams_admin'] }) }, {
      [`POST ${P}/admin/teams`]: () => json(409, { error: { code: 'conflict', message: 'the slug lab is taken: choose another one' } }),
    })
    await screen.findByRole('table', { name: 'Teams of the relay' })
    fireEvent.click(screen.getByRole('button', { name: 'New team' }))
    const dialog = await screen.findByRole('dialog', { name: 'New team' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Lab' } })
    fireEvent.change(within(dialog).getByLabelText(/^Slug/), { target: { value: 'lab' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create team' }))
    expect(await within(dialog).findByText('The slug lab is taken: choose another one.')).toBeTruthy()
  })

  it('Nodes: opens reachable nodes and unlinks with a typed confirm', async () => {
    const calls = relayApp('/relays/relay.example/nodes', { operator: true }, {
      [`DELETE ${P}/admin/nodes/t1/n1`]: () => new Response(null, { status: 204 }),
    })
    const table = await screen.findByRole('table', { name: 'Nodes of the relay' })
    expect(within(table).getByText('gpu-box')).toBeTruthy()
    expect((await within(table).findByRole('link', { name: 'Open gpu-box' })).getAttribute('href')).toBe('/nodes/me%40relay%3At1%3An1')
    fireEvent.click(within(table).getByRole('button', { name: 'Unlink gpu-box' }))
    const dialog = await screen.findByRole('dialog', { name: 'Unlink gpu-box' })
    expect(within(dialog).getByText(/The node leaves the team Lab and its tunnel closes/)).toBeTruthy()
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'gpu-box' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Unlink node' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path.endsWith('/admin/nodes/t1/n1'))).toBe(true))
  })

  it('Settings: saves the signup mode with PATCH', async () => {
    const calls = relayApp('/relays/relay.example/settings', { operator: true }, {
      [`PATCH ${P}/admin/settings`]: () => json(200, { ...SETTINGS, signup: 'closed' }),
    })
    const select = (await screen.findByLabelText('Who may sign up')) as HTMLSelectElement
    expect(select.value).toBe('invite')
    expect(within(select).getByRole('option', { name: 'Use the --signup flag (open)' })).toBeTruthy()
    expect(screen.getByLabelText('Public URL').textContent).toBe('https://relay.example')
    fireEvent.change(select, { target: { value: 'closed' } })
    await waitFor(() => expect(calls.find((c) => c.method === 'PATCH' && c.path.endsWith('/admin/settings'))?.body).toEqual({ signup: 'closed' }))
    expect(await screen.findByText('Saved.')).toBeTruthy()
  })

  it('an older relay: read-only lists, an update note and no new endpoints', async () => {
    const calls = relayApp('/relays/relay.example/users', { operator: true, info: info({ version: '0.2.3', api_features: ['upgrade'] }) })
    expect(await screen.findByText('Update the relay to Knoll v0.2.4 to manage users, teams and nodes.')).toBeTruthy()
    await screen.findByText('ann@example.com')
    expect(screen.queryByRole('button', { name: 'Add user' })).toBeNull()
    expect(screen.queryByLabelText('Actions for ann@example.com')).toBeNull()
    fireEvent.click(screen.getByRole('tab', { name: 'Settings' }))
    expect(await screen.findByText('invite: only with an invite')).toBeTruthy()
    expect(calls.some((c) => c.path.endsWith('/admin/settings'))).toBe(false)
  })
})

describe('relay page, member', () => {
  it('shows only Teams and Nodes and makes no admin calls', async () => {
    const calls = relayApp('/relays/relay.example/users', { operator: false, teams: [team({ role: 'member' })] }, {
      [`GET ${P}/nodes`]: () => json(200, [node()]),
    })
    expect(await screen.findByRole('tab', { name: 'Teams' })).toBeTruthy()
    expect(screen.getByRole('tab', { name: 'Nodes' })).toBeTruthy()
    expect(screen.queryByRole('tab', { name: 'Users' })).toBeNull()
    expect(screen.queryByRole('tab', { name: 'Settings' })).toBeNull()
    const table = await screen.findByRole('table', { name: 'Teams of the relay' })
    expect(within(table).getByRole('columnheader', { name: 'Your role' })).toBeTruthy()
    expect(within(table).getByText('member')).toBeTruthy()
    expect(screen.queryByLabelText('Actions for Lab')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'New team' }))
    expect(within(await screen.findByRole('dialog', { name: 'New team' })).queryByLabelText('Owner')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('tab', { name: 'Nodes' }))
    const nodes = await screen.findByRole('table', { name: 'Nodes of the relay' })
    expect(within(nodes).getByText('gpu-box')).toBeTruthy()
    expect(within(nodes).queryByRole('button', { name: 'Unlink gpu-box' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Add a node' })).toBeNull()
    expect(calls.some((c) => c.path.includes('/admin/'))).toBe(false)
  })
})

describe('add a node', () => {
  const INSTALL = {
    version: '0.2.5',
    script_url: 'https://relay.example/install.sh',
    ps_script_url: 'https://relay.example/install.ps1',
    release_base: 'https://relay.example/releases',
    ready: true,
    files: ['Knoll-0.2.5-macos-universal.dmg', 'knoll_0.2.5_linux_amd64.tar.gz'],
  }
  const v25 = info({ version: '0.2.5', api_features: ['manage', 'install'] })
  const code = (c: string, teamId = 't1') => () => json(200, { code: c, team_id: teamId, expires_at: new Date(Date.now() + 10 * 60_000).toISOString() })

  it('a manager: team, platform tabs, commands with a code, New code, then Connected', { timeout: 15_000 }, async () => {
    let codes = 0
    const calls = relayApp('/relays/relay.example/nodes', { operator: false, info: v25, teams: [team({ role: 'manager' }), team({ id: 't3', name: 'Viewers', role: 'viewer' })] }, {
      [`GET ${P}/nodes`]: () => json(200, codes >= 2 ? [node(), node({ id: 'n9', name: 'new-box', online: true })] : [node()]),
      [`GET ${P}/relay/install`]: () => json(200, INSTALL),
      [`POST ${P}/teams/t1/pairings`]: () => code(++codes === 1 ? 'ABCD-EFGH' : 'WXYZ-1234')(),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Add a node' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a node' })
    const select = within(dialog).getByLabelText(/^Team/) as HTMLSelectElement
    expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual(['Choose a team', 'Lab'])
    expect(select.value).toBe('t1')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    expect(within(dialog).getByRole('tab', { name: 'Linux' }).getAttribute('aria-selected')).toBe('true')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Show the commands' }))
    const cmd = 'curl -fsSL https://relay.example/install.sh | sh -s -- --base https://relay.example/releases --relay https://relay.example --pair ABCD-EFGH --service'
    expect(await within(dialog).findByText(cmd)).toBeTruthy()
    expect(within(dialog).getByText(/For Lab\. One use\. (10:00|9:5\d) left\./)).toBeTruthy()
    expect(within(dialog).getByText('Downloads Knoll v0.2.5 from this relay and checks it with the signed checksums.')).toBeTruthy()
    expect(within(dialog).getByText('Waiting for the new node…')).toBeTruthy()

    fireEvent.click(within(dialog).getByRole('button', { name: 'New code' }))
    expect(await within(dialog).findByText(/--pair WXYZ-1234 --service/)).toBeTruthy()
    expect(calls.filter((c) => c.method === 'POST' && c.path.endsWith('/pairings'))).toHaveLength(2)

    fireEvent.click(within(dialog).getByRole('tab', { name: 'Windows' }))
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Server/CLI' }))
    expect(
      within(dialog).getByText(
        '& ([scriptblock]::Create((irm https://relay.example/install.ps1))) -Base https://relay.example/releases -Relay https://relay.example -Pair WXYZ-1234 -Service',
      ),
    ).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('tab', { name: 'macOS' }))
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Desktop app' }))
    expect(within(dialog).getByRole('link', { name: 'Download Knoll-0.2.5-macos-universal.dmg' }).getAttribute('href')).toBe(
      'https://relay.example/releases/download/v0.2.5/Knoll-0.2.5-macos-universal.dmg',
    )
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Homebrew' }))
    expect(within(dialog).getByText('brew install --formula mburakdonmez/knoll/knoll')).toBeTruthy()

    expect(await within(dialog).findByText(/Connected:/, {}, { timeout: 10_000 })).toBeTruthy()
    expect(within(dialog).getByText('new-box')).toBeTruthy()
    expect(calls.some((c) => c.path.includes('/admin/'))).toBe(false)
  })

  it('the operator adds a node to a team where they are not a member', async () => {
    const calls = relayApp('/relays/relay.example/nodes', { operator: true, info: v25 }, {
      [`GET ${P}/relay/install`]: () => json(200, INSTALL),
      [`POST ${P}/admin/teams/t2/pairings`]: code('OPSX-CODE', 't2'),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Add a node' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a node' })
    const select = within(dialog).getByLabelText(/^Team/) as HTMLSelectElement
    await within(select).findByRole('option', { name: 'Ops' })
    fireEvent.change(select, { target: { value: 't2' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Show the commands' }))
    expect(await within(dialog).findByText(/--pair OPSX-CODE --service/)).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST' && c.path === `${P}/admin/teams/t2/pairings`)).toBe(true)
  })

  it('an older relay: no installer, the link command only', async () => {
    relayApp('/relays/relay.example/nodes', { operator: false, teams: [team({ role: 'owner' })] }, {
      [`GET ${P}/nodes`]: () => json(200, []),
      [`POST ${P}/teams/t1/pairings`]: code('OLDR-CODE'),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Add a node' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a node' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Show the commands' }))
    expect(await within(dialog).findByText('knoll link add --relay https://relay.example --code OLDR-CODE')).toBeTruthy()
    expect(within(dialog).queryByText(/install\.sh/)).toBeNull()
  })
})

describe('account page', () => {
  it('without a password: "Set a password" without the current password', async () => {
    const profile: Profile = { name: 'me@relay', relay_url: 'https://relay.example', user: ME, current: true, valid: true }
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/profiles/me%40relay/account')
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'x', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () => json(200, []),
      'GET /api/v1/profiles': () => json(200, [profile]),
      [`GET ${P}/me`]: () => json(200, { context: 'relay', version: 't', user: ME, no_password: true }),
      [`GET ${P}/sessions`]: () => json(200, []),
      [`GET ${P}/tokens`]: () => json(200, []),
      [`POST ${P}/auth/password`]: () => new Response(null, { status: 204 }),
    })
    render(<App />)
    const section = await screen.findByRole('region', { name: 'Set a password' })
    expect(within(section).queryByLabelText('Current password')).toBeNull()
    fireEvent.change(within(section).getByLabelText('New password'), { target: { value: 'secret-123' } })
    fireEvent.change(within(section).getByLabelText('New password again'), { target: { value: 'secret-123' } })
    fireEvent.click(within(section).getByRole('button', { name: 'Set password' }))
    await waitFor(() => expect(calls.find((c) => c.path.endsWith('/auth/password'))?.body).toEqual({ current: '', new: 'secret-123' }))
  })
})
