import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, FolderList, Recording } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch } from '../../test/helpers'
import { RecordDialog } from './RecordDialog'

const B = '/api/v1/nodes/n1/api/v1/dens/b1'
const DEFAULT = '/home/u/.knoll/recordings/dev'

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

const rec = (over: Partial<Recording> = {}): Recording => ({
  id: 'rec_000000000001',
  where: 'node',
  den_id: 'b1',
  den_name: 'dev',
  state: 'running',
  path: `${DEFAULT}/dev.mp4`,
  parts: [],
  audio: false,
  bytes: 0,
  duration_sec: 0,
  started_at: '2026-10-31T10:00:00Z',
  ...over,
})

const nodeFolders = (url: URL): FolderList =>
  url.searchParams.get('path')
    ? { path: url.searchParams.get('path')!, parent: '', roots: [], default: DEFAULT, folders: [] }
    : { path: '', roots: [DEFAULT, '/srv/rec'], default: DEFAULT, folders: [] }

function renderDialog(context: 'local' | 'relay' = 'local', b: Den = den) {
  const calls = mockFetch({
    [`GET ${B}/record/folders`]: (_init, url) => json(200, nodeFolders(url)),
    [`POST ${B}/recordings`]: () => json(201, rec()),
    'GET /api/v1/local/folders': () => json(200, { path: '', roots: ['/Users/u'], default: '/Users/u/Movies/Knoll', folders: null }),
    'POST /api/v1/local/recordings': () => json(201, rec({ where: 'local', node_ref: 'n1' })),
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  const onClose = vi.fn()
  const onStarted = vi.fn()
  render(
    <AppContext.Provider value={state}>
      <RecordDialog open nodeRef="n1" den={b} onClose={onClose} onStarted={onStarted} />
    </AppContext.Provider>,
  )
  return { calls, onClose, onStarted }
}

const posts = (calls: { method: string; path: string; body: unknown }[]) => calls.filter((c) => c.method === 'POST')

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('RecordDialog', () => {
  const options = () => Array.from((screen.getByLabelText('Resolution scale') as HTMLSelectElement).options).map((o) => o.text)

  it('shows the output size of each scale from the den display', () => {
    renderDialog('local', { ...den, display: { width: 1280, height: 800 } })
    expect(options()).toEqual(['100 % (1280×800)', '75 % (960×600)', '50 % (640×400)'])
    expect(screen.getByText('Smaller video: smaller file, less CPU.')).toBeTruthy()
  })

  it('rounds an odd display size down to even sides, as the node does', () => {
    renderDialog('local', { ...den, display: { width: 1366, height: 768 } })
    expect(options()).toEqual(['100 % (1366×768)', '75 % (1024×576)', '50 % (682×384)'])
  })

  it('shows the plain percent without a display size', () => {
    renderDialog()
    expect(options()).toEqual(['100 %', '75 %', '50 %'])
  })

  it('starts a node recording with the folder, name and options', async () => {
    const { calls, onClose, onStarted } = renderDialog()
    const picker = await screen.findByRole('group', { name: 'Folder on the node' })
    await waitFor(() => expect(within(picker).getByText(DEFAULT, { selector: '.folder-picker-value .mono' })).toBeTruthy())
    expect(screen.getByText('Keeps running when you log out or close Knoll.')).toBeTruthy()
    expect(screen.getByText('No audio: the desktop has no audio source.')).toBeTruthy()

    fireEvent.click(within(picker).getByRole('button', { name: /\/srv\/rec/ }))
    fireEvent.change(screen.getByLabelText('File name'), { target: { value: ' demo ' } })
    fireEvent.change(screen.getByLabelText('Format'), { target: { value: 'webm' } })
    fireEvent.change(screen.getByLabelText('Frame rate'), { target: { value: '10' } })
    fireEvent.change(screen.getByLabelText('Max duration (min)'), { target: { value: '5' } })
    fireEvent.change(screen.getByLabelText('Max size (MB)'), { target: { value: '100' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start recording' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(onStarted).toHaveBeenCalled()
    expect(posts(calls)).toEqual([
      {
        method: 'POST',
        path: `${B}/recordings`,
        body: { format: 'webm', fps: 10, scale: 1, max_duration_sec: 300, max_bytes: 100 * 1024 * 1024, dir: '/srv/rec', name: 'demo' },
      },
    ])
  })

  it('starts a local recording into the chosen folder of this machine', async () => {
    const { calls, onClose } = renderDialog()
    await screen.findByRole('group', { name: 'Folder on the node' })
    fireEvent.click(screen.getByRole('radio', { name: 'On this machine' }))
    expect(screen.getByText('Needs this machine on.')).toBeTruthy()
    const picker = await screen.findByRole('group', { name: 'Folder on this machine' })
    await waitFor(() => expect(within(picker).getByText('/Users/u/Movies/Knoll', { selector: '.folder-picker-value .mono' })).toBeTruthy())
    fireEvent.change(screen.getByLabelText('Resolution scale'), { target: { value: '0.5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start recording' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(posts(calls)).toEqual([
      {
        method: 'POST',
        path: '/api/v1/local/recordings',
        body: { node: 'n1', den: 'b1', format: 'mp4', fps: 15, scale: 0.5, path: '/Users/u/Movies/Knoll/' },
      },
    ])
  })

  it('goes to a typed folder without starting, then records into it', async () => {
    const { calls, onClose } = renderDialog()
    fireEvent.click(await screen.findByRole('radio', { name: 'On this machine' }))
    const picker = await screen.findByRole('group', { name: 'Folder on this machine' })
    fireEvent.change(within(picker).getByLabelText('Folder path'), { target: { value: '/tmp/rec' } })
    fireEvent.click(within(picker).getByRole('button', { name: 'Go' }))
    // A nested <form> submits natively in a browser and reloads the page.
    expect(picker.querySelector('form')).toBeNull()
    await waitFor(() => expect(within(picker).getByText('/tmp/rec', { selector: '.folder-picker-value .mono' })).toBeTruthy())
    expect(onClose).not.toHaveBeenCalled()
    expect(posts(calls)).toEqual([])

    fireEvent.click(screen.getByRole('button', { name: 'Start recording' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(posts(calls)).toEqual([
      { method: 'POST', path: '/api/v1/local/recordings', body: { node: 'n1', den: 'b1', format: 'mp4', fps: 15, scale: 1, path: '/tmp/rec/' } },
    ])
  })

  it('names the local choice "In this browser" on a relay', async () => {
    renderDialog('relay')
    fireEvent.click(await screen.findByRole('radio', { name: 'In this browser' }))
    expect(screen.getByText('Keep this tab open.')).toBeTruthy()
    expect(screen.queryByRole('group', { name: 'Folder on this machine' })).toBeNull()
  })

  it('does not start with a frame rate out of range', async () => {
    const { calls } = renderDialog()
    fireEvent.change(await screen.findByLabelText('Frame rate'), { target: { value: '60' } })
    expect(screen.getByText('Set a frame rate from 1 to 30.')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Start recording' }) as HTMLButtonElement).disabled).toBe(true)
    expect(posts(calls)).toEqual([])
  })
})
