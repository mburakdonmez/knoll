import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Job, NodeSummary, Recording } from './api/types'
import { groupJobs, jobsInterval, mergeJobs } from './lib/jobs'
import { job, json, mockFetch } from './test/helpers'

const MB = 1_000_000

const summary = (over: Partial<NodeSummary>): NodeSummary => ({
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
  engines: [],
  ready: true,
  images: [],
  ...over,
})

const studioJobs: Job[] = [
  job({
    id: 'b1',
    progress: {
      step: 'Step 3/12 · RUN apt-get update && apt-get install -y xfce4',
      percent: 30,
      eta_sec: 170,
      steps: [
        { id: '1', label: 'FROM', state: 'done', weight: 10, bytes_done: 48 * MB, bytes_total: 48 * MB },
        { id: '2', label: 'ENV', state: 'done', weight: 10 },
        { id: '3', label: 'RUN', state: 'active', weight: 80 },
      ],
    },
  }),
  job({ id: 'l1', kind: 'image_load', title: 'Load Shell image', target: 'shell', state: 'queued' }),
  job({ id: 'f1', kind: 'image_download', title: 'Download Shell image', target: 'shell', state: 'failed', error: 'SHA-256 does not match.', actions: ['retry'] }),
  job({
    id: 'd1',
    kind: 'app_update',
    title: 'Download Knoll 0.2.1',
    target: '0.2.1',
    state: 'done',
    actions: [],
    progress: { step: 'x', percent: 100 },
    started_at: '2026-10-29T10:00:00Z',
    finished_at: '2026-10-29T10:04:12Z',
  }),
]
const gpuJobs: Job[] = [
  job({ id: 'g1', kind: 'image_download', title: 'Download Desktop image', node_id: 'n2', progress: { step: 'x', bytes_done: 310 * MB, bytes_total: 870 * MB, bytes_per_sec: 6 * MB, eta_sec: 93 } }),
]

function app() {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  return mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
    'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
    'GET /api/v1/nodes': () =>
      json(200, [
        summary({}),
        summary({ id: 'n2', ref: 'n2', name: 'gpu-box', local: false, via: 'relay', allowed: ['view', 'create'] }),
        summary({ id: 'n3', ref: 'n3', name: 'offline-box', online: false, local: false, via: 'relay' }),
      ]),
    'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, studioJobs),
    'GET /api/v1/nodes/n2/api/v1/jobs': () => json(200, gpuJobs),
    'DELETE /api/v1/nodes/n1/api/v1/jobs/l1': () => json(200, { ...studioJobs[1], state: 'canceled', actions: ['retry'] }),
    'DELETE /api/v1/nodes/n1/api/v1/jobs/b1': () => json(200, { ...studioJobs[0], state: 'canceled', actions: ['retry'] }),
    'POST /api/v1/nodes/n1/api/v1/jobs/f1/retry': () => json(200, { ...studioJobs[2], state: 'queued', error: undefined, actions: ['cancel'] }),
  })
}

