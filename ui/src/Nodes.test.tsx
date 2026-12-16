import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import css from './styles.css?raw'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { MetricsList, NodeSummary, Settings } from './api/types'
import { json, mockFetch, nodeEngine, nodeUsage, type Routes } from './test/helpers'

const GB = 1024 * 1024 * 1024
const PROFILE = 'me@relay'
const R = `/api/v1/profiles/${encodeURIComponent(PROFILE)}/relay/api/v1`

/** A node of the team Lab, seen through the profile me@relay. */
const remote = (id: string, over: Partial<NodeSummary> = {}): NodeSummary => ({
  id,
  ref: `${PROFILE}:t1:${id}`,
  profile: PROFILE,
  team_id: 't1',
  team_name: 'Lab',
  name: id,
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: false,
  via: 'relay',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [{ kind: 'desktop', status: 'ready' }],
  allowed: ['view', 'create', 'manage', 'upgrade'],
  version: '0.2.3',
  ...over,
})

const STUDIO: NodeSummary = {
  id: 'studio',
  ref: 'studio',
  name: 'studio',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 1, total: 1 },
  default_engine: 'builtin',
  engines: [nodeEngine({ id: 'builtin', name: 'Built-in', isolations: ['runsc'] })],
  ready: true,
  images: [],
}

const NODES: NodeSummary[] = [
  STUDIO,
  remote('wsl-box', {
    tags: ['linux', 'gvisor', 'gpu'],
    dens: { running: 2, total: 4 },
    engines: [nodeEngine({ isolations: ['runc', 'runsc'] }), nodeEngine({ id: 'builtin', name: 'Built-in', default: false })],
    update: { latest: '0.2.4' } as never,
  }),
  remote('lab', { ready: false, engines: [nodeEngine({ ready: false })], images: [{ kind: 'desktop', status: 'missing' }] }),
  remote('nas', { image_update_mode: 'ask', images: [{ kind: 'desktop', status: 'outdated' }] }),
  remote('old', { online: false, last_seen: new Date(Date.now() - 3 * 3600_000).toISOString(), version: undefined }),
  remote('guest', { online: false, allowed: ['view'], team_id: 't2', team_name: 'Ops', ref: `${PROFILE}:t2:guest`, version: undefined }),
]

const HUB: MetricsList = {
  nodes: [{ node: nodeUsage({ cpu: 3, cpus: 12, memory: 4 * GB, memory_total: 16 * GB }), node_ref: 'studio', node_name: 'studio', via: 'local' }],
  dens: [],
  errors: [],
}

function app(path = '/nodes', routes: Routes = {}, metrics = false) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  localStorage.removeItem('knoll.jobs.open')
  window.history.replaceState(null, '', path)
  const s: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true }
  const jobs = Object.fromEntries(NODES.map((n) => [`GET /api/v1/nodes/${encodeURIComponent(n.ref)}/api/v1/jobs`, () => json(200, [])]))
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.15', api_features: metrics ? ['metrics'] : [] }),
    'GET /api/v1/settings': () => json(200, s),
    'GET /api/v1/nodes': () => json(200, NODES),
    'GET /api/v1/metrics/current': () => json(200, HUB),
    ...jobs,
    ...routes,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

const row = (name: string) => screen.findByRole('row', { name })
const cell = (r: HTMLElement, c: string) => r.querySelector(`td.${c}`) as HTMLElement
/** The text a cell shows before a hover: without its tooltips. */
const shown = (el: HTMLElement) => {
  const copy = el.cloneNode(true) as HTMLElement
  copy.querySelectorAll('[role="tooltip"]').forEach((t) => t.remove())
  return copy.textContent
}
const tip = (el: HTMLElement) =>
  within(el)
    .getAllByRole('tooltip')
    .map((t) => t.textContent)

