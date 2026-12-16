import type { Entrance } from '../src/api/entrances.ts'
import type { Den } from '../src/api/types.ts'
import { inferFeatures } from '../src/lib/features.ts'
import { addDen, NODE_FEATURES, type MockNode } from './nodes.ts'
import { setPorts, type MockEntrances } from './ports.ts'
import type { MockRelay } from './relay.ts'
import { LOCAL_NODE } from './scenarios.ts'

const DEMO = { id: 'u-demo', email: 'demo@knoll.dev', name: 'Demo User', email_verified: true }
const ROUTES = 'https://apps.relay.example.org/f/acme'

/**
 * ?mock=ports: the Ports tab of agent-browser on linux-box (team Acme). One target port per
 * entrance kind, a UDP port, a public route, a limited relay port, and a port of train-01 that
 * opens in agent-browser. studio runs Knoll 0.2.20: its dens show the kind tabs that are off.
 */
export function seedPorts(nodes: Map<string, MockNode>, entrances: MockEntrances, profile: string, relay: MockRelay) {
  // The operator allows every mode, relay ports included.
  relay.entranceModes = ['connect', 'link', 'port', 'public', 'team']
  for (const id of ['n-wsl', 'n-gpu']) nodes.get(id)!.info.api_features = NODE_FEATURES
  const studio = nodes.get(LOCAL_NODE)!
  studio.info.version = '0.2.20'
  studio.info.api_features = inferFeatures(studio.info.version, null)
  if (![...studio.dens.values()].some((b) => b.name === 'scratch')) addDen(studio, { kind: 'shell', name: 'scratch' }, 'running', 20)

  const wsl = nodes.get('n-wsl')!
  const byName = (n: MockNode, name: string) => [...n.dens.values()].find((b) => b.name === name) as Den
  const browser = byName(wsl, 'agent-browser')
  const buildBox = byName(wsl, 'build-box')
  const train = byName(nodes.get('n-gpu')!, 'train-01')
  const at = (min: number) => new Date(Date.now() - min * 60_000).toISOString()
  const port = (p: number, name: string, protocol = 'tcp', enabled = true, connections = 0) => ({
    port: p,
    protocol,
    name,
    http: protocol === 'tcp' && p !== 5432,
    enabled,
    connections,
    created_at: at(90),
  })
  setPorts(
    browser,
    [port(8000, 'web', 'tcp', true, 3), port(5432, 'postgres', 'tcp', true, 1), port(53, 'dns', 'udp', true, 2), port(3000, 'vite', 'tcp', false)],
    [
      { port: 8000, protocol: 'tcp', address: '0.0.0.0', process: 'python3' },
      { port: 5432, protocol: 'tcp', address: '127.0.0.1', process: 'postgres' },
      { port: 53, protocol: 'udp', address: '0.0.0.0', process: 'dnsmasq' },
      { port: 5173, protocol: 'tcp', address: '0.0.0.0', process: 'node' },
      { port: 5900, protocol: 'tcp', address: '0.0.0.0', process: 'Xvnc' },
    ],
  )
  setPorts(train, [port(8888, 'jupyter')])

  const wslRef = `${profile}:t-acme:n-wsl`
  const gpuRef = `${profile}:t-acme:n-gpu`
  const base = {
    node: wslRef,
    den: browser.id,
    den_name: browser.name,
    mode: 'persistent' as const,
    state: 'listening' as const,
    idle_timeout_sec: 3600,
    connections: 0,
    flows: 0,
    bytes_in: 0,
    bytes_out: 0,
    created_by: 'ui' as const,
  }
  const MB = 1024 * 1024
  const list: Entrance[] = [
    { ...base, ref: 'm:f_web', id: 'f_web', kind: 'machine', remote_port: 8000, protocol: 'tcp', bind: '127.0.0.1', port: 8000, connections: 2, bytes_in: 18 * MB, bytes_out: 2 * MB, created_at: at(80) },
    {
      ...base,
      ref: 'r:acme:re_shop',
      id: 're_shop',
      kind: 'route',
      remote_port: 8000,
      protocol: 'tcp',
      team_id: 't-acme',
      name: 'shop',
      url: `${ROUTES}/shop/`,
      connections: 1,
      bytes_in: 54 * MB,
      bytes_out: 3 * MB,
      access: { who: 'public' },
      owner: DEMO,
      created_at: at(60),
    },
    {
      ...base,
      ref: 'r:acme:re_docs',
      id: 're_docs',
      kind: 'route',
      remote_port: 8000,
      protocol: 'tcp',
      team_id: 't-acme',
      name: 'docs',
      url: `${ROUTES}/docs/`,
      access: { who: 'team', allow_ips: ['203.0.113.0/24'], expires_at: new Date(Date.now() + 3 * 864e5).toISOString() },
      route: { add_prefix: '/docs' },
      created_by: 'cli',
      owner: DEMO,
      created_at: at(50),
    },
    {
      ...base,
      ref: 'r:acme:re_devweb',
      id: 're_devweb',
      kind: 'connect',
      remote_port: 8000,
      protocol: 'tcp',
      team_id: 't-acme',
      name: 'dev-web',
      url: 'knoll connect acme/dev-web',
      access: { who: 'users', users: ['u-bob'], groups: ['g-qa'] },
      created_by: 'mcp',
      owner: DEMO,
      created_at: at(40),
    },
    {
      ...base,
      ref: `n:${wslRef}:be_pg`,
      id: 'be_pg',
      kind: 'den',
      remote_port: 5432,
      protocol: 'tcp',
      bind: '127.0.0.1',
      port: 15432,
      listen_node: wslRef,
      listen_den: buildBox.id,
      listen_den_name: buildBox.name,
      state: 'waiting',
      message: `den ${buildBox.name} is stopped`,
      created_at: at(35),
    },
    {
      ...base,
      ref: 'r:acme:re_pg',
      id: 're_pg',
      kind: 'relay_port',
      remote_port: 5432,
      protocol: 'tcp',
      team_id: 't-acme',
      name: 'port-27003',
      port: 27003,
      url: 'tcp://relay.example.org:27003',
      connections: 50,
      bytes_in: 7 * MB,
      bytes_out: 1 * MB,
      access: { who: 'public', allow_ips: ['198.51.100.7/32'] },
      limit: { kind: 'connections', at: new Date().toISOString(), count: 14 },
      owner: DEMO,
      created_at: at(30),
    },
    {
      ...base,
      ref: 'm:f_dns',
      id: 'f_dns',
      kind: 'machine',
      remote_port: 53,
      protocol: 'udp',
      bind: '127.0.0.1',
      port: 5353,
      idle_timeout_sec: 60,
      flows: 2,
      bytes_in: 120_000,
      bytes_out: 40_000,
      created_by: 'cli',
      owner_pid: 48211,
      mode: 'ephemeral',
      created_at: at(20),
    },
    {
      ...base,
      ref: 'r:acme:re_dns',
      id: 're_dns',
      kind: 'relay_port',
      remote_port: 53,
      protocol: 'udp',
      team_id: 't-acme',
      name: 'dns',
      port: 27004,
      url: 'udp://relay.example.org:27004',
      access: { who: 'public' },
      state: 'stopped',
      owner: DEMO,
      created_at: at(15),
    },
    {
      ...base,
      ref: 'm:f_vite',
      id: 'f_vite',
      kind: 'machine',
      remote_port: 3000,
      protocol: 'tcp',
      bind: '0.0.0.0',
      port: 3000,
      state: 'error',
      message: 'listen tcp 0.0.0.0:3000: address already in use',
      created_at: at(10),
    },
    {
      ...base,
      ref: `n:${wslRef}:be_jup`,
      id: 'be_jup',
      kind: 'den',
      node: gpuRef,
      den: train.id,
      den_name: train.name,
      remote_port: 8888,
      protocol: 'tcp',
      bind: '127.0.0.1',
      port: 8888,
      listen_node: wslRef,
      listen_den: browser.id,
      listen_den_name: browser.name,
      connections: 1,
      bytes_in: 3 * MB,
      bytes_out: 1 * MB,
      created_at: at(5),
    },
  ]
  entrances.reset(list)
}
