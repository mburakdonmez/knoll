import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Engine, Job, NodeSummary, Settings } from './api/types'
import { imageStatus, job, json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const ME = { context: 'local', version: 'test' }
const API = '/api/v1/nodes/n1/api/v1'
const MB = 1_000_000

const settings = (over: Partial<Settings> = {}): Settings => ({
  node_name: 'studio',
  runner_enabled: true,
  default_runtime: 'auto',
  onboarded: false,
  ...over,
})

const node = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  name: 'studio',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 0, total: 0 },
  default_engine: '',
  engines: [],
  ready: false,
  images: [],
  ...over,
})

const engine = (over: Partial<Engine>): Engine => ({
  id: 'docker',
  name: 'Docker',
  description: 'Docker of this machine.',
  status: 'running',
  default: false,
  isolations: ['runc'],
  actions: ['set_default', 'refresh'],
  ...over,
})

const missingImages = [
  imageStatus({ kind: 'desktop', status: 'missing', size_bytes: undefined, build_secs: 252, actions: ['prepare'] }),
  imageStatus({ kind: 'shell', status: 'missing', size_bytes: undefined, download_bytes: 212 * MB, build_secs: 95, actions: ['prepare'] }),
]

/** Local app at /, not onboarded; `stage` starts the stepper at that step. */
function onboarding(routes: Routes, stage?: number, s: Settings = settings()) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  if (stage !== undefined) sessionStorage.setItem('knoll.onboarding.stage', String(stage))
  let current = s
  const puts: Settings[] = []
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, ME),
    'GET /api/v1/settings': () => json(200, current),
    'PUT /api/v1/settings': (init) => {
      current = JSON.parse(String(init?.body)) as Settings
      puts.push(current)
      return json(200, current)
    },
    'GET /api/v1/nodes': () => json(200, [node()]),
    'GET /api/v1/profiles': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/agents': () => json(200, { version: 'test', command: '/usr/local/bin/knoll', auto_update: true, skills: [], harnesses: [] }),
    [`GET ${API}/engines`]: () => json(200, []),
    [`GET ${API}/jobs`]: () => json(200, []),
    ...routes,
  })
  render(<App />)
  return { calls, puts }
}

const currentStep = () => screen.getByRole('list', { name: 'Setup steps' }).querySelector('[aria-current="step"]')?.textContent

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('onboarding stepper', () => {
  it('starts at Runtime with the runtime cards and Skip', async () => {
    onboarding({ [`GET ${API}/engines`]: () => json(200, [engine({}), engine({ id: 'builtin', name: 'Built-in (gVisor)', status: 'not_installed', actions: ['set_default', 'install'], recommended: true })]) })
    expect(await screen.findByRole('heading', { name: 'Welcome to Knoll' })).toBeTruthy()
    expect(currentStep()).toContain('Runtime')
    expect(await screen.findByRole('article', { name: 'Built-in (gVisor)' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Back' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Skip' })).toBeTruthy()
  })

  it('skips Runtime and Images to reach Relay, goes back, then finishes and sets onboarded', async () => {
    const { puts } = onboarding({})
    fireEvent.click(await screen.findByRole('button', { name: 'Skip' }))
    expect(currentStep()).toContain('Images')
    expect(await screen.findByText(/No runtime is the default yet/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Skip' }))
    expect(currentStep()).toContain('Relay')
    expect(screen.getByRole('region', { name: 'Relay accounts' })).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(currentStep()).toContain('Images')
    fireEvent.click(screen.getByRole('button', { name: 'Skip' }))
    expect(currentStep()).toContain('Relay')
    fireEvent.click(screen.getByRole('button', { name: 'Skip' }))
    expect(currentStep()).toContain('AI agents')
    expect(await screen.findByText('No AI agents found on this machine.')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Skip' }))
    expect(currentStep()).toContain('Done')
    const steps = screen.getByRole('list', { name: 'Setup steps' })
    expect(within(steps).getAllByText(/skipped/)).toHaveLength(4)
    expect(await screen.findByRole('heading', { name: 'You are ready' })).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'Open Knoll' }))
    await screen.findByRole('heading', { name: 'Dens' })
    expect(puts.at(-1)?.onboarded).toBe(true)
    expect(sessionStorage.getItem('knoll.onboarding.stage')).toBeNull()
  })

  it('starts at Relay without a runner and has no Back there', async () => {
    onboarding({ 'GET /api/v1/nodes': () => json(200, []) })
    expect(await screen.findByRole('region', { name: 'Relay accounts' })).toBeTruthy()
    expect(currentStep()).toContain('Relay')
    expect(screen.queryByRole('button', { name: 'Back' })).toBeNull()
  })

  it('keeps the step over a reload', async () => {
    onboarding({}, 2)
    expect(await screen.findByRole('region', { name: 'Relay accounts' })).toBeTruthy()
    expect(currentStep()).toContain('Relay')
  })

  it('Relay hosts a relay, then Done shows it', async () => {
    const { puts } = onboarding({}, 2)
    fireEvent.click(await screen.findByRole('switch', { name: /Host a relay here/ }))
    await waitFor(() => expect(puts.length).toBe(1))
    fireEvent.click(await screen.findByRole('button', { name: 'Continue' }))
    expect(currentStep()).toContain('AI agents')
    fireEvent.click(await screen.findByRole('button', { name: 'Skip' }))
    expect(await screen.findByText('Hosting a relay')).toBeTruthy()
  })

  it('Skip setup sets onboarded and opens the app', async () => {
    const { puts } = onboarding({})
    fireEvent.click(await screen.findByRole('button', { name: 'Skip setup' }))
    await screen.findByRole('heading', { name: 'Dens' })
    expect(puts[0]?.onboarded).toBe(true)
    expect(puts[0]?.node_name).toBe('studio')
  })

  it('opens the app directly when already onboarded', async () => {
    onboarding({}, undefined, settings({ onboarded: true }))
    expect(await screen.findByRole('heading', { name: 'Dens' })).toBeTruthy()
    expect(screen.queryByRole('heading', { name: 'Welcome to Knoll' })).toBeNull()
  })
})

