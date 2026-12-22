import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Route } from 'wouter'
import { App } from './App'
import { ApiClient } from './api/client'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Den, DenList, MetricHistory, MetricsList, NodeSummary, ProcessList, Settings } from './api/types'
import { AppContext } from './app-context'
import DenPage from './pages/DenPage'
import { denUsage, json, mockFetch, nodeEngine, nodeUsage, type Routes } from './test/helpers'

vi.mock('./pages/den/VncViewer', () => ({ VncViewer: () => <div>display</div> }))

const M = '/api/v1/nodes/n1/api/v1/metrics'
const GB = 1024 * 1024 * 1024

const node = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  name: 'studio',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 1, total: 2 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  api_features: ['metrics'],
  ...over,
})

const den = (over: Partial<Den> = {}): Den => ({
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runsc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: { cpus: 1, memory_mb: 512 },
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const now = Date.now()
const t = (agoSec: number) => new Date(now - agoSec * 1000).toISOString()

const history = (step: number): MetricHistory => ({
  den_id: 'b1',
  node_id: 'n1',
  from: t(3600),
  to: t(0),
  step,
  cpu_limit: 1,
  memory_limit: 512 * 1024 * 1024,
  points: [30, 20, 10].map((ago) => ({
    t: t(ago),
    cpu: 0.4,
    cpu_max: 0.6,
    memory: 200 * 1024 * 1024,
    memory_max: 210 * 1024 * 1024,
    net_rx_rate: 1024,
    net_tx_rate: 512,
    block_read_rate: 0,
    block_write_rate: 4096,
    pids: 40,
    disk: 103 * 1024 * 1024,
    dens: 1,
  })),
  notes: [{ metric: 'recording', text: 'The recording encoder runs in its own container.' }],
})

const PROCESSES: ProcessList = {
  at: t(1),
  total: 3,
  processes: [{ pid: 412, user: 'knoll', name: 'firefox', command: '/usr/lib/firefox/firefox --kiosk', state: 'S', cpu: 0.3, memory: 400 * 1024 * 1024 }],
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

/** The den page in a local hub context, with the metrics routes of node n1. */
function renderDen(opts: { node?: Partial<NodeSummary>; den?: Partial<Den> } = {}) {
  const steps: string[] = []
  const calls = mockFetch({
    'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den(opts.den)),
    'GET /api/v1/nodes': () => json(200, [node(opts.node)]),
    'GET /api/v1/nodes/n1/api/v1/dens/b1/recordings': () => json(200, []),
    'GET /api/v1/local/recordings': () => json(200, []),
    [`GET ${M}/current`]: () =>
      json(200, {
        node: nodeUsage(),
        dens: [denUsage({ notes: [{ metric: 'pids', missing: true, text: 'gVisor shows the threads of the sandbox.' }] })],
      }),
    [`GET ${M}/dens/b1`]: (_init, url) => {
      steps.push(url.searchParams.get('step') ?? '')
      return json(200, history(Number(url.searchParams.get('step'))))
    },
    [`GET ${M}/dens/b1/processes`]: () => json(200, PROCESSES),
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  window.history.replaceState(null, '', '/dens/n1/b1')
  render(
    <AppContext.Provider value={state}>
      <Route path="/dens/:node/:id/:tab?">{(p) => <DenPage nodeRef={p.node} denId={p.id} tab={p.tab} />}</Route>
    </AppContext.Provider>,
  )
  return { calls, steps }
}

const openUsage = async () => fireEvent.click(await screen.findByRole('tab', { name: 'Usage' }))

describe('den Usage tab', () => {
  it('shows the live tiles, the facts, the charts and the notes', async () => {
    renderDen()
    await openUsage()
    const cpu = within(await screen.findByRole('listitem', { name: 'CPU' }))
    expect(cpu.getByText('0.5 cores')).toBeTruthy()
    const pids = within(screen.getByRole('listitem', { name: 'PIDs' }))
    expect(pids.getByText('—')).toBeTruthy()
    expect(pids.getByRole('tooltip').textContent).toBe('gVisor shows the threads of the sandbox.')
    const facts = screen.getByLabelText('Connections')
    expect(facts.textContent).toContain('Display clients1')
    expect(facts.textContent).toContain('Port connections2')
    for (const title of ['CPU', 'Memory', 'Network', 'Block IO', 'Disk']) expect(await screen.findByRole('figure', { name: title })).toBeTruthy()
    expect(within(screen.getByRole('figure', { name: 'CPU' })).getByTestId('limit-line')).toBeTruthy()
    expect(within(screen.getByRole('figure', { name: 'Memory' })).getByTestId('limit-line')).toBeTruthy()
    expect(within(screen.getByRole('list', { name: 'Notes' })).getByText('The recording encoder runs in its own container.')).toBeTruthy()
  })

  it('asks for the step of the chosen range', async () => {
    const { steps } = renderDen()
    await openUsage()
    await waitFor(() => expect(steps).toEqual(['10']))
    fireEvent.click(screen.getByRole('radio', { name: '24 h' }))
    await waitFor(() => expect(steps).toEqual(['10', '300']))
    fireEvent.click(screen.getByRole('radio', { name: '1 y' }))
    await waitFor(() => expect(steps).toEqual(['10', '300', '86400']))
  })

  it('lists the processes on request', async () => {
    const { calls } = renderDen()
    await openUsage()
    expect(calls.some((c) => c.path.endsWith('/processes'))).toBe(false)
    fireEvent.click(await screen.findByRole('button', { name: 'Show processes' }))
    const table = await screen.findByRole('table', { name: 'Processes' })
    expect(within(table).getByText('firefox')).toBeTruthy()
    expect(within(table).getByText('0.3 cores')).toBeTruthy()
    expect(screen.getByText(/3 processes in the den/)).toBeTruthy()
  })

  it('needs "use" for the processes', async () => {
    renderDen({ den: { allowed: ['view'] } })
    await openUsage()
    const button = (await screen.findByRole('button', { name: 'Show processes' })) as HTMLButtonElement
    expect(button.disabled).toBe(true)
    expect(button.title).toContain('"use"')
  })

  it('a node without the metrics feature shows the version chip and gets no metrics calls', async () => {
    const { calls } = renderDen({ node: { version: '0.2.14', api_features: ['record'], local: false, via: 'relay', allowed: ['view', 'use'] } })
    await openUsage()
    expect(await screen.findByText('Needs Knoll v0.2.15')).toBeTruthy()
    expect(screen.getByText('Usage needs a newer Knoll on studio.')).toBeTruthy()
    expect(calls.some((c) => c.path.includes('/metrics/'))).toBe(false)
  })
})

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }

/** The whole app on a local hub; `hubMetrics` gives the hub the metrics feature. */
function app(path: string, hubMetrics: boolean, routes: Routes = {}) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  return mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.15', api_features: hubMetrics ? ['metrics'] : [] }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, [node()]),
    ...routes,
  })
}

describe('node Usage tab', () => {
  it('shows the totals, the runtimes, the top dens and the history', async () => {
    const calls = app('/nodes/n1/usage', false, {
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, { id: 'n1', name: 'studio', os: 'linux', arch: 'amd64', version: '0.2.15' }),
      'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }),
      [`GET ${M}/current`]: () =>
        json(200, {
          node: nodeUsage({ notes: [{ metric: 'knoll', text: 'Knoll reads the engine every 10 s.' }] }),
          dens: [
            denUsage(),
            denUsage({ den_id: 'b2', name: 'build', cpu: 0.9, memory: 100 * 1024 * 1024 }),
            denUsage({ den_id: 'b3', name: 'idle', state: 'stopped', at: '0001-01-01T00:00:00Z' }),
          ],
        }),
      [`GET ${M}/node`]: () => json(200, { ...history(10), den_id: undefined }),
    })
    render(<App />)
    const cpu = within(await screen.findByRole('listitem', { name: 'Host CPU' }))
    expect(cpu.getByText('3 cores')).toBeTruthy()
    expect(cpu.getByText('25%')).toBeTruthy()
    expect(cpu.getByRole('tooltip').textContent).toBe('25% of 12 CPUs · load 2.50 2.00 1.50')
    expect(within(screen.getByRole('listitem', { name: 'Uptime' })).getByText('3 d 4 h')).toBeTruthy()
    expect(within(screen.getByRole('table', { name: 'Runtimes' })).getByText('Docker')).toBeTruthy()
    const byCpu = within(screen.getByRole('region', { name: 'Top dens by CPU' }))
    expect(byCpu.getAllByRole('link').map((a) => a.textContent)).toEqual(['build', 'dev'])
    expect(byCpu.getByRole('link', { name: 'dev' }).getAttribute('href')).toBe('/dens/n1/b1')
    const byMemory = within(screen.getByRole('region', { name: 'Top dens by memory' }))
    expect(byMemory.getAllByRole('link').map((a) => a.textContent)).toEqual(['dev', 'build'])
    expect(await screen.findByRole('figure', { name: 'Dens running' })).toBeTruthy()
    expect(within(screen.getByRole('list', { name: 'Notes' })).getByText('Knoll reads the engine every 10 s.')).toBeTruthy()
    expect(calls.some((c) => c.path === `${M}/node`)).toBe(true)
  })

  it('a node without the metrics feature shows the version chip', async () => {
    const calls = app('/nodes/n1/usage', false, {
      'GET /api/v1/nodes': () => json(200, [node({ version: '0.2.14', api_features: ['jobs'] })]),
      'GET /api/v1/nodes/n1/api/v1/node': () => json(200, { id: 'n1', name: 'studio', os: 'linux', arch: 'amd64', version: '0.2.14' }),
      'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, []),
    })
    render(<App />)
    expect(await screen.findByText('Needs Knoll v0.2.15')).toBeTruthy()
    expect(calls.some((c) => c.path.includes('/metrics/'))).toBe(false)
  })
})

