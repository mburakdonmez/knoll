import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Settings } from './api/types'
import { SHELL_KEY } from './lib/shell'
import { json, mockFetch } from './test/helpers'

const SETTINGS: Settings = {
  node_name: 'studio',
  default_runtime: 'auto',
  onboarded: true,
  runner_enabled: true,
  notch_view: true,
  notch_max_items: 5,
  notch_previews: true,
}

function settingsPage(settings: Settings) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' }))
  window.history.replaceState(null, '', '/settings')
  let saved = settings
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.0' }),
    'GET /api/v1/settings': () => json(200, saved),
    'PUT /api/v1/settings': (init) => {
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
  const heading = await screen.findByRole('heading', { name: 'Notch view' })
  return heading.closest('section') as HTMLElement
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('notch settings', () => {
  it('saves the max dens and the previews switch', async () => {
    const calls = settingsPage(SETTINGS)
    const c = await card()
    const max = within(c).getByRole('combobox', { name: 'Max dens shown' }) as HTMLSelectElement
    expect(max.value).toBe('5')
    fireEvent.change(max, { target: { value: '8' } })
    await waitFor(() => expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body?.notch_max_items).toBe(8))
    await waitFor(() => expect(max.disabled).toBe(false))
    expect(max.value).toBe('8')

    const previews = within(c).getByRole('switch', { name: 'Desktop previews' }) as HTMLInputElement
    expect(previews.checked).toBe(true)
    fireEvent.click(previews)
    await waitFor(() => expect(calls.filter((x) => x.method === 'PUT').at(-1)?.body?.notch_previews).toBe(false))
    const last = calls.filter((x) => x.method === 'PUT').at(-1)?.body
    expect(last?.notch_max_items).toBe(8)
    await waitFor(() => expect(previews.checked).toBe(false))
  })

  it('disables both controls while the notch view is off', async () => {
    settingsPage({ ...SETTINGS, notch_view: false })
    const c = await card()
    const max = within(c).getByRole('combobox', { name: 'Max dens shown' }) as HTMLSelectElement
    const previews = within(c).getByRole('switch', { name: 'Desktop previews' }) as HTMLInputElement
    expect(max.disabled).toBe(true)
    expect(previews.disabled).toBe(true)

    fireEvent.click(within(c).getByRole('switch', { name: 'Show running dens next to the notch' }))
    await waitFor(() => expect(max.disabled).toBe(false))
    expect(previews.disabled).toBe(false)
  })
})
