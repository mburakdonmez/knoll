import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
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
/** Tab i is the only selected tab, and the only one that the Tab key can reach. */
const expectSelected = (i: number) => {
  const all = screen.getAllByRole('tab')
  expect(all.map((t) => [t.getAttribute('aria-selected'), t.tabIndex])).toEqual(all.map((_, k) => (k === i ? ['true', 0] : ['false', -1])))
}
/** Back (-1) or Forward (1) to the address of a tab. */
const travel = async (by: 1 | -1, to: string) => {
  act(() => window.history.go(by))
  await waitFor(() => expect(selected().getAttribute('href')).toBe(to))
  expect(path()).toBe(to)
}
/** jsdom has no layout: a strip of 200 px, and tabs of 90 px that move with its scroll position. A count adds 30 px to its tab. */
const mockLayout = () => {
  const width = (t: Element) => (t.querySelector('.count-pill') ? 120 : 90)
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    const strip = this.closest('[role=tablist]')
    if (!strip) return new DOMRect()
    if (this === strip) return new DOMRect(15, 0, 200, 40)
    const tabs = [...strip.children]
    const left = tabs.slice(0, tabs.indexOf(this)).reduce((sum, t) => sum + width(t), 0)
    return new DOMRect(15 + left - strip.scrollLeft, 0, width(this), 40)
  })
}
/** A route that answers only after `reply`. */
const late = (body: unknown) => {
  let reply = () => {}
  const wait = new Promise<void>((done) => (reply = done))
  return { route: () => wait.then(() => json(200, body)), reply }
}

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

  it('move the focus to the selected tab, and Back and Forward too', async () => {
    await open(page, `${base}/${tabs[0]}`)
    selected().focus()
    for (const [key, i] of [
      ['ArrowRight', 1],
      ['ArrowLeft', 0],
      ['End', last],
      ['Home', 0],
    ] as const) {
      fireEvent.keyDown(document.activeElement!, { key })
      expectSelected(i)
      expect(document.activeElement).toBe(selected())
    }
    await travel(-1, `${base}/${tabs[last]}`)
    expect(document.activeElement).toBe(selected())
    await travel(1, `${base}/${tabs[0]}`)
    expect(document.activeElement).toBe(selected())
  })
})

describe.each(PAGES)('the tabs of the %s page', (_, page) => {
  const { base, tabs } = page
  const last = tabs.length - 1

  it.each([
    ['no tab', ''],
    ['an unknown tab', '/nope'],
    ['the tab', `/${tabs[0]}`],
  ])('add no history entry for a click on the selected tab, with %s in the address', async (_, segment) => {
    await open(page, base + segment)
    const push = vi.spyOn(window.history, 'pushState')
    const replace = vi.spyOn(window.history, 'replaceState')
    // False: the browser does not load the address of the link.
    expect(fireEvent.click(selected())).toBe(false)
    expect(push).not.toHaveBeenCalled()
    expect(replace).not.toHaveBeenCalled()
    expect(path()).toBe(base + segment)
    expectSelected(0)
    fireEvent.click(screen.getAllByRole('tab')[1])
    fireEvent.click(selected())
    expect(push).toHaveBeenCalledTimes(1)
    expect(path()).toBe(`${base}/${tabs[1]}`)
    expectSelected(1)
  })

  it.each([{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { button: 1 }])('leave a %o click on the selected tab to the browser', async (how) => {
    await open(page, base)
    // jsdom does not open tabs: it only matters that the page did not take the click.
    let taken: boolean | undefined
    const after = (e: MouseEvent) => {
      taken = e.defaultPrevented
      e.preventDefault()
    }
    window.addEventListener('click', after, { once: true })
    fireEvent.click(selected(), how)
    expect(taken).toBe(false)
  })

  it.each([
    ['the first load', ''],
    ['a reload', `/${tabs[last]}`],
  ])('do not take the focus on %s', async (_, segment) => {
    await open(page, base + segment)
    expect(document.activeElement).toBe(document.body)
  })

  it('do not take the focus from another place on Back', async () => {
    await open(page, `${base}/${tabs[0]}`)
    fireEvent.click(screen.getAllByRole('tab')[1])
    const outside = within(screen.getByRole('navigation', { name: 'Main' })).getAllByRole('link')[0]
    outside.focus()
    await travel(-1, `${base}/${tabs[0]}`)
    expect(document.activeElement).toBe(outside)
  })

  it('scroll the strip to the selected tab, on load and after a key', async () => {
    mockLayout()
    await open(page, `${base}/${tabs[last]}`)
    const strip = screen.getByRole('tablist')
    const end = 90 * tabs.length - 200 + (base === '/nodes/n1' ? 30 : 0)
    await waitFor(() => expect(strip.scrollLeft).toBe(end))
    expect(document.activeElement).toBe(document.body)
    press('Home')
    expect(strip.scrollLeft).toBe(0)
    press('End')
    expect(strip.scrollLeft).toBe(end)
  })
})

it('the selected tab of the team page stays in view with its focus when the Secrets tab comes later', async () => {
  const [, team] = PAGES[2]
  const { route, reply } = late({ ...INFO, api_features: ['secrets'] })
  // The first request is of the app, before it shows a page.
  const info = vi.fn(route).mockImplementationOnce(async () => json(200, INFO))
  mockLayout()
  await open({ ...team, routes: { ...team.routes, 'GET /api/v1/relay/info': info } }, '/teams/t1')
  const strip = screen.getByRole('tablist')
  selected().focus()
  press('End')
  const settings = selected()
  expect(settings.textContent).toBe('Settings')
  expect(strip.scrollLeft).toBe(250)
  reply()
  await screen.findByRole('tab', { name: 'Secrets' })
  await waitFor(() => expect(strip.scrollLeft).toBe(340))
  expect(document.activeElement).toBe(settings)
})

it('the selected tab of the node page stays in view when the count of the dens comes later', async () => {
  const [, node] = PAGES[0]
  const nodes = late([NODE])
  const dens = late({ dens: [], errors: [] })
  mockLayout()
  await open({ ...node, routes: { ...node.routes, 'GET /api/v1/nodes': nodes.route, 'GET /api/v1/dens': dens.route } }, '/nodes/n1/settings')
  const strip = screen.getByRole('tablist')
  await waitFor(() => expect(strip.scrollLeft).toBe(160))
  dens.reply()
  await waitFor(() => expect(strip.scrollLeft).toBe(190))
  expect(document.activeElement).toBe(document.body)
  nodes.reply()
})

it('a click on the Plan tab keeps the billing address of the team page', async () => {
  const [, team] = PAGES[2]
  const withPlan: Team = { ...TEAM, plan: { ...TEAM.plan, name: 'free' } }
  await open(
    { ...team, tabs: [...team.tabs, 'plan'], routes: { ...team.routes, 'GET /api/v1/teams/t1': () => json(200, withPlan) } },
    '/teams/t1/billing',
  )
  const push = vi.spyOn(window.history, 'pushState')
  expect(selected().textContent).toBe('Plan')
  expect(fireEvent.click(selected())).toBe(false)
  expect(push).not.toHaveBeenCalled()
  expect(path()).toBe('/teams/t1/billing')
  expectSelected(5)
})
