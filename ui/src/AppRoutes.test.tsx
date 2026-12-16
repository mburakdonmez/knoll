import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function renderLocal(url: string) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 'tok')
  window.history.replaceState(null, '', url)
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), 'http://ui.test').pathname
      if (path === '/api/v1/me') return json(200, { context: 'local', version: '0.1.0' })
      if (path === '/api/v1/dens' || path === '/api/v1/nodes' || path === '/api/v1/jobs') return json(200, [])
      return json(404, { error: { code: 'not_found', message: 'no route' } })
    }),
  )
  render(<App />)
}

afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.clear()
  localStorage.clear()
  window.history.replaceState(null, '', '/')
})

describe('app routes', () => {
  it.each(['/?jobs=1', '/?jobs=1&os=darwin&shell=desktop', '/dens?jobs=1&os=darwin&shell=desktop'])(
    '%s opens the jobs panel over the Dens page',
    async (url) => {
      renderLocal(url)
      expect(await screen.findByRole('heading', { name: 'Dens', level: 1 })).toBeTruthy()
      // The panel can render a moment after the page heading on a busy machine.
      expect(await screen.findByRole('complementary', { name: 'Jobs' })).toBeTruthy()
      await waitFor(() => expect(window.location.pathname).toBe('/dens'))
      expect(new URLSearchParams(window.location.search).get('jobs')).toBeNull()
    },
  )

  it('puts the Jobs header with the close button first in the panel, above the list that scrolls', async () => {
    renderLocal('/dens?jobs=1')
    const panel = await screen.findByRole('complementary', { name: 'Jobs' })
    const head = panel.firstElementChild as HTMLElement
    expect(head.className).toBe('jobs-panel-head')
    expect(head.querySelector('h2')?.textContent).toBe('Jobs')
    expect(head.querySelector('button[aria-label="Close jobs"]')).toBeTruthy()
  })

  it('keeps the other query parameters', async () => {
    renderLocal('/?jobs=1&os=darwin&shell=desktop')
    await waitFor(() => expect(window.location.search).toBe('?os=darwin&shell=desktop'))
    expect(window.location.pathname).toBe('/dens')
  })

  it('shows Page not found with a link for an unknown address', async () => {
    renderLocal('/jobs')
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Go to your dens' }).getAttribute('href')).toBe('/dens')
  })
})
