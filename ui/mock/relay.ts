import type { IncomingMessage, ServerResponse } from 'node:http'
import type { EntranceLimits, EntranceMode, EntranceSettings, EntranceSettingsRequest, RelayEntrances } from '../src/api/entrances.ts'
import type {
  AdminSettings,
  AdminSettingsRequest,
  AdminTeam,
  AdminTeamRequest,
  AdminUsage,
  AdminUser,
  APIToken,
  APITokenRequest,
  BillingInfo,
  Den,
  DenList,
  Credentials,
  DeviceAuth,
  Group,
  GroupRequest,
  Invite,
  InviteRequest,
  Me,
  Member,
  MetricsList,
  NodeSummary,
  PlanCatalog,
  RelayInfo,
  Role,
  Rule,
  RuleRequest,
  Session,
  SessionInfo,
  SignupMode,
  TagsRequest,
  Team,
  TeamPlan,
  TeamSettings,
  UpdateStatus,
  UpgradeRequest,
  UpdateTeamRequest,
  User,
} from '../src/api/types.ts'
import { DEN_ACTIONS, NODE_ACTIONS, ROLES, SECRET_ACTIONS } from '../src/api/types.ts'
import { ENTRANCE_MODES } from '../src/api/entrances.ts'
import { portRangeError } from '../src/lib/entranceLimits.ts'
import { TAG_RE, actionsFor, parseResource, parseSubject } from '../src/lib/rules.ts'
import { allowed, decide, type Caller, type Target } from './authz.ts'
import { HttpError } from './engines.ts'
import { LINK_LABEL, addUsage, hex, iso, json, nodeApi, nodeInfo, sendJson, type MockNode, type Scope } from './nodes.ts'
import { MockSecrets } from './secrets.ts'
import { MOCK_VERSION, REMOTE_UPGRADE_MS, remoteProgress } from './updates.ts'

// One in-memory relay: users, sessions, teams with members, groups, rules,
// invites, plans and billing, and the nodes linked to its teams.

const DAY = 864e5
const DEFAULT_SETTINGS: TeamSettings = {
  member_node_actions: ['view', 'create'],
  member_den_actions: ['view'],
  member_secret_actions: ['list', 'use'],
}

export interface RelayTeam {
  id: string
  slug: string
  name: string
  created_at: string
  settings: TeamSettings
  members: Map<string, { role: Role; joined_at: string }>
  groups: Group[]
  rules: Rule[]
  invites: (Invite & { token: string })[]
  /** Node id → tags in this team. */
  nodes: Map<string, { tags: string[] }>
  paidSeats: number
  billingStatus: string
}

interface DenMeta {
  team: string
  creator?: string
  tags: string[]
}

interface SessionRow {
  id: string
  userId: string
  client: string
  created: number
  lastUsed: number
  expires: number
}

interface DeviceRow {
  deviceCode: string
  userCode: string
  client: string
  expires: number
  status: 'pending' | 'approved' | 'denied'
  userId?: string
  /** Mock: approve by itself after this time (the browser page is not reachable from the mock). */
  autoApproveUser?: string
  autoApproveAt?: number
}

export interface RelayCall {
  method: string
  /** Path from "/api/v1/..." on. */
  path: string
  url: URL
  token: string
  team: string | null
  req: IncomingMessage
  res: ServerResponse
}

export interface RelayOptions {
  name: string
  /** Public URL, used in links. "" means the origin of the page (relay context). */
  url: string
  plans: boolean
  billing: boolean
  emailLogin: boolean
  signup: SignupMode
  ownerEmail: string
}

const CATALOG: Omit<PlanCatalog, 'enabled' | 'billing'> = {
  free_members: 2,
  free_nodes: 3,
  free_dens: 5,
  free_seats: 2,
  seat_members: 1,
  seat_nodes: 10,
  seat_dens: 100,
  seat_price_usd: 5,
}

export class MockRelay {
  readonly opts: RelayOptions
  readonly nodes: Map<string, MockNode>
  readonly users = new Map<string, { user: User; password: string }>()
  readonly sessions = new Map<string, SessionRow>()
  readonly apiTokens = new Map<string, APIToken & { userId: string; secret: string }>()
  readonly devices = new Map<string, DeviceRow>()
  readonly loginTokens = new Map<string, { userId: string; expires: number }>()
  readonly emailTokens = new Map<string, { userId: string; reusable?: boolean }>()
  readonly verifyTokens = new Map<string, string>()
  readonly pairings = new Map<string, { team: string; expires: number }>()
  readonly teams = new Map<string, RelayTeam>()
  readonly meta = new Map<string, DenMeta>()
  readonly secrets = new MockSecrets((id) => this.users.get(id)?.user)
  /** Mock mail: the last messages, printed by the plugin. */
  onMail: (to: string, text: string) => void = () => {}
  /** The Knoll version of the relay host, and its update status (GET /api/v1/admin/update; none: 404). */
  version = MOCK_VERSION
  update: UpdateStatus | null = null
  /** The upgrade that the operator started: it runs for REMOTE_UPGRADE_MS. A scenario resets it. */
  upgrade?: { start: number; to: string; id: string }

  /** Moves the run of the operator's upgrade on: its steps, then the new version. */
  private advanceUpgrade() {
    const u = this.upgrade
    if (!u || !this.update) return
    const f = Math.min(1, (Date.now() - u.start) / REMOTE_UPGRADE_MS)
    const started_at = new Date(u.start).toISOString()
    const run = { id: u.id, from: this.version, to: u.to, state: 'running' as const, progress: remoteProgress(f, u.to), started_at }
    if (f < 1) {
      this.update = { ...this.update, state: f < 0.25 ? 'downloading' : 'installing', progress: run.progress, run }
      return
    }
    this.version = u.to
    this.update = {
      ...this.update,
      current: u.to,
      latest: u.to,
      state: 'idle',
      error: undefined,
      auth_required: undefined,
      progress: undefined,
      run: { ...run, from: this.update.current, state: 'succeeded', result: `Updated to v${u.to}`, finished_at: new Date().toISOString() },
    }
    this.upgrade = undefined
  }

  constructor(opts: RelayOptions, nodes: Map<string, MockNode>) {
    this.opts = opts
    this.nodes = nodes
  }

  // Entrance settings of the operator (GET and PATCH /api/v1/admin/entrances). null: the flag applies.
  entranceModes: EntranceMode[] = ['connect', 'link', 'public', 'team']
  readonly routesUrlFlag = 'https://apps.relay.example.org'
  routesUrlStored: string | null = null
  readonly relayPortsFlag = '27000-27099'
  relayPortsStored: string | null = null
  limitDefault: EntranceLimits = { bandwidth_bps: 10_000_000, connections: 50, requests_per_min: 600 }
  /** Team id → the override of the default limits. The team "Side project" has one. */
  readonly teamLimits = new Map<string, EntranceLimits>([['t-side', { bandwidth_bps: 2_000_000, connections: 10, requests_per_min: 120 }]])
  signupStored: SignupMode | null = null

