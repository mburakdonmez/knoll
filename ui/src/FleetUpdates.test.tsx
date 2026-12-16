import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { LatestReleases, NodeInfo, NodeSummary, Settings, UpdateStatus } from './api/types'
import { compareRelease, fleetSummary, nodeUpdateState } from './lib/fleetUpdates'
import { job, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const upd = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  current: '0.2.3',
  channel: 'stable',
  mode: 'ask',
  state: 'idle',
  method: 'self',
  ...over,
})

/** linux-box: its check fails without a token, so it does not know v0.2.4. */
const NO_TOKEN = upd({ state: 'error', error: 'the release source needs a GitHub token (HTTP 404): GitHub limits requests without a token, or the source is private', auth_required: true })

const node = (id: string, over: Partial<NodeSummary> = {}): NodeSummary => ({
  id,
  ref: `me@relay:t1:${id}`,
  profile: 'me@relay',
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
  images: [],
  allowed: ['view', 'create', 'manage', 'upgrade'],
  version: '0.2.3',
  api_features: ['fs', 'images', 'jobs', 'ports', 'prepare', 'record', 'secrets', 'upgrade', 'upgrade_files'],
  ...over,
})

const api = (n: NodeSummary) => `/api/v1/nodes/${encodeURIComponent(n.ref!)}/api/v1`

function app(path: string, nodes: NodeSummary[], releases: LatestReleases | null, extra: Routes = {}) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  localStorage.removeItem('knoll.jobs.open')
  window.history.replaceState(null, '', path)
  const s: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true }
  const routes: Routes = {
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.4' }),
    'GET /api/v1/settings': () => json(200, s),
    'GET /api/v1/nodes': () => json(200, nodes),
    'GET /api/v1/updates': () => json(200, upd({ current: '0.2.4', latest: '0.2.4' })),
    ...(releases ? { 'GET /api/v1/updates/releases': () => json(200, releases) } : {}),
  }
  for (const n of nodes) routes[`GET ${api(n)}/jobs`] = () => json(200, [])
  const calls = mockFetch({ ...routes, ...extra })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('fleet update state', () => {
  const hub: LatestReleases = { stable: '0.2.4', beta: '0.3.0-beta.2' }

  it('a node that cannot check is unknown, or available or current from the hub', () => {
    expect(nodeUpdateState(node('a', { update: NO_TOKEN }), hub)).toEqual({
      kind: 'available',
      next: '0.2.4',
      hint: 'This node cannot check for updates: it needs a GitHub token.',
    })
    expect(nodeUpdateState(node('a', { update: NO_TOKEN }), null).kind).toBe('unknown')
    expect(nodeUpdateState(node('a', { version: '0.2.4', update: NO_TOKEN }), hub)).toEqual({
      kind: 'current',
      hint: 'Checked by this machine; the node cannot check by itself (no GitHub token).',
    })
    expect(nodeUpdateState(node('a', { version: '0.2.4', update: upd({ current: '0.2.4', mode: 'off' }) }), hub)).toEqual({
      kind: 'current',
      hint: 'Checked by this machine. Update checks are off on this node.',
    })
    expect(nodeUpdateState(node('a', { update: upd() }), null)).toEqual({ kind: 'unknown', hint: 'This node has not checked for updates yet.' })
    expect(nodeUpdateState(node('a', { update: upd({ mode: 'off' }) }), null).hint).toBe('Update checks are off on this node.')
    expect(nodeUpdateState(node('a', { update: upd({ state: 'error', error: 'timeout' }) }), null).hint).toBe('This node cannot check for updates.')
    expect(nodeUpdateState(node('a'), hub)).toEqual({ kind: 'unknown', hint: 'This node does not report its updates.' })
    expect(nodeUpdateState(node('a', { version: 'dev', update: upd({ current: 'dev', state: 'unsupported' }) }), hub).kind).toBe('unknown')
  })

  it('a node that checks is current or available; the newer of its own and the hub version wins', () => {
    expect(nodeUpdateState(node('a', { update: upd({ latest: '0.2.3' }) }), null)).toEqual({ kind: 'current' })
    expect(nodeUpdateState(node('a', { update: upd({ latest: '0.2.4', state: 'available' }) }), null)).toEqual({ kind: 'available', next: '0.2.4' })
    expect(nodeUpdateState(node('a', { update: upd({ latest: '0.2.3' }) }), hub)).toEqual({ kind: 'available', next: '0.2.4' })
    expect(nodeUpdateState(node('a', { update: upd({ latest: '0.2.5' }) }), hub).next).toBe('0.2.5')
  })

  it('uses the hub version of the node channel', () => {
    const beta = upd({ channel: 'beta', state: 'error', auth_required: true })
    expect(nodeUpdateState(node('a', { version: '0.3.0-beta.1', update: beta }), hub).next).toBe('0.3.0-beta.2')
    expect(nodeUpdateState(node('a', { version: '0.3.0-beta.2', update: beta }), hub).kind).toBe('current')
    expect(nodeUpdateState(node('a', { version: '0.3.0-beta.1', update: beta }), { stable: '0.2.4' }).kind).toBe('unknown')
  })

  it('compares pre-releases like semver', () => {
    expect(compareRelease('0.3.0', '0.3.0-beta.2')).toBe(1)
    expect(compareRelease('0.3.0-beta.2', '0.3.0-beta.10')).toBe(-1)
    expect(compareRelease('v0.2.4', '0.2.4')).toBe(0)
    expect(compareRelease('0.10.0', '0.9.9')).toBe(1)
  })

  it('the summary says "all" only when every online node is known and current', () => {
    expect(fleetSummary([{ kind: 'current' }, { kind: 'current' }])).toBe('All online nodes run the newest Knoll of their channel.')
    expect(fleetSummary([{ kind: 'current' }, { kind: 'unknown' }])).toBe('1 up to date · 1 unknown')
    expect(fleetSummary([{ kind: 'available' }, { kind: 'available' }, { kind: 'unknown' }])).toBe('2 updates available · 1 unknown')
    expect(fleetSummary([{ kind: 'current' }, { kind: 'available' }])).toBe('1 up to date · 1 update available')
    expect(fleetSummary([])).toBe('No other node is online.')
  })
})

