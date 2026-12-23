import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { SESSION_TOKEN_KEY } from './api/token'
import type { BillingInfo, Den, Member, NodeLink, NodeSummary, RelayInfo, Rule, Team } from './api/types'
import { imageStatus, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const PLANS: RelayInfo['plans'] = {
  enabled: true,
  free_members: 2,
  free_nodes: 3,
  free_dens: 5,
  free_seats: 2,
  seat_members: 1,
  seat_nodes: 10,
  seat_dens: 100,
  seat_price_usd: 5,
  billing: true,
}
const INFO: RelayInfo = { name: 'r', version: 't', signup: 'open', plans: PLANS, email_login: true, device_login: true }
const USER = { id: 'u1', email: 'demo@x.org', email_verified: true }

const team = (over: Partial<Team> = {}): Team => ({
  id: 't1',
  slug: 'acme',
  name: 'Acme',
  role: 'owner',
  plan: { name: 'free', paid_seats: 0, effective_seats: 0, max_members: 2, max_nodes: 3, max_dens: 5, billing_status: 'none' },
  usage: { members: 2, nodes: 1, dens: 1 },
  settings: { member_node_actions: ['view', 'create'], member_den_actions: ['view'] },
  ...over,
})

const node = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  team_id: 't1',
  team_name: 'Acme',
  tags: ['gpu'],
  allowed: ['view', 'create', 'manage'],
  name: 'gpu-box',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: false,
  via: 'relay',
  dens: { running: 1, total: 1 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  ...over,
})

const den = (over: Partial<Den> = {}): Den => ({
  id: 'b1',
  name: 'train-01',
  node_id: 'n1',
  kind: 'shell',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/shell:1',
  state: 'running',
  resources: {},
  created_at: new Date().toISOString(),
  tags: ['prod'],
  created_by: { id: 'u3', email: 'alice@x.org', name: 'Alice', email_verified: true },
  allowed: ['view'],
  ...over,
})

const member = (id: string, email: string, role: Member['role']): Member => ({
  user: { id, email, email_verified: true },
  role,
  groups: [],
  joined_at: new Date().toISOString(),
})

function relayApp(path: string, routes: Routes, t: Team = team()) {
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'relay', user: USER, team: t, teams: [t], version: 't' }),
    'GET /api/v1/relay/info': () => json(200, INFO),
    'GET /api/v1/teams/t1': () => json(200, t),
    'GET /api/v1/nodes': () => json(200, [node()]),
    ...routes,
  })
  render(<App />)
  return calls
}

beforeEach(() => {
  // Checkout leaves the page; jsdom has no navigation.
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.history.replaceState(null, '', '/')
})

