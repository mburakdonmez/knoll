import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Den, DenEntry, DenList, NodeSummary, Settings } from './api/types'
import { filtersQuery, groupDens, parseFilters } from './lib/dens'
import { initials, shortAge, shortMemory } from './lib/format'
import { imageStatus, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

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
  engines: [nodeEngine()],
  ready: true,
  images: [],
  ...over,
})

const LOCAL = node({})
const GPU = node({
  id: 'g1', ref: 'w:t1:g1', name: 'gpu', local: false, via: 'relay', profile: 'w', team_id: 't1', team_name: 'Acme',
  allowed: ['view', 'create'],
})
const CI = node({ id: 'c1', ref: 'w:t2:c1', name: 'ci', local: false, via: 'relay', profile: 'w', team_id: 't2', team_name: 'Beta', allowed: ['view'] })
const OLD = node({ id: 'o1', ref: 'w:t2:o1', name: 'old', local: false, online: false, via: 'relay', profile: 'w', team_id: 't2', team_name: 'Beta', allowed: ['view'] })

const den = (id: string, name: string, over: Partial<Den> = {}): Den => ({
  id,
  name,
  node_id: 'n1',
  kind: 'shell',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/shell:7',
  state: 'running',
  resources: { cpus: 1, memory_mb: 2048 },
  created_at: new Date().toISOString(),
  ...over,
})

const entry = (b: Den, n: NodeSummary): DenEntry => ({
  den: b,
  node_ref: n.ref,
  node_id: n.id,
  node_name: n.name,
  profile: n.profile,
  team_id: n.team_id,
  team_name: n.team_name,
  relay_url: n.profile ? 'https://relay.example.org' : undefined,
  via: n.via,
})

const LIST: DenList = {
  dens: [
    entry(den('aaaaaaaaaaaa', 'dev'), LOCAL),
    entry(den('bbbbbbbbbbbb', 'train', { kind: 'desktop', engine: 'builtin', isolation: 'runsc', tags: ['gpu'], allowed: ['view', 'use'] }), GPU),
    entry(den('cccccccccccc', 'runner', { state: 'stopped', allowed: ['view'] }), CI),
  ],
  errors: [{ node_ref: OLD.ref, node_name: 'old', error: 'node is offline' }],
}

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }

function app(path: string, routes: Routes = {}) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, [LOCAL, GPU, CI, OLD]),
    'GET /api/v1/dens': () => json(200, LIST),
    ...routes,
  })
  render(<App />)
  return calls
}

