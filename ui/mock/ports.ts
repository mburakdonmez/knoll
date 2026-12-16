import type { IncomingMessage } from 'node:http'
import type { Entrance, EntranceKind, EntrancePatch, EntranceRequest } from '../src/api/entrances.ts'
import type { ListeningPort, Port, PortRequest } from '../src/api/ports.ts'
import type { Den } from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import { hex, json } from './nodes.ts'

// Ports and entrances of the mock: node ports of each den (Node API), and one entrance list of
// the hub (/api/v1/entrances), with the checks of the real hub and relay that the UI shows.

const ports = new WeakMap<Den, Port[]>()
const listening = new WeakMap<Den, ListeningPort[]>()

const portsOf = (b: Den) => {
  let list = ports.get(b)
  if (!list) {
    list = (b.ports ?? []).map((p) => ({ port: p, protocol: 'tcp', http: true, enabled: true, connections: 0, created_at: b.created_at }))
    ports.set(b, list)
  }
  return list
}

/** Keeps Den.ports and udp_ports (the den list badge) equal to the enabled node ports. */
function syncBadge(b: Den) {
  const on = portsOf(b).filter((p) => p.enabled)
  b.ports = on.filter((p) => p.protocol !== 'udp').map((p) => p.port).sort((x, y) => x - y)
  b.udp_ports = on.filter((p) => p.protocol === 'udp').map((p) => p.port).sort((x, y) => x - y)
}

export function setPorts(b: Den, list: Port[], open: ListeningPort[] = []) {
  ports.set(b, list)
  listening.set(b, open)
  syncBadge(b)
}

/** The node ports of b, for a clone: the settings without the open connections. */
export function portSettings(b: Den, createdBy: string): Port[] {
  return portsOf(b).map((p) => ({ ...p, connections: 0, created_by: createdBy, created_at: new Date().toISOString() }))
}

/** Node API: /dens/{id}/ports[/{port}] and /dens/{id}/listening. Null: not a ports path. */
export async function portsApi(b: Den, method: string, sub: string, num: string | undefined, url: URL, req: IncomingMessage): Promise<{ status: number; body?: unknown } | null> {
  const protocol = url.searchParams.get('protocol') === 'udp' ? 'udp' : 'tcp'
  if (sub === 'listening' && method === 'GET') {
    if (b.state !== 'running') throw new HttpError(409, 'conflict', 'the den is not running')
    const all = url.searchParams.get('protocol') === 'all'
    return { status: 200, body: (listening.get(b) ?? []).filter((l) => all || l.protocol !== 'udp') }
  }
  if (sub !== 'ports') return null
  const list = portsOf(b)
  if (!num && method === 'GET') return { status: 200, body: list }
  const port = Number(num)
  const i = list.findIndex((p) => p.port === port && p.protocol === protocol)
  if (method === 'PUT') {
    const body = await json<PortRequest>(req)
    const cur: Port = i >= 0 ? list[i] : { port, protocol, http: false, enabled: true, connections: 0, created_at: new Date().toISOString() }
    const next = { ...cur, ...Object.fromEntries(Object.entries(body).filter(([, v]) => v !== undefined)) }
    if (i >= 0) list[i] = next
    else list.push(next)
    syncBadge(b)
    return { status: 200, body: next }
  }
  if (method === 'DELETE') {
    if (i >= 0) list.splice(i, 1)
    syncBadge(b)
    return { status: 204 }
  }
  return null
}

/** Where a node ref of the hub list points: the den and its names. */
export interface Place {
  den: Den
  /** The team slug of a relay node, for route URLs. */
  teamSlug?: string
  relayHost?: string
}

const ROUTES_HOST = 'apps.relay.example.org'

export class MockEntrances {
  list: Entrance[] = []
  private nextPort = 27010

  constructor(private readonly find: (node: string, den: string) => Place | null) {}

  reset(list: Entrance[] = []) {
    this.list = list
  }

