import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import './pages/DenPage'
import './pages/ScreenPage'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Den } from './api/types'
import { App } from './App'
import { json, mockFetch } from './test/helpers'
import { accept, stubMicrophone } from './test/microphone'
import { FakeSocket, lastSocket } from './test/sound'

class FakeRFB extends EventTarget {
  disconnect() {}
  sendCredentials() {}
}
vi.mock('@novnc/novnc', () => ({ default: FakeRFB }))

const den = { id: 'b1', name: 'dev', node_id: 'n1', kind: 'desktop', engine: 'docker', isolation: 'runc', image: 'x', state: 'running', resources: {}, ports: [], created_at: '2026-10-30T10:00:00Z', allowed: ['view', 'use'] } as unknown as Den
const features = ['audio', 'microphone', 'fs']
const file = (name: string, type: string) => ({ name, type, size: 5, mode: '0644', uid: 1000, gid: 1000, user: 'knoll', mtime: '2026-10-30T10:00:00Z' })
let session = true
/** Ends the copy of a file: its name exists in the target folder. */
let nameExists = () => {}

/** The app on a path, with the microphone on. */
async function speak(context: 'local' | 'relay', path: string) {
  const computer = stubMicrophone([{ id: 'a1', label: 'Built-in' }])
  if (context === 'local') sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const team = { id: 't', name: 'T', role: 'member' }
  const may = (body: unknown) => () => (session ? json(200, body) : json(401, { error: { code: 'unauthorized', message: 'no' } }))
  mockFetch({
    'GET /api/v1/me': may(context === 'local' ? { context, version: 't' } : { context, version: '0.3.4', user: { id: 'u', email: 'a@example.com', name: 'A' }, teams: [team], team }),
    'GET /api/v1/settings': may({ node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }),
    'GET /api/v1/nodes': may([{ id: 'n1', ref: 'n1', name: 'studio', local: context === 'local', online: true, ready: true, via: context, images: [], api_features: features }]),
    'GET /api/v1/nodes/n1/api/v1/dens/b1': may(den),
    'GET /api/v1/nodes/n1/api/v1/dens/b1/fs/list': () => json(200, { path: '/home/knoll', entries: [file('a.txt', 'file'), file('src', 'dir')] }),
    'GET /api/v1/nodes/n1/api/v1/dens/b1/files': () => new Response('hello', { status: 206, headers: { 'X-Knoll-Mtime': 'M1' } }),
    'POST /api/v1/nodes/n1/api/v1/dens/b1/fs/copy': () =>
      new Promise<Response>((done) => {
        nameExists = () => done(json(409, { error: { code: 'conflict', message: 'exists', detail: 'exists' } }))
      }),
    'GET /api/v1/dens': may({ dens: [], errors: [] }),
    ...(context === 'relay' && {
      'GET /api/v1/relay/info': () => json(200, { name: 'relay', version: '0.3.4', signup: 'closed', plans: { enabled: false }, email_login: false, device_login: true, api_features: features }),
    }),
  })
  render(<App />)
  if (path.endsWith('/logs')) fireEvent.click(await screen.findByRole('tab', { name: 'Display' }))
  const start = await screen.findByRole<HTMLButtonElement>('button', { name: 'Turn on the microphone', hidden: true })
  await waitFor(() => expect(start.disabled).toBe(false))
  fireEvent.click(start)
  await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
  act(() => accept())
  await screen.findByText('Microphone on')
  return computer
}
const reason = () => document.querySelector('.mic-sign[role="alert"]')?.textContent

describe('the microphone in the app', () => {
  beforeEach(() => {
    session = true
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    sessionStorage.clear()
  })

  it.each([
    ['local', '/dens/n1/b1/display', 'Open Knoll from the desktop app'],
    ['relay', '/dens/n1/b1/screen', /Sign in/],
  ] as const)('says why it is off after the end of the session (%s)', async (context, path, title) => {
    const computer = await speak(context, path)
    session = false
    act(() => void document.dispatchEvent(new Event('visibilitychange'))) // the page asks at once
    await screen.findByRole('heading', { name: title })
    await waitFor(() => expect(computer.open()).toEqual([]))
    expect(lastSocket().closed).toBe(true)
    expect(reason()).toContain('Microphone off. Your session ended.')
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(reason()).toBeUndefined()
  })

  it('says nothing about a microphone after the end of a session without one', async () => {
    await speak('local', '/dens/n1/b1/display')
    fireEvent.click(screen.getByRole('button', { name: 'Turn off' }))
    session = false
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    await screen.findByRole('heading', { name: 'Open Knoll from the desktop app' })
    expect(document.querySelector('.mic-sign')).toBeNull()
  })

  const sign = () => document.querySelector('.mic-sign')!
  const openDialog = () => document.querySelector('dialog[open]')
  const tab = (name: string) => fireEvent.click(screen.getByRole('tab', { name }))
  const row = (name: string) =>
    waitFor(() => {
      const r = document.querySelector(`tr[data-name="${name}"]`)
      expect(r).not.toBeNull()
      return r!
    })

  it('shows the sign after Back while a dialog of the display is open', async () => {
    const computer = await speak('local', '/dens/n1/b1/logs')
    fireEvent.click(screen.getByRole('button', { name: 'Clipboard…', hidden: true }))
    await waitFor(() => expect(sign().closest('dialog')).not.toBeNull())
    act(() => window.history.back())
    await waitFor(() => expect(sign().parentElement).toBe(document.body))
    expect(openDialog()).toBeNull()
    expect(computer.open()).toEqual(['Built-in'])
  })

  it('shows the sign after Back while a file has text that is not saved, and keeps the text', async () => {
    const computer = await speak('local', '/dens/n1/b1/display')
    tab('Files')
    fireEvent.doubleClick(await row('a.txt'))
    const preview = await screen.findByTestId('fb-preview')
    await within(preview).findByText('hello')
    fireEvent.click(within(preview).getByRole('button', { name: /Edit/ }))
    const text = () => within(screen.getByTestId('fb-preview')).getByRole<HTMLTextAreaElement>('textbox', { name: 'File content', hidden: true })
    fireEvent.change(text(), { target: { value: 'hello world' } })
    await waitFor(() => expect(sign().closest('dialog')).not.toBeNull())
    act(() => window.history.back())
    await waitFor(() => expect(sign().parentElement).toBe(document.body))
    expect(openDialog()).toBeNull()
    tab('Files')
    await waitFor(() => expect(sign().closest('dialog')).toBe(openDialog()))
    expect(openDialog()!.contains(text())).toBe(true)
    expect(text().value).toBe('hello world')
    expect(screen.queryByText('Your changes are not saved.')).toBeNull()
    expect(computer.open()).toEqual(['Built-in'])
  })

  it('keeps the question of a copy until the user is back on its tab', async () => {
    await speak('local', '/dens/n1/b1/display')
    tab('Files')
    const files = () => screen.getByRole('grid', { name: 'Files' })
    fireEvent.click(await row('a.txt'))
    fireEvent.keyDown(files(), { key: 'c', ctrlKey: true })
    nameExists = () => {}
    const none = nameExists
    fireEvent.keyDown(files(), { key: 'v', ctrlKey: true })
    await waitFor(() => expect(nameExists).not.toBe(none))
    tab('Display')
    act(() => nameExists())
    await screen.findByTestId('fb-overwrite')
    expect(openDialog()).toBeNull()
    expect(sign().parentElement).toBe(document.body)
    tab('Files')
    await waitFor(() => expect(openDialog()?.contains(screen.getByTestId('fb-overwrite'))).toBe(true))
  })
})
