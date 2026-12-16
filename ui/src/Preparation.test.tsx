import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { ImageStatus, NodeInfo, NodeSummary, Settings, UpdateMode } from './api/types'
import { imageStatus, job, json, mockFetch, nodeEngine } from './test/helpers'

const API = '/api/v1/nodes/n1/api/v1'

const summary = (mode: UpdateMode): NodeSummary => ({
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
    { kind: 'shell', status: 'outdated' },
  ],
  image_update_mode: mode,
})

const info = (mode: UpdateMode): NodeInfo => ({ ...summary(mode), version: 't', backend: 'docker', image_source: 'release' })

const outdated = [
  imageStatus({ status: 'outdated', old_versions: ['6'], actions: ['prepare', 'remove'] }),
  imageStatus({ kind: 'shell', status: 'outdated', old_versions: ['6'], actions: ['prepare', 'remove'] }),
]

function app(path: string, mode: UpdateMode) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const s: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, image_source: 'release' }
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
    'GET /api/v1/settings': () => json(200, s),
    'PUT /api/v1/settings': (init) => json(200, JSON.parse(String(init?.body))),
    'GET /api/v1/nodes': () => json(200, [summary(mode)]),
    [`GET ${API}/node`]: () => json(200, info(mode)),
    [`GET ${API}/engines`]: () => json(200, [{ id: 'docker', name: 'Docker', status: 'running', default: true, actions: [], dens: { running: 0, total: 0 } }]),
    [`GET ${API}/jobs`]: () => json(200, []),
    [`GET ${API}/images`]: () => json(200, outdated),
    [`POST ${API}/prepare`]: () => json(202, { jobs: [] }),
    [`POST ${API}/images/desktop`]: () => json(200, imageStatus({ status: 'queued', job_id: 'j1', actions: ['cancel'] })),
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('image updates on the node page', () => {
  it('Ask: shows the banner with Update all and "Update available" rows with Update', async () => {
    const calls = app('/nodes/n1/runtimes', 'ask')
    const banner = await screen.findByTestId('image-update-banner')
    expect(banner.textContent).toContain('Den images have an update')
    const desktop = await screen.findByTestId('image-desktop')
    expect(within(desktop).getByText('Update available')).toBeTruthy()
    fireEvent.click(within(desktop).getByRole('button', { name: 'Update' }))
    await waitFor(() =>
      expect(calls.find((c) => c.path.endsWith('/images/desktop'))?.body).toEqual({ action: 'prepare', engine: 'docker', source: 'release' }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Prepare everything' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST' && c.path.endsWith('/prepare'))?.body).toEqual({
        engine: { id: 'docker' },
        images: ['desktop', 'shell'],
      }),
    )
  })

  it('Off: no banner, the rows read "Outdated" and still offer Update', async () => {
    app('/nodes/n1/runtimes', 'off')
    const desktop = await screen.findByTestId('image-desktop')
    expect(within(desktop).getByText('Outdated')).toBeTruthy()
    expect(within(desktop).getByRole('button', { name: 'Update' })).toBeTruthy()
    expect(screen.queryByTestId('image-update-banner')).toBeNull()
  })

  it('sets the image source of the local node in the Settings tab', async () => {
    const calls = app('/nodes/n1/settings', 'ask')
    const section = await screen.findByRole('region', { name: 'Node settings' })
    fireEvent.change(within(section).getByLabelText('Image source'), { target: { value: 'build' } })
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')?.body).toMatchObject({ image_source: 'build' }))
  })
})

describe('image update chip on the nodes page', () => {
  it('shows "Image update" in Ask mode', async () => {
    app('/nodes', 'ask')
    expect(await screen.findByRole('link', { name: 'Image update' })).toBeTruthy()
  })

  it('has no chip in Off mode', async () => {
    app('/nodes', 'off')
    expect(await screen.findByText('studio')).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'Image update' })).toBeNull()
  })
})

describe('the steps of a failed or canceled image prepare', () => {
  const canceled = [
    job({ id: 'd1', kind: 'image_download', title: 'Download Desktop image', state: 'canceled', actions: ['retry'], finished_at: '2026-10-29T10:01:00Z' }),
    job({ id: 'l1', kind: 'image_load', title: 'Load Desktop image', state: 'canceled', actions: ['retry'], finished_at: '2026-10-29T10:01:00Z' }),
  ]

  /** The Runtimes tab with a canceled Desktop download. The node drops the jobs on dismiss and on remove. */
  function failedApp(desktop: ImageStatus) {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    window.history.replaceState(null, '', '/nodes/n1/runtimes')
    let jobs = canceled
    let row = desktop
    const s: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, image_source: 'release' }
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
      'GET /api/v1/settings': () => json(200, s),
      'GET /api/v1/nodes': () => json(200, [summary('ask')]),
      [`GET ${API}/node`]: () => json(200, info('ask')),
      [`GET ${API}/engines`]: () => json(200, [{ id: 'docker', name: 'Docker', status: 'running', default: true, actions: [], dens: { running: 0, total: 0 } }]),
      [`GET ${API}/jobs`]: () => json(200, jobs),
      [`GET ${API}/images`]: () => json(200, [row, imageStatus({ kind: 'shell' })]),
      [`POST ${API}/images/desktop`]: (init) => {
        const action = JSON.parse(String(init?.body)).action
        if (action === 'dismiss' || action === 'remove') jobs = []
        row = imageStatus({ status: 'missing', actions: ['prepare'] })
        return json(200, row)
      },
    })
    render(<App />)
    return calls
  }

  it('shows Retry and Dismiss; Dismiss drops the steps', async () => {
    const calls = failedApp(imageStatus({ status: 'missing', actions: ['prepare', 'dismiss'] }))
    const pipe = await screen.findByTestId('pipeline-desktop')
    expect(within(pipe).getByText('Download was canceled.')).toBeTruthy()
    expect(within(pipe).getByRole('button', { name: 'Retry' })).toBeTruthy()
    fireEvent.click(within(pipe).getByRole('button', { name: 'Dismiss the Desktop image steps' }))
    await waitFor(() => expect(calls.find((c) => c.path.endsWith('/images/desktop'))?.body).toEqual({ action: 'dismiss', engine: 'docker' }))
    await waitFor(() => expect(screen.queryByTestId('pipeline-desktop')).toBeNull())
    expect(within(screen.getByTestId('image-desktop')).getByRole('button', { name: /Download/ })).toBeTruthy()
  })

  it('hides the steps after a remove of the image', async () => {
    failedApp(imageStatus({ status: 'outdated', actions: ['prepare', 'remove', 'dismiss'] }))
    const row = await screen.findByTestId('image-desktop')
    expect(within(row).getByTestId('pipeline-desktop')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: 'Remove Desktop image' }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove image' }))
    await waitFor(() => expect(screen.queryByTestId('pipeline-desktop')).toBeNull())
  })

  it('has no Dismiss when the node does not offer it (an older node)', async () => {
    failedApp(imageStatus({ status: 'missing', actions: ['prepare'] }))
    const pipe = await screen.findByTestId('pipeline-desktop')
    expect(within(pipe).getByRole('button', { name: 'Retry' })).toBeTruthy()
    expect(within(pipe).queryByRole('button', { name: /Dismiss/ })).toBeNull()
  })
})
