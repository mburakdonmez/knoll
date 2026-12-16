import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { LOCAL_TOKEN_KEY } from './api/token'
import type { Den, DenList, MetricsList, NodeSummary, Settings } from './api/types'
import { capName } from './lib/dens'
import { NO_SQUEEZE, nodeCap, SQUEEZE_SLACK, squeezeStep, type Squeeze } from './lib/squeeze'
import { denUsage, json, mockFetch, nodeEngine, nodeUsage } from './test/helpers'

const NODE: NodeSummary = {
  id: 'n1',
  ref: 'n1',
  name: 'Studio-MacBook-Pro',
  os: 'darwin',
  arch: 'arm64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 2, total: 3 },
  default_engine: 'builtin',
  engines: [nodeEngine()],
  ready: true,
  images: [],
  api_features: ['metrics'],
}

const den = (id: string, name: string, over: Partial<Den> = {}): Den => ({
  id,
  name,
  node_id: 'n1',
  kind: 'shell',
  engine: 'builtin',
  isolation: 'runsc',
  image: 'knoll/shell:7',
  state: 'running',
  resources: { cpus: 1, memory_mb: 512 },
  created_at: new Date().toISOString(),
  ...over,
})

const LONG = 'agent-browser-with-a-long-name' // 30 characters
const LIST: DenList = {
  dens: [
    den('b1', 'dev', { ports: [8080] }),
    den('b2', LONG),
    den('b3', 'build', { state: 'stopped' }),
    den('b4', 'nineteen-chars-name'),
    den('b5', 'twenty-chars-name-xy'),
  ].map((b) => ({ den: b, node_ref: 'n1', node_id: 'n1', node_name: NODE.name, via: 'local' as const })),
  errors: [],
}

const HUB: MetricsList = {
  nodes: [{ node: nodeUsage(), node_ref: 'n1', node_name: NODE.name, via: 'local' }],
  dens: [{ usage: denUsage({ den_id: 'b1', name: 'dev' }), node_ref: 'n1', node_id: 'n1', node_name: NODE.name, via: 'local' }],
  errors: [],
}

const SETTINGS: Settings = { node_name: NODE.name, default_runtime: 'auto', onboarded: true, runner_enabled: true }

/** Table width at each squeeze level: jsdom has no layout, so the test gives the widths. */
const WIDTHS = [1500, 1400, 1300, 1200, 1100, 1000]
let room = 2000
let observers: (() => void)[] = []

beforeEach(() => {
  room = 2000
  observers = []
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(cb: () => void) {
        observers.push(cb)
      }
      observe() {}
      disconnect() {}
    },
  )
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(function (this: HTMLElement) {
    return this.classList.contains('compact-wrap') ? room : 0
  })
  vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(function (this: HTMLElement) {
    return this.classList.contains('den-table') ? WIDTHS[Number(this.dataset.squeeze ?? 0)] : 0
  })
  vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(function (this: HTMLElement) {
    return this.classList.contains('node-link') ? 200 : 0
  })
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

function app() {
  sessionStorage.setItem(LOCAL_TOKEN_KEY, 't')
  window.history.replaceState(null, '', '/dens')
  mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'local', version: '0.2.18', api_features: ['metrics'] }),
    'GET /api/v1/settings': () => json(200, SETTINGS),
    'GET /api/v1/nodes': () => json(200, [NODE]),
    'GET /api/v1/dens': () => json(200, LIST),
    'GET /api/v1/metrics/current': () => json(200, HUB),
  })
  render(<App />)
}

const table = () => document.querySelector<HTMLElement>('table.den-table')!
const level = () => Number(table().dataset.squeeze)
const row = (name: string) => screen.getAllByTestId('den-row').find((r) => within(r).queryByRole('link', { name }))!
const tips = (el: HTMLElement) => within(el).queryAllByRole('tooltip').map((t) => t.textContent ?? '')

/** Renders the table with the room that gives `want`, and waits for the usage bars. */
async function at(want: number) {
  room = want === 0 ? 2000 : WIDTHS[want]
  app()
  await screen.findByRole('img', { name: /^CPU / })
  await waitFor(() => expect(level()).toBe(want))
}