const rows = () => screen.getAllByTestId('den-row').map((r) => within(r).getAllByRole('link')[0].textContent)
const tips = (el: HTMLElement) => within(el).getAllByRole('tooltip').map((t) => t.textContent)
const headers = () => screen.getAllByRole('columnheader').map((h) => h.textContent)

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('Dens page', () => {
  it('lists the dens of every node in one table with an error row for an unreachable node', async () => {
    app('/')
    expect(await screen.findByRole('heading', { name: 'Dens' })).toBeTruthy()
    await waitFor(() => expect(rows()).toEqual(['dev', 'runner', 'train']))
    expect(window.location.pathname).toBe('/dens')
    const train = screen.getAllByTestId('den-row')[2]
    expect(within(train).getByRole('link', { name: 'gpu' }).getAttribute('href')).toBe('/nodes/w%3At1%3Ag1')
    expect(within(train).getByText('Acme')).toBeTruthy()
    expect(tips(train)).toContain('Built-in runtime · gVisor (runsc)')
    expect(within(train).getByRole('link', { name: 'train' }).getAttribute('href')).toBe('/dens/w%3At1%3Ag1/bbbbbbbbbbbb')
    // runner: view only; dev: local, no allowed list.
    const runner = screen.getAllByTestId('den-row')[1]
    // runner is view only: the state chip has no start button and says why.
    expect(within(runner).queryByRole('button', { name: /^(Start|Stop) / })).toBeNull()
    expect(tips(runner).some((t) => /"use" on this den/.test(t ?? ''))).toBe(true)
    expect((within(runner).getByRole('button', { name: 'Delete runner' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(train).getByRole('button', { name: 'Delete train' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(screen.getAllByTestId('den-row')[0]).getByRole('button', { name: 'Stop dev' }) as HTMLButtonElement).disabled).toBe(false)
    const err = screen.getByTestId('node-error')
    expect(err.textContent).toContain('Unreachable')
    expect(err.textContent).toContain('old')
    expect(err.textContent).toContain('node is offline')
  })

  it('links the error of a profile to Profiles, and tells a den that is not valid from a node that is down', async () => {
    const list: DenList = {
      dens: LIST.dens,
      errors: [
        { node_ref: 'home', node_name: 'profile home', error: 'session expired', profile: 'home' },
        { node_ref: GPU.ref, node_name: 'gpu', error: 'the node sent a den that is not valid', listed: true },
      ],
    }
    app('/dens', { 'GET /api/v1/dens': () => json(200, list) })
    await waitFor(() => expect(rows()).toHaveLength(3))
    const [home, gpu] = screen.getAllByTestId('node-error')
    expect(within(home).getByRole('link', { name: 'profile home' }).getAttribute('href')).toBe('/profiles')
    expect(home.textContent).toContain('Unreachable')
    expect(within(gpu).getByRole('link', { name: 'gpu' }).getAttribute('href')).toBe('/nodes/w%3At1%3Ag1')
    expect(gpu.textContent).not.toContain('Unreachable')
  })

  it('filters by search, node, team, state, kind and tag, and keeps the filters in the address', async () => {
    app('/dens')
    await waitFor(() => expect(rows()).toHaveLength(3))
    fireEvent.change(screen.getByLabelText('Search dens'), { target: { value: 'acme' } })
    expect(rows()).toEqual(['train'])
    expect(window.location.search).toBe('?q=acme')
    fireEvent.change(screen.getByLabelText('Search dens'), { target: { value: '' } })

    fireEvent.change(screen.getByLabelText('Team'), { target: { value: 'w\u0000t2' } })
    expect(rows()).toEqual(['runner'])
    expect(screen.getByTestId('node-error').textContent).toContain('old')
    fireEvent.change(screen.getByLabelText('Team'), { target: { value: '' } })

    fireEvent.change(screen.getByLabelText('State'), { target: { value: 'stopped' } })
    expect(rows()).toEqual(['runner'])
    expect(screen.queryByTestId('node-error')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('State'), { target: { value: '' } })

    fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'desktop' } })
    expect(rows()).toEqual(['train'])
    fireEvent.change(screen.getByLabelText('Kind'), { target: { value: '' } })

    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'gpu' } })
    expect(rows()).toEqual(['train'])
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '' } })

    fireEvent.change(screen.getByLabelText('Node'), { target: { value: 'n1' } })
    expect(rows()).toEqual(['dev'])
    expect(screen.queryByTestId('node-error')).toBeNull()
    fireEvent.change(screen.getByLabelText('Search dens'), { target: { value: 'zzz' } })
    expect(screen.getByText(/No den matches/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Clear the filters' }))
    expect(rows()).toHaveLength(3)
  })

  it('opens filtered by node from the node page link', async () => {
    app('/dens?node=w%3At1%3Ag1')
    await waitFor(() => expect(rows()).toEqual(['train']))
    expect((screen.getByLabelText('Node') as HTMLSelectElement).value).toBe('w:t1:g1')
  })

  it('groups by node and by team', async () => {
    app('/dens')
    await waitFor(() => expect(rows()).toHaveLength(3))
    const group = screen.getByRole('radiogroup', { name: 'Group' })
    fireEvent.click(within(group).getByRole('radio', { name: 'Node' }))
    const titles = () => [...document.querySelectorAll('.group-row th')].map((th) => th.firstChild?.textContent?.trim())
    expect(titles()).toEqual(['studio', 'ci', 'gpu', 'old'])
    expect(window.location.search).toBe('?group=node')
    fireEvent.click(within(group).getByRole('radio', { name: 'Team' }))
    expect(titles()).toEqual(['This machine', 'Acme', 'Beta'])
    const beta = screen.getByRole('rowgroup', { name: 'Beta' })
    expect(within(beta).getAllByTestId('den-row')).toHaveLength(1)
    expect(within(beta).getByTestId('node-error')).toBeTruthy()
    fireEvent.click(within(group).getByRole('radio', { name: 'None' }))
    expect(titles()).toEqual([])
  })

  it('shows one compact line per den: icons with tooltips for kind, runtime, resources, display, creator and age', async () => {
    const at = new Date(Date.now() - 3 * 3600_000 - 60_000).toISOString()
    const list: DenList = {
      dens: [
        entry(
          den('aaaaaaaaaaaa', 'dev', {
            kind: 'desktop',
            resources: { cpus: 2, memory_mb: 4096 },
            display: { width: 1280, height: 800 },
            created_at: at,
            created_by: { id: 'u1', email: 'ana@example.org', name: 'Ana Lee', email_verified: true },
          }),
          LOCAL,
        ),
        entry(den('bbbbbbbbbbbb', 'ops', { created_by: { id: 'u2', email: 'bob@example.org', email_verified: true } }), LOCAL),
      ],
      errors: [],
    }
    app('/dens', {
      'GET /api/v1/me': () => json(200, { context: 'local', version: 't', user: { id: 'u1', email: 'ana@example.org', email_verified: true } }),
      'GET /api/v1/dens': () => json(200, list),
    })
    await waitFor(() => expect(rows()).toEqual(['dev', 'ops']))
    // Runtime and Isolation are one column; Kind is an icon in the Name column; no Tags column without tags.
    expect(headers()).toEqual(['Name', 'State', 'Node', 'Runtime', 'Resources', 'By', 'Age', 'Actions'])
    const [dev, ops] = screen.getAllByTestId('den-row')
    expect(tips(dev)).toEqual([
      'Desktop den',
      'Stop',
      'Docker runtime · runc',
      '2 CPUs, 4 GB',
      'Display 1280×800',
      'Created by you (ana@example.org)',
      expect.stringMatching(/^Created .+ \(3 h ago\)$/),
      'Delete',
    ])
    expect(within(dev).getByText('4G')).toBeTruthy()
    expect(within(dev).getByText('3h')).toBeTruthy()
    // The current user is "you"; another user shows initials.
    expect(dev.querySelector('.avatar.mine')?.textContent).toBe('you')
    expect(ops.querySelector('.avatar:not(.mine)')?.textContent).toBe('BO')
    expect(tips(ops)).toContain('Created by bob@example.org')
    // Icons have text for screen readers; a focusable tooltip target describes itself.
    expect(within(dev).getByText('Docker runtime, runc').className).toBe('sr-only')
    const kind = within(dev).getByText('Desktop').closest('.tip') as HTMLElement
    expect(kind.tabIndex).toBe(0)
    expect(document.getElementById(kind.getAttribute('aria-describedby')!)?.textContent).toBe('Desktop den')
    // The name link has the id, the creator and the exact time as its title.
    const title = within(dev).getByRole('link', { name: 'dev' }).getAttribute('title')!
    expect(title).toContain('ID aaaaaaaaaaaa')
    expect(title).toContain('Created by you (ana@example.org)')
  })

  it('shows the Tags column only when a den has tags, and the team only when the list spans teams', async () => {
    app('/dens')
    await waitFor(() => expect(rows()).toHaveLength(3))
    expect(headers()).toContain('Tags')
    const train = screen.getAllByTestId('den-row')[2]
    expect(within(train).getByText('gpu', { selector: '.chip' })).toBeTruthy()
    expect(tips(train)).toContain('Team Acme · w · relay.example.org')
    // Grouped by team: the group title shows the team, the row does not.
    fireEvent.click(within(screen.getByRole('radiogroup', { name: 'Group' })).getByRole('radio', { name: 'Team' }))
    expect(within(screen.getAllByTestId('den-row')[1]).queryByText('Acme', { selector: '.team-name' })).toBeNull()
  })

  it('creates from the page: the runner choice has only nodes with create', async () => {
    const calls = app('/dens?new=1', {
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, { ...LOCAL, version: 't', backend: 'docker' }),
      'GET /api/v1/nodes/n1/api/v1/images': () => json(200, [imageStatus({}), imageStatus({ kind: 'shell' })]),
      'POST /api/v1/nodes/n1/api/v1/dens': () => json(201, den('dddddddddddd', 'fresh')),
    })
    const dialog = await screen.findByRole('dialog', { name: 'New den' })
    const runner = within(dialog).getByLabelText('Runner') as HTMLSelectElement
    await waitFor(() => expect([...runner.options].map((o) => o.value)).toEqual(['n1', 'w:t1:g1']))
    const create = within(dialog).getByRole('button', { name: 'Create den' }) as HTMLButtonElement
    await waitFor(() => expect(create.disabled).toBe(false), { timeout: 3000 })
    fireEvent.click(create)
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/nodes/n1/api/v1/dens')).toBe(true), { timeout: 3000 })
  })
})