describe('nodes table', () => {
  it('shows one line per node, grouped by team, with icons and tooltips', async () => {
    app()
    const wsl = await row('wsl-box')
    expect(screen.getAllByTestId('node-row')).toHaveLength(NODES.length)
    // The rows are the items of the card layout below 900 px (styles.css).
    expect(screen.getByRole('table', { name: 'Nodes' }).className).toBe('table compact-table node-table')
    expect(wsl.classList.contains('item')).toBe(true)
    expect(within(screen.getByRole('rowgroup', { name: 'This machine' })).getByRole('row', { name: 'studio' })).toBeTruthy()
    expect(within(screen.getByRole('rowgroup', { name: 'Lab' })).getByRole('row', { name: 'wsl-box' })).toBeTruthy()
    expect(within(screen.getByRole('rowgroup', { name: 'Ops' })).getByRole('row', { name: 'guest' })).toBeTruthy()
    // The header names the team and the relay host; the full profile is its tooltip.
    const lab = within(screen.getByRole('rowgroup', { name: 'Lab' })).getByRole('rowheader')
    expect(lab.textContent).toBe('Lab · relay · 4')
    expect(lab.getAttribute('title')).toBe('me@relay')
    // Grouped by team: no Team column.
    expect(screen.queryByRole('columnheader', { name: 'Team' })).toBeNull()
    expect(within(wsl).getByRole('link', { name: 'wsl-box' }).getAttribute('href')).toBe('/nodes/me%40relay%3At1%3Awsl-box')
    expect(tip(cell(wsl, 'c-name'))).toEqual(['Linux · amd64 · Via relay'])
    expect(shown(cell(wsl, 'c-state'))).toBe('Online')
    expect(within(cell(wsl, 'c-version')).getByText('v0.2.3')).toBeTruthy()
    expect(within(cell(wsl, 'c-version')).getByText('v0.2.4')).toBeTruthy()
    expect(tip(cell(wsl, 'c-runtime'))).toEqual(['Docker runtime (default) · Built-in runtime'])
    expect(tip(cell(wsl, 'c-iso'))).toEqual(['runc · gVisor (runsc)'])
    expect(shown(cell(wsl, 'c-dens'))).toBe('4 · 2 running')
    expect(tip(cell(wsl, 'c-dens'))).toEqual(['4 dens, 2 running'])
    expect(shown(cell(wsl, 'c-tags'))).toBe('linuxgvisor+1')
    expect(tip(cell(wsl, 'c-tags'))).toEqual(['gpu'])
    expect(within(cell(wsl, 'c-act')).getByRole('link', { name: 'Open' })).toBeTruthy()
    expect(within(cell(wsl, 'c-act')).getByRole('button', { name: /Upgrade/ })).toBeTruthy()
    expect(tip(cell(await row('studio'), 'c-name'))).toEqual(['macOS · arm64 · This machine'])
  })

  it('shows the state chips: Not prepared with Prepare, Image update, No runtime, last seen', async () => {
    const calls = app('/nodes', {
      [`POST /api/v1/nodes/${encodeURIComponent(`${PROFILE}:t1:lab`)}/api/v1/prepare`]: () => json(202, { jobs: [] }),
    })
    const lab = await row('lab')
    expect(shown(cell(lab, 'c-state'))).toBe('OnlineNot prepared')
    expect(shown(cell(lab, 'c-runtime'))).toBe('No runtime')
    fireEvent.click(within(lab).getByRole('button', { name: 'Prepare' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/prepare'))).toBe(true))
    const nas = await row('nas')
    const update = within(cell(nas, 'c-state')).getByRole('link', { name: 'Image update' })
    expect(update.getAttribute('href')).toBe('/nodes/me%40relay%3At1%3Anas')
    const old = await row('old')
    expect(tip(cell(old, 'c-state'))).toEqual(['Last seen 3 h ago'])
    expect(old.className).toBe('item offline')
    expect(within(cell(await row('wsl-box'), 'c-act')).queryByRole('button', { name: 'Prepare' })).toBeNull()
  })

  it('Remove shows for an offline node, needs "manage" and confirms first', async () => {
    const calls = app('/nodes', { [`DELETE ${R}/nodes/old`]: () => new Response(null, { status: 204 }) })
    expect(within(await row('wsl-box')).queryByRole('button', { name: /Remove/ })).toBeNull()
    const guest = within(await row('guest')).getByRole('button', { name: 'Remove guest' }) as HTMLButtonElement
    expect(guest.disabled).toBe(true)
    expect(guest.title).toContain('"manage"')
    fireEvent.click(within(await row('old')).getByRole('button', { name: 'Remove old' }))
    fireEvent.click(within(await screen.findByRole('dialog', { name: 'Remove node' })).getByRole('button', { name: 'Remove node' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path === `${R}/nodes/old`)).toBe(true))
  })

  it('edits the tags of a node in a dialog', async () => {
    const calls = app('/nodes', { [`PATCH ${R}/nodes/wsl-box`]: () => json(200, NODES[1]) })
    const guestEdit = within(await row('guest')).getByRole('button', { name: 'Edit tags of guest' }) as HTMLButtonElement
    expect(guestEdit.disabled).toBe(true)
    fireEvent.click(within(await row('wsl-box')).getByRole('button', { name: 'Edit tags of wsl-box' }))
    const dialog = await screen.findByRole('dialog', { name: 'Tags of wsl-box' })
    fireEvent.change(within(dialog).getByLabelText('New tag'), { target: { value: 'fast' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save tags' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ tags: ['linux', 'gvisor', 'gpu', 'fast'] }))
    // The local node has no relay: no edit button.
    expect(within(await row('studio')).queryByRole('button', { name: /Edit tags/ })).toBeNull()
  })

  it('filters by search, team, state and tag in the query string, and group None shows the Team column', async () => {
    app()
    await row('wsl-box')
    fireEvent.change(screen.getByLabelText('Search nodes'), { target: { value: 'wsl' } })
    await waitFor(() => expect(screen.getAllByTestId('node-row')).toHaveLength(1))
    expect(window.location.search).toBe('?q=wsl')
    fireEvent.change(screen.getByLabelText('Search nodes'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('State'), { target: { value: 'offline' } })
    await waitFor(() => expect(screen.getAllByTestId('node-row').map((r) => r.getAttribute('aria-label'))).toEqual(['old', 'guest']))
    fireEvent.change(screen.getByLabelText('State'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'gpu' } })
    await waitFor(() => expect(screen.getAllByTestId('node-row').map((r) => r.getAttribute('aria-label'))).toEqual(['wsl-box']))
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('Team'), { target: { value: 'me@relay\u0000t2' } })
    await waitFor(() => expect(screen.getAllByTestId('node-row').map((r) => r.getAttribute('aria-label'))).toEqual(['guest']))
    fireEvent.change(screen.getByLabelText('Team'), { target: { value: '' } })
    fireEvent.click(screen.getByRole('radio', { name: 'None' }))
    expect(window.location.search).toBe('?group=none')
    expect(await screen.findByRole('columnheader', { name: 'Team' })).toBeTruthy()
    expect(screen.queryByRole('rowgroup', { name: 'Lab' })).toBeNull()
    expect(shown(cell(await row('wsl-box'), 'c-team'))).toBe('Lab')
    expect(shown(cell(await row('studio'), 'c-team'))).toBe('This machine')
    fireEvent.change(screen.getByLabelText('Search nodes'), { target: { value: 'nothing' } })
    fireEvent.click(await screen.findByRole('button', { name: 'Clear the filters' }))
    await waitFor(() => expect(screen.getAllByTestId('node-row')).toHaveLength(NODES.length))
  })

  it('shows CPU and memory bars from the hub usage', async () => {
    app('/nodes', {}, true)
    expect(await screen.findByRole('columnheader', { name: 'Usage' })).toBeTruthy()
    const bars = await within(cell(await row('studio'), 'c-usage')).findByRole('img')
    expect(bars.getAttribute('aria-label')).toBe('CPU 3 of 12 cores (25%) · Memory 4 GB of 16 GB (25%)')
    expect(shown(cell(await row('wsl-box'), 'c-usage'))).toBe('—')
  })

  it('becomes one card per row below 900 px, like the Dens table', () => {
    const narrow = css.slice(css.indexOf('@media (max-width: 899px) {\n  .compact-table'))
    expect(narrow).toMatch(/^@media \(max-width: 899px\) \{\n {2}\.compact-table,\n {2}\.compact-table tbody \{\n {4}display: block;/)
    expect(narrow).toContain('.compact-table tr.item {\n    display: flex;')
  })
})
