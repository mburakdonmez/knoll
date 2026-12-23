import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { Den } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch } from '../test/helpers'
import ScreenPage from './ScreenPage'

vi.mock('./den/VncViewer', () => ({
  VncViewer: ({ onStart }: { onStart?: () => void }) => <div>display {onStart ? 'with Start' : 'without Start'}</div>,
}))

function renderScreen(over: Partial<Den>) {
  const den: Den = {
    id: 'b1',
    name: 'dev',
    node_id: 'n1',
    kind: 'desktop',
    engine: 'docker',
    isolation: 'runc',
    image: 'knoll/desktop:7',
    state: 'error',
    resources: {},
    created_at: '2026-10-30T10:00:00Z',
    ...over,
  }
  mockFetch({ 'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den) })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <ScreenPage nodeRef="n1" denId="b1" />
    </AppContext.Provider>,
  )
}

afterEach(() => vi.unstubAllGlobals())

describe('ScreenPage of a den in error', () => {
  it('offers Start', async () => {
    renderScreen({})
    expect(await screen.findByText('display with Start')).toBeTruthy()
  })

  it('offers no Start for a temporary den: an older node deletes it on Start', async () => {
    renderScreen({ delete_on_stop: true })
    expect(await screen.findByText('display without Start')).toBeTruthy()
  })
})