describe('onboarding images and the source choice', () => {
  const routes = (images = missingImages, onPrepare?: (body: unknown) => Job[]): Routes => ({
    [`GET ${API}/engines`]: () => json(200, [engine({ default: true, actions: ['refresh'] })]),
    [`GET ${API}/images`]: () => json(200, images),
    [`POST ${API}/prepare`]: (init) => json(202, { jobs: onPrepare?.(JSON.parse(String(init?.body))) ?? [] }),
  })

  it('defaults to Download with the size, offers Build locally with the time, and queues the jobs', async () => {
    const queued = [
      job({ id: 'd1', kind: 'image_download', title: 'Download Desktop image', progress: { step: 'x', bytes_done: 100 * MB, bytes_total: 870 * MB, bytes_per_sec: 20 * MB, eta_sec: 39 } }),
      job({ id: 'l1', kind: 'image_load', title: 'Load Desktop image', state: 'queued' }),
    ]
    const { calls } = onboarding(routes(missingImages, () => queued), 1)
    const group = await screen.findByRole('radiogroup', { name: 'Image source' })
    const download = await within(group).findByRole('radio', { name: 'Download (1.1 GB)' })
    expect(download.getAttribute('aria-checked')).toBe('true')
    expect(within(group).getByRole('radio', { name: 'Build locally (~6 min)' }).getAttribute('aria-checked')).toBe('false')
    fireEvent.click(screen.getByRole('button', { name: 'Prepare' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ engine: { id: 'docker' }, images: ['desktop', 'shell'], source: 'release' }),
    )
    const list = await screen.findByTestId('prepare-jobs')
    // One image, its whole pipeline: Download runs, Load waits, then Ready.
    const pipe = within(list).getByTestId('pipeline-desktop')
    const steps = within(pipe).getAllByRole('listitem').slice(1)
    expect(steps.map((li) => [li.textContent?.replace(/:.*$/, ''), li.getAttribute('data-state')])).toEqual([
      ['1Download', 'active'],
      ['2Load', 'waiting'],
      ['3Ready', 'waiting'],
    ])
    expect(steps[0].getAttribute('aria-current')).toBe('step')
    expect(within(pipe).getByTestId('engine-progress-numbers').textContent).toBe('100 of 870 MB · 20 MB/s · 0:39 left')
    expect(screen.getByRole('button', { name: 'Continue' })).toBeTruthy()
  })

  it('shows why the release is not available and builds only after the user selects Build locally', async () => {
    const noRelease = missingImages.map((i) => ({
      ...i,
      download_bytes: undefined,
      available_sources: ['build' as const],
      release_detail: 'No GitHub token for the release.',
    }))
    const { calls } = onboarding(routes(noRelease, () => []), 1)
    expect(await screen.findByText(/No GitHub token for the release\./)).toBeTruthy()
    const group = screen.getByRole('radiogroup', { name: 'Image source' })
    const download = within(group).getByRole('radio', { name: 'Download' }) as HTMLButtonElement
    expect(download.disabled).toBe(true)
    expect(download.getAttribute('aria-checked')).toBe('false')
    expect(within(group).getByRole('radio', { name: 'Build locally (~6 min)' }).getAttribute('aria-checked')).toBe('false')
    const prepare = screen.getByRole('button', { name: 'Prepare' }) as HTMLButtonElement
    expect(prepare.disabled).toBe(true)
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(group).getByRole('radio', { name: 'Build locally (~6 min)' }))
    expect(prepare.disabled).toBe(false)
    fireEvent.click(prepare)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toMatchObject({ source: 'build' }))
  })

  it('takes the image source setting as the first choice', async () => {
    onboarding(routes(), 1, settings({ image_source: 'build' }))
    const group = await screen.findByRole('radiogroup', { name: 'Image source' })
    expect((await within(group).findByRole('radio', { name: 'Build locally (~6 min)' })).getAttribute('aria-checked')).toBe('true')
  })
})

