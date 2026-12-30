import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiClient } from '../../../api/client'
import type { FileEntry } from '../../../api/fs'
import { AppContext } from '../../../app-context'
import { json } from '../../../test/helpers'
import { SHELL_KEY } from '../../../lib/shell'
import { FilesPanel } from '../FilesPanel'

const API = '/api/v1/nodes/n1/api/v1/dens/b1'

interface Call {
  method: string
  /** Path after the den prefix, for example "/fs/list". */
  path: string
  query: URLSearchParams
  body: unknown
  headers: Headers
}
type Route = (c: Call) => Response | Promise<Response>

const entry = (name: string, over: Partial<FileEntry> = {}): FileEntry => ({
  name,
  type: 'file',
  size: 10,
  mode: '0644',
  uid: 1000,
  gid: 1000,
  user: 'knoll',
  mtime: '2026-10-30T10:00:00Z',
  ...over,
})

const ENTRIES: FileEntry[] = [
  entry('src', { type: 'dir', mode: '0755', size: 4096 }),
  entry('b.txt', { size: 2048 }),
  entry('a.txt', { size: 30 }),
  entry('.bashrc', { size: 5 }),
]

const listRoute: Route = (c) =>
  json(200, {
    path: c.query.get('path'),
    entries: c.query.get('hidden') === '1' ? ENTRIES : ENTRIES.filter((e) => !e.name.startsWith('.')),
  })

function mockApi(routes: Record<string, Route>) {
  const calls: Call[] = []
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://ui.test')
    const raw = init?.body
    const call: Call = {
      method: init?.method ?? 'GET',
      path: url.pathname.startsWith(API) ? url.pathname.slice(API.length) : url.pathname,
      query: url.searchParams,
      body: typeof raw === 'string' ? JSON.parse(raw) : raw,
      headers: new Headers(init?.headers),
    }
    calls.push(call)
    const route = routes[`${call.method} ${call.path}`]
    if (!route) return json(404, { error: { code: 'not_found', message: `no route ${call.method} ${call.path}` } })
    return route(call)
  })
  vi.stubGlobal('fetch', fn)
  return calls
}

function renderPanel(routes: Record<string, Route> = {}, { mayManage = true } = {}) {
  const calls = mockApi({ 'GET /fs/list': listRoute, ...routes })
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  const view = render(
    <AppContext.Provider value={state}>
      <FilesPanel nodeId="n1" denId="b1" mayUse mayManage={mayManage} />
    </AppContext.Provider>,
  )
  return { calls, view }
}

