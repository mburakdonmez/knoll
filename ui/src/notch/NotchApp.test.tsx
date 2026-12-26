import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import { json, mockFetch, type Routes } from '../test/helpers'
import { installBridge, resetNotchState, type NotchItem, type NotchMessage, type NotchState } from './bridge'
import { NotchApp } from './NotchApp'

const item = (over: Partial<NotchItem> = {}): NotchItem => ({
  id: 'b1',
  name: 'design-review',
  node_ref: 'n1',
  node_name: 'mac',
  kind: 'desktop',
  state: 'running',
  preview: true,
  ...over,
})

const ITEMS = [
  item(),
  item({ id: 'b2', name: 'api-tests', kind: 'shell', preview: false }),
  item({ id: 'b3', name: 'browser-agent', node_ref: 'n 2', node_name: 'build-box' }),
]

const notch = (over: Partial<NotchState> = {}): NotchState => ({
  expanded: true,
  running: 5,
  items: ITEMS,
  more: 2,
  jobs: { running: 1, queued: 2 },
  previews: true,
  width: 400,
  height: 300,
  ...over,
})

let posted: NotchMessage[]

function setup(routes: Routes = {}) {
  const calls = mockFetch(routes)
  const client = new ApiClient({ getToken: () => 't' })
  render(<NotchApp client={client} />)
  return calls
}

const set = (state: NotchState) => act(() => window.knollNotch!.set(state))
const shots = (calls: { path: string }[]) => calls.filter((c) => c.path.endsWith('/screenshot')).map((c) => c.path)
const flush = () => act(() => vi.advanceTimersByTimeAsync(0))
const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

const png = () => new Response(new Uint8Array([137, 80, 78, 71]), { status: 200, headers: { 'Content-Type': 'image/png' } })
const shotRoutes: Routes = {
  'GET /api/v1/nodes/n1/api/v1/dens/b1/screenshot': png,
  'GET /api/v1/nodes/n%202/api/v1/dens/b3/screenshot': png,
}

beforeEach(() => {
  posted = []
  window.webkit = { messageHandlers: { knollNotch: { postMessage: (m) => posted.push(m) } } }
  installBridge()
  let n = 0
  URL.createObjectURL = vi.fn(() => `blob:shot-${++n}`)
  URL.revokeObjectURL = vi.fn()
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  resetNotchState()
  delete window.webkit
  delete window.knollNotch
})

describe('notch bridge', () => {
  it('keeps a set() that arrives before the page mounts, then posts ready', () => {
    window.knollNotch!.set(notch())
    setup()
    expect(screen.getByText('design-review')).toBeTruthy()
    expect(screen.getByText('build-box')).toBeTruthy()
    expect(posted).toContainEqual({ type: 'ready' })
  })

  it('shows the empty line without items', () => {
    setup()
    set(notch({ items: [], more: 0 }))
    expect(screen.getByText('No running dens')).toBeTruthy()
    expect(screen.queryByText(/more$/)).toBeNull()
  })
})

describe('notch rows', () => {
  const names = () => [...document.querySelectorAll('.notch-row .notch-name')].map((e) => e.textContent)

  // 8 Nov: this Mac seen as the local node and through its team relay sent one den twice.
  it('renders exactly the rows of the latest state, also after a state with one den twice', () => {
    setup()
    const vpn = item({ id: 'v1', name: 'vpn', node_ref: 'w', node_name: 'wsl', kind: 'shell', preview: false })
    const e6 = item({ id: '9227d048ad83', name: 'ui-check', node_ref: 'local1', node_name: 'studio' })
    const acct = item({ id: 's1', name: 'accounting', node_ref: 'w', node_name: 'wsl', kind: 'shell', preview: false })
    const dev = item({ id: 'h1', name: 'dev-box', node_ref: 'w', node_name: 'wsl', kind: 'shell', preview: false })
    const state = (items: NotchItem[]) => notch({ previews: false, running: items.length, more: 0, items })

    set(state([vpn, e6, { ...e6, node_ref: 'p@relay:t1:local1' }, dev]))
    expect(names()).toEqual(['vpn', 'ui-check', 'ui-check', 'dev-box'])
    set(state([vpn, dev]))
    expect(names()).toEqual(['vpn', 'dev-box'])
    set(state([dev, vpn, acct]))
    expect(names()).toEqual(['dev-box', 'vpn', 'accounting'])
    expect(document.querySelectorAll('.notch-list > *')).toHaveLength(3)
  })

  it('asks to delete only the row whose Delete was pressed', () => {
    setup()
    const b = item({ id: 'b9', name: 'twice', preview: false })
    set(notch({ previews: false, more: 0, items: [b, { ...b, node_ref: 'p@relay:t1:n1' }] }))
    fireEvent.click(within(document.querySelectorAll<HTMLElement>('.notch-row')[1]).getByRole('button', { name: 'Delete' }))
    expect(screen.getAllByText('Delete twice?')).toHaveLength(1)
    expect(document.querySelectorAll('.notch-row')[1].classList.contains('confirm')).toBe(true)
  })
})

