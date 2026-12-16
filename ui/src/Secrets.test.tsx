import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { App } from './App'
import { ApiClient } from './api/client'
import { RelayApi } from './api/relay'
import { SESSION_TOKEN_KEY } from './api/token'
import type { RelayInfo, Secret, SecretsStoreStatus, Team } from './api/types'
import { RevealedValue, SecretReveal } from './pages/team/SecretReveal'
import { SecretCode, ShownCode } from './pages/team/SecretCode'
import { AuditDetail } from './pages/team/SecretDetails'
import { auditDetailParts } from './lib/secrets'
import { json, mockFetch, type Routes } from './test/helpers'

const PLANS: RelayInfo['plans'] = {
  enabled: false,
  free_members: 0,
  free_nodes: 0,
  free_dens: 0,
  free_seats: 0,
  seat_members: 0,
  seat_nodes: 0,
  seat_dens: 0,
  seat_price_usd: 0,
  billing: false,
}
const OLD: RelayInfo = { name: 'r', version: '0.2.3', signup: 'open', plans: PLANS, email_login: false, device_login: true, api_features: ['upgrade'] }
const NEW: RelayInfo = { ...OLD, version: '0.2.4', api_features: ['secrets', 'upgrade'], secrets: { enabled: true } }
const USER = { id: 'u1', email: 'demo@x.org', email_verified: true }
const DAY = 864e5

const team = (over: Partial<Team> = {}): Team => ({
  id: 't1',
  slug: 'acme',
  name: 'Acme',
  role: 'owner',
  plan: { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' },
  usage: { members: 2, nodes: 0, dens: 0 },
  settings: { member_node_actions: ['view', 'create'], member_den_actions: ['view'], member_secret_actions: ['list', 'use'] },
  ...over,
})

const secret = (over: Partial<Secret> = {}): Secret => ({
  id: 's1',
  name: 'db-password',
  description: 'Postgres',
  tags: ['prod'],
  version: 2,
  versions: 2,
  size: 12,
  binary: false,
  created_at: new Date(Date.now() - 10 * DAY).toISOString(),
  updated_at: new Date(Date.now() - DAY).toISOString(),
  allowed: ['list', 'use', 'read', 'write', 'delete', 'manage'],
  usable_by: 2,
  ...over,
})

function relayApp(path: string, routes: Routes, info: RelayInfo = NEW, t: Team = team(), operator = false) {
  localStorage.setItem(SESSION_TOKEN_KEY, 'ws_test')
  window.history.replaceState(null, '', path)
  const calls = mockFetch({
    'GET /api/v1/me': () => json(200, { context: 'relay', user: USER, team: t, teams: [t], version: 't', operator }),
    'GET /api/v1/relay/info': () => json(200, info),
    'GET /api/v1/teams/t1': () => json(200, t),
    'GET /api/v1/nodes': () => json(200, []),
    ...routes,
  })
  render(<App />)
  return calls
}

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.history.replaceState(null, '', '/')
})

describe('team secrets: feature gating', () => {
  it('has no Secrets tab on a relay older than 0.2.4', async () => {
    relayApp('/teams/t1/members', { 'GET /api/v1/teams/t1/members': () => json(200, []) }, OLD)
    await screen.findByRole('tab', { name: 'Rules' })
    await waitFor(() => expect(screen.queryByRole('tab', { name: 'Secrets' })).toBeNull())
  })

  it('shows the Secrets tab and the store card only to the operator', async () => {
    const status: SecretsStoreStatus = {
      enabled: true,
      store: 'keychain',
      setting: 'auto',
      health: 'ok',
      detail: 'The key is in the keychain.',
      key_id: 'k1',
      keys: 1,
      secrets: 1,
      versions: 2,
    }
    relayApp(
      '/teams/t1/secrets',
      { 'GET /api/v1/teams/t1/secrets': () => json(200, [secret()]), 'GET /api/v1/admin/secrets': () => json(200, status) },
      NEW,
      team(),
      true,
    )
    expect(await screen.findByRole('tab', { name: 'Secrets' })).toBeTruthy()
    const card = await screen.findByRole('region', { name: 'Secret store' })
    expect(await within(card).findByText('keychain')).toBeTruthy()
    expect(within(card).getByText('Ready')).toBeTruthy()
  })
})

