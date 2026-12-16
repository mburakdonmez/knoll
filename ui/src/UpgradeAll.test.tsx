import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Settings, UpgradeAll, UpgradeAllTarget } from './api/types'
import { json, mockFetch, type Routes } from './test/helpers'

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, update_mode: 'ask', update_channel: 'stable' }

const target = (id: string, kind: UpgradeAllTarget['kind'], name: string, state: UpgradeAllTarget['state'], over: Partial<UpgradeAllTarget> = {}): UpgradeAllTarget => ({
  id,
  kind,
  name,
  from: '0.2.30',
  to: '0.2.31',
  state,
  ...over,
})

function plan(states: Partial<Record<string, UpgradeAllTarget['state']>> = {}, over: Partial<Record<string, Partial<UpgradeAllTarget>>> = {}): UpgradeAll {
  const t = (id: string, kind: UpgradeAllTarget['kind'], name: string, extra: Partial<UpgradeAllTarget> = {}) =>
    target(id, kind, name, states[id] ?? 'pending', { ...extra, ...over[id] })
  return {
    targets: [
      t('node:web', 'node', 'web'),
      t('node:gpu', 'node', 'gpu-box'),
      target('node:off', 'node', 'raspberry', 'skipped', { to: undefined, reason: 'Offline.' }),
      t('relay:ops', 'relay', 'ops.example', { node: 'mac-mini', restarts_relay: true }),
      target('relay:lab', 'relay', 'lab.example', 'skipped', { to: undefined, reason: 'Needs the relay operator role.', restarts_relay: true }),
      t('local', 'local', 'macbook'),
    ],
  }
}

function settingsApp(routes: Routes) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', '/settings')
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.31', api_features: ['upgrade_all'] }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, []),
    'GET /api/v1/updates': () => json(200, { current: '0.2.30', latest: '0.2.31', channel: 'stable', mode: 'ask', state: 'available', method: 'self' }),
    'GET /api/v1/updates/all': () => json(404, { error: { code: 'not_found', message: 'no upgrade of all ran since Knoll started' } }),
    ...routes,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('Upgrade all', () => {
  it('confirms once with every target, shows a row per target while it runs, then the summary with Try again', async () => {
    let gets = 0
    const runs: UpgradeAll[] = [
      { ...plan({ 'node:web': 'running', 'node:gpu': 'running' }, { 'node:web': { progress: { step: 'Downloading', percent: 40 } } }), state: 'running' },
      {
        ...plan({ 'node:web': 'done', 'node:gpu': 'failed', 'relay:ops': 'done', local: 'done' }, { 'node:gpu': { reason: 'Rolled back: the new version did not start' } }),
        state: 'done',
      },
    ]
    const calls = settingsApp({
      'GET /api/v1/updates/all/plan': () => json(200, plan()),
      'POST /api/v1/updates/all': () => json(202, { ...plan(), state: 'running' }),
      'GET /api/v1/updates/all': () => (gets === 0 ? json(404, { error: { code: 'not_found', message: 'none' } }) : json(200, runs[Math.min(gets - 1, 1)])),
      'POST /api/v1/updates/all/retry': () => json(200, { ...runs[1], state: 'running', targets: runs[1].targets.map((t) => (t.id === 'node:gpu' ? { ...t, state: 'pending', reason: undefined } : t)) }),
    })
    fireEvent.click(await screen.findByRole('button', { name: /Upgrade all/ }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade all' })
    const nodes = await within(dialog).findByRole('region', { name: 'Nodes, three at a time' })
    expect(within(nodes).getByRole('listitem', { name: 'web' }).textContent).toContain('v0.2.30 → v0.2.31')
    expect(within(nodes).getByRole('listitem', { name: 'raspberry' }).textContent).toContain('Offline.')
    const relays = within(dialog).getByRole('region', { name: 'Relay hosts, one at a time' })
    expect(within(relays).getByRole('listitem', { name: 'ops.example' }).textContent).toContain('with node mac-mini')
    expect(within(relays).getByRole('listitem', { name: 'lab.example' }).textContent).toContain('Needs the relay operator role.')
    expect(within(dialog).getByRole('region', { name: 'This machine, last' })).toBeTruthy()
    expect(dialog.textContent).toContain('Each relay restart drops its nodes and users for a few seconds.')

    gets = 1
    fireEvent.click(within(dialog).getByRole('button', { name: 'Upgrade 4' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === '/api/v1/updates/all')?.body).toEqual({ confirm: true }))
    expect(await within(dialog).findByText('Downloading')).toBeTruthy()
    expect(within(dialog).getByRole('progressbar', { name: 'Upgrade of web' })).toBeTruthy()
    expect(within(dialog).getByRole('button', { name: 'Cancel the rest' })).toBeTruthy()

    gets = 2
    const summary = await within(dialog).findByTestId('upgrade-all-summary', {}, { timeout: 5000 })
    await waitFor(() => expect(summary.textContent).toBe('Done. Upgraded 3 · Failed 1 · Skipped 2'), { timeout: 5000 })
    const gpu = within(dialog).getByRole('listitem', { name: 'gpu-box' })
    expect(gpu.textContent).toContain('Rolled back: the new version did not start')
    expect(within(dialog).getAllByRole('button', { name: 'Try again' })).toHaveLength(1)
    fireEvent.click(within(gpu).getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST' && c.path === '/api/v1/updates/all/retry')?.body).toEqual({ id: 'node:gpu' }))
  })

  it('Cancel the rest cancels the targets that did not start', async () => {
    const running: UpgradeAll = { ...plan({ 'node:web': 'running', 'node:gpu': 'running' }), state: 'running' }
    const calls = settingsApp({
      'GET /api/v1/updates/all': () => json(200, running),
      'POST /api/v1/updates/all/cancel': () => json(200, { ...plan({ 'node:web': 'running', 'node:gpu': 'running', 'relay:ops': 'canceled', local: 'canceled' }), state: 'running' }),
    })
    fireEvent.click(await screen.findByRole('button', { name: /Upgrading all/ }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade all' })
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Cancel the rest' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/updates/all/cancel')).toBe(true))
    expect(calls.some((c) => c.path === '/api/v1/updates/all/plan')).toBe(false)
  })

  it('the last run opens on its summary, with Try again on the failed target', async () => {
    const ended: UpgradeAll = { ...plan({ 'node:web': 'done', 'node:gpu': 'failed', 'relay:ops': 'done', local: 'done' }, { 'node:gpu': { reason: 'Rolled back' } }), state: 'done' }
    const calls = settingsApp({ 'GET /api/v1/updates/all': () => json(200, ended) })
    fireEvent.click(await screen.findByRole('button', { name: /Last upgrade of all: Upgraded 3 · Failed 1 · Skipped 2/ }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade all' })
    expect(within(dialog).getByTestId('upgrade-all-dialog').dataset.step).toBe('summary')
    expect(within(within(dialog).getByRole('listitem', { name: 'gpu-box' })).getByRole('button', { name: 'Try again' })).toBeTruthy()
    expect(calls.some((c) => c.path === '/api/v1/updates/all/plan')).toBe(false)
  })

  it('a hub without the upgrade of all shows no button', async () => {
    settingsApp({ 'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.30', api_features: [] }) })
    await screen.findByRole('group', { name: 'Relay and nodes' })
    expect(screen.queryByRole('button', { name: /Upgrade all/ })).toBeNull()
  })
})