const LIST: DenList = {
  dens: [
    { den: den({ allowed: undefined }), node_ref: 'n1', node_id: 'n1', node_name: 'studio', via: 'local' },
    { den: den({ id: 'b2', name: 'build', kind: 'shell', state: 'stopped' }), node_ref: 'n1', node_id: 'n1', node_name: 'studio', via: 'local' },
  ],
  errors: [],
}

const HUB: MetricsList = {
  nodes: [
    { node: nodeUsage(), node_ref: 'n1', node_name: 'studio', via: 'local' },
    { node: nodeUsage({ node_id: 'n2', cpus: 4, cpu: 1, memory: 4 * GB, memory_total: 16 * GB }), node_ref: 'w:t1:n2', node_name: 'gpu', via: 'relay' },
  ],
  dens: [
    { usage: denUsage(), node_ref: 'n1', node_id: 'n1', node_name: 'studio', via: 'local' },
    { usage: denUsage({ den_id: 'b9', name: 'train', cpu: 3.5, cpu_limit: 4, memory: 2 * GB, memory_limit: 8 * GB }), node_ref: 'w:t1:n2', node_id: 'n2', node_name: 'gpu', via: 'relay' },
  ],
  errors: [{ node_ref: 'w:t1:old', node_name: 'old', error: 'Knoll 0.2.14 has no usage.', needs_version: '0.2.15' }],
}