describe('rules editor', () => {
  it('builds the rule request from the pickers and lists it as a sentence', async () => {
    const stored: Rule[] = []
    const calls = relayApp('/teams/t1/rules', {
      'GET /api/v1/teams/t1/rules': () => json(200, stored),
      'GET /api/v1/teams/t1/members': () => json(200, [member('u1', 'demo@x.org', 'owner'), member('u2', 'bob@x.org', 'member')]),
      'GET /api/v1/teams/t1/groups': () => json(200, [{ id: 'g-ops', name: 'ops', members: ['u2'] }]),
      'POST /api/v1/teams/t1/rules': (init) => {
        const body = JSON.parse(String(init?.body))
        stored.push({ ...body, id: 'r1', created_by: 'u1', created_at: new Date().toISOString() })
        return json(201, stored[0])
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Add a rule' }))
    const editor = screen.getByRole('form', { name: 'New rule' })
    fireEvent.change(within(editor).getByLabelText('Who'), { target: { value: 'group' } })
    // The groups load after the editor opens.
    await within(editor).findByRole('option', { name: 'ops' })
    fireEvent.change(within(editor).getByLabelText('A group'), { target: { value: 'g-ops' } })
    fireEvent.change(within(editor).getByLabelText('What'), { target: { value: 'den-tag' } })
    fireEvent.change(within(editor).getByLabelText('Tag'), { target: { value: 'prod' } })
    fireEvent.click(within(editor).getByRole('checkbox', { name: /^view/ }))
    fireEvent.click(within(editor).getByRole('checkbox', { name: /^use/ }))
    fireEvent.click(within(editor).getByRole('radio', { name: /Deny/ }))
    fireEvent.change(within(editor).getByLabelText('Note (optional)'), { target: { value: 'freeze prod' } })
    expect(within(editor).getByText('group ops: deny use on dens tagged prod')).toBeTruthy()
    fireEvent.click(within(editor).getByRole('button', { name: 'Add rule' }))

    const list = await screen.findByRole('list', { name: 'Rules' })
    expect(within(list).getByText('group ops: deny use on dens tagged prod')).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({
      subject: 'group:g-ops',
      resource: 'den-tag:prod',
      actions: ['use'],
      effect: 'deny',
      note: 'freeze prod',
    })
  })

  it('grants upgrade on nodes without manage', async () => {
    const stored: Rule[] = []
    const calls = relayApp('/teams/t1/rules', {
      'GET /api/v1/teams/t1/rules': () => json(200, stored),
      'GET /api/v1/teams/t1/members': () => json(200, [member('u1', 'demo@x.org', 'owner'), member('u2', 'bob@x.org', 'member')]),
      'GET /api/v1/teams/t1/groups': () => json(200, []),
      'POST /api/v1/teams/t1/rules': (init) => {
        stored.push({ ...JSON.parse(String(init?.body)), id: 'r1', created_by: 'u1', created_at: new Date().toISOString() })
        return json(201, stored[0])
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Add a rule' }))
    const editor = screen.getByRole('form', { name: 'New rule' })
    fireEvent.change(within(editor).getByLabelText('Who'), { target: { value: 'everyone' } })
    fireEvent.change(within(editor).getByLabelText('What'), { target: { value: 'nodes' } })
    fireEvent.click(within(editor).getByRole('checkbox', { name: /^upgrade/ }))
    fireEvent.click(within(editor).getByRole('radio', { name: /Allow/ }))
    fireEvent.click(within(editor).getByRole('button', { name: 'Add rule' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toMatchObject({ resource: 'nodes:*', effect: 'allow' }))
    const body = calls.find((c) => c.method === 'POST')!.body!
    expect(body.actions).toContain('upgrade')
    expect(body.actions).not.toContain('manage')
  })

  it('shows rules read-only to a member', async () => {
    relayApp(
      '/teams/t1/rules',
      {
        'GET /api/v1/teams/t1/rules': () =>
          json(200, [{ id: 'r1', subject: 'everyone', resource: 'nodes:*', actions: ['view'], effect: 'allow', created_by: 'u1', created_at: '' }]),
        'GET /api/v1/teams/t1/members': () => json(200, []),
      },
      team({ role: 'member' }),
    )
    expect(await screen.findByText('everyone: allow view on all nodes')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Add a rule' })).toBeNull()
    expect(screen.queryByRole('tab', { name: 'Invites' })).toBeNull()
  })
})

describe('allowed-gated controls', () => {
  it('a view-only den: no input, no start/stop/delete, with the reason as tooltip', async () => {
    relayApp('/dens/n1/b1', {
      'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den()),
    })
    expect(await screen.findByText('View only.')).toBeTruthy()
    const stop = screen.getByRole('button', { name: 'Stop' }) as HTMLButtonElement
    const del = screen.getByRole('button', { name: 'Delete' }) as HTMLButtonElement
    expect(stop.disabled).toBe(true)
    expect(stop.title).toMatch(/"use" on this den/)
    expect(del.disabled).toBe(true)
    expect(del.title).toMatch(/"delete" on this den/)
    expect(screen.getByText(/by Alice/)).toBeTruthy()
    expect(((await screen.findByRole('button', { name: 'Edit tags of train-01' })) as HTMLButtonElement).disabled).toBe(true)
    // The terminal needs "use".
    expect(screen.getAllByText(/"use" on this den/).length).toBeGreaterThan(0)
  })

  it('a view-only den: the Files tab looks disabled but opens with the reason', async () => {
    relayApp('/nodes/n1/dens/b1', {
      'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den()),
    })
    const files = await screen.findByRole('tab', { name: 'Files' })
    expect(files.getAttribute('aria-disabled')).toBe('true')
    expect(files.title).toMatch(/"use" on this den/)
    expect(screen.getByRole('tab', { name: 'Logs' }).hasAttribute('aria-disabled')).toBe(false)
    fireEvent.click(files)
    expect(files.getAttribute('aria-selected')).toBe('true')
    const panel = document.getElementById('panel-files')!
    expect(within(panel).getByText(/"use" on this den/)).toBeTruthy()
    expect(within(panel).queryByTestId('file-browser')).toBeNull()
  })

  it('a den with use and delete keeps its controls', async () => {
    relayApp('/nodes/n1/dens/b1', {
      // Stopped: the terminal (xterm) does not open in jsdom.
      'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den({ state: 'stopped', allowed: ['delete', 'manage', 'use', 'view'] })),
    })
    const start = (await screen.findByRole('button', { name: 'Start' })) as HTMLButtonElement
    expect(start.disabled).toBe(false)
    expect((screen.getByRole('button', { name: 'Delete' }) as HTMLButtonElement).disabled).toBe(false)
    expect(screen.queryByText('View only.')).toBeNull()
    expect(((await screen.findByRole('button', { name: 'Edit tags of train-01' })) as HTMLButtonElement).disabled).toBe(false)
  })

  it('New den is disabled without create on the node, which links to its dens', async () => {
    const calls = relayApp('/nodes/n1', {
      'GET /api/v1/nodes': () => json(200, [node({ allowed: ['view'] })]),
      'GET /api/v1/nodes/n1/api/v1/node': () =>
        json(200, { ...node(), version: 't', backend: 'docker', engine: 'Docker', max_dens: 0 }),
    })
    const create = (await screen.findByRole('button', { name: 'New den' })) as HTMLButtonElement
    await waitFor(() => expect(create.title).toMatch(/"create" on this node/))
    expect(create.disabled).toBe(true)
    expect(screen.getByRole('tab', { name: /Dens/ }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('link', { name: 'Open in Dens' }).getAttribute('href')).toBe('/dens?node=n1')
    expect(calls.some((c) => c.path === '/api/v1/nodes/n1/api/v1/dens')).toBe(false)
  })

  it('the Dens page of a team gates actions by allowed and shows the creator', async () => {
    relayApp('/dens', {
      'GET /api/v1/nodes': () => json(200, [node({ allowed: ['view'] })]),
      'GET /api/v1/dens': () =>
        json(200, {
          dens: [{ den: den({ allowed: ['view'] }), node_ref: 'n1', node_id: 'n1', node_name: 'gpu-box', team_id: 't1', team_name: 'Acme', via: 'relay' }],
          errors: [],
        }),
    })
    expect(await screen.findByText('Created by Alice (alice@x.org)', { selector: '[role=tooltip]' })).toBeTruthy()
    expect(screen.getByText('AL', { selector: '.avatar' })).toBeTruthy()
    // Without "use" the state chip has no stop button; its tooltip says why.
    expect(screen.queryByRole('button', { name: 'Stop train-01' })).toBeNull()
    expect(screen.getByText(/"use" on this den/, { selector: '[role=tooltip]' })).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Delete train-01' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'New den' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByRole('link', { name: 'train-01' }).getAttribute('href')).toBe('/dens/n1/b1')
  })
})

describe('device approval', () => {
  it('shows the client and approves the normalized code', async () => {
    let asked = ''
    const calls = relayApp('/device?code=abcd%20efgh', {
      'GET /api/v1/auth/device': (_init, url) => {
        asked = url.searchParams.get('code') ?? ''
        return json(200, { user_code: 'ABCD-EFGH', client: 'knoll CLI on build-server', expires_at: new Date(Date.now() + 6e5).toISOString() })
      },
      'POST /api/v1/auth/device/approve': () => new Response(null, { status: 204 }),
    })
    expect(await screen.findByText('knoll CLI on build-server')).toBeTruthy()
    expect(asked).toBe('ABCD-EFGH')
    fireEvent.click(screen.getByRole('button', { name: 'Approve' }))
    expect(await screen.findByText(/Approved\. knoll CLI on build-server is now signed in/)).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ user_code: 'ABCD-EFGH', approve: true })
  })

  it('denies', async () => {
    const calls = relayApp('/device?code=ABCD-EFGH', {
      'GET /api/v1/auth/device': () => json(200, { user_code: 'ABCD-EFGH', client: 'x', expires_at: '' }),
      'POST /api/v1/auth/device/approve': () => new Response(null, { status: 204 }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Deny' }))
    expect(await screen.findByText(/Denied/)).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ user_code: 'ABCD-EFGH', approve: false })
  })

  it('explains an unknown or expired code', async () => {
    relayApp('/device?code=ABCD-EFGH', {
      'GET /api/v1/auth/device': () => json(404, { error: { code: 'not_found', message: 'unknown code' } }),
    })
    expect(await screen.findByText(/is not valid or expired/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
  })

  it('asks a signed-out browser to sign in first', async () => {
    window.history.replaceState(null, '', '/device?code=ABCD-EFGH')
    mockFetch({
      'GET /api/v1/me': () => json(401, { error: { code: 'unauthorized', message: 'no' } }),
      'GET /api/v1/relay/info': () => json(200, INFO),
    })
    render(<App />)
    expect(await screen.findByText('Sign in to approve the login of your other device.')).toBeTruthy()
  })
})

describe('plans and billing', () => {
  const billing = (over: Partial<BillingInfo> = {}): BillingInfo => ({
    enabled: true,
    seat_price_usd: 5,
    interval: 'month',
    plan: team().plan,
    usage: { members: 2, nodes: 1, dens: 1 },
    can_manage: true,
    ...over,
  })

  it('shows the seat math live and checks out the chosen seats', async () => {
    const calls = relayApp('/teams/t1/plan', {
      'GET /api/v1/teams/t1/billing': () => json(200, billing()),
      'POST /api/v1/teams/t1/billing/checkout': () => json(200, { url: 'https://checkout.stripe.test/c' }),
    })
    const seats = await screen.findByRole('region', { name: 'Seats' })
    expect(within(seats).getByText(/1 seat = 1 member, 10 nodes, 100 dens/)).toBeTruthy()
    expect(within(seats).getByText('your first purchase upgrades the 2 free seats too')).toBeTruthy()
    expect(within(seats).getByText('$5 × 1 = $5')).toBeTruthy()
    expect(within(seats).getByText('3 members, 30 nodes, 300 dens')).toBeTruthy()
    fireEvent.click(within(seats).getByRole('button', { name: 'One seat more' }))
    fireEvent.click(within(seats).getByRole('button', { name: 'One seat more' }))
    expect(within(seats).getByText('$5 × 3 = $15')).toBeTruthy()
    expect(within(seats).getByText('5 members, 50 nodes, 500 dens')).toBeTruthy()
    fireEvent.click(within(seats).getByRole('button', { name: 'Checkout' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ seats: 3 }))
  })

  it('shows a success banner after checkout and hides checkout from non-owners', async () => {
    relayApp('/teams/t1/billing?checkout=success', {
      'GET /api/v1/teams/t1/billing': () => json(200, billing({ can_manage: false })),
    })
    expect(await screen.findByText(/The payment went through/)).toBeTruthy()
    expect(await screen.findByText('Only the team owner changes the plan.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Checkout' })).toBeNull()
  })

  it('plans off: no Plan tab and no plan, seat, limit or billing text', async () => {
    const unlimited = { ...team().plan, name: 'unlimited', max_members: 0, max_nodes: 0, max_dens: 0 }
    const calls = relayApp(
      '/teams/t1/plan',
      {
        'GET /api/v1/relay/info': () => json(200, { ...INFO, plans: { ...PLANS, enabled: false, billing: false } }),
        'GET /api/v1/teams/t1/members': () => json(200, [member('u1', 'demo@x.org', 'owner'), member('u2', 'b@x.org', 'member')]),
        'GET /api/v1/teams/t1/groups': () => json(200, []),
      },
      team({ plan: unlimited }),
    )
    const members = await screen.findByRole('tab', { name: 'Members' })
    expect(members.getAttribute('aria-selected')).toBe('true')
    expect(screen.queryByRole('tab', { name: 'Plan' })).toBeNull()
    expect(screen.getByText('Members and permissions of Acme.')).toBeTruthy()
    await screen.findByText('b@x.org')
    expect(screen.getByText(/Your role/).textContent).toMatch(/2 members\. Your role: owner\. Everything, also owner changes/)
    expect(screen.queryByText(/plan|seat|limit|billing/i)).toBeNull()
    expect(calls.some((c) => c.path.endsWith('/billing'))).toBe(false)

    fireEvent.click(screen.getByRole('tab', { name: 'Invites' }))
    expect(await screen.findByText('2 members and 0 pending invites.')).toBeTruthy()
    expect(screen.queryByText(/plan|seat|limit|billing/i)).toBeNull()
  })

  it('plans on: the Plan tab and the member limit', async () => {
    relayApp('/teams/t1/members', {
      'GET /api/v1/teams/t1/members': () => json(200, [member('u1', 'demo@x.org', 'owner')]),
      'GET /api/v1/teams/t1/groups': () => json(200, []),
    })
    expect(await screen.findByRole('tab', { name: 'Plan' })).toBeTruthy()
    expect(screen.getByText('Members, permissions and plan of Acme.')).toBeTruthy()
    expect(screen.getByText(/Your role/).textContent).toMatch(/2 members of 2 on the free plan\. Your role: owner\. Everything, also billing/)
  })

  it('counts pending invites against the member limit', async () => {
    relayApp('/teams/t1/invites', {
      'GET /api/v1/teams/t1/members': () => json(200, [member('u1', 'demo@x.org', 'owner'), member('u2', 'b@x.org', 'member')]),
      'GET /api/v1/teams/t1/invites': () =>
        json(200, [{ id: 'i1', email: 'c@x.org', role: 'member', emailed: false, link: 'https://r/invite?token=wi_1', expires_at: '', created_by: 'u1' }]),
    }, team({ plan: { ...team().plan, max_members: 3 } }))
    expect(await screen.findByText(/3 of 3 member places used: 2 members and 1 pending invite/)).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Send invite' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByRole('button', { name: 'Copy link' })).toBeTruthy()
  })
})

describe('node page tabs', () => {
  const info = () => ({ ...node(), version: 't', backend: 'docker', engines: [nodeEngine()], default_engine: 'docker', ready: true })
  const rule = (id: string, resource: string): Rule => ({
    id,
    subject: 'role:member',
    resource,
    actions: ['create'],
    effect: 'deny',
    created_at: new Date().toISOString(),
  } as Rule)

  it('Settings of a viewer: read-only name, the rules of this node as sentences, no danger zone', async () => {
    relayApp(
      '/nodes/n1/settings',
      {
        'GET /api/v1/nodes': () => json(200, [node({ allowed: ['view'] })]),
        'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
        'GET /api/v1/teams/t1/rules': () => json(200, [rule('r1', 'node:n1'), rule('r2', 'node:other'), rule('r3', 'node-tag:gpu')]),
        'GET /api/v1/teams/t1/members': () => json(200, []),
      },
      team({ role: 'viewer' }),
    )
    const perms = await screen.findByRole('region', { name: 'Permissions' })
    const rows = await within(perms).findAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(within(perms).queryByRole('button', { name: 'Add a rule' })).toBeNull()
    expect(within(perms).getByText('Only owners and managers change rules.')).toBeTruthy()
    expect((screen.getByLabelText('Node name') as HTMLInputElement).disabled).toBe(true)
    expect(screen.queryByRole('region', { name: 'Danger zone' })).toBeNull()
    expect(screen.getByRole('tab', { name: 'Settings' }).getAttribute('aria-selected')).toBe('true')
  })

  it('Runtimes: images under each runtime; Remove asks first and is refused while a den uses the image', async () => {
    const calls = relayApp('/nodes/n1/runtimes', {
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, []),
      'GET /api/v1/nodes/n1/api/v1/engines': () =>
        json(200, [{ id: 'docker', name: 'Docker', status: 'running', default: true, actions: [], dens: { running: 0, total: 0 } }]),
      'GET /api/v1/nodes/n1/api/v1/images': () =>
        json(200, [
          imageStatus({ actions: ['remove'], used_by: ['train-01'] }),
          imageStatus({ kind: 'shell', ref: 'knoll/shell:7', actions: ['remove'] }),
        ]),
      'POST /api/v1/nodes/n1/api/v1/images/shell': () => json(200, imageStatus({ kind: 'shell', status: 'missing', actions: ['prepare'] })),
    })
    const card = await screen.findByTestId('engine-card-docker')
    const images = await within(card).findByRole('group', { name: 'Images on Docker' })
    const desk = within(images).getByRole('button', { name: 'Remove Desktop image' }) as HTMLButtonElement
    expect(desk.disabled).toBe(true)
    expect(desk.title).toBe('In use by train-01. Delete those dens first.')
    fireEvent.click(within(images).getByRole('button', { name: 'Remove Shell image' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove the Shell image' })
    expect(dialog.textContent).toContain('Docker')
    expect(dialog.textContent).toContain('Dens that run keep running')
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove image' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'remove', engine: 'docker' }))
  })

  it('redirects the old Runtimes page path to the tab and lists the dens of the node in its tab', async () => {
    // The node summary counts 1 den; the list also has a den that no team sees (this machine): the tab counts the list.
    const calls = relayApp('/nodes/n1', {
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
      'GET /api/v1/dens': () =>
        json(200, {
          dens: [
            { den: den(), node_ref: 'n1', node_id: 'n1', node_name: 'gpu-box', team_id: 't1', team_name: 'Acme', via: 'relay' },
            { den: den({ id: 'loc1', name: 'only-here' }), node_ref: 'local1', node_id: 'n1', node_name: 'gpu-box', via: 'local' },
          ],
          errors: [],
        }),
    })
    expect(await screen.findByRole('link', { name: 'train-01' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'only-here' })).toBeTruthy()
    await waitFor(() => expect(within(screen.getByRole('tab', { name: /Dens/ })).getByText('2')).toBeTruthy())
    expect(calls.filter((c) => c.path === '/api/v1/dens').length).toBeGreaterThan(0)
    expect(screen.getByRole('tab', { name: 'Runtimes' }).getAttribute('href')).toBe('/nodes/n1/runtimes')
  })

  const link = (id: string, teamId: string, teamName: string, canRemove: boolean): NodeLink => ({
    id,
    relay_url: 'https://relay.example.org',
    team_id: teamId,
    team_name: teamName,
    node_id: 'n1',
    connected: true,
    can_remove: canRemove,
    created_at: new Date().toISOString(),
  })

  it('Shared with, owner of the link: every team, Remove where allowed, and Share with another team by pairing code', async () => {
    const t2 = team({ id: 't2', slug: 'beta', name: 'Beta', role: 'manager' })
    const calls = relayApp('/nodes/n1/settings', {
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
      'GET /api/v1/teams/t1/rules': () => json(200, []),
      'GET /api/v1/teams/t1/members': () => json(200, []),
      'GET /api/v1/nodes/n1/api/v1/links': () =>
        json(200, { scope: 'full', current: 'l1', links: [link('l1', 't1', 'Acme', true), link('l2', 't9', 'Other', false)], other_teams: 0 }),
      'GET /api/v1/teams': () => json(200, [team(), t2, team({ id: 't3', name: 'Gamma', role: 'member' })]),
      'POST /api/v1/teams/t2/pairings': () => json(200, { code: 'ABCD-EFGH', team_id: 't2', expires_at: new Date().toISOString() }),
      'POST /api/v1/nodes/n1/api/v1/links': () => json(200, link('l3', 't2', 'Beta', true)),
    })
    const section = await screen.findByRole('region', { name: 'Shared with' })
    const rows = await within(section).findAllByRole('listitem')
    expect(rows.map((r) => r.textContent)).toEqual([expect.stringContaining('Acme'), expect.stringContaining('Other')])
    expect(within(rows[0]).getByText('This team')).toBeTruthy()
    expect(within(section).getByRole('button', { name: 'Stop sharing with Acme' })).toBeTruthy()
    expect(within(section).queryByRole('button', { name: 'Stop sharing with Other' })).toBeNull()
    fireEvent.click(within(section).getByRole('button', { name: 'Stop sharing with Acme' }))
    const stop = screen.getByRole('dialog', { name: 'Stop sharing' })
    expect(within(stop).getByText('This deletes 1 den that this team created on gpu-box')).toBeTruthy()
    fireEvent.click(within(stop).getByRole('button', { name: 'Cancel' }))

    fireEvent.click(within(section).getByRole('button', { name: 'Share with another team' }))
    const dialog = screen.getByRole('dialog', { name: 'Share gpu-box' })
    // Only teams where the viewer manages and that do not have the node yet.
    await within(dialog).findByRole('option', { name: 'Beta (manager)' })
    expect(within(dialog).getAllByRole('option')).toHaveLength(1)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Share' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === '/api/v1/nodes/n1/api/v1/links')?.body).toEqual({ code: 'ABCD-EFGH' }))
    expect(calls.findIndex((c) => c.path === '/api/v1/teams/t2/pairings')).toBeLessThan(calls.findIndex((c) => c.path === '/api/v1/nodes/n1/api/v1/links' && c.method === 'POST'))
  })

  it('Shared with, owner of the link: no dens at the last check still warns, because the count can be old', async () => {
    relayApp('/nodes/n1/settings', {
      'GET /api/v1/nodes': () => json(200, [node({ dens: { running: 0, total: 0 } })]),
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
      'GET /api/v1/teams/t1/rules': () => json(200, []),
      'GET /api/v1/teams/t1/members': () => json(200, []),
      'GET /api/v1/nodes/n1/api/v1/links': () => json(200, { scope: 'full', current: 'l1', links: [link('l1', 't1', 'Acme', true)], other_teams: 0 }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Stop sharing with Acme' }))
    const stop = screen.getByRole('dialog', { name: 'Stop sharing' })
    expect(within(stop).getByText('Knoll deletes each den that this team has on gpu-box')).toBeTruthy()
    expect(within(stop).getByText(/No dens at the last check/)).toBeTruthy()
    expect(within(stop).queryByText(/deletes no den/)).toBeNull()
  })

  it('Shared with, team manager: this team and a count, no names, no actions', async () => {
    relayApp(
      '/nodes/n1/settings',
      {
        'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
        'GET /api/v1/teams/t1/rules': () => json(200, []),
        'GET /api/v1/teams/t1/members': () => json(200, []),
        'GET /api/v1/nodes/n1/api/v1/links': () => json(200, { scope: 'team', current: 'l1', other_teams: 2 }),
      },
      team({ role: 'manager' }),
    )
    const section = await screen.findByRole('region', { name: 'Shared with' })
    expect(within(section).getByText('Shared with this team')).toBeTruthy()
    expect(within(section).getByText('+2 other teams')).toBeTruthy()
    expect(within(section).queryByRole('listitem')).toBeNull()
    expect(within(section).queryByRole('button')).toBeNull()
  })

  it('Shared with, member: nothing', async () => {
    const calls = relayApp(
      '/nodes/n1/settings',
      {
        'GET /api/v1/nodes': () => json(200, [node({ allowed: ['view', 'create'] })]),
        'GET /api/v1/nodes/n1/api/v1/node': () => json(200, info()),
        'GET /api/v1/teams/t1/rules': () => json(200, []),
        'GET /api/v1/teams/t1/members': () => json(200, []),
        'GET /api/v1/nodes/n1/api/v1/links': () => json(200, { scope: 'none', other_teams: 0 }),
      },
      team({ role: 'member' }),
    )
    await screen.findByRole('region', { name: 'Permissions' })
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/nodes/n1/api/v1/links')).toBe(true))
    expect(screen.queryByRole('region', { name: 'Shared with' })).toBeNull()
  })
})
