import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den } from '../../api/types'
import { AppContext } from '../../app-context'
import { SHELL_KEY } from '../../lib/shell'
import { json, mockFetch, type Routes } from '../../test/helpers'
import { ExportDenDialog } from './ExportDenDialog'

const B = '/api/v1/nodes/n1/api/v1/dens/b1'

const den = (over: Partial<Den> = {}): Den => ({
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'shell',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/shell:7',
  state: 'running',
  resources: {},
  created_at: '2026-12-01T10:00:00Z',
  ...over,
})

const archive = () =>
  new Response('archive', { status: 200, headers: { 'Content-Type': 'application/zstd', 'Content-Disposition': 'attachment; filename="dev.den.tar.zst"' } })

function renderDialog(routes: Routes, over: Partial<Den> = {}) {
  const queries: string[] = []
  const calls = mockFetch({
    [`GET ${B}/export`]: (_init, url) => {
      queries.push(url.search)
      return archive()
    },
    ...routes,
  })
  const onExported = vi.fn()
  const onClose = vi.fn()
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <ExportDenDialog open den={den(over)} nodeRef="n1" onClose={onClose} onExported={onExported} />
    </AppContext.Provider>,
  )
  return { calls, queries, onExported, onClose }
}

const exportButton = () => screen.getByRole('button', { name: /^Export/ }) as HTMLButtonElement
const live = () => screen.getByRole('checkbox', { name: 'Copy while it runs' }) as HTMLInputElement

afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.removeItem(SHELL_KEY)
})

describe('ExportDenDialog', () => {
  it('downloads the archive of a running den with a stop by default', async () => {
    const saved: string[] = []
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() })
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      saved.push(this.download)
    })
    const { queries, onExported, onClose } = renderDialog({})
    expect(screen.getByTestId('export-downtime').textContent).toContain('dev stops for a short time')
    expect(screen.queryByTestId('export-live-warning')).toBeNull()
    fireEvent.click(exportButton())
    await waitFor(() => expect(onExported).toHaveBeenCalledWith('Exported dev.den.tar.zst.'))
    expect(queries).toEqual([''])
    expect(saved).toEqual(['dev.den.tar.zst'])
    expect(onClose).toHaveBeenCalled()
  })

  it('copies while it runs with live=true and shows the risk', async () => {
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() })
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    const { queries, onExported } = renderDialog({})
    fireEvent.click(live())
    expect(screen.getByTestId('export-live-warning')).toBeTruthy()
    expect(screen.queryByTestId('export-downtime')).toBeNull()
    fireEvent.click(exportButton())
    await waitFor(() => expect(onExported).toHaveBeenCalled())
    expect(queries).toEqual(['?live=true'])
  })

  it('always copies a den with Delete when stopped while it runs', () => {
    renderDialog({}, { delete_on_stop: true })
    expect(live().checked).toBe(true)
    expect(live().disabled).toBe(true)
    expect(screen.getByTestId('export-temporary')).toBeTruthy()
  })

  it('has no live choice for a stopped den', () => {
    renderDialog({}, { state: 'stopped' })
    expect(screen.queryByRole('checkbox')).toBeNull()
    expect(screen.queryByTestId('export-downtime')).toBeNull()
  })

  it('shows the refusal of the node and stays open', async () => {
    const { onExported, onClose } = renderDialog({
      [`GET ${B}/export`]: () => json(403, { error: { code: 'forbidden', message: 'your role or the team rules do not allow manage here' } }),
    })
    fireEvent.click(exportButton())
    expect(await screen.findByText(/do not allow manage/)).toBeTruthy()
    expect(exportButton().disabled).toBe(false)
    expect(onExported).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  // The webview of the app cannot save a browser download: the app asks where, and the hub writes the file.
  it('asks with the native dialog in the desktop app and has the hub write the file', async () => {
    sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' }))
    const { calls, onExported } = renderDialog({
      'POST /api/v1/desktop/save-dialog': () => json(200, { path: '/Users/me/dev.den.tar.zst', canceled: false }),
      'POST /api/v1/local/den-exports': () => json(200, { path: '/Users/me/dev.den.tar.zst', bytes: 7 }),
    })
    fireEvent.click(live())
    fireEvent.click(exportButton())
    await waitFor(() => expect(onExported).toHaveBeenCalledWith('Saved: /Users/me/dev.den.tar.zst'))
    expect(calls.find((c) => c.path === '/api/v1/desktop/save-dialog')?.body).toMatchObject({ default_name: 'dev.den.tar.zst' })
    expect(calls.find((c) => c.path === '/api/v1/local/den-exports')?.body).toEqual({ node: 'n1', den: 'b1', live: true, path: '/Users/me/dev.den.tar.zst' })
    expect(calls.some((c) => c.path === `${B}/export`)).toBe(false)
  })

  it('does nothing when the native dialog is canceled', async () => {
    sessionStorage.setItem(SHELL_KEY, JSON.stringify({ shell: 'desktop', os: 'darwin' }))
    const { calls, onExported } = renderDialog({ 'POST /api/v1/desktop/save-dialog': () => json(200, { path: '', canceled: true }) })
    fireEvent.click(exportButton())
    await waitFor(() => expect(exportButton().textContent).toBe('Export'))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/desktop/save-dialog')).toBe(true))
    expect(calls.some((c) => c.path === '/api/v1/local/den-exports' || c.path === `${B}/export`)).toBe(false)
    expect(onExported).not.toHaveBeenCalled()
  })
})
