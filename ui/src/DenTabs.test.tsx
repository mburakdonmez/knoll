import { useEffect } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
// App loads this page lazily: load it before the tests, not in the wait of the first one.
import './pages/DenPage'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Den, NodeSummary, Settings } from './api/types'
import { json, mockFetch, nodeEngine, type Routes } from './test/helpers'

// Count the mounts and unmounts of the live views: a remount drops their connection.
const live = vi.hoisted(() => ({ mounts: [] as string[], unmounts: [] as string[] }))
function useLive(name: string) {
  useEffect(() => {
    live.mounts.push(name)
    return () => void live.unmounts.push(name)
  }, [name])
}
vi.mock('./pages/den/VncViewer', () => ({
  VncViewer: function Vnc() {
    useLive('display')
    return <div>live display</div>
  },
}))
// The real TerminalView, on an xterm that has only what jsdom can do. As the real one, it takes the
// focus with a text area, and it cannot take it in a hidden panel.
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80
    rows = 24
    options = {}
    private input = document.createElement('textarea')
    constructor() {
      live.mounts.push('terminal')
      this.input.setAttribute('aria-label', 'Terminal input')
    }
    open(host: HTMLElement) {
      host.append(this.input)
    }
    focus() {
      if (!this.input.closest('[hidden]')) this.input.focus()
    }
    dispose() {
      live.unmounts.push('terminal')
      this.input.remove()
    }
    loadAddon() {}
    write() {}
    onData = () => ({ dispose() {} })
    onBinary = () => ({ dispose() {} })
    onResize = () => ({ dispose() {} })
  },
}))
vi.mock('@xterm/addon-fit', () => ({ FitAddon: class { fit() {} } }))

let sockets: FakeSocket[] = []
class FakeSocket {
  static OPEN = 1
  readyState = 0
  onopen: (() => void) | null = null
  onclose: ((e: { reason: string }) => void) | null = null
  readonly url: string
  constructor(url: string) {
    this.url = url
    sockets.push(this)
  }
  send() {}
  close() {
    this.readyState = 3
  }
}
/** The connections of the terminals open: later than the render, as on a real network. */
const connect = () =>
  act(() => {
    expect(sockets.length).toBeGreaterThan(0)
    for (const s of sockets) {
      s.readyState = FakeSocket.OPEN
      s.onopen?.()
    }
  })

const REMOTE_REF = 'me@relay.test:t1:n9'
const node = (ref: string): NodeSummary => ({
  id: ref === 'n1' ? 'n1' : 'n9',
  ref,
  name: 'studio',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: ref === 'n1',
  via: ref === 'n1' ? 'local' : 'relay',
  dens: { running: 1, total: 1 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  api_features: ['record', 'activity', 'ports'],
})

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }

function open(path: string, over: Partial<Den> = {}, ref = 'n1', routes: Routes = {}) {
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
    ports: [3000, 8080],
    created_at: '2026-10-30T10:00:00Z',
    ...over,
  }
  const n = node(ref)
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, [n]),
    'GET /api/v1/dens': () => json(200, { dens: [{ den, node_ref: ref, node_id: n.id, node_name: n.name, via: n.via }], errors: [] }),
    [`GET /api/v1/nodes/${encodeURIComponent(ref)}/api/v1/dens/b1`]: () => json(200, den),
    'GET /api/v1/nodes/n1/api/v1/dens/b2': () => json(200, { ...den, id: 'b2', name: 'other' }),
    ...routes,
  })
  render(<App />)
}

const path = () => window.location.pathname
const tab = (name: string) => screen.getByRole('tab', { name })
/** Waits for the den page, then gives the names of the selected tabs. */
const selected = async () => {
  await screen.findByRole('tablist', { name: 'Den views' })
  return screen.getAllByRole('tab', { selected: true }).map((t) => t.textContent)
}
const waitSelected = (name: string) => waitFor(() => expect(tab(name).getAttribute('aria-selected')).toBe('true'))
const back = () => act(() => window.history.back())
const terminal = () => screen.findByLabelText('Terminal input')

beforeEach(() => {
  live.mounts = []
  live.unmounts = []
  sockets = []
  vi.stubGlobal('WebSocket', FakeSocket)
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  sessionStorage.clear()
  localStorage.clear()
  window.history.replaceState(null, '', '/')
})