const row = (name: string) => document.querySelector<HTMLTableRowElement>(`tr[data-name="${CSS.escape(name)}"]`)
const rowNames = () => Array.from(document.querySelectorAll<HTMLTableRowElement>('tr[data-name]')).map((r) => r.dataset.name)
const selectedNames = () => Array.from(document.querySelectorAll<HTMLTableRowElement>('tr[aria-selected="true"]')).map((r) => r.dataset.name)
const lists = (calls: Call[]) => calls.filter((c) => c.path === '/fs/list')
const dialogOf = (testId: string) => screen.getByTestId(testId).closest('dialog') as HTMLElement

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('file browser listing', () => {
  it('lists /home/knoll with folders first and sorts by a column', async () => {
    const { calls } = renderPanel()
    await waitFor(() => expect(rowNames()).toEqual(['src', 'a.txt', 'b.txt']))
    expect(lists(calls)[0].query.get('path')).toBe('/home/knoll')
    expect(lists(calls)[0].query.has('as')).toBe(false)
    expect(within(row('a.txt')!).getByText('rw-r--r--')).toBeTruthy()
    expect(within(row('a.txt')!).getByText('knoll')).toBeTruthy()
    expect(within(row('b.txt')!).getByText('2.0 KB')).toBeTruthy()
    expect(within(row('src')!).getByText('rwxr-xr-x')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: /^Size/ }))
    expect(rowNames()).toEqual(['src', 'a.txt', 'b.txt'])
    fireEvent.click(screen.getByRole('button', { name: /^Size/ }))
    expect(rowNames()).toEqual(['src', 'b.txt', 'a.txt'])
    expect(screen.getByRole('columnheader', { name: /Size/ }).getAttribute('aria-sort')).toBe('descending')
  })

  it('filters the folder and shows hidden files on demand', async () => {
    const { calls } = renderPanel()
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.change(screen.getByTestId('fb-filter'), { target: { value: 'B.T' } })
    expect(rowNames()).toEqual(['b.txt'])
    fireEvent.change(screen.getByTestId('fb-filter'), { target: { value: '' } })

    const toggle = screen.getByTestId('fb-hidden')
    expect(toggle.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(toggle)
    await waitFor(() => expect(rowNames()).toContain('.bashrc'))
    expect(lists(calls).at(-1)!.query.get('hidden')).toBe('1')
    expect(toggle.getAttribute('aria-pressed')).toBe('true')
  })

  it('moves with the keyboard: arrows, Shift, Delete, F2, Enter and Backspace', async () => {
    const { calls } = renderPanel()
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    const grid = screen.getByRole('grid', { name: 'Files' })

    fireEvent.keyDown(grid, { key: 'ArrowDown' })
    expect(selectedNames()).toEqual(['src'])
    fireEvent.keyDown(grid, { key: 'ArrowDown' })
    fireEvent.keyDown(grid, { key: 'ArrowDown', shiftKey: true })
    expect(selectedNames()).toEqual(['a.txt', 'b.txt'])

    fireEvent.keyDown(grid, { key: 'Delete' })
    expect(within(screen.getByTestId('fb-delete-confirm')).getByText('2 items')).toBeTruthy()
    fireEvent.click(within(dialogOf('fb-delete-confirm')).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByTestId('fb-delete-confirm')).toBeNull())

    fireEvent.keyDown(grid, { key: 'a', ctrlKey: true })
    expect(selectedNames()).toEqual(['src', 'a.txt', 'b.txt'])
    fireEvent.keyDown(grid, { key: 'Escape' })
    expect(selectedNames()).toEqual([])

    // Alt+Home and AltGr are not for the list. fireEvent gives false after a preventDefault.
    for (const e of [{ key: 'Home' }, { key: 'a', ctrlKey: true }]) expect(fireEvent.keyDown(grid, { ...e, altKey: true })).toBe(true)
    expect(selectedNames()).toEqual([])
    fireEvent.keyDown(grid, { key: 'Home' })
    fireEvent.keyDown(grid, { key: 'F2' })
    const name = within(screen.getByTestId('fb-name-dialog')).getByRole('textbox') as HTMLInputElement
    expect(name.value).toBe('src')
    fireEvent.click(within(screen.getByTestId('fb-name-dialog')).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByTestId('fb-name-dialog')).toBeNull())

    fireEvent.keyDown(grid, { key: 'Enter' })
    await waitFor(() => expect(lists(calls).at(-1)!.query.get('path')).toBe('/home/knoll/src'))
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.keyDown(screen.getByRole('grid', { name: 'Files' }), { key: 'Backspace' })
    await waitFor(() => expect(lists(calls).at(-1)!.query.get('path')).toBe('/home/knoll'))
    // Up selects the folder it came from.
    await waitFor(() => expect(selectedNames()).toEqual(['src']))
  })
})