describe('team secrets: list and dialogs', () => {
  it('lists secrets with expiry chips and only the allowed actions', async () => {
    relayApp('/teams/t1/secrets', {
      'GET /api/v1/teams/t1/secrets': () =>
        json(200, [
          secret({ expires_at: new Date(Date.now() + 5 * DAY).toISOString() }),
          secret({ id: 's2', name: 'old-token', tags: null, expires_at: new Date(Date.now() - DAY).toISOString(), allowed: ['list', 'use'], usable_by: 1 }),
        ]),
    })
    const table = await screen.findByRole('table', { name: 'Secrets' })
    const [, first, second] = within(table).getAllByRole('row')
    expect(within(first).getByText(/^Expires /).className).toContain('warn-chip')
    expect(within(first).getByRole('button', { name: 'Reveal db-password' })).toBeTruthy()
    expect(within(second).getByText(/^Expired /).className).toContain('danger-chip')
    expect(within(second).getByText('1 member')).toBeTruthy()
    expect(within(second).queryByRole('button', { name: 'Reveal old-token' })).toBeNull()
    expect(within(second).queryByRole('button', { name: 'Delete old-token' })).toBeNull()
  })

  it('creates a secret with a hidden value, tags and the text encoding', async () => {
    const calls = relayApp('/teams/t1/secrets', {
      'GET /api/v1/teams/t1/secrets': () => json(200, []),
      'POST /api/v1/teams/t1/secrets': () => json(201, secret()),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'New secret' }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText(/^Name/), { target: { value: 'api-key' } })
    fireEvent.change(within(dialog).getByLabelText(/^Tags/), { target: { value: 'prod, ci' } })
    const value = within(dialog).getByLabelText('Value') as HTMLInputElement
    expect(value.type).toBe('password')
    fireEvent.change(value, { target: { value: 's3cret' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create secret' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/v1/teams/t1/secrets')).toBe(true))
    const post = calls.find((c) => c.method === 'POST')!
    expect(post.body).toEqual({ name: 'api-key', value: 's3cret', encoding: 'text', tags: ['prod', 'ci'] })
  })

  it('generates a value of 43 URL-safe characters', async () => {
    relayApp('/teams/t1/secrets', { 'GET /api/v1/teams/t1/secrets': () => json(200, []) })
    fireEvent.click(await screen.findByRole('button', { name: 'New secret' }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Generate' }))
    expect((within(dialog).getByLabelText('Value') as HTMLInputElement).value).toMatch(/^[A-Za-z0-9_-]{43}$/)
  })

  it('deletes only after the user types the name', async () => {
    const calls = relayApp('/teams/t1/secrets', {
      'GET /api/v1/teams/t1/secrets': () => json(200, [secret()]),
      'DELETE /api/v1/teams/t1/secrets/db-password': () => new Response(null, { status: 204 }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Delete db-password' }))
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Delete secret' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(dialog).getByLabelText(/Type/), { target: { value: 'db-passwor' } })
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(dialog).getByLabelText(/Type/), { target: { value: 'db-password' } })
    expect(confirm.disabled).toBe(false)
    fireEvent.click(confirm)
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE')).toBe(true))
  })

  it('saves the member defaults on secrets in the team settings', async () => {
    const calls = relayApp('/teams/t1/settings', { 'PATCH /api/v1/teams/t1': () => json(200, team()) })
    const form = await screen.findByRole('form', { name: 'Team settings' })
    const group = within(form).getByRole('group', { name: 'On secrets' })
    fireEvent.click(within(group).getByRole('checkbox', { name: /^read / }))
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    const patch = calls.find((c) => c.method === 'PATCH')!
    expect(patch.body?.settings).toMatchObject({ member_secret_actions: ['list', 'use', 'read'] })
  })

  it('does not send secret defaults to an older relay', async () => {
    const calls = relayApp('/teams/t1/settings', { 'PATCH /api/v1/teams/t1': () => json(200, team()) }, OLD)
    const form = await screen.findByRole('form', { name: 'Team settings' })
    expect(within(form).queryByRole('group', { name: 'On secrets' })).toBeNull()
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(calls.find((c) => c.method === 'PATCH')!.body?.settings).not.toHaveProperty('member_secret_actions')
  })
})

describe('audit detail', () => {
  const members = [
    { user: { id: '45527e802807ceb0', email: 'ann@x.org', name: 'Ann', email_verified: true }, role: 'member' as const, groups: [], joined_at: '' },
  ]
  it('maps user ids to emails, names on hover, and marks deleted users', () => {
    const parts = auditDetailParts('user:45527e802807ceb0: deny use; user:0123456789abcdef left', members)
    expect(parts).toEqual([
      { id: '45527e802807ceb0', email: 'ann@x.org', name: 'Ann', deleted: false },
      ': deny use; ',
      { id: '0123456789abcdef', email: '', name: '', deleted: true },
      ' left',
    ])
    render(<AuditDetail detail="user:45527e802807ceb0: deny use (rule r1)" members={members} />)
    const ann = screen.getByText('ann@x.org')
    expect(ann.getAttribute('title')).toBe('Ann')
    expect(screen.queryByText(/45527e802807ceb0/)).toBeNull()
  })
  it('shows "deleted user" for an id that is not a member', () => {
    render(<AuditDetail detail="user:0123456789abcdef: allow read" members={members} />)
    expect(screen.getByText('deleted user').getAttribute('title')).toBe('User 0123456789abcdef')
  })
})

describe('reveal', () => {
  it('asks first, then shows the value of the asked version', async () => {
    const calls = mockFetch({
      'POST /api/v1/teams/t1/secrets/db-password/reveal': () => json(200, { name: 'db-password', version: 1, encoding: 'text', value: 'hunter2' }),
    })
    const relay = new RelayApi(new ApiClient({ getToken: () => 't' }), '')
    render(<SecretReveal relay={relay} teamId="t1" name="db-password" version={1} onClose={() => {}} />)
    expect(screen.queryByText('hunter2')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Show value' }))
    expect(await screen.findByText('hunter2')).toBeTruthy()
    expect(calls[0].body).toEqual({ version: 1 })
  })

  it('hides the value after 30 s and counts down', () => {
    vi.useFakeTimers()
    const onHide = vi.fn()
    render(<RevealedValue value={{ name: 'db-password', version: 2, encoding: 'text', value: 'hunter2' }} onHide={onHide} />)
    expect(screen.getByRole('timer').textContent).toBe('Hides in 30 s')
    act(() => vi.advanceTimersByTime(10_000))
    expect(screen.getByRole('timer').textContent).toBe('Hides in 20 s')
    act(() => vi.advanceTimersByTime(19_000))
    expect(onHide).not.toHaveBeenCalled()
    act(() => vi.advanceTimersByTime(1_000))
    expect(onHide).toHaveBeenCalledTimes(1)
  })
})

describe('rules on secrets', () => {
  const routes: Routes = {
    'GET /api/v1/teams/t1/rules': () => json(200, []),
    'GET /api/v1/teams/t1/members': () => json(200, []),
    'GET /api/v1/teams/t1/groups': () => json(200, [{ id: 'g-ops', name: 'ops', members: [] }]),
    'GET /api/v1/teams/t1/secrets': () => json(200, [secret()]),
    'POST /api/v1/teams/t1/rules': () => json(201, {}),
  }

  it('offers secret resources and reads the rule as a sentence', async () => {
    const calls = relayApp('/teams/t1/rules', routes)
    fireEvent.click(await screen.findByRole('button', { name: 'Add a rule' }))
    const form = await screen.findByRole('form', { name: 'New rule' })
    await waitFor(() => expect(within(form).getAllByRole('option', { name: 'ops' }).length).toBe(1))
    fireEvent.change(within(form).getByLabelText('A group'), { target: { value: 'g-ops' } })
    fireEvent.change(within(form).getByLabelText('What'), { target: { value: 'secret' } })
    fireEvent.change(within(form).getByLabelText('Secret'), { target: { value: 'db-password' } })
    expect(within(form).getByText('group ops: allow list on secret db-password')).toBeTruthy()
    fireEvent.click(within(form).getByRole('checkbox', { name: /^use/ }))
    fireEvent.click(within(form).getByRole('checkbox', { name: /^list/ }))
    fireEvent.click(within(form).getByRole('button', { name: 'Add rule' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ subject: 'group:g-ops', resource: 'secret:db-password', actions: ['use'], effect: 'allow' })
  })

  it('has no secret resources on an older relay', async () => {
    relayApp('/teams/t1/rules', routes, OLD)
    fireEvent.click(await screen.findByRole('button', { name: 'Add a rule' }))
    const what = within(await screen.findByRole('form', { name: 'New rule' })).getByLabelText('What')
    expect(within(what).queryByRole('option', { name: 'One secret' })).toBeNull()
  })
})

describe('TOTP secrets', () => {
  const TOTP: RelayInfo = { ...NEW, version: '0.2.15', api_features: ['secrets', 'totp', 'upgrade'] }
  const github = secret({
    id: 's3',
    name: 'github-2fa',
    description: '',
    kind: 'totp',
    totp: { issuer: 'GitHub', account: 'ops@acme.dev', algorithm: 'SHA1', digits: 6, period: 30 },
  })

  async function openEditor(info: RelayInfo) {
    const calls = relayApp(
      '/teams/t1/secrets',
      { 'GET /api/v1/teams/t1/secrets': () => json(200, []), 'POST /api/v1/teams/t1/secrets': () => json(201, github) },
      info,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'New secret' }))
    return { calls, dialog: await screen.findByRole('dialog') }
  }

  it('parses the value in the editor and creates a TOTP secret', async () => {
    const { calls, dialog } = await openEditor(TOTP)
    const toggle = await within(dialog).findByRole('switch', { name: 'TOTP' })
    expect((toggle as HTMLInputElement).checked).toBe(false)
    fireEvent.click(toggle)
    fireEvent.change(within(dialog).getByLabelText(/^Name/), { target: { value: 'github-2fa' } })
    const value = within(dialog).getByLabelText('otpauth URI or seed')

    fireEvent.change(value, { target: { value: 'otpauth://totp/GitHub:ops%40acme.dev?secret=JBSWY3DPEHPK3PXP&issuer=GitHub&digits=8' } })
    const preview = () => within(dialog).getByLabelText('TOTP value').textContent
    expect(preview()).toBe('IssuerGitHubAccountops@acme.devAlgorithmSHA1Digits8Period30 s')

    fireEvent.change(value, { target: { value: 'jbsw y3dp ehpk 3pxp' } })
    expect(preview()).toBe('Issuer—Account—AlgorithmSHA1Digits6Period30 s')

    fireEvent.change(value, { target: { value: 'JBSWY3DPEHPK3PX1' } })
    expect(within(dialog).getByText(/^Not a TOTP value: the seed is not valid base32/)).toBeTruthy()

    fireEvent.change(value, { target: { value: 'otpauth://totp/x?secret=JBSWY3DPEHPK3PXP&digits=7' } })
    expect(within(dialog).getByText('Not a TOTP value: digits must be 6 or 8.')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create secret' }))
    expect(await within(dialog).findByRole('alert')).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)

    fireEvent.change(value, { target: { value: 'JBSWY3DPEHPK3PXP' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create secret' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ name: 'github-2fa', value: 'JBSWY3DPEHPK3PXP', encoding: 'text', kind: 'totp' })
  })

  it('has no TOTP switch on a relay without the totp feature', async () => {
    const { dialog } = await openEditor(NEW)
    await within(dialog).findByLabelText('Value')
    await waitFor(() => expect(within(dialog).queryByRole('switch', { name: 'TOTP' })).toBeNull())
  })

  it('starts a new version at the current kind and sends a kind change', async () => {
    const calls = relayApp(
      '/teams/t1/secrets',
      { 'GET /api/v1/teams/t1/secrets': () => json(200, [github]), 'PATCH /api/v1/teams/t1/secrets/github-2fa': () => json(200, github) },
      TOTP,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit github-2fa' }))
    const dialog = await screen.findByRole('dialog')
    const toggle = (await within(dialog).findByRole('switch', { name: 'TOTP' })) as HTMLInputElement
    expect(toggle.checked).toBe(true)
    fireEvent.click(toggle)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect((await within(dialog).findByRole('alert')).textContent).toContain('Set the value of the new version.')
    fireEvent.change(within(dialog).getByLabelText('New value (optional)'), { target: { value: 'plain-now' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ value: 'plain-now', encoding: 'text', kind: 'plain' })
  })

  it('lists a TOTP secret with its badge, Show code and Reveal seed', async () => {
    relayApp('/teams/t1/secrets', { 'GET /api/v1/teams/t1/secrets': () => json(200, [github, secret({ id: 's4', name: 'use-only', allowed: ['list'], kind: 'totp' })]) }, TOTP)
    const table = await screen.findByRole('table', { name: 'Secrets' })
    const [, first, second] = within(table).getAllByRole('row')
    expect(within(first).getByText('TOTP')).toBeTruthy()
    expect(within(first).getByText('GitHub · ops@acme.dev')).toBeTruthy()
    expect(within(first).getByRole('button', { name: 'Show code of github-2fa' })).toBeTruthy()
    expect(within(first).getByRole('button', { name: 'Reveal github-2fa' }).textContent).toBe('Reveal seed')
    expect(within(second).queryByRole('button', { name: 'Show code of use-only' })).toBeNull()
  })

  it('shows the code grouped, counts down, then offers a new code', () => {
    vi.useFakeTimers()
    const onNew = vi.fn()
    const otp = { name: 'github-2fa', version: 1, code: '123456', expires_in: 5, expires_at: '2026-11-02T10:00:30Z', period: 30, digits: 6 }
    render(<ShownCode otp={otp} busy={false} onNew={onNew} />)
    expect(screen.getByLabelText('Current code').textContent).toBe('123 456')
    expect(screen.getByRole('timer').textContent).toBe('Expires in 5 s')
    expect(screen.getByRole('button', { name: 'Copy code' })).toBeTruthy()
    expect(screen.getByText(/The relay wrote an entry to the audit log/)).toBeTruthy()
    act(() => vi.advanceTimersByTime(2_000))
    expect(screen.getByRole('timer').textContent).toBe('Expires in 3 s')
    act(() => vi.advanceTimersByTime(3_000))
    expect(screen.getByRole('timer').textContent).toBe('Expired')
    expect(screen.queryByRole('button', { name: 'Copy code' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'New code' }))
    expect(onNew).toHaveBeenCalledTimes(1)
  })

  it('asks the relay for a code once, and again only on New code', async () => {
    let n = 0
    const calls = mockFetch({
      'POST /api/v1/teams/t1/secrets/github-2fa/otp': () => {
        n++
        return json(200, { name: 'github-2fa', version: 1, code: n === 1 ? '11112222' : '33334444', expires_in: 1, expires_at: '2026-11-02T10:00:30Z', period: 30, digits: 8 })
      },
    })
    const relay = new RelayApi(new ApiClient({ getToken: () => 't' }), '')
    render(<SecretCode relay={relay} teamId="t1" name="github-2fa" onClose={() => {}} />)
    expect((await screen.findByLabelText('Current code')).textContent).toBe('1111 2222')
    expect(await screen.findByText('Expired', {}, { timeout: 3_000 })).toBeTruthy()
    expect(calls.length).toBe(1)
    fireEvent.click(screen.getByRole('button', { name: 'New code' }))
    await waitFor(() => expect(screen.getByLabelText('Current code').textContent).toBe('3333 4444'))
    expect(calls.map((c) => [c.method, c.path, c.body])).toEqual([
      ['POST', '/api/v1/teams/t1/secrets/github-2fa/otp', {}],
      ['POST', '/api/v1/teams/t1/secrets/github-2fa/otp', {}],
    ])
  })
})