  entranceSettings(): EntranceSettings {
    return {
      modes: [...this.entranceModes],
      routes_url: this.routesUrlStored ?? this.routesUrlFlag,
      routes_url_flag: this.routesUrlFlag,
      relay_ports: this.relayPortsStored ?? this.relayPortsFlag,
      relay_ports_flag: this.relayPortsFlag,
      limits: { ...this.limitDefault },
    }
  }

  relayEntrances(): RelayEntrances {
    const s = this.entranceSettings()
    return { modes: s.modes, routes: s.routes_url !== '', ...(s.relay_ports ? { relay_ports: s.relay_ports } : {}) }
  }

  get host(): string {
    return this.opts.url ? new URL(this.opts.url).host : 'relay'
  }

  link(path: string): string {
    return `${this.opts.url}${path}`
  }

  catalog(): PlanCatalog {
    return { ...CATALOG, enabled: this.opts.plans, billing: this.opts.plans && this.opts.billing }
  }

  info(): RelayInfo {
    return {
      name: this.opts.name,
      version: this.version,
      ...(this.update?.latest ? { latest: this.update.latest } : {}),
      signup: this.signupStored ?? this.opts.signup,
      plans: this.catalog(),
      email_login: this.opts.emailLogin,
      device_login: true,
      api_features: [
        'clone',
        'connect',
        'entrance_dial',
        'entrance_limits',
        'manage',
        'metrics',
        'relay_identity',
        'relay_ports',
        'routes',
        'secret_use',
        'secrets',
        'secrets_admin',
        'totp',
        'update_token',
        'upgrade',
      ],
      secrets: { enabled: this.secrets.store.status().health !== 'off', health: this.secrets.store.status().health },
      entrances: this.relayEntrances(),
    }
  }

  // Seeding

  addUser(email: string, password: string, name?: string, id = `u-${hex(6)}`): User {
    const user: User = { id, email, name, email_verified: true, created_at: iso(60 * 24 * 40) }
    this.users.set(id, { user, password })
    return user
  }

  addTeam(name: string, owner: User, id = `t-${hex(6)}`): RelayTeam {
    const t: RelayTeam = {
      id,
      slug: name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || id,
      name,
      created_at: iso(60 * 24 * 30),
      settings: { ...DEFAULT_SETTINGS },
      members: new Map([[owner.id, { role: 'owner', joined_at: iso(60 * 24 * 30) }]]),
      groups: [],
      rules: [],
      invites: [],
      nodes: new Map(),
      paidSeats: 0,
      billingStatus: 'none',
    }
    this.teams.set(t.id, t)
    return t
  }

  addMember(t: RelayTeam, u: User, role: Role, daysAgo = 10) {
    t.members.set(u.id, { role, joined_at: iso(60 * 24 * daysAgo) })
  }

  linkNode(t: RelayTeam, nodeId: string, tags: string[] = []) {
    t.nodes.set(nodeId, { tags })
  }

  linkId(teamId: string): string {
    return `l-${teamId}`
  }

  /** Records relay metadata of a den created in a team. */
  claim(b: Den, teamId: string, creator?: string, tags: string[] = []) {
    b.labels = { ...b.labels, [LINK_LABEL]: this.linkId(teamId) }
    this.meta.set(`${b.node_id}/${b.id}`, { team: teamId, creator, tags })
  }

  createSession(userId: string, client: string): Session {
    const token = `ws_${hex(32)}`
    const now = Date.now()
    this.sessions.set(token, { id: `s-${hex(6)}`, userId, client, created: now, lastUsed: now, expires: now + 30 * DAY })
    return { token, user: this.users.get(userId)!.user, expires_at: new Date(now + 30 * DAY).toISOString() }
  }

  userOf(token: string): User | null {
    const s = this.sessions.get(token)
    if (s && s.expires > Date.now()) {
      s.lastUsed = Date.now()
      return this.users.get(s.userId)?.user ?? null
    }
    for (const t of this.apiTokens.values()) {
      if (t.secret === token && (!t.expires_at || Date.parse(t.expires_at) > Date.now())) {
        t.last_used_at = new Date().toISOString()
        return this.users.get(t.userId)?.user ?? null
      }
    }
    return null
  }

  // Plans

  plan(t: RelayTeam): TeamPlan {
    const c = this.catalog()
    if (!c.enabled) {
      return { name: 'unlimited', paid_seats: 0, effective_seats: 0, max_members: 0, max_nodes: 0, max_dens: 0, billing_status: 'none' }
    }
    const paid = t.billingStatus === 'canceled' ? 0 : t.paidSeats
    const e = paid > 0 ? paid + c.free_seats : 0
    return {
      name: paid > 0 ? 'paid' : 'free',
      paid_seats: paid,
      effective_seats: e,
      max_members: e ? e * c.seat_members : c.free_members,
      max_nodes: e ? e * c.seat_nodes : c.free_nodes,
      max_dens: e ? e * c.seat_dens : c.free_dens,
      billing_status: t.billingStatus,
    }
  }

  teamDens(t: RelayTeam): Den[] {
    const out: Den[] = []
    for (const id of t.nodes.keys()) {
      const n = this.nodes.get(id)
      if (!n) continue
      for (const b of n.dens.values()) if (b.labels?.[LINK_LABEL] === this.linkId(t.id)) out.push(b)
    }
    return out
  }

  teamView(t: RelayTeam, userId: string): Team {
    return {
      id: t.id,
      slug: t.slug,
      name: t.name,
      role: t.members.get(userId)?.role ?? 'viewer',
      plan: this.plan(t),
      usage: { members: t.members.size, nodes: t.nodes.size, dens: this.teamDens(t).length },
      settings: t.settings,
      created_at: t.created_at,
    }
  }

  teamsOf(userId: string): RelayTeam[] {
    return [...this.teams.values()].filter((t) => t.members.has(userId)).sort((a, b) => a.name.localeCompare(b.name))
  }

  /** The team of a request: the header (id or slug), else the first team by name. */
  pickTeam(userId: string, header: string | null): RelayTeam {
    if (header) {
      const t = [...this.teams.values()].find((x) => x.id === header || x.slug === header)
      if (!t || !t.members.has(userId)) throw new HttpError(403, 'forbidden', `you are not a member of team ${header}`)
      return t
    }
    const first = this.teamsOf(userId)[0]
    if (!first) throw new HttpError(404, 'not_found', 'you are in no team')
    return first
  }

  private teamFor(userId: string, ref: string): RelayTeam {
    const t = [...this.teams.values()].find((x) => x.id === ref || x.slug === ref)
    if (!t || !t.members.has(userId)) throw new HttpError(404, 'not_found', `team ${ref} not found`)
    return t
  }

  caller(t: RelayTeam, userId: string): Caller {
    return {
      userId,
      role: t.members.get(userId)!.role,
      groups: t.groups.filter((g) => g.members.includes(userId)).map((g) => g.id),
    }
  }

  nodeTarget(t: RelayTeam, nodeId: string): Target {
    return { kind: 'node', nodeId, nodeTags: t.nodes.get(nodeId)?.tags ?? [] }
  }

  denTarget(t: RelayTeam, b: Den): Target {
    const m = this.meta.get(`${b.node_id}/${b.id}`)
    return { ...this.nodeTarget(t, b.node_id), kind: 'den', denId: b.id, denTags: m?.tags ?? [], creatorId: m?.creator }
  }

