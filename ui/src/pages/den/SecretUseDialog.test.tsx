import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, NodeSummary, RelayInfo, Secret, SecretUseRequest } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch, type Routes } from '../../test/helpers'
import DenPage from '../DenPage'

vi.mock('./VncViewer', () => ({
  VncViewer: ({ onSecrets }: { onSecrets?: () => void }) => (
    <button type="button" onClick={onSecrets} disabled={!onSecrets}>
      display key
    </button>
  ),
}))
vi.mock('./TerminalView', () => ({ TerminalView: () => <div>terminal</div> }))

const B = '/api/v1/nodes/n1/api/v1/dens/b1'
const P = '/api/v1/profiles/me%40relay/relay/api/v1'

const INFO: Partial<RelayInfo> = { name: 'r', version: '0.2.12', api_features: ['secret_use', 'secrets'], secrets: { enabled: true } }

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
  allowed: ['view', 'use'],
  ...over,
})

const node = (over: Partial<NodeSummary> = {}): Partial<NodeSummary> => ({
  id: 'n1',
  ref: 'n1',
  name: 'gpu-box',
  local: false,
  online: true,
  via: 'relay',
  profile: 'me@relay',
  team_id: 't1',
  team_name: 'Acme',
  version: '0.2.12',
  api_features: ['record', 'secret_use', 'secrets'],
  ...over,
})

const secret = (name: string, over: Partial<Secret> = {}): Secret => ({
  id: name,
  name,
  description: '',
  tags: [],
  version: 1,
  versions: 1,
  size: 8,
  binary: false,
  created_at: '2026-10-01T10:00:00Z',
  updated_at: '2026-10-01T10:00:00Z',
  allowed: ['list', 'use'],
  usable_by: 1,
  ...over,
})

const SECRETS = [secret('db-password', { description: 'Postgres' }), secret('cert', { binary: true }), secret('only-listed', { allowed: ['list'] })]

