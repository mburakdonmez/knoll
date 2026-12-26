import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Route } from 'wouter'
import { ApiClient } from '../api/client'
import type { Den, Recording } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch } from '../test/helpers'
import DenPage from './DenPage'

vi.mock('./den/VncViewer', () => ({ VncViewer: () => <div>display</div> }))

const B = '/api/v1/nodes/n1/api/v1/dens/b1'

const den = (over: Partial<Den> = {}): Den => ({
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: {},
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const running: Recording = {
  id: 'rec_run',
  where: 'node',
  den_id: 'b1',
  den_name: 'dev',
  state: 'running',
  path: '/rec/dev/live.mp4',
  parts: [],
  audio: false,
  bytes: 0,
  duration_sec: 0,
  started_at: new Date().toISOString(),
}

it('tells what to do for a den whose container is in another engine', async () => {
  renderPage(false, { state: 'stopped', error: 'The container of this den is in another engine.', engine_other: true })
  const note = await screen.findByText('The container of this den is in another engine.')
  expect(note.getAttribute('role')).toBe('status')
})

it('tells why a den shows stopped while its runtime does not answer', async () => {
  renderPage(false, { state: 'stopped', error: 'The Docker runtime does not answer.' })
  const note = await screen.findByText('The Docker runtime does not answer.')
  expect(note.getAttribute('role')).toBe('status')
})

function renderPage(recording: boolean, over: Partial<Den> = {}) {
  const calls = mockFetch({
    [`GET ${B}`]: () => json(200, den({ recording, ...over })),
    'GET /api/v1/nodes': () => json(200, [{ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: ['record'] }]),
    [`GET ${B}/recordings`]: () => json(200, recording ? [running] : []),
    'GET /api/v1/local/recordings': () => json(200, []),
    [`POST ${B}/stop`]: () => json(200, den({ state: 'stopped' })),
    [`POST ${B}/start`]: () => json(200, den()),
    [`POST ${B}/recordings/rec_run/stop`]: () => json(200, { ...running, state: 'done' }),
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <DenPage nodeRef="n1" denId="b1" />
    </AppContext.Provider>,
  )
  return calls
}

const posts = (calls: { method: string; path: string }[]) => calls.filter((c) => c.method === 'POST').map((c) => c.path)
const actions = () => document.querySelector('.page-head .actions') as HTMLElement

afterEach(() => {
  vi.unstubAllGlobals()
  window.history.replaceState(null, '', '/')
})

describe('DenPage while a recording runs', () => {
  it('shows "Stop recording" in the recording bar, not in the den actions', async () => {
    const calls = renderPage(true)
    const stopRec = await screen.findByRole('button', { name: 'Stop recording' })
    expect(stopRec.closest('.rec-bar')).toBeTruthy()
    expect(within(actions()).queryByRole('button', { name: /recording/i })).toBeNull()
    fireEvent.click(stopRec)
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/recordings/rec_run/stop`]))
  })

  it('asks before the den Stop ends the recording', async () => {
    const calls = renderPage(true)
    await screen.findByRole('button', { name: 'Stop recording' })
    fireEvent.click(within(actions()).getByRole('button', { name: 'Stop' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('A recording runs. Stop the den and end the recording?')).toBeTruthy()
    expect(posts(calls)).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop den' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/stop`]))
  })

  it('stops at once when no recording runs', async () => {
    const calls = renderPage(false)
    await screen.findByText('display')
    expect(screen.queryByRole('button', { name: 'Stop recording' })).toBeNull()
    fireEvent.click(within(actions()).getByRole('button', { name: 'Stop' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/stop`]))
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})

describe('DenPage restart notice', () => {
  const why = 'Restart this den so that sudo works in it.'

  it('restarts the den from the notice', async () => {
    const calls = renderPage(false, { engine: 'builtin', isolation: 'runsc', restart_needed: why })
    const notice = (await screen.findByText(why)).closest('.callout') as HTMLElement
    fireEvent.click(within(notice).getByRole('button', { name: 'Restart' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/stop`, `${B}/start`]))
  })

  it('shows no notice without restart_needed', async () => {
    renderPage(false)
    await screen.findByText('display')
    expect(screen.queryByRole('button', { name: 'Restart' })).toBeNull()
  })
})

