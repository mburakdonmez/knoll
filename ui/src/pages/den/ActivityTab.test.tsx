import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { ActivityEvent, ActivityStatus, Den, NodeSummary } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch, type Routes } from '../../test/helpers'
import { ActivityTab } from './ActivityTab'

const B = '/api/v1/nodes/n1/api/v1/dens/b1'
const MB = 1024 * 1024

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

const node = (over: Partial<NodeSummary> = {}) =>
  ({ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: ['activity', 'record'], ...over }) as NodeSummary

const SETTINGS = { mode: 'basic' as const, basic_retention_days: 30, basic_max_mb: 50, detailed_retention_days: 7, detailed_max_mb: 1024 }

const status = (over: Partial<ActivityStatus> = {}): ActivityStatus => ({
  den: 'b1',
  settings: SETTINGS,
  defaults: SETTINGS,
  capturing: false,
  basic_bytes: 2 * MB,
  detailed_bytes: 0,
  events: 2,
  latest: 2,
  disk_free_pct: 60,
  estimate: { desktop_mb_per_hour: 12, terminal_mb_per_hour: 0.4 },
  ...over,
})

const ev = (over: Partial<ActivityEvent>): ActivityEvent => ({
  seq: 1,
  time: '2026-11-02T10:00:00.000Z',
  den: 'b1',
  group: 'lifecycle',
  action: 'den.start',
  actor: { kind: 'user', email: 'ana@x.com', label: 'ana@x.com' },
  via: 'relay',
  result: 'ok',
  text: 'Started the den',
  hash: 'h',
  ...over,
})

const EVENTS = [
  ev({ seq: 2, group: 'commands', action: 'terminal.open', text: 'Opened a terminal', session: 'term1', actor: { kind: 'local', label: 'CLI (local)' } }),
  ev({ seq: 1 }),
]

