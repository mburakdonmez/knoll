import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { AdminUsage, Me, NodeInfo, NodeSummary, Profile, RelayInfo, Settings, Team, UpdateStatus } from './api/types'
import { compareVersions, hasFeature, inferFeatures } from './lib/features'
import { upgradeBlocked } from './lib/upgrade'
import { nextVersion } from './lib/fleetUpdates'
import { job, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const REF = 'me@relay:t1:n1'
const API = `/api/v1/nodes/${encodeURIComponent(REF)}/api/v1`

const summary = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: REF,
  profile: 'me@relay',
  team_id: 't1',
  team_name: 'Lab',
  name: 'wsl-box',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: false,
  via: 'relay',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [nodeEngine({ ready: false })],
  ready: false,
  images: [],
  allowed: ['view', 'create', 'manage', 'upgrade'],
  version: '0.2.1',
  ...over,
})

const info = (s: NodeSummary): NodeInfo => ({
  id: s.id,
  name: s.name,
  os: s.os,
  arch: s.arch,
  version: s.version ?? '',
  backend: 'docker',
  dens: s.dens,
  default_engine: s.default_engine,
  engines: s.engines,
  ready: s.ready,
  images: s.images,
  api_features: s.api_features,
  update: s.update,
})

function app(path: string, node: NodeSummary, extra: Routes = {}) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  localStorage.removeItem('knoll.jobs.open')
  window.history.replaceState(null, '', path)
  const s: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true }
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.3' }),
    'GET /api/v1/settings': () => json(200, s),
    'GET /api/v1/nodes': () => json(200, [node]),
    [`GET ${API}/node`]: () => json(200, info(node)),
    [`GET ${API}/dens`]: () => json(200, []),
    [`GET ${API}/engines`]: () => json(200, []),
    ...extra,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('feature inference', () => {
  it('infers features from the version of nodes without api_features', () => {
    expect(inferFeatures('0.2.1', undefined)).toEqual([])
    expect(inferFeatures('v0.2.2', null)).toEqual(['images', 'jobs', 'prepare'])
    expect(inferFeatures('0.2.2-3-gabc', undefined)).toEqual(['images', 'jobs', 'prepare'])
    expect(inferFeatures('dev', undefined)).toEqual(['images', 'jobs', 'prepare'])
    expect(inferFeatures('0.2.3', undefined)).toEqual(['fs', 'images', 'jobs', 'ports', 'prepare', 'upgrade'])
    expect(inferFeatures('0.2.1', ['jobs'])).toEqual(['jobs'])
    expect(hasFeature({ version: '0.2.1' }, 'prepare')).toBe(false)
    expect(hasFeature({}, 'prepare')).toBe(true)
    expect(compareVersions('0.10.0', '0.9.9')).toBe(1)
    expect(nextVersion('0.2.90', { latest: '0.2.91' } as never, null)).toBe('0.2.91')
    expect(nextVersion('0.2.91', { latest: '0.2.91' } as never, null)).toBeNull()
    expect(nextVersion('0.2.9', { latest: '0.2.9', channel: 'stable' } as never, { stable: '0.2.10', beta: '0.3.0-beta.1' })).toBe('0.2.10')
    expect(nextVersion('0.2.9', { latest: '0.2.9', channel: 'beta' } as never, { stable: '0.2.10', beta: '0.3.0-beta.1' })).toBe('0.3.0-beta.1')
    expect(nextVersion('0.2.9', undefined, { stable: '0.2.10' })).toBeNull()
  })

  it('blocks the upgrade without the permission, the feature or the link', () => {
    expect(upgradeBlocked(summary({ version: '0.2.3' }))).toBeNull()
    expect(upgradeBlocked(summary({ version: '0.2.3', allowed: ['view', 'manage'] }))).toMatch(/upgrade/)
    expect(upgradeBlocked(summary())).toMatch(/cannot upgrade from here\. Upgrade it once on that machine\./)
    expect(upgradeBlocked(summary({ version: '0.2.3', online: false }))).toMatch(/offline/)
  })
})