function renderPage(opts: { den?: Partial<Den>; node?: Partial<NodeSummary>; routes?: Routes; info?: Partial<RelayInfo> } = {}) {
  const calls = mockFetch({
    [`GET ${B}`]: () => json(200, den(opts.den)),
    'GET /api/v1/nodes': () => json(200, [node(opts.node)]),
    [`GET ${B}/recordings`]: () => json(200, []),
    'GET /api/v1/local/recordings': () => json(200, []),
    [`GET ${P}/relay/info`]: () => json(200, opts.info ?? INFO),
    [`GET ${P}/teams/t1/secrets`]: () => json(200, SECRETS),
    [`POST ${B}/secrets/use`]: async (init) => {
      const req = JSON.parse(String(init?.body)) as SecretUseRequest
      if (req.action === 'file') {
        const path = req.path ?? `/tmp/knoll-secret-${req.secret}`
        return json(200, { secret: req.secret, version: 1, action: 'file', path, mode: '0600', owner: 'knoll', delete_at: '2026-11-02T10:10:00Z' })
      }
      return json(200, { secret: req.secret, version: 1, action: req.action, clear_at: '2026-11-02T10:00:30Z' })
    },
    ...opts.routes,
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

const uses = (calls: { method: string; path: string; body?: unknown }[]) => calls.filter((c) => c.method === 'POST' && c.path === `${B}/secrets/use`).map((c) => c.body)

async function openPicker() {
  fireEvent.click(await screen.findByRole('button', { name: 'Secrets' }))
  return screen.findByRole('dialog', { name: 'Use a secret in dev' })
}

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('secret picker on a desktop den', () => {
  it('copies to the den clipboard, cleared after 30 s, and lists only usable secrets', async () => {
    const calls = renderPage()
    const dialog = await openPicker()
    expect(within(dialog).getByText('Team Acme')).toBeTruthy()
    expect(within(dialog).getByRole('radio', { name: 'Clipboard' }).getAttribute('aria-checked')).toBe('true')
    expect((within(dialog).getByRole('checkbox', { name: 'Clear after 30 s' }) as HTMLInputElement).checked).toBe(true)
    const copy = await within(dialog).findByRole('button', { name: 'Copy to den clipboard: db-password' })
    expect(within(dialog).queryByText('only-listed')).toBeNull()
    expect((within(dialog).getByRole('button', { name: 'Copy to den clipboard: cert' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(copy)
    expect(await within(dialog).findByText(/In the den clipboard\. Press Ctrl\+V in the den\./)).toBeTruthy()
    expect(uses(calls)).toEqual([{ secret: 'db-password', action: 'clipboard', clear_after_sec: 30 }])
  })

  it('writes a file and shows the path and the export command', async () => {
    const calls = renderPage()
    const dialog = await openPicker()
    fireEvent.click(within(dialog).getByRole('radio', { name: 'File' }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Write to file: db-password' }))
    const result = await within(dialog).findByText(/Written to the file/)
    const box = result.closest('.callout') as HTMLElement
    expect(within(box).getByLabelText('Path').textContent).toBe('/tmp/knoll-secret-db-password')
    expect(within(box).getByLabelText('Command').textContent).toBe('export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)"')
    expect(within(box).getByRole('button', { name: 'Copy path' })).toBeTruthy()
    expect(within(box).getByRole('button', { name: 'Copy command' })).toBeTruthy()
    expect(box.textContent).toContain('Knoll deletes it at')
    expect(uses(calls)).toEqual([{ secret: 'db-password', action: 'file', delete_after_sec: 600 }])
  })

  it('sends the /tmp path, a typed path and no delete time', async () => {
    const calls = renderPage()
    const dialog = await openPicker()
    fireEvent.click(within(dialog).getByRole('radio', { name: 'File' }))
    fireEvent.click(within(dialog).getByRole('radio', { name: '/tmp/knoll-secret-<name>' }))
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /^Delete after/ }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Write to file: db-password' }))
    await within(dialog).findByText(/Written to the file/)
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Other path' }))
    fireEvent.change(within(dialog).getByLabelText('File path'), { target: { value: '/etc/passwd' } })
    expect(within(dialog).getByText(/Use a path in \/tmp\//)).toBeTruthy()
    expect((within(dialog).getByRole('button', { name: 'Write to file: db-password' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.change(within(dialog).getByLabelText('File path'), { target: { value: '/home/knoll/.pgpass' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Write to file: db-password' }))
    await waitFor(() => expect(uses(calls)).toHaveLength(2))
    expect(uses(calls)).toEqual([
      { secret: 'db-password', action: 'file', path: '/tmp/knoll-secret-db-password' },
      { secret: 'db-password', action: 'file', path: '/home/knoll/.pgpass' },
    ])
  })

  it('types a secret', async () => {
    const calls = renderPage()
    const dialog = await openPicker()
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Type' }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Type it: db-password' }))
    expect(await within(dialog).findByText('Typed db-password in the den.')).toBeTruthy()
    expect(uses(calls)).toEqual([{ secret: 'db-password', action: 'type' }])
  })

  it('opens on the clipboard action from the Display toolbar', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'display key' }))
    const dialog = await screen.findByRole('dialog', { name: 'Use a secret in dev' })
    expect(within(dialog).getByRole('radio', { name: 'Clipboard' }).getAttribute('aria-checked')).toBe('true')
  })

  it('shows a 403 of the relay', async () => {
    renderPage({ routes: { [`POST ${B}/secrets/use`]: () => json(403, { error: { code: 'forbidden', message: 'your role or the team rules do not allow use on secret db-password' } }) } })
    const dialog = await openPicker()
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Copy to den clipboard: db-password' }))
    expect((await within(dialog).findByRole('alert')).textContent).toContain('Not allowed')
  })
})

describe('secret picker on a shell den', () => {
  it('offers only the file action, as the primary button', async () => {
    const calls = renderPage({ den: { kind: 'shell', image: 'knoll/shell:7' } })
    const dialog = await openPicker()
    expect(within(dialog).queryByRole('radiogroup', { name: 'Action' })).toBeNull()
    const write = await within(dialog).findByRole('button', { name: 'Write to file: db-password' })
    expect(write.className).toContain('primary')
    expect(within(dialog).queryByRole('button', { name: /clipboard/ })).toBeNull()
    fireEvent.click(write)
    await within(dialog).findByText(/Written to the file/)
    expect(uses(calls)).toEqual([{ secret: 'db-password', action: 'file', delete_after_sec: 600 }])
  })
})

describe('secret picker: disabled states', () => {
  it('needs Knoll v0.2.12 on an old node', async () => {
    const calls = renderPage({ node: { version: '0.2.11', api_features: ['record', 'secrets'] } })
    const dialog = await openPicker()
    expect(await within(dialog).findByText('Needs Knoll v0.2.12')).toBeTruthy()
    const copy = await within(dialog).findByRole('button', { name: 'Copy to den clipboard: db-password' })
    expect((copy as HTMLButtonElement).disabled).toBe(true)
    expect(uses(calls)).toEqual([])
  })

  it('says that a local den has no secrets', async () => {
    renderPage({ node: { via: 'local', local: true, profile: undefined, team_id: undefined, team_name: undefined } })
    const dialog = await openPicker()
    expect(await within(dialog).findByText('Secrets come from a team on a relay. This den is local.')).toBeTruthy()
  })

  it('waits for a stopped den to run', async () => {
    renderPage({ den: { state: 'stopped' } })
    const dialog = await openPicker()
    expect(await within(dialog).findByText('Start the den first.')).toBeTruthy()
  })

  it('links to the Secrets page when no secret may be used', async () => {
    renderPage({ routes: { [`GET ${P}/teams/t1/secrets`]: () => json(200, [secret('only-listed', { allowed: ['list'] })]) } })
    const dialog = await openPicker()
    expect((await within(dialog).findByRole('link', { name: 'Open Secrets' })).getAttribute('href')).toBe('/secrets')
  })
})

describe('secret picker: TOTP secrets', () => {
  const TOTP_INFO: Partial<RelayInfo> = { ...INFO, version: '0.2.15', api_features: ['secret_use', 'secrets', 'totp'] }
  const totp = secret('github-2fa', { kind: 'totp', totp: { issuer: 'GitHub', account: 'ops@acme.dev', algorithm: 'SHA1', digits: 6, period: 30 } })
  const routes: Routes = {
    [`GET ${P}/teams/t1/secrets`]: () => json(200, [totp]),
    [`POST ${B}/secrets/use`]: async (init) => {
      const req = JSON.parse(String(init?.body)) as SecretUseRequest
      const base = { secret: req.secret, version: 1, value: req.value, expires_at: req.value === 'otp' ? '2026-11-02T10:00:30Z' : undefined }
      if (req.action === 'file') return json(200, { ...base, action: 'file', path: '/tmp/knoll-secret-github-2fa', delete_at: '2026-11-02T10:00:30Z' })
      return json(200, { ...base, action: req.action, clear_at: '2026-11-02T10:00:30Z' })
    },
  }

  it('gives the code by default, with the code expiry in the options and the result', async () => {
    const calls = renderPage({ info: TOTP_INFO, routes })
    const dialog = await openPicker()
    const choice = await within(dialog).findByRole('radiogroup', { name: 'TOTP secrets give' })
    expect(within(choice).getByRole('radio', { name: 'Code' }).getAttribute('aria-checked')).toBe('true')
    expect(within(choice).getByRole('radio', { name: 'Secret' }).getAttribute('aria-checked')).toBe('false')
    expect((within(dialog).getByRole('checkbox', { name: 'Clear when the code expires' }) as HTMLInputElement).checked).toBe(true)
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Copy to den clipboard: github-2fa' }))
    expect(await within(dialog).findByText(/The code is in the den clipboard\./)).toBeTruthy()
    expect(within(dialog).getByRole('status').textContent).toContain('The code expires at')
    expect(uses(calls)).toEqual([{ secret: 'github-2fa', action: 'clipboard', clear_after_sec: 30, value: 'otp' }])

    fireEvent.click(within(dialog).getByRole('radio', { name: 'File' }))
    expect(within(dialog).getByRole('checkbox', { name: 'Delete when the code expires' })).toBeTruthy()
    expect(within(dialog).queryByRole('spinbutton', { name: 'Minutes' })).toBeNull()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Write to file: github-2fa' }))
    await within(dialog).findByText(/Wrote the code to the file/)
    expect(uses(calls)[1]).toEqual({ secret: 'github-2fa', action: 'file', delete_after_sec: 600, value: 'otp' })
  })

  it('sends value secret when the user picks Secret', async () => {
    const calls = renderPage({ info: TOTP_INFO, routes })
    const dialog = await openPicker()
    fireEvent.click(within(await within(dialog).findByRole('radiogroup', { name: 'TOTP secrets give' })).getByRole('radio', { name: 'Secret' }))
    expect(within(dialog).getByRole('checkbox', { name: 'Clear after 30 s' })).toBeTruthy()
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Copy to den clipboard: github-2fa' }))
    await within(dialog).findByText(/In the den clipboard\./)
    expect(uses(calls)).toEqual([{ secret: 'github-2fa', action: 'clipboard', clear_after_sec: 30, value: 'secret' }])
  })

  it('has no choice for plain secrets or on a relay without the totp feature', async () => {
    const calls = renderPage({ routes })
    const dialog = await openPicker()
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Copy to den clipboard: github-2fa' }))
    await within(dialog).findByRole('status')
    expect(within(dialog).queryByRole('radiogroup', { name: 'TOTP secrets give' })).toBeNull()
    expect(uses(calls)).toEqual([{ secret: 'github-2fa', action: 'clipboard', clear_after_sec: 30 }])
  })

  it('has no choice when the team has only plain secrets', async () => {
    renderPage({ info: TOTP_INFO })
    const dialog = await openPicker()
    await within(dialog).findByRole('button', { name: 'Copy to den clipboard: db-password' })
    expect(within(dialog).queryByRole('radiogroup', { name: 'TOTP secrets give' })).toBeNull()
    expect(within(dialog).getByRole('checkbox', { name: 'Clear after 30 s' })).toBeTruthy()
  })
})