  /** GET /api/v1/entrances with the filters of the hub. */
  query(url: URL): { entrances: Entrance[]; errors: [] } {
    const q = url.searchParams
    const f = (k: string) => q.get(k) ?? ''
    const out = this.list.filter(
      (e) =>
        (!f('node') || e.node === f('node')) &&
        (!f('den') || e.den === f('den')) &&
        (!f('listen_den') || e.listen_den === f('listen_den')) &&
        (!f('kind') || e.kind === f('kind')) &&
        (!f('protocol') || e.protocol === f('protocol')),
    )
    return { entrances: out, errors: [] }
  }

  private get(ref: string) {
    const e = this.list.find((x) => x.ref === ref)
    if (!e) throw new HttpError(404, 'not_found', `entrance ${ref} not found`)
    return e
  }

  /** POST /api/v1/entrances: the checks of the hub and the relay that the UI shows. */
  create(req: EntranceRequest): Entrance {
    const place = this.find(req.node, req.den)
    if (!place) throw new HttpError(404, 'not_found', `den ${req.den} not found`)
    if (req.quick) {
      // The one-click relay link: a link route with an idle expiry of a day; a second click gives the same route a new link.
      const access = { who: 'link' as const, idle_expiry_sec: 86_400, expires_at: new Date(Date.now() + 86_400_000).toISOString() }
      const old = this.list.find((e) => e.kind === 'route' && e.node === req.node && e.den === req.den && e.remote_port === req.remote_port && !!e.access?.idle_expiry_sec)
      if (old) return this.update(old.ref, { running: true, access: { ...access, new_link: true }, route: req.route ?? old.route })
      const base = `${place.den.name.toLowerCase().replace(/[^a-z0-9]+/g, '-')}-${req.remote_port}`
      const name = this.list.some((e) => e.name === base) ? `${base}-${hex(4)}` : base
      return this.create({ ...req, quick: false, name, mode: 'persistent', access })
    }
    const kind: EntranceKind = req.kind
    const protocol = req.protocol ?? 'tcp'
    const relayKind = kind === 'route' || kind === 'relay_port' || kind === 'connect'
    const who = kind === 'relay_port' ? 'public' : req.access?.who
    if ((who === 'public' || kind === 'relay_port') && req.confirm !== place.den.name)
      throw new HttpError(400, 'bad_request', 'type the den name to make it public')
    if (relayKind && !req.name && kind !== 'relay_port') throw new HttpError(400, 'bad_request', 'name is required')
    const name = req.name || (kind === 'relay_port' ? `port-${this.nextPort}` : undefined)
    if (name && this.list.some((e) => e.name === name && e.team_id === place.teamSlug))
      throw new HttpError(409, 'conflict', `the team has an entrance named ${name}`)
    let port = req.port
    if (kind === 'machine' || kind === 'den') {
      port = port || req.remote_port
      const taken = (p: number) => this.list.some((e) => e.kind === kind && e.port === p && e.protocol === protocol && (kind === 'machine' || e.listen_den === req.listen_den))
      if (req.port && taken(req.port)) {
        let free = req.port + 1
        while (taken(free)) free++
        throw new HttpError(409, 'conflict', `port ${req.port} is in use`, { detail: 'port_in_use', suggested_port: free } as unknown as Record<string, string>)
      }
      while (taken(port)) port++
    }
    if (kind === 'relay_port') port = port || this.nextPort++
    const id = `${kind === 'machine' ? 'f' : kind === 'den' ? 'be' : 're'}_${hex(12)}`
    const prefix = kind === 'machine' ? 'm' : kind === 'den' ? `n:${req.listen_node ?? req.node}` : `r:${place.teamSlug ?? ''}`
    const listen = kind === 'den' ? this.find(req.listen_node ?? req.node, req.listen_den ?? '') : null
    const host = place.relayHost ?? 'relay.example.org'
    const url =
      kind === 'route'
        ? `https://${ROUTES_HOST}/f/${place.teamSlug}/${name}/`
        : kind === 'relay_port'
          ? `${protocol}://${host}:${port}`
          : kind === 'connect'
            ? `knoll connect ${place.teamSlug}/${name}`
            : undefined
    const e: Entrance = {
      ref: `${prefix}:${id}`,
      id,
      kind,
      node: req.node,
      den: req.den,
      den_name: place.den.name,
      remote_port: req.remote_port,
      protocol,
      bind: kind === 'machine' || kind === 'den' ? (req.bind ?? '127.0.0.1') : undefined,
      port,
      listen_node: req.listen_node,
      listen_den: req.listen_den,
      listen_den_name: listen?.den.name,
      team_id: relayKind ? place.teamSlug : undefined,
      name,
      url,
      mode: req.mode ?? 'ephemeral',
      state: listen && listen.den.state !== 'running' ? 'waiting' : 'listening',
      message: listen && listen.den.state !== 'running' ? `den ${listen.den.name} is stopped` : undefined,
      idle_timeout_sec: req.idle_timeout_sec ?? (protocol === 'udp' ? 60 : 3600),
      connections: 0,
      flows: 0,
      bytes_in: 0,
      bytes_out: 0,
      access: relayKind ? { ...(req.access ?? { who: 'team' }), who: who ?? 'team' } : undefined,
      route: kind === 'route' ? req.route : undefined,
      created_by: req.created_by ?? 'ui',
      owner: relayKind ? { id: 'u-demo', email: 'demo@knoll.dev', name: 'Demo User', email_verified: true } : undefined,
      created_at: new Date().toISOString(),
    }
    this.list.push(e)
    // The secret link shows one time: the answer has it, the list never.
    if (who === 'link') return { ...e, access: { ...e.access!, link: `${e.url}?knoll_link=wl_${hex(24)}` } }
    return e
  }