describe('version skew', () => {
  it('a node without prepare shows the chip and never calls prepare, images or jobs', async () => {
    const calls = app('/nodes/' + encodeURIComponent(REF) + '/runtimes', summary())
    const section = await screen.findByRole('region', { name: 'Preparation' })
    expect(within(section).getByText('Needs Knoll v0.2.2')).toBeTruthy()
    // 0.2.1 cannot upgrade remotely: no button.
    expect(within(section).queryByRole('button', { name: /Upgrade/ })).toBeNull()
    await waitFor(() => expect(calls.some((c) => c.path === `${API}/node`)).toBe(true))
    const gated = calls.filter((c) => /\/(prepare|images|jobs)\b/.test(c.path))
    expect(gated).toEqual([])
  })

  it('the chip starts the upgrade as a job when the node can upgrade', async () => {
    const node = summary({ version: '0.2.3', api_features: ['jobs', 'upgrade'], update: { latest: '0.2.4' } as never })
    const up = job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.4', target: '0.2.4', engine: undefined })
    let started = false
    const calls = app('/nodes/' + encodeURIComponent(REF) + '/runtimes', node, {
      [`GET ${API}/jobs`]: () => json(200, started ? [up] : []),
      [`POST ${API}/upgrade`]: () => {
        started = true
        return json(202, { status: { current: '0.2.3', latest: '0.2.4' }, job: up })
      },
    })
    const section = await screen.findByRole('region', { name: 'Preparation' })
    expect(within(section).getByText('Needs Knoll v0.2.2')).toBeTruthy()
    fireEvent.click(within(section).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('v0.2.4')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/upgrade`)).toBe(true))
    expect(calls.some((c) => c.path.endsWith('/prepare'))).toBe(false)
    // The confirm becomes the progress view of the job.
    const view = await screen.findByTestId('upgrade-progress')
    expect(view.textContent).toContain('Upgrading wsl-box to v0.2.4')
  })

  // A v0.3.1 node does not refuse during an image job, so the dialog tells it before the click.
  it('the confirm names the job of an older node that the restart cancels', async () => {
    const node = summary({ version: '0.3.1', api_features: ['jobs', 'upgrade'], update: { latest: '0.3.2' } as never })
    const now = new Date().toISOString()
    app('/nodes/' + encodeURIComponent(REF) + '/runtimes', node, {
      [`GET ${API}/jobs`]: () => json(200, [job({ state: 'queued', created_at: now })]),
    })
    const section = await screen.findByRole('region', { name: 'Preparation' })
    fireEvent.click(within(section).getByRole('button', { name: /Upgrade/ }))
    const jobs = await within(await screen.findByRole('dialog')).findByTestId('upgrade-jobs')
    expect(jobs.textContent).toContain('The restart cancels “Build Desktop image” (waiting).')
  })

  // A v0.3.1 relay drops waits_until and no_restart from its node list: the confirm reads them from the node.
  it.each([
    { name: 'a wait that is over', own: { waits_until: '2026-01-01T10:00:00Z' }, text: 'The first refusal was more than 6 hours ago, so Knoll does not wait.' },
    { name: 'no restart', own: { no_restart: true }, text: null },
  ])('the confirm reads from the node: $name', async ({ own, text }) => {
    const node = summary({ version: '0.3.2', api_features: ['jobs', 'upgrade'], update: { latest: '0.3.3' } as never })
    const now = new Date().toISOString()
    const calls = app('/nodes/' + encodeURIComponent(REF) + '/runtimes', node, {
      [`GET ${API}/jobs`]: () => json(200, [job({ started_at: now, created_at: now })]),
      [`GET ${API}/node`]: () => json(200, info({ ...node, update: { latest: '0.3.3', ...own } as never })),
    })
    const section = await screen.findByRole('region', { name: 'Preparation' })
    await screen.findByLabelText(/^Jobs.*1/)
    const reads = () => calls.filter((c) => c.path === `${API}/node`).length
    const before = reads()
    fireEvent.click(within(section).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(reads()).toBeGreaterThan(before))
    if (text) await waitFor(() => expect(within(dialog).getByTestId('upgrade-jobs').textContent).toContain(text))
    else await waitFor(() => expect(within(dialog).queryByTestId('upgrade-jobs')).toBeNull())
  })

  it('a refusal shows its reason in the dialog, never a command, and nothing in the row', async () => {
    const node = summary({ version: '0.2.3', update: { latest: '0.2.4' } as never, ready: true, engines: [nodeEngine()] })
    app('/nodes', node, {
      [`GET ${API}/jobs`]: () => json(200, []),
      [`POST ${API}/upgrade`]: () =>
        json(409, {
          error: { code: 'conflict', detail: 'manual_update', message: 'Installed with Homebrew, but Knoll does not find the brew program on that Mac', command: 'brew upgrade mburakdonmez/knoll/knoll' },
        }),
    })
    const card = await screen.findByRole('row', { name: 'wsl-box' })
    expect(within(card).getByText('v0.2.3')).toBeTruthy()
    expect(within(card).getByText('v0.2.4')).toBeTruthy()
    fireEvent.click(within(card).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain('wsl-box cannot upgrade now. Installed with Homebrew, but Knoll does not find the brew program')
    expect(within(dialog).getByRole('button', { name: 'Try again' })).toBeTruthy()
    expect(document.body.textContent).not.toContain('brew upgrade')
    expect(screen.queryByLabelText('Update command')).toBeNull()
    expect(within(card).queryByTestId('upgrade-refusal')).toBeNull()
  })

  it('the progress view follows the job through the restart of the node', async () => {
    const node = summary({ version: '0.2.8', api_features: ['jobs', 'upgrade'], update: { latest: '0.2.9', method: 'system' } as never, ready: true, engines: [nodeEngine()] })
    const steps = (active: number, end = false) =>
      ['Download v0.2.9', 'Unpack and check v0.2.9', 'Save a copy of v0.2.8', 'Install v0.2.9 as root (sudo)', 'Check v0.2.9', 'Restart knoll-relay.service', 'Start v0.2.9'].map(
        (label, i) => ({
          id: ['fetch', 'stage', 'backup', 'install', 'verify', 'services', 'start'][i],
          label,
          weight: 100 / 7,
          state: (end || i < active ? 'done' : i === active ? 'active' : 'pending') as 'done' | 'active' | 'pending',
        }),
      )
    let phase: 'idle' | 'running' | 'restart' | 'done' = 'idle'
    const up = job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.9', target: '0.2.9', engine: undefined })
    app('/nodes', node, {
      [`GET ${API}/jobs`]: () => {
        if (phase === 'idle') return json(200, [])
        if (phase === 'restart') return json(502, { error: { code: 'unavailable', message: 'the node is offline' } })
        if (phase === 'done') return json(200, [{ ...up, state: 'done', progress: { step: 'Updated to v0.2.9', percent: 100, steps: steps(0, true) } }])
        return json(200, [{ ...up, progress: { step: 'Install v0.2.9 as root (sudo)', steps: steps(3) } }])
      },
      [`POST ${API}/upgrade`]: () => {
        phase = 'running'
        return json(202, { status: { current: '0.2.8', latest: '0.2.9' }, job: up })
      },
    })
    const card = await screen.findByRole('row', { name: 'wsl-box' })
    await within(card).findByRole('button', { name: /Upgrade/ })
    fireEvent.click(within(card).getByRole('button', { name: /Upgrade/ }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Upgrade' }))
    const view = await screen.findByTestId('upgrade-progress')
    await waitFor(() => expect(within(view).getByText('Install v0.2.9 as root (sudo)')).toBeTruthy())
    expect(view.textContent).toContain('Upgrading wsl-box to v0.2.9')
    phase = 'restart'
    await waitFor(() => expect(screen.getByTestId('upgrade-restarting').textContent).toBe('Restarting wsl-box…'), { timeout: 4000 })
    phase = 'done'
    await waitFor(() => expect(screen.getByTestId('upgrade-progress').dataset.phase).toBe('done'), { timeout: 4000 })
    expect(screen.getByTestId('upgrade-progress').textContent).toContain('Updated to v0.2.9')
  })

  it('the Jobs panel opens the steps of a rolled back upgrade', async () => {
    const node = summary({ version: '0.2.8', api_features: ['jobs', 'upgrade'], ready: true, engines: [nodeEngine()] })
    const failed = job({
      id: 'u2',
      kind: 'app_update',
      title: 'Update Knoll to 0.2.9',
      target: '0.2.9',
      engine: undefined,
      state: 'failed',
      actions: [],
      error: 'Update failed, back on v0.2.8: knoll-relay.service did not answer with v0.2.9 within 2m0s (connection refused)',
      progress: {
        step: 'Update failed',
        steps: [
          { id: 'services', label: 'Restart knoll-relay.service', state: 'failed', weight: 50 },
          { id: 'restore', label: 'Restore v0.2.8', state: 'done', weight: 0 },
        ],
      },
    })
    localStorage.setItem('knoll.jobs.open', '1')
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes')
    mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.9' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () => json(200, [node]),
      [`GET ${API}/node`]: () => json(200, info(node)),
      [`GET ${API}/dens`]: () => json(200, []),
      [`GET ${API}/engines`]: () => json(200, []),
      [`GET ${API}/jobs`]: () => json(200, [failed]),
    })
    render(<App />)
    const panel = await screen.findByRole('complementary', { name: 'Jobs' })
    fireEvent.click(await within(panel).findByRole('button', { name: 'Show steps' }))
    const view = await screen.findByTestId('upgrade-progress')
    await waitFor(() => expect(view.dataset.phase).toBe('rolled_back'))
    expect(view.textContent).toContain('Rolled back: knoll-relay.service did not answer with v0.2.9 within 2m0s (connection refused)')
    expect(within(view).getByText('Restore v0.2.8')).toBeTruthy()
  })

  it('a node without root access: the dialog offers Set up root access, then upgrades', async () => {
    const node = summary({
      version: '0.2.8',
      api_features: ['jobs', 'upgrade', 'root_helper'],
      ready: true,
      engines: [nodeEngine()],
      update: { latest: '0.2.9', method: 'none', detail: 'Knoll cannot write to /usr/local/bin, and sudo asks for a password', command: 'knoll update' } as never,
    })
    let root = false
    const up = job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.9', target: '0.2.9', engine: undefined })
    const calls = app('/nodes', node, {
      [`GET ${API}/jobs`]: () => json(200, []),
      [`POST ${API}/root-helper/setup`]: () => {
        root = true
        return json(200, { state: 'ready' })
      },
      [`POST ${API}/upgrade`]: () =>
        root
          ? json(202, { status: { current: '0.2.8', latest: '0.2.9' }, job: up })
          : json(409, { error: { code: 'conflict', detail: 'manual_update', message: 'Knoll cannot write to /usr/local/bin, and sudo asks for a password', root_setup: true, command: 'knoll update' } }),
    })
    const card = await screen.findByRole('row', { name: 'wsl-box' })
    // Before the click: the button works, and the row has no note.
    const button = within(card).getByRole('button', { name: /Upgrade/ }) as HTMLButtonElement
    expect(button.disabled).toBe(false)
    expect(within(card).queryByTestId('upgrade-refusal')).toBeNull()
    fireEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain('sudo asks for a password')
    expect(dialog.textContent).not.toContain('knoll update')
    fireEvent.click(within(refusal).getByRole('button', { name: 'Set up root access' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && c.path === `${API}/upgrade`).length).toBe(2))
    expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/root-helper/setup`)).toBe(true)
    expect(await within(dialog).findByTestId('upgrade-progress')).toBeTruthy()
  })

  it('a refusal for root access offers no setup when the node has no root helper', async () => {
    const node = summary({ version: '0.2.8', api_features: ['jobs', 'upgrade'], ready: true, engines: [nodeEngine()], update: { latest: '0.2.9', method: 'deb' } as never })
    app('/nodes', node, {
      [`GET ${API}/jobs`]: () => json(200, []),
      [`POST ${API}/upgrade`]: () => json(409, { error: { code: 'conflict', detail: 'manual_update', message: 'Installing the package needs root, and sudo asks for a password', root_setup: true } }),
    })
    fireEvent.click(within(await screen.findByRole('row', { name: 'wsl-box' })).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    expect(await within(dialog).findByTestId('upgrade-refusal')).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: 'Set up root access' })).toBeNull()
    expect(within(dialog).queryByRole('textbox')).toBeNull()
  })

  it('a Mac on a Knoll that upgrades its cask only there: Upgrade stays off, the reason in its tooltip, no note in the row', async () => {
    const node = summary({
      name: 'build-box',
      os: 'darwin',
      version: '0.2.23',
      api_features: ['jobs', 'upgrade', 'upgrade_files'],
      ready: true,
      engines: [nodeEngine()],
      update: { latest: '0.2.24', method: 'homebrew', command: 'brew upgrade --cask mburakdonmez/knoll/knoll', detail: 'Installed with Homebrew' } as never,
    })
    const calls = app('/nodes', node, { [`GET ${API}/jobs`]: () => json(200, []) })
    const card = await screen.findByRole('row', { name: 'build-box' })
    const button = within(card).getByRole('button', { name: /Upgrade/ }) as HTMLButtonElement
    expect(button.disabled).toBe(true)
    expect(within(button.closest('.upgrade-blocked') as HTMLElement).getByRole('tooltip').textContent).toBe(
      'Knoll v0.2.23 on this Mac cannot upgrade from here. Upgrade it once in its own app.',
    )
    expect(within(card).queryByTestId('upgrade-refusal')).toBeNull()
    expect(card.textContent).not.toContain('brew upgrade')
    fireEvent.click(button)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('a member without upgrade gets a disabled button', async () => {
    const node = summary({ version: '0.2.3', allowed: ['view', 'create'], update: { latest: '0.2.4' } as never, ready: true })
    app('/nodes', node, { [`GET ${API}/jobs`]: () => json(200, []) })
    const card = await screen.findByRole('row', { name: 'wsl-box' })
    await within(card).findByText('v0.2.4')
    expect(within(card).queryByRole('button', { name: /Upgrade/ })).toBeNull()
  })

  it('Settings → Updates lists the nodes with a newer Knoll under Relay and nodes', async () => {
    const node = summary({ version: '0.2.3', api_features: ['jobs', 'upgrade'], update: { latest: '0.2.4' } as never, ready: true })
    app('/settings', node, {
      'GET /api/v1/updates': () => json(200, { current: '0.2.3', channel: 'stable', mode: 'ask', state: 'idle', method: 'self' }),
      [`GET ${API}/jobs`]: () => json(200, []),
    })
    const card = await screen.findByRole('region', { name: 'Updates' })
    const fleet = await within(card).findByRole('group', { name: 'Relay and nodes' })
    expect(await within(fleet).findByText('wsl-box')).toBeTruthy()
    expect(within(fleet).getByText('v0.2.4')).toBeTruthy()
    expect(within(fleet).getByRole('button', { name: /Upgrade/ })).toBeTruthy()
  })
})

