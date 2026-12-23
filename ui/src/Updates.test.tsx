import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY, SESSION_TOKEN_KEY } from './api/token'
import type { NodeSummary, Settings, UpdateStatus } from './api/types'
import type * as SlotModule from './components/FleetVersionsSlot'
import { FleetUpdates } from './components/fleet/FleetUpdates'
import { job, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

// The slot holds FleetUpdates (tested in Fleet.test.tsx); here it marks where the card renders it.
vi.mock('./components/FleetVersionsSlot', () => ({ FleetVersionsSlot: () => <div data-testid="fleet-slot" /> }))

const SETTINGS: Settings = {
  node_name: 'studio',
  default_runtime: 'auto',
  onboarded: true,
  runner_enabled: true,
  update_mode: 'ask',
  update_channel: 'stable',
  update_token_set: false,
}

const status = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  current: '0.2.0',
  latest: '0.2.1',
  channel: 'stable',
  mode: 'ask',
  state: 'available',
  method: 'self',
  notes_md: '## New\n- **Bold** item with `code`\n- [Changelog](https://example.org/c)\n\n<script>alert(1)</script>',
  published_at: '2026-10-27T10:00:00Z',
  last_check_at: new Date().toISOString(),
  ...over,
})

function localApp(path: string, routes: Routes, settings: Settings = SETTINGS) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.0' }),
    'GET /api/v1/settings': () => json(200, settings),
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

const LOCAL_NODE: NodeSummary = {
  id: 'n1',
  ref: 'n1',
  name: 'studio',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  version: '0.2.2',
  api_features: ['jobs'],
}

