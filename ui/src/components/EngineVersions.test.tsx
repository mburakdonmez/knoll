import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { Engine, EngineVersion } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch, type Routes } from '../test/helpers'
import { EnginePicker } from './EnginePicker'

const ENGINES = '/api/v1/nodes/n1/api/v1/engines'

const versions = (gvisor = '20261019.0'): EngineVersion[] => [
  {
    component: 'gvisor',
    name: 'gVisor',
    installed: gvisor,
    pinned: '20261130.0',
    outdated: gvisor !== '20261130.0',
    action: 'update_gvisor',
  },
  { component: 'docker', name: 'Docker Engine', installed: '29.0.0', pinned: '29.9.2', outdated: true },
  { component: 'lima', name: 'Lima', installed: '2.2.1', pinned: '2.2.1' },
]

const builtin = (over: Partial<Engine> = {}): Engine => ({
  id: 'builtin',
  name: 'Built-in (gVisor)',
  description: 'Docker Engine with gVisor, run by Knoll.',
  status: 'running',
  default: true,
  isolations: ['runsc', 'runc'],
  actions: ['stop', 'remove', 'update_gvisor', 'set_auto_update'],
  versions: versions(),
  auto_update: { on: false },
  ...over,
})

function renderPicker(routes: Routes) {
  const calls = mockFetch(routes)
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <EnginePicker nodeId="n1" />
    </AppContext.Provider>,
  )
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('EnginePicker built-in versions', () => {
  it('lists the versions and offers Update gVisor old → new when automatic is off', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [builtin()]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin({ job_id: 'job1' })),
    })
    const card = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const list = within(card).getByRole('list', { name: 'Versions' })
    expect(list.textContent).toContain('gVisor 20261019.0 → 20261130.0')
    expect(list.textContent).toContain('Docker Engine 29.0.0 (this Knoll has 29.9.2)')
    expect(list.textContent).toContain('Lima 2.2.1')
    expect((within(card).getByRole('switch') as HTMLInputElement).checked).toBe(false)
    fireEvent.click(within(card).getByRole('button', { name: 'Update gVisor 20261019.0 → 20261130.0' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.body?.action === 'update_gvisor')).toBe(true))
  })

  it('turns the automatic update on with set_auto_update, and hides the button while it is on', async () => {
    let on = false
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [builtin({ auto_update: { on } })]),
      [`POST ${ENGINES}/builtin`]: () => {
        on = true
        return json(200, builtin({ auto_update: { on } }))
      },
    })
    const card = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.click(within(card).getByRole('switch'))
    await waitFor(() =>
      expect(calls.some((c) => c.method === 'POST' && c.body?.action === 'set_auto_update' && c.body?.auto_update === true)).toBe(true),
    )
    await waitFor(() => expect(within(card).getByTestId('gvisor-update-note')).toBeTruthy())
    expect(within(card).queryByRole('button', { name: /Update gVisor/ })).toBeNull()
  })

  it('shows a failed automatic update with its reason and the button', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          builtin({
            auto_update: {
              on: true,
              last: { from: '20261019.0', to: '20261130.0', at: '2026-12-03T10:00:00Z', auto: true, version: '0.2.25', error: 'test failed. Knoll put gVisor 20261019.0 back' },
            },
          }),
        ]),
    })
    const card = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect(within(card).getByTestId('gvisor-update-error').textContent).toContain('Knoll put gVisor 20261019.0 back')
    expect(within(card).getByRole('button', { name: 'Update gVisor 20261019.0 → 20261130.0' })).toBeTruthy()
  })

  it('shows no button on a current engine, and no section on an old node', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          builtin({ versions: versions('20261130.0'), actions: ['stop', 'remove', 'set_auto_update'] }),
          { ...builtin(), id: 'docker', name: 'Docker', versions: undefined, auto_update: undefined },
        ]),
    })
    const card = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect(within(card).getByRole('list', { name: 'Versions' }).textContent).toContain('gVisor 20261130.0Docker')
    expect(within(card).queryByRole('button', { name: /Update gVisor/ })).toBeNull()
    expect(within(screen.getByRole('article', { name: 'Docker' })).queryByTestId('engine-versions')).toBeNull()
  })
})
