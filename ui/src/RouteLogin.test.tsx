import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { App } from './App'
import { SESSION_TOKEN_KEY } from './api/token'
import type { RelayInfo, Team } from './api/types'
import { routeNavigation } from './lib/navigation'
import { json, mockFetch, type Routes } from './test/helpers'

const INFO: RelayInfo = {
  name: 'r',
  version: 't',
  signup: 'open',
  plans: { enabled: false, free_members: 0, free_nodes: 0, free_dens: 0, free_seats: 0, seat_members: 0, seat_nodes: 0, seat_dens: 0, seat_price_usd: 0, billing: false },
  email_login: false,
  device_login: true,
}
const TEAM: Team = {
  id: 't1',
  slug: 'acme',
  name: 'Acme',
  role: 'member',
  plan: { name: 'free', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
  usage: { members: 1, nodes: 0, dens: 0 },
  settings: { member_node_actions: ['view'], member_den_actions: ['view'] },
}

function relayApp(path: string, routes: Routes) {
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () =>
      json(200, { context: 'relay', user: { id: 'u1', email: 'ann@x.org', email_verified: true }, team: TEAM, teams: [TEAM], version: 't' }),
    'GET /api/v1/relay/info': () => json(200, INFO),
    'GET /api/v1/teams/t1': () => json(200, TEAM),
    'GET /api/v1/nodes': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('route login', () => {
  it('shows the app and continues to the routes host with the one-time code', async () => {
    const go = vi.spyOn(routeNavigation, 'go').mockImplementation(() => {})
    const redirect = 'https://apps.r.test/f/acme/shop/.knoll/auth?code=c1&return=%2Ff%2Facme%2Fshop%2Fcart'
    const calls = relayApp('/route-login?entrance=re_1&return=%2Ff%2Facme%2Fshop%2Fcart', {
      'POST /api/v1/route-logins': () => json(200, { redirect, name: 'shop', den: 'b1', port: 3000, team_name: 'Acme' }),
    })
    const btn = await screen.findByRole('button', { name: 'Continue to shop as ann@x.org' })
    expect(screen.getByText('b1:3000')).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ entrance: 're_1', return: '/f/acme/shop/cart' })
    fireEvent.click(btn)
    expect(go).toHaveBeenCalledWith(redirect)
  })

  it('says when the app is shared with other people only', async () => {
    relayApp('/route-login?entrance=re_1', {
      'POST /api/v1/route-logins': () => json(403, { error: { code: 'forbidden', message: 'no' } }),
    })
    expect(await screen.findByText(/shared with other people of the team only/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Continue/ })).toBeNull()
  })
})
