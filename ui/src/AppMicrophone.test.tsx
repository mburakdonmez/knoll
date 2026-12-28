import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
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
const features = ['audio', 'microphone']
let session = true

/** The app on a path, with the microphone on. */
async function speak(context: 'local' | 'relay', path: string) {
  const computer = stubMicrophone([{ id: 'a1', label: 'Built-in' }])
  if (context === 'local') sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', path)
  const team = { id: 't', name: 'T', role: 'member' }
  const may = (body: unknown) => () => (session ? json(200, body) : json(401, { error: { code: 'unauthorized', message: 'no' } }))
  mockFetch({
    'GET /api/v1/me': may(context === 'local' ? { context, version: 't' } : { context, version: '0.3.3', user: { id: 'u', email: 'a@example.com', name: 'A' }, teams: [team], team }),
    'GET /api/v1/settings': may({ node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true }),
    'GET /api/v1/nodes': may([{ id: 'n1', ref: 'n1', name: 'studio', local: context === 'local', online: true, ready: true, via: context, images: [], api_features: features }]),
    'GET /api/v1/nodes/n1/api/v1/dens/b1': may(den),
    'GET /api/v1/dens': may({ dens: [], errors: [] }),
    ...(context === 'relay' && {
      'GET /api/v1/relay/info': () => json(200, { name: 'relay', version: '0.3.3', signup: 'closed', plans: { enabled: false }, email_login: false, device_login: true, api_features: features }),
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
    expect(computer.open()).toEqual([])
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

  it('shows the sign after Back while a dialog of the display is open, and closes the dialog', async () => {
    const computer = await speak('local', '/dens/n1/b1/logs')
    const clipboard = () => fireEvent.click(screen.getByRole('button', { name: 'Clipboard…', hidden: true }))
    const sign = () => document.querySelector('.mic-sign')!
    clipboard()
    await waitFor(() => expect(sign().closest('dialog')).not.toBeNull())
    act(() => window.history.back())
    await waitFor(() => expect(sign().parentElement).toBe(document.body))
    expect(document.querySelector('dialog[open]')).toBeNull()
    expect(computer.open()).toEqual(['Built-in'])
    fireEvent.click(screen.getByRole('tab', { name: 'Display' }))
    clipboard()
    await waitFor(() => expect(document.querySelector('dialog[open]')).not.toBeNull()) // it still opens
  })
})