function renderTab(opts: { node?: NodeSummary; status?: ActivityStatus; routes?: Routes; mayManage?: boolean } = {}) {
  const urls: URL[] = []
  const headers: Headers[] = []
  const calls = mockFetch({
    [`GET ${B}/activity/status`]: () => json(200, opts.status ?? status()),
    [`GET ${B}/activity`]: (init, url) => {
      urls.push(url)
      headers.push(new Headers(init?.headers))
      if (url.searchParams.get('after')) return json(200, { events: [], latest: 2 })
      return json(200, { events: EVENTS, latest: 2 })
    },
    ...opts.routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <ActivityTab nodeId="n1" den={den} node={opts.node ?? node()} active mayManage={opts.mayManage ?? true} />
    </AppContext.Provider>,
  )
  return { calls, urls, headers }
}

const rows = () => [...document.querySelectorAll('tr[data-seq]')].map((tr) => Number(tr.getAttribute('data-seq')))
const firstPages = (urls: URL[]) => urls.filter((u) => !u.searchParams.get('after'))

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('ActivityTab', () => {
  it('lists entries newest first and sends X-Knoll-Client: ui', async () => {
    const { urls, headers } = renderTab()
    await waitFor(() => expect(rows()).toEqual([2, 1]))
    expect(urls[0].searchParams.get('detailed')).toBe('1')
    expect(headers[0].get('X-Knoll-Client')).toBe('ui')
    const row = document.querySelector('tr[data-seq="2"]') as HTMLElement
    expect(within(row).getByText('Opened a terminal')).toBeTruthy()
    expect(within(row).getByText('ok').className).toContain('result-ok')
    fireEvent.click(within(row).getByRole('button', { name: 'Details of entry 2' }))
    expect(screen.getByText('term1', { selector: 'dd' })).toBeTruthy()
  })

  it('changes the query when the filters change', async () => {
    const { urls } = renderTab()
    await waitFor(() => expect(rows()).toEqual([2, 1]))
    fireEvent.click(screen.getByRole('button', { name: /Files/ }))
    await waitFor(() => expect(firstPages(urls).at(-1)?.searchParams.get('group')).toBe('files'))
    fireEvent.click(screen.getByRole('button', { name: /Commands/ }))
    await waitFor(() => expect(firstPages(urls).at(-1)?.searchParams.get('group')).toBe('files,commands'))
    fireEvent.change(screen.getByLabelText('Search activity'), { target: { value: 'start' } })
    await waitFor(() => expect(firstPages(urls).at(-1)?.searchParams.get('q')).toBe('start'))
    fireEvent.change(screen.getByLabelText('Actor'), { target: { value: 'CLI (local)' } })
    await waitFor(() => expect(firstPages(urls).at(-1)?.searchParams.get('actor')).toBe('CLI (local)'))
  })

  it('follows: long polls after the latest entry and puts new entries on top', async () => {
    let sent = false
    const urls: URL[] = []
    renderTab({
      routes: {
        [`GET ${B}/activity`]: (_init, url) => {
          urls.push(url)
          const after = url.searchParams.get('after')
          if (after === '2' && !sent) {
            sent = true
            return json(200, { events: [ev({ seq: 3, action: 'file.upload', group: 'files', text: 'Uploaded a.txt' })], latest: 3 })
          }
          if (after) return json(200, { events: [], latest: 3 })
          return json(200, { events: EVENTS, latest: 2 })
        },
      },
    })
    await waitFor(() => expect(rows()).toEqual([3, 2, 1]))
    const poll = urls.find((u) => u.searchParams.get('after') === '2')!
    expect(poll.searchParams.get('wait')).toBe('25')
  })

  it('opens the session view with the terminal input lines', async () => {
    renderTab({
      routes: {
        [`GET ${B}/activity`]: (_init, url) => {
          if (url.searchParams.get('session') === 'term1') {
            return json(200, {
              events: [
                ev({ seq: 5, action: 'terminal.close', group: 'commands', session: 'term1', time: '2026-11-02T10:00:09Z' }),
                ev({ seq: 4, action: 'terminal.input', group: 'input', detailed: true, session: 'term1', details: { text: 'cat notes' }, time: '2026-11-02T10:00:05Z' }),
                ev({ seq: 3, action: 'terminal.input', group: 'input', detailed: true, session: 'term1', details: { text: 'ls -la' }, time: '2026-11-02T10:00:02Z' }),
                ev({ seq: 2, action: 'terminal.open', group: 'commands', session: 'term1', time: '2026-11-02T10:00:00Z' }),
              ],
              latest: 5,
            })
          }
          if (url.searchParams.get('after')) return json(200, { events: [], latest: 2 })
          return json(200, { events: EVENTS, latest: 2 })
        },
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Open session' }))
    const dialog = await screen.findByRole('dialog', { name: 'Session' })
    const lines = await within(dialog).findByRole('list', { name: 'Terminal input' })
    expect([...lines.querySelectorAll('code')].map((c) => c.textContent)).toEqual(['ls -la', 'cat notes'])
    expect(within(dialog).getByText('Terminal')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Instant' }))
    fireEvent.click(within(dialog).getByRole('button', { name: '▶ Play' }))
    expect(within(dialog).getAllByText(/ls -la|cat notes/)).toHaveLength(2)
  })

  it('warns before detailed mode and needs the confirm', async () => {
    const { calls } = renderTab({ routes: { [`PUT ${B}/activity/settings`]: () => json(200, status({ settings: { ...SETTINGS, mode: 'detailed' } })) } })
    fireEvent.click(await screen.findByRole('radio', { name: 'Detailed' }))
    const dialog = screen.getByRole('dialog', { name: 'Turn on detailed mode' })
    expect(within(dialog).getByText(/Passwords are stored too/)).toBeTruthy()
    expect(within(dialog).getByText('About 12 MB per hour of desktop use and 0.4 MB per hour of terminal use.')).toBeTruthy()
    expect(within(dialog).getByText(/Detailed entries stay 7 days, up to 1024 MB/)).toBeTruthy()
    const clipboard = within(dialog).getByRole('checkbox', { name: 'Include clipboard text' }) as HTMLInputElement
    expect(clipboard.checked).toBe(false)
    const turnOn = within(dialog).getByRole('button', { name: 'Turn on' }) as HTMLButtonElement
    expect(turnOn.disabled).toBe(true)
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /I understand/ }))
    expect(turnOn.disabled).toBe(false)
    fireEvent.click(turnOn)
    await waitFor(() =>
      expect(calls.filter((c) => c.method === 'PUT').map((c) => c.body)).toEqual([{ mode: 'detailed', clipboard_text: false }]),
    )
  })

  it('shows the mode read only without manage', async () => {
    const { urls } = renderTab({ mayManage: false })
    expect((await screen.findByTestId('activity-mode')).textContent).toBe('Basic')
    expect(screen.queryByRole('radio', { name: 'Detailed' })).toBeNull()
    await waitFor(() => expect(urls.length).toBeGreaterThan(0))
    expect(urls[0].searchParams.get('detailed')).toBeNull()
  })

  it('colors the size bar near the cap', async () => {
    renderTab({ status: status({ basic_bytes: 45 * MB }) })
    const bar = await screen.findByRole('progressbar', { name: 'Basic log size' })
    expect(bar.className).toBe('meter warn')
  })

  it('shows the cap as danger and the pause reason', async () => {
    renderTab({
      status: status({
        settings: { ...SETTINGS, mode: 'detailed' },
        detailed_bytes: 1024 * MB,
        paused: 'cap_reached',
        paused_message: 'The detailed log reached 1024 MB.',
      }),
    })
    const bar = await screen.findByRole('progressbar', { name: 'Detailed log size' })
    expect(bar.className).toBe('meter full')
    expect(screen.getByText(/Detailed logging is paused. The detailed log reached 1024 MB./)).toBeTruthy()
  })

  it('shows the upgrade chip on an older node and never calls the activity API', async () => {
    const { calls } = renderTab({ node: node({ local: false, via: 'relay', version: '0.2.14', api_features: undefined, allowed: ['view'] }) })
    expect(await screen.findByText('Needs Knoll v0.2.15')).toBeTruthy()
    expect(calls.some((c) => c.path.includes('activity'))).toBe(false)
  })
})