async function card() {
  const heading = await screen.findByRole('heading', { name: 'Updates' })
  return heading.closest('section') as HTMLElement
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('updates card', () => {
  it('offers "Update now" with a confirm, and renders the notes without raw HTML', async () => {
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status()),
      'POST /api/v1/updates/apply': () => json(200, status({ state: 'downloading', progress: { step: '', percent: 1 } })),
    })
    const c = await card()
    expect(within(c).getByText('v0.2.0')).toBeTruthy()
    expect(within(c).getAllByText('v0.2.1').length).toBeGreaterThan(0)
    expect(within(c).getByText('Bold').tagName).toBe('STRONG')
    expect(within(c).getByText('code').tagName).toBe('CODE')
    expect(within(c).getByRole('link', { name: 'Changelog' }).getAttribute('href')).toBe('https://example.org/c')
    expect(c.querySelector('script')).toBeNull()
    expect(within(c).getByText('<script>alert(1)</script>')).toBeTruthy()

    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    // The same dialog as a node or a relay: the versions, what restarts, then the progress.
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(dialog.textContent).toContain('v0.2.0 → v0.2.1.')
    expect(within(dialog).getByText('Knoll restarts. Running dens keep running.')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update now' }))
    await waitFor(() => expect(calls.some((x) => x.method === 'POST' && x.path === '/api/v1/updates/apply')).toBe(true))
    expect(await within(c).findByTestId('update-progress')).toBeTruthy()
    expect(await within(dialog).findByTestId('upgrade-progress')).toBeTruthy()
  })

  // A build runs on this machine: the dialog names it before the click, a new hub refuses, and the reason shows.
  it('names the jobs that the restart cancels, and shows the refusal', async () => {
    const now = new Date().toISOString()
    const build = job({ started_at: now, created_at: now })
    const recording = job({ id: 'j2', kind: 'recording', title: 'Record dev' })
    const stuck = job({ id: 'j3', kind: 'den_clone', title: 'Clone dev to dev-copy', started_at: '2026-01-01T10:00:00Z' })
    const reason = 'The job "Build Desktop image" runs, and a restart of Knoll cancels it.'
    localApp('/settings', {
      'GET /api/v1/nodes': () => json(200, [LOCAL_NODE]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, [build, recording, stuck]),
      'GET /api/v1/updates': () => json(200, status()),
      'POST /api/v1/updates/apply': () => json(409, { error: { code: 'conflict', message: reason } }),
    })
    const c = await card()
    await screen.findByLabelText(/^Jobs.*3/)
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    const jobs = await within(dialog).findByTestId('upgrade-jobs')
    expect(jobs.textContent).toContain('The restart cancels “Build Desktop image”. Wait until the job ends, or cancel it in the Jobs panel. Knoll waits at most 6 hours.')
    expect(jobs.textContent).toContain('After that, the next try runs, and the restart cancels the job.')
    expect(jobs.textContent).toContain('Knoll does not wait for “Clone dev to dev-copy”: more than 6 hours passed')
    expect(jobs.textContent).not.toContain('Record dev')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update now' }))
    expect(await within(dialog).findByText(reason)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Show jobs' }))
    const panel = await screen.findByRole('complementary', { name: 'Jobs' })
    expect(within(panel).getByText('Build Desktop image')).toBeTruthy()
    expect(screen.queryByRole('dialog', { name: 'Upgrade Knoll' })).toBeNull()
    fireEvent.click(within(panel).getByRole('button', { name: 'Close jobs' }))
  })

  // A relay that hangs holds the node list. The open dialog finds the jobs when the list comes, and the button does not wait.
  it('names the jobs also when the node list loads after the click', async () => {
    const now = new Date().toISOString()
    let answer = () => {}
    const listed = new Promise<void>((r) => (answer = r))
    localApp('/settings', {
      'GET /api/v1/nodes': () => listed.then(() => json(200, [LOCAL_NODE])),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, [job({ started_at: now, created_at: now })]),
      'GET /api/v1/updates': () => json(200, status()),
    })
    fireEvent.click(await within(await card()).findByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(within(dialog).getByText('Knoll still reads the jobs that the restart cancels.')).toBeTruthy()
    expect((within(dialog).getByRole('button', { name: 'Update now' }) as HTMLButtonElement).disabled).toBe(false)
    answer()
    expect((await within(dialog).findByTestId('upgrade-jobs')).textContent).toContain('The restart cancels “Build Desktop image”.')
    expect(dialog.textContent).not.toContain('Knoll still reads')
  })

  // The update waited already: the dialog tells the rest of the wait, or that the restart now cancels the jobs.
  it.each([
    { left: 90, jobs: 2, text: 'The restart cancels “Build A” and “Build B”. Wait until the jobs end, or cancel them in the Jobs panel. Knoll waits at most 1 hour 30 minutes.' },
    { left: -1, jobs: 3, text: 'The restart cancels “Build A”, “Build B” and “Build C”. The first refusal was more than 6 hours ago, so Knoll does not wait.' },
  ])('tells how long the update still waits: $left minutes', async ({ left, jobs: n, text }) => {
    const now = new Date().toISOString()
    const builds = ['A', 'B', 'C'].slice(0, n).map((x) => job({ id: x, title: `Build ${x}`, started_at: now, created_at: now }))
    localApp('/settings', {
      'GET /api/v1/nodes': () => json(200, [LOCAL_NODE]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, builds),
      'GET /api/v1/updates': () => json(200, status({ waits_until: new Date(Date.now() + left * 60_000).toISOString() })),
    })
    const c = await card()
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect((await within(dialog).findByTestId('upgrade-jobs')).textContent).toContain(text)
  })

  // Knoll restarts some services by itself, so the method is not enough: only no_restart removes the warning.
  it.each([
    { no_restart: undefined, warns: true },
    { no_restart: true, warns: false },
  ])('warns about jobs for a service only when the update restarts it: no_restart $no_restart', async ({ no_restart, warns }) => {
    const now = new Date().toISOString()
    localApp('/settings', {
      'GET /api/v1/nodes': () => json(200, [LOCAL_NODE]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, [job({ started_at: now, created_at: now })]),
      'GET /api/v1/updates': () => json(200, status({ method: 'service', no_restart })),
    })
    const c = await card()
    await screen.findByLabelText(/^Jobs.*1/)
    fireEvent.click(within(c).getByRole('button', { name: 'Install' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(within(dialog).queryByTestId('upgrade-jobs') !== null).toBe(warns)
    if (!warns) expect(dialog.textContent).not.toMatch(/cancels|Build Desktop image/)
  })

  it('shows no jobs in the dialog when none blocks', async () => {
    localApp('/settings', {
      'GET /api/v1/nodes': () => json(200, [LOCAL_NODE]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, [job({ kind: 'recording', title: 'Record dev' }), job({ id: 'j2', state: 'done' })]),
      'GET /api/v1/updates': () => json(200, status()),
    })
    const c = await card()
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(within(dialog).queryByTestId('upgrade-jobs')).toBeNull()
  })

  // A job started during the download: the progress view and the card end with the reason, not with the result of an
  // older run, and the card still offers the update.
  it('shows why a downloaded update waits', async () => {
    const reason = 'The job "Build Desktop image" runs. The update is downloaded and ready to install'
    let st = status()
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, st),
      'POST /api/v1/updates/apply': () => {
        st = status({
          state: 'error',
          error: reason,
          waits_until: new Date(Date.now() + 3_600_000).toISOString(),
          run: { id: 'job_old', from: '0.2.2', to: status().latest!, state: 'failed', result: 'Update failed', progress: { step: '', percent: 1 }, started_at: '2026-01-01T10:00:00Z' },
        })
        return json(200, status({ state: 'downloading', progress: { step: '', percent: 1 } }))
      },
    })
    const c = await card()
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update now' }))
    await waitFor(() => expect(within(dialog).getByTestId('upgrade-progress').dataset.phase).toBe('failed'), { timeout: 4000 })
    expect(within(dialog).getByTestId('upgrade-progress').textContent).toContain(reason)
    expect(within(c).getByTestId('update-waits').textContent).toContain(reason)
    expect(within(c).getByRole('button', { name: 'Update now' })).toBeTruthy()

    // The job ends: the card loses the reason in a few seconds, and the open view keeps its end.
    st = status({ state: 'ready' })
    await waitFor(() => expect(within(c).queryByTestId('update-waits')).toBeNull(), { timeout: 8000 })
    expect(within(dialog).getByTestId('upgrade-progress').dataset.phase).toBe('failed')
    expect(within(dialog).getByTestId('upgrade-progress').textContent).toContain(reason)
  }, 15_000)

  // Knoll restarts this service itself, so its update waits for a job too. Then the card must still offer it.
  it.each([
    { name: 'that waits', over: { state: 'error', error: 'The job runs.', waits_until: new Date(Date.now() + 3_600_000).toISOString() }, button: true },
    { name: 'that is downloaded', over: { state: 'ready' }, button: true },
    { name: 'that is installed', over: { state: 'ready', installed: true }, button: false },
  ] as { name: string; over: Partial<UpdateStatus>; button: boolean }[])('offers the update of a service $name: $button', async ({ over, button }) => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ method: 'service', ...over })) })
    const offer = await within(await card()).findByTestId('update-offer')
    expect(within(offer).queryByRole('button', { name: 'Install' }) !== null).toBe(button)
  })

  it('updates Homebrew with the same button, and shows no command to copy', async () => {
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () =>
        json(
          200,
          status({
            method: 'homebrew',
            method_label: 'Homebrew',
            command: 'brew upgrade --cask mburakdonmez/knoll/knoll',
            detail: 'Installed with Homebrew',
          }),
        ),
      'POST /api/v1/updates/apply': () =>
        json(200, status({ method: 'homebrew', state: 'installing', progress: { step: 'Upgrading with Homebrew…' } })),
      'GET /healthz': () => new Response('ok'),
    })
    const c = await card()
    expect(within(c).getByTestId('update-method').textContent).toBe('Homebrew')
    expect(within(c).getByTestId('update-method').getAttribute('title')).toBe('Installed with Homebrew')
    expect(within(c).queryByText('Run it yourself')).toBeNull()
    expect(within(c).queryByLabelText('Update command')).toBeNull()
    expect(within(c).queryByRole('button', { name: /Copy/ })).toBeNull()
    expect(c.textContent).not.toContain('brew upgrade')

    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(within(dialog).getByText(/Homebrew upgrades Knoll/)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update now' }))
    await waitFor(() => expect(calls.some((x) => x.method === 'POST' && x.path === '/api/v1/updates/apply')).toBe(true))
    const p = await within(c).findByTestId('update-installing')
    expect(p.textContent).toContain('Upgrading with Homebrew…')
    expect(within(p).getByRole('progressbar').className).toContain('indeterminate')
  })

  // The manager downloads and checks the update before the click ("ready"); Homebrew still installs it.
  it('keeps "Update now" for a Homebrew update that is already downloaded', async () => {
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () =>
        json(200, status({ method: 'homebrew', state: 'ready', command: 'brew upgrade --cask mburakdonmez/knoll/knoll' })),
      'POST /api/v1/updates/apply': () => json(200, status({ method: 'homebrew', state: 'installing' })),
      'GET /healthz': () => new Response('ok'),
    })
    const c = await card()
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    fireEvent.click(within(await screen.findByRole('dialog', { name: 'Upgrade Knoll' })).getByRole('button', { name: 'Update now' }))
    await waitFor(() => expect(calls.some((x) => x.method === 'POST' && x.path === '/api/v1/updates/apply')).toBe(true))
  })

  it('updates a Debian package with the same button and offers no command to copy', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status({ method: 'deb', command: 'sudo dpkg -i /tmp/knoll_0.2.1_amd64.deb' })),
    })
    const c = await card()
    expect(within(c).getByTestId('update-method').textContent).toBe('Debian package')
    expect(within(c).queryByText('Run it yourself')).toBeNull()
    expect(c.textContent).not.toContain('sudo dpkg')
    fireEvent.click(within(c).getByRole('button', { name: 'Update now' }))
    const dialog = await screen.findByRole('dialog', { name: 'Upgrade Knoll' })
    expect(within(dialog).getByText(/installs the package/)).toBeTruthy()
  })

  it('names the method from method_label, else from method', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status({ method: 'none', release_url: 'https://example.org/r' })) })
    const c = await card()
    expect(within(c).getByTestId('update-method').textContent).toBe('Manual')
    expect(within(c).getByRole('link', { name: /Download/ })).toBeTruthy()
    expect(within(c).queryByRole('button', { name: 'Update now' })).toBeNull()
  })

  it('shows the restart detail and no button when a package install waits for a restart', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () =>
        json(200, status({ method: 'deb', state: 'ready', installed: true, detail: 'Restart knoll to use v0.2.1.', command: 'sudo dpkg -i x.deb' })),
    })
    const c = await card()
    expect(within(c).getByText('Restart knoll to use v0.2.1.')).toBeTruthy()
    expect(within(c).queryByRole('button', { name: /Update now|Restart to update/ })).toBeNull()
  })

  it('shows percent, speed and time left while downloading', async () => {
    localApp('/settings', {
      'GET /api/v1/updates': () =>
        json(
          200,
          status({
            state: 'downloading',
            progress: { step: 'Downloading', percent: 42.6, bytes_done: 20e6, bytes_total: 48e6, bytes_per_sec: 8.4e6, eta_sec: 12 },
          }),
        ),
    })
    const c = await card()
    const p = await within(c).findByTestId('update-progress')
    expect(p.textContent).toContain('42% · 8.4 MB/s · 0:12 left')
    expect(within(p).getByRole('progressbar').getAttribute('aria-valuenow')).toBe('43')
  })

  it('saves the mode with PUT settings', async () => {
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status()),
      'PUT /api/v1/settings': (init) => json(200, { ...SETTINGS, ...JSON.parse(String(init?.body)) }),
    })
    const c = await card()
    const modes = within(c).getByRole('radiogroup', { name: 'Update mode' })
    expect(within(modes).getByRole('radio', { name: 'Ask' }).getAttribute('aria-checked')).toBe('true')
    fireEvent.click(within(modes).getByRole('radio', { name: 'Auto' }))
    await waitFor(() => expect(calls.find((x) => x.method === 'PUT')?.body?.update_mode).toBe('auto'))
    await waitFor(() => expect(within(modes).getByRole('radio', { name: 'Auto' }).getAttribute('aria-checked')).toBe('true'))
  })

  it('shows the token field only when the source needs a token, and never shows the token', async () => {
    let saved: Settings = SETTINGS
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () =>
        json(200, status({ state: 'error', latest: undefined, error: 'GitHub answered 404', auth_required: true })),
      'GET /api/v1/settings': () => json(200, saved),
      'PUT /api/v1/settings': (init) => {
        const body = JSON.parse(String(init?.body)) as Settings
        saved = { ...saved, update_token_set: !!body.update_token }
        return json(200, saved)
      },
      'POST /api/v1/updates/check': () => json(200, status()),
    })
    const c = await card()
    expect(within(c).getByRole('alert').textContent).toContain('GitHub answered 404')
    const field = within(c).getByTestId('github-token')
    expect(within(field).getByTestId('github-token-state').textContent).toBe('not set')
    const input = within(field).getByLabelText('GitHub token') as HTMLInputElement
    expect(input.type).toBe('password')
    fireEvent.change(input, { target: { value: 'ghp_secret' } })
    fireEvent.click(within(field).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.find((x) => x.method === 'PUT')?.body?.update_token).toBe('ghp_secret'))
    await waitFor(() => expect(within(c).getByTestId('github-token-state').textContent).toBe('set'))
    expect(input.value).toBe('')
    expect(document.body.textContent).not.toContain('ghp_secret')
    await waitFor(() => expect(calls.some((x) => x.path === '/api/v1/updates/check')).toBe(true))
  })

  it('shows the token field when a token is set, and hides it otherwise', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status()) }, { ...SETTINGS, update_token_set: true })
    const c = await card()
    expect(within(c).getByTestId('github-token-state').textContent).toBe('set')
    expect(within(c).getByRole('button', { name: 'Remove' })).toBeTruthy()
  })

  it('has no token field without auth_required and without a token', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status()) })
    const c = await card()
    expect(within(c).queryByTestId('github-token')).toBeNull()
  })

  it('keeps the image section when the server has no updates endpoint', async () => {
    const calls = localApp('/settings', {})
    expect(await screen.findByRole('heading', { name: 'This machine' })).toBeTruthy()
    await waitFor(() => expect(calls.some((x) => x.path === '/api/v1/updates')).toBe(true))
    const c = await card()
    expect(within(c).queryByTestId('update-app')).toBeNull()
    expect(within(c).getByRole('heading', { name: 'Images' })).toBeTruthy()
    expect(within(c).queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('link', { name: /Update available/ })).toBeNull()
  })

  it('shows the images of this node and updates the outdated ones', async () => {
    const local: NodeSummary = {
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
      images: [
        { kind: 'desktop', status: 'outdated' },
        { kind: 'shell', status: 'ready' },
      ],
    }
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status()),
      'GET /api/v1/nodes': () => json(200, [local]),
      'POST /api/v1/nodes/n1/api/v1/prepare': () => json(202, { jobs: [] }),
    })
    const c = await card()
    const images = await within(c).findByRole('list', { name: 'Den images' })
    expect(within(images).getByText('Desktop').parentElement?.textContent).toContain('Update available')
    expect(within(images).getByText('Shell').parentElement?.textContent).toContain('Ready')
    fireEvent.click(within(c).getByRole('button', { name: 'Update images' }))
    await waitFor(() =>
      expect(calls.find((x) => x.method === 'POST' && x.path === '/api/v1/nodes/n1/api/v1/prepare')?.body).toEqual({
        engine: { id: 'docker' },
        images: ['desktop'],
      }),
    )
  })

  it('renders the relay and nodes section after the images', async () => {
    localApp('/settings', { 'GET /api/v1/updates': () => json(200, status()) })
    const c = await card()
    const slot = within(c).getByTestId('fleet-slot')
    const images = within(c).getByTestId('update-images')
    expect(images.compareDocumentPosition(slot) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    const real = await vi.importActual<typeof SlotModule>('./components/FleetVersionsSlot')
    expect(real.FleetVersionsSlot()).toEqual(<FleetUpdates />)
  })

  it('saves Image updates and Image source below the app update mode', async () => {
    let saved: Settings = SETTINGS
    const calls = localApp('/settings', {
      'GET /api/v1/updates': () => json(200, status()),
      'GET /api/v1/settings': () => json(200, saved),
      'PUT /api/v1/settings': (init) => {
        saved = JSON.parse(String(init?.body)) as Settings
        return json(200, saved)
      },
    })
    const c = await card()
    const modes = within(c).getByRole('radiogroup', { name: 'Image updates' })
    expect(within(modes).getByRole('radio', { name: 'Ask' }).getAttribute('aria-checked')).toBe('true')
    const groups = within(c).getAllByRole('radiogroup').map((g) => g.getAttribute('aria-label'))
    expect(groups.indexOf('Update mode')).toBeLessThan(groups.indexOf('Image updates'))
    fireEvent.click(within(modes).getByRole('radio', { name: 'Off' }))
    await waitFor(() => expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body).toMatchObject({ image_update_mode: 'off' }))
    const sources = within(c).getByRole('radiogroup', { name: 'Image source' })
    expect(within(sources).getByRole('radio', { name: 'Download' }).getAttribute('aria-checked')).toBe('true')
    await waitFor(() => expect((within(sources).getByRole('radio', { name: 'Build locally' }) as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(within(sources).getByRole('radio', { name: 'Build locally' }))
    await waitFor(() =>
      expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body).toMatchObject({ image_update_mode: 'off', image_source: 'build' }),
    )
  })
})