describe('notch previews', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  })

  it('never fetches a screenshot when previews are off', async () => {
    const calls = setup(shotRoutes)
    set(notch({ previews: false }))
    await flush()
    await advance(10_000)
    expect(shots(calls)).toEqual([])
  })

  it('never fetches a screenshot while collapsed, and stops on collapse', async () => {
    const calls = setup(shotRoutes)
    set(notch({ expanded: false }))
    await flush()
    await advance(10_000)
    expect(shots(calls)).toEqual([])

    set(notch())
    await flush()
    expect(shots(calls)).toHaveLength(2)
    set(notch({ expanded: false }))
    await advance(10_000)
    expect(shots(calls)).toHaveLength(2)
  })

  it('fetches only preview items at once and again every 3 s, and keeps the image', async () => {
    const calls = setup(shotRoutes)
    set(notch())
    await flush()
    expect(shots(calls).sort()).toEqual([
      '/api/v1/nodes/n%202/api/v1/dens/b3/screenshot',
      '/api/v1/nodes/n1/api/v1/dens/b1/screenshot',
    ])
    expect(document.querySelectorAll('.notch-thumb img')).toHaveLength(2)

    await advance(2_900)
    expect(shots(calls)).toHaveLength(2)
    await advance(100)
    expect(shots(calls)).toHaveLength(4)
    expect(URL.revokeObjectURL).toHaveBeenCalledTimes(2)
    expect(document.querySelectorAll('.notch-thumb img')).toHaveLength(2)
    expect(document.querySelectorAll('.notch-thumb')).toHaveLength(3)
  })

  it('stops when previews go off', async () => {
    const calls = setup(shotRoutes)
    set(notch())
    await flush()
    set(notch({ previews: false }))
    await advance(10_000)
    expect(shots(calls)).toHaveLength(2)
  })
})

describe('notch thumbnail slot', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  })

  const thumbs = () => Array.from(document.querySelectorAll<HTMLElement>('.notch-thumb')).map((t) => t.dataset.thumb)

  it('gives every row a slot: a terminal tile for a shell den, loading before the first screenshot', async () => {
    setup(shotRoutes)
    set(notch())
    expect(thumbs()).toEqual(['loading', 'shell', 'loading'])
    expect(screen.getByRole('img', { name: 'Shell den' })).toBeTruthy()
    await flush()
    expect(thumbs()).toEqual(['image', 'shell', 'image'])
  })

  it('shows the desktop placeholder when previews are off', async () => {
    setup(shotRoutes)
    set(notch({ previews: false, items: ITEMS.map((i) => ({ ...i, preview: false })) }))
    await flush()
    expect(thumbs()).toEqual(['off', 'shell', 'off'])
  })

  it('shows the failed placeholder when the screenshot fetch fails, until one arrives', async () => {
    setup({ 'GET /api/v1/nodes/n1/api/v1/dens/b1/screenshot': png })
    set(notch())
    await flush()
    expect(thumbs()).toEqual(['image', 'shell', 'failed'])
    expect(screen.getByRole('img', { name: 'No preview' })).toBeTruthy()
  })
})

describe('notch hover targets', () => {
  it('labels the buttons without a native title (the page shows its own tooltip), and marks Delete as danger', () => {
    setup()
    set(notch())
    const row = screen.getByText('design-review').closest('.notch-row') as HTMLElement
    expect(row.getAttribute('data-tip')).toBe(`design-review · ${row.querySelector('.notch-node')?.textContent}`)
    for (const label of ['Open', 'Stop', 'Restart', 'Delete']) {
      const b = within(row).getByRole('button', { name: label })
      expect(b.getAttribute('aria-label')).toBe(label)
      expect(b.hasAttribute('title')).toBe(false)
      expect(b.classList.contains('danger')).toBe(label === 'Delete')
    }
    for (const label of ['New den', 'Open Knoll', 'Settings', 'Jobs: 1 running · 2 queued']) {
      const b = screen.getByRole('button', { name: label })
      expect(b.getAttribute('aria-label')).toBe(label)
      expect(b.hasAttribute('title')).toBe(false)
    }
  })
})

