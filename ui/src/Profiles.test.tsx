import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { NodeLink, NodeSummary, Profile, Settings } from './api/types'
import { json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const profile = (name: string, email: string, host: string, over: Partial<Profile> = {}): Profile => ({
  name,
  relay_url: `https://${host}`,
  user: { id: email, email, email_verified: true },
  current: false,
  valid: true,
  ...over,
})

const node = (over: Partial<NodeSummary>): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  name: 'studio',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [nodeEngine({ kinds: ['shell'] })],
  ready: true,
  images: [],
  ...over,
})

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }

function localApp(path: string, routes: Routes) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, [node({})]),
    'GET /api/v1/links': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('profile switcher', () => {
  it('lists relay host, email and validity, and makes another profile current', async () => {
    let current = 'a@x.org@relay.example.org'
    const list = () => [
      profile('a@x.org@relay.example.org', 'a@x.org', 'relay.example.org', { current: current.startsWith('a@') }),
      profile('b@example.org@home.example.org', 'b@example.org', 'home.example.org', { current: current.startsWith('b@') }),
      profile('old@x.org@relay.example.org', 'old@x.org', 'relay.example.org', { valid: false }),
    ]
    const calls = localApp('/nodes', {
      'GET /api/v1/profiles': () => json(200, list()),
      'POST /api/v1/profiles/b%40example.org%40home.example.org/use': () => {
        current = 'b@example.org@home.example.org'
        return json(200, list()[1])
      },
    })
    const menu = await screen.findByLabelText('Profile: a@x.org. Switch profile')
    fireEvent.click(menu)
    const items = screen.getByRole('list', { name: 'Profiles' })
    expect(within(items).getByText('home.example.org')).toBeTruthy()
    expect(within(items).getByText('Session expired')).toBeTruthy()
    fireEvent.click(within(items).getByText('b@example.org'))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/use'))).toBe(true))
    expect(await screen.findByLabelText('Profile: b@example.org. Switch profile')).toBeTruthy()
  })

  it('groups nodes by profile and team and routes by ref', async () => {
    localApp('/nodes', {
      'GET /api/v1/profiles': () => json(200, []),
      'GET /api/v1/nodes': () =>
        json(200, [
          node({}),
          node({
            id: 'n-gpu',
            ref: 'a@x.org@relay.example.org:t-acme:n-gpu',
            name: 'gpu-box',
            local: false,
            via: 'relay',
            profile: 'a@x.org@relay.example.org',
            team_id: 't-acme',
            team_name: 'Acme',
            allowed: ['view'],
          }),
        ]),
    })
    const acme = await screen.findByRole('rowgroup', { name: 'Acme' })
    const link = within(acme).getByRole('link', { name: 'gpu-box' })
    expect(link.getAttribute('href')).toBe('/nodes/a%40x.org%40relay.example.org%3At-acme%3An-gpu')
    expect(within(screen.getByRole('rowgroup', { name: 'This machine' })).getByRole('row', { name: 'studio' })).toBeTruthy()
  })
})