describe('DenPage of a den in error', () => {
  async function renderError(
    over: Partial<Den> = {},
    features = ['record', 'delete_on_stop'],
    recording = false,
    routes: Parameters<typeof mockFetch>[0] = {},
  ) {
    const current = den({ state: 'error', error: 'not ready after 3m0s', ...over })
    const calls = mockFetch({
      [`GET ${B}`]: () => json(200, current),
      'GET /api/v1/nodes': () => json(200, [{ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: features }]),
      [`GET ${B}/recordings`]: () => json(200, recording ? [running] : []),
      'GET /api/v1/local/recordings': () => json(200, []),
      [`POST ${B}/start`]: () => json(200, den(over)),
      [`POST ${B}/restart`]: () => json(200, den(over)),
      [`POST ${B}/stop`]: () => json(200, { ...current, state: 'stopped', error: undefined, deleted: current.delete_on_stop }),
      ...routes,
    })
    const client = new ApiClient({ getToken: () => 't' })
    const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
    render(
      <AppContext.Provider value={state}>
        <DenPage nodeRef="n1" denId="b1" />
      </AppContext.Provider>,
    )
    await waitFor(() => expect(actions()).toBeTruthy())
    return calls
  }
  const power = () =>
    within(actions())
      .getAllByRole('button')
      .map((b) => b.textContent)
      .filter((t) => t === 'Start' || t === 'Restart' || t === 'Stop')
  const button = (name: string) => within(actions()).findByRole('button', { name }) as Promise<HTMLButtonElement>

  for (const name of ['Start', 'Restart', 'Stop']) {
    it(`offers Start, Restart and Stop, and ${name} sends one call`, async () => {
      const calls = await renderError()
      await button('Restart')
      expect(power()).toEqual(['Start', 'Restart', 'Stop'])
      fireEvent.click(await button(name))
      await waitFor(() => expect(posts(calls)).toEqual([`${B}/${name.toLowerCase()}`]))
      expect(screen.queryByRole('dialog')).toBeNull()
    })
  }

  it.each([
    ['Start', 'stopped'],
    ['Restart', 'error'],
  ] as const)('can stop and delete the den while %s runs, without the error of the start', async (name, state) => {
    let answer!: (r: Response) => void
    const pending = new Promise<Response>((done) => (answer = done))
    const calls = await renderError({ state, error: undefined }, undefined, false, {
      [`POST ${B}/${name.toLowerCase()}`]: () => pending,
      [`POST ${B}/stop`]: () => {
        answer(json(409, { error: { code: 'conflict', message: `The ${name.toLowerCase()} of den dev ended, because a stop came` } }))
        return json(200, den({ state: 'stopped' }))
      },
    })
    fireEvent.click(await button(name))
    const stop = await button('Stop')
    expect(stop.disabled).toBe(false)
    expect((await button('Delete')).disabled).toBe(false)
    expect((await button('Start')).disabled).toBe(true)
    fireEvent.click(stop)
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/${name.toLowerCase()}`, `${B}/stop`]))
    await waitFor(async () => expect((await button('Start')).disabled).toBe(false))
    expect(screen.queryByText(/because a stop came/)).toBeNull()
  })

  it('shows the error of a stop, and the result of the start that goes on', async () => {
    let answer!: (r: Response) => void
    const pending = new Promise<Response>((done) => (answer = done))
    await renderError({ state: 'stopped', error: undefined }, undefined, false, {
      [`POST ${B}/start`]: () => pending,
      [`POST ${B}/stop`]: () => json(409, { error: { code: 'conflict', message: 'the runtime did not end this step' } }),
    })
    fireEvent.click(await button('Start'))
    fireEvent.click(await button('Stop'))
    expect(await screen.findByText(/did not end this step/)).toBeTruthy()
    answer(json(409, { error: { code: 'conflict', message: 'the start failed' } }))
    expect(await screen.findByText(/start failed/)).toBeTruthy()
  })

  it('tells the difference between Start and Restart', async () => {
    await renderError()
    expect((await button('Restart')).title).toMatch(/programs end/)
    expect((await button('Start')).title).toMatch(/programs continue/)
  })

  it('offers only Restart and Stop on a temporary den, and Stop asks first', async () => {
    window.history.replaceState(null, '', '/dens/n1/b1')
    const calls = await renderError({ delete_on_stop: true })
    await button('Restart')
    expect(power()).toEqual(['Restart', 'Stop'])
    fireEvent.click(await button('Stop'))
    const dialog = await screen.findByRole('dialog', { name: 'Stop and delete den' })
    expect(posts(calls)).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop and delete' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/stop`]))
  })

  it.each(['error', 'running'] as const)('tells that a restart can delete a temporary den in the state %s', async (state) => {
    await renderError({ delete_on_stop: true, state })
    expect((await button('Restart')).title).toMatch(/if the den does not start, it is deleted/)
    expect(screen.getByTestId('temporary-note').textContent).toMatch(/Restart keeps it, but deletes it if it does not start again/)
  })

  it('restarts a temporary den with one call', async () => {
    const calls = await renderError({ delete_on_stop: true })
    fireEvent.click(await button('Restart'))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/restart`]))
  })

  it('offers no Restart when the node does not have it', async () => {
    await renderError({}, ['record'])
    await screen.findByRole('button', { name: /Record/ })
    expect(power()).toEqual(['Start', 'Stop'])
  })

  it('disables the actions without use, and says why', async () => {
    await renderError({ allowed: ['view'] })
    await button('Restart')
    for (const name of ['Start', 'Restart', 'Stop']) {
      const btn = await button(name)
      expect(btn.disabled).toBe(true)
      expect(btn.title).toContain('"use" on this den')
    }
  })

  it('disables the actions while a clone copies the den', async () => {
    await renderError({ clone: { role: 'source', job_id: 'j1', peer: 'c1' } })
    await button('Restart')
    for (const name of ['Start', 'Restart', 'Stop']) {
      const btn = await button(name)
      expect(btn.disabled).toBe(true)
      expect(btn.title).toBe('Wait until the copy for the clone ends')
    }
  })

  it('blocks Restart while a recording runs, and Stop asks first', async () => {
    const calls = await renderError({ recording: true }, ['record', 'delete_on_stop'], true)
    await screen.findByRole('button', { name: 'Stop recording' })
    const restart = await button('Restart')
    expect(restart.disabled).toBe(true)
    expect(restart.title).toBe('Stop the recording first')
    fireEvent.click(await button('Stop'))
    expect(await screen.findByRole('dialog', { name: 'Stop den' })).toBeTruthy()
    expect(posts(calls)).toEqual([])
  })
})

describe('DenPage logs and activity tabs', () => {
  it('shows the hint of the Logs tab', async () => {
    window.history.replaceState(null, '', '/dens/n1/b1')
    mockFetch({
      [`GET ${B}`]: () => json(200, den()),
      'GET /api/v1/nodes': () => json(200, [{ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: ['record'] }]),
      [`GET ${B}/logs`]: () => new Response('hello', { status: 200 }),
    })
    const client = new ApiClient({ getToken: () => 't' })
    const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
    render(
      <AppContext.Provider value={state}>
        <Route path="/dens/:node/:id/:tab?">{(p) => <DenPage nodeRef={p.node} denId={p.id} tab={p.tab} />}</Route>
      </AppContext.Provider>,
    )
    fireEvent.click(await screen.findByRole('tab', { name: 'Logs' }))
    expect(screen.getByText("Output of the den's main process")).toBeTruthy()
    fireEvent.click(screen.getByRole('tab', { name: 'Activity' }))
    expect(await screen.findByText('Needs Knoll v0.2.15')).toBeTruthy()
  })
})

describe('DenPage delete when stopped', () => {
  function renderTemp(over: Partial<Den> = {}, routes: Parameters<typeof mockFetch>[0] = {}) {
    let current = den({ delete_on_stop: true, ...over })
    const calls = mockFetch({
      [`GET ${B}`]: () => json(200, current),
      'GET /api/v1/nodes': () =>
        json(200, [{ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: ['record', 'delete_on_stop'] }]),
      'GET /api/v1/local/recordings': () => json(200, []),
      [`POST ${B}/stop`]: () => json(200, { ...current, state: 'stopped', deleted: current.delete_on_stop }),
      [`POST ${B}/restart`]: () => json(200, current),
      [`PATCH ${B}`]: (init) => {
        current = { ...current, delete_on_stop: JSON.parse(String(init?.body)).delete_on_stop }
        return json(200, current)
      },
      ...routes,
    })
    const client = new ApiClient({ getToken: () => 't' })
    const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
    render(
      <AppContext.Provider value={state}>
        <DenPage nodeRef="n1" denId="b1" />
      </AppContext.Provider>,
    )
    return calls
  }
  const toggle = () => screen.getByRole('switch', { name: 'Delete when stopped' }) as HTMLInputElement

  it('shows the badge, asks before Stop, and leaves the page when the stop deleted the den', async () => {
    window.history.replaceState(null, '', '/nodes/n1/dens/b1')
    const calls = renderTemp()
    expect(await screen.findByText('Temporary')).toBeTruthy()
    fireEvent.click(within(actions()).getByRole('button', { name: 'Stop' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop and delete den' })
    expect(posts(calls)).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop and delete' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/stop`]))
    await waitFor(() => expect(window.location.pathname).toBe('/dens'))
  })

  it('restarts with one call, never stop and start', async () => {
    const calls = renderTemp()
    await screen.findByText('Temporary')
    fireEvent.click(await within(actions()).findByRole('button', { name: 'Restart' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/restart`]))
  })

  it('keeps the den, and turns the setting on again', async () => {
    const calls = renderTemp()
    fireEvent.click(await screen.findByRole('button', { name: 'Keep this den' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toEqual([{ delete_on_stop: false }]))
    await waitFor(() => expect(screen.queryByTestId('temporary-note')).toBeNull())
    expect(toggle().checked).toBe(false)
    fireEvent.click(toggle())
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toEqual([{ delete_on_stop: false }, { delete_on_stop: true }]))
  })

  it('keeps a den in the state error, and while it restarts', async () => {
    const calls = renderTemp({ state: 'error', error: 'not ready after 3m0s' }, { [`POST ${B}/restart`]: () => new Promise<Response>(() => {}) })
    fireEvent.click(await screen.findByRole('button', { name: 'Restart' }))
    await waitFor(() => expect(posts(calls)).toEqual([`${B}/restart`]))
    const keep = (await screen.findByRole('button', { name: 'Keep this den' })) as HTMLButtonElement
    expect(keep.disabled).toBe(false)
    expect(toggle().disabled).toBe(false)
    fireEvent.click(keep)
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toEqual([{ delete_on_stop: false }]))
    await waitFor(() => expect(screen.queryByTestId('temporary-note')).toBeNull())
  })

  it.each([
    [{ state: 'creating' }, 'Wait until the den runs'],
    [{ state: 'stopped', error: 'x', engine_other: true }, 'The container of this den is in another engine'],
    [{ state: 'stopped', error: 'The Docker runtime does not answer.' }, 'The runtime of this den must answer first'],
  ] as [Partial<Den>, string][])('cannot keep a den in %o, and says why', async (over, why) => {
    renderTemp(over)
    const keep = (await screen.findByRole('button', { name: 'Keep this den' })) as HTMLButtonElement
    await waitFor(() => expect(toggle().disabled).toBe(true))
    expect(keep.disabled).toBe(true)
    expect(keep.title).toBe(why)
    expect(toggle().title).toBe(why)
  })

  it('cannot turn the setting on while the den is stopped', async () => {
    renderTemp({ delete_on_stop: false, state: 'stopped' })
    await waitFor(() => expect(toggle().disabled).toBe(true))
    expect(toggle().title).toContain('Start the den first')
  })

  it('locks Stop, Restart and turning the setting on while a clone copies the den', async () => {
    const copying = { role: 'source' as const, job_id: 'j1', peer: 'c1' }
    renderTemp({ clone: copying })
    await screen.findByText('Temporary')
    for (const name of ['Stop', 'Restart']) {
      const btn = (await within(actions()).findByRole('button', { name })) as HTMLButtonElement
      expect(btn.disabled).toBe(true)
      expect(btn.title).toBe('Wait until the copy for the clone ends')
    }
    cleanup()
    renderTemp({ delete_on_stop: false, clone: copying })
    await waitFor(() => expect(toggle().disabled).toBe(true))
    expect(toggle().title).toBe('Wait until the copy for the clone ends')
  })
})