/** A new card width: the ResizeObserver callbacks run, as in a browser. */
function resize(width: number) {
  room = width
  act(() => observers.forEach((cb) => cb()))
}

describe('squeeze level', () => {
  const run = (s: Squeeze, width: number, widths = WIDTHS) => {
    for (let i = 0; i < 12; i++) {
      const next = squeezeStep(s, width, widths[s.level])
      if (next === s) return s
      s = next
    }
    throw new Error('no stable level')
  }

  it('goes up one level while the table is too wide, and records the width', () => {
    expect(run(NO_SQUEEZE, 2000).level).toBe(0)
    expect(run(NO_SQUEEZE, 1450).level).toBe(1)
    expect(run(NO_SQUEEZE, 1300).level).toBe(2)
    expect(run(NO_SQUEEZE, 1100).level).toBe(4)
    const s = run(NO_SQUEEZE, 1050)
    expect(s).toEqual({ level: 5, need: [1500, 1400, 1300, 1200, 1100], scroll: false })
    expect(run(NO_SQUEEZE, 900)).toMatchObject({ level: 5, scroll: true })
  })

  it('goes down only with SQUEEZE_SLACK more room than the lower level needed', () => {
    const s = run(NO_SQUEEZE, 1250)
    expect(s.level).toBe(3)
    expect(run(s, 1300 + SQUEEZE_SLACK - 1).level).toBe(3)
    expect(run(s, 1300 + SQUEEZE_SLACK).level).toBe(2)
    expect(run(s, 2000).level).toBe(0)
    // A level without a measured width does not go down.
    expect(squeezeStep({ level: 2, need: [], scroll: false }, 5000, 100).level).toBe(2)
  })

  it('caps the node names by the overflow', () => {
    expect(nodeCap(200, 60)).toBe(140)
    expect(nodeCap(200, 260)).toBe(0)
  })
})

describe('den name cap', () => {
  it('shows up to 19 characters in full and cuts 20 or more to 18 and "…"', () => {
    const n = (k: number) => 'abcdefghijklmnopqrstuvwxyz'.slice(0, k)
    expect(capName(n(18))).toBe(n(18))
    expect(capName(n(19))).toBe(n(19))
    expect(capName(n(20))).toBe(`${n(18)}…`)
    expect(capName(LONG)).toBe('agent-browser-with…')
  })

  it('does not split an emoji at the cut', () => {
    const a17 = 'a'.repeat(17)
    expect(capName(`${a17}🐇🐇`)).toBe(`${a17}🐇🐇`)
    expect(capName(`${a17}x🐇bb`)).toBe(`${a17}x…`)
    expect(capName(`${a17}🐇bb`)).toBe(`${a17}🐇…`)
  })

  it('a long name has its full text in a tooltip and the link name; a short name has no name tooltip', async () => {
    await at(0)
    const long = within(row(LONG)).getByRole('link', { name: LONG })
    expect(long.textContent).toBe('agent-browser-with…')
    expect(long.closest('.name-tip')?.querySelector('[role="tooltip"]')?.textContent).toContain(LONG)
    const dev = within(row('dev')).getByRole('link', { name: 'dev' })
    expect(dev.textContent).toBe('dev')
    expect(dev.closest('.name-tip')).toBeNull()
    const n19 = within(row('nineteen-chars-name')).getByRole('link', { name: 'nineteen-chars-name' })
    expect(n19.textContent).toBe('nineteen-chars-name')
    expect(n19.closest('.name-tip')).toBeNull()
    const n20 = within(row('twenty-chars-name-xy')).getByRole('link', { name: 'twenty-chars-name-xy' })
    expect(n20.textContent).toBe('twenty-chars-name-…')
    expect(n20.closest('.name-tip')?.querySelector('[role="tooltip"]')?.textContent).toContain('twenty-chars-name-xy')
  })
})

