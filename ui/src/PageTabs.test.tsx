import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY, SESSION_TOKEN_KEY } from './api/token'
import type { NodeSummary, Profile, RelayInfo, Team } from './api/types'
import { json, mockFetch, nodeEngine, type Routes } from './test/helpers'

const USER = { id: 'u1', email: 'me@example.com', email_verified: true }
const INFO: RelayInfo = {
  name: 'relay.example',
  version: 't',
  signup: 'invite',
  plans: { enabled: false } as never,
  email_login: true,
  device_login: true,
}
const TEAM: Team = {
  id: 't1',
  slug: 'lab',
  name: 'Lab',
  role: 'owner',
  plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
  usage: { members: 1, nodes: 1, dens: 0 },
  settings: { member_node_actions: ['view'], member_den_actions: ['view'] },
}
const NODE: NodeSummary = {
  id: 'n1',
  ref: 'n1',
  name: 'studio',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [nodeEngine()],
  ready: true,
  images: [],
}
const PROFILE: Profile = { name: 'me@relay', relay_url: 'https://relay.example', user: USER, current: true, valid: true }
const P = '/api/v1/profiles/me%40relay/relay/api/v1'
const RELAY_ME = { context: 'relay', version: 't', user: USER, team: TEAM, teams: [TEAM], operator: true }

const LOCAL: Routes = {
  'GET /api/v1/me': () => json(200, { context: 'local', version: 't' }),
  'GET /api/v1/settings': () => json(200, { node_name: 'studio', default_runtime: 'auto', onboarded: true }),
  'GET /api/v1/nodes': () => json(200, [NODE]),
  'GET /api/v1/dens': () => json(200, { dens: [], errors: [] }),
}

interface Page {
  base: string
  tabs: string[]
  routes: Routes
}

const PAGES: [string, Page][] = [
  ['node', { base: '/nodes/n1', tabs: ['dens', 'usage', 'runtimes', 'settings'], routes: LOCAL }],
  [
    'relay',
    {
      base: '/relays/relay.example',
      tabs: ['users', 'teams', 'nodes', 'settings'],
      routes: {
        ...LOCAL,
        'GET /api/v1/profiles': () => json(200, [PROFILE]),
        [`GET ${P}/me`]: () => json(200, RELAY_ME),
        [`GET ${P}/relay/info`]: () => json(200, INFO),
      },
    },
  ],
  [
    'team',
    {
      base: '/teams/t1',
      tabs: ['members', 'invites', 'groups', 'rules', 'settings'],
      routes: {
        'GET /api/v1/me': () => json(200, RELAY_ME),
        'GET /api/v1/relay/info': () => json(200, INFO),
        'GET /api/v1/teams/t1': () => json(200, TEAM),
        'GET /api/v1/nodes': () => json(200, []),
      },
    },
  ],
]

/** Opens an address of the page and waits for its tabs. */
async function open({ base, tabs, routes }: Page, path: string) {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  mockFetch(routes)
  render(<App />)
  await screen.findAllByRole('tab')
  expect(screen.getAllByRole('tab').map((t) => t.getAttribute('href'))).toEqual(tabs.map((t) => `${base}/${t}`))
}

const path = () => window.location.pathname
const selected = () => screen.getByRole('tab', { selected: true })
/** False: the page called preventDefault. */
const press = (key: string, modifier?: string) => fireEvent.keyDown(selected(), modifier ? { key, [modifier]: true } : { key })

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe.each(PAGES)('the tab keys of the %s page', (_, page) => {
  const { base, tabs } = page
  const last = tabs.length - 1

  it.each(['metaKey', 'ctrlKey', 'altKey', 'shiftKey'])('leave the keys with %s to the browser', async (modifier) => {
    await open(page, `${base}/${tabs[1]}`)
    const push = vi.spyOn(window.history, 'pushState')
    for (const key of ['ArrowLeft', 'ArrowRight', 'Home', 'End']) {
      expect(press(key, modifier)).toBe(true)
      expect(push).not.toHaveBeenCalled()
      expect(path()).toBe(`${base}/${tabs[1]}`)
      expect(selected().getAttribute('href')).toBe(`${base}/${tabs[1]}`)
    }
  })

  it('select the neighbor with an arrow, the first tab with Home and the last tab with End', async () => {
    await open(page, `${base}/${tabs[1]}`)
    const push = vi.spyOn(window.history, 'pushState')
    const steps: [string, number][] = [
      ['ArrowRight', 2],
      ['ArrowLeft', 1],
      ['Home', 0],
      ['ArrowLeft', last],
      ['ArrowRight', 0],
      ['End', last],
    ]
    for (const [key, i] of steps) {
      expect(press(key)).toBe(false)
      expect(path()).toBe(`${base}/${tabs[i]}`)
      expect(selected().getAttribute('href')).toBe(`${base}/${tabs[i]}`)
    }
    expect(push).toHaveBeenCalledTimes(steps.length)
  })

  it.each([
    ['Home', '', 0],
    ['End', `/${tabs[last]}`, last],
  ])('add no history entry when %s selects the selected tab', async (key, segment, i) => {
    await open(page, base + segment)
    const push = vi.spyOn(window.history, 'pushState')
    expect(press(key)).toBe(false)
    expect(push).not.toHaveBeenCalled()
    expect(path()).toBe(base + segment)
    expect(selected().getAttribute('href')).toBe(`${base}/${tabs[i]}`)
  })
})
