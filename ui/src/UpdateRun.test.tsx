import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Job, ProgressStep, Settings, UpdateRun, UpdateStatus } from './api/types'
import { DISMISSED_RUNS_KEY, TOASTED_RUNS_KEY } from './lib/updates'
import { job, json, mockFetch, type Routes } from './test/helpers'

vi.mock('./components/FleetVersionsSlot', () => ({ FleetVersionsSlot: () => null }))

const SETTINGS: Settings = {
  node_name: 'studio',
  default_runtime: 'auto',
  onboarded: true,
  runner_enabled: true,
  update_mode: 'ask',
  update_channel: 'stable',
  update_token_set: false,
}

const step = (id: string, label: string, state: ProgressStep['state']): ProgressStep => ({ id, label, state, weight: 10 })

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()

const run = (over: Partial<UpdateRun> = {}): UpdateRun => ({
  id: 'u1',
  from: '0.2.90',
  to: '0.2.91',
  state: 'running',
  progress: {
    step: 'Download v0.2.91 42%',
    percent: 38,
    steps: [
      step('wait', 'Wait for Knoll to quit', 'done'),
      step('backup', 'Save a copy of v0.2.90', 'done'),
      step('brew_update', 'Update Homebrew', 'done'),
      step('download', 'Download v0.2.91', 'active'),
      step('install', 'Install v0.2.91 with Homebrew', 'pending'),
      step('verify', 'Check v0.2.91', 'pending'),
    ],
  },
  log: ['==> Fetching mburakdonmez/knoll/knoll', '==> Downloading https://github.com/mburakdonmez/knoll/releases/download/v0.2.91/Knoll.zip'],
  started_at: ago(1),
  ...over,
})

const succeeded = (over: Partial<UpdateRun> = {}) =>
  run({
    state: 'succeeded',
    result: 'Updated to v0.2.91',
    finished_at: ago(2),
    progress: { step: 'Updated to v0.2.91', percent: 100, steps: run().progress.steps!.map((s) => ({ ...s, state: 'done' })) },
    log: undefined,
    ...over,
  })

const rolledBack = (over: Partial<UpdateRun> = {}) =>
  run({
    id: 'u2',
    state: 'rolled_back',
    result: 'Update failed, back on v0.2.90: v0.2.91 did not answer within 2 min',
    error: 'v0.2.91 did not answer within 2 min\nGET http://127.0.0.1:7777/healthz: connection refused',
    command: 'brew upgrade --cask mburakdonmez/knoll/knoll',
    finished_at: ago(5),
    progress: {
      step: 'Update failed',
      percent: 100,
      steps: [
        step('install', 'Install v0.2.91 with Homebrew', 'done'),
        step('start', 'Start v0.2.91', 'failed'),
        step('restore', 'Restore v0.2.90', 'done'),
        step('start_old', 'Start v0.2.90', 'done'),
      ],
    },
    ...over,
  })

const status = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  current: '0.2.90',
  latest: '0.2.91',
  channel: 'stable',
  mode: 'ask',
  state: 'idle',
  method: 'homebrew',
  method_label: 'Homebrew',
  last_check_at: new Date().toISOString(),
  ...over,
})

function localApp(path: string, routes: Routes) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.90' }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

