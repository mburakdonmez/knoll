import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { RelayInfo } from './api/types'

type Routes = Record<string, () => Response>

function mockFetch(routes: Routes) {
  const fn = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
    void _init
    const path = new URL(String(input), 'http://ui.test').pathname
    const route = routes[path]
    if (!route) return new Response(JSON.stringify({ error: { code: 'not_found', message: 'no route' } }), { status: 404 })
    return route()
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const unauthorized = () => json(401, { error: { code: 'unauthorized', message: 'no token' } })

const PLANS = {
  enabled: true,
  free_members: 2,
  free_nodes: 3,
  free_dens: 5,
  free_seats: 2,
  seat_members: 1,
  seat_nodes: 10,
  seat_dens: 100,
  seat_price_usd: 5,
  billing: true,
}

const relayInfo = (over: Partial<RelayInfo> = {}): RelayInfo => ({
  name: 'Public relay',
  version: '1.0',
  signup: 'open',
  plans: PLANS,
  email_login: false,
  device_login: true,
  ...over,
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('App bootstrap', () => {
  it('shows relay sign-in with plans, sign-up and the email link tab', async () => {
    mockFetch({
      '/api/v1/me': unauthorized,
      '/api/v1/relay/info': () => json(200, relayInfo({ email_login: true })),
    })
    render(<App />)
    expect(await screen.findByRole('heading', { name: 'Sign in to your relay' })).toBeTruthy()
    expect(screen.getByRole('tab', { name: 'Sign up' })).toBeTruthy()
    expect(screen.getByRole('tab', { name: 'Email link' })).toBeTruthy()
    const plans = screen.getByLabelText('Plan limits').textContent
    expect(plans).toMatch(/2 members, 3 nodes, 5 dens per team/)
    expect(plans).toMatch(/1 seat = 1 member, 10 nodes, 100 dens; your first purchase upgrades the 2 free seats too/)
  })

  it('hides sign-up and the email link when the relay has them off', async () => {
    mockFetch({
      '/api/v1/me': unauthorized,
      '/api/v1/relay/info': () => json(200, relayInfo({ signup: 'closed', plans: { ...PLANS, enabled: false } })),
    })
    render(<App />)
    expect(await screen.findByText(/Sign-up is closed/)).toBeTruthy()
    expect(screen.queryByRole('tab', { name: 'Sign up' })).toBeNull()
    expect(screen.queryByRole('tab', { name: 'Email link' })).toBeNull()
    // Plans off: no pricing and no plan text.
    expect(screen.queryByLabelText('Plan limits')).toBeNull()
    expect(screen.queryByText(/Unlimited|plan/i)).toBeNull()
  })

  it('invite-only sign-up says that an invite is needed', async () => {
    mockFetch({
      '/api/v1/me': unauthorized,
      '/api/v1/relay/info': () => json(200, relayInfo({ signup: 'invite' })),
    })
    render(<App />)
    expect(await screen.findByText(/needs an invite/)).toBeTruthy()
    expect(screen.queryByRole('tab', { name: 'Sign up' })).toBeNull()
  })

  it('asks to open Knoll from the desktop app when there is no relay', async () => {
    mockFetch({ '/api/v1/me': unauthorized })
    render(<App />)
    expect(await screen.findByRole('heading', { name: 'Open Knoll from the desktop app' })).toBeTruthy()
    expect(screen.getByText('knoll ui')).toBeTruthy()
  })

  it('says the link is stale when a stored local token is refused', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'stale')
    mockFetch({ '/api/v1/me': unauthorized })
    render(<App />)
    expect(await screen.findByText(/no longer valid/)).toBeTruthy()
  })

  it('shows a retry page when the server cannot be reached', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch')
      }),
    )
    render(<App />)
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Not reachable' })).toBeTruthy()
  })

  it('opens the nodes page in the local context and sends the local token', async () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'local-tok')
    window.history.replaceState(null, '', '/nodes')
    const fetchFn = mockFetch({
      '/api/v1/me': () => json(200, { context: 'local', version: '0.1.0' }),
      '/api/v1/nodes': () =>
        json(200, [
          {
            id: 'n1',
            ref: 'n1',
            name: 'studio',
            os: 'linux',
            arch: 'amd64',
            online: true,
            local: true,
            via: 'local',
            dens: { running: 1, total: 2 },
            default_engine: 'docker',
            engines: [
              {
                id: 'docker',
                name: 'Docker',
                default: true,
                ready: true,
                isolations: ['runc', 'runsc'],
                kinds: ['desktop', 'shell'],
                hints: ['Install gVisor for stronger isolation.'],
                dens: { running: 1, total: 2 },
              },
            ],
            ready: true,
            images: [
              { kind: 'desktop', status: 'ready' },
              { kind: 'shell', status: 'ready' },
            ],
          },
        ]),
    })
    render(<App />)
    expect(await screen.findByRole('link', { name: 'studio' })).toBeTruthy()
    expect(screen.getByText('Install gVisor for stronger isolation.')).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Settings' })).toBeTruthy()
    expect(screen.queryByText('No runtime on this machine.')).toBeNull()
    expect(screen.queryByText('Not prepared')).toBeNull()
    expect(screen.getAllByRole('link', { name: 'Dens' })[0].getAttribute('href')).toBe('/dens')
    expect(screen.queryByRole('link', { name: 'Links' })).toBeNull()
    const init = fetchFn.mock.calls[0][1] as RequestInit | undefined
    expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer local-tok')
    window.history.replaceState(null, '', '/')
  })
})