describe('upgrade with the hub releases', () => {
  // The node checked a few hours ago and saw 0.2.9; the hub already reads 0.2.10.
  const stale = summary({ version: '0.2.9', api_features: ['jobs', 'upgrade'], update: { latest: '0.2.9', channel: 'stable' } as never, ready: true })
  const releases = (stable: string): Routes => ({
    'GET /api/v1/updates/releases': () => json(200, { stable }),
    [`GET ${API}/jobs`]: () => json(200, []),
  })

  it('the node page shows the chip and Upgrade, and sends the version', async () => {
    const up = job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.10', target: '0.2.10', engine: undefined })
    const calls = app('/nodes/' + encodeURIComponent(REF), stale, {
      ...releases('0.2.10'),
      [`POST ${API}/upgrade`]: () => json(202, { status: { current: '0.2.9', latest: '0.2.10' }, job: up }),
    })
    const head = (await screen.findByRole('heading', { level: 1, name: /wsl-box/ })).closest('.page-head') as HTMLElement
    expect(await within(head).findByText('v0.2.10')).toBeTruthy()
    fireEvent.click(await within(head).findByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('v0.2.10')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === `${API}/upgrade`)?.body).toEqual({ version: '0.2.10' }))
  })

  it('the Nodes list shows the chip and Upgrade', async () => {
    app('/nodes', stale, releases('0.2.10'))
    const card = await screen.findByRole('row', { name: 'wsl-box' })
    expect(await within(card).findByText('v0.2.10')).toBeTruthy()
    expect(await within(card).findByRole('button', { name: /Upgrade/ })).toBeTruthy()
  })

  it('a node whose upgrade restarts the relay service upgrades, and the confirm says so', async () => {
    const node = { ...stale, update: { ...stale.update!, method: 'system', restarts: ['knoll-relay.service'], restarts_relay: true } } as NodeSummary
    const calls = app('/nodes/' + encodeURIComponent(REF), node, {
      ...releases('0.2.10'),
      [`POST ${API}/upgrade`]: () => json(202, { status: { current: '0.2.9', latest: '0.2.10' } }),
    })
    const head = (await screen.findByRole('heading', { level: 1, name: /wsl-box/ })).closest('.page-head') as HTMLElement
    fireEvent.click(await within(head).findByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('This also upgrades and restarts the relay on wsl-box.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/upgrade`)).toBe(true))
  })

  it('the node of a relay process upgrades as the relay: the operator confirm, then the relay upgrade', async () => {
    const node = { ...stale, update: { ...stale.update!, method: 'self', relay_host: true } } as NodeSummary
    const ADMIN = '/api/v1/profiles/me%40relay/relay/api/v1/admin'
    const calls = app('/nodes/' + encodeURIComponent(REF), node, {
      ...releases('0.2.10'),
      [`POST ${ADMIN}/upgrade`]: () => json(202, { status: { current: '0.2.9', latest: '0.2.10' }, job: { id: 'r1' } }),
      [`GET ${ADMIN}/update`]: () => json(200, { current: '0.2.9', latest: '0.2.10', state: 'downloading', method: 'self', channel: 'stable', mode: 'ask' }),
    })
    const head = (await screen.findByRole('heading', { level: 1, name: /wsl-box/ })).closest('.page-head') as HTMLElement
    const button = (await within(head).findByRole('button', { name: /^Upgrade/ })) as HTMLButtonElement
    expect(button.disabled).toBe(false)
    fireEvent.click(button)
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade wsl-box' })
    expect(dialog.textContent).toContain('wsl-box also runs the relay: it upgrades as the relay.')
    expect(dialog.textContent).toContain('The relay restarts too, and every node and user loses it for a few seconds.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === `${ADMIN}/upgrade`)?.body).toEqual({ confirm: true, version: '0.2.10' }))
    expect(await within(dialog).findByTestId('upgrade-progress')).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/upgrade`)).toBe(false)
  })

  it('the node of a relay process without the operator role: Upgrade stays off and its tooltip names the role', async () => {
    const node = { ...stale, allowed: ['view', 'manage'], update: { ...stale.update!, method: 'self', relay_host: true } } as NodeSummary
    expect(upgradeBlocked(node)).toBe('wsl-box also runs the relay: upgrading it restarts the relay, so it needs the relay operator role.')
    expect(upgradeBlocked({ ...node, update: { ...node.update!, relay_host: false } })).toMatch(/needs the "upgrade" action\. Team owners and managers have it/)
    // This machine through a relay is not the relay host.
    expect(upgradeBlocked({ ...stale, via: 'self', local: true })).toBeNull()
  })

  it('no chip and no Upgrade when the node and the hub are current', async () => {
    const calls = app('/nodes/' + encodeURIComponent(REF), stale, releases('0.2.9'))
    const head = (await screen.findByRole('heading', { level: 1, name: /wsl-box/ })).closest('.page-head') as HTMLElement
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/updates/releases')).toBe(true))
    expect(within(head).getByText('v0.2.9')).toBeTruthy()
    expect(within(head).queryByText('v0.2.10')).toBeNull()
    expect(within(head).queryByRole('button', { name: /^Upgrade/ })).toBeNull()
  })
})

const team = (over: Partial<Team> = {}): Team =>
  ({
    id: 't1',
    slug: 'lab',
    name: 'Lab',
    role: 'owner',
    plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
    usage: { members: 2, nodes: 3, dens: 1 },
    settings: { member_node_actions: ['view', 'create'], member_den_actions: ['view'] },
    ...over,
  }) as Team

function relays(
  operator: boolean,
  opts: { path?: string; relayLatest?: string; hubStable?: string; nodes?: NodeSummary[]; update?: Partial<UpdateStatus>; routes?: Routes; features?: string[] } = {},
) {
  const profile: Profile = {
    name: 'me@relay',
    relay_url: 'https://relay.example',
    user: { id: 'u1', email: 'me@example.com', email_verified: true },
    current: true,
    valid: true,
  }
  const latest = opts.relayLatest ?? '0.2.91'
  const rInfo: RelayInfo = {
    name: 'relay.example',
    version: '0.2.90',
    signup: 'invite',
    plans: { enabled: false } as never,
    email_login: false,
    device_login: true,
    api_features: opts.features ?? ['upgrade'],
    latest,
  }
  const me: Me = { context: 'relay', version: '0.2.90', user: profile.user, teams: [team()], team: team(), operator }
  const usage: AdminUsage = { users: 4, teams: 2, nodes: 3, online_nodes: 2, dens: 5, paid_teams: 0, paid_seats: 0 }
  const P = '/api/v1/profiles/me%40relay/relay/api/v1'
  const nodes = opts.nodes ?? []
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', opts.path ?? '/relays')
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.91' }),
    'GET /api/v1/settings': () => json(200, { node_name: 'x', default_runtime: 'auto', onboarded: true }),
    'GET /api/v1/nodes': () => json(200, nodes),
    'GET /api/v1/profiles': () => json(200, [profile]),
    ...(opts.hubStable ? { 'GET /api/v1/updates/releases': () => json(200, { stable: opts.hubStable }) } : {}),
    [`GET ${P}/me`]: () => json(200, me),
    [`GET ${P}/relay/info`]: () => json(200, rInfo),
    [`GET ${P}/admin/users`]: () => json(200, [{ user: profile.user, disabled: false, operator: true, teams: 1 }]),
    [`GET ${P}/admin/teams`]: () => json(200, [team()]),
    [`GET ${P}/admin/nodes`]: () => json(200, nodes.map((n) => ({ ...n, ref: undefined, profile: undefined }))),
    [`GET ${P}/teams/t1/nodes`]: () => json(200, nodes.map((n) => ({ ...n, ref: undefined, profile: undefined }))),
    [`GET ${P}/admin/usage`]: () => json(200, usage),
    [`GET ${P}/admin/update`]: () =>
      json(200, { current: '0.2.90', latest, state: latest === '0.2.90' ? 'idle' : 'available', method: 'service', channel: 'stable', mode: 'ask', ...opts.update }),
    [`POST ${P}/admin/upgrade`]: () => json(202, { status: { current: '0.2.90', latest: '0.2.91' } }),
    ...opts.routes,
  })
  render(<App />)
  return calls
}

describe('relays page', () => {
  // studio hosts another relay and has a link to this one too. linux-box runs in the process of this relay.
  it.each([
    { name: 'the relay names its node', named: 'own', builds: ['other', 'own'], text: 'The restart cancels “Build on own”.' },
    { name: 'only the other node builds', named: 'own', builds: ['other'], text: null },
    { name: 'an older relay names no node', named: undefined, builds: ['other', 'own'], text: 'The restart cancels “Build on other”.' },
  ])('the confirm of the relay names the jobs of its own node: $name', async ({ named, builds, text }) => {
    const now = new Date().toISOString()
    const host = (id: string, name: string) =>
      summary({
        id,
        ref: `me@relay:t1:${id}`,
        name,
        version: '0.2.90',
        api_features: ['jobs', 'upgrade'],
        ready: true,
        update: { current: '0.2.90', latest: '0.2.91', channel: 'stable', method: 'self', relay_host: true } as UpdateStatus,
      })
    const jobsOf = (id: string) => ({
      [`GET /api/v1/nodes/${encodeURIComponent(`me@relay:t1:${id}`)}/api/v1/jobs`]: () =>
        json(200, builds.includes(id) ? [job({ id: `b-${id}`, node_id: id, title: `Build on ${id}`, started_at: now, created_at: now })] : []),
    })
    relays(true, {
      nodes: [host('other', 'studio'), host('own', 'linux-box')],
      update: { method: 'self', relay_host: true, node: named },
      routes: { ...jobsOf('other'), ...jobsOf('own') },
    })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    await screen.findByLabelText(new RegExp(`^Jobs.*${builds.length}`))
    fireEvent.click(await within(row).findByRole('button', { name: /Upgrade relay/ }))
    const dialog = await screen.findByRole('dialog')
    if (text) expect((await within(dialog).findByTestId('upgrade-jobs')).textContent).toContain(text)
    else expect(within(dialog).queryByTestId('upgrade-jobs')).toBeNull()
  })

  it('the confirm of the relay names the jobs also when the node list loads after the click', async () => {
    const now = new Date().toISOString()
    const own = summary({
      version: '0.2.90',
      api_features: ['jobs', 'upgrade'],
      ready: true,
      update: { current: '0.2.90', latest: '0.2.91', channel: 'stable', method: 'self', relay_host: true } as UpdateStatus,
    })
    let answer = () => {}
    const listed = new Promise<void>((r) => (answer = r))
    relays(true, {
      update: { method: 'self', relay_host: true },
      routes: {
        'GET /api/v1/nodes': () => listed.then(() => json(200, [own])),
        [`GET ${API}/jobs`]: () => json(200, [job({ started_at: now, created_at: now })]),
      },
    })
    fireEvent.click(await within(await screen.findByRole('row', { name: 'relay.example' })).findByRole('button', { name: /Upgrade relay/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Knoll still reads the jobs that the restart cancels.')).toBeTruthy()
    answer()
    expect((await within(dialog).findByTestId('upgrade-jobs')).textContent).toContain('The restart cancels “Build Desktop image”.')
    expect(dialog.textContent).not.toContain('Knoll still reads')
  })

  it('operator: totals and an upgrade that confirms first', async () => {
    const calls = relays(true)
    const card = await screen.findByRole('row', { name: 'relay.example' })
    expect((await within(card).findAllByText('Operator')).length).toBeGreaterThan(0)
    expect(within(card).getByText('v0.2.90')).toBeTruthy()
    expect(within(card).getByText('v0.2.91')).toBeTruthy()
    expect(within(card).getByText('2/3 nodes online')).toBeTruthy()
    fireEvent.click(await within(card).findByRole('button', { name: /Upgrade relay/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path.endsWith('/admin/upgrade'))?.body).toEqual({ confirm: true, version: '0.2.91' }))
  })

  it('operator: the progress of the relay upgrade shows in the dialog, never in the table', async () => {
    relays(true)
    const card = await screen.findByRole('row', { name: 'relay.example' })
    fireEvent.click(await within(card).findByRole('button', { name: /Upgrade relay/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    const progress = await within(dialog).findByTestId('upgrade-progress')
    expect(progress.closest('table')).toBeNull()
    expect(document.querySelector('.detail-row')).toBeNull()
  })

  it('non-operator: no admin calls and no upgrade', async () => {
    const calls = relays(false)
    const card = await screen.findByRole('row', { name: 'relay.example' })
    expect(await within(card).findByText('me@example.com')).toBeTruthy()
    expect(within(card).queryByText('Operator')).toBeNull()
    expect(within(card).queryByRole('button', { name: /Upgrade relay/ })).toBeNull()
    expect(calls.some((c) => c.path.includes('/admin/'))).toBe(false)
  })

  it('relay page: the operator gets Upgrade relay in the header when only the hub knows the release', async () => {
    const calls = relays(true, { path: '/relays/relay.example', relayLatest: '0.2.90', hubStable: '0.2.91' })
    const head = (await screen.findByRole('heading', { level: 1, name: /relay\.example/ })).closest('.page-head') as HTMLElement
    expect(await within(head).findByText('v0.2.91')).toBeTruthy()
    fireEvent.click(await within(head).findByRole('button', { name: /Upgrade relay/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path.endsWith('/admin/upgrade'))?.body).toEqual({ confirm: true, version: '0.2.91' }))
  })

  it('relay page: no Upgrade relay for a member, or when the relay is current', async () => {
    relays(false, { path: '/relays/relay.example', relayLatest: '0.2.90', hubStable: '0.2.91' })
    let head = (await screen.findByRole('heading', { level: 1, name: /relay\.example/ })).closest('.page-head') as HTMLElement
    expect(await within(head).findByText('Your role: Member')).toBeTruthy()
    expect(within(head).queryByRole('button', { name: /Upgrade relay/ })).toBeNull()
    cleanup()
    const calls = relays(true, { path: '/relays/relay.example', relayLatest: '0.2.90', hubStable: '0.2.90' })
    head = (await screen.findByRole('heading', { level: 1, name: /relay\.example/ })).closest('.page-head') as HTMLElement
    expect(await within(head).findByText('Your role: Operator')).toBeTruthy()
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/updates/releases')).toBe(true))
    expect(within(head).queryByRole('button', { name: /Upgrade relay/ })).toBeNull()
  })

  it('relay Nodes tab: Upgrade on a row when only the hub knows the release', async () => {
    const node = summary({ version: '0.2.9', api_features: ['jobs', 'upgrade'], update: { latest: '0.2.9', channel: 'stable' } as never, ready: true })
    relays(true, { path: '/relays/relay.example/nodes', hubStable: '0.2.10', nodes: [node] })
    const row = (await screen.findByRole('cell', { name: 'wsl-box' })).closest('tr')!
    expect(await within(row).findByText('v0.2.10')).toBeTruthy()
    expect(await within(row).findByRole('button', { name: /Upgrade/ })).toBeTruthy()
  })
})

describe('relay Nodes tab: the relay host, this machine and another node', () => {
  // mac-mini runs the node and the relay in one process; the MacBook is this machine (via "self").
  const mini = summary({
    id: 'mini',
    ref: 'me@relay:t1:mini',
    name: 'mac-mini',
    os: 'darwin',
    version: '0.2.90',
    api_features: ['jobs', 'upgrade'],
    ready: true,
    update: { current: '0.2.90', latest: '0.2.91', channel: 'stable', method: 'self', relay_host: true } as UpdateStatus,
  })
  const mbp = summary({
    id: 'mbp',
    ref: 'me@relay:t1:mbp',
    name: 'macbook',
    os: 'darwin',
    via: 'self',
    local: true,
    version: '0.2.27',
    api_features: ['jobs', 'upgrade'],
    ready: true,
    update: { current: '0.2.27', latest: '0.2.91', channel: 'stable', method: 'self' } as UpdateStatus,
  })
  const LOCAL: Routes = {
    'GET /api/v1/updates': () => json(200, { current: '0.2.27', latest: '0.2.91', channel: 'stable', mode: 'ask', state: 'available', method: 'self' }),
    'POST /api/v1/updates/apply': () => json(200, { current: '0.2.27', latest: '0.2.91', channel: 'stable', mode: 'ask', state: 'downloading', method: 'self' }),
  }
  const rowOf = async (name: string) => (await screen.findByRole('cell', { name })).closest('tr') as HTMLElement

  it('this machine upgrades with Update now, and the relay host as the relay', async () => {
    const calls = relays(true, { path: '/relays/relay.example/nodes', nodes: [mini, mbp], routes: LOCAL })
    const mbpButton = (await within(await rowOf('macbook')).findByRole('button', { name: /Upgrade/ })) as HTMLButtonElement
    expect(mbpButton.disabled).toBe(false)
    fireEvent.click(mbpButton)
    let dialog = await screen.findByRole('dialog', { name: 'Upgrade macbook' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update now' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/updates/apply')).toBe(true))
    fireEvent.click(within(dialog).getAllByRole('button', { name: 'Close' }).at(-1)!)

    const miniButton = (await within(await rowOf('mac-mini')).findByRole('button', { name: /Upgrade/ })) as HTMLButtonElement
    expect(miniButton.disabled).toBe(false)
    fireEvent.click(miniButton)
    dialog = await screen.findByRole('dialog', { name: 'Upgrade mac-mini' })
    expect(dialog.textContent).toContain('also runs the relay')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST' && c.path === '/api/v1/profiles/me%40relay/relay/api/v1/admin/upgrade')?.body).toEqual({ confirm: true, version: '0.2.91' }),
    )
    expect(calls.some((c) => c.method === 'POST' && c.path.includes('/api/v1/nodes/'))).toBe(false)
  })
})

describe('relay upgrade when the relay cannot install by itself', () => {
  const UNIT = 'knoll-relay.service'
  const MANUAL: Partial<UpdateStatus> = {
    method: 'none',
    method_label: 'Manual',
    detail: 'Knoll cannot write to /usr/local/bin, and sudo needs a password here: run knoll update on this machine',
    command: 'knoll update',
    relay_host: true,
    machine: 'm1',
    unit: UNIT,
  }
  /** linux-box: the node on the relay machine, whose upgrade restarts the relay service. */
  const hostNode = (over: Partial<NodeSummary> = {}, update: Partial<UpdateStatus> = {}) =>
    summary({
      name: 'linux-box',
      version: '0.2.90',
      api_features: ['jobs', 'upgrade'],
      ready: true,
      update: { current: '0.2.90', latest: '0.2.91', method: 'system', restarts: [UNIT], restarts_relay: true, machine: 'm1', ...update } as UpdateStatus,
      ...over,
    })
  const row = () => screen.findByRole('row', { name: 'relay.example' })

  const ROOT_REFUSAL = {
    [`POST /api/v1/profiles/me%40relay/relay/api/v1/admin/upgrade`]: () =>
      json(409, { error: { code: 'conflict', detail: 'manual_update', message: 'Knoll cannot write to /usr/local/bin, and sudo asks for a password', root_setup: true, command: 'knoll update' } }),
  }

  it('without a node on its machine, the relay itself answers in the dialog: the reason, no command, nothing in the row', async () => {
    const calls = relays(true, { update: { ...MANUAL, machine: undefined, unit: undefined }, routes: ROOT_REFUSAL })
    const r = await row()
    fireEvent.click(await within(r).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade relay.example' })
    expect(dialog.textContent).toContain('The relay restarts. Every node and user loses the relay for a short time.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain('relay.example cannot upgrade now. Knoll cannot write to /usr/local/bin, and sudo asks for a password')
    expect(dialog.textContent).not.toContain('knoll update')
    expect(within(r).queryByTestId('upgrade-refusal')).toBeNull()
    expect(document.querySelector('.detail-row')).toBeNull()
    expect(calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/api/v1/profiles/me%40relay/relay/api/v1/admin/upgrade'])
  })

  it('upgrades through the one node on the same machine: the node confirm, then POST to the node', async () => {
    const node = hostNode()
    const calls = relays(true, {
      update: MANUAL,
      nodes: [node],
      routes: { [`POST ${API}/upgrade`]: () => json(202, { status: { current: '0.2.90', latest: '0.2.91' } }) },
    })
    const r = await row()
    await waitFor(() => expect(calls.some((c) => c.method === 'GET' && c.path === '/api/v1/nodes')).toBe(true))
    fireEvent.click(await within(r).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog')
    // The node list can load after the click.
    await waitFor(() => expect(dialog.textContent).toContain('The node linux-box runs on the same machine and upgrades Knoll there.'))
    expect(dialog.textContent).toContain('v0.2.90 → v0.2.91.')
    expect(dialog.textContent).toContain('The node restarts. Dens keep running.')
    expect(dialog.textContent).toContain('This also upgrades and restarts the relay on linux-box.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === `${API}/upgrade`)?.body).toEqual({ version: '0.2.91' }))
    expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/admin/upgrade'))).toBe(false)
  })

  it.each([
    { name: 'before the start, the dialog finds the node', started: false },
    { name: 'after the start, the dialog keeps its target', started: true },
  ])('the node list loads after the click: $name', async ({ started }) => {
    let answer = () => {}
    const listed = new Promise<void>((r) => (answer = r))
    const calls = relays(true, {
      update: MANUAL,
      routes: { ...ROOT_REFUSAL, 'GET /api/v1/nodes': () => listed.then(() => json(200, [hostNode()])), [`GET ${API}/jobs`]: () => json(200, []) },
    })
    fireEvent.click(await within(await row()).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('The relay restarts.')
    if (!started) {
      answer()
      await waitFor(() => expect(dialog.textContent).toContain('The node linux-box runs on the same machine'))
      return
    }
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    await within(dialog).findByTestId('upgrade-refusal')
    answer()
    await waitFor(() => expect(calls.some((c) => c.path === `${API}/jobs`)).toBe(true))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && c.path.endsWith('/admin/upgrade'))).toHaveLength(2))
    expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/upgrade`)).toBe(false)
  })

  it('the same node seen through two profiles is one match', async () => {
    const calls = relays(true, { update: MANUAL, nodes: [hostNode(), hostNode({ ref: 'other@relay:t9:n1', profile: 'other@relay' })] })
    fireEvent.click(await within(await row()).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog')
    // The node list of the second profile loads after the dialog opens: wait for the node text.
    await waitFor(() => expect(dialog.textContent).toContain('The node linux-box runs on the same machine'))
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it.each([
    ['no node on the machine', [hostNode({}, { machine: 'm2' })]],
    ['a node that does not restart the relay service', [hostNode({}, { restarts: ['other.service'] })]],
    ['an older node that does not name its machine', [hostNode({}, { machine: undefined })]],
    ['two nodes on the machine', [hostNode(), hostNode({ id: 'n2', ref: 'me@relay:t1:n2', name: 'second' })]],
    ['a node the user may not upgrade', [hostNode({ allowed: ['view'] })]],
  ])('the relay upgrades itself, and refuses in the dialog: %s', async (_, nodes) => {
    const calls = relays(true, { update: MANUAL, nodes, routes: ROOT_REFUSAL })
    await waitFor(() => expect(calls.some((c) => c.method === 'GET' && c.path === '/api/v1/nodes')).toBe(true))
    fireEvent.click(await within(await row()).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).not.toContain('runs on the same machine')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    expect(await within(dialog).findByTestId('upgrade-refusal')).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST' && c.path === `${API}/upgrade`)).toBe(false)
  })

  it('an older relay that does not name its machine upgrades itself, with a matching node', async () => {
    relays(true, { update: { ...MANUAL, machine: undefined, unit: undefined }, nodes: [hostNode()] })
    fireEvent.click(await within(await row()).findByRole('button', { name: 'Upgrade relay' }))
    expect((await screen.findByRole('dialog')).textContent).toContain('The relay restarts.')
  })

  it('relay Settings tab: the same button and dialog', async () => {
    relays(true, { path: '/relays/relay.example/settings', update: MANUAL, nodes: [hostNode({}, { machine: 'm2' })], routes: ROOT_REFUSAL })
    const card = await screen.findByRole('region', { name: 'Relay version' })
    fireEvent.click(await within(card).findByRole('button', { name: /Upgrade relay/ }))
    let dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    expect((await within(dialog).findByTestId('upgrade-refusal')).textContent).toContain('sudo asks for a password')
    expect(within(card).queryByTestId('upgrade-refusal')).toBeNull()
    cleanup()
    relays(true, { path: '/relays/relay.example/settings', update: MANUAL, nodes: [hostNode()] })
    const card2 = await screen.findByRole('region', { name: 'Relay version' })
    fireEvent.click(await within(card2).findByRole('button', { name: /Upgrade relay/ }))
    dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(dialog.textContent).toContain('This also upgrades and restarts the relay on linux-box.'))
  })
})

describe('one upgrade button and dialog', () => {
  const brew = { latest: '0.2.4', method: 'homebrew', detail: 'Installed with Homebrew', command: 'brew upgrade --cask mburakdonmez/knoll/knoll' }
  const node = summary({ version: '0.2.3', api_features: ['jobs', 'upgrade', 'upgrade_cask'], ready: true, engines: [nodeEngine()], update: brew as never })
  const noCommand = () => {
    expect(document.body.textContent).not.toContain('Copy update command')
    expect(screen.queryByRole('button', { name: /Copy (update )?command/ })).toBeNull()
    expect(screen.queryByLabelText('Update command')).toBeNull()
    expect(document.body.textContent).not.toMatch(/brew upgrade|knoll update/)
  }

  it('the node page uses UpgradeButton, with no command to copy', async () => {
    app('/nodes/' + encodeURIComponent(REF), node, { [`GET ${API}/jobs`]: () => json(200, []) })
    const head = (await screen.findByRole('heading', { level: 1, name: /wsl-box/ })).closest('.page-head') as HTMLElement
    expect((await within(head).findByTestId('upgrade-button')).dataset.state).toBe('ready')
    noCommand()
  })

  it('the Nodes table uses UpgradeButton, with no command to copy and nothing but buttons in the actions cell', async () => {
    app('/nodes', node, { [`GET ${API}/jobs`]: () => json(200, []) })
    const row = await screen.findByRole('row', { name: 'wsl-box' })
    const cell = row.querySelector('td.c-act') as HTMLElement
    expect(within(cell).getByTestId('upgrade-button')).toBeTruthy()
    expect(cell.querySelector('.callout, form, [data-testid="upgrade-refusal"]')).toBeNull()
    noCommand()
  })

  it('the Relays table uses UpgradeButton, with no command to copy and no row under the relay', async () => {
    relays(true, { update: { method: 'none', detail: 'Knoll cannot write to /usr/local/bin', command: 'knoll update' } })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    const cell = row.querySelector('td.c-act') as HTMLElement
    expect(await within(cell).findByTestId('upgrade-button')).toBeTruthy()
    expect(cell.querySelector('.callout, form, [data-testid="upgrade-refusal"]')).toBeNull()
    expect(row.nextElementSibling).toBeNull()
    noCommand()
  })

  it('Settings, Updates uses UpgradeButton for this app and for the nodes, with no command to copy', async () => {
    app('/settings', node, {
      'GET /api/v1/updates': () => json(200, { current: '0.2.3', channel: 'stable', mode: 'ask', state: 'available', ...brew }),
      [`GET ${API}/jobs`]: () => json(200, []),
    })
    const card = await screen.findByRole('region', { name: 'Updates' })
    const app_ = await within(card).findByTestId('update-offer')
    expect(within(app_).getByTestId('upgrade-button').textContent).toContain('Update now')
    const fleet = await within(card).findByRole('group', { name: 'Relay and nodes' })
    expect(await within(fleet).findByTestId('upgrade-button')).toBeTruthy()
    noCommand()
  })

  it('a relay without a GitHub token: the dialog says to set one on the relay host, then Try again runs the same upgrade', async () => {
    const P = '/api/v1/profiles/me%40relay/relay/api/v1'
    let upgrades = 0
    const calls = relays(true, {
      relayLatest: '0.2.90',
      hubStable: '0.2.91',
      features: ['upgrade', 'update_token'],
      update: { state: 'error', latest: undefined, auth_required: true, method: 'self', error: 'the release source needs a GitHub token (HTTP 404): GitHub limits requests without a token, or the source is private' },
      routes: {
        [`POST ${P}/admin/upgrade`]: () =>
          ++upgrades === 1
            ? json(409, { error: { code: 'conflict', detail: 'manual_update', needs_token: true, message: 'Knoll cannot read the releases without a GitHub token (GitHub limits requests without a token, or the release source is private), and this Knoll has no token' } })
            : json(202, { status: { current: '0.2.90', latest: '0.2.91' }, job: { id: 'r1' } }),
      },
    })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    fireEvent.click(await within(row).findByRole('button', { name: 'Upgrade relay' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade relay.example' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade relay' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain('relay.example cannot upgrade now. Knoll cannot read the releases without a GitHub token')
    expect(within(refusal).getByTestId('token-hint').textContent).toBe(
      'Set a GitHub token on the relay host (Settings → Updates on that machine, or KNOLL_RELEASE_TOKEN), then select Try again.',
    )
    expect(within(refusal).queryByRole('button')).toBeNull()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(upgrades).toBe(2))
    expect(calls.filter((c) => c.method !== 'GET').map((c) => c.path)).toEqual([`${P}/admin/upgrade`, `${P}/admin/upgrade`])
    expect(await within(dialog).findByTestId('upgrade-progress')).toBeTruthy()
  })

  it('a relay on a Knoll that cannot take the release files from here: Upgrade stays off with the reason in its tooltip', async () => {
    const calls = relays(true, {
      relayLatest: '0.2.90',
      hubStable: '0.2.91',
      update: { state: 'error', latest: undefined, auth_required: true, method: 'self' },
    })
    const row = await screen.findByRole('row', { name: 'relay.example' })
    const button = (await within(row).findByRole('button', { name: 'Upgrade relay' })) as HTMLButtonElement
    expect(button.disabled).toBe(true)
    expect(within(button.closest('.upgrade-blocked') as HTMLElement).getByRole('tooltip').textContent).toBe(
      'Knoll v0.2.90 on this relay cannot read the releases or take the release files from here. Upgrade it once on its machine.',
    )
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })
})