describe('node without a runtime', () => {
  const app = (routes: Routes, path = '/') => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', path)
    return mockFetch({
      'GET /api/v1/me': () => json(200, ME),
      'GET /api/v1/settings': () => json(200, settings({ onboarded: true })),
      'GET /api/v1/nodes': () => json(200, [node()]),
      [`GET ${API}/jobs`]: () => json(200, []),
      ...routes,
    })
  }

  it('shows "Not prepared" and "No runtime" with a Prepare link on the nodes page', async () => {
    app({}, '/nodes')
    render(<App />)
    expect(await screen.findByText('No runtime on this machine.')).toBeTruthy()
    expect(screen.getByText('Not prepared')).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Prepare' }).getAttribute('href')).toBe('/nodes/n1')
  })

  it('disables New den on the node page, shows Prepare this node and does not call the den API', async () => {
    const calls = app(
      {
        [`GET ${API}/node`]: () => json(200, { ...node(), version: 't', backend: 'docker' }),
        [`GET ${API}/engines`]: () =>
          json(200, [engine({}), engine({ id: 'builtin', name: 'Built-in (gVisor)', status: 'not_installed', actions: ['set_default', 'install'], recommended: true })]),
      },
      '/nodes/n1/runtimes',
    )
    render(<App />)
    expect(await screen.findByRole('heading', { name: 'Prepare this node' })).toBeTruthy()
    const panel = await screen.findByTestId('prepare-panel')
    expect(await within(panel).findByText('Recommended')).toBeTruthy()
    const create = screen.getByRole('button', { name: 'New den' }) as HTMLButtonElement
    await waitFor(() => expect(create.disabled).toBe(true))
    expect(create.title).toBe('No runtime on this machine.')
    expect(calls.some((c) => c.path === `${API}/dens`)).toBe(false)
  })
})