async function card() {
  const heading = await screen.findByRole('heading', { name: 'Updates' })
  return heading.closest('section') as HTMLElement
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('update run in the updates card', () => {
  it('shows the steps, the bar, the percent of the active step and the last log line while the updater runs', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'installing', progress: run().progress, run: run() })),
      'GET /healthz': () => new Response('ok'),
    })
    const c = await card()
    const panel = await within(c).findByTestId('update-run')
    expect(panel.textContent).toContain('Updating to v0.2.91')
    expect(within(panel).getByRole('progressbar', { name: 'Update' }).getAttribute('aria-valuenow')).toBe('38')
    const steps = within(panel).getAllByRole('listitem')
    expect(steps.map((li) => li.getAttribute('data-state'))).toEqual(['done', 'done', 'done', 'active', 'pending', 'pending'])
    const active = steps[3]
    expect(active.textContent).toContain('Download v0.2.91')
    expect(active.textContent).toContain('42%')
    expect(steps[4].textContent).not.toContain('%')
    expect(within(panel).getByTestId('update-log').textContent).toBe(
      '==> Downloading https://github.com/mburakdonmez/knoll/releases/download/v0.2.91/Knoll.zip',
    )
    expect(within(c).queryByTestId('update-result')).toBeNull()
    expect(within(c).queryByText(/Restarting/)).toBeNull()
  })

  it('shows the sizes, the speed and the time left of the download step', async () => {
    const base = run().progress
    const progress = {
      ...base,
      step: 'Download v0.2.91',
      bytes_done: 23_400_000,
      bytes_total: 52_200_000,
      bytes_per_sec: 6_100_000,
      eta_sec: 5,
      steps: base.steps!.map((s) => (s.id === 'download' ? { ...s, bytes_done: 23_400_000, bytes_total: 52_200_000 } : s)),
    }
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'installing', progress, run: run({ progress }) })),
      'GET /healthz': () => new Response('ok'),
    })
    const c = await card()
    const panel = await within(c).findByTestId('update-run')
    const active = within(panel).getAllByRole('listitem')[3]
    expect(active.textContent).toContain('Download v0.2.91')
    expect(active.textContent).toContain('23 of 52 MB · 6.1 MB/s · 0:05 left')
  })

  it('does not show the overall percent next to a download step that has all its bytes', async () => {
    const base = run().progress
    const progress = {
      ...base,
      step: 'Downloading knoll_0.2.91_linux_amd64.tar.gz',
      percent: 27,
      bytes_done: 12_000_000,
      bytes_total: 12_000_000,
      steps: base.steps!.map((s) => (s.id === 'download' ? { ...s, bytes_done: 12_000_000, bytes_total: 12_000_000 } : s)),
    }
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'installing', progress, run: run({ progress }) })),
      'GET /healthz': () => new Response('ok'),
    })
    const c = await card()
    const panel = await within(c).findByTestId('update-run')
    const active = within(panel).getAllByRole('listitem')[3]
    expect(active.textContent).toContain('Download v0.2.91')
    expect(active.querySelector('.step-numbers')).toBeNull()
  })

  it('keeps the steps and says that Knoll restarts while the API is down', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'installing', progress: run().progress, run: run() })),
      'GET /healthz': () => new Response('restarting', { status: 503 }),
    })
    const c = await card()
    expect(await within(c).findByText('Knoll restarts. The page reloads when Knoll is back.', {}, { timeout: 3000 })).toBeTruthy()
    expect(within(within(c).getByTestId('update-run')).getAllByRole('listitem')).toHaveLength(6)
  })

  it('shows a success result in the ok color without details or command', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ current: '0.2.91', run: succeeded() })) })
    const c = await card()
    const result = await within(c).findByTestId('update-result')
    expect(result.className).toContain('ok')
    expect(result.getAttribute('role')).toBe('status')
    expect(result.textContent).toContain('Updated to v0.2.91')
    expect(within(result).queryByText('Details')).toBeNull()
    expect(within(result).queryByLabelText('Update command')).toBeNull()
  })

  it('shows a rollback with the result, the details and what Homebrew lists, with no command to copy', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ state: 'available', run: rolledBack() })) })
    const c = await card()
    const result = await within(c).findByTestId('update-result')
    expect(result.className).toContain('failed')
    expect(result.getAttribute('role')).toBe('alert')
    expect(within(result).getByText('Update failed, back on v0.2.90: v0.2.91 did not answer within 2 min')).toBeTruthy()
    const details = within(result).getByText('Details').closest('details') as HTMLDetailsElement
    expect(details.open).toBe(false)
    expect(details.querySelector('pre')?.textContent).toContain('connection refused')
    // An older server sends no pkg_version: the text of that server stays.
    expect(within(result).getByText('Homebrew still lists v0.2.91. Update again when a newer version is out.')).toBeTruthy()
    expect(within(result).queryByLabelText('Update command')).toBeNull()
    expect(within(result).queryByRole('button', { name: /Copy/ })).toBeNull()
    expect(result.textContent).not.toContain('brew upgrade')
    // The offer of the next try stays under the result.
    expect(within(c).getByTestId('update-offer')).toBeTruthy()
  })

  it('says that Homebrew lists the new version when brew installed it before the rollback', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'available', run: rolledBack({ pkg_version: '0.2.91' }) })),
    })
    const result = await within(await card()).findByTestId('update-result')
    expect(
      within(result).getByText('Homebrew lists v0.2.91, but Knoll is back on v0.2.90. Update again when a newer version is out.'),
    ).toBeTruthy()
    expect(within(result).queryByLabelText('Update command')).toBeNull()
  })

  it('says to try again when brew failed before its install and Homebrew still lists the old version', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'available', run: rolledBack({ pkg_version: '0.2.90' }) })),
    })
    const result = await within(await card()).findByTestId('update-result')
    expect(within(result).getByText('Homebrew still lists v0.2.90. Update again to try once more.')).toBeTruthy()
    expect(within(result).queryByText(/When a newer version is out/)).toBeNull()
    expect(within(result).queryByLabelText('Update command')).toBeNull()
  })

  it('does not repeat a failed result as the update error', async () => {
    const r = rolledBack({ state: 'failed', result: 'Update failed, still on v0.2.90: brew exited with 1', command: undefined })
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ state: 'error', error: r.result, run: r })) })
    const c = await card()
    await within(c).findByTestId('update-result')
    expect(within(c).getAllByText('Update failed, still on v0.2.90: brew exited with 1')).toHaveLength(1)
  })

  it('hides the result after a dismiss, also after a reload', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ run: succeeded() })) })
    let c = await card()
    fireEvent.click(within(await within(c).findByTestId('update-result')).getByRole('button', { name: 'Dismiss' }))
    expect(within(c).queryByTestId('update-result')).toBeNull()
    expect(JSON.parse(localStorage.getItem(DISMISSED_RUNS_KEY) ?? '[]')).toEqual(['u1'])

    cleanup()
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ run: succeeded() })) })
    c = await card()
    await within(c).findByTestId('update-method')
    expect(within(c).queryByTestId('update-result')).toBeNull()
  })

  it('shows no result for a run that ended more than a day ago', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ run: succeeded({ finished_at: ago(25 * 60) }) })) })
    const c = await card()
    await within(c).findByTestId('update-method')
    expect(within(c).queryByTestId('update-result')).toBeNull()
    expect(screen.queryByTestId('toast')).toBeNull()
  })
})