describe('update badge', () => {
  const cases: [string, Partial<UpdateStatus>, boolean][] = [
    ['available in ask mode', {}, true],
    ['ready in ask mode', { state: 'ready' }, true],
    ['available in auto mode with method self', { mode: 'auto' }, false],
    ['available in auto mode with method homebrew', { mode: 'auto', method: 'homebrew' }, false],
    ['ready in auto mode with method deb', { mode: 'auto', method: 'deb', state: 'ready' }, false],
    ['available in auto mode with method service', { mode: 'auto', method: 'service' }, true],
    ['available in ask mode with method homebrew', { method: 'homebrew' }, true],
    ['waits for a job', { state: 'error', error: 'The job runs.', waits_until: '2026-10-27T12:00:00Z' }, true],
    ['failed', { state: 'error', error: 'No space.' }, false],
    ['idle', { state: 'idle', latest: '0.2.0' }, false],
    ['downloading', { state: 'downloading' }, false],
  ]
  it.each(cases)('%s', async (_name, over, shown) => {
    const calls = localApp('/nodes', { 'GET /api/v1/updates': () => json(200, status(over)) })
    await screen.findByRole('navigation', { name: 'Main' })
    await waitFor(() => expect(calls.some((x) => x.path === '/api/v1/updates')).toBe(true))
    if (shown) {
      const badge = await screen.findByRole('link', { name: /Update available: v0\.2\.1/ })
      expect(badge.getAttribute('href')).toBe('/settings#updates')
    } else {
      // Let the answer render before checking.
      await new Promise((r) => setTimeout(r, 20))
      expect(screen.queryByRole('link', { name: /Update available/ })).toBeNull()
    }
  })

  it('does not ask for updates in the relay context', async () => {
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'relay', version: '1', user: { id: 'u', email: 'a@b.c', email_verified: true } }),
      'GET /api/v1/relay/info': () => json(200, { name: 'r', version: '1', signup: 'open' }),
      'GET /api/v1/nodes': () => json(200, []),
    })
    localStorage.setItem(SESSION_TOKEN_KEY, 's')
    render(<App />)
    await screen.findByRole('navigation', { name: 'Main' })
    expect(calls.some((x) => x.path === '/api/v1/updates')).toBe(false)
  })
})