  can(t: RelayTeam, userId: string, target: Target, action: string): boolean {
    return decide(t.settings, t.rules, this.caller(t, userId), target, action)
  }

  nodeSummaries(t: RelayTeam, userId: string): NodeSummary[] {
    const out: NodeSummary[] = []
    for (const [id, link] of t.nodes) {
      const n = this.nodes.get(id)
      if (!n) continue
      const target = this.nodeTarget(t, id)
      if (!this.can(t, userId, target, 'view')) continue
      const dens = [...n.dens.values()].filter((b) => this.denVisible(t, userId, b))
      const info = nodeInfo(n, dens)
      out.push({
        id,
        ref: id,
        team_id: t.id,
        team_name: t.name,
        tags: link.tags,
        allowed: allowed(t.settings, t.rules, this.caller(t, userId), target),
        name: info.name,
        os: info.os,
        arch: info.arch,
        online: n.online,
        local: false,
        via: 'relay',
        last_seen: n.lastSeen,
        dens: info.dens,
        default_engine: info.default_engine,
        engines: info.engines,
        ready: info.ready,
        images: info.images,
        image_update_mode: info.image_update_mode,
        // Like the relay: the version and the update state only while the node is online.
        ...(n.online ? { version: info.version, api_features: info.api_features, update: info.update } : {}),
      })
    }
    return out.sort((a, b) => a.name.localeCompare(b.name))
  }

  denVisible(t: RelayTeam, userId: string, b: Den): boolean {
    return b.labels?.[LINK_LABEL] === this.linkId(t.id) && this.can(t, userId, this.denTarget(t, b), 'view')
  }

  /** GET /api/v1/dens: the dens that the user may see on the nodes of the team, or on one node. */
  denList(t: RelayTeam, userId: string, relayUrl: string, node?: string | null): DenList {
    const list: DenList = { dens: [], errors: [] }
    for (const s of this.nodeSummaries(t, userId)) {
      if (node && s.id !== node) continue
      if (!s.online) {
        list.errors.push({ node_ref: s.id, node_name: s.name, error: 'node is offline' })
        continue
      }
      for (const b of this.nodes.get(s.id)!.dens.values()) {
        if (!this.denVisible(t, userId, b)) continue
        list.dens.push({
          den: this.decorate(t, userId, b),
          node_ref: s.id,
          node_id: s.id,
          node_name: s.name,
          team_id: t.id,
          team_name: t.name,
          relay_url: relayUrl,
          via: 'relay',
        })
      }
    }
    return list
  }

  /** GET /api/v1/metrics/current: the usage of the same nodes and dens as in denList. */
  metricsList(t: RelayTeam, userId: string, node?: string | null): MetricsList {
    const list: MetricsList = { nodes: [], dens: [], errors: [] }
    for (const s of this.nodeSummaries(t, userId)) {
      if (node && s.id !== node) continue
      if (!s.online) {
        list.errors!.push({ node_ref: s.id, node_name: s.name, error: 'node is offline' })
        continue
      }
      const n = this.nodes.get(s.id)!
      const dens = [...n.dens.values()].filter((b) => this.denVisible(t, userId, b))
      addUsage(list, n, dens, { node_ref: s.id, team_id: t.id, team_name: t.name, via: 'relay' })
    }
    return list
  }

  decorate(t: RelayTeam, userId: string, b: Den): Den {
    const m = this.meta.get(`${b.node_id}/${b.id}`)
    const creator = m?.creator ? this.users.get(m.creator)?.user : undefined
    return {
      ...b,
      tags: m?.tags ?? [],
      created_by: creator,
      allowed: allowed(t.settings, t.rules, this.caller(t, userId), this.denTarget(t, b)),
    }
  }

  /** The node scope of a user in a team, for the Node API through this relay. */
  scope(t: RelayTeam, userId: string): Scope {
    return {
      visible: (b) => this.denVisible(t, userId, b),
      decorate: (b) => this.decorate(t, userId, b),
      labels: { [LINK_LABEL]: this.linkId(t.id) },
      onCreate: (b) => this.meta.set(`${b.node_id}/${b.id}`, { team: t.id, creator: userId, tags: [] }),
      checkSecrets: (refs) => this.secrets.checkRefs(t, userId, refs),
      cloneTarget: (id) => {
        const n = this.nodes.get(id)
        if (!n || !t.nodes.has(id))
          throw new HttpError(400, 'bad_request', 'the target node is not in the team of the den', { detail: 'other_team' })
        if (!this.can(t, userId, this.nodeTarget(t, id), 'create')) throw new HttpError(403, 'forbidden', `you may not create dens on ${n.info.name}`)
        if (!n.online) throw new HttpError(503, 'unavailable', `node ${n.info.name} is offline`)
        return n
      },
      onClone: (from, to) => {
        const tags = this.meta.get(`${from.node_id}/${from.id}`)?.tags ?? []
        this.meta.set(`${to.node_id}/${to.id}`, { team: t.id, creator: userId, tags: [...tags] })
      },
      user: userId,
      useSecret: (b, req, path) =>
        this.secrets.useValue(t, userId, req.secret, req.action, req.value, { node_id: b.node_id, den_id: b.id, detail: path || b.name }),
      checkCreate: () => {
        const p = this.plan(t)
        const used = this.teamDens(t).length
        if (p.max_dens && used >= p.max_dens)
          throw new HttpError(403, 'quota_exceeded', `the team has ${used} of ${p.max_dens} dens`)
      },
    }
  }