describe('row actions', () => {
  const B = '/api/v1/nodes/n1/api/v1/dens'
  const list = (...bs: Den[]): DenList => ({ dens: bs.map((b) => entry(b, LOCAL)), errors: [] })

  it('starts a stopped den from its state chip and shows Starting at once', async () => {
    let state: Den['state'] = 'stopped'
    // The lib target has no Promise.withResolvers, so keep the resolver from the executor.
    let answer!: (r: Response) => void
    const started = new Promise<Response>((done) => (answer = done))
    const release = () => {
      state = 'running'
      answer(json(200, den('aaaaaaaaaaaa', 'dev')))
    }
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { state }))),
      [`POST ${B}/aaaaaaaaaaaa/start`]: () => started,
    })
    const start = await screen.findByRole('button', { name: 'Start dev' })
    expect(screen.queryByRole('button', { name: 'Stop dev' })).toBeNull()
    fireEvent.click(start)
    expect(await screen.findByText('Starting')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Start dev' })).toBeNull()
    expect(calls.some((c) => c.method === 'POST' && c.path === `${B}/aaaaaaaaaaaa/start`)).toBe(true)
    act(() => release())
    await waitFor(() => expect(screen.queryByText('Starting')).toBeNull())
    expect(screen.getByRole('button', { name: 'Stop dev' })).toBeTruthy()
  })

  it('stops a den while it starts, without the error of the start', async () => {
    let answer!: (r: Response) => void
    const started = new Promise<Response>((done) => (answer = done))
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { state: 'stopped' }))),
      [`POST ${B}/aaaaaaaaaaaa/start`]: () => started,
      [`POST ${B}/aaaaaaaaaaaa/stop`]: () => {
        answer(json(409, { error: { code: 'conflict', message: 'The start of den dev ended, because a stop came' } }))
        return json(200, den('aaaaaaaaaaaa', 'dev', { state: 'stopped' }))
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Start dev' }))
    expect(await screen.findByText('Starting')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Delete dev' }) as HTMLButtonElement).disabled).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Stop dev' }))
    expect(await screen.findByRole('button', { name: 'Start dev' })).toBeTruthy()
    expect(calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual([`${B}/aaaaaaaaaaaa/start`, `${B}/aaaaaaaaaaaa/stop`])
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByText('Stopping')).toBeNull()
  })

  it('stops a running den, and a failed stop shows the error and the button again', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev'))),
      [`POST ${B}/aaaaaaaaaaaa/stop`]: () => json(409, { error: { code: 'conflict', message: 'busy recording' } }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Stop dev' }))
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST' && c.path === `${B}/aaaaaaaaaaaa/stop`)).toBe(true)
    expect(screen.getByRole('button', { name: 'Stop dev' })).toBeTruthy()
    expect(screen.queryByText('Stopping')).toBeNull()
  })

  it('offers Start and Stop on an error, and sends the call of the button', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { state: 'error', error: 'not ready after 3m0s' }))),
      [`POST ${B}/aaaaaaaaaaaa/stop`]: () => json(409, { error: { code: 'conflict', message: 'the stop failed' } }),
      [`POST ${B}/aaaaaaaaaaaa/start`]: () => new Promise<Response>(() => {}),
    })
    const sent = () => calls.filter((c) => c.method === 'POST').map((c) => c.path)
    const stop = await screen.findByRole('button', { name: 'Stop dev' })
    const chip = stop.closest('.badge') as HTMLElement
    expect(within(chip).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Start dev', 'Stop dev'])
    expect(tips(chip)).toEqual(['Start', 'Stop'])
    expect(screen.queryByRole('button', { name: /Restart/ })).toBeNull()
    fireEvent.click(stop)
    await waitFor(() => expect(sent()).toEqual([`${B}/aaaaaaaaaaaa/stop`]))
    expect((await screen.findByRole('alert')).textContent).toContain('The stop failed.')
    fireEvent.click(await screen.findByRole('button', { name: 'Start dev' }))
    expect(await screen.findByText('Starting')).toBeTruthy()
    expect(sent()).toEqual([`${B}/aaaaaaaaaaaa/stop`, `${B}/aaaaaaaaaaaa/start`])
  })

  it('offers only Stop on a temporary den in error, and asks first', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { state: 'error', error: 'not ready after 3m0s', delete_on_stop: true }))),
      [`POST ${B}/aaaaaaaaaaaa/stop`]: () => json(200, den('aaaaaaaaaaaa', 'dev', { state: 'stopped', deleted: true })),
    })
    const stop = await screen.findByRole('button', { name: 'Stop dev' })
    expect(screen.queryByRole('button', { name: 'Start dev' })).toBeNull()
    fireEvent.click(stop)
    const dialog = await screen.findByRole('dialog', { name: 'Stop and delete den' })
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop and delete' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual([`${B}/aaaaaaaaaaaa/stop`]))
  })

  it('offers no action on an error without use, and says why', async () => {
    const over = { state: 'error' as const, error: 'not ready after 3m0s', allowed: ['view'] }
    app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', over), den('bbbbbbbbbbbb', 'temp', { ...over, delete_on_stop: true }))),
    })
    await waitFor(() => expect(rows()).toHaveLength(2))
    expect(screen.queryByRole('button', { name: /^(Start|Stop) / })).toBeNull()
    for (const row of screen.getAllByTestId('den-row')) expect(tips(row).some((t) => /"use" on this den/.test(t ?? ''))).toBe(true)
  })

  it('shows a spinner and no button while creating, and Start on an error', async () => {
    app('/dens', {
      'GET /api/v1/dens': () =>
        json(200, list(den('aaaaaaaaaaaa', 'new', { state: 'creating' }), den('bbbbbbbbbbbb', 'bad', { state: 'error', error: 'image missing' }))),
    })
    await waitFor(() => expect(rows()).toHaveLength(2))
    const [bad, fresh] = screen.getAllByTestId('den-row')
    expect(fresh.querySelector('.badge-spin')).toBeTruthy()
    expect(within(fresh).queryByRole('button', { name: /^(Start|Stop) / })).toBeNull()
    expect(within(bad).getByRole('button', { name: 'Start bad' })).toBeTruthy()
    expect(tips(bad)).toContain('image missing')
  })

  it('marks a den with delete_on_stop Temporary and asks before its Stop deletes it', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { delete_on_stop: true }), den('bbbbbbbbbbbb', 'keep'))),
      [`POST ${B}/aaaaaaaaaaaa/stop`]: () => json(200, den('aaaaaaaaaaaa', 'dev', { state: 'stopped', deleted: true })),
    })
    await waitFor(() => expect(rows()).toHaveLength(2))
    const [dev, keep] = screen.getAllByTestId('den-row')
    expect(within(dev).getByText('Temporary')).toBeTruthy()
    expect(tips(dev).some((t) => t?.includes('deleted with its files when it stops'))).toBe(true)
    expect(within(keep).queryByText('Temporary')).toBeNull()
    fireEvent.click(within(dev).getByRole('button', { name: 'Stop dev' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop and delete den' })
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop and delete' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${B}/aaaaaaaaaaaa/stop`)).toBe(true))
  })

  it('deletes from the trash button after the confirm', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev'))),
      [`DELETE ${B}/aaaaaaaaaaaa`]: () => new Response(null, { status: 204 }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Delete dev' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete den' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path === `${B}/aaaaaaaaaaaa`)).toBe(true))
  })

  it('offers only the removal from Knoll for a den whose container is in another engine', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev', { state: 'stopped', error: 'in another engine', engine_other: true }))),
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, { ...LOCAL, api_features: ['den_forget'] }),
      [`DELETE ${B}/aaaaaaaaaaaa`]: () => new Response(null, { status: 204 }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Delete dev' }))
    const dialog = await screen.findByRole('dialog', { name: 'Remove den from Knoll' })
    expect(dialog.textContent).toContain('Knoll cannot delete dev on studio. in another engine')
    expect(dialog.textContent).toContain('deletes no files, and secret values stay in the den.')
    expect(dialog.textContent).toContain('If its engine is used again, the den comes back as a den of this computer only, not in the team.')
    expect(within(dialog).queryByRole('button', { name: 'Delete den' })).toBeNull()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove from Knoll only' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1))
    // Only forgetDen asks the node for its features first (client.test.ts checks its query).
    expect(calls.some((c) => c.path === '/api/v1/nodes/n1/api/v1/node')).toBe(true)
  })

  it('shows the state of a den in another engine as text, and offers no Start', async () => {
    app('/dens', {
      'GET /api/v1/dens': () =>
        json(200, list(den('aaaaaaaaaaaa', 'dev', { state: 'stopped', error: 'why', engine_other: true }), den('bbbbbbbbbbbb', 'off', { state: 'stopped' }))),
    })
    const chip = (await screen.findByText('In another engine')).closest('.badge') as HTMLElement
    expect(chip.classList.contains('icon-only')).toBe(false)
    expect(screen.queryByRole('button', { name: 'Start dev' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Start off' })).toBeTruthy()
  })

  it('offers the removal from Knoll after the node refuses a delete with engine_other', async () => {
    const calls = app('/dens', {
      'GET /api/v1/dens': () => json(200, list(den('aaaaaaaaaaaa', 'dev'))),
      [`DELETE ${B}/aaaaaaaaaaaa`]: () =>
        json(409, { error: { code: 'conflict', message: 'den dev: the container is in another engine', detail: 'engine_other', engine: 'docker' } }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Delete dev' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete den' }))
    const dialog = await screen.findByRole('dialog', { name: 'Remove den from Knoll' })
    expect(dialog.textContent).toContain('the container is in another engine')
    expect(within(dialog).getByRole('button', { name: 'Remove from Knoll only' })).toBeTruthy()
    // Nothing is removed before the second click.
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1)
  })
})