describe('notch jobs button', () => {
  it('shows the label and the active count, and is muted when no job runs', () => {
    setup()
    set(notch())
    const b = screen.getByRole('button', { name: 'Jobs: 1 running · 2 queued' })
    expect(b.textContent).toBe('Jobs3')
    expect(b.getAttribute('aria-label')).toBe('Jobs: 1 running · 2 queued')
    expect(b.classList.contains('active')).toBe(true)

    set(notch({ jobs: { running: 0, queued: 0 } }))
    const idle = screen.getByRole('button', { name: 'Jobs: 0 running · 0 queued' })
    expect(idle.textContent).toBe('Jobs0')
    expect(idle.classList.contains('active')).toBe(false)
  })
})

describe('notch actions', () => {
  const row = (name: string) => screen.getByText(name).closest('.notch-row') as HTMLElement

  it('asks before delete, takes the keyboard only while asking, and deletes after confirm', async () => {
    const calls = setup({ 'DELETE /api/v1/nodes/n1/api/v1/dens/b2': () => new Response(null, { status: 204 }) })
    set(notch())
    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Delete' }))
    expect(posted).toContainEqual({ type: 'focus', on: true })
    expect(screen.getByText('Delete api-tests?')).toBeTruthy()
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(posted.at(-1)).toEqual({ type: 'focus', on: false })
    expect(screen.queryByText('Delete api-tests?')).toBeNull()

    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Delete' }))
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(posted.at(-1)).toEqual({ type: 'focus', on: false })
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)

    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Delete' }))
    const confirmRow = screen.getByText('Delete api-tests?').closest('.notch-row') as HTMLElement
    fireEvent.click(within(confirmRow).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(posted.at(-1)).toEqual({ type: 'refresh' }))
    expect(calls.filter((c) => c.method === 'DELETE').map((c) => c.path)).toEqual(['/api/v1/nodes/n1/api/v1/dens/b2'])
    expect(posted.filter((m) => m.type === 'focus')).toEqual([
      { type: 'focus', on: true },
      { type: 'focus', on: false },
      { type: 'focus', on: true },
      { type: 'focus', on: false },
      { type: 'focus', on: true },
      { type: 'focus', on: false },
    ])
  })

  it('closes the confirm on collapse', () => {
    setup()
    set(notch({ previews: false }))
    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Delete' }))
    set(notch({ previews: false, expanded: false }))
    expect(posted.at(-1)).toEqual({ type: 'focus', on: false })
    set(notch({ previews: false }))
    expect(screen.queryByText('Delete api-tests?')).toBeNull()
  })

  it('restarts with stop, then start', async () => {
    const calls = setup({
      'POST /api/v1/nodes/n1/api/v1/dens/b2/stop': () => json(200, {}),
      'POST /api/v1/nodes/n1/api/v1/dens/b2/start': () => json(200, {}),
    })
    set(notch({ previews: false }))
    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Restart' }))
    await waitFor(() => expect(posted.at(-1)).toEqual({ type: 'refresh' }))
    expect(calls.filter((c) => c.method === 'POST').map((c) => `${c.method} ${c.path}`)).toEqual([
      'POST /api/v1/nodes/n1/api/v1/dens/b2/stop',
      'POST /api/v1/nodes/n1/api/v1/dens/b2/start',
    ])
  })

  it('stops a den while it restarts, and starts it no more', async () => {
    let answer!: (r: Response) => void
    const first = new Promise<Response>((done) => (answer = done))
    let stops = 0
    const calls = setup({
      'POST /api/v1/nodes/n1/api/v1/dens/b2/stop': () => (stops++ === 0 ? first : json(200, {})),
      'POST /api/v1/nodes/n1/api/v1/dens/b2/start': () => json(200, {}),
    })
    set(notch({ previews: false }))
    const button = (name: string) => within(row('api-tests')).getByRole('button', { name }) as HTMLButtonElement
    fireEvent.click(button('Restart'))
    await waitFor(() => expect(button('Restart').disabled).toBe(true))
    expect(button('Delete').disabled).toBe(false)
    fireEvent.click(button('Stop'))
    await waitFor(() => expect(stops).toBe(2))
    answer(json(200, {}))
    await waitFor(() => expect(button('Restart').disabled).toBe(false))
    expect(calls.filter((c) => c.path.endsWith('/start'))).toHaveLength(0)
  })

  it('marks a den with delete_on_stop, asks before its Stop, and restarts it with one call', async () => {
    const calls = setup({
      'POST /api/v1/nodes/n1/api/v1/dens/b2/stop': () => json(200, { deleted: true }),
      'POST /api/v1/nodes/n1/api/v1/dens/b2/restart': () => json(200, {}),
    })
    set(notch({ previews: false, items: [ITEMS[0], { ...ITEMS[1], delete_on_stop: true }] }))
    expect(within(row('api-tests')).getByLabelText('Temporary').getAttribute('title')).toContain('deleted with its files when it stops')
    expect(within(row('design-review')).queryByLabelText('Temporary')).toBeNull()

    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Restart' }))
    await waitFor(() => expect(posted.at(-1)).toEqual({ type: 'refresh' }))
    expect(calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/api/v1/nodes/n1/api/v1/dens/b2/restart'])

    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Stop' }))
    expect(posted).toContainEqual({ type: 'focus', on: true })
    expect(screen.getByText('api-tests is deleted when it stops. Stop?')).toBeTruthy()
    expect(calls.filter((c) => c.path.endsWith('/stop'))).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Stop and delete' }))
    await waitFor(() => expect(calls.filter((c) => c.path.endsWith('/stop')).map((c) => c.path)).toEqual(['/api/v1/nodes/n1/api/v1/dens/b2/stop']))
  })

  it('marks rows with a node recording or a running local recording', async () => {
    const calls = setup({
      'GET /api/v1/local/recordings': () =>
        json(200, [
          { id: 'rec_1', where: 'local', den_id: 'b3', den_name: 'browser-agent', state: 'running', path: '/x.mp4', parts: [], audio: false, bytes: 0, duration_sec: 0, started_at: '2026-10-31T10:00:00Z' },
          { id: 'rec_2', where: 'local', den_id: 'b2', den_name: 'api-tests', state: 'done', path: '/y.mp4', parts: [], audio: false, bytes: 0, duration_sec: 0, started_at: '2026-10-31T09:00:00Z' },
        ]),
    })
    set(notch({ previews: false, items: [item({ recording: true }), ITEMS[1], ITEMS[2]] }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/local/recordings')).toBe(true))
    await waitFor(() => expect(within(row('browser-agent')).queryByText('REC')).toBeTruthy())
    expect(within(row('design-review')).getByText('REC')).toBeTruthy()
    expect(within(row('api-tests')).queryByText('REC')).toBeNull()
  })

  it('shows an action error in the row', async () => {
    setup({
      'POST /api/v1/nodes/n1/api/v1/dens/b2/stop': () =>
        json(409, { error: { code: 'conflict', message: 'The den is busy.' } }),
    })
    set(notch({ previews: false }))
    fireEvent.click(within(row('api-tests')).getByRole('button', { name: 'Stop' }))
    expect(await screen.findByText('The den is busy.')).toBeTruthy()
  })

  it('posts the open paths', () => {
    setup()
    set(notch({ previews: false }))
    const opens = () => posted.flatMap((m) => (m.type === 'open' ? [m.path] : []))
    fireEvent.click(within(row('browser-agent')).getByRole('button', { name: 'Open' }))
    fireEvent.click(screen.getByText('api-tests'))
    fireEvent.click(screen.getByRole('button', { name: '+2 more' }))
    fireEvent.click(screen.getByRole('button', { name: 'New den' }))
    fireEvent.click(screen.getByRole('button', { name: 'Open Knoll' }))
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    fireEvent.click(screen.getByRole('button', { name: 'Jobs: 1 running · 2 queued' }))
    expect(opens()).toEqual([
      '/nodes/n%202/dens/b3',
      '/nodes/n1/dens/b2',
      '/dens',
      '/dens?new=1',
      '/',
      '/settings',
      '/dens?jobs=1',
    ])
  })
})
