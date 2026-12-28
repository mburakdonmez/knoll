import { readFileSync } from 'node:fs'
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { Duplex } from 'node:stream'
import type { Plugin } from 'vite'
import { WebSocketServer } from 'ws'
import type {
  Den,
  DenList,
  CreateDenRequest,
  DesktopCLIStatus,
  DesktopLoginStatus,
  HostTeam,
  LinkList,
  LinkRequest,
  LostLink,
  LocalRecordingRequest,
  Me,
  MetricsList,
  NodeLink,
  NodeSummary,
  Profile,
  ProfileLoginPollRequest,
  ProfileLoginRequest,
  Session,
  Settings,
  User,
} from '../src/api/types.ts'
import { inferFeatures } from '../src/lib/features.ts'
import { HttpError } from './engines.ts'
import { MockRelay, type RelayTeam } from './relay.ts'
import { serveRfb } from './rfb.ts'
import { serveMicrophone, serveSpeaker } from './speaker.ts'
import {
  LINK_LABEL,
  LOCAL_SCOPE,
  addDen,
  addUsage,
  desktopOf,
  getDen,
  iso,
  json,
  makeNode,
  nodeApi,
  nodeInfo,
  sendJson,
  serveTerminal,
  type MockNode,
} from './nodes.ts'
import { MockEntrances, type Place } from './ports.ts'
import { seedPorts } from './portsScenario.ts'
import { README_RELAY_URL, README_TEAM, README_USER, seedReadmeRelay, seedReadmeStudio } from './readmeScenario.ts'
import { MockRecordings } from './recordings.ts'
import { seedRecordings } from './recordingsScenario.ts'
import { applyRelaysScenario, seedWslRelay, WSL_MEMBER, WSL_OPERATOR, WSL_RELAY_URL } from './relaysScenario.ts'
import { applyScenario, LOCAL_NODE, makeStudio, REMOVED_LINK, SCENARIOS } from './scenarios.ts'
import { MOCK_VERSION, MockUpdates, type UpdateStart } from './updates.ts'
import { allPace, endedRun, MockUpgradeAll, type AllRelay } from './upgradeAll.ts'

// Dev-only Knoll API. Env: KNOLL_MOCK_CONTEXT=relay, KNOLL_MOCK_PLANS=off, KNOLL_MOCK_SIGNUP, KNOLL_MOCK_EMAIL=off, KNOLL_MOCK_ONBOARDED=1,
// KNOLL_MOCK_ENGINE_FAIL=<step id> (the built-in runtime fails at that step, for example "boot"),
// KNOLL_MOCK_UPDATE=<start state> (see mock/updates.ts; default available),
// KNOLL_MOCK_NO_RELEASE=1 (the release has no den images: only "Build locally" prepares them),
// KNOLL_MOCK_CLOCK_SKEW=<seconds>|error (the clock check of the relay: above 5 s the secret store card warns),
// KNOLL_MOCK_LOGIN=approval|user_off|conflict|serve (start at login: what the app reports when it is on; serve: no desktop app).
// Page query ?mock=<scenario> resets the local node for screenshots: see mock/scenarios.ts.
// Seeded relay pages: /device?code=WXYZ-2345, /invite?token=wi_demo, /login/email?token=we_demo, /verify-email?token=wv_demo.
const LOCAL_TOKEN = 'dev'
const PASSWORD = 'den123'

/** Runs before the app: ?theme=light|dark, ?jobs=1|0 (jobs panel) and ?stage=0..3 (onboarding step). */
const PAGE_SWITCHES = `(() => {
  const q = new URLSearchParams(location.search)
  const theme = q.get('theme')
  if (theme === 'light' || theme === 'dark') localStorage.setItem('knoll.theme', theme)
  if (q.get('jobs') === '1') localStorage.setItem('knoll.jobs.open', '1')
  if (q.get('jobs') === '0') localStorage.removeItem('knoll.jobs.open')
  if (q.has('stage')) sessionStorage.setItem('knoll.onboarding.stage', q.get('stage'))
})()`

/** A settings value must be one of the allowed ones, like the server validates it. */
function oneOf<T extends string>(v: T | undefined, allowed: readonly T[], key: string): T | undefined {
  if (v === undefined || v === '') return undefined
  if (!allowed.includes(v)) throw new HttpError(400, 'bad_request', `${key} must be ${allowed.join(', ')}`)
  return v
}

