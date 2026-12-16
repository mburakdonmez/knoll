import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { NodeSummary } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch, type Routes } from '../../test/helpers'
import { RecordFoldersSection } from './RecordFoldersSection'

const P = '/api/v1/nodes/n1/api/v1/record/folders'

const node = (over: Partial<NodeSummary> = {}) =>
  ({ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', version: '0.2.4', ...over }) as NodeSummary

function renderSection(n: NodeSummary, routes: Routes = {}) {
  const calls = mockFetch({
    [`GET ${P}`]: () => json(200, { default: '/home/u/.knoll/recordings', allowed: ['/srv/rec'] }),
    [`PUT ${P}`]: (init) => json(200, { default: '/home/u/.knoll/recordings', ...JSON.parse(String(init?.body)) }),
    ...routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <RecordFoldersSection node={n} />
    </AppContext.Provider>,
  )
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('RecordFoldersSection', () => {
  it('shows the default folder, adds and removes allowed folders, and saves the list', async () => {
    const calls = renderSection(node())
    expect(await screen.findByText('/home/u/.knoll/recordings')).toBeTruthy()
    const list = screen.getByRole('list', { name: 'Allowed folders' })
    expect(within(list).getByText('/srv/rec')).toBeTruthy()
    const save = screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement
    expect(save.disabled).toBe(true)

    fireEvent.change(screen.getByLabelText('Folder path'), { target: { value: ' /Volumes/Media/rec ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove /srv/rec' }))
    fireEvent.click(save)

    await waitFor(() => expect(screen.getByText('Saved.')).toBeTruthy())
    expect(calls.filter((c) => c.method === 'PUT')).toEqual([{ method: 'PUT', path: P, body: { allowed: ['/Volumes/Media/rec'] } }])
  })

  it('shows the 400 text of the API', async () => {
    renderSection(node(), {
      [`PUT ${P}`]: () => json(400, { error: { code: 'bad_request', message: 'folder relative/path is not absolute' } }),
    })
    fireEvent.change(await screen.findByLabelText('Folder path'), { target: { value: 'relative/path' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect((await screen.findByRole('alert')).textContent).toContain('Folder relative/path is not absolute.')
  })

  it('is read only without manage on a relay node', async () => {
    const calls = renderSection(node({ local: false, via: 'relay', allowed: ['view', 'create'] }))
    expect(await screen.findByText('/srv/rec')).toBeTruthy()
    expect(screen.queryByLabelText('Folder path')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Remove /srv/rec' })).toBeNull()
    expect(screen.getByText(/do not give you "manage" on this node/)).toBeTruthy()
    expect(calls.every((c) => c.method === 'GET')).toBe(true)
  })

  it('shows the upgrade chip on a node older than 0.2.4 and never calls the API', () => {
    const calls = renderSection(node({ local: false, via: 'relay', version: '0.2.3', allowed: ['view'] }))
    expect(screen.getByText('Needs Knoll v0.2.4')).toBeTruthy()
    expect(calls).toEqual([])
  })
})