describe('den table squeeze', () => {
  it('level 0 shows every part', async () => {
    await at(0)
    const dev = row('dev')
    expect(dev.querySelector('.row-id')?.textContent).toBe('b1')
    expect(dev.querySelector('.badge.state-running')?.firstChild?.nextSibling?.textContent).toBe('Running')
    expect(tips(dev)).not.toContain('Running')
    expect(dev.querySelector('.runtime-text')?.textContent).toBe('gVisor')
    expect(dev.querySelector('.usage-cell')?.textContent).toBe('CPUMem')
    expect(dev.querySelector('.node-tip')).toBeNull()
    expect(within(dev).getByRole('link', { name: NODE.name }).textContent).toBe(NODE.name)
  })

  it('level 1 drops the den id', async () => {
    await at(1)
    const dev = row('dev')
    expect(dev.querySelector('.row-id')).toBeNull()
    expect(dev.querySelector('.badge.state-running')?.classList.contains('icon-only')).toBe(false)
    expect(dev.querySelector('.runtime-text')).toBeTruthy()
  })

  it('level 2 moves the state text into the tooltip and keeps it for screen readers', async () => {
    await at(2)
    const dev = row('dev')
    const chip = dev.querySelector('.badge.state-running')!
    expect(chip.classList.contains('icon-only')).toBe(true)
    expect(chip.querySelector('.sr-only')?.textContent).toBe('Running')
    expect(within(dev).getByRole('button', { name: 'Stop dev' })).toBeTruthy()
    expect(tips(dev)).toContain('Running')
    expect(tips(row('build'))).toContain('Stopped')
    expect(dev.querySelector('.port-badge')?.textContent).toContain('1')
    expect(dev.querySelector('.runtime-text')).toBeTruthy()
  })

  it('level 3 drops the runtime text; the icons keep their tooltip', async () => {
    await at(3)
    const dev = row('dev')
    expect(dev.querySelector('.runtime-text')).toBeNull()
    expect(dev.querySelectorAll('.c-runtime svg')).toHaveLength(2)
    expect(tips(dev)).toContain('Built-in runtime · gVisor (runsc)')
    expect(dev.querySelector('.usage-cell')?.textContent).toBe('CPUMem')
  })

  it('level 4 drops the usage labels; the bars keep the values', async () => {
    await at(4)
    const bars = within(row('dev')).getByRole('img', { name: /^CPU / })
    expect(bars.textContent).toBe('')
    expect(bars.classList.contains('bare')).toBe(true)
    expect(bars.querySelectorAll('.usage-meter')).toHaveLength(2)
    expect(row('dev').querySelector('.node-tip')).toBeNull()
  })

  it('level 5 gives the node name an ellipsis cap and a tooltip; then the card scrolls', async () => {
    room = 1050
    app()
    await screen.findByRole('img', { name: /^CPU / })
    await waitFor(() => expect(level()).toBe(5))
    const dev = row('dev')
    expect(dev.querySelector('.node-tip [role="tooltip"]')?.textContent).toBe(NODE.name)
    expect(within(dev).getByRole('link', { name: NODE.name }).classList.contains('node-link')).toBe(true)
    expect(table().style.getPropertyValue('--node-max')).toBe('')
    expect(table().closest('.compact-wrap')?.hasAttribute('data-scroll')).toBe(false)
    // The den name keeps its capped text at every level.
    expect(within(row(LONG)).getByRole('link', { name: LONG }).textContent).toBe('agent-browser-with…')

    resize(900)
    await waitFor(() => expect(table().closest('.compact-wrap')?.hasAttribute('data-scroll')).toBe(true))
    expect(level()).toBe(5)
    expect(table().style.getPropertyValue('--node-max')).toBe('100px')
  })

  it('follows the card width both ways', async () => {
    await at(0)
    resize(1250)
    await waitFor(() => expect(level()).toBe(3))
    resize(1300 + SQUEEZE_SLACK - 1)
    expect(level()).toBe(3)
    resize(2000)
    await waitFor(() => expect(level()).toBe(0))
    expect(row('dev').querySelector('.row-id')).toBeTruthy()
  })
})
