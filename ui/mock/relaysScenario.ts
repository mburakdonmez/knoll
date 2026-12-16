import type { UpdateStatus } from '../src/api/types.ts'
import { makeNode, NODE_FEATURES, type MockNode } from './nodes.ts'
import { MockRelay } from './relay.ts'
import { MOCK_LATEST, MOCK_VERSION } from './updates.ts'
import { LOCAL_NODE } from './scenarios.ts'

/** The relay of ?mock=relays: a long host name, and the node linux-box on the same machine. */
export const WSL_RELAY_URL = 'https://linux-box.lab.example.org:8443'
export const WSL_OPERATOR = 'u-wsl-ops'
export const WSL_MEMBER = 'u-wsl-alice'
const MACHINE = 'b7c1e04f9a2d4e6c8f13a5d7e9b2c4f6'
const UNIT = 'knoll-relay.service'
/** The node of the relay process in the upgrade scenarios. */
const MINI = 'n-mini'

/** The relay that runs as knoll-relay.service on linux-box, with an operator and a member. */
export function seedWslRelay(nodes: Map<string, MockNode>, password: string): MockRelay {
  const r = new MockRelay(
    {
      name: 'linux-box.lab.example.org',
      url: WSL_RELAY_URL,
      plans: false,
      billing: false,
      emailLogin: false,
      signup: 'invite',
      ownerEmail: 'ops@example.org',
    },
    nodes,
  )
  const ops = r.addUser('ops@example.org', password, 'Ops', WSL_OPERATOR)
  const alice = r.addUser('alice@example.com', password, 'Alice', WSL_MEMBER)
  const team = r.addTeam("Ops's team", ops, 't-wsl')
  r.addMember(team, alice, 'member')
  r.linkNode(team, 'n-wsl', [])
  r.linkNode(team, LOCAL_NODE, [])
  return r
}

/**
 * ?mock=relays: the relay cannot install updates (sudo needs a password), and linux-box on the same
 * machine restarts its service: Upgrade goes through the node. ?mock=relays-manual: linux-box runs an
 * older Knoll that does not name its machine, so the relay Upgrade refuses in its dialog. True: only the
 * profiles of that relay.
 */
export function applyRelaysScenario(name: string, relay: MockRelay, nodes: Map<string, MockNode>): boolean {
  relay.version = MOCK_VERSION
  relay.update = null
  relay.upgrade = undefined
  nodes.delete(MINI)
  for (const t of relay.teams.values()) t.nodes.delete(MINI)
  if (name === 'upgrade-row' || name.startsWith('upgrade-all')) {
    // mac-mini runs `knoll serve --relay-host`: its node and the relay are one process, so its node
    // upgrade is the relay upgrade.
    const update: UpdateStatus = {
      current: MOCK_VERSION,
      latest: MOCK_LATEST,
      channel: 'stable',
      mode: 'ask',
      state: 'available',
      method: 'self',
      method_label: 'Self',
      relay_host: true,
    }
    relay.version = MOCK_VERSION
    relay.update = { ...update, node: MINI }
    const mini = makeNode(
      { version: MOCK_VERSION, backend: 'docker', id: MINI, name: 'mac-mini', os: 'darwin', arch: 'arm64', engine: 'OrbStack 1.11' },
      true,
      false,
      ['runc', 'runsc'],
    )
    Object.assign(mini.info, { update, api_features: NODE_FEATURES })
    nodes.set(MINI, mini)
    const team = relay.teams.get('t-wsl')
    if (team) relay.linkNode(team, MINI, [])
    return name === 'upgrade-row'
  }
  if (name === 'upgrade') {
    // ?mock=upgrade: the relay host installs by itself, but cannot read the private releases: no GitHub token.
    relay.version = MOCK_VERSION
    relay.update = {
      current: MOCK_VERSION,
      channel: 'stable',
      mode: 'ask',
      state: 'error',
      method: 'self',
      method_label: 'Self',
      auth_required: true,
      error: 'the release source needs a GitHub token (HTTP 404): GitHub limits requests without a token, or the source is private',
      relay_host: true,
    }
    return false
  }
  if (name !== 'relays' && name !== 'relays-manual') return false
  const base = { current: MOCK_VERSION, latest: MOCK_LATEST, channel: 'stable', mode: 'ask', state: 'available' } as const
  relay.version = MOCK_VERSION
  relay.update = {
    ...base,
    method: 'none',
    method_label: 'Manual',
    detail: 'Knoll cannot write to /usr/local/bin, and sudo needs a password here: run knoll update on this machine',
    command: 'knoll update',
    relay_host: true,
    machine: MACHINE,
    unit: UNIT,
  }
  const update: UpdateStatus = {
    ...base,
    method: 'system',
    method_label: 'System',
    detail: `Installed in /usr/local/bin: Knoll replaces it with sudo and restarts ${UNIT}`,
    restarts: [UNIT],
    restarts_relay: true,
    ...(name === 'relays' ? { machine: MACHINE } : {}),
  }
  Object.assign(nodes.get('n-wsl')!.info, { version: MOCK_VERSION, update })
  return true
}