describe('update run toast', () => {
  it('shows the result once per run id, also over a reload', async () => {
    localApp('/dens', { 'GET /api/v1/updates': () => json(200, status({ run: succeeded() })) })
    const toast = await screen.findByTestId('toast')
    expect(toast.textContent).toContain('Updated to v0.2.91')
    expect(toast.getAttribute('role')).toBe('status')
    // A passive effect stores the id: it can run after the toast is in the DOM.
    await waitFor(() => expect(JSON.parse(localStorage.getItem(TOASTED_RUNS_KEY) ?? '[]')).toEqual(['u1']))
    fireEvent.click(within(toast).getByRole('button', { name: 'Close' }))
    expect(screen.queryByTestId('toast')).toBeNull()

    // A reload sees the same run: no second toast.
    cleanup()
    localApp('/dens', { 'GET /api/v1/updates': () => json(200, status({ state: 'available', run: succeeded() })) })
    // The header badge shows the same status that the toast reads.
    await screen.findByRole('link', { name: /^Update available/ })
    expect(screen.queryByTestId('toast')).toBeNull()

    // A new run id gets its own toast, with a link to the details.
    cleanup()
    localApp('/dens', { 'GET /api/v1/updates': () => json(200, status({ run: rolledBack() })) })
    const failed = await screen.findByTestId('toast')
    expect(failed.getAttribute('role')).toBe('alert')
    expect(failed.textContent).toContain('Update failed, back on v0.2.90')
    expect(within(failed).getByRole('link', { name: 'Details' }).getAttribute('href')).toBe('/settings#updates')
    await waitFor(() => expect(JSON.parse(localStorage.getItem(TOASTED_RUNS_KEY) ?? '[]')).toEqual(['u1', 'u2']))
  })

  it('shows no toast while the run still runs', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ state: 'installing', run: run() })),
      'GET /healthz': () => new Response('ok'),
    })
    await screen.findByTestId('update-run')
    expect(screen.queryByTestId('toast')).toBeNull()
  })
})

describe('app_update job in the jobs panel', () => {
  const node = {
    id: 'n1',
    ref: 'n1',
    name: 'studio',
    os: 'darwin',
    arch: 'arm64',
    online: true,
    local: true,
    via: 'local',
    dens: { running: 0, total: 0 },
    engines: [],
    ready: true,
    images: [],
  }
  const jobsApp = (jobs: Job[]) => {
    localStorage.setItem('knoll.jobs.open', '1')
    localApp('/dens', {
      'GET /api/v1/nodes': () => json(200, [node]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, jobs),
      'GET /api/v1/updates': () => json(200, status()),
    })
  }

  it('shows the steps of a running update', async () => {
    jobsApp([job({ id: 'u1', kind: 'app_update', title: 'Update Knoll to 0.2.91', target: '0.2.91', engine: undefined, progress: run().progress, actions: [] })])
    const panel = await screen.findByRole('complementary', { name: 'Jobs' })
    const row = await within(panel).findByTestId('job-row')
    expect(row.textContent).toContain('Update Knoll to 0.2.91')
    expect(row.textContent).toContain('Download v0.2.91 42%')
    expect(row.querySelectorAll('[data-step]')).toHaveLength(6)
    expect(row.querySelector('[data-step="download"]')?.className).toContain('seg-active')
  })

  it('shows the error and the steps of an update that failed before the restart', async () => {
    const r = rolledBack()
    jobsApp([
      job({
        id: 'u2',
        kind: 'app_update',
        title: 'Update Knoll to 0.2.91',
        target: '0.2.91',
        engine: undefined,
        state: 'failed',
        error: r.result,
        progress: r.progress,
        actions: [],
        started_at: ago(8),
        finished_at: ago(5),
      }),
    ])
    const panel = await screen.findByRole('complementary', { name: 'Jobs' })
    const item = (await within(panel).findByTestId('job-row')).closest('li') as HTMLElement
    expect(within(item).getByText('Failed')).toBeTruthy()
    expect(within(item).getByText(r.result!)).toBeTruthy()
    expect(within(item).queryByRole('button', { name: 'Retry' })).toBeNull()
    const steps = within(within(item).getByRole('list', { name: 'Update steps' })).getAllByRole('listitem')
    expect(steps.map((li) => li.getAttribute('data-state'))).toEqual(['done', 'failed', 'done', 'done'])
  })
})