  /** Permission of one Node API call (internal/authz RouteFor). */
  checkNodeCall(t: RelayTeam, userId: string, n: MockNode, method: string, rest: string) {
    const parts = rest.replace(/^\//, '').split('/')
    const need = (target: Target, action: string) => {
      if (!this.can(t, userId, target, action))
        throw new HttpError(403, 'forbidden', `your role or the team rules do not allow ${action} here`)
    }
    const node = this.nodeTarget(t, n.info.id)
    const nodeLevel = ['node', 'engines', 'images', 'prepare', 'jobs', 'record']
    if (parts[0] === 'node' || (nodeLevel.includes(parts[0]) && method === 'GET')) return need(node, 'view')
    if (nodeLevel.includes(parts[0])) return need(node, 'manage')
    if (parts[0] === 'dens' && parts.length === 1) return need(node, method === 'POST' ? 'create' : 'view')
    if (parts[0] === 'clones' || parts[0] === 'imports') return need(node, 'create')
    if (parts[0] === 'metrics' && method === 'GET') {
      if (parts.length === 2 && (parts[1] === 'current' || parts[1] === 'node')) return need(node, 'view')
      if (parts[1] === 'dens' && parts[2] && (parts.length === 3 || (parts.length === 4 && parts[3] === 'processes'))) {
        const b = n.dens.get(parts[2])
        if (!b || !this.denVisible(t, userId, b)) throw new HttpError(404, 'not_found', `den ${parts[2]} not found`)
        return need(this.denTarget(t, b), parts[3] ? 'use' : 'view')
      }
    }
    if (parts[0] === 'dens' && parts[2] === 'clone' && parts[3] === 'source') {
      const b = n.dens.get(parts[1])
      if (!b || !this.denVisible(t, userId, b)) throw new HttpError(404, 'not_found', `den ${parts[1]} not found`)
      return need(this.denTarget(t, b), 'view')
    }
    if (parts[0] === 'dens') {
      const b = n.dens.get(parts[1])
      if (!b || !this.denVisible(t, userId, b)) throw new HttpError(404, 'not_found', `den ${parts[1]} not found`)
      const target = this.denTarget(t, b)
      const sub = parts[2] ?? ''
      if (sub === '') return need(target, method === 'DELETE' ? 'delete' : 'view')
      if (sub === 'screenshot' || sub === 'logs') return need(target, 'view')
      if (sub === 'vnc') return need(target, 'view')
      if (sub === 'secrets') return need(target, parts[3] === 'use' ? 'use' : 'manage')
      if (sub === 'export') return need(target, 'manage')
      return need(target, 'use')
    }
    return need(node, 'manage')
  }

  // Mail

  private mail(to: string, text: string) {
    this.onMail(to, text)
  }

  // Device login (also used by the local hub)

  startDevice(client: string, autoApproveUser?: string): DeviceAuth {
    const code = `${hex(4).toUpperCase()}-${hex(4).toUpperCase()}`
    const row: DeviceRow = {
      deviceCode: `wd_${hex(24)}`,
      userCode: code,
      client,
      expires: Date.now() + 10 * 60_000,
      status: 'pending',
      autoApproveUser,
      autoApproveAt: autoApproveUser ? Date.now() + 5000 : undefined,
    }
    this.devices.set(code, row)
    return {
      device_code: row.deviceCode,
      user_code: code,
      verification_uri: this.link('/device'),
      verification_uri_complete: this.link(`/device?code=${code}`),
      expires_in: 600,
      interval: 2,
    }
  }

  pollDevice(deviceCode: string): Session {
    const row = [...this.devices.values()].find((d) => d.deviceCode === deviceCode)
    if (!row || row.expires < Date.now()) throw new HttpError(410, 'bad_request', 'expired')
    if (row.status === 'pending' && row.autoApproveAt && Date.now() > row.autoApproveAt) {
      row.status = 'approved'
      row.userId = row.autoApproveUser
    }
    if (row.status === 'denied') throw new HttpError(403, 'forbidden', 'access_denied')
    if (row.status === 'pending') throw new HttpError(428, 'bad_request', 'authorization_pending')
    this.devices.delete(row.userCode)
    return this.createSession(row.userId!, row.client)
  }

  login(email: string, password: string, client: string): Session {
    const u = [...this.users.values()].find((x) => x.user.email === email.trim().toLowerCase())
    if (!u || u.password !== password) throw new HttpError(401, 'unauthorized', 'wrong email or password')
    return this.createSession(u.user.id, client)
  }

  signup(c: Credentials): Session {
    const email = (c.email ?? '').trim().toLowerCase()
    if (!email.includes('@') || (c.password ?? '').length < 8)
      throw new HttpError(400, 'bad_request', 'use a valid email and a password of 8 or more characters')
    if ([...this.users.values()].some((x) => x.user.email === email)) throw new HttpError(409, 'conflict', 'an account with this email exists')
    const invite = c.invite ? this.findInvite(c.invite) : null
    if (c.invite && !invite) throw new HttpError(404, 'not_found', 'the invite is not valid or expired')
    if (!invite && this.opts.signup !== 'open' && email !== this.opts.ownerEmail)
      throw new HttpError(403, 'forbidden', this.opts.signup === 'invite' ? 'sign-up needs an invite' : 'sign-up is closed')
    const user = this.addUser(email, c.password, c.name)
    user.created_at = new Date().toISOString()
    if (invite) {
      this.addMember(invite.team, user, invite.inv.role, 0)
      invite.inv.accepted_at = new Date().toISOString()
    } else {
      this.addTeam(`${c.name || email.split('@')[0]}'s team`, user)
    }
    return this.createSession(user.id, c.client || 'browser')
  }

  tokenLogin(token: string, client: string): Session {
    const t = this.loginTokens.get(token)
    if (!t || t.expires < Date.now()) throw new HttpError(401, 'unauthorized', 'the login token is not valid or expired')
    this.loginTokens.delete(token)
    return this.createSession(t.userId, client)
  }

  private findInvite(token: string) {
    for (const team of this.teams.values()) {
      const inv = team.invites.find((i) => i.token === token && !i.accepted_at && Date.parse(i.expires_at) > Date.now())
      if (inv) return { team, inv }
    }
    return null
  }

  // HTTP

  async handle(c: RelayCall): Promise<void> {
    const { method, path: p, req, res } = c
    const send = (status: number, body?: unknown) => sendJson(res, status, body)
    const body = <T>() => json<T>(req)

    // No session needed
    if (p === '/api/v1/relay/info' && method === 'GET') return send(200, this.info())
    if (p === '/api/v1/auth/login' && method === 'POST') {
      const b = await body<Credentials>()
      return send(200, this.login(b.email ?? '', b.password ?? '', b.client || 'browser'))
    }
    if (p === '/api/v1/auth/signup' && method === 'POST') return send(200, this.signup(await body<Credentials>()))
    if (p === '/api/v1/auth/email-link' && method === 'POST') {
      if (!this.opts.emailLogin) throw new HttpError(503, 'unavailable', 'this relay sends no email')
      const { email } = await body<{ email: string }>()
      const u = [...this.users.values()].find((x) => x.user.email === (email ?? '').trim().toLowerCase())
      if (u) {
        const token = `we_${hex(24)}`
        this.emailTokens.set(token, { userId: u.user.id })
        this.mail(u.user.email, `Sign in: ${this.link(`/login/email?token=${token}`)}`)
      }
      return send(204)
    }
    if (p === '/api/v1/auth/email-link/verify' && method === 'POST') {
      const { token } = await body<{ token: string }>()
      const t = this.emailTokens.get(token)
      if (!t) throw new HttpError(401, 'unauthorized', 'the sign-in link is not valid or expired')
      if (!t.reusable) this.emailTokens.delete(token)
      return send(200, this.createSession(t.userId, 'browser (email link)'))
    }
    if (p === '/api/v1/auth/token-login' && method === 'POST') {
      const b = await body<{ token: string; client?: string }>()
      return send(200, this.tokenLogin(b.token, b.client || 'browser'))
    }
    if (p === '/api/v1/auth/device' && method === 'POST') {
      const b = await body<{ client?: string }>()
      return send(200, this.startDevice(b.client || 'unknown client'))
    }
    if (p === '/api/v1/auth/device/token' && method === 'POST') {
      const b = await body<{ device_code: string }>()
      return send(200, this.pollDevice(b.device_code))
    }
    const inv = p.match(/^\/api\/v1\/invites\/([^/]+)$/)
    if (inv && method === 'GET') {
      const found = this.findInvite(decodeURIComponent(inv[1]))
      if (!found) throw new HttpError(404, 'not_found', 'the invite is not valid or expired')
      return send(200, {
        team_name: found.team.name,
        email: found.inv.email,
        role: found.inv.role,
        expires_at: found.inv.expires_at,
        has_user: [...this.users.values()].some((u) => u.user.email === found.inv.email),
      })
    }
    if (p === '/api/v1/auth/verify-email' && method === 'POST') {
      const { token } = await body<{ token: string }>()
      if (!token) {
        const u = this.userOf(c.token)
        if (!u) throw new HttpError(401, 'unauthorized', 'sign in first')
        this.mail(u.email, `Confirm: ${this.link('/verify-email?token=wv_demo')}`)
        return send(204)
      }
      const userId = this.verifyTokens.get(token)
      if (!userId) throw new HttpError(404, 'not_found', 'the confirmation link is not valid or expired')
      this.users.get(userId)!.user.email_verified = true
      return send(204)
    }

    const user = this.userOf(c.token)
    if (!user) throw new HttpError(401, 'unauthorized', 'missing or invalid session')
    const uid = user.id

    if (p === '/api/v1/auth/logout' && method === 'POST') {
      this.sessions.delete(c.token)
      return send(204)
    }
    if (p === '/api/v1/me' && method === 'GET') {
      const teams = this.teamsOf(uid)
      let team: RelayTeam | undefined
      try {
        team = this.pickTeam(uid, c.team)
      } catch (err) {
        if (c.team) throw err
      }
      const me: Me = {
        context: 'relay',
        user,
        team: team ? this.teamView(team, uid) : undefined,
        teams: teams.map((t) => this.teamView(t, uid)),
        version: MOCK_VERSION,
        operator: user.email === this.opts.ownerEmail,
      }
      return send(200, me)
    }
    if (p === '/api/v1/me' && method === 'PATCH') {
      const { name } = await body<{ name: string }>()
      user.name = (name ?? '').trim() || undefined
      return send(200, user)
    }
    if (p === '/api/v1/auth/password' && method === 'POST') {
      const b = await body<{ current: string; new: string }>()
      const row = this.users.get(uid)!
      if (row.password !== b.current) throw new HttpError(403, 'forbidden', 'the current password is wrong')
      if ((b.new ?? '').length < 8) throw new HttpError(400, 'bad_request', 'the new password needs 8 or more characters')
      row.password = b.new
      return send(204)
    }
    if (p === '/api/v1/auth/login-tokens' && method === 'POST') {
      const token = `wl_${hex(24)}`
      const expires = Date.now() + 10 * 60_000
      this.loginTokens.set(token, { userId: uid, expires })
      return send(200, { token, expires_at: new Date(expires).toISOString() })
    }
    if (p === '/api/v1/auth/device' && method === 'GET') {
      const code = (c.url.searchParams.get('code') ?? '').toUpperCase()
      const row = this.devices.get(code)
      if (!row || row.expires < Date.now() || row.status !== 'pending') throw new HttpError(404, 'not_found', 'unknown or expired code')
      return send(200, { user_code: row.userCode, client: row.client, expires_at: new Date(row.expires).toISOString() })
    }
    if (p === '/api/v1/auth/device/approve' && method === 'POST') {
      const b = await body<{ user_code: string; approve: boolean }>()
      const row = this.devices.get((b.user_code ?? '').toUpperCase())
      if (!row || row.expires < Date.now() || row.status !== 'pending') throw new HttpError(404, 'not_found', 'unknown or expired code')
      row.status = b.approve ? 'approved' : 'denied'
      row.userId = uid
      return send(204)
    }
    if (p === '/api/v1/sessions' && method === 'GET') {
      const list: SessionInfo[] = [...this.sessions.entries()]
        .filter(([, s]) => s.userId === uid)
        .map(([token, s]) => ({
          id: s.id,
          client: s.client,
          current: token === c.token,
          created_at: new Date(s.created).toISOString(),
          last_used_at: new Date(s.lastUsed).toISOString(),
          expires_at: new Date(s.expires).toISOString(),
        }))
      return send(200, list)
    }
    const sess = p.match(/^\/api\/v1\/sessions\/([^/]+)$/)
    if (sess && method === 'DELETE') {
      for (const [token, s] of this.sessions) if (s.userId === uid && s.id === sess[1]) this.sessions.delete(token)
      return send(204)
    }
    if (p === '/api/v1/tokens' && method === 'GET') {
      return send(
        200,
        [...this.apiTokens.values()].filter((t) => t.userId === uid).map(({ userId: _u, secret: _s, ...t }) => (void _u, void _s, t)),
      )
    }
    if (p === '/api/v1/tokens' && method === 'POST') {
      const b = await body<APITokenRequest>()
      if (!b.name?.trim()) throw new HttpError(400, 'bad_request', 'name is required')
      if (b.team_id) this.teamFor(uid, b.team_id)
      const secret = `wt_${hex(32)}`
      const t: APIToken = {
        id: `k-${hex(6)}`,
        name: b.name.trim(),
        prefix: secret.slice(0, 8),
        team_id: b.team_id || undefined,
        expires_at: b.expires_in_days ? new Date(Date.now() + b.expires_in_days * DAY).toISOString() : undefined,
        created_at: new Date().toISOString(),
      }
      this.apiTokens.set(t.id, { ...t, userId: uid, secret })
      return send(201, { ...t, token: secret })
    }
    const tok = p.match(/^\/api\/v1\/tokens\/([^/]+)$/)
    if (tok && method === 'DELETE') {
      if (this.apiTokens.get(tok[1])?.userId === uid) this.apiTokens.delete(tok[1])
      return send(204)
    }
    if (inv && method === 'POST') throw new HttpError(404, 'not_found', 'no route')
    const accept = p.match(/^\/api\/v1\/invites\/([^/]+)\/accept$/)
    if (accept && method === 'POST') {
      const found = this.findInvite(decodeURIComponent(accept[1]))
      if (!found) throw new HttpError(404, 'not_found', 'the invite is not valid or expired')
      if (found.inv.email !== user.email) throw new HttpError(403, 'forbidden', `the invite is for ${found.inv.email}`)
      if (!found.team.members.has(uid)) this.addMember(found.team, user, found.inv.role, 0)
      found.inv.accepted_at = new Date().toISOString()
      return send(200, this.teamView(found.team, uid))
    }

    if (p === '/api/v1/admin/secrets' || p.startsWith('/api/v1/admin/secrets/')) {
      if (user.email !== this.opts.ownerEmail) throw new HttpError(403, 'forbidden', 'only the relay operator may do this')
      return this.secrets.store.route(method, p, body, send)
    }
    if (p.startsWith('/api/v1/admin/')) {
      if (user.email !== this.opts.ownerEmail) throw new HttpError(403, 'forbidden', 'only the relay operator may do this')
      return this.adminRoute(method, p, body, send)
    }
    if (p === '/api/v1/teams' && method === 'GET') return send(200, this.teamsOf(uid).map((t) => this.teamView(t, uid)))
    if (p === '/api/v1/teams' && method === 'POST') {
      const b = await body<{ name: string }>()
      if (!b.name?.trim()) throw new HttpError(400, 'bad_request', 'name is required')
      const owned = this.teamsOf(uid).filter((t) => t.members.get(uid)?.role === 'owner' && this.plan(t).name !== 'paid').length
      if (this.opts.plans && owned >= 1)
        throw new HttpError(403, 'quota_exceeded', 'you own 1 free team already; upgrade it or ask the operator for more')
      return send(201, this.teamView(this.addTeam(b.name.trim(), user), uid))
    }
    const tm = p.match(/^\/api\/v1\/teams\/([^/]+)(\/.*)?$/)
    if (tm) return this.teamRoute(this.teamFor(uid, decodeURIComponent(tm[1])), uid, method, tm[2] ?? '', c, send)

    // Nodes of the current team
    if (p === '/api/v1/nodes' && method === 'GET') return send(200, this.nodeSummaries(this.pickTeam(uid, c.team), uid))
    if (p === '/api/v1/dens' && method === 'GET') {
      const base = this.opts.url || `http://${req.headers.host}`
      return send(200, this.denList(this.pickTeam(uid, c.team), uid, base, c.url.searchParams.get('node')))
    }
    if (p === '/api/v1/metrics/current' && method === 'GET')
      return send(200, this.metricsList(this.pickTeam(uid, c.team), uid, c.url.searchParams.get('node')))
    const nm = p.match(/^\/api\/v1\/nodes\/([^/]+)$/)
    if (nm) {
      const t = this.pickTeam(uid, c.team)
      const id = decodeURIComponent(nm[1])
      if (!t.nodes.has(id)) throw new HttpError(404, 'not_found', `node ${id} not found`)
      if (!this.can(t, uid, this.nodeTarget(t, id), 'manage')) throw new HttpError(403, 'forbidden', 'you may not manage this node')
      if (method === 'PATCH') {
        const b = await body<TagsRequest>()
        if (b.tags) t.nodes.get(id)!.tags = checkTags(b.tags)
        return send(200, this.nodeSummaries(t, uid).find((x) => x.id === id))
      }
      if (method === 'DELETE') {
        t.nodes.delete(id)
        return send(204)
      }
    }
    const bm = p.match(/^\/api\/v1\/nodes\/([^/]+)\/dens\/([^/]+)$/)
    if (bm && method === 'PATCH') {
      const t = this.pickTeam(uid, c.team)
      const n = this.nodes.get(decodeURIComponent(bm[1]))
      const b = n?.dens.get(decodeURIComponent(bm[2]))
      if (!n || !t.nodes.has(n.info.id) || !b || !this.denVisible(t, uid, b)) throw new HttpError(404, 'not_found', 'den not found')
      if (!this.can(t, uid, this.denTarget(t, b), 'manage')) throw new HttpError(403, 'forbidden', 'you may not manage this den')
      const tags = checkTags((await body<TagsRequest>()).tags ?? [])
      const key = `${n.info.id}/${b.id}`
      this.meta.set(key, { ...(this.meta.get(key) ?? { team: t.id }), tags })
      return send(200, this.decorate(t, uid, b))
    }
    const na = p.match(/^\/api\/v1\/nodes\/([^/]+)\/api\/v1(\/.*)$/)
    if (na) {
      const t = this.pickTeam(uid, c.team)
      const id = decodeURIComponent(na[1])
      const n = this.nodes.get(id)
      if (!n || !t.nodes.has(id)) throw new HttpError(404, 'not_found', `node ${id} not found`)
      if (!n.online) throw new HttpError(503, 'unavailable', `node ${n.info.name} is offline`)
      this.checkNodeCall(t, uid, n, method, na[2])
      return nodeApi(n, this.scope(t, uid), method, na[2], c.url, req, res)
    }
    throw new HttpError(404, 'not_found', `no route ${method} ${p}`)
  }

  private async teamRoute(t: RelayTeam, uid: string, method: string, rest: string, c: RelayCall, send: (s: number, b?: unknown) => void) {
    const role = t.members.get(uid)!.role
    const manager = role === 'owner' || role === 'manager'
    const body = <T>() => json<T>(c.req)
    const needManager = () => {
      if (!manager) throw new HttpError(403, 'forbidden', 'only owners and managers may do this')
    }
    const needOwner = () => {
      if (role !== 'owner') throw new HttpError(403, 'forbidden', 'only the owner may do this')
    }
    const pending = () => t.invites.filter((i) => !i.accepted_at && Date.parse(i.expires_at) > Date.now())

    if (rest === '' && method === 'GET') return send(200, this.teamView(t, uid))
    if (rest === '' && method === 'PATCH') {
      needManager()
      const b = await body<UpdateTeamRequest>()
      if (b.name !== undefined) {
        if (!b.name.trim()) throw new HttpError(400, 'bad_request', 'name is required')
        t.name = b.name.trim()
      }
      if (b.settings) {
        t.settings = {
          member_node_actions: b.settings.member_node_actions.filter((a) => (NODE_ACTIONS as readonly string[]).includes(a)),
          member_den_actions: b.settings.member_den_actions.filter((a) => (DEN_ACTIONS as readonly string[]).includes(a)),
          member_secret_actions: (b.settings.member_secret_actions ?? t.settings.member_secret_actions ?? []).filter((a) =>
            (SECRET_ACTIONS as readonly string[]).includes(a),
          ),
        }
      }
      return send(200, this.teamView(t, uid))
    }
    if (rest === '' && method === 'DELETE') {
      needOwner()
      this.teams.delete(t.id)
      this.secrets.forgetTeam(t.id)
      return send(204)
    }
    if (rest === '/members' && method === 'GET') {
      const list: Member[] = [...t.members.entries()].map(([id, m]) => {
        const u = this.users.get(id)!.user
        return {
          user: manager || role === 'member' ? u : { id: u.id, email: u.email, name: u.name, email_verified: u.email_verified },
          role: m.role,
          groups: manager ? t.groups.filter((g) => g.members.includes(id)).map((g) => g.id) : [],
          joined_at: m.joined_at,
        }
      })
      return send(200, list)
    }
    const mm = rest.match(/^\/members\/([^/]+)$/)
    if (mm) {
      const target = t.members.get(mm[1])
      if (!target) throw new HttpError(404, 'not_found', 'member not found')
      const owners = [...t.members.values()].filter((m) => m.role === 'owner').length
      if (method === 'DELETE') {
        if (mm[1] !== uid) needManager()
        if (target.role === 'owner' && mm[1] !== uid) needOwner()
        if (target.role === 'owner' && owners <= 1) throw new HttpError(409, 'conflict', 'a team keeps one owner')
        t.members.delete(mm[1])
        for (const g of t.groups) g.members = g.members.filter((x) => x !== mm[1])
        return send(204)
      }
      if (method === 'PATCH') {
        needManager()
        const { role: next } = await body<{ role: Role }>()
        if (!ROLES.includes(next)) throw new HttpError(400, 'bad_request', 'unknown role')
        if (next === 'owner' || target.role === 'owner') needOwner()
        if (target.role === 'owner' && next !== 'owner' && owners <= 1) throw new HttpError(409, 'conflict', 'a team keeps one owner')
        target.role = next
        return send(200, { user: this.users.get(mm[1])!.user, role: next, groups: [], joined_at: target.joined_at })
      }
    }
    if (rest === '/invites' && method === 'GET') {
      needManager()
      return send(200, pending().map(({ token: _t, ...i }) => (void _t, { ...i, link: i.link ?? this.link(`/invite?token=${_t}`) })))
    }
    if (rest === '/invites' && method === 'POST') {
      needManager()
      const b = await body<InviteRequest>()
      const email = (b.email ?? '').trim().toLowerCase()
      if (!email.includes('@')) throw new HttpError(400, 'bad_request', 'use a valid email')
      if (!ROLES.includes(b.role)) throw new HttpError(400, 'bad_request', 'unknown role')
      if (b.role === 'owner') needOwner()
      if ([...t.members.keys()].some((id) => this.users.get(id)?.user.email === email))
        throw new HttpError(409, 'conflict', `${email} is a member already`)
      const max = this.plan(t).max_members
      if (max && t.members.size + pending().length >= max)
        throw new HttpError(403, 'quota_exceeded', `the team has ${t.members.size} members and ${pending().length} pending invites of ${max}`)
      const token = `wi_${hex(24)}`
      const emailed = this.opts.emailLogin
      const invite: Invite & { token: string } = {
        id: `i-${hex(6)}`,
        email,
        role: b.role,
        emailed,
        expires_at: new Date(Date.now() + 7 * DAY).toISOString(),
        created_by: uid,
        token,
        link: this.link(`/invite?token=${token}`),
      }
      t.invites.push(invite)
      if (emailed) this.mail(email, `Join ${t.name}: ${invite.link}`)
      const { token: _t, ...out } = invite
      void _t
      return send(201, out)
    }
    const im = rest.match(/^\/invites\/([^/]+)$/)
    if (im && method === 'DELETE') {
      needManager()
      t.invites = t.invites.filter((i) => i.id !== im[1])
      return send(204)
    }
    if (rest === '/groups' && method === 'GET') {
      needManager()
      return send(200, t.groups)
    }
    if (rest === '/groups' && method === 'POST') {
      needManager()
      const b = await body<GroupRequest>()
      if (!b.name?.trim()) throw new HttpError(400, 'bad_request', 'name is required')
      if (t.groups.some((g) => g.name === b.name!.trim())) throw new HttpError(409, 'conflict', 'a group with this name exists')
      const g: Group = { id: `g-${hex(6)}`, name: b.name.trim(), members: (b.members ?? []).filter((id) => t.members.has(id)) }
      t.groups.push(g)
      return send(201, g)
    }
    const gm = rest.match(/^\/groups\/([^/]+)$/)
    if (gm) {
      needManager()
      const g = t.groups.find((x) => x.id === gm[1])
      if (!g) throw new HttpError(404, 'not_found', 'group not found')
      if (method === 'DELETE') {
        t.groups = t.groups.filter((x) => x !== g)
        t.rules = t.rules.filter((r) => r.subject !== `group:${g.id}`)
        return send(204)
      }
      if (method === 'PATCH') {
        const b = await body<GroupRequest>()
        if (b.name?.trim()) g.name = b.name.trim()
        if (b.members) g.members = b.members.filter((id) => t.members.has(id))
        return send(200, g)
      }
    }
    if (rest === '/secrets' || rest === '/secrets-audit' || rest.startsWith('/secrets/'))
      return this.secrets.route(t, uid, method, rest, body, send, c.req.socket?.remoteAddress ?? '')
    if (rest === '/rules' && method === 'GET') return send(200, t.rules)
    if (rest === '/rules' && method === 'POST') {
      needManager()
      const r = this.checkRule(t, await body<RuleRequest>())
      const rule: Rule = { ...r, id: `r-${hex(6)}`, created_by: uid, created_at: new Date().toISOString() }
      t.rules.push(rule)
      return send(201, rule)
    }
    const rm = rest.match(/^\/rules\/([^/]+)$/)
    if (rm) {
      needManager()
      const i = t.rules.findIndex((x) => x.id === rm[1])
      if (i < 0) throw new HttpError(404, 'not_found', 'rule not found')
      if (method === 'DELETE') {
        t.rules.splice(i, 1)
        return send(204)
      }
      if (method === 'PUT') {
        t.rules[i] = { ...t.rules[i], ...this.checkRule(t, await body<RuleRequest>()) }
        return send(200, t.rules[i])
      }
    }
    if (rest === '/pairings' && method === 'POST') {
      needManager()
      const code = `${hex(4).toUpperCase()}-${hex(4).toUpperCase()}`
      const expires = Date.now() + 15 * 60_000
      this.pairings.set(code, { team: t.id, expires })
      return send(200, { code, team_id: t.id, expires_at: new Date(expires).toISOString() })
    }
    if (rest === '/billing' && method === 'GET') {
      const info: BillingInfo = {
        enabled: this.catalog().billing,
        seat_price_usd: CATALOG.seat_price_usd,
        interval: 'month',
        plan: this.plan(t),
        usage: this.teamView(t, uid).usage,
        can_manage: role === 'owner',
      }
      return send(200, info)
    }
    if (rest === '/billing/checkout' && method === 'POST') {
      needOwner()
      if (!this.catalog().billing) throw new HttpError(503, 'unavailable', 'checkout is not set up on this relay')
      const { seats } = await body<{ seats: number }>()
      if (!Number.isInteger(seats) || seats < 1) throw new HttpError(400, 'bad_request', 'seats must be 1 or more')
      // Mock: the "payment" succeeds at once, as if Stripe sent the webhook.
      const updated = t.paidSeats > 0
      t.paidSeats = seats
      t.billingStatus = 'active'
      return send(200, { url: this.link(`/teams/${t.id}/billing?checkout=${updated ? 'updated' : 'success'}`) })
    }
    if (rest === '/billing/portal' && method === 'POST') {
      needOwner()
      if (t.billingStatus === 'none') throw new HttpError(409, 'conflict', 'the team has no subscription')
      return send(200, { url: this.link(`/teams/${t.id}/billing`) })
    }
    throw new HttpError(404, 'not_found', `no route ${method} /teams/${t.id}${rest}`)
  }

  private checkRule(t: RelayTeam, r: RuleRequest): RuleRequest {
    let kind
    try {
      const s = parseSubject(r.subject)
      if (s.kind === 'user' && !t.members.has(s.id)) throw new Error('unknown user')
      if (s.kind === 'group' && !t.groups.some((g) => g.id === s.id)) throw new Error('unknown group')
      if (s.kind === 'role' && !ROLES.includes(s.id as Role)) throw new Error('unknown role')
      const res = parseResource(r.resource)
      if ((res.resourceKind === 'node-tag' || res.resourceKind === 'den-tag') && !TAG_RE.test(res.tag)) throw new Error('bad tag')
      if (res.resourceKind === 'secret-tag' && !TAG_RE.test(res.tag)) throw new Error('bad tag')
      kind = res.resourceKind
    } catch (err) {
      throw new HttpError(400, 'bad_request', `invalid rule: ${err instanceof Error ? err.message : String(err)}`)
    }
    const valid: readonly string[] = actionsFor(kind)
    if (!r.actions?.length || r.actions.some((a) => !valid.includes(a)))
      throw new HttpError(400, 'bad_request', `actions must be some of ${valid.join(', ')}`)
    if (r.effect !== 'allow' && r.effect !== 'deny') throw new HttpError(400, 'bad_request', 'effect must be allow or deny')
    return { subject: r.subject, resource: r.resource, actions: r.actions, effect: r.effect, note: r.note }
  }

  /** The operator endpoints of the relay page: users, teams, nodes, usage, settings and entrances. */
  private async adminRoute(method: string, p: string, body: <T>() => Promise<T>, send: (s: number, b?: unknown) => void) {
    const owner = (t: RelayTeam) => [...t.members].find(([, m]) => m.role === 'owner')?.[0] ?? ''
    const adminTeam = (t: RelayTeam): AdminTeam => ({
      ...this.teamView(t, owner(t)),
      owners: [...t.members].filter(([, m]) => m.role === 'owner').flatMap(([id]) => this.users.get(id)?.user ?? []),
      ...(this.teamLimits.has(t.id) ? { entrance_limits: this.teamLimits.get(t.id) } : {}),
    })
    const nodes = () => [...this.teams.values()].flatMap((t) => this.nodeSummaries(t, owner(t)))
    if (p === '/api/v1/admin/users' && method === 'GET') {
      const users: AdminUser[] = [...this.users.values()].map(({ user }) => ({
        user,
        disabled: false,
        operator: user.email === this.opts.ownerEmail,
        teams: this.teamsOf(user.id).length,
      }))
      return send(200, users)
    }
    if (p === '/api/v1/admin/teams' && method === 'GET') return send(200, [...this.teams.values()].sort((a, b) => a.name.localeCompare(b.name)).map(adminTeam))
    const team = p.match(/^\/api\/v1\/admin\/teams\/([^/]+)$/)
    if (team && method === 'PATCH') {
      const t = this.teams.get(decodeURIComponent(team[1]))
      if (!t) throw new HttpError(404, 'not_found', 'team not found')
      const b = await body<AdminTeamRequest>()
      if (b.name !== undefined) {
        if (!b.name.trim()) throw new HttpError(400, 'bad_request', 'name must have 1-100 characters')
        t.name = b.name.trim()
      }
      if (b.entrance_limits === null) this.teamLimits.delete(t.id)
      else if (b.entrance_limits) this.teamLimits.set(t.id, checkLimits(b.entrance_limits))
      return send(200, adminTeam(t))
    }
    if (p === '/api/v1/admin/nodes' && method === 'GET') return send(200, nodes())
    if (p === '/api/v1/admin/update' && method === 'GET') {
      if (!this.update) throw new HttpError(404, 'not_found', 'this relay does not update itself')
      this.advanceUpgrade()
      // The relay restarts at the end of an upgrade: it does not answer for a moment.
      if (this.upgrade && Date.now() - this.upgrade.start > REMOTE_UPGRADE_MS - 1500 && Date.now() - this.upgrade.start < REMOTE_UPGRADE_MS)
        throw new HttpError(502, 'unavailable', 'the relay restarts')
      return send(200, this.update)
    }
    if (p === '/api/v1/admin/upgrade' && method === 'POST') {
      if (!this.update) throw new HttpError(404, 'not_found', 'this relay does not update itself')
      const b = await body<UpgradeRequest>()
      if (this.update.method === 'none')
        throw new HttpError(409, 'conflict', 'Knoll cannot write to /usr/local/bin, and sudo asks for a password', { detail: 'manual_update', root_setup: true })
      if (this.update.auth_required)
        throw new HttpError(409, 'conflict', 'Knoll cannot read the releases without a GitHub token (GitHub limits requests without a token, or the release source is private), and this Knoll has no token', {
          detail: 'manual_update',
          needs_token: true,
        })
      const to = b.version || this.update.latest || this.version
      const id = `jrelay${hex(6)}`
      this.upgrade = { start: Date.now(), to, id }
      this.advanceUpgrade()
      return send(202, { status: this.update, job: { id, kind: 'app_update', title: `Update Knoll to ${to}`, target: to, state: 'running', node_id: 'relay', created_at: new Date().toISOString() } })
    }
    if (p === '/api/v1/admin/usage' && method === 'GET') {
      const all = nodes()
      const usage: AdminUsage = {
        users: this.users.size,
        teams: this.teams.size,
        nodes: all.length,
        online_nodes: all.filter((n) => n.online).length,
        dens: [...this.teams.values()].reduce((s, t) => s + this.teamDens(t).length, 0),
        paid_teams: [...this.teams.values()].filter((t) => this.plan(t).name === 'paid').length,
        paid_seats: [...this.teams.values()].reduce((s, t) => s + this.plan(t).paid_seats, 0),
      }
      return send(200, usage)
    }
    if (p === '/api/v1/admin/settings' && (method === 'GET' || method === 'PATCH')) {
      if (method === 'PATCH') {
        const b = await body<AdminSettingsRequest>()
        if (b.signup !== undefined) this.signupStored = b.signup || null
      }
      const settings: AdminSettings = {
        signup: this.signupStored ?? this.opts.signup,
        signup_flag: this.opts.signup,
        signup_stored: this.signupStored !== null,
        public_url: this.opts.url,
        owner_email: this.opts.ownerEmail,
        plans: this.opts.plans,
      }
      return send(200, settings)
    }
    if (p === '/api/v1/admin/entrances' && method === 'GET') return send(200, this.entranceSettings())
    if (p === '/api/v1/admin/entrances' && method === 'PATCH') {
      const b = await body<EntranceSettingsRequest>()
      const bad = b.modes?.find((m) => !ENTRANCE_MODES.includes(m))
      if (bad) throw new HttpError(400, 'bad_request', `mode "${bad}": want ${ENTRANCE_MODES.join(', ')}`)
      const routes = b.routes_url?.trim()
      if (routes && !/^https?:\/\/[^/]+\/?$/.test(routes)) throw new HttpError(400, 'bad_request', 'routes_url: want https://host')
      const ports = b.relay_ports?.trim()
      const portsErr = ports === undefined ? null : portRangeError(ports)
      if (portsErr) throw new HttpError(400, 'bad_request', `relay_ports: ${portsErr}`)
      const limits = b.limits && checkLimits(b.limits)
      if (b.modes) this.entranceModes = [...new Set(b.modes)].sort()
      if (routes !== undefined) this.routesUrlStored = routes || null
      if (ports !== undefined) this.relayPortsStored = ports || null
      if (limits) this.limitDefault = limits
      return send(200, this.entranceSettings())
    }
    throw new HttpError(404, 'not_found', 'no route')
  }
}

function checkLimits(l: EntranceLimits): EntranceLimits {
  const out = { bandwidth_bps: l.bandwidth_bps ?? 0, connections: l.connections ?? 0, requests_per_min: l.requests_per_min ?? 0 }
  if (Object.values(out).some((v) => typeof v !== 'number' || v < 0)) {
    throw new HttpError(400, 'bad_request', 'limits must not be negative (0 is no limit)')
  }
  return out
}

function checkTags(tags: string[]): string[] {
  if (tags.length > 16) throw new HttpError(400, 'bad_request', 'at most 16 tags')
  for (const t of tags) if (!TAG_RE.test(t)) throw new HttpError(400, 'bad_request', `tag ${t} must match [a-z0-9-]{1,32}`)
  return [...new Set(tags)]
}
