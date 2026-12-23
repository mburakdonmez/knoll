import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY, SESSION_TOKEN_KEY } from './api/token'
import { json, mockFetch } from './test/helpers'

const TEAM = { id: 't1', slug: 'lab', name: 'Lab', role: 'owner' }
const ME = {
  local: { context: 'local', version: 't' },
  relay: { context: 'relay', version: 't', user: { id: 'u1', email: 'me@example.com', email_verified: true }, team: TEAM, teams: [TEAM] },
}
type Context = keyof typeof ME

/** Opens an address and returns the main navigation. */
async function open(path: string, context: Context = 'local') {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  mockFetch({
    'GET /api/v1/me': () => json(200, ME[context]),
    'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
    'GET /api/v1/relay/info': () => json(200, { name: 'relay.example', version: 't', signup: 'invite', plans: { enabled: false } }),
    'GET /api/v1/profiles': () => json(200, []),
    'GET /api/v1/nodes': () => json(200, []),
    'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }),
  })
  render(<App />)
  return screen.findByRole('navigation', { name: 'Main' })
}

/** The entries with the active class. The same entries must have aria-current. */
function marked(nav: HTMLElement) {
  const links = within(nav).getAllByRole('link')
  const active = links.filter((a) => a.classList.contains('active')).map((a) => a.textContent)
  expect(links.filter((a) => a.getAttribute('aria-current') === 'page').map((a) => a.textContent)).toEqual(active)
  return active
}

function narrowWindow() {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query === '(max-width: 900px)',
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  }))
}

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('the current page in the main navigation', () => {
  it.each<[string, string, Context]>([
    ['/', 'Dens', 'local'],
    ['/nodes/n1', 'Nodes', 'local'],
    ['/relays', 'Relays', 'local'],
    ['/relays/relay.example', 'Relays', 'local'],
    ['/relays/relay.example/users', 'Relays', 'local'],
    ['/profiles/me%40relay/teams/t1/members', 'Profiles', 'local'],
    ['/settings', 'Settings', 'local'],
    ['/relays/relay.example', 'Relays', 'relay'],
    ['/teams/t1/members', 'Team', 'relay'],
    ['/teams/t2/rules', 'Team', 'relay'],
    ['/account', 'Account', 'relay'],
  ])('%s marks %s (%s)', async (path, label, context) => {
    expect(marked(await open(path, context))).toEqual([label])
  })

  it.each(['/densx', '/nodesx', '/relaysx', '/profilesx', '/settingsx'])('%s marks nothing', async (path) => {
    const nav = await open(path)
    await screen.findByRole('heading', { name: 'Page not found' })
    expect(marked(nav)).toEqual([])
  })
})

describe('the current page in the small menu', () => {
  it.each(['/relays', '/relays/relay.example', '/relays/relay.example/users'])('%s marks Relays', async (path) => {
    narrowWindow()
    const nav = await open(path)
    expect(marked(nav)).toEqual(['Relays'])
    expect(within(nav).getByLabelText('Menu. Current page: Relays').textContent).toContain('Relays')
  })

  it('/relaysx marks nothing', async () => {
    narrowWindow()
    const nav = await open('/relaysx')
    expect(marked(nav)).toEqual([])
    expect(within(nav).getByLabelText('Menu. Current page: none').textContent).toContain('Menu')
  })
})