function seedNodes(): Map<string, MockNode> {
  const nodes = new Map<string, MockNode>()
  const base = { version: MOCK_VERSION, backend: 'docker' }
  // studio: this machine, no Docker, nothing set up yet (first run).
  const studio = makeStudio(false)
  const wsl = makeNode({ ...base, id: 'n-wsl', name: 'linux-box', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.4' }, true, false, [
    'runc',
    'runsc',
  ])
  const gpu = makeNode(
    { ...base, id: 'n-gpu', name: 'gpu-box', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.4' },
    true,
    false,
    ['runc', 'runsc'],
    { cpus: 32, memory_mb: 131072, disk_free_mb: 1_800_000 },
  )
  const laptop = makeNode(
    {
      ...base,
      id: 'n-laptop',
      name: 'old-laptop',
      os: 'windows',
      arch: 'amd64',
      engine: 'Docker Desktop 4.40',
      hints: [
        'Docker Desktop on Windows runs dens with runc only. For stronger isolation, run Knoll in WSL2 with Docker Engine and gVisor (runsc).',
      ],
    },
    false,
    false,
    ['runc'],
  )
  const pi = makeNode(
    { ...base, id: 'n-pi', name: 'raspberry', os: 'linux', arch: 'arm64', engine: 'Docker Engine 27.5' },
    true,
    false,
    ['runc'],
    { cpus: 4, memory_mb: 3797, disk_free_mb: 21_000 },
  )
  const nas = makeNode({ ...base, id: 'n-nas', name: 'home-nas', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.1' }, true, false, ['runc'])
  // lab: Linux without Docker, for the Docker help and the built-in runtime on Linux.
  const lab = makeNode({ ...base, id: 'n-lab', name: 'lab-server', os: 'linux', arch: 'amd64', engine: '' }, true, false, null)
  for (const n of [studio, wsl, gpu, laptop, pi, nas, lab]) nodes.set(n.info.id, n)
  // raspberry runs an old Knoll: no secret use in a running den ("Needs Knoll v0.2.12").
  pi.info.version = '0.2.11'
  pi.info.api_features = inferFeatures(pi.info.version, null)
  return nodes
}

function seedCloud(nodes: Map<string, MockNode>, relayContext: boolean): MockRelay {
  const r = new MockRelay(
    {
      name: relayContext ? 'Knoll relay (mock)' : 'relay.example.org',
      url: relayContext ? '' : 'https://relay.example.org',
      plans: process.env.KNOLL_MOCK_PLANS !== 'off',
      billing: true,
      emailLogin: process.env.KNOLL_MOCK_EMAIL !== 'off',
      signup: (process.env.KNOLL_MOCK_SIGNUP as 'open' | 'invite' | 'closed' | undefined) ?? 'open',
      ownerEmail: 'demo@knoll.dev',
    },
    nodes,
  )
  const demo = r.addUser('demo@knoll.dev', PASSWORD, 'Demo User', 'u-demo')
  const alice = r.addUser('alice@knoll.dev', PASSWORD, 'Alice', 'u-alice')
  const bob = r.addUser('bob@knoll.dev', PASSWORD, 'Bob', 'u-bob')
  const carol = r.addUser('carol@knoll.dev', PASSWORD, undefined, 'u-carol')
  const dave = r.addUser('dave@knoll.dev', PASSWORD, 'Dave', 'u-dave')
  r.addUser('old@knoll.dev', PASSWORD, undefined, 'u-old')

  const acme = r.addTeam('Acme', demo, 't-acme')
  acme.paidSeats = 3
  acme.billingStatus = 'active'
  r.addMember(acme, alice, 'manager', 20)
  r.addMember(acme, bob, 'member', 12)
  r.addMember(acme, carol, 'viewer', 3)
  acme.groups.push({ id: 'g-ops', name: 'ops', members: ['u-bob'] }, { id: 'g-qa', name: 'qa', members: ['u-carol'] })
  const rule = (id: string, subject: string, resource: string, actions: string[], effect: 'allow' | 'deny', note?: string) =>
    acme.rules.push({ id, subject, resource, actions, effect, note, created_by: 'u-demo', created_at: iso(60 * 24 * 5) })
  rule('r-1', 'group:g-ops', 'den-tag:prod', ['use'], 'deny', 'Production runs only through the deploy pipeline.')
  rule('r-2', 'role:viewer', 'den-tag:demo', ['view', 'use'], 'allow', 'Viewers may try the demo dens.')
  rule('r-3', 'group:g-qa', 'node-tag:gpu', ['create'], 'allow')
  acme.invites.push({
    id: 'i-demo',
    email: 'new@knoll.dev',
    role: 'member',
    emailed: false,
    expires_at: new Date(Date.now() + 6 * 864e5).toISOString(),
    created_by: 'u-demo',
    token: 'wi_demo',
    link: r.link('/invite?token=wi_demo'),
  })
  r.linkNode(acme, 'n-wsl', ['linux', 'gvisor'])
  r.linkNode(acme, 'n-gpu', ['gpu', 'prod'])
  r.linkNode(acme, 'n-laptop', ['windows'])
  r.linkNode(acme, 'n-lab', ['linux'])
  if (!relayContext) r.linkNode(acme, LOCAL_NODE, [])

  const side = r.addTeam('Side project', dave, 't-side')
  r.addMember(side, demo, 'member', 2)
  r.linkNode(side, 'n-pi', ['arm'])

  // A fixed id gives screenshots a stable den link.
  const claim = (
    t: RelayTeam,
    node: string,
    req: CreateDenRequest,
    state: 'running' | 'stopped',
    creator: string,
    tags: string[],
    minutesAgo: number,
    id?: string,
  ) => {
    const b = addDen(nodes.get(node)!, req, state, minutesAgo, undefined, id)
    r.claim(b, t.id, creator, tags)
  }
  claim(acme, 'n-wsl', { kind: 'desktop', name: 'agent-browser', isolation: 'runsc', display: { width: 1440, height: 900 } }, 'running', 'u-demo', ['demo'], 12, 'agent-browser')
  claim(acme, 'n-wsl', { kind: 'shell', name: 'build-box', resources: { cpus: 2, memory_mb: 4096 } }, 'stopped', 'u-bob', ['ci'], 60 * 30)
  claim(acme, 'n-gpu', { kind: 'shell', name: 'train-01', resources: { cpus: 8, memory_mb: 32768 } }, 'running', 'u-alice', ['prod'], 60 * 5, 'train-01')
  claim(acme, 'n-gpu', { kind: 'desktop', name: 'notebook' }, 'running', 'u-bob', ['prod', 'demo'], 90)
  claim(acme, 'n-laptop', { kind: 'shell', name: 'legacy-tools' }, 'stopped', 'u-demo', [], 60 * 48)
  claim(side, 'n-pi', { kind: 'shell', name: 'pi-shell' }, 'running', 'u-dave', [], 60 * 3)
  claim(side, 'n-pi', { kind: 'desktop', name: 'pi-desktop' }, 'running', 'u-demo', [], 60 * 2, 'pi-desktop')
  r.secrets.add(side.id, 'pi-token', 'pi-0000-token', 'u-dave', { description: 'Token of the home sensor API.', tags: ['iot'] }, 60 * 24 * 2)

  // Team secrets of Acme: rules on secrets, versions, expiry, one attached to train-01.
  rule('r-4', 'group:g-ops', 'secret-tag:db', ['read'], 'allow', 'Ops may read database passwords.')
  rule('r-5', 'user:u-bob', 'secret:stripe-key', ['use'], 'deny')
  const day = 60 * 24
  const sec = r.secrets
  sec.add(acme.id, 'db-password', 'correct-horse-battery-staple', 'u-alice', { description: 'Postgres password of the app user.', tags: ['db', 'prod'] }, 20 * day)
  sec.bump(acme.id, 'db-password', 'tr0ub4dor-and-3', 'u-alice', 4 * day)
  // Split: GitHub push protection takes the whole mock key for a real one.
  sec.add(acme.id, 'stripe-key', ['sk', 'test', '51Mock000000000000000000'].join('_'), 'u-demo', {
    description: 'Stripe API key, test mode.',
    tags: ['billing'],
    expires_at: new Date(Date.now() + 9 * 864e5).toISOString(),
  }, 6 * day)
  sec.add(acme.id, 'deploy-ssh-key', '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ\n-----END OPENSSH PRIVATE KEY-----\n', 'u-demo', {
    tags: ['ci'],
  }, 12 * day)
  sec.add(acme.id, 'old-token', 'legacy-0000', 'u-demo', { expires_at: new Date(Date.now() - 3 * 864e5).toISOString() }, 90 * day)
  sec.addTOTP(acme.id, 'github-2fa', 'otpauth://totp/GitHub:ops%40acme.dev?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=GitHub', 'u-alice', {
    description: '2FA of the shared GitHub ops account.',
    tags: ['ci'],
  }, 3 * day)
  sec.log(acme.id, 'github-2fa', 'otp_show', 'u-alice', { version: 1, from: '10.0.0.7' })
  const train = [...nodes.get('n-gpu')!.dens.values()].find((b) => b.name === 'train-01')
  if (train) {
    train.secrets = [{ secret: 'db-password', env: 'DB_PASSWORD' }, { secret: 'deploy-ssh-key', file: 'id_ed25519' }]
    train.secrets_by = 'u-alice'
    sec.log(acme.id, 'db-password', 'use', '', { node_id: 'n-gpu', den_id: train.id, from: '10.0.0.12' })
  }

  // Fixed tokens so that the relay pages can be opened directly.
  r.devices.set('WXYZ-2345', {
    deviceCode: 'wd_seeded',
    userCode: 'WXYZ-2345',
    client: 'knoll CLI 0.2 on build-server (linux/amd64)',
    expires: Date.now() + 864e5,
    status: 'pending',
  })
  r.emailTokens.set('we_demo', { userId: 'u-demo', reusable: true })
  r.verifyTokens.set('wv_demo', 'u-demo')
  const cli = r.createSession('u-demo', 'cli: knoll 0.2 on studio')
  r.createSession('u-demo', 'browser: Firefox on Linux')
  void cli
  const secret = 'wt_seeded000000000000000000000000'
  r.apiTokens.set('k-ci', {
    id: 'k-ci',
    name: 'ci',
    prefix: secret.slice(0, 8),
    team_id: 't-acme',
    created_at: iso(60 * 24 * 9),
    last_used_at: iso(42),
    expires_at: new Date(Date.now() + 80 * 864e5).toISOString(),
    userId: 'u-demo',
    secret,
  })
  return r
}

function seedHome(nodes: Map<string, MockNode>): MockRelay {
  const r = new MockRelay(
    { name: 'home.example.org', url: 'https://home.example.org', plans: false, billing: false, emailLogin: false, signup: 'invite', ownerEmail: 'sam@example.org' },
    nodes,
  )
  const sam = r.addUser('sam@example.org', PASSWORD, 'Sam', 'u-sam')
  const home = r.addTeam('Home lab', sam, 't-home')
  r.linkNode(home, 'n-nas', ['storage'])
  r.linkNode(home, LOCAL_NODE, [])
  const b = addDen(nodes.get('n-nas')!, { kind: 'shell', name: 'media-box' }, 'running', 60 * 7)
  r.claim(b, home.id, 'u-sam', ['media'])
  // No secret store on this relay: the Secrets page shows its banner.
  r.secrets.store.turnOff()
  return r
}

interface ProfileRow {
  name: string
  relay: MockRelay
  relayUrl: string
  token: string
  user: User
  team?: string
  expires: string
}

export function knollMock(): Plugin {
  const relayContext = process.env.KNOLL_MOCK_CONTEXT === 'relay'
  const nodes = seedNodes()
  const cloud = seedCloud(nodes, relayContext)
  const home = seedHome(nodes)
  const wsl = seedWslRelay(nodes, PASSWORD)
  const readme = seedReadmeRelay(nodes, PASSWORD)
  const relays = [cloud, home, wsl, readme]
  const relayByUrl = (url: string) => {
    let host = ''
    try {
      host = new URL(url).host
    } catch {
      throw new HttpError(400, 'bad_request', 'relay_url must be an http(s) URL')
    }
    // Each mock relay also answers at https://new-<host>, to try "Change URL".
    const r = relays.find((x) => x.host === host.replace(/^new-/, ''))
    if (!r) throw new HttpError(503, 'unavailable', `cannot reach the relay at ${url} (mock relays: https://relay.example.org, https://home.example.org)`)
    return r
  }

  // Local hub state
  const profileName = (email: string, url: string) => `${email}@${new URL(url).host}`
  const mkProfile = (relay: MockRelay, url: string, s: Session, team?: string): ProfileRow => ({
    name: profileName(s.user.email, url),
    relay,
    relayUrl: url,
    token: s.token,
    user: s.user,
    team,
    expires: s.expires_at,
  })
  const profiles: ProfileRow[] = [
    mkProfile(cloud, 'https://relay.example.org', cloud.createSession('u-demo', 'Knoll desktop on studio'), 't-acme'),
    mkProfile(home, 'https://home.example.org', home.createSession('u-sam', 'Knoll desktop on studio'), 't-home'),
    {
      name: 'old@knoll.dev@relay.example.org',
      relay: cloud,
      relayUrl: 'https://relay.example.org',
      token: 'ws_expired',
      user: { id: 'u-old', email: 'old@knoll.dev', email_verified: true },
      expires: iso(60 * 24 * 3),
    },
  ]
  let currentProfile = profiles[0].name
  // ?mock=relays and relays-manual show only the relay on linux-box; the other scenarios the seeded profiles.
  const baseProfiles = [...profiles]
  const wslProfiles = [WSL_OPERATOR, WSL_MEMBER].map((id) => mkProfile(wsl, WSL_RELAY_URL, wsl.createSession(id, 'Knoll desktop on studio')))
  // ?mock=readme shows only the readme relay, and this machine has no links.
  const readmeProfile = mkProfile(readme, README_RELAY_URL, readme.createSession(README_USER, 'Knoll desktop on studio'), README_TEAM)
  const links: NodeLink[] = relayContext
    ? []
    : [
        {
          id: 'l-t-acme',
          relay_url: 'https://relay.example.org',
          team_id: 't-acme',
          team_name: 'Acme',
          node_id: LOCAL_NODE,
          profile: profiles[0].name,
          connected: true,
          created_at: iso(60 * 24 * 6),
        },
        {
          id: 'l-t-home',
          relay_url: 'https://home.example.org',
          team_id: 't-home',
          team_name: 'Home lab',
          node_id: LOCAL_NODE,
          connected: false,
          error: 'dial tcp 192.168.1.20:443: connect: connection refused',
          created_at: iso(60 * 24 * 20),
        },
      ]
  const baseLinks = [...links]
  let settings: Settings = {
    node_name: 'studio',
    relay_host: false,
    runner_enabled: true,
    default_runtime: 'auto',
    onboarded: process.env.KNOLL_MOCK_ONBOARDED === '1',
    notch_view: false,
    notch_max_items: 5,
    notch_previews: true,
    install_cli: true,
    start_at_login: false,
    update_mode: 'ask',
    update_channel: 'stable',
    update_token_set: false,
    image_update_mode: 'ask',
    image_source: 'release',
  }
  const updates = new MockUpdates((process.env.KNOLL_MOCK_UPDATE as UpdateStart | undefined) ?? 'available')

  const profileView = (p: ProfileRow): Profile => ({
    name: p.name,
    relay_url: p.relayUrl,
    user: p.user,
    team: p.team,
    current: p.name === currentProfile,
    expires_at: p.expires,
    valid: p.relay.userOf(p.token) !== null,
  })
  const getProfile = (name: string) => {
    const p = profiles.find((x) => x.name === name)
    if (!p) throw new HttpError(404, 'not_found', `profile ${name} not found`)
    return p
  }
  const upsertProfile = (relay: MockRelay, url: string, s: Session, name?: string): Profile => {
    const row = mkProfile(relay, url, s)
    if (name) row.name = name
    const i = profiles.findIndex((x) => x.name === row.name)
    if (i >= 0) profiles[i] = row
    else profiles.push(row)
    if (profiles.length === 1 || !profiles.some((x) => x.name === currentProfile)) currentProfile = row.name
    return profileView(row)
  }
  const dropLink = (l: NodeLink) => {
    relayByUrl(l.relay_url).teams.get(l.team_id)?.nodes.delete(LOCAL_NODE)
    const studio = nodes.get(LOCAL_NODE)!
    for (const [id, b] of studio.dens) if (b.labels?.[LINK_LABEL] === l.id) studio.dens.delete(id)
    links.splice(links.indexOf(l), 1)
  }

  /** The team of this machine on the relay in its process: with "relay_host" on, that is relay.example.org. */
  const hostTeam = (): HostTeam | undefined => {
    const team = settings.relay_host ? [...cloud.teams.values()].find((t) => t.nodes.has(LOCAL_NODE)) : undefined
    return team && { relay_url: 'https://relay.example.org', team_id: team.id, team_name: team.name, node_id: LOCAL_NODE }
  }

  /** Links that dens of this machine have and the link list does not have (?mock=lost-link). */
  const lostLinks = (): LostLink[] => {
    const dens: Record<string, string[]> = {}
    for (const b of nodes.get(LOCAL_NODE)!.dens.values()) {
      const id = b.labels?.[LINK_LABEL]
      if (id && !links.some((l) => l.id === id)) (dens[id] ??= []).push(b.id)
    }
    return Object.entries(dens).map(([id, ids]) => ({ id, dens: ids.length, den_ids: ids, removed_dens: id === REMOVED_LINK ? ids.length : undefined }))
  }

  const localSummary = (): NodeSummary => {
    const n = nodes.get(LOCAL_NODE)!
    const info = nodeInfo(n)
    return {
      id: info.id,
      ref: info.id,
      name: info.name,
      os: info.os,
      arch: info.arch,
      online: true,
      local: true,
      via: 'local',
      last_seen: n.lastSeen,
      dens: info.dens,
      default_engine: info.default_engine,
      engines: info.engines,
      ready: info.ready,
      images: info.images,
      image_update_mode: info.image_update_mode,
      // Like the hub: GET /api/v1/node of the local node.
      version: info.version,
      api_features: info.api_features,
      update: info.update,
    }
  }
  const hubNodes = (): NodeSummary[] => {
    const out = [localSummary()]
    for (const p of profiles) {
      if (!p.relay.userOf(p.token)) continue
      for (const t of p.relay.teamsOf(p.user.id)) {
        for (const s of p.relay.nodeSummaries(t, p.user.id)) {
          const self = s.id === LOCAL_NODE
          out.push({ ...s, ref: `${p.name}:${t.id}:${s.id}`, profile: p.name, local: self, via: self ? 'self' : 'relay' })
        }
      }
    }
    return out
  }
  /** The relays of the profiles for the upgrade of all: one per URL, with the operator's profile first. */
  const allRelays = (): AllRelay[] => {
    const out = new Map<string, AllRelay>()
    for (const p of profiles) {
      const operator = p.relay.userOf(p.token)?.email === p.relay.opts.ownerEmail
      const r = out.get(p.relayUrl)
      if (!r) out.set(p.relayUrl, { url: p.relayUrl, relay: p.relay, operator, profile: p.name, profiles: [p.name] })
      else {
        r.profiles.push(p.name)
        if (operator && !r.operator) Object.assign(r, { operator, profile: p.name })
      }
    }
    return [...out.values()]
  }
  const upgradeAll = new MockUpgradeAll({
    nodes: () => hubNodes(),
    relays: allRelays,
    local: () => updates.status(),
    localName: () => nodes.get(LOCAL_NODE)!.info.name,
    applyLocal: () => updates.apply(),
    nodeMap: nodes,
  })
  /** GET /api/v1/dens: the dens of this machine and of every node of every profile, like the hub. */
  const hubDens = (): DenList => {
    const list: DenList = { dens: [], errors: [] }
    const studio = nodes.get(LOCAL_NODE)!
    for (const b of studio.dens.values()) {
      list.dens.push({ den: b, node_ref: LOCAL_NODE, node_id: LOCAL_NODE, node_name: studio.info.name, via: 'local' })
    }
    for (const p of profiles) {
      if (!p.relay.userOf(p.token)) continue
      for (const t of p.relay.teamsOf(p.user.id)) {
        const { dens, errors } = p.relay.denList(t, p.user.id, p.relayUrl)
        const ref = (id: string) => `${p.name}:${t.id}:${id}`
        for (const e of dens) if (e.node_id !== LOCAL_NODE) list.dens.push({ ...e, node_ref: ref(e.node_id), profile: p.name })
        for (const e of errors) if (e.node_ref !== LOCAL_NODE) list.errors.push({ ...e, node_ref: ref(e.node_ref) })
      }
    }
    return list
  }

  /** GET /api/v1/metrics/current of the hub: the usage of every online node with the metrics feature. */
  const hubMetrics = (): MetricsList => {
    const list: MetricsList = { nodes: [], dens: [], errors: [] }
    const studio = nodes.get(LOCAL_NODE)!
    addUsage(list, studio, [...studio.dens.values()], { node_ref: LOCAL_NODE, via: 'local' })
    for (const p of profiles) {
      if (!p.relay.userOf(p.token)) continue
      for (const t of p.relay.teamsOf(p.user.id)) {
        for (const s of p.relay.nodeSummaries(t, p.user.id)) {
          const n = p.relay.nodes.get(s.id)
          if (s.id === LOCAL_NODE || !n || !s.online) continue
          const dens = [...n.dens.values()].filter((b) => p.relay.denVisible(t, p.user.id, b))
          addUsage(list, n, dens, { node_ref: `${p.name}:${t.id}:${s.id}`, profile: p.name, team_id: t.id, team_name: t.name, via: 'relay' })
        }
      }
    }
    return list
  }

  const bearer = (req: IncomingMessage, url: URL) => {
    const h = req.headers.authorization
    if (h?.startsWith('Bearer ')) return h.slice(7)
    return url.searchParams.get('token') ?? ''
  }
  const teamHeader = (req: IncomingMessage, url: URL) => {
    const h = req.headers['x-knoll-team']
    return (Array.isArray(h) ? h[0] : h) || url.searchParams.get('team') || null
  }

  /** "<profile>:<team>:<node>" → the relay call of that profile. */
  const splitRef = (ref: string) => {
    const parts = ref.split(':')
    if (parts.length !== 3) throw new HttpError(404, 'not_found', `node ${ref} not found`)
    return { profile: getProfile(parts[0]), team: parts[1], node: parts[2] }
  }

  /** The den of a node ref of the hub (or a node id in the relay context), for the entrances. */
  const placeOf = (ref: string, denId: string): Place | null => {
    let node = ref
    let slug: string | undefined
    let host: string | undefined
    if (relayContext) {
      slug = 'acme'
      host = cloud.host
    } else if (ref !== LOCAL_NODE) {
      const parts = ref.split(':')
      if (parts.length !== 3) return null
      const row = profiles.find((x) => x.name === parts[0])
      node = parts[2]
      slug = row?.relay.teams.get(parts[1])?.slug
      host = row?.relay.host
    }
    const b = nodes.get(node)?.dens.get(denId)
    return b ? { den: b, teamSlug: slug, relayHost: host } : null
  }
  const entrances = new MockEntrances(placeOf)
  const localRecordings = new MockRecordings('/Users/me/Movies/Knoll')

  async function handle(req: IncomingMessage, res: ServerResponse) {
    const url = new URL(req.url ?? '/', 'http://mock')
    const method = req.method ?? 'GET'
    const p = url.pathname
    const send = (status: number, body?: unknown) => sendJson(res, status, body)

    if (relayContext) {
      if (p.startsWith('/api/v1/entrances')) {
        if (!cloud.userOf(bearer(req, url))) throw new HttpError(401, 'unauthorized', 'missing or invalid token')
        const r = await entrances.handle(method, p, url, req)
        if (r) return send(r.status, r.body)
      }
      return cloud.handle({ method, path: p, url, token: bearer(req, url), team: teamHeader(req, url), req, res })
    }

    if (bearer(req, url) !== LOCAL_TOKEN) throw new HttpError(401, 'unauthorized', 'missing or invalid token')
    if (!updates.healthy()) throw new HttpError(503, 'unavailable', 'Knoll restarts to update')
    if (p === '/api/v1/me' && method === 'GET')
      return send(200, { context: 'local', version: MOCK_VERSION, api_features: ['entrances', 'forwards', 'link_url', 'lost_links', 'metrics', 'udp', 'upgrade_all'] } satisfies Me)
    const er = await entrances.handle(method, p, url, req)
    if (er) return send(er.status, er.body)
    if (p === '/api/v1/metrics/current' && method === 'GET') return send(200, hubMetrics())
    if (p === '/api/v1/nodes' && method === 'GET') return send(200, hubNodes())
    if (p === '/api/v1/dens' && method === 'GET') {
      const list = hubDens()
      const node = url.searchParams.get('node')
      if (!node) return send(200, list)
      return send(200, { dens: list.dens.filter((e) => e.node_ref === node), errors: list.errors.filter((x) => x.node_ref === node) })
    }
    if (p === '/api/v1/settings' && method === 'GET') return send(200, { ...settings, links })
    if (p === '/api/v1/settings' && method === 'PUT') {
      const s = await json<Settings>(req)
      settings = {
        ...settings,
        node_name: s.node_name || settings.node_name,
        default_runtime: s.default_runtime || settings.default_runtime,
        relay_host: s.relay_host ?? settings.relay_host,
        relay_listen: (s.relay_host ?? settings.relay_host) ? '0.0.0.0:7780' : undefined,
        onboarded: s.onboarded ?? settings.onboarded,
        notch_view: s.notch_view ?? settings.notch_view,
        notch_max_items: s.notch_max_items ?? settings.notch_max_items,
        notch_previews: s.notch_previews ?? settings.notch_previews,
        install_cli: s.install_cli ?? settings.install_cli,
        start_at_login: s.start_at_login ?? settings.start_at_login,
        update_mode: s.update_mode ?? settings.update_mode,
        update_channel: s.update_channel ?? settings.update_channel,
        // Write only: keep whether a token is set, never the token.
        update_token_set: s.update_token === undefined ? settings.update_token_set : s.update_token !== '',
        image_update_mode: oneOf(s.image_update_mode, ['auto', 'ask', 'off'], 'image_update_mode') ?? settings.image_update_mode,
        image_source: oneOf(s.image_source, ['release', 'build'], 'image_source') ?? settings.image_source,
      }
      updates.mode = settings.update_mode ?? 'ask'
      updates.channel = settings.update_channel ?? 'stable'
      updates.setToken(!!settings.update_token_set)
      const studio = nodes.get(LOCAL_NODE)!
      studio.info.name = settings.node_name
      studio.settings = { image_update_mode: settings.image_update_mode ?? 'ask', image_source: settings.image_source ?? 'release' }
      return send(200, { ...settings, links })
    }
    if (p === '/api/v1/updates' && method === 'GET') return send(200, updates.status())
    if (p === '/api/v1/updates/check' && method === 'POST') return send(200, await updates.check())
    if (p === '/api/v1/updates/releases' && method === 'GET') return send(200, updates.releases())
    if (p === '/api/v1/updates/apply' && method === 'POST') return send(200, updates.apply())
    if (p === '/api/v1/updates/all/plan' && method === 'GET') return send(200, { targets: upgradeAll.plan() })
    if (p === '/api/v1/updates/all' && method === 'GET') return send(200, upgradeAll.current())
    if (p === '/api/v1/updates/all' && method === 'POST') return send(202, upgradeAll.start())
    if (p === '/api/v1/updates/all/cancel' && method === 'POST') return send(200, upgradeAll.cancel())
    if (p === '/api/v1/updates/all/retry' && method === 'POST') return send(200, upgradeAll.retry((await json<{ id: string }>(req)).id))
    if (p === '/api/v1/desktop/cli' && method === 'GET') {
      const on = settings.install_cli !== false
      const st: DesktopCLIStatus = {
        enabled: on,
        state: on ? 'installed' : 'removed',
        path: '/Users/demo/.local/bin/knoll',
        target: '/Applications/Knoll.app/Contents/MacOS/knoll',
        path_note: on ? 'Open a new terminal to use knoll.' : '',
        message: on ? 'The knoll command is on the PATH:' : 'The knoll command is not installed by the app.',
      }
      return send(200, st)
    }
    if (p === '/api/v1/desktop/start-at-login' && method === 'GET') {
      const mode = process.env.KNOLL_MOCK_LOGIN ?? ''
      if (mode === 'serve') throw new HttpError(404, 'not_found', 'not found')
      const on = !!settings.start_at_login
      const st: DesktopLoginStatus = { enabled: on, state: on ? 'on' : 'off', message: on ? 'Knoll starts when you log in.' : 'Knoll does not start when you log in.' }
      if (on && mode === 'approval') Object.assign(st, { state: 'approval', open_settings: true, message: 'Allow Knoll in System Settings → General → Login Items.' })
      if (on && mode === 'user_off') Object.assign(st, { state: 'user_off', message: 'Turned off in Task Manager → Startup apps. Turn Knoll on there to start it when you log in.' })
      if (on && mode === 'conflict')
        Object.assign(st, {
          state: 'conflict',
          entry: '/home/demo/.config/autostart/knoll.desktop',
          message: 'Another knoll.desktop that Knoll did not write is in the autostart folder. Knoll does not change it. Remove it to let Knoll add its own.',
        })
      return send(200, st)
    }
    if (p === '/api/v1/desktop/start-at-login/open-settings' && method === 'POST') return send(204)

    // Profiles
    if (p === '/api/v1/profiles' && method === 'GET') return send(200, profiles.map(profileView))
    if (p === '/api/v1/profiles/login' && method === 'POST') {
      const b = await json<ProfileLoginRequest>(req)
      const relay = relayByUrl(b.relay_url)
      const client = 'Knoll desktop on studio'
      if (b.method === 'password') {
        const s = b.signup
          ? relay.signup({ email: b.email ?? '', password: b.password ?? '', client })
          : relay.login(b.email ?? '', b.password ?? '', client)
        return send(200, { profile: upsertProfile(relay, b.relay_url, s, b.name) })
      }
      if (b.method === 'token') return send(200, { profile: upsertProfile(relay, b.relay_url, relay.tokenLogin(b.token ?? '', client), b.name) })
      if (b.method === 'device') {
        // Mock: the approval page of a fake relay is not reachable; the first user approves after 5 s.
        return send(200, { device: relay.startDevice(client, [...relay.users.keys()][0]) })
      }
      throw new HttpError(400, 'bad_request', 'method must be password, device or token')
    }
    if (p === '/api/v1/profiles/login/poll' && method === 'POST') {
      const b = await json<ProfileLoginPollRequest>(req)
      const relay = relayByUrl(b.relay_url)
      return send(200, { profile: upsertProfile(relay, b.relay_url, relay.pollDevice(b.device_code), b.name) })
    }
    const pu = p.match(/^\/api\/v1\/profiles\/([^/]+)\/use$/)
    if (pu && method === 'POST') {
      const row = getProfile(decodeURIComponent(pu[1]))
      currentProfile = row.name
      return send(200, profileView(row))
    }
    const pd = p.match(/^\/api\/v1\/profiles\/([^/]+)$/)
    if (pd && method === 'DELETE') {
      const row = getProfile(decodeURIComponent(pd[1]))
      row.relay.sessions.delete(row.token)
      for (const l of links.filter((x) => x.profile === row.name)) dropLink(l)
      profiles.splice(profiles.indexOf(row), 1)
      if (currentProfile === row.name) currentProfile = profiles[0]?.name ?? ''
      return send(204)
    }
    const pr = p.match(/^\/api\/v1\/profiles\/([^/]+)\/relay(\/api\/v1\/.*)$/)
    if (pr) {
      const row = getProfile(decodeURIComponent(pr[1]))
      return row.relay.handle({ method, path: pr[2], url, token: row.token, team: teamHeader(req, url), req, res })
    }

    // Links
    if (p === '/api/v1/links' && method === 'GET')
      return send(200, url.searchParams.get('host') === 'true' ? ({ links, host: hostTeam() } satisfies LinkList) : links)
    if (p === '/api/v1/links' && method === 'POST') {
      const b = await json<LinkRequest>(req)
      let relay: MockRelay
      let team: RelayTeam | undefined
      let profile: string | undefined
      if (b.code) {
        relay = relayByUrl(b.relay_url ?? '')
        const pairing = relay.pairings.get(b.code.trim().toUpperCase())
        if (!pairing || pairing.expires < Date.now()) throw new HttpError(403, 'forbidden', 'the pairing code is wrong or expired')
        relay.pairings.delete(b.code.trim().toUpperCase())
        team = relay.teams.get(pairing.team)
      } else {
        const row = getProfile(b.profile ?? '')
        if (!row.relay.userOf(row.token)) throw new HttpError(401, 'unauthorized', 'the session of this profile expired')
        relay = row.relay
        profile = row.name
        team = relay.teams.get(b.team ?? '')
        const role = team?.members.get(row.user.id)?.role
        if (!team || !role) throw new HttpError(404, 'not_found', `team ${b.team} not found`)
        if (role !== 'owner' && role !== 'manager') throw new HttpError(403, 'forbidden', 'only owners and managers add nodes')
      }
      if (!team) throw new HttpError(404, 'not_found', 'team not found')
      // Linking the same team again renews the link and keeps its id and dens.
      const again = links.find((l) => l.team_id === team.id && relayByUrl(l.relay_url) === relay)
      const profileUrl = profiles.find((x) => x.name === profile)?.relayUrl
      if (again && profileUrl && new URL(profileUrl).host !== new URL(again.relay_url).host)
        throw new HttpError(409, 'conflict', `link ${again.id} already links this node to this team at ${again.relay_url}, but profile ${profile} uses ${profileUrl}`)
      if (again) {
        Object.assign(again, { connected: true, error: undefined, profile: profile ?? again.profile })
        return send(200, again)
      }
      const max = relay.plan(team).max_nodes
      if (max && team.nodes.size >= max) throw new HttpError(403, 'quota_exceeded', `the team has ${team.nodes.size} of ${max} nodes`)
      relay.linkNode(team, LOCAL_NODE)
      const link: NodeLink = {
        id: `l-${team.id}`,
        relay_url: b.relay_url || profiles.find((x) => x.name === profile)!.relayUrl,
        team_id: team.id,
        team_name: team.name,
        node_id: LOCAL_NODE,
        profile,
        connected: true,
        created_at: new Date().toISOString(),
      }
      links.push(link)
      return send(201, link)
    }
    const ld = p.match(/^\/api\/v1\/links\/([^/]+)$/)
    if (ld && method === 'PATCH') {
      const l = links.find((x) => x.id === decodeURIComponent(ld[1]))
      if (!l) throw new HttpError(404, 'not_found', 'link not found')
      const to = ((await json<{ relay_url: string }>(req)).relay_url ?? '').replace(/\/+$/, '')
      const relay = relayByUrl(to)
      if (new URL(to).protocol !== 'https:') throw new HttpError(400, 'bad_request', `relay URL "${to}": use https`)
      if (relay !== relayByUrl(l.relay_url)) throw new HttpError(409, 'conflict', `the relay at ${to} does not know this link: it is another relay`)
      const keeps = profiles.some((x) => x.name === l.profile && new URL(x.relayUrl).host === new URL(to).host)
      Object.assign(l, { relay_url: to, connected: true, error: undefined, profile: keeps ? l.profile : undefined })
      return send(200, l)
    }
    if (ld && method === 'DELETE') {
      const id = decodeURIComponent(ld[1])
      const l = links.find((x) => x.id === id)
      if (!l && lostLinks().some((x) => x.id === id)) {
        const dens = nodes.get(LOCAL_NODE)!.dens
        for (const [den, b] of dens) if (b.labels?.[LINK_LABEL] === id) dens.delete(den)
        return send(204)
      }
      if (!l) throw new HttpError(404, 'not_found', 'link not found')
      dropLink(l)
      return send(204)
    }

    if (p === '/api/v1/lost-links' && method === 'GET') return send(200, lostLinks())
    const lm = p.match(/^\/api\/v1\/lost-links\/([^/]+)\/move$/)
    if (lm && method === 'POST') {
      const id = decodeURIComponent(lm[1])
      const b = await json<{ to?: string; local?: boolean }>(req)
      const lost = lostLinks().find((x) => x.id === id)
      if (!lost) throw new HttpError(404, 'not_found', `no lost link "${id}"`)
      if (!b.local && !links.some((l) => l.id === b.to)) throw new HttpError(404, 'not_found', `no link "${b.to}" on this node`)
      const run = [...nodes.get(LOCAL_NODE)!.dens.values()].filter((d) => d.labels?.[LINK_LABEL] === id && d.state === 'running')
      if (b.to && run.length > 0) {
        throw new HttpError(409, 'conflict', `a move to a team needs all dens of the lost link to be stopped, because a den that runs can have secrets of its old team in memory. These dens run: ${run.map((d) => d.name).join(', ')}. Stop them, then try again`)
      }
      for (const den of nodes.get(LOCAL_NODE)!.dens.values()) {
        if (den.labels?.[LINK_LABEL] !== id) continue
        if (b.to) den.labels[LINK_LABEL] = b.to
        else delete den.labels[LINK_LABEL]
      }
      return send(200, { dens: lost.dens })
    }

    // Recordings of this machine
    if (p === '/api/v1/local/recordings' && method === 'GET') return send(200, localRecordings.all())
    if (p === '/api/v1/local/recordings' && method === 'POST') {
      const body = await json<LocalRecordingRequest>(req)
      const n = nodes.get(body.node === LOCAL_NODE ? LOCAL_NODE : splitRef(body.node).node)
      if (!n) throw new HttpError(404, 'not_found', `node ${body.node} not found`)
      return send(201, localRecordings.start(getDen(n, body.den), 'local', body, body.node))
    }
    if (p === '/api/v1/local/folders' && method === 'GET') return send(200, localRecordings.listFolders(null, url.searchParams.get('path') ?? ''))
    const lr = p.match(/^\/api\/v1\/local\/recordings\/([^/]+)(\/stop|\/reveal)?$/)
    if (lr) {
      const id = decodeURIComponent(lr[1])
      if (method === 'POST' && lr[2] === '/stop') return send(200, localRecordings.stop(id))
      if (method === 'POST' && lr[2] === '/reveal') {
        localRecordings.get(id)
        return send(204)
      }
      if (method === 'DELETE' && !lr[2]) {
        localRecordings.delete(id)
        return send(204)
      }
    }

    // Node API through the hub
    const nm = p.match(/^\/api\/v1\/nodes\/([^/]+)\/api\/v1(\/.*)$/)
    if (nm) {
      const ref = decodeURIComponent(nm[1])
      if (ref === LOCAL_NODE) {
        if (settings.runner_enabled === false) throw new HttpError(404, 'not_found', 'no such node') // as the hub does
        return nodeApi(nodes.get(LOCAL_NODE)!, LOCAL_SCOPE, method, nm[2], url, req, res)
      }
      const { profile, team, node } = splitRef(ref)
      return profile.relay.handle({
        method,
        path: `/api/v1/nodes/${encodeURIComponent(node)}/api/v1${nm[2]}`,
        url,
        token: profile.token,
        team,
        req,
        res,
      })
    }
    throw new HttpError(404, 'not_found', `no route ${method} ${p}`)
  }

  /** WebSockets: find the node and den, with the same checks as HTTP. */
  function wsTarget(req: IncomingMessage, url: URL, ref: string, denId: string, channel: string) {
    let relay: MockRelay | null = null
    let token = ''
    let team: string | null = null
    let nodeId = ref
    if (relayContext) {
      relay = cloud
      token = bearer(req, url)
      team = teamHeader(req, url)
    } else {
      if (bearer(req, url) !== LOCAL_TOKEN) throw new HttpError(401, 'unauthorized', 'bad token')
      if (ref !== LOCAL_NODE) {
        const s = splitRef(ref)
        relay = s.profile.relay
        token = s.profile.token
        team = s.team
        nodeId = s.node
      }
    }
    const n = nodes.get(nodeId)
    if (!n) throw new HttpError(404, 'not_found', 'node not found')
    const b = getDen(n, denId)
    if (relay) {
      const user = relay.userOf(token)
      if (!user) throw new HttpError(401, 'unauthorized', 'bad session')
      const t = relay.pickTeam(user.id, team)
      if (!t.nodes.has(nodeId) || !relay.denVisible(t, user.id, b)) throw new HttpError(404, 'not_found', 'den not found')
      relay.checkNodeCall(t, user.id, n, 'GET', `/dens/${b.id}/${channel}`)
    }
    return { n, b }
  }

  const wss = new WebSocketServer({ noServer: true })

  return {
    name: 'knoll-mock-api',
    apply: 'serve',
    // Screenshot switches of the page: ?theme=light|dark, ?jobs=1|0, ?stage=0..3.
    transformIndexHtml: () => [{ tag: 'script', injectTo: 'head-prepend', children: PAGE_SWITCHES }],
    configureServer(server) {
      for (const r of relays) r.onMail = (to, text) => server.config.logger.info(`  [mock mail to ${to}] ${text}`)
      server.middlewares.use((req, res, next) => {
        if (req.url === '/healthz' && !relayContext) {
          const up = updates.healthy()
          res.writeHead(up ? 200 : 503, { 'Content-Type': 'text/plain' })
          res.end(up ? 'ok\n' : 'restarting\n')
          return
        }
        const license = req.url?.match(/^\/licenses\/(LICENSE|NOTICE|THIRD_PARTY_LICENSES)$/)
        if (license && !relayContext) {
          // As the local server: the license files of the repository.
          res.writeHead(200, { 'Content-Type': 'text/plain; charset=utf-8' })
          res.end(readFileSync(new URL(`../../${license[1]}`, import.meta.url)))
          return
        }
        if (!req.url?.startsWith('/api/')) {
          const scenario = new URL(req.url ?? '/', 'http://mock').searchParams.get('mock')
          if (scenario && req.method === 'GET' && !relayContext) {
            if (applyScenario(scenario, nodes, updates, (patch) => (settings = { ...settings, ...patch }))) {
              const relaysOnly = applyRelaysScenario(scenario, wsl, nodes)
              const withWsl = scenario === 'upgrade' || scenario.startsWith('upgrade-all')
              const readmeOnly = scenario === 'readme'
              const relayHost = scenario === 'relay-host'
              profiles.splice(
                0,
                profiles.length,
                ...(readmeOnly
                  ? [readmeProfile]
                  : relaysOnly
                    ? wslProfiles
                    : relayHost
                      ? baseProfiles.filter((x) => !x.relay.userOf(x.token))
                      : withWsl
                        ? [...baseProfiles, wslProfiles[0]]
                        : baseProfiles),
              )
              links.splice(0, links.length, ...(readmeOnly || relayHost ? [] : baseLinks))
              if (readmeOnly) seedReadmeStudio(nodes.get(LOCAL_NODE)!)
              allPace.nodeMs = scenario === 'upgrade-all' ? 40_000 : 9000
              upgradeAll.reset(scenario === 'upgrade-all-done' ? endedRun(upgradeAll.plan()) : undefined)
              currentProfile = profiles[0].name
              if (scenario === 'ports') seedPorts(nodes, entrances, profiles[0].name, cloud)
              else entrances.reset()
              if (scenario === 'recordings') seedRecordings(nodes, localRecordings, profiles[0].name)
              else {
                localRecordings.reset()
                for (const n of nodes.values()) n.recordings.reset()
              }
              server.config.logger.info(`  [mock] scenario ${scenario}`)
            } else server.config.logger.warn(`  [mock] unknown scenario ${scenario}. Known: ${Object.keys(SCENARIOS).join(', ')}`)
          }
          return next()
        }
        handle(req, res).catch((err: unknown) => {
          if (err instanceof HttpError) sendJson(res, err.status, { error: { code: err.code, message: err.message, ...err.extra } })
          else sendJson(res, 500, { error: { code: 'internal', message: String(err) } })
        })
      })
      server.httpServer?.on('upgrade', (req: IncomingMessage, socket: Duplex, head: Buffer) => {
        const url = new URL(req.url ?? '/', 'http://mock')
        const m = url.pathname.match(/^\/api\/v1\/nodes\/([^/]+)\/api\/v1\/dens\/([^/]+)\/(vnc|terminal|audio\/speaker|audio\/microphone)$/)
        if (!m) return
        const reject = (status: number, text: string) => {
          socket.end(`HTTP/1.1 ${status} ${text}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`)
        }
        let target: { n: MockNode; b: Den }
        try {
          target = wsTarget(req, url, decodeURIComponent(m[1]), decodeURIComponent(m[2]), m[3])
        } catch (err) {
          return reject(err instanceof HttpError ? err.status : 500, 'Error')
        }
        const { n, b } = target
        if (!n.online) return reject(503, 'Unavailable')
        if (b.state !== 'running') return reject(409, 'Conflict')
        if (m[3] !== 'terminal' && b.kind !== 'desktop') return reject(409, 'Conflict')
        wss.handleUpgrade(req, socket, head, (ws) => {
          if (m[3] === 'vnc') serveRfb(ws, desktopOf(n, b), `${b.name} (mock)`, () => {})
          else if (m[3] === 'audio/speaker') serveSpeaker(ws, process.env.KNOLL_MOCK_SOUND)
          else if (m[3] === 'audio/microphone') serveMicrophone(ws, url.searchParams.get('codec'), process.env.KNOLL_MOCK_SOUND)
          else serveTerminal(ws, b)
        })
      })
      server.httpServer?.once('listening', () => {
        setTimeout(() => {
          const addr = server.resolvedUrls?.local[0] ?? 'http://localhost:5173/'
          server.config.logger.info(
            relayContext
              ? `  Knoll mock (relay): ${addr}  sign in as demo@knoll.dev / ${PASSWORD} (also alice, bob, carol, dave)`
              : `  Knoll mock (local): ${addr}#token=${LOCAL_TOKEN}`,
          )
        }, 50)
      })
    },
  }
}
