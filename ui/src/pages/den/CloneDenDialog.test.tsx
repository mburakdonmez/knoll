import { describe, expect, it } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, ClonePlan, NodeSummary } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch, nodeEngine, type Routes } from '../../test/helpers'
import { CloneDenDialog } from './CloneDenDialog'

const API = '/api/v1/nodes/n1/api/v1'

const node: NodeSummary = {
  id: 'n1',
  ref: 'n1',
  name: 'laptop',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 1, total: 1 },
  default_engine: 'docker',
  engines: [nodeEngine({ isolations: ['runc', 'runsc'] })],
  ready: true,
  images: [],
  version: '0.2.29',
  api_features: ['clone', 'images', 'jobs'],
}

const den: Den = {
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runsc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: {},
  created_at: '2026-12-01T00:00:00Z',
}

const plan = (over: Partial<ClonePlan> = {}): ClonePlan => ({
  engine: 'docker',
  isolation: 'runsc',
  name: 'dev-copy',
  transfer_bytes: 200_000_000,
  downtime_sec: 45,
  steps: ['stop', 'commit', 'home', 'start-source', 'create'],
  blockers: [],
  warnings: [],
  ...over,
})

function renderDialog(routes: Routes, b: Den = den, n: NodeSummary = node) {
  const calls = mockFetch({
    [`GET ${API}/dens/b1/clone/source`]: () =>
      json(200, { den: b, link_scoped: false, arch: 'amd64', home_volume: true, rootfs_bytes: 1, image_bytes: 1, home_bytes: 1, ports: [], secret_files: 0 }),
    ...routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <CloneDenDialog open den={b} node={n} nodes={[n]} onClose={() => {}} onCloned={() => {}} />
    </AppContext.Provider>,
  )
  return calls
}

describe('CloneDenDialog', () => {
  it('shows the downtime, the steps and the fixed note, and enables Clone without blockers', async () => {
    renderDialog({ [`POST ${API}/clones/check`]: () => json(200, plan()) })
    expect(await screen.findByText(/dev stops for about 45 s while Knoll copies it/)).toBeTruthy()
    expect(screen.getByText('Stop dev')).toBeTruthy()
    expect(screen.getByTestId('clone-note').textContent).toContain('The clone gets no forwards, entrances, routes or secrets. Port settings are copied.')
    expect((screen.getByRole('button', { name: 'Clone' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('disables Copy on arch_mismatch and offers Copy only /home/knoll', async () => {
    const calls = renderDialog({
      [`POST ${API}/clones/check`]: (init) => {
        const body = JSON.parse(String(init?.body))
        return json(200, body.request.root_fs === 'drop' ? plan() : plan({ blockers: [{ code: 'arch_mismatch', message: 'The files are for arm64.' }] }))
      },
    })
    const fix = await screen.findByRole('button', { name: 'Copy only /home/knoll' })
    expect((screen.getByRole('radio', { name: 'Copy' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByTestId('rootfs-help').textContent).toBe('The files are for arm64.')
    expect((screen.getByRole('button', { name: 'Clone' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(fix)
    await waitFor(() => expect((screen.getByRole('button', { name: 'Clone' }) as HTMLButtonElement).disabled).toBe(false))
    const last = calls.filter((c) => c.path.endsWith('/clones/check')).at(-1)!
    expect((last.body!.request as Record<string, unknown>).root_fs).toBe('drop')
  })

  it('shows the live warning and sends live', async () => {
    const calls = renderDialog({ [`POST ${API}/clones/check`]: () => json(200, plan({ downtime_sec: 0 })) })
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Copy while it runs' }))
    expect(screen.getByTestId('live-warning').textContent).toContain('Files in /home/knoll can change during the copy')
    await waitFor(() => {
      const last = calls.filter((c) => c.path.endsWith('/clones/check')).at(-1)!
      expect((last.body!.request as Record<string, unknown>).live).toBe(true)
    })
  })

  it('copies a temporary den while it runs: Copy while it runs is on and locked', async () => {
    const calls = renderDialog({ [`POST ${API}/clones/check`]: () => json(200, plan({ downtime_sec: 0 })) }, { ...den, delete_on_stop: true })
    const live = (await screen.findByRole('checkbox', { name: 'Copy while it runs' })) as HTMLInputElement
    expect(live.checked).toBe(true)
    expect(live.disabled).toBe(true)
    expect(screen.getByTestId('temporary-help').textContent).toContain('a stop would delete it')
    expect(screen.getByTestId('live-warning')).toBeTruthy()
    await waitFor(() => {
      const last = calls.filter((c) => c.path.endsWith('/clones/check')).at(-1)!
      expect((last.body!.request as Record<string, unknown>).live).toBe(true)
    })
    const rm = screen.getByRole('checkbox', { name: 'Delete when stopped' }) as HTMLInputElement
    expect(rm.checked).toBe(false)
  })

  it('sends delete_on_stop only when Delete when stopped is checked', async () => {
    const withRm = { ...node, api_features: [...(node.api_features ?? []), 'delete_on_stop'] }
    const calls = renderDialog(
      {
        [`POST ${API}/clones/check`]: () => json(200, plan()),
        [`POST ${API}/dens/b1/clone`]: () => json(202, { job: { id: 'j1' }, clone: { ...den, id: 'c1', name: 'dev-copy', state: 'creating' } }),
      },
      { ...den, delete_on_stop: true },
      withRm,
    )
    const rm = (await screen.findByRole('checkbox', { name: 'Delete when stopped' })) as HTMLInputElement
    expect(rm.checked).toBe(false)
    expect(rm.disabled).toBe(false)
    await waitFor(() => expect((screen.getByRole('button', { name: 'Clone' }) as HTMLButtonElement).disabled).toBe(false))
    const first = calls.filter((c) => c.path.endsWith('/clones/check')).at(-1)!
    expect((first.body!.request as Record<string, unknown>).delete_on_stop).toBeUndefined()
    fireEvent.click(rm)
    await waitFor(() => {
      const last = calls.filter((c) => c.path.endsWith('/clones/check')).at(-1)!
      expect((last.body!.request as Record<string, unknown>).delete_on_stop).toBe(true)
    })
    await waitFor(() => expect((screen.getByRole('button', { name: 'Clone' }) as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(screen.getByRole('button', { name: 'Clone' }))
    await waitFor(() => {
      const clone = calls.find((c) => c.path.endsWith('/dens/b1/clone'))
      expect(clone?.body?.delete_on_stop).toBe(true)
    })
  })

  it('disables Delete when stopped on a node without the feature', async () => {
    renderDialog({ [`POST ${API}/clones/check`]: () => json(200, plan()) })
    const rm = (await screen.findByRole('checkbox', { name: 'Delete when stopped' })) as HTMLInputElement
    expect(rm.disabled).toBe(true)
  })
})
