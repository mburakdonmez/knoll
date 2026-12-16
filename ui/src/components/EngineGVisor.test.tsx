import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { Engine, EngineGVisor } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch, type Routes } from '../test/helpers'
import { EnginePicker } from './EnginePicker'

const ENGINES = '/api/v1/nodes/n1/api/v1/engines'

const orb = (over: Partial<EngineGVisor> = {}): EngineGVisor => ({
  setup: 'orbstack',
  name: 'OrbStack',
  config: '/Users/me/.orbstack/config/docker.json',
  latest: '20261019.0',
  running: 3,
  ...over,
})

const docker = (over: Partial<Engine> = {}): Engine => ({
  id: 'docker',
  name: 'Docker',
  description: 'Docker',
  status: 'running',
  default: true,
  isolations: ['runc'],
  default_isolation: 'runc',
  actions: ['refresh', 'add_gvisor'],
  gvisor: orb(),
  ...over,
})

function renderPicker(routes: Routes, gvisor = true) {
  const calls = mockFetch(routes)
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <EnginePicker nodeId="n1" gvisor={gvisor} />
    </AppContext.Provider>,
  )
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('EnginePicker gVisor', () => {
  it('offers Add gVisor on OrbStack without runsc, with the restart and the container count in the confirm', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker()]),
      [`POST ${ENGINES}/docker`]: () => json(200, docker({ job_id: 'job1', actions: ['refresh', 'cancel'] })),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByTestId('gvisor-state').textContent).toBe('Add gVisor to run dens on OrbStack in gVisor isolation.')
    expect(within(d).queryByLabelText('Default isolation')).toBeNull()
    fireEvent.click(within(d).getByRole('button', { name: 'Add gVisor' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('/Users/me/.orbstack/config/docker.json')
    expect(dialog.textContent).toContain('3 running containers restart.')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Add gVisor and restart Docker' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.body?.action === 'add_gvisor')).toBe(true))
  })

  it('shows the default isolation choice and Remove gVisor when Knoll added it', async () => {
    const added = docker({
      isolations: ['runc', 'runsc'],
      default_isolation: 'runsc',
      actions: ['refresh', 'set_isolation', 'remove_gvisor'],
      gvisor: orb({ present: true, version: '20261019.0', running: 1 }),
    })
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [added]),
      [`POST ${ENGINES}/docker`]: () => json(200, { ...added, default_isolation: 'runc' }),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByTestId('gvisor-state').textContent).toBe('gVisor 20261019.0, added by Knoll.')
    expect(within(d).queryByRole('button', { name: 'Add gVisor' })).toBeNull()
    const select = within(d).getByLabelText('Default isolation') as HTMLSelectElement
    expect(select.value).toBe('runsc')
    fireEvent.change(select, { target: { value: 'runc' } })
    await waitFor(() => expect(calls.some((c) => c.body?.action === 'set_isolation' && c.body?.isolation === 'runc')).toBe(true))
    fireEvent.click(within(d).getByRole('button', { name: 'Remove gVisor' }))
    expect((await screen.findByRole('dialog')).textContent).toContain('1 running container restarts.')
  })

  it('says that gVisor of the user stays, and shows the hint where Knoll cannot add it', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [docker({ isolations: ['runc', 'runsc'], actions: ['refresh'], gvisor: orb({ setup: 'linux', name: 'Docker Engine', present: true }) })]),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByTestId('gvisor-state').textContent).toContain('Docker Engine has gVisor already. Knoll did not add it')
    expect(within(d).queryByRole('button', { name: /gVisor/ })).toBeNull()
  })

  it('shows one line with a docs link on a Docker that Knoll does not know, and nothing on an old node', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker({ gvisor: undefined, actions: ['refresh'] })]) })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByTestId('gvisor-hint').textContent).toContain('add the runsc runtime to the Docker daemon')
    expect(within(d).getByRole('link', { name: /How to install gVisor/ }).getAttribute('href')).toBe('https://gvisor.dev/docs/user_guide/install/')
  })

  it('hides the gVisor section without the node feature', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker()]) }, false)
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).queryByTestId('engine-gvisor')).toBeNull()
  })
})