const openPanel = async () => {
  fireEvent.click(await screen.findByRole('button', { name: /^Jobs/ }))
  return screen.findByRole('complementary', { name: 'Jobs' })
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('jobs panel', () => {
  it('counts running and queued jobs over every online node in the header badge', async () => {
    const calls = app()
    render(<App />)
    expect((await screen.findByTestId('jobs-badge')).textContent).toBe('3')
    expect(screen.getByRole('button', { name: 'Jobs, 3 running or waiting' })).toBeTruthy()
    expect(calls.some((c) => c.path.includes('/n3/'))).toBe(false)
  })

  it('counts the jobs of one machine once when it is also listed through a team', async () => {
    app()
    const routes = { 'GET /api/v1/nodes/p%3At1%3An1/api/v1/jobs': () => json(200, studioJobs) }
    mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () => json(200, [summary({}), summary({ ref: 'p:t1:n1', local: false, via: 'self', team_id: 't1', team_name: 'Acme' })]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () => json(200, studioJobs),
      ...routes,
    })
    render(<App />)
    expect((await screen.findByTestId('jobs-badge')).textContent).toBe('2')
  })

  it('polls and counts a node seen through two profiles once', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    const remote = (ref: string, team: string) => summary({ id: 'n2', ref, name: 'gpu-box', local: false, via: 'relay', team_id: team, team_name: team })
    const calls = mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () => json(200, [remote('a:t1:n2', 't1'), remote('b:t2:n2', 't2')]),
      'GET /api/v1/nodes/a%3At1%3An2/api/v1/jobs': () => json(200, studioJobs),
      'GET /api/v1/nodes/b%3At2%3An2/api/v1/jobs': () => json(200, studioJobs),
    })
    render(<App />)
    expect((await screen.findByTestId('jobs-badge')).textContent).toBe('2')
    const panel = await openPanel()
    expect(within(panel).getAllByRole('region', { name: 'gpu-box' })).toHaveLength(1)
    expect(calls.some((c) => c.path.startsWith('/api/v1/nodes/b%3At2%3An2/'))).toBe(false)
  })

  it('groups the jobs by node: running, then queued, then the recent ones', async () => {
    app()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const studio = within(panel).getByRole('region', { name: 'studio' })
    const active = within(studio).getByRole('list', { name: 'Active jobs on studio' })
    expect(within(active).getAllByRole('listitem').map((li) => li.getAttribute('data-job'))).toEqual(['b1', 'l1'])
    expect(within(active).getByText('Step 3/12 · RUN apt-get update && apt-get install -y xfce4')).toBeTruthy()
    expect(within(active).getByTestId('engine-progress-numbers').textContent).toBe('2:50 left')
    expect(active.querySelectorAll('.seg')).toHaveLength(3)
    const recent = within(studio).getByRole('list', { name: 'Recent jobs on studio' })
    expect(within(recent).getAllByRole('listitem').map((li) => li.getAttribute('data-job'))).toEqual(['f1', 'd1'])
    expect(within(recent).getByText('SHA-256 does not match.')).toBeTruthy()
    const done = recent.querySelector('[data-job="d1"]') as HTMLElement
    expect(within(done).getByText('4:12')).toBeTruthy()
    expect(within(done).queryByRole('progressbar')).toBeNull()
    const gpu = within(panel).getByRole('region', { name: 'gpu-box' })
    expect(within(gpu).getByTestId('engine-progress-numbers').textContent).toBe('310 of 870 MB · 6.0 MB/s · 1:33 left')
  })

  it('cancels a queued job, cancels a running job after the confirm, and retries a failed one', async () => {
    const calls = app()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const studio = within(panel).getByRole('region', { name: 'studio' })
    const load = studio.querySelector('[data-job="l1"]') as HTMLElement
    expect(within(load).getByRole('button', { name: 'Cancel' }).getAttribute('title')).toBe('Cancel')
    fireEvent.click(within(load).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path.endsWith('/jobs/l1'))).toBe(true))

    const build = studio.querySelector('[data-job="b1"]') as HTMLElement
    fireEvent.click(within(build).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(within(build).getByRole('button', { name: 'Yes' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.path.endsWith('/jobs/b1'))).toBe(true))

    fireEvent.click(within(studio.querySelector('[data-job="f1"]') as HTMLElement).getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path.endsWith('/jobs/f1/retry'))).toBe(true))
  })

  it('has no Cancel or Retry without manage on the node', async () => {
    app()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const gpu = within(panel).getByRole('region', { name: 'gpu-box' })
    expect(within(gpu).getByText('Download Desktop image')).toBeTruthy()
    expect(within(gpu).queryAllByRole('button')).toHaveLength(0)
  })

  it('keeps the open state in localStorage', async () => {
    app()
    render(<App />)
    await openPanel()
    expect(localStorage.getItem('knoll.jobs.open')).toBe('1')
    cleanup()
    render(<App />)
    expect(await screen.findByRole('complementary', { name: 'Jobs' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Close jobs' }))
    expect(screen.queryByRole('complementary', { name: 'Jobs' })).toBeNull()
    expect(localStorage.getItem('knoll.jobs.open')).toBeNull()
  })
})

describe('recordings in the jobs panel', () => {
  const MiB = 1024 * 1024
  const recJob = (over: Partial<Job>) =>
    job({ kind: 'recording', title: 'Record dev', engine: 'docker', target: 'rec_abc', den_id: 'b1', actions: ['cancel'], ...over })
  const localRec = (over: Partial<Recording>): Recording => ({
    id: 'rec_l',
    where: 'local',
    node_ref: 'n1',
    den_id: 'b1',
    den_name: 'dev',
    state: 'running',
    path: '/Users/u/Movies/Knoll/dev.mp4',
    parts: [],
    audio: false,
    bytes: 2 * MiB,
    duration_sec: 3,
    started_at: new Date().toISOString(),
    ...over,
  })

  function recApp() {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
    return mockFetch({
      'GET /api/v1/me': () => json(200, { context: 'local', version: 'test' }),
      'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
      'GET /api/v1/nodes': () =>
        json(200, [summary({}), summary({ id: 'n2', ref: 'n2', name: 'gpu-box', local: false, via: 'relay', allowed: ['view', 'create'] })]),
      'GET /api/v1/nodes/n1/api/v1/jobs': () =>
        json(200, [
          recJob({ id: 'r1', progress: { step: 'Recording', elapsed_sec: 125, bytes_done: 5 * MiB } }),
          recJob({ id: 'r0', target: 'rec_old', state: 'failed', error: 'The stream broke.', actions: ['retry'] }),
        ]),
      'GET /api/v1/nodes/n2/api/v1/jobs': () =>
        json(200, [recJob({ id: 'g1', node_id: 'n2', title: 'Record web', target: 'rec_g', den_id: 'b2', actions: [] })]),
      'GET /api/v1/local/recordings': () =>
        json(200, [localRec({}), localRec({ id: 'rec_done', state: 'done', stop_reason: 'max_size', started_at: '2026-10-31T08:00:00Z' })]),
      'POST /api/v1/nodes/n1/api/v1/dens/b1/recordings/rec_abc/stop': () => json(200, {}),
      'POST /api/v1/nodes/n2/api/v1/dens/b2/recordings/rec_g/stop': () =>
        json(403, { error: { code: 'forbidden', message: 'you may not use this den' } }),
      'POST /api/v1/local/recordings/rec_l/stop': () => json(200, localRec({ state: 'done' })),
    })
  }

  it('counts running recordings, local ones too, in the header badge', async () => {
    recApp()
    render(<App />)
    await waitFor(() => expect(screen.getByTestId('jobs-badge').textContent).toBe('3'))
  })

  it('shows REC, the length and the size, with Stop and never Retry', async () => {
    const calls = recApp()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const studio = within(panel).getByRole('region', { name: 'studio' })
    const live = await waitFor(() => studio.querySelector('[data-job="r1"]') as HTMLElement)
    expect(within(live).getByText('REC')).toBeTruthy()
    expect(within(live).getByText('2:05 · 5.0 MB')).toBeTruthy()
    const failed = studio.querySelector('[data-job="r0"]') as HTMLElement
    expect(within(failed).getByText('The stream broke.')).toBeTruthy()
    expect(within(failed).queryByRole('button')).toBeNull()

    fireEvent.click(within(live).getByRole('button', { name: 'Stop' }))
    await waitFor(() =>
      expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/nodes/n1/api/v1/dens/b1/recordings/rec_abc/stop')).toBe(true),
    )
  })

  it('offers Stop without manage on the node and shows a 403 in the row', async () => {
    recApp()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const gpu = within(panel).getByRole('region', { name: 'gpu-box' })
    const row = await waitFor(() => gpu.querySelector('[data-job="g1"]') as HTMLElement)
    fireEvent.click(within(row).getByRole('button', { name: 'Stop' }))
    expect((await within(row).findByRole('alert')).textContent).toContain('You may not use this den.')
  })

  it('lists the recordings of this machine, tagged Local, with Stop', async () => {
    const calls = recApp()
    render(<App />)
    await screen.findByTestId('jobs-badge')
    const panel = await openPanel()
    const local = await within(panel).findByRole('region', { name: 'This machine · Local' })
    const running = within(local).getByRole('list', { name: 'Recordings on this machine' })
    expect(within(running).getByText('Record dev')).toBeTruthy()
    expect(within(running).getByText('Local')).toBeTruthy()
    const ended = within(local).getByRole('list', { name: 'Recent recordings on this machine' })
    expect(within(ended).getByText(/Size limit/)).toBeTruthy()
    expect(within(ended).queryByRole('button')).toBeNull()
    fireEvent.click(within(running).getByRole('button', { name: 'Stop' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/local/recordings/rec_l/stop')).toBe(true))
  })
})

describe('jobs helpers', () => {
  it('polls every second while a job runs or waits, else every 5 s', () => {
    expect(jobsInterval([[job({ state: 'done' })], []])).toBe(5000)
    expect(jobsInterval([[job({ state: 'done' })], [job({ state: 'queued' })]])).toBe(1000)
    expect(jobsInterval([[job({ state: 'running' })]])).toBe(1000)
  })

  it('groups and merges jobs', () => {
    const list = [job({ id: 'a', state: 'done' }), job({ id: 'b' }), job({ id: 'c', state: 'queued' })]
    const g = groupJobs(list)
    expect([g.running, g.queued, g.finished].map((x) => x.map((j) => j.id))).toEqual([['b'], ['c'], ['a']])
    expect(mergeJobs(list, [job({ id: 'c', state: 'running' }), job({ id: 'd' })]).map((j) => `${j.id}:${j.state}`)).toEqual([
      'a:done',
      'b:running',
      'c:running',
      'd:running',
    ])
  })
})