describe('add profile', () => {
  it('signs in with a one-time token', async () => {
    const calls = localApp('/profiles?add=1', {
      'GET /api/v1/profiles': () => json(200, []),
      'POST /api/v1/profiles/login': () => json(200, { profile: profile('a@x.org@r.test', 'a@x.org', 'r.test', { current: true }) }),
    })
    const dialog = await screen.findByRole('dialog', { name: 'Add a relay account' })
    fireEvent.change(within(dialog).getByLabelText(/Relay URL/), { target: { value: 'https://r.test' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Continue' }))
    fireEvent.click(within(dialog).getByRole('tab', { name: 'One-time token' }))
    fireEvent.change(within(dialog).getByLabelText('One-time login token'), { target: { value: ' wl_abc ' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign in with the token' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ relay_url: 'https://r.test', method: 'token', token: 'wl_abc' }),
    )
  })

  it('device login shows the code, opens the approval page and polls until approved', async () => {
    const open = vi.fn()
    vi.stubGlobal('open', open)
    let polls = 0
    localApp('/profiles?add=1', {
      'GET /api/v1/profiles': () => json(200, []),
      'POST /api/v1/profiles/login': () =>
        json(200, {
          device: {
            device_code: 'dc',
            user_code: 'ABCD-EFGH',
            verification_uri: 'https://r.test/device',
            verification_uri_complete: 'https://r.test/device?code=ABCD-EFGH',
            expires_in: 600,
            interval: 1,
          },
        }),
      'POST /api/v1/profiles/login/poll': () => {
        polls++
        return polls < 2
          ? json(428, { error: { code: 'bad_request', message: 'authorization_pending' } })
          : json(200, { profile: profile('a@x.org@r.test', 'a@x.org', 'r.test') })
      },
    })
    const dialog = await screen.findByRole('dialog', { name: 'Add a relay account' })
    fireEvent.change(within(dialog).getByLabelText(/Relay URL/), { target: { value: 'https://r.test' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Continue' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign in with the browser' }))
    expect(await within(dialog).findByText('ABCD-EFGH')).toBeTruthy()
    expect(open).toHaveBeenCalledWith('https://r.test/device?code=ABCD-EFGH', '_blank', 'noopener')
    await waitFor(() => expect(polls).toBe(2), { timeout: 4000 })
  })
})

describe('remove profile', () => {
  const P = 'a@x.org@relay.example.org'
  const link = (id: string, team: string, over: Partial<NodeLink> = {}): NodeLink => ({
    id,
    relay_url: 'https://relay.example.org',
    team_id: `t-${id}`,
    team_name: team,
    node_id: 'n1',
    profile: P,
    connected: true,
    created_at: new Date().toISOString(),
    ...over,
  })
  const LINKS = [link('l1', 'Acme'), link('l2', 'Build'), link('l3', 'Moved', { profile: undefined }), link('l4', 'Other', { profile: 'b' })]
  const den = (id: string, l?: string) => ({ id, labels: l ? { 'knoll.link': l } : undefined })
  const unavailable = () => json(503, { error: { code: 'unavailable', message: 'the runner is off on this node' } })

  async function openDialog(routes: Routes) {
    const calls = localApp('/profiles', {
      'GET /api/v1/profiles': () => json(200, [profile(P, 'a@x.org', 'relay.example.org', { current: true })]),
      'GET /api/v1/links': () => json(200, LINKS),
      'GET /api/v1/nodes/n1/api/v1/dens': () => json(200, [den('a', 'l1'), den('b', 'l1'), den('c', 'l2'), den('d', 'l3'), den('e', 'l4'), den('f')]),
      [`DELETE /api/v1/profiles/${encodeURIComponent(P)}`]: () => new Response(null, { status: 204 }),
      ...routes,
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove profile' })
    return { calls, dialog, confirm: within(dialog).getByRole('button', { name: /^Remove profile/ }) as HTMLButtonElement }
  }
  const removes = (calls: { method: string }[]) => calls.filter((c) => c.method === 'DELETE').length

  it('names the links of the profile and the number of dens that it deletes', async () => {
    const { calls, dialog, confirm } = await openDialog({})
    expect(await within(dialog).findByText('This deletes 3 dens that these teams created on this machine')).toBeTruthy()
    const items = within(within(dialog).getByRole('list', { name: 'Links of this profile' })).getAllByRole('listitem')
    expect(items.map((x) => x.textContent)).toEqual(['Acme on relay.example.org: 2 dens', 'Build on relay.example.org: 1 den'])
    fireEvent.click(confirm)
    await waitFor(() => expect(removes(calls)).toBe(1))
  })

  it('does not let the user confirm before it knows the links and the dens', async () => {
    let answerLinks: (r: Response) => void = () => {}
    let answerDens: (r: Response) => void = () => {}
    const { calls, dialog, confirm } = await openDialog({
      'GET /api/v1/links': () => new Promise<Response>((r) => (answerLinks = r)),
      'GET /api/v1/nodes/n1/api/v1/dens': () => new Promise<Response>((r) => (answerDens = r)),
    })
    const stillLoads = () => {
      expect(confirm.disabled).toBe(true)
      expect(within(dialog).getByText(/Knoll counts the dens/)).toBeTruthy()
      expect(dialog.textContent).not.toMatch(/no links|no node links|no dens|deletes no den/i)
    }
    stillLoads()
    answerLinks(json(200, LINKS))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/nodes/n1/api/v1/dens')).toBe(true))
    stillLoads()
    answerDens(json(200, [den('a', 'l2')]))
    expect(await within(dialog).findByText('This deletes 1 den that these teams created on this machine')).toBeTruthy()
    expect(confirm.disabled).toBe(false)
  })

  it('sends the dens that it showed, and shows the new number when the hub knows of another den', async () => {
    let dens = [den('a', 'l1'), den('b', 'l2')]
    const sent: (string | null)[] = []
    const { dialog, confirm } = await openDialog({
      'GET /api/v1/nodes/n1/api/v1/dens': () => json(200, dens),
      [`DELETE /api/v1/profiles/${encodeURIComponent(P)}`]: (_, url) => {
        sent.push(url.searchParams.get('dens'))
        if (sent.length > 1) return new Response(null, { status: 204 })
        dens = [...dens, den('new', 'l2')] // after the last count of the dialog
        return json(409, { error: { code: 'conflict', message: 'nothing is removed: link l2 has new dens' } })
      },
    })
    await within(dialog).findByText(/^This deletes 2 dens/)
    fireEvent.click(confirm)
    expect(await within(dialog).findByText(/link l2 has new dens/)).toBeTruthy()
    expect(within(dialog).getByText(/^This deletes 3 dens/)).toBeTruthy()
    fireEvent.click(confirm)
    await waitFor(() => expect(sent).toEqual(['a,b', 'a,b,new']))
  })

  it.each<[string, { links?: NodeLink[]; dens?: unknown[] }]>([
    ['a new den and a removed den', { dens: [den('a', 'l1'), den('new', 'l1'), den('c', 'l2')] }],
    ['a new link', { links: [...LINKS, link('l5', 'New')] }],
  ])('stops and shows the new numbers after %s', async (_, change) => {
    let now: { links?: NodeLink[]; dens?: unknown[] } = {}
    const { calls, dialog, confirm } = await openDialog({
      'GET /api/v1/links': () => json(200, now.links ?? LINKS),
      'GET /api/v1/nodes/n1/api/v1/dens': () => json(200, now.dens ?? [den('a', 'l1'), den('b', 'l1'), den('c', 'l2')]),
    })
    await within(dialog).findByText(/^This deletes 3 dens/)
    now = change
    fireEvent.click(confirm)
    expect((await within(dialog).findByRole('alert')).textContent).toMatch(/Nothing is removed: a link or a den is new.*profile rm <profile> --yes/)
    expect(removes(calls)).toBe(0)
    if (change.links) expect(within(dialog).getByText('New')).toBeTruthy()
    fireEvent.click(confirm)
    await waitFor(() => expect(removes(calls)).toBe(1))
  })

  it('shows a higher number when a den is new', async () => {
    let dens = [den('a', 'l1')]
    const { calls, dialog, confirm } = await openDialog({ 'GET /api/v1/nodes/n1/api/v1/dens': () => json(200, dens) })
    await within(dialog).findByText(/^This deletes 1 den /)
    dens = [...dens, den('b', 'l2')]
    fireEvent.click(confirm)
    expect(await within(dialog).findByText(/^This deletes 2 dens/)).toBeTruthy()
    expect(within(dialog).getByRole('alert')).toBeTruthy()
    expect(removes(calls)).toBe(0)
  })

  it.each(['/api/v1/links', '/api/v1/nodes/n1/api/v1/dens'])('stops one time when it cannot read %s again', async (path) => {
    let fails = false
    const { calls, dialog, confirm } = await openDialog({
      'GET /api/v1/links': () => (fails && path.endsWith('links') ? unavailable() : json(200, LINKS)),
      'GET /api/v1/nodes/n1/api/v1/dens': () => (fails && path.endsWith('dens') ? unavailable() : json(200, [den('a', 'l1')])),
    })
    await within(dialog).findByText(/^This deletes 1 den /)
    fails = true
    fireEvent.click(confirm)
    expect((await within(dialog).findByRole('alert')).textContent).toMatch(/Nothing is removed: Knoll cannot count the dens now/)
    expect(within(dialog).getByText(/The number of dens is not known/)).toBeTruthy()
    expect(removes(calls)).toBe(0)
    fireEvent.click(confirm)
    await waitFor(() => expect(removes(calls)).toBe(1))
  })

  it.each([
    ['dens', { 'GET /api/v1/nodes/n1/api/v1/dens': unavailable }],
    ['links', { 'GET /api/v1/links': unavailable }],
  ])('says that the number is not known when the list of %s fails, and still removes', async (_, routes) => {
    const { calls, dialog, confirm } = await openDialog(routes)
    expect(await within(dialog).findByText(/The number of dens is not known/)).toBeTruthy()
    expect(within(dialog).getByText('This deletes all dens that these teams created on this machine')).toBeTruthy()
    expect(dialog.textContent).not.toMatch(/no links|no node links|no dens|deletes no den/i)
    fireEvent.click(confirm)
    await waitFor(() => expect(removes(calls)).toBe(1))
  })

  it('counts the dens when the list of nodes does not answer', async () => {
    const { dialog } = await openDialog({ 'GET /api/v1/nodes': () => new Promise<Response>(() => {}) })
    expect(await within(dialog).findByText(/^This deletes 3 dens/)).toBeTruthy()
  })

  it('does not ask a relay for the dens of a link: their number is not known', async () => {
    const relayNode = { node_id: 'p:t:n1' }
    const { calls, dialog } = await openDialog({
      'GET /api/v1/links': () => json(200, [link('l1', 'Acme'), link('l2', 'Build', relayNode)]),
      'GET /api/v1/nodes/p%3At%3An1/api/v1/dens': () => json(200, []),
    })
    expect(await within(dialog).findByText(/The number of dens is not known/)).toBeTruthy()
    expect(within(dialog).getAllByRole('listitem').map((x) => x.textContent)).toEqual([
      'Acme on relay.example.org: 2 dens',
      'Build on relay.example.org: number of dens not known',
    ])
    expect(calls.filter((c) => c.path.endsWith('/dens')).map((c) => c.path)).toEqual(['/api/v1/nodes/n1/api/v1/dens'])
  })

  it('says that it deletes no den when the links have none, or when there is no link', async () => {
    const { dialog } = await openDialog({
      'GET /api/v1/links': () => json(200, LINKS.slice(0, 1)),
      'GET /api/v1/nodes/n1/api/v1/dens': () => json(200, [den('d', 'l3')]),
    })
    expect(await within(dialog).findByText('This team has no dens on this machine, so Knoll deletes no den.')).toBeTruthy()
    expect(within(dialog).getByText(/Acme/)).toBeTruthy()
    cleanup()
    const none = await openDialog({ 'GET /api/v1/links': () => json(200, LINKS.slice(2)) })
    expect(await within(none.dialog).findByText('This profile has no node links, so Knoll deletes no den.')).toBeTruthy()
    expect(within(none.dialog).queryByText(/Moved|Other/)).toBeNull()
    expect(none.calls.some((c) => c.path.endsWith('/dens'))).toBe(false)
  })
})

describe('links', () => {
  const link: NodeLink = {
    id: 'l1',
    relay_url: 'https://relay.example.org',
    team_id: 't1',
    team_name: 'Acme',
    node_id: 'n1',
    profile: 'a@x.org@relay.example.org',
    connected: true,
    created_at: new Date().toISOString(),
  }

  it('Change URL sends the new relay URL, shows a refusal and stays open, then closes', async () => {
    let relayUrl = link.relay_url
    let refuse = true
    const calls = localApp('/settings', {
      'GET /api/v1/profiles': () => json(200, []),
      'GET /api/v1/links': () => json(200, [{ ...link, relay_url: relayUrl }]),
      'PATCH /api/v1/links/l1': () => {
        if (refuse) return json(409, { error: { code: 'conflict', message: 'the relay does not know this link' } })
        relayUrl = 'https://new.example.org'
        return json(200, { ...link, relay_url: relayUrl })
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Change the relay URL of Acme' }))
    const dialog = screen.getByRole('dialog', { name: 'Change relay URL' })
    const save = within(dialog).getByRole('button', { name: 'Change URL' }) as HTMLButtonElement
    expect(save.disabled).toBe(true) // the URL is still the old one
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: ' https://new.example.org ' } })
    fireEvent.click(save)
    expect(await within(dialog).findByText(/relay does not know this link/)).toBeTruthy()
    refuse = false
    fireEvent.click(within(dialog).getByRole('button', { name: 'Change URL' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Change relay URL' })).toBeNull())
    expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toEqual([
      { relay_url: 'https://new.example.org' },
      { relay_url: 'https://new.example.org' },
    ])
    expect(await screen.findByText(/new\.example\.org/)).toBeTruthy()
  })

  it('Stop sharing waits for the number of dens, and still warns when it is not known', async () => {
    let query: string | undefined
    let answer: (r: Response) => void = () => {}
    localApp('/settings', {
      'DELETE /api/v1/links/l1': (_, url) => {
        query = url.search
        return new Response(null, { status: 204 })
      },
      'GET /api/v1/profiles': () => json(200, []),
      'GET /api/v1/links': () => json(200, [link]),
      'GET /api/v1/nodes/n1/api/v1/dens': () => new Promise<Response>((r) => (answer = r)),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Stop sharing with Acme' }))
    const dialog = screen.getByRole('dialog', { name: 'Stop sharing' })
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'Acme' } })
    const confirm = within(dialog).getByRole('button', { name: 'Stop sharing and delete its dens' }) as HTMLButtonElement
    expect(within(dialog).getByText(/Knoll counts the dens/)).toBeTruthy()
    expect(confirm.disabled).toBe(true)
    answer(json(503, { error: { code: 'unavailable', message: 'the runner is off on this node' } }))
    expect(await within(dialog).findByText(/The number of dens is not known/)).toBeTruthy()
    expect(within(dialog).getByText('This deletes all dens that this team created here')).toBeTruthy()
    fireEvent.click(confirm)
    await waitFor(() => expect(query).toBe('')) // no list: the user confirmed all dens
  })

  it('Settings lists the teams this machine is shared with; removing one needs the typed team name', async () => {
    const sent: (string | null)[] = []
    localApp('/links', {
      'GET /api/v1/profiles': () => json(200, []),
      'GET /api/v1/links': () => json(200, [link]),
      'DELETE /api/v1/links/l1': (_, url) => {
        sent.push(url.searchParams.get('dens'))
        return sent.length > 1 ? new Response(null, { status: 204 }) : json(409, { error: { code: 'conflict', message: 'link l1 has new dens' } })
      },
      'GET /api/v1/nodes/n1/api/v1/dens': () =>
        json(200, [
          { id: 'a', labels: { 'knoll.link': 'l1' } },
          { id: 'b', labels: { 'knoll.link': 'l2' } },
          { id: 'c', labels: { 'knoll.link': 'l1' } },
          { id: 'd' },
          ...(sent.length > 0 ? [{ id: 'e', labels: { 'knoll.link': 'l1' } }] : []),
        ]),
    })
    // The old Links page redirects to Settings → This machine → Shared with.
    const section = await screen.findByRole('region', { name: 'Shared with' })
    expect(window.location.pathname + window.location.hash).toBe('/settings#shared-with')
    expect(within(section).getByText('Teams that can run dens on this machine.')).toBeTruthy()
    // The links load after the section shows.
    expect(await within(section).findByText('Connected')).toBeTruthy()
    expect(within(section).getByText(/relay\.example\.org/)).toBeTruthy()
    expect(within(section).getByRole('button', { name: 'Share this machine with a team' })).toBeTruthy()
    fireEvent.click(within(section).getByRole('button', { name: 'Stop sharing with Acme' }))
    const dialog = screen.getByRole('dialog', { name: 'Stop sharing' })
    expect(await within(dialog).findByText('This deletes 2 dens that this team created here')).toBeTruthy()
    const confirm = within(dialog).getByRole('button', { name: 'Stop sharing and delete its dens' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'Acme' } })
    fireEvent.click(confirm)
    // A den that came after the count: the hub refuses, and the dialog shows the new number.
    expect(await within(dialog).findByText(/link l1 has new dens/i)).toBeTruthy()
    expect(await within(dialog).findByText('This deletes 3 dens that this team created here')).toBeTruthy()
    fireEvent.click(confirm)
    await waitFor(() => expect(sent).toEqual(['a,c', 'a,c,e']))
  })

  it('a lost link shows what happened, moves to the selected team and deletes only with the typed id', async () => {
    let lost = [
      { id: 'x1', dens: 2, den_ids: ['a', 'b'] },
      { id: 'x2', dens: 1, den_ids: ['c'], removed_dens: 1 },
    ]
    const sent: (string | null)[] = []
    const calls = localApp('/settings', {
      'GET /api/v1/profiles': () => json(200, []),
      'GET /api/v1/links': () => json(200, [link]),
      'GET /api/v1/lost-links': () => json(200, lost),
      'POST /api/v1/lost-links/x1/move': () => {
        lost = lost.slice(1)
        return json(200, { dens: 2 })
      },
      'DELETE /api/v1/links/x2': (_, url) => {
        sent.push(url.searchParams.get('dens'))
        if (sent.length === 1) {
          lost = [{ id: 'x2', dens: 2, den_ids: ['c', 'd'], removed_dens: 1 }]
          return json(409, { error: { code: 'conflict', message: 'link x2 has new dens' } })
        }
        lost = []
        return new Response(null, { status: 204 })
      },
    })
    const notice = await screen.findByRole('region', { name: 'Dens without a link' })
    expect(within(notice).getByText(/restore the config\.json/)).toBeTruthy()
    expect(within(notice).getByText('Knoll keeps the dens.')).toBeTruthy()
    expect(within(notice).getByText(/next start of Knoll deletes its dens, when the engine that has their containers is in use/)).toBeTruthy()
    expect(within(notice).getByText('knoll den rm --forget')).toBeTruthy()

    fireEvent.click(within(notice).getByRole('button', { name: 'Move the dens of link x1' }))
    const move = screen.getByRole('dialog', { name: 'Move dens' })
    const go = within(move).getByRole('button', { name: 'Move the dens' }) as HTMLButtonElement
    expect(go.disabled).toBe(true)
    const select = within(move).getByRole('combobox', { name: 'Move to' })
    fireEvent.change(select, { target: { value: 'local' } })
    expect(within(move).getByText(/No team sees them/)).toBeTruthy()
    expect(within(move).queryByText(/must be stopped/)).toBeNull()
    expect(within(move).getByText(/detaches the team secrets.*Secret values in files and in environment variables stay in the dens/)).toBeTruthy()
    fireEvent.change(select, { target: { value: 'l1' } })
    expect(within(move).getByText('The members of Acme can then use these dens')).toBeTruthy()
    expect(within(move).getByText(/All these dens must be stopped/)).toBeTruthy()
    fireEvent.click(go)
    await waitFor(() => expect(within(notice).queryByRole('button', { name: 'Move the dens of link x1' })).toBeNull())
    expect(calls.filter((c) => c.method === 'POST').map((c) => c.body)).toEqual([{ to: 'l1' }])

    fireEvent.click(within(notice).getByRole('button', { name: 'Delete the dens of link x2' }))
    const del = screen.getByRole('dialog', { name: 'Delete dens' })
    const confirm = within(del).getByRole('button', { name: 'Delete the den' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(del).getByRole('textbox'), { target: { value: 'x2' } })
    fireEvent.click(confirm)
    expect(await within(del).findByText(/link x2 has new dens/i)).toBeTruthy()
    expect(await within(notice).findByText(/deletes 1 of its dens, when the engine that has their containers is in use, and keeps the others/)).toBeTruthy()
    fireEvent.click(within(del).getByRole('button', { name: 'Delete the dens' }))
    await waitFor(() => expect(screen.queryByRole('region', { name: 'Dens without a link' })).toBeNull())
    expect(sent).toEqual(['c', 'c,d'])
  })
})
