import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Settings } from './api/types'
import { SHELL_KEY } from './lib/shell'
import { json, mockFetch } from './test/helpers'

const RELAY: Settings = {
  node_name: 'studio',
  default_runtime: 'auto',
  onboarded: true,
  relay_host: true,
  relay_listen: '127.0.0.1:7780',
  public_url: 'https://relay.example.com',
  routes_url: '',
  trusted_proxy: '127.0.0.1',
}

function settingsPage(settings: Settings, put?: () => Response) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', '/settings')
  let saved = settings
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.3.3' }),
    'GET /api/v1/settings': () => json(200, saved),
    'PUT /api/v1/settings': (init) => {
      if (put) return put()
      saved = { ...saved, ...JSON.parse(String(init?.body)) }
      return json(200, saved)
    },
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/links': () => json(200, []),
    'GET /api/v1/profiles': () => json(200, []),
  })
  render(<App />)
  return calls
}

async function card() {
  const heading = await screen.findByRole('heading', { name: 'Host a relay' })
  return heading.closest('section') as HTMLElement
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('relay options', () => {
  it('saves the changed options and tells that the relay starts again', async () => {
    const calls = settingsPage(RELAY)
    const c = await card()
    const field = (name: RegExp) => within(c).getByRole('textbox', { name }) as HTMLInputElement
    expect(field(/^Listener/).value).toBe('127.0.0.1:7780')
    expect(field(/^Public URL/).value).toBe('https://relay.example.com')
    expect(within(c).getByText(/Save starts the relay again/)).toBeTruthy()

    fireEvent.change(field(/^Routes URL/), { target: { value: 'https://*.apps.example.com' } })
    fireEvent.change(field(/^Trusted proxy/), { target: { value: '' } })
    fireEvent.click(within(c).getByRole('button', { name: 'Save' }))
    await within(c).findByText('Saved.')
    const body = calls.filter((x) => x.method === 'PUT').at(-1)?.body
    expect(body).toMatchObject({ routes_url: 'https://*.apps.example.com', trusted_proxy: '', public_url: 'https://relay.example.com' })
    expect(field(/^Trusted proxy/).value).toBe('')
  })

  it('shows the error and keeps the text', async () => {
    settingsPage(RELAY, () => json(400, { error: { code: 'bad_request', message: 'the public URL must start with https://' } }))
    const c = await card()
    const url = within(c).getByRole('textbox', { name: /^Public URL/ }) as HTMLInputElement
    fireEvent.change(url, { target: { value: 'relay' } })
    fireEvent.click(within(c).getByRole('button', { name: 'Save' }))
    await within(c).findByText(/must start with https/)
    expect(url.value).toBe('relay')
  })

  it('has no form for an older server or without a relay', async () => {
    settingsPage({ ...RELAY, public_url: undefined, routes_url: undefined, trusted_proxy: undefined })
    const c = await card()
    await waitFor(() => expect(within(c).getByText('127.0.0.1:7780')).toBeTruthy())
    expect(within(c).queryByRole('form', { name: 'Relay options' })).toBeNull()
  })

  it('tells that Knoll starts again after a crash only when the server runs in the app', async () => {
    settingsPage({ ...RELAY, in_app: true })
    expect(within(await card()).getByText(/starts again after a crash/)).toBeTruthy()
    cleanup()
    sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' })) // the app uses a knoll serve
    settingsPage(RELAY)
    expect(within(await card()).queryByText(/starts again after a crash/)).toBeNull()
  })

  it('has no form while the relay is off', async () => {
    settingsPage({ ...RELAY, relay_host: false })
    expect(within(await card()).queryByRole('form', { name: 'Relay options' })).toBeNull()
  })
})