describe('top bar on a narrow window', () => {
  it('puts the main links into a menu at 900 px and below', async () => {
    const listeners = new Set<() => void>()
    let narrow = true
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query === '(max-width: 900px)' && narrow,
      media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }))
    app('/dens')
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    const menu = await within(nav).findByLabelText('Menu. Current page: Dens')
    expect(menu.textContent).toContain('Dens')
    // The links depend on the settings and profiles, which load after the first render.
    await waitFor(() =>
      expect(within(nav).getAllByRole('link').map((a) => a.textContent)).toEqual(['Dens', 'Nodes', 'Relays', 'Profiles', 'Settings']),
    )
    expect(within(nav).getAllByRole('link')[0].getAttribute('aria-current')).toBe('page')
    // A wider window shows the links again.
    narrow = false
    act(() => listeners.forEach((fn) => fn()))
    await waitFor(() => expect(within(screen.getByRole('navigation', { name: 'Main' })).queryByLabelText(/^Menu/)).toBeNull())
    expect(within(screen.getByRole('navigation', { name: 'Main' })).getByRole('link', { name: 'Nodes' })).toBeTruthy()
  })
})

describe('den list helpers', () => {
  it('formats short ages, memory and initials for the compact table', () => {
    const now = Date.parse('2026-11-02T12:00:00Z')
    expect(shortAge('2026-11-02T11:59:40Z', now)).toBe('now')
    expect(shortAge('2026-11-02T11:55:00Z', now)).toBe('5m')
    expect(shortAge('2026-11-02T09:00:00Z', now)).toBe('3h')
    expect(shortAge('2026-10-31T11:00:00Z', now)).toBe('2d')
    expect(shortAge(undefined, now)).toBe('')
    expect(shortMemory(512)).toBe('512M')
    expect(shortMemory(4096)).toBe('4G')
    expect(shortMemory(1536)).toBe('1.5G')
    expect(initials('Ana Lee', 'ana@x.org')).toBe('AL')
    expect(initials(undefined, 'ops@x.org')).toBe('OP')
  })

  it('round-trips filters through the query', () => {
    const f = parseFilters('q=x&node=a%3Ab&group=team&state=running')
    expect(f).toMatchObject({ q: 'x', node: 'a:b', group: 'team', state: 'running', kind: '' })
    expect(filtersQuery(f)).toBe('q=x&node=a%3Ab&state=running&group=team')
    expect(parseFilters('group=nope').group).toBe('none')
  })

  it('puts this machine first and errors in their node group', () => {
    const groups = groupDens(LIST.dens, LIST.errors, 'node', (ref) => [LOCAL, GPU, CI, OLD].find((n) => n.ref === ref))
    expect(groups.map((g) => [g.title, g.dens.length, g.errors.length])).toEqual([
      ['studio', 1, 0],
      ['ci', 1, 0],
      ['gpu', 1, 0],
      ['old', 0, 1],
    ])
  })
})