describe('prepare from the nodes list and the node page', () => {
  const notReady = () =>
    node({
      default_engine: 'docker',
      engines: [nodeEngine()],
      ready: false,
      images: [
        { kind: 'desktop', status: 'missing' },
        { kind: 'shell', status: 'ready' },
      ],
    })

  it('prepares a node from its card and shows a small bar from the jobs', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes')
    let jobs: Job[] = []
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, ME),
      'GET /api/v1/settings': () => json(200, settings({ onboarded: true })),
      'GET /api/v1/nodes': () => json(200, [notReady()]),
      [`GET ${API}/jobs`]: () => json(200, jobs),
      [`POST ${API}/prepare`]: () => {
        jobs = [job({ kind: 'image_download', title: 'Download Desktop image', progress: { step: 'x', percent: 30 } })]
        return json(202, { jobs })
      },
    })
    render(<App />)
    expect(await screen.findByText('Not prepared')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Prepare' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ engine: { id: 'docker' }, images: ['desktop'] }),
    )
    expect(await screen.findByRole('progressbar', { name: 'Preparing studio' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Prepare' })).toBeNull()
  })

  it('hides the Prepare action without manage', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes')
    mockFetch({
      'GET /api/v1/me': () => json(200, ME),
      'GET /api/v1/settings': () => json(200, settings({ onboarded: true })),
      'GET /api/v1/nodes': () => json(200, [{ ...notReady(), allowed: ['view', 'create'] }]),
    })
    render(<App />)
    expect(await screen.findByText('Not prepared')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Prepare' })).toBeNull()
  })

  it('shows the runtime chips and the image rows on the node page, and prepares all missing images', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes/n1/runtimes')
    const info = {
      ...notReady(),
      version: 't',
      backend: 'docker',
      engines: [
        nodeEngine({ engine: 'docker 29.1 (OrbStack)' }),
        nodeEngine({ id: 'builtin', name: 'Built-in (gVisor)', default: false, engine: 'docker 29.9.2 (Knoll built-in)', isolations: ['runsc'] }),
        nodeEngine({ id: 'other', name: 'Other', default: false, ready: false, engine: undefined }),
      ],
    }
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, ME),
      'GET /api/v1/settings': () => json(200, settings({ onboarded: true })),
      'GET /api/v1/nodes': () => json(200, [notReady()]),
      [`GET ${API}/jobs`]: () => json(200, []),
      [`GET ${API}/node`]: () => json(200, info),
      [`GET ${API}/engines`]: () =>
        json(200, [
          { id: 'docker', name: 'Docker', status: 'running', default: true, actions: [], dens: { running: 0, total: 0 } },
          { id: 'builtin', name: 'Built-in (gVisor)', status: 'running', default: false, actions: [], dens: { running: 0, total: 0 } },
        ]),
      [`GET ${API}/images`]: (_init, url) =>
        json(
          200,
          url.searchParams.get('engine') === 'docker'
            ? [
                imageStatus({ status: 'missing', size_bytes: undefined, build_secs: 252, actions: ['prepare'] }),
                imageStatus({ kind: 'shell', ref: 'knoll/shell:7', size_bytes: 610 * MB, actions: ['remove'] }),
              ]
            : [imageStatus({ engine: 'builtin' }), imageStatus({ engine: 'builtin', kind: 'shell' })],
        ),
      [`POST ${API}/prepare`]: () => json(202, { jobs: [] }),
    })
    render(<App />)
    const chips = await screen.findByRole('list', { name: 'Running runtimes' })
    const items = within(chips).getAllByRole('listitem')
    expect(items.map((li) => li.textContent)).toEqual(['★Docker · docker 29.1, default', 'Built-in (gVisor) · docker 29.9.2'])
    expect(items[0].className).toContain('default')
    for (const li of items) expect(li.textContent).not.toMatch(/\([^)]*\(/)

    const section = document.body
    const docker = await within(section).findByRole('group', { name: 'Images on Docker' })
    const desktop = await within(docker).findByTestId('image-desktop')
    expect(within(desktop).getByText('Not prepared')).toBeTruthy()
    expect(within(desktop).getByRole('button', { name: 'Download (870 MB)' })).toBeTruthy()
    expect(within(desktop).getByRole('button', { name: 'Build locally (~4 min)' })).toBeTruthy()
    const shell = within(docker).getByTestId('image-shell')
    expect(within(shell).getByText('610 MB')).toBeTruthy()
    expect(within(shell).getByRole('button', { name: 'Remove Shell image' })).toBeTruthy()
    expect(await within(section).findByRole('group', { name: 'Images on Built-in (gVisor)' })).toBeTruthy()
    fireEvent.click(within(section).getByRole('button', { name: 'Prepare everything' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ engine: { id: 'docker' }, images: ['desktop'] }),
    )
  })
})