describe('Dens usage column', () => {
  it('shows CPU and memory bars with the exact values in the title', async () => {
    const calls = app('/dens', true, {
      'GET /api/v1/dens': () => json(200, LIST),
      'GET /api/v1/metrics/current': () => json(200, HUB),
    })
    render(<App />)
    expect(await screen.findByRole('columnheader', { name: 'Usage' })).toBeTruthy()
    const cell = await screen.findByRole('img', { name: 'CPU 0.5 of 1 core (50%) · Memory 256 MB of 512 MB (50%)' })
    expect(cell.getAttribute('title')).toBe('CPU 0.5 of 1 core (50%) · Memory 256 MB of 512 MB (50%)')
    expect(cell.closest('td')?.className).toBe('c-usage')
    const stopped = screen.getAllByTestId('den-row').find((r) => within(r).queryByRole('link', { name: 'build' }))!
    expect(stopped.querySelector('td.c-usage')?.textContent).toBe('—')
    expect(calls.filter((c) => c.path === '/api/v1/metrics/current')).toHaveLength(1)
  })

  it('has no column and no call when the hub lacks the metrics feature', async () => {
    const calls = app('/dens', false, { 'GET /api/v1/dens': () => json(200, LIST) })
    render(<App />)
    await waitFor(() => expect(screen.getAllByTestId('den-row')).toHaveLength(2))
    expect(screen.queryByRole('columnheader', { name: 'Usage' })).toBeNull()
    expect(document.querySelector('.c-usage')).toBeNull()
    expect(calls.some((c) => c.path === '/api/v1/metrics/current')).toBe(false)
  })
})

describe('Nodes usage', () => {
  it('sums the nodes in the header and lists the top dens and the nodes that need a newer Knoll', async () => {
    app('/nodes', true, { 'GET /api/v1/metrics/current': () => json(200, HUB) })
    render(<App />)
    const summary = await screen.findByLabelText('Usage summary')
    expect(within(summary).getAllByRole('tooltip').map((t) => t.textContent)).toEqual(['4 of 16 cores', '12 GB of 48 GB'])
    const shown = summary.cloneNode(true) as HTMLElement
    shown.querySelectorAll('[role="tooltip"]').forEach((t) => t.remove())
    expect(shown.textContent).toBe('CPU 25%Memory 25%2 nodes')
    const usage = within(screen.getByRole('region', { name: 'Usage' }))
    expect(usage.getAllByTestId('top-den').map((r) => within(r).getAllByRole('link')[0].textContent)).toEqual(['train', 'dev'])
    expect(usage.getByRole('link', { name: 'gpu' }).getAttribute('href')).toBe('/nodes/w%3At1%3An2')
    const missing = within(usage.getByRole('list', { name: 'Nodes without usage' }))
    expect(missing.getByText('old')).toBeTruthy()
    expect(missing.getByText('Needs Knoll v0.2.15')).toBeTruthy()
  })

  it('shows no summary without the metrics feature of the hub', async () => {
    const calls = app('/nodes', false)
    render(<App />)
    await screen.findByText('studio')
    expect(screen.queryByLabelText('Usage summary')).toBeNull()
    expect(screen.queryByRole('region', { name: 'Usage' })).toBeNull()
    expect(calls.some((c) => c.path === '/api/v1/metrics/current')).toBe(false)
  })
})