describe('the tab of the den page is in the address', () => {
  it.each([
    ['a local node', 'n1', '/dens/n1/b1/ports'],
    ['a node of a relay', REMOTE_REF, '/dens/me%40relay.test%3At1%3An9/b1/ports'],
  ])('opens the Ports tab for %s', async (_, ref, url) => {
    open(url, {}, ref)
    expect(await selected()).toEqual(['Ports'])
    expect(document.getElementById('panel-ports')!.hidden).toBe(false)
    expect(path()).toBe(url)
    // Only the asked tab opens: no display connection starts behind it.
    expect(live.mounts).toEqual([])
  })

  it.each([
    ['no tab', '/dens/n1/b1', 'desktop', 'Display'],
    ['an unknown tab', '/dens/n1/b1/nope', 'desktop', 'Display'],
    ['a tab that a shell den does not have', '/dens/n1/b1/recordings', 'shell', 'Terminal'],
  ] as const)('shows the first tab for %s', async (_, url, kind, first) => {
    open(url, { kind })
    expect(await selected()).toEqual([first])
    await waitFor(() => expect(live.mounts).toEqual([first.toLowerCase()]))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('keeps the old den address working', async () => {
    open('/nodes/n1/dens/b1')
    expect(await selected()).toEqual(['Display'])
    expect(path()).toBe('/dens/n1/b1')
  })

  it('adds a history entry for a tab click, and Back returns to the tab before', async () => {
    open('/dens/n1/b1')
    await selected()
    fireEvent.click(tab('Ports'))
    expect(path()).toBe('/dens/n1/b1/ports')
    expect(await selected()).toEqual(['Ports'])
    fireEvent.click(tab('Logs'))
    expect(path()).toBe('/dens/n1/b1/logs')
    back()
    await waitSelected('Ports')
    expect(path()).toBe('/dens/n1/b1/ports')
    back()
    await waitSelected('Display')
    expect(path()).toBe('/dens/n1/b1')
  })

  it('adds no history entry for a click on the selected tab', async () => {
    open('/dens/n1/b1')
    await selected()
    // Not history.length: it also counts the forward entries that the test before left.
    const push = vi.spyOn(window.history, 'pushState')
    fireEvent.click(tab('Display'))
    expect(push).not.toHaveBeenCalled()
    expect(path()).toBe('/dens/n1/b1')
    fireEvent.click(tab('Ports'))
    fireEvent.click(tab('Ports'))
    expect(push).toHaveBeenCalledTimes(1)
    expect(path()).toBe('/dens/n1/b1/ports')
  })

  it('moves with the keys, and the focus stays on the selected tab, also after Back', async () => {
    open('/dens/n1/b1')
    await selected()
    tab('Display').focus()
    for (const [key, name, segment] of [
      ['ArrowRight', 'Terminal', 'terminal'],
      ['ArrowLeft', 'Display', 'display'],
      ['End', 'Usage', 'usage'],
      ['Home', 'Display', 'display'],
    ]) {
      fireEvent.keyDown(document.activeElement!, { key })
      expect(path()).toBe(`/dens/n1/b1/${segment}`)
      expect(await selected()).toEqual([name])
      expect(document.activeElement).toBe(tab(name))
      if (name === 'Terminal') {
        connect()
        expect(document.activeElement).toBe(tab(name))
      }
    }
    back()
    await waitSelected('Usage')
    expect(document.activeElement).toBe(tab('Usage'))
  })

  it.each(['metaKey', 'ctrlKey', 'altKey', 'shiftKey'])('leaves the keys with %s to the browser', async (modifier) => {
    open('/dens/n1/b1/ports')
    await selected()
    tab('Ports').focus()
    const push = vi.spyOn(window.history, 'pushState')
    for (const key of ['ArrowLeft', 'ArrowRight', 'Home', 'End']) {
      // True: nothing called preventDefault.
      expect(fireEvent.keyDown(tab('Ports'), { key, [modifier]: true })).toBe(true)
    }
    expect(push).not.toHaveBeenCalled()
    expect(await selected()).toEqual(['Ports'])
  })

  it('focuses the terminal on a page load that shows it', async () => {
    open('/dens/n1/b1/terminal')
    const input = await terminal()
    expect(document.activeElement).toBe(input)
    input.blur()
    connect()
    expect(document.activeElement).toBe(input)
  })

  it('focuses the terminal on a click on its tab, also when a key selected the tab before', async () => {
    open('/dens/n1/b1')
    await selected()
    fireEvent.click(tab('Terminal'))
    const input = await terminal()
    expect(document.activeElement).toBe(input)
    connect()
    fireEvent.click(tab('Logs'))
    tab('Logs').focus()
    fireEvent.keyDown(tab('Logs'), { key: 'Home' })
    fireEvent.keyDown(tab('Display'), { key: 'ArrowRight' })
    expect(document.activeElement).toBe(tab('Terminal'))
    fireEvent.click(tab('Terminal'))
    expect(document.activeElement).toBe(input)
    // Again on the selected tab, after the focus went to the tab.
    tab('Terminal').focus()
    fireEvent.click(tab('Terminal'))
    expect(document.activeElement).toBe(input)
  })

  it('focuses the terminal after Reconnect, also when a key selected the tab', async () => {
    open('/dens/n1/b1')
    await selected()
    tab('Display').focus()
    fireEvent.keyDown(tab('Display'), { key: 'ArrowRight' })
    await terminal()
    act(() => sockets[0].onclose?.({ reason: '' }))
    fireEvent.click(screen.getByRole('button', { name: 'Reconnect' }))
    const input = await terminal()
    connect()
    expect(document.activeElement).toBe(input)
  })

  it('does not focus the terminal after Back or Forward', async () => {
    open('/dens/n1/b1')
    await selected()
    fireEvent.click(tab('Terminal'))
    const input = await terminal()
    fireEvent.click(tab('Ports'))
    const del = screen.getByRole('button', { name: 'Delete' })
    del.focus()
    back()
    await waitSelected('Terminal')
    connect()
    expect(document.activeElement).toBe(del)
    // The click that opened Terminal is over: Back to Display, then Forward, is not a click.
    back()
    await waitSelected('Display')
    act(() => window.history.forward())
    await waitSelected('Terminal')
    connect()
    expect(document.activeElement).not.toBe(input)
  })

  it('does not focus the terminal when Back opens the den page again', async () => {
    open('/dens/n1/b1', { kind: 'shell' })
    const before = await terminal()
    expect(document.activeElement).toBe(before)
    fireEvent.click(within(screen.getByRole('navigation', { name: 'Breadcrumb' })).getByRole('link', { name: 'Dens' }))
    await screen.findByTestId('den-row')
    back()
    const input = await terminal()
    connect()
    expect(document.activeElement).not.toBe(input)
  })

  it('opens a new page for another den: no dialog, tab or terminal of the den before', async () => {
    open('/dens/n1/b1/terminal')
    await terminal()
    fireEvent.click(tab('Logs'))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await screen.findByRole('dialog', { name: 'Delete den' })
    act(() => window.history.pushState(null, '', '/dens/n1/b2/ports'))
    expect(await screen.findByRole('heading', { name: /other/, level: 1 })).toBeTruthy()
    expect(await selected()).toEqual(['Ports'])
    expect(screen.queryByRole('dialog', { name: 'Delete den' })).toBeNull()
    expect(live).toEqual({ mounts: ['terminal'], unmounts: ['terminal'] })
    expect(sockets.map((s) => new URL(s.url).pathname)).toEqual(['/api/v1/nodes/n1/api/v1/dens/b1/terminal'])
  })

  it('scrolls the tab strip to the selected tab, on load and after a change', async () => {
    // jsdom has no layout: a strip of 360 px, and tabs of 90 px that move with its scroll position.
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const strip = this.closest('[role=tablist]')
      if (!strip) return new DOMRect()
      if (this === strip) return new DOMRect(15, 0, 360, 40)
      return new DOMRect(15 + 90 * [...strip.children].indexOf(this) - strip.scrollLeft, 0, 90, 40)
    })
    open('/dens/n1/b1/ports')
    await selected()
    const strip = screen.getByRole('tablist', { name: 'Den views' })
    // Ports is the tab at 540 to 630.
    await waitFor(() => expect(strip.scrollLeft).toBe(270))
    // In view: the strip stays.
    fireEvent.click(tab('Activity'))
    expect(strip.scrollLeft).toBe(270)
    fireEvent.click(tab('Terminal'))
    expect(strip.scrollLeft).toBe(90)
    back()
    await waitSelected('Activity')
    expect(strip.scrollLeft).toBe(90)
    fireEvent.click(tab('Usage'))
    expect(strip.scrollLeft).toBe(450)
    back()
    await waitSelected('Activity')
    expect(strip.scrollLeft).toBe(360)
  })

  it('does not move the focus into the tabs from another place', async () => {
    open('/dens/n1/b1')
    await selected()
    fireEvent.click(tab('Ports'))
    const del = screen.getByRole('button', { name: 'Delete' })
    del.focus()
    back()
    await waitSelected('Display')
    expect(document.activeElement).toBe(del)
  })

  it('keeps the live views and an open dialog across tab changes', async () => {
    open('/dens/n1/b1')
    expect(await screen.findByText('live display')).toBeTruthy()
    fireEvent.click(tab('Terminal'))
    await terminal()
    fireEvent.click(tab('Ports'))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = await screen.findByRole('dialog', { name: 'Delete den' })
    back()
    await waitSelected('Terminal')
    expect(path()).toBe('/dens/n1/b1/terminal')
    expect(screen.getByRole('dialog', { name: 'Delete den' })).toBe(dialog)
    expect(live).toEqual({ mounts: ['display', 'terminal'], unmounts: [] })
  })

  it('keeps the terminal of a relay address with a plain "@" and ":" across tab changes', async () => {
    const typed = `/dens/${REMOTE_REF}/b1/terminal`
    open(typed, {}, REMOTE_REF)
    await terminal()
    connect()
    expect(path()).toBe(typed)
    fireEvent.click(tab('Logs'))
    await waitSelected('Logs')
    // The tab link has the encoded form of the same node ref.
    expect(path()).toBe('/dens/me%40relay.test%3At1%3An9/b1/logs')
    expect(live).toEqual({ mounts: ['terminal'], unmounts: [] })
    back()
    await waitSelected('Terminal')
    expect(path()).toBe(typed)
    expect(live).toEqual({ mounts: ['terminal'], unmounts: [] })
    expect(sockets.map((s) => s.readyState)).toEqual([FakeSocket.OPEN])
  })

  it('opens the secret picker with ?use= on a tab address', async () => {
    open('/dens/n1/b1/ports?use=file')
    expect(await selected()).toEqual(['Ports'])
    expect(await screen.findByRole('dialog', { name: /secret/i })).toBeTruthy()
  })

  it('opens Recordings from a session of the Activity tab with a history entry', async () => {
    const B = '/api/v1/nodes/n1/api/v1/dens/b1'
    const settings = { mode: 'basic', basic_retention_days: 30, basic_max_mb: 50, detailed_retention_days: 7, detailed_max_mb: 1024 }
    open('/dens/n1/b1/activity', {}, 'n1', {
      [`GET ${B}/activity/status`]: () =>
        json(200, {
          den: 'b1', settings, defaults: settings, capturing: false, basic_bytes: 0, detailed_bytes: 0, events: 1, latest: 1, disk_free_pct: 60,
          estimate: { desktop_mb_per_hour: 12, terminal_mb_per_hour: 0.4 },
        }),
      [`GET ${B}/activity`]: (_init, url) =>
        json(200, {
          latest: 1,
          events: url.searchParams.get('after')
            ? []
            : [
                {
                  seq: 1, time: '2026-11-02T10:00:00.000Z', den: 'b1', group: 'display', action: 'display.open', session: 's1',
                  actor: { kind: 'local', label: 'CLI (local)' }, via: 'local', result: 'ok', text: 'Opened the display', hash: 'h',
                },
              ],
        }),
      [`GET ${B}/recordings`]: () =>
        json(200, [
          {
            id: 'rec_1', where: 'node', den_id: 'b1', den_name: 'dev', state: 'done', path: '/rec/dev/one.mp4', parts: [], audio: false, bytes: 1,
            duration_sec: 60, started_at: '2026-11-02T09:59:30Z', ended_at: '2026-11-02T10:00:30Z',
          },
        ]),
    })
    // By text: a role query over this full page is slow, and on a busy machine it uses up the wait.
    fireEvent.click(await screen.findByText('Open session'))
    fireEvent.click(await screen.findByText('Open recordings'))
    await waitSelected('Recordings')
    expect(path()).toBe('/dens/n1/b1/recordings')
    back()
    await waitSelected('Activity')
  })
})

