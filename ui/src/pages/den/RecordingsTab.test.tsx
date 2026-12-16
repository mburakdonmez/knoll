import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, NodeSummary, Recording } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch, type Routes } from '../../test/helpers'
import { RecordingsTab } from './RecordingsTab'

const B = '/api/v1/nodes/n1/api/v1/dens/b1'

const den: Den = {
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: {},
  created_at: '2026-10-30T10:00:00Z',
}

const node = (over: Partial<NodeSummary> = {}) => ({ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', ...over }) as NodeSummary

const rec = (over: Partial<Recording>): Recording => ({
  id: 'rec_1',
  where: 'node',
  den_id: 'b1',
  den_name: 'dev',
  state: 'done',
  path: '/rec/dev/a.mp4',
  parts: [{ path: '/rec/dev/a.mp4', bytes: 3 * 1024 * 1024, duration_sec: 75, started_at: '2026-10-31T10:00:00Z' }],
  audio: false,
  bytes: 3 * 1024 * 1024,
  duration_sec: 75,
  started_at: '2026-10-31T10:00:00Z',
  ...over,
})

const NODE_RECS = [
  rec({ id: 'rec_run', state: 'running', path: '/rec/dev/live.mp4', parts: [], bytes: 1024 * 1024, duration_sec: 10, started_at: '2026-10-31T11:00:00Z' }),
  rec({
    id: 'rec_two',
    path: '/rec/dev/long.mp4',
    stop_reason: 'max_duration',
    parts: [
      { path: '/rec/dev/long.mp4', bytes: 10, duration_sec: 5, started_at: '2026-10-31T09:00:00Z' },
      { path: '/rec/dev/long.part2.mp4', bytes: 10, duration_sec: 5, started_at: '2026-10-31T09:10:00Z' },
    ],
    started_at: '2026-10-31T09:00:00Z',
  }),
]

const LOCAL_RECS = [
  rec({ id: 'rec_loc', where: 'local', node_ref: 'n1', path: '/Users/u/Movies/Knoll/dev.mp4', started_at: '2026-10-31T10:30:00Z' }),
  rec({ id: 'rec_other', where: 'local', node_ref: 'n1', den_id: 'b9', den_name: 'other', path: '/Users/u/Movies/Knoll/other.mp4' }),
]

function renderTab(opts: { node?: NodeSummary; mayUse?: boolean; routes?: Routes } = {}) {
  let nodeRecs = [...NODE_RECS]
  const calls = mockFetch({
    [`GET ${B}/recordings`]: () => json(200, nodeRecs),
    'GET /api/v1/local/recordings': () => json(200, LOCAL_RECS),
    [`POST ${B}/recordings/rec_run/stop`]: () => json(200, { ...NODE_RECS[0], state: 'done' }),
    [`DELETE ${B}/recordings/rec_two`]: () => {
      nodeRecs = nodeRecs.filter((r) => r.id !== 'rec_two')
      return new Response(null, { status: 204 })
    },
    'POST /api/v1/local/recordings/rec_loc/reveal': () => new Response(null, { status: 204 }),
    ...opts.routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <RecordingsTab nodeId="n1" den={den} node={opts.node ?? node()} active mayUse={opts.mayUse ?? true} />
    </AppContext.Provider>,
  )
  return calls
}

const row = (id: string) => document.querySelector(`[data-recording="${id}"]`) as HTMLElement

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('RecordingsTab', () => {
  it('lists the node recordings and the local recordings of this den, newest first', async () => {
    renderTab()
    const table = await screen.findByRole('table', { name: 'Recordings' })
    await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(4))
    const ids = [...table.querySelectorAll('tbody tr')].map((tr) => tr.getAttribute('data-recording'))
    expect(ids).toEqual(['rec_run', 'rec_loc', 'rec_two'])

    expect(within(row('rec_run')).getByText('Recording')).toBeTruthy()
    expect(within(row('rec_run')).getByText('studio')).toBeTruthy()
    expect(within(row('rec_run')).getByRole('button', { name: 'Stop live.mp4' })).toBeTruthy()
    expect(within(row('rec_run')).queryByRole('button', { name: /Delete/ })).toBeNull()

    expect(within(row('rec_loc')).getByText('Local')).toBeTruthy()
    expect(within(row('rec_loc')).getByText('/Users/u/Movies/Knoll/dev.mp4')).toBeTruthy()
    expect(within(row('rec_loc')).getByText('3.0 MB')).toBeTruthy()
    expect(within(row('rec_loc')).getByText('1:15')).toBeTruthy()
    expect(within(row('rec_loc')).getByRole('button', { name: 'Open folder of dev.mp4' })).toBeTruthy()

    expect(within(row('rec_two')).getByText('2 parts')).toBeTruthy()
    expect(within(row('rec_two')).getByText('Time limit')).toBeTruthy()
    // Two parts: a menu with one item for each part.
    fireEvent.click(within(row('rec_two')).getByLabelText('Download long.mp4'))
    expect(within(row('rec_two')).getByRole('button', { name: /Part 2/ })).toBeTruthy()
  })

  it('stops a running node recording', async () => {
    const calls = renderTab()
    fireEvent.click(await screen.findByRole('button', { name: 'Stop live.mp4' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${B}/recordings/rec_run/stop`)).toBe(true))
  })

  it('deletes a node recording after the confirm', async () => {
    const calls = renderTab()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete long.mp4' }))
    const dialog = screen.getByRole('dialog', { name: 'Delete recording' })
    expect(within(dialog).getByText(/Its files are removed from studio/)).toBeTruthy()
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete recording' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'DELETE').map((c) => c.path)).toEqual([`${B}/recordings/rec_two`]))
    await waitFor(() => expect(document.querySelector('[data-recording="rec_two"]')).toBeNull())
  })

  it('shows the upgrade chip on a node older than 0.2.4 and never calls the recording API', async () => {
    const calls = renderTab({ node: node({ local: false, via: 'relay', version: '0.2.3', allowed: ['view', 'use'] }) })
    expect(await screen.findByText('Needs Knoll v0.2.4')).toBeTruthy()
    expect(screen.getByText('Recording needs a newer Knoll on studio.')).toBeTruthy()
    expect(calls.some((c) => c.path.includes('recordings'))).toBe(false)
  })

  it('needs "use" on the den', async () => {
    const calls = renderTab({ mayUse: false })
    expect(await screen.findByText(/do not give you "use" on this den/)).toBeTruthy()
    expect(calls).toEqual([])
  })
})
