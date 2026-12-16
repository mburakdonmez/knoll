import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { DesktopLoginStatus, Settings } from './api/types'
import { SHELL_KEY } from './lib/shell'
import { json, mockFetch } from './test/helpers'

const SETTINGS: Settings = { node_name: 'studio', default_runtime: 'auto', onboarded: true, runner_enabled: true, start_at_login: false }

/** login: what GET /api/v1/desktop/start-at-login answers while the setting is on; null: no desktop app (404). */
function settingsPage(settings: Settings, login: Partial<DesktopLoginStatus> | null, os = 'darwin') {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os }))
  window.history.replaceState(null, '', '/settings')
  let saved = settings
  const routes: Parameters<typeof mockFetch>[0] = {
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.0' }),
    'GET /api/v1/settings': () => json(200, saved),
    'PUT /api/v1/settings': (init) => {
      saved = { ...saved, ...JSON.parse(String(init?.body)) }
      return json(200, saved)
    },
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, []),
    'POST /api/v1/desktop/start-at-login/open-settings': () => new Response(null, { status: 204 }),
  }
  if (login) {
    routes['GET /api/v1/desktop/start-at-login'] = () => {
      const on = !!saved.start_at_login
      const base: DesktopLoginStatus = { enabled: on, state: on ? 'on' : 'off', message: on ? 'Knoll starts when you log in.' : 'Knoll does not start when you log in.' }
      return json(200, on ? { ...base, ...login } : base)
    }
  }
  const calls = mockFetch(routes)
  render(<App />)
  return calls
}

async function card() {
  const heading = await screen.findByRole('heading', { name: 'Start at login' })
  return heading.closest('section') as HTMLElement
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('start at login', () => {
  it('turns the setting on and off', async () => {
    const calls = settingsPage(SETTINGS, {})
    const c = await card()
    const sw = within(c).getByRole('switch', { name: 'Start Knoll when you log in' }) as HTMLInputElement
    expect(sw.checked).toBe(false)
    expect(within(c).getByText('Knoll opens in the background, with the menu bar icon (tray), not the window.')).toBeTruthy()
    await waitFor(() => expect(sw.disabled).toBe(false))

    fireEvent.click(sw)
    await waitFor(() => expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body?.start_at_login).toBe(true))
    await waitFor(() => expect(sw.checked).toBe(true))
    expect(within(c).queryByRole('status')).toBeNull()

    fireEvent.click(sw)
    await waitFor(() => expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body?.start_at_login).toBe(false))
    await waitFor(() => expect(sw.checked).toBe(false))
  })

  it('is disabled under knoll serve alone', async () => {
    sessionStorage.removeItem(SHELL_KEY)
    settingsPage({ ...SETTINGS, start_at_login: true }, null)
    const c = await card()
    await within(c).findByText('Only the desktop app can start at login.')
    const sw = within(c).getByRole('switch', { name: 'Start Knoll when you log in' }) as HTMLInputElement
    expect(sw.disabled).toBe(true)
    expect(sw.checked).toBe(false)
    expect(within(c).queryByText(/not_found|no route/)).toBeNull()
  })

  it('asks for approval in Login Items on macOS', async () => {
    const calls = settingsPage({ ...SETTINGS, start_at_login: true }, {
      state: 'approval',
      open_settings: true,
      message: 'Allow Knoll in System Settings → General → Login Items.',
    })
    const c = await card()
    const note = await within(c).findByRole('status')
    expect(note.className).toContain('callout warn')
    expect(note.textContent).toContain('Allow Knoll in System Settings → General → Login Items.')
    fireEvent.click(within(note).getByRole('button', { name: 'Open Login Items' }))
    await waitFor(() => expect(calls.some((x) => x.method === 'POST' && x.path === '/api/v1/desktop/start-at-login/open-settings')).toBe(true))
  })

  it('shows a conflict with its path and no button', async () => {
    settingsPage({ ...SETTINGS, start_at_login: true }, {
      state: 'conflict',
      entry: '/home/me/.config/autostart/knoll.desktop',
      message: 'Another knoll.desktop that Knoll did not write is in the autostart folder.',
    }, 'linux')
    const c = await card()
    const note = await within(c).findByRole('status')
    expect(note.textContent).toContain('/home/me/.config/autostart/knoll.desktop')
    expect(within(note).queryByRole('button')).toBeNull()
  })
})