describe('the ports badge of the dens list', () => {
  it('opens the Ports tab of the den, and Back returns to the list', async () => {
    open('/dens')
    fireEvent.click(await screen.findByRole('link', { name: '2 forwarded ports of dev' }))
    expect(path()).toBe('/dens/n1/b1/ports')
    expect(await selected()).toEqual(['Ports'])
    back()
    expect(await screen.findByRole('heading', { name: 'Dens', level: 1 })).toBeTruthy()
  })

  it.each([{ metaKey: true }, { ctrlKey: true }])('leaves %o clicks to the browser, for a new tab', async (keys) => {
    open('/dens')
    const badge = await screen.findByRole('link', { name: '2 forwarded ports of dev' })
    // jsdom does not open tabs: it only matters that the app did not take the click.
    let taken: boolean | undefined
    const last = (e: MouseEvent) => {
      taken = e.defaultPrevented
      e.preventDefault()
    }
    window.addEventListener('click', last, { once: true })
    fireEvent.click(badge, keys)
    expect(taken).toBe(false)
    expect(path()).toBe('/dens')
  })

  it('links to the encoded node ref of a relay, also in the list of the node page', async () => {
    const url = '/dens/me%40relay.test%3At1%3An9/b1/ports'
    open('/nodes/me%40relay.test%3At1%3An9', { ports: [8080] }, REMOTE_REF)
    const badge = await screen.findByRole('link', { name: '1 forwarded port of dev' })
    expect(badge.getAttribute('href')).toBe(url)
    fireEvent.click(badge)
    expect(await selected()).toEqual(['Ports'])
  })

  it('shows no badge for a den without ports', async () => {
    open('/dens', { ports: [] })
    const row = await screen.findByTestId('den-row')
    expect(within(row).queryByRole('link', { name: /forwarded port/ })).toBeNull()
    expect(row.querySelector('.port-badge')).toBeNull()
  })
})
