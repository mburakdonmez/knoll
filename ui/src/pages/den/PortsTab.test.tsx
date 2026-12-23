import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Entrance } from '../../api/entrances'
import type { Forward } from '../../api/forwards'
import type { ListeningPort, Port } from '../../api/ports'
import type { Den, Me, NodeSummary, RelayInfo } from '../../api/types'
import { AppContext } from '../../app-context'
import { PortsBadge } from '../../components/PortsBadge'
import { openExternal } from '../../lib/openExternal'
import css from '../../styles.css?raw'
import { json, mockFetch, type Routes } from '../../test/helpers'
import { PortsTab } from './PortsTab'

vi.mock('../../lib/openExternal', () => ({ openExternal: vi.fn(async () => {}) }))

const ENT = '/api/v1/entrances'
const FWD = '/api/v1/local/forwards'
const denPath = (nodeId: string) => `/api/v1/nodes/${encodeURIComponent(nodeId)}/api/v1/dens/b1`
const B = denPath('n1')
const PROFILE = 'me@relay.test'
const RELAY_NODE = `${PROFILE}:t1:n9`
const RELAY_INFO = `/api/v1/profiles/${encodeURIComponent(PROFILE)}/relay/api/v1/relay/info`

const den = (over: Partial<Den> = {}): Den => ({
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: { cpus: 2, memory_mb: 4096 },
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const port = (over: Partial<Port> = {}): Port => ({
  port: 8080,
  protocol: 'tcp',
  http: true,
  enabled: true,
  connections: 0,
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const entrance = (over: Partial<Entrance> = {}): Entrance => ({
  ref: 'm:f1',
  id: 'f1',
  kind: 'machine',
  node: 'n1',
  den: 'b1',
  den_name: 'dev',
  remote_port: 8080,
  protocol: 'tcp',
  bind: '127.0.0.1',
  port: 8080,
  mode: 'persistent',
  state: 'listening',
  idle_timeout_sec: 0,
  connections: 0,
  flows: 0,
  bytes_in: 0,
  bytes_out: 0,
  created_by: 'ui',
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const forward = (over: Partial<Forward> = {}): Forward => ({
  id: 'f1',
  node: 'n1',
  den: 'b1',
  remote_port: 8080,
  bind: '127.0.0.1',
  local_port: 8080,
  mode: 'persistent',
  state: 'listening',
  connections: 0,
  bytes_in: 0,
  bytes_out: 0,
  created_by: 'ui',
  created_at: '2026-10-30T10:00:00Z',
  ...over,
})

const listen = (p: number, process?: string, protocol = 'tcp'): ListeningPort => ({ port: p, protocol, address: '0.0.0.0', process })

const ALL_NODE = ['ports', 'udp', 'entrances']
const node = (local: boolean, over: Partial<NodeSummary> = {}) =>
  ({ id: 'n1', ref: 'n1', name: 'laptop', local, via: local ? 'local' : 'relay', api_features: ALL_NODE, ...over }) as NodeSummary

const LOCAL_HUB: Me = { context: 'local', version: '0.2.21', api_features: ['entrances', 'forwards', 'udp'] }
const OLD_HUB: Me = { context: 'local', version: '0.2.7', api_features: ['forwards'] }

const relayInfo = (over: Partial<RelayInfo> = {}): RelayInfo =>
  ({
    name: 'relay',
    version: '0.2.21',
    signup: 'open',
    plans: { enabled: false },
    email_login: false,
    device_login: true,
    api_features: ['routes', 'relay_ports', 'connect', 'entrance_dial', 'entrance_limits'],
    entrances: { modes: ['connect', 'link', 'port', 'public', 'team'], routes: true, relay_ports: '27000-27009' },
    ...over,
  }) as RelayInfo

interface Opts {
  ports?: Port[]
  entrances?: Entrance[]
  forwards?: Forward[]
  listening?: ListeningPort[]
  b?: Den
  mayUse?: boolean
  local?: boolean
  nodeId?: string
  node?: Partial<NodeSummary>
  me?: Me
  info?: RelayInfo
  routes?: Routes
}

/** A den on a relay node of profile PROFILE, team t1. */
const onRelay = (info: RelayInfo = relayInfo(), b: Partial<Den> = {}): Opts => ({
  nodeId: RELAY_NODE,
  local: false,
  node: { id: 'n9', ref: RELAY_NODE, profile: PROFILE, team_id: 't1' },
  info,
  b: den({ allowed: ['view', 'use', 'forward', 'expose.team', 'expose.link', 'expose.public', 'expose.port', 'connect'], ...b }),
})

function renderTab(opts: Opts = {}) {
  const nodeId = opts.nodeId ?? 'n1'
  const base = denPath(nodeId)
  // The fake hub keeps what a write made: the polls after a write must not drop it.
  const ports = [...(opts.ports ?? [])]
  const entrances = [...(opts.entrances ?? [])]
  const putPort = (p: Port) => {
    ports.splice(0, ports.length, ...ports.filter((x) => x.port !== p.port), p)
    return json(200, p)
  }
  const calls = mockFetch({
    [`GET ${base}/ports`]: () => json(200, ports),
    [`GET ${base}/listening`]: () => json(200, opts.listening ?? []),
    [`GET ${ENT}`]: (_init, url) => {
      const lb = url.searchParams.get('listen_den')
      return json(200, { entrances: entrances.filter((e) => (lb ? e.listen_den === lb : e.den === 'b1')), errors: [] })
    },
    [`GET ${FWD}`]: () => json(200, opts.forwards ?? []),
    [`GET ${RELAY_INFO}`]: () => json(200, opts.info ?? relayInfo()),
    'GET /api/v1/nodes': () => json(200, [node(opts.local ?? true, { ref: nodeId, ...opts.node })]),
    [`PUT ${base}/ports/3000`]: (init) => putPort(port({ port: 3000, ...JSON.parse(String(init?.body)) })),
    [`PUT ${base}/ports/8080`]: (init) => putPort(port({ ...(opts.ports?.[0] ?? {}), ...JSON.parse(String(init?.body)) })),
    ...opts.routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const me = opts.me ?? LOCAL_HUB
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  const { container } = render(
    <AppContext.Provider value={state}>
      <PortsTab nodeId={nodeId} den={opts.b ?? den()} active mayUse={opts.mayUse ?? true} />
    </AppContext.Provider>,
  )
  return { calls, client, container, entrances }
}

const writes = (calls: { method: string; path: string; body: Record<string, unknown> | undefined }[]) => calls.filter((c) => c.method !== 'GET')
const table = () => screen.findByRole('table', { name: 'Ports of this den' })
const dialog = () => screen.getByRole('dialog', { name: /Add an entrance/ })
const openAdd = async () => {
  fireEvent.click(await screen.findByRole('button', { name: 'Add an entrance' }))
  return dialog()
}
const portField = (d: HTMLElement) => within(d).getByLabelText('Target port')
/** Selects a kind tab once the relay info has loaded and the tab works. */
const pickKind = async (d: HTMLElement, name: string) => {
  // Query again on each try: a tab that starts to work is a new element (it leaves its Tip).
  const tab = () => within(d).getByRole('tab', { name })
  await waitFor(() => expect(tab().getAttribute('aria-disabled')).toBeNull())
  fireEvent.click(tab())
}

/** POST that makes the entrance like the hub: the next poll lists it. */
const createRoute = (made: Entrance[], extra: Partial<Entrance> = {}): Routes => ({
  [`POST ${ENT}`]: (init) => {
    const req = JSON.parse(String(init?.body)) as Record<string, unknown>
    const e = entrance({ ...(req as Partial<Entrance>), ref: `x:${made.length}`, id: `e${made.length}`, port: (req.port as number) ?? 3000, ...extra })
    made.push(e)
    return json(201, e)
  },
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.mocked(openExternal).mockClear()
})

describe('PortsTab', () => {
  it('groups the entrances of every kind under their target port, with the UDP port apart', async () => {
    renderTab({
      ...onRelay(),
      ports: [port({ port: 8000, name: 'web' }), port({ port: 53, protocol: 'udp' })],
      entrances: [
        entrance({ ref: 'm:a', remote_port: 8000, port: 8000, node: RELAY_NODE }),
        entrance({ ref: 'n:x:b', kind: 'den', remote_port: 8000, port: 18000, listen_den: 'b2', listen_den_name: 'app', node: RELAY_NODE }),
        entrance({ ref: 'r:c', kind: 'route', remote_port: 8000, name: 'shop', url: 'https://apps.test/f/t/shop/', access: { who: 'team' }, node: RELAY_NODE }),
        entrance({ ref: 'r:d', kind: 'relay_port', remote_port: 53, protocol: 'udp', port: 27001, url: 'udp://relay.test:27001', access: { who: 'public' }, flows: 3, node: RELAY_NODE }),
        entrance({ ref: 'r:e', kind: 'connect', remote_port: 8000, name: 'dev', url: 'knoll connect t/dev', access: { who: 'users', users: ['u1'] }, node: RELAY_NODE }),
      ],
    })
    const t = await table()
    const groups = within(t).getAllByRole('rowgroup').slice(1)
    expect(groups.map((g) => g.querySelector('th')?.textContent)).toEqual([expect.stringContaining('8000/tcp'), expect.stringContaining('53/udp')])
    const web = groups[0]
    expect(within(web).getByText('127.0.0.1:8000')).toBeTruthy()
    expect(within(web).getByText('app:18000')).toBeTruthy()
    expect(within(web).getByText('https://apps.test/f/t/shop/')).toBeTruthy()
    expect(within(web).getByText('knoll connect t/dev')).toBeTruthy()
    const dns = groups[1]
    expect(within(dns).getByText('udp://relay.test:27001')).toBeTruthy()
    expect(within(dns).getByText('Public')).toBeTruthy()
    expect(within(dns).getByText('3').closest('.port-conns')?.textContent).toContain('UDP flows')
  })

  it('shows a den entrance that listens in this den under "Ports into other dens"', async () => {
    renderTab({
      entrances: [entrance({ ref: 'n:n1:j', kind: 'den', den: 'b7', den_name: 'train', remote_port: 8888, port: 8888, listen_den: 'b1' })],
    })
    const into = await screen.findByRole('table', { name: 'Ports into other dens' })
    expect(within(into).getByText('127.0.0.1:8888')).toBeTruthy()
    expect(within(into).getByText('→ train:8888')).toBeTruthy()
  })

  it('marks a limited entrance for 60 s after the limit stopped traffic', async () => {
    const now = new Date().toISOString()
    const old = new Date(Date.now() - 120_000).toISOString()
    renderTab({
      entrances: [
        entrance({ ref: 'a', kind: 'route', name: 'a', url: 'https://x/a/', access: { who: 'link' }, limit: { kind: 'requests', at: now, count: 7 } }),
        entrance({ ref: 'b', kind: 'route', name: 'b', url: 'https://x/b/', access: { who: 'link' }, limit: { kind: 'bandwidth', at: old, count: 2 } }),
      ],
    })
    const badge = await screen.findByText('Limited: requests')
    expect(badge.closest('.tip')?.textContent).toContain('7 times')
    expect(screen.queryByText('Limited: bandwidth')).toBeNull()
  })

  it('adds a machine entrance from a listening port and shows it', async () => {
    const made: Entrance[] = []
    const { calls } = renderTab({ listening: [listen(3000, 'node')], routes: { [`GET ${ENT}`]: () => json(200, { entrances: made, errors: [] }), ...createRoute(made) } })
    fireEvent.click(await screen.findByRole('button', { name: '3000 · node' }))
    const d = dialog()
    expect((portField(d) as HTMLInputElement).value).toBe('3000')
    fireEvent.change(within(d).getByLabelText('Bind'), { target: { value: '0.0.0.0' } })
    expect(within(d).getByText('Other devices on your network can connect.')).toBeTruthy()
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    await waitFor(() =>
      expect(writes(calls)).toEqual([
        { method: 'POST', path: ENT, body: { created_by: 'ui', protocol: 'tcp', kind: 'machine', node: 'n1', den: 'b1', remote_port: 3000, bind: '0.0.0.0', mode: 'persistent' } },
      ]),
    )
    expect(await within(await table()).findByText('0.0.0.0:3000')).toBeTruthy()
  })

  it('shows a port-in-use error with "Use N", which sends the request again with that port', async () => {
    const made: Entrance[] = []
    const { calls } = renderTab({
      routes: {
        [`POST ${ENT}`]: (init) => {
          const body = JSON.parse(String(init?.body)) as { port?: number }
          if (body.port === 3000) return json(409, { error: { code: 'conflict', message: 'port 3000 is in use', detail: 'port_in_use', suggested_port: 3001 } })
          return createRoute(made)[`POST ${ENT}`](init, new URL('http://x'))
        },
      },
    })
    const d = await openAdd()
    fireEvent.change(portField(d), { target: { value: '3000' } })
    fireEvent.change(within(d).getByLabelText('Local port'), { target: { value: '3000' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    expect((await within(d).findByRole('alert')).textContent).toContain('Port 3000 is in use')
    fireEvent.click(within(d).getByRole('button', { name: 'Use 3001' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(2))
    expect(writes(calls)[1].body).toMatchObject({ remote_port: 3000, port: 3001 })
  })

  it('public needs the typed name: the confirm sends it with the request', async () => {
    const made: Entrance[] = []
    const { calls } = renderTab({ ...onRelay(), routes: createRoute(made, { kind: 'route', node: RELAY_NODE }) })
    const d = await openAdd()
    await pickKind(d, 'Route')
    fireEvent.change(portField(d), { target: { value: '8000' } })
    expect((within(d).getByLabelText(/^Name/) as HTMLInputElement).value).toBe('dev-8000')
    fireEvent.click(within(d).getByRole('radio', { name: 'Public' }))
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    const confirm = await screen.findByRole('dialog', { name: 'Make it public' })
    const go = within(confirm).getByRole('button', { name: 'Make public' }) as HTMLButtonElement
    expect(go.disabled).toBe(true)
    fireEvent.change(within(confirm).getByRole('textbox'), { target: { value: 'de' } })
    expect(go.disabled).toBe(true)
    expect(writes(calls)).toEqual([])
    fireEvent.change(within(confirm).getByRole('textbox'), { target: { value: 'dev' } })
    expect(go.disabled).toBe(false)
    fireEvent.click(go)
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0].body).toMatchObject({ kind: 'route', name: 'dev-8000', remote_port: 8000, mode: 'persistent', access: { who: 'public' }, confirm: 'dev' })
  })

  it('a relay port always asks for the typed name', async () => {
    const made: Entrance[] = []
    const { calls } = renderTab({ ...onRelay(), routes: createRoute(made, { kind: 'relay_port', node: RELAY_NODE }) })
    const d = await openAdd()
    await pickKind(d, 'Relay port')
    expect(within(d).getByText('Range 27000-27009')).toBeTruthy()
    fireEvent.change(portField(d), { target: { value: '5432' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    const confirm = await screen.findByRole('dialog', { name: 'Make it public' })
    fireEvent.change(within(confirm).getByRole('textbox'), { target: { value: 'dev' } })
    fireEvent.click(within(confirm).getByRole('button', { name: 'Make public' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0].body).toMatchObject({ kind: 'relay_port', remote_port: 5432, access: { who: 'public' }, confirm: 'dev' })
    expect(writes(calls)[0].body?.name).toBeUndefined()
  })

  it('says why a kind tab is off: no relay team, an old node, an old relay, the operator, a permission', async () => {
    // A node of this machine on Knoll 0.2.20: no relay, no den entrances.
    renderTab({ node: { name: 'studio', api_features: ['ports'] } })
    let d = await openAdd()
    const reason = (tab: string) => {
      fireEvent.click(within(d).getByRole('tab', { name: tab }))
      return within(d).getByRole('note').textContent
    }
    expect(reason('Another den')).toBe('Needs Knoll v0.2.21 on studio.')
    expect(reason('Route')).toBe('Needs a node of a relay team.')
    expect((within(d).getByRole('button', { name: 'Add and start' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(within(d).getByRole('button', { name: 'Close' }))

    // An old relay, then an operator that turned public and relay ports off, and no expose.port.
    vi.unstubAllGlobals()
    document.body.innerHTML = ''
    renderTab(onRelay(relayInfo({ api_features: ['secrets'] })))
    d = await openAdd()
    await waitFor(() => expect(reason('Route')).toBe('Needs Knoll v0.2.21 on the relay.'))
    vi.unstubAllGlobals()
    document.body.innerHTML = ''
    renderTab(onRelay(relayInfo({ entrances: { modes: ['team', 'link'], routes: true, relay_ports: '27000-27009' } }), { allowed: ['view', 'use', 'forward', 'expose.team'] }))
    d = await openAdd()
    await waitFor(() => expect(reason('Relay port')).toBe('The relay operator turned relay ports off.'))
    await pickKind(d, 'Route')
    const pub = within(d).getByRole('radio', { name: 'Public' })
    expect(pub.getAttribute('aria-disabled')).toBe('true')
    expect(pub.closest('.tip')?.textContent).toContain('The relay operator turned public access off')
    const link = within(d).getByRole('radio', { name: 'Secret link' })
    expect(link.closest('.tip')?.textContent).toContain('You need the permission expose.link')
  })

  it('shows what to do for a missing permission', async () => {
    renderTab({
      ...onRelay(),
      routes: {
        [`POST ${ENT}`]: () =>
          json(403, { error: { code: 'forbidden', message: 'you may not share den dev', detail: 'missing_permission', permission: 'expose.team' } }),
      },
    })
    const d = await openAdd()
    await pickKind(d, 'Connect')
    fireEvent.change(portField(d), { target: { value: '22' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    expect((await within(d).findByRole('alert')).textContent).toBe(
      'Permission needed. You may not share den dev. Ask a team manager for the permission expose.team.',
    )
  })

  it('shows the secret link one time after create', async () => {
    const made: Entrance[] = []
    renderTab({
      ...onRelay(),
      routes: {
        [`POST ${ENT}`]: (init) => {
          const req = JSON.parse(String(init?.body)) as Partial<Entrance>
          const e = entrance({ ...req, ref: 'r:l', kind: 'route', node: RELAY_NODE, url: 'https://apps.test/f/t/x/' })
          made.push(e)
          return json(201, { ...e, access: { who: 'link', link: 'https://apps.test/f/t/x/?knoll_link=wl_1' } })
        },
      },
    })
    const d = await openAdd()
    await pickKind(d, 'Route')
    fireEvent.change(portField(d), { target: { value: '8000' } })
    fireEvent.click(within(d).getByRole('radio', { name: 'Secret link' }))
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    expect(await screen.findByText('https://apps.test/f/t/x/?knoll_link=wl_1')).toBeTruthy()
    expect(screen.getByText(/It shows only this time/)).toBeTruthy()
  })

  it('makes a new secret link from the edit dialog', async () => {
    const e = entrance({ ref: 'r:l', kind: 'route', name: 'x', url: 'https://apps.test/f/t/x/', access: { who: 'link' }, node: RELAY_NODE })
    const { calls } = renderTab({
      ...onRelay(),
      entrances: [e],
      routes: { 'PATCH /api/v1/entrances/r%3Al': () => json(200, { ...e, access: { who: 'link', link: 'https://apps.test/f/t/x/?knoll_link=wl_2' } }) },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Edit route x' }))
    const d = screen.getByRole('dialog', { name: /Edit route/ })
    fireEvent.click(within(d).getByLabelText('New link: the old link stops working'))
    fireEvent.click(within(d).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(writes(calls)).toEqual([{ method: 'PATCH', path: '/api/v1/entrances/r%3Al', body: { access: { who: 'link', new_link: true } } }]))
    expect(await screen.findByText('https://apps.test/f/t/x/?knoll_link=wl_2')).toBeTruthy()
  })

  it('sends only the changed route options', async () => {
    const made: Entrance[] = []
    const { calls } = renderTab({ ...onRelay(), routes: createRoute(made, { kind: 'route', node: RELAY_NODE }) })
    const d = await openAdd()
    await pickKind(d, 'Route')
    fireEvent.change(portField(d), { target: { value: '8000' } })
    fireEvent.click(within(within(d).getByRole('group', { name: 'Route options' })).getByLabelText(/^Keep the path/))
    fireEvent.change(within(d).getByLabelText('Origin scheme'), { target: { value: 'https' } })
    fireEvent.click(within(d).getByLabelText(/^Verify the TLS certificate/))
    fireEvent.click(within(within(d).getByRole('group', { name: 'Path rewrites' })).getByRole('button', { name: '+ Add' }))
    fireEvent.change(within(d).getByLabelText('Match'), { target: { value: '^/a/(.*)' } })
    fireEvent.change(within(d).getByLabelText('Replace'), { target: { value: '/$1' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0].body?.route).toEqual({ strip_prefix: false, origin_scheme: 'https', no_tls_verify: false, rewrites: [{ match: '^/a/(.*)', replace: '/$1' }] })
  })

  it('starts, stops and removes an entrance through /api/v1/entrances, and asks first with open connections', async () => {
    const e = entrance({ state: 'stopped' })
    const { calls } = renderTab({
      entrances: [e],
      routes: {
        'PATCH /api/v1/entrances/m%3Af1': (init) => {
          const p = JSON.parse(String(init?.body)) as { running: boolean }
          Object.assign(e, { state: p.running ? 'listening' : 'stopped', connections: p.running ? 2 : 0 })
          return json(200, { ...e })
        },
        'DELETE /api/v1/entrances/m%3Af1': () => new Response(null, { status: 204 }),
      },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Start this machine 127.0.0.1:8080' }))
    await waitFor(() => expect(screen.getByText('Listening')).toBeTruthy())
    fireEvent.click(screen.getByRole('button', { name: 'Remove this machine 127.0.0.1:8080' }))
    expect(screen.getByText(/has 2 open connections/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Remove entrance' }))
    await waitFor(() =>
      expect(writes(calls)).toEqual([
        { method: 'PATCH', path: '/api/v1/entrances/m%3Af1', body: { running: true } },
        { method: 'DELETE', path: '/api/v1/entrances/m%3Af1', body: undefined },
      ]),
    )
  })

  it('filters by kind and protocol', async () => {
    renderTab({
      ports: [port({ port: 53, protocol: 'udp' })],
      entrances: [entrance(), entrance({ ref: 'm:u', id: 'u', remote_port: 53, protocol: 'udp', port: 5353 })],
    })
    await screen.findByText('127.0.0.1:5353')
    fireEvent.change(screen.getByLabelText('Protocol'), { target: { value: 'udp' } })
    expect(screen.queryByText('127.0.0.1:8080')).toBeNull()
    expect(screen.getByText('127.0.0.1:5353')).toBeTruthy()
  })

  it('makes a proxy URL via this machine, and enables HTTP first when the port is not HTTP', async () => {
    const { calls, client } = renderTab({
      ports: [port({ http: false })],
      routes: { 'POST /api/v1/port-urls': () => json(200, { url: 'http://h/p/tok/', browser_url: 'http://p8080-tok.localhost:7777/', expires_at: '2026-10-31T10:00:00Z' }) },
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Proxy URL of port 8080 via this machine' }))
    expect(await screen.findByText('http://p8080-tok.localhost:7777/')).toBeTruthy()
    expect(writes(calls)).toEqual([
      { method: 'PUT', path: `${B}/ports/8080`, body: { enabled: true, http: true } },
      { method: 'POST', path: '/api/v1/port-urls', body: { node: 'n1', den: 'b1', port: 8080 } },
    ])
    fireEvent.click(screen.getByRole('button', { name: 'Open port 8080 via This machine' }))
    expect(openExternal).toHaveBeenCalledWith(client, 'http://p8080-tok.localhost:7777/')
  })

  it('enables a port for proxy URLs only from the Add dialog', async () => {
    const { calls } = renderTab()
    const d = await openAdd()
    fireEvent.change(portField(d), { target: { value: '3000' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Proxy URL only' }))
    await waitFor(() => expect(writes(calls)).toEqual([{ method: 'PUT', path: `${B}/ports/3000`, body: { enabled: true, http: true } }]))
    expect(await screen.findByRole('button', { name: 'Proxy URL of port 3000 via this machine' })).toBeTruthy()
  })

  describe('Relay link', () => {
    const LINK = 'https://apps.test/f/t/dev-8080/?knoll_link=wl_1'
    const quickRoute = (made: Entrance[], name: string, link: string) =>
      createRoute(made, { kind: 'route', node: RELAY_NODE, name, url: `https://apps.test/f/t/${name}/`, access: { who: 'link', idle_expiry_sec: 86400, link } })

    it('is a quick route on the routes host: path rewrite by default, Keep the path on request', async () => {
      const made: Entrance[] = []
      const { calls } = renderTab({ ...onRelay(), ports: [port()], routes: quickRoute(made, 'dev-8080', LINK) })
      const keep = await screen.findByLabelText('Keep the path')
      expect((keep as HTMLInputElement).checked).toBe(false)
      fireEvent.click(keep)
      fireEvent.click(screen.getByRole('button', { name: 'Proxy URL of port 8080 via the relay' }))
      expect(await screen.findByText(LINK)).toBeTruthy()
      expect(writes(calls)).toEqual([
        { method: 'POST', path: ENT, body: { kind: 'route', node: RELAY_NODE, den: 'b1', remote_port: 8080, quick: true, created_by: 'ui', route: { strip_prefix: false } } },
      ])
      expect(calls.some((c) => c.path.endsWith('/port-urls'))).toBe(false)
      expect(screen.getByText(/Relay: A secret link on an address of its own/)).toBeTruthy()
    })

    it('sends strip_prefix true when Keep the path stays off', async () => {
      const made: Entrance[] = []
      const { calls } = renderTab({ ...onRelay(), ports: [port()], routes: quickRoute(made, 'dev-8080', LINK) })
      await screen.findByLabelText('Keep the path')
      fireEvent.click(screen.getByRole('button', { name: 'Proxy URL of port 8080 via the relay' }))
      expect(await screen.findByText(LINK)).toBeTruthy()
      expect(writes(calls)[0].body).toMatchObject({ quick: true, route: { strip_prefix: true } })
    })

    it('stays on the relay address without a routes host, and says why', async () => {
      const relayURLs = `POST /api/v1/profiles/${encodeURIComponent(PROFILE)}/relay/api/v1/port-urls`
      const info = relayInfo({ entrances: { modes: ['connect', 'link', 'port', 'public', 'team'], routes: false, relay_ports: '' } as RelayInfo['entrances'] })
      const { calls } = renderTab({ ...onRelay(info), ports: [port()], routes: { [relayURLs]: () => json(200, { url: 'https://relay.test/p/tok/' }) } })
      expect(await screen.findByText(/The relay operator can set a routes host for them/)).toBeTruthy()
      expect(screen.queryByLabelText('Keep the path')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Proxy URL of port 8080 via the relay' }))
      expect(await screen.findByText('https://relay.test/p/tok/')).toBeTruthy()
      expect(writes(calls)).toEqual([{ method: 'POST', path: relayURLs.slice(5), body: { node: 'n9', den: 'b1', port: 8080 } }])
    })

    it('stays on the relay address without expose.link, and says why', async () => {
      renderTab({ ...onRelay(relayInfo(), { allowed: ['view', 'use', 'forward', 'expose.team'] }), ports: [port()] })
      expect(await screen.findByText(/You need the permission expose.link: Relay links use the relay address/)).toBeTruthy()
      expect(screen.queryByLabelText('Keep the path')).toBeNull()
    })

    it('Proxy URL only in the Add dialog makes the Relay link, with Keep the path', async () => {
      const made: Entrance[] = []
      const link = 'https://apps.test/f/t/dev-3000/?knoll_link=wl_3'
      const { calls } = renderTab({ ...onRelay(), routes: quickRoute(made, 'dev-3000', link) })
      const d = await openAdd()
      fireEvent.change(portField(d), { target: { value: '3000' } })
      fireEvent.click(await within(d).findByLabelText('Keep the path'))
      fireEvent.click(within(d).getByRole('button', { name: 'Proxy URL only' }))
      expect(await screen.findByText(link)).toBeTruthy()
      expect(writes(calls)).toEqual([
        { method: 'PUT', path: `${denPath(RELAY_NODE)}/ports/3000`, body: { enabled: true, http: true } },
        { method: 'POST', path: ENT, body: { kind: 'route', node: RELAY_NODE, den: 'b1', remote_port: 3000, quick: true, created_by: 'ui', route: { strip_prefix: false } } },
      ])
    })

    it('the edit view of the route has Keep the path and Find absolute paths', async () => {
      const e = entrance({
        ref: 'r:q',
        kind: 'route',
        node: RELAY_NODE,
        name: 'dev-8080',
        url: 'https://apps.test/f/t/dev-8080/',
        access: { who: 'link', idle_expiry_sec: 86400 },
        route: { strip_prefix: true, path_fallback: true },
      })
      const { calls } = renderTab({ ...onRelay(), ports: [port()], entrances: [e], routes: { 'PATCH /api/v1/entrances/r%3Aq': (init) => json(200, { ...e, ...JSON.parse(String(init?.body)) }) } })
      fireEvent.click(await screen.findByRole('button', { name: 'Edit route dev-8080' }))
      const d = screen.getByRole('dialog', { name: /Edit route/ })
      const keep = within(d).getByLabelText(/^Keep the path/) as HTMLInputElement
      const fallback = within(d).getByLabelText(/^Find absolute paths/) as HTMLInputElement
      expect([keep.checked, fallback.checked, fallback.disabled]).toEqual([false, true, false])
      fireEvent.click(fallback)
      fireEvent.click(within(d).getByRole('button', { name: 'Save' }))
      await waitFor(() => expect(writes(calls)).toHaveLength(1))
      expect(writes(calls)[0].body?.route).toMatchObject({ strip_prefix: true, path_fallback: false })
      fireEvent.click(await screen.findByRole('button', { name: 'Edit route dev-8080' }))
      const d2 = screen.getByRole('dialog', { name: /Edit route/ })
      fireEvent.click(within(d2).getByLabelText(/^Keep the path/))
      expect((within(d2).getByLabelText(/^Find absolute paths/) as HTMLInputElement).disabled).toBe(true)
    })
  })

  it('uses /api/v1/local/forwards on a hub without entrances', async () => {
    const { calls } = renderTab({
      me: OLD_HUB,
      forwards: [forward({ created_by: 'cli', owner_pid: 4242 })],
      routes: { [`POST ${FWD}`]: () => json(201, forward({ id: 'f2', remote_port: 3000, local_port: 3000 })) },
    })
    expect(await screen.findByText('127.0.0.1:8080')).toBeTruthy()
    expect(screen.getByText('CLI').closest('.tip')?.textContent).toContain('process 4242')
    const d = await openAdd()
    fireEvent.change(portField(d), { target: { value: '3000' } })
    fireEvent.click(within(d).getByRole('button', { name: 'Add and start' }))
    await waitFor(() => expect(writes(calls)).toEqual([{ method: 'POST', path: FWD, body: { node: 'n1', den: 'b1', remote_port: 3000, bind: '127.0.0.1', mode: 'persistent', created_by: 'ui' } }]))
    expect(calls.some((c) => c.path === ENT)).toBe(false)
  })

  it('has no entrance controls in a relay UI without routes', async () => {
    const me: Me = { context: 'relay', version: '0.2.20', team: { id: 't1' } as Me['team'] }
    renderTab({ me, ports: [port()] })
    expect(await screen.findByText('No entrance. Proxy URLs work while the port is enabled.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Stop/ })).toBeNull()
  })

  it('is read-only without "use"', async () => {
    renderTab({ mayUse: false, entrances: [entrance()] })
    expect(await screen.findByText('127.0.0.1:8080')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Add an entrance' })).toBeNull()
    expect(screen.queryByRole('button', { name: /^Stop/ })).toBeNull()
  })

  it('shows the empty state', async () => {
    renderTab()
    expect(await screen.findByText('No ports yet. Add one, or click a listening port.')).toBeTruthy()
  })

  it('a node older than 0.2.3 shows the upgrade chip and never calls the ports API', async () => {
    const { calls } = renderTab({ node: { version: '0.2.2', api_features: ['prepare', 'jobs', 'images'] } })
    expect(await screen.findByText(/Port forwarding needs a newer Knoll on laptop/)).toBeTruthy()
    expect(calls.some((c) => c.path.includes('/ports'))).toBe(false)
  })
})

describe('PortsBadge', () => {
  it.each([
    ['a local node', 'n1', '/dens/n1/b1/ports'],
    ['a node of a relay', RELAY_NODE, '/dens/me%40relay.test%3At1%3An9/b1/ports'],
  ])('links to the Ports tab for %s and lists the ports in its title', (_, nodeRef, href) => {
    render(<PortsBadge nodeRef={nodeRef} den={den({ ports: [3000, 8080] })} />)
    const badge = screen.getByRole('link', { name: '2 forwarded ports of dev' })
    expect(badge.getAttribute('href')).toBe(href)
    expect(badge.getAttribute('title')).toBe('Ports 3000, 8080')
  })

  it('names one port in the singular', () => {
    render(<PortsBadge nodeRef="n1" den={den({ ports: [8080] })} />)
    expect(screen.getByRole('link', { name: '1 forwarded port of dev' }).getAttribute('title')).toBe('Port 8080')
  })

  it('keeps its own color in a table, where other links have the text color', () => {
    // Only the rules that compete: jsdom needs seconds for the full style sheet.
    const rules = css.match(/^[^\n{}]*(?:\.table a|\.port-badge)[^\n{}]*\{[^}]*\}/gm)!
    render(
      <>
        <style>{rules.join('\n')}</style>
        <div className="table compact-table">
          <a href="/x">other</a>
          <PortsBadge nodeRef="n1" den={den({ ports: [8080] })} />
        </div>
        <i style={{ color: 'var(--text)' }}>text</i>
        <i style={{ color: 'var(--primary)' }}>primary</i>
      </>,
    )
    const color = (el: HTMLElement) => getComputedStyle(el).color
    expect(color(screen.getByText('other'))).toBe(color(screen.getByText('text')))
    expect(color(screen.getByTitle('Port 8080'))).toBe(color(screen.getByText('primary')))
    expect(color(screen.getByText('primary'))).not.toBe(color(screen.getByText('text')))
  })

  it('shows nothing without ports', () => {
    const { container, rerender } = render(<PortsBadge nodeRef="n1" den={den({ ports: [] })} />)
    expect(container.innerHTML).toBe('')
    rerender(<PortsBadge nodeRef="n1" den={den()} />)
    expect(container.innerHTML).toBe('')
  })
})