  /** PATCH /api/v1/entrances/{ref}. */
  update(ref: string, p: EntrancePatch): Entrance {
    const e = this.get(ref)
    const place = this.find(e.node, e.den)
    if (p.access?.who === 'public' && e.access?.who !== 'public' && p.confirm !== place?.den.name)
      throw new HttpError(400, 'bad_request', 'type the den name to make it public')
    if (p.running === true) Object.assign(e, { state: 'listening', message: undefined })
    if (p.running === false) Object.assign(e, { state: 'stopped', connections: 0, flows: 0 })
    if (p.port !== undefined) e.port = p.port
    if (p.bind !== undefined) e.bind = p.bind
    if (p.mode !== undefined) e.mode = p.mode
    if (p.idle_timeout_sec !== undefined) e.idle_timeout_sec = p.idle_timeout_sec
    if (p.route !== undefined) e.route = p.route
    let link: string | undefined
    if (p.access) {
      const { new_link, ...rest } = p.access
      if (rest.who === 'link' && (new_link || e.access?.who !== 'link')) link = `${e.url}?knoll_link=wl_${hex(24)}`
      e.access = rest
    }
    if (p.running === false && e.kind === 'machine' && e.mode === 'ephemeral') this.list = this.list.filter((x) => x !== e)
    return link ? { ...e, access: { ...e.access!, link } } : e
  }

  remove(ref: string) {
    const e = this.get(ref)
    this.list = this.list.filter((x) => x !== e)
  }

  /** /api/v1/entrances... Null: not an entrances path. */
  async handle(method: string, path: string, url: URL, req: IncomingMessage): Promise<{ status: number; body?: unknown } | null> {
    if (path === '/api/v1/entrances' && method === 'GET') return { status: 200, body: this.query(url) }
    if (path === '/api/v1/entrances' && method === 'POST') return { status: 201, body: this.create(await json<EntranceRequest>(req)) }
    const m = path.match(/^\/api\/v1\/entrances\/([^/]+)$/)
    if (!m) return null
    const ref = decodeURIComponent(m[1])
    if (method === 'GET') return { status: 200, body: this.get(ref) }
    if (method === 'PATCH') return { status: 200, body: this.update(ref, await json<EntrancePatch>(req)) }
    if (method === 'DELETE') {
      this.remove(ref)
      return { status: 204 }
    }
    return null
  }
}