describe('file browser actions', () => {
  it('deletes the selection after the confirm', async () => {
    const { calls } = renderPanel({ 'POST /fs/delete': () => new Response(null, { status: 204 }) })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.click(row('b.txt')!)
    fireEvent.click(row('a.txt')!, { ctrlKey: true })
    expect(selectedNames()).toEqual(['a.txt', 'b.txt'])
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = dialogOf('fb-delete-confirm')
    expect(within(dialog).getByText('a.txt')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/fs/delete')).toBe(true))
    expect(calls.find((c) => c.path === '/fs/delete')!.body).toEqual({
      paths: ['/home/knoll/a.txt', '/home/knoll/b.txt'],
      recursive: true,
    })
    await waitFor(() => expect(screen.getByTestId('fb-notice').textContent).toBe('Deleted 2 items.'))
  })

  it('renames with fs/move and asks before it replaces', async () => {
    let moves = 0
    const { calls } = renderPanel({
      'POST /fs/move': (c) =>
        ++moves === 1
          ? json(409, { error: { code: 'conflict', message: 'c.txt exists', detail: 'exists' } })
          : json(200, { ...entry('c.txt'), path: (c.body as { to: string }).to }),
    })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.click(row('a.txt')!)
    fireEvent.keyDown(screen.getByRole('grid', { name: 'Files' }), { key: 'F2' })
    const form = screen.getByTestId('fb-name-dialog')
    fireEvent.change(within(form).getByRole('textbox'), { target: { value: 'c.txt' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Rename' }))

    const replace = await screen.findByTestId('fb-overwrite')
    expect(within(replace).getByText('/home/knoll/c.txt')).toBeTruthy()
    fireEvent.click(within(dialogOf('fb-overwrite')).getByRole('button', { name: 'Replace' }))
    await waitFor(() => expect(moves).toBe(2))
    const bodies = calls.filter((c) => c.path === '/fs/move').map((c) => c.body)
    expect(bodies).toEqual([
      { from: '/home/knoll/a.txt', to: '/home/knoll/c.txt' },
      { from: '/home/knoll/a.txt', to: '/home/knoll/c.txt', overwrite: true },
    ])
  })

  it('saves an edit with if_mtime and handles the conflict', async () => {
    let puts = 0
    const { calls } = renderPanel({
      'GET /files': () => new Response('hello', { status: 206, headers: { 'X-Knoll-Mtime': 'M1' } }),
      'PUT /files': () =>
        ++puts === 1
          ? json(412, { error: { code: 'conflict', message: 'the file changed', detail: 'modified' } })
          : new Response(null, { status: 204 }),
      'GET /fs/stat': () => json(200, { ...entry('a.txt', { size: 11, mtime: 'M2' }), path: '/home/knoll/a.txt' }),
    })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.doubleClick(row('a.txt')!)
    const preview = await screen.findByTestId('fb-preview')
    expect(await within(preview).findByText('hello')).toBeTruthy()
    const read = calls.find((c) => c.path === '/files')!
    expect(read.query.get('path')).toBe('/home/knoll/a.txt')
    expect(read.headers.get('Range')).toBe('bytes=0-1048575')

    fireEvent.click(within(preview).getByRole('button', { name: /Edit/ }))
    fireEvent.change(within(preview).getByRole('textbox', { name: 'File content' }), { target: { value: 'hello world' } })
    fireEvent.click(within(preview).getByRole('button', { name: 'Save' }))

    const conflict = await within(preview).findByTestId('fb-conflict')
    fireEvent.click(within(conflict).getByRole('button', { name: 'Overwrite' }))
    expect(await within(preview).findByText('Saved.')).toBeTruthy()

    const writes = calls.filter((c) => c.method === 'PUT' && c.path === '/files')
    expect(writes).toHaveLength(2)
    expect(writes[0].query.get('if_mtime')).toBe('M1')
    expect(writes[1].query.has('if_mtime')).toBe(false)
    expect(await (writes[1].body as Blob).text()).toBe('hello world')
    expect(calls.some((c) => c.path === '/fs/stat')).toBe(true)
    expect(within(preview).getByText('hello world')).toBeTruthy()
  })
})

class FakeXHR {
  static all: FakeXHR[] = []
  method = ''
  url = ''
  headers: Record<string, string> = {}
  body: unknown
  status = 0
  statusText = ''
  responseText = ''
  upload: { onprogress: ((e: { loaded: number }) => void) | null } = { onprogress: null }
  onload: (() => void) | null = null
  onerror: (() => void) | null = null
  onabort: (() => void) | null = null
  constructor() {
    FakeXHR.all.push(this)
  }
  open(method: string, url: string) {
    this.method = method
    this.url = url
  }
  setRequestHeader(k: string, v: string) {
    this.headers[k] = v
  }
  send(body: unknown) {
    this.body = body
  }
  abort() {
    this.onabort?.()
  }
  respond(status: number) {
    this.status = status
    this.onload?.()
  }
}

const fileEntry = (name: string) => ({
  name,
  isFile: true,
  isDirectory: false,
  file: (ok: (f: File) => void) => ok(new File([`data of ${name}`], name)),
})
const dirEntry = (name: string, children: unknown[]) => ({
  name,
  isFile: false,
  isDirectory: true,
  createReader: () => {
    let read = false
    return {
      readEntries: (ok: (e: unknown[]) => void) => {
        ok(read ? [] : children)
        read = true
      },
    }
  },
})

describe('file browser uploads', () => {
  it('uploads a dropped file and folder with XHR PUTs and makes empty folders', async () => {
    FakeXHR.all = []
    vi.stubGlobal('XMLHttpRequest', FakeXHR)
    const { calls } = renderPanel({ 'POST /fs/mkdir': (c) => json(200, { ...entry('empty', { type: 'dir' }), path: (c.body as { path: string }).path }) })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    const entries = [fileEntry('top.txt'), dirEntry('photos', [fileEntry('p.jpg'), dirEntry('empty', [])])]
    fireEvent.drop(screen.getByTestId('fb-drop-zone'), {
      dataTransfer: {
        types: ['Files'],
        files: [],
        items: entries.map((e) => ({ kind: 'file', webkitGetAsEntry: () => e })),
        getData: () => '',
      },
    })

    await waitFor(() => expect(FakeXHR.all).toHaveLength(2))
    const target = (x: FakeXHR) => new URL(x.url, 'http://ui.test')
    expect(FakeXHR.all.map((x) => x.method)).toEqual(['PUT', 'PUT'])
    expect(FakeXHR.all.map((x) => target(x).pathname)).toEqual([`${API}/files`, `${API}/files`])
    expect(FakeXHR.all.map((x) => target(x).searchParams.get('path'))).toEqual(['/home/knoll/top.txt', '/home/knoll/photos/p.jpg'])
    expect(FakeXHR.all[0].headers.Authorization).toBe('Bearer t')
    expect(FakeXHR.all[0].body).toBeInstanceOf(File)
    expect(calls.find((c) => c.path === '/fs/mkdir')!.body).toEqual({ path: '/home/knoll/photos/empty' })

    const tray = screen.getByTestId('fb-uploads')
    expect(within(tray).getAllByRole('progressbar').length).toBeGreaterThan(1)
    act(() => {
      FakeXHR.all[0].upload.onprogress?.({ loaded: 5 })
      for (const x of FakeXHR.all) x.respond(204)
    })
    await waitFor(() => expect(screen.getByTestId('fb-uploads-summary').textContent).toMatch(/^2 of 2 uploaded/))
  })
})

describe('file browser as root', () => {
  const denied: Route = (c) =>
    c.query.get('as') === 'root'
      ? listRoute(c)
      : json(403, { error: { code: 'forbidden', message: 'permission denied', detail: 'permission_denied' } })

  it('offers "Retry as root" on permission_denied and sends as=root', async () => {
    const { calls } = renderPanel({ 'GET /fs/list': denied })
    const note = await screen.findByTestId('fb-permission')
    const toggle = screen.getByTestId('fb-as-root')
    expect(toggle.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(within(note).getByRole('button', { name: /Retry as root/ }))
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    expect(lists(calls).at(-1)!.query.get('as')).toBe('root')
    expect(toggle.getAttribute('aria-pressed')).toBe('true')

    fireEvent.click(toggle)
    await waitFor(() => expect(screen.getByTestId('fb-permission')).toBeTruthy())
    expect(lists(calls).at(-1)!.query.has('as')).toBe(false)
  })

  it('hides the toggle and the retry without manage', async () => {
    renderPanel({ 'GET /fs/list': denied }, { mayManage: false })
    const note = await screen.findByTestId('fb-permission')
    expect(within(note).queryByRole('button')).toBeNull()
    expect(screen.queryByTestId('fb-as-root')).toBeNull()
  })
})

describe('file browser download in the desktop app', () => {
  afterEach(() => sessionStorage.removeItem(SHELL_KEY))

  // The webview of the app cannot save a browser download: the app asks where, and the hub writes the file.
  it('asks with the native dialog and has the hub write the file', async () => {
    sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' }))
    const { calls } = renderPanel({
      'POST /api/v1/desktop/save-dialog': () => json(200, { path: '/Users/me/Downloads/a.txt', canceled: false }),
      'POST /api/v1/local/file-downloads': () => json(200, { path: '/Users/me/Downloads/a.txt', bytes: 30 }),
    })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.click(row('a.txt')!)
    fireEvent.click(screen.getByRole('button', { name: 'Download' }))
    expect(await screen.findByText('Saved: /Users/me/Downloads/a.txt')).toBeTruthy()
    expect(calls.find((c) => c.path === '/api/v1/desktop/save-dialog')?.body).toMatchObject({ default_name: 'a.txt' })
    expect(calls.find((c) => c.path === '/api/v1/local/file-downloads')?.body).toEqual({
      node: 'n1',
      den: 'b1',
      paths: ['/home/knoll/a.txt'],
      path: '/Users/me/Downloads/a.txt',
    })
    expect(calls.some((c) => c.path === '/files')).toBe(false)
  })

  it('does nothing when the dialog is canceled', async () => {
    sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' }))
    const { calls } = renderPanel({ 'POST /api/v1/desktop/save-dialog': () => json(200, { path: '', canceled: true }) })
    await waitFor(() => expect(rowNames()).toHaveLength(3))
    fireEvent.click(row('a.txt')!)
    fireEvent.click(screen.getByRole('button', { name: 'Download' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/desktop/save-dialog')).toBe(true))
    expect(calls.some((c) => c.path === '/api/v1/local/file-downloads' || c.path === '/files')).toBe(false)
  })
})