describe('Settings → Updates → Relay and nodes', () => {
  const wsl = node('linux-box', { update: NO_TOKEN })
  const gpu = node('gpu-box', { version: '0.2.4', update: upd({ current: '0.2.4', latest: '0.2.4' }) })
  const pi = node('pi', { version: '0.2.4', update: upd({ current: '0.2.4', mode: 'off' }) })

  async function fleet() {
    const card = await screen.findByRole('region', { name: 'Updates' })
    return within(card).findByRole('group', { name: 'Relay and nodes' })
  }

  it('shows the update that the hub knows for a node without a token, with the hint and Upgrade', async () => {
    app('/settings', [wsl, gpu, pi], { stable: '0.2.4' })
    const group = await fleet()
    await waitFor(() => expect(within(group).getByTestId('fleet-summary').textContent).toBe('2 up to date · 1 update available'))
    const row = within(group).getByText('linux-box').closest('li') as HTMLElement
    expect(row.dataset.state).toBe('available')
    expect(within(row).getByText('v0.2.4')).toBeTruthy()
    expect(within(row).getByText('This node cannot check for updates: it needs a GitHub token.')).toBeTruthy()
    expect(within(row).getByRole('button', { name: /Upgrade/ })).toBeTruthy()
    const checked = within(group).getByText('pi').closest('li') as HTMLElement
    expect(checked.dataset.state).toBe('current')
    expect(within(checked).getByText('Up to date')).toBeTruthy()
    expect(within(checked).getByText('Checked by this machine. Update checks are off on this node.')).toBeTruthy()
    expect(within(checked).queryByRole('button', { name: /Upgrade/ })).toBeNull()
    expect(within(group).queryByText('gpu-box')).toBeNull()
    expect(within(group).queryByText(/All online nodes/)).toBeNull()
  })

  it('a node without a token that runs the version that the hub knows is up to date, with a hint', async () => {
    const current = node('linux-box', { version: '0.2.5', update: upd({ ...NO_TOKEN, current: '0.2.5' }) })
    const box = node('gpu-box', { version: '0.2.5', update: upd({ current: '0.2.5', latest: '0.2.5' }) })
    app('/settings', [current, box], { stable: '0.2.5', beta: '0.2.5' })
    const group = await fleet()
    await waitFor(() => expect(within(group).getByTestId('fleet-summary').textContent).toBe('All online nodes run the newest Knoll of their channel.'))
    const row = within(group).getByText('linux-box').closest('li') as HTMLElement
    expect(row.dataset.state).toBe('current')
    expect(within(row).getByText('Checked by this machine; the node cannot check by itself (no GitHub token).')).toBeTruthy()
    expect(within(row).queryByText('Unknown')).toBeNull()
  })

  it('without the hub releases a node that cannot check is unknown, not up to date', async () => {
    app('/settings', [wsl, gpu], null)
    const group = await fleet()
    await waitFor(() => expect(within(group).getByTestId('fleet-summary').textContent).toBe('1 up to date · 1 unknown'))
    const row = within(group).getByText('linux-box').closest('li') as HTMLElement
    expect(row.dataset.state).toBe('unknown')
    expect(within(row).getByText('This node cannot check for updates: it needs a GitHub token.').getAttribute('title')).toContain('HTTP 404')
  })

  it('says all up to date only when every node is known and current', async () => {
    app('/settings', [gpu], { stable: '0.2.4' })
    const group = await fleet()
    await waitFor(() => expect(within(group).getByTestId('fleet-summary').textContent).toBe('All online nodes run the newest Knoll of their channel.'))
    expect(within(group).queryByRole('list')).toBeNull()
  })

  it('Upgrade names the version that the hub knows', async () => {
    const calls = app('/settings', [wsl], { stable: '0.2.4' }, {
      [`POST ${api(wsl)}/upgrade`]: () => json(202, { status: upd(), hub_files: ['SHA256SUMS'] }),
    })
    const group = await fleet()
    fireEvent.click(await within(group).findByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('v0.2.3 → v0.2.4')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${api(wsl)}/upgrade`)).toBe(true))
  })

  it('the progress names the version that the node installs: it checks for the newest release first', async () => {
    const u = job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.5', target: '0.2.5', engine: undefined })
    let started = false
    app('/settings', [wsl], { stable: '0.2.4' }, {
      [`POST ${api(wsl)}/upgrade`]: () => {
        started = true
        return json(202, { status: upd({ latest: '0.2.5', state: 'downloading' }), job: u })
      },
      [`GET ${api(wsl)}/jobs`]: () => json(200, started ? [u] : []),
    })
    const group = await fleet()
    fireEvent.click(await within(group).findByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('v0.2.3 → v0.2.4')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    const progress = await within(dialog).findByTestId('upgrade-progress')
    await waitFor(() => expect(progress.textContent).toContain('Upgrading linux-box to v0.2.5'))
  })

  it('the confirm has no token box: a token is a remedy of a refusal only', async () => {
    app('/settings', [wsl], { stable: '0.2.4' })
    const group = await fleet()
    fireEvent.click(await within(group).findByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).queryByRole('checkbox')).toBeNull()
    expect(within(dialog).queryByText(/GitHub token/)).toBeNull()
  })
})

describe('Relay and nodes → a Mac with the Homebrew app (cask)', () => {
  const cask = (over: Partial<UpdateStatus> = {}) =>
    upd({ current: '0.2.24', latest: '0.2.25', state: 'available', method: 'homebrew', detail: 'Installed with Homebrew', command: 'brew upgrade --cask mburakdonmez/knoll/knoll', ...over })
  const features = [...node('x').api_features!, 'upgrade_cask']
  const mac = (over: Partial<NodeSummary> = {}) =>
    node('mac-mini', { os: 'darwin', arch: 'arm64', version: '0.2.24', api_features: features, update: cask(), ...over })

  async function row(name: string) {
    const card = await screen.findByRole('region', { name: 'Updates' })
    const group = await within(card).findByRole('group', { name: 'Relay and nodes' })
    return (await within(group).findByText(name)).closest('li') as HTMLElement
  }

  it('upgrades from here when the node reports upgrade_cask; the confirm says that the app quits', async () => {
    const m = mac()
    const calls = app('/settings', [m], { stable: '0.2.25' }, {
      [`POST ${api(m)}/upgrade`]: () => json(202, { status: cask({ state: 'downloading' }) }),
    })
    const r = await row('mac-mini')
    expect(within(r).queryByTestId('upgrade-refusal')).toBeNull()
    fireEvent.click(within(r).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('v0.2.24 → v0.2.25')
    expect(dialog.textContent).toContain('The Knoll app on mac-mini quits, Homebrew upgrades it, and the app starts again.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${api(m)}/upgrade`)).toBe(true))
  })

  it('an older Knoll: Upgrade stays off with the reason in its tooltip, no note, no command, nothing sent', async () => {
    const old = mac({ version: '0.2.23', api_features: node('x').api_features, update: cask({ current: '0.2.23' }) })
    const calls = app('/settings', [old], { stable: '0.2.25' })
    const r = await row('mac-mini')
    const button = within(r).getByRole('button', { name: /Upgrade/ }) as HTMLButtonElement
    expect(button.disabled).toBe(true)
    expect(within(r).getByRole('tooltip').textContent).toBe('Knoll v0.2.23 on this Mac cannot upgrade from here. Upgrade it once in its own app.')
    expect(within(r).queryByTestId('upgrade-refusal')).toBeNull()
    expect(r.textContent).not.toContain('brew upgrade')
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('a node without a GitHub token: the dialog says where to set one, with no form; Try again upgrades', async () => {
    const m = mac({ update: cask() })
    let upgrades = 0
    const message = 'The Homebrew tap mburakdonmez/knoll downloads Knoll only with a GitHub token, and this Knoll has no GitHub token'
    const calls = app('/settings', [m], { stable: '0.2.25' }, {
      [`POST ${api(m)}/upgrade`]: () =>
        ++upgrades === 1
          ? json(409, { error: { code: 'conflict', detail: 'manual_update', needs_token: true, message, command: 'brew upgrade --cask mburakdonmez/knoll/knoll' } })
          : json(202, { status: cask({ state: 'downloading' }), job: job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.25', target: '0.2.25', engine: undefined }) }),
    })
    const r = await row('mac-mini')
    fireEvent.click(within(r).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain(`mac-mini cannot upgrade now. ${message}`)
    expect(within(refusal).getByTestId('token-hint').textContent).toBe('Set a GitHub token in Settings → Updates on mac-mini, then select Try again.')
    expect(within(dialog).queryByLabelText('GitHub token')).toBeNull()
    expect(within(refusal).queryByRole('button')).toBeNull()
    expect(dialog.textContent).not.toContain('brew upgrade')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(upgrades).toBe(2))
    expect(calls.filter((c) => c.method !== 'GET').map((c) => `${c.method} ${c.path}`)).toEqual([`POST ${api(m)}/upgrade`, `POST ${api(m)}/upgrade`])
    expect(await within(dialog).findByTestId('upgrade-progress')).toBeTruthy()
  })

  it('a refusal without needs_token offers no token, only Try again', async () => {
    const m = mac()
    app('/settings', [m], { stable: '0.2.25' }, {
      [`POST ${api(m)}/upgrade`]: () =>
        json(409, {
          error: {
            code: 'conflict',
            detail: 'manual_update',
            message: 'Nobody is logged in to the desktop of that Mac as the user of Knoll, so the app cannot start again after the upgrade: log in there, then try again',
            command: 'brew upgrade --cask mburakdonmez/knoll/knoll',
          },
        }),
    })
    const r = await row('mac-mini')
    fireEvent.click(within(r).getByRole('button', { name: /Upgrade/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade' }))
    const refusal = await within(dialog).findByTestId('upgrade-refusal')
    expect(refusal.textContent).toContain('Nobody is logged in to the desktop of that Mac')
    expect(within(dialog).queryByTestId('token-hint')).toBeNull()
    expect(within(dialog).getByRole('button', { name: 'Try again' })).toBeTruthy()
    expect(dialog.textContent).not.toContain('brew upgrade')
  })
})

describe('node page → Settings', () => {
  const wsl = node('linux-box', { update: NO_TOKEN })
  const info = (n: NodeSummary, update: UpdateStatus): NodeInfo => ({
    id: n.id,
    name: n.name,
    os: n.os,
    arch: n.arch,
    version: n.version ?? '',
    backend: 'docker',
    dens: n.dens,
    default_engine: n.default_engine,
    engines: n.engines,
    ready: n.ready,
    images: n.images,
    api_features: n.api_features,
    update,
  })

  it('the owner of a node without a GitHub token gets no token field: a token never goes to another machine', async () => {
    const calls = app(`/nodes/${encodeURIComponent(wsl.ref!)}/settings`, [wsl], null, {
      [`GET ${api(wsl)}/node`]: () => json(200, info(wsl, NO_TOKEN)),
      [`GET ${api(wsl)}/dens`]: () => json(200, []),
      [`GET ${api(wsl)}/links`]: () => json(200, { scope: 'full', other_teams: 0, links: [] }),
      [`GET ${api(wsl)}/record/folders`]: () => json(200, { default: '/r', allowed: [] }),
    })
    await screen.findByRole('region', { name: 'Node settings' })
    await waitFor(() => expect(calls.filter((c) => c.path === `${api(wsl)}/links`).length).toBeGreaterThan(0))
    expect(screen.queryByRole('region', { name: 'Update token' })).toBeNull()
    expect(screen.queryByLabelText('GitHub token')).toBeNull()
  })
})
