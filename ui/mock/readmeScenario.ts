import { addDen, makeNode, type MockNode } from './nodes.ts'
import { MockRelay } from './relay.ts'

/**
 * ?mock=readme: the data of the README screenshots (ui/scripts/screenshots.ts). This machine, and one
 * self-hosted relay with the team Acme, two Linux nodes and team secrets. Every node is prepared, online
 * and current. Fixed den ids keep the files the same on each run.
 */
export const README_RELAY_URL = 'https://relay.example.com'
export const README_USER = 'u-maya'
/** The desktop den of this machine: the den page screenshot. */
export const README_DESKTOP = 'c41f7a9e2b60'
export const README_TEAM = 't-acme-readme'
const LINUX = 'n-readme-linux'
const GPU = 'n-readme-gpu'

/** The relay, its team and its nodes. The nodes go into the shared node map with ids of their own. */
export function seedReadmeRelay(nodes: Map<string, MockNode>, password: string): MockRelay {
  const r = new MockRelay(
    { name: 'relay.example.com', url: README_RELAY_URL, plans: false, billing: false, emailLogin: false, signup: 'invite', ownerEmail: 'maya@example.com' },
    nodes,
  )
  const maya = r.addUser('maya@example.com', password, 'Maya', README_USER)
  const jon = r.addUser('jon@example.com', password, 'Jon', 'u-jon')
  const priya = r.addUser('priya@example.com', password, 'Priya', 'u-priya')
  const team = r.addTeam('Acme', maya, README_TEAM)
  r.addMember(team, jon, 'manager', 20)
  r.addMember(team, priya, 'member', 6)

  const linux = makeNode(
    { version: r.version, backend: 'docker', id: LINUX, name: 'linux-box', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.4' },
    true,
    false,
    ['runc', 'runsc'],
    { cpus: 16, memory_mb: 65_536, disk_free_mb: 1_200_000 },
  )
  const gpu = makeNode(
    { version: r.version, backend: 'docker', id: GPU, name: 'gpu-server', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.4' },
    true,
    false,
    ['runc', 'runsc'],
    { cpus: 32, memory_mb: 131_072, disk_free_mb: 3_400_000 },
  )
  for (const n of [linux, gpu]) {
    n.realDesktop = true
    nodes.set(n.info.id, n)
  }
  r.linkNode(team, LINUX, ['linux', 'gvisor'])
  r.linkNode(team, GPU, ['gpu'])

  const claim = (n: MockNode, id: string, req: Parameters<typeof addDen>[1], state: 'running' | 'stopped', creator: string, tags: string[], minutesAgo: number) =>
    r.claim(addDen(n, req, state, minutesAgo, undefined, id), team.id, creator, tags)
  claim(linux, '5e0b93d17a42', { kind: 'desktop', name: 'web-qa' }, 'running', README_USER, ['qa'], 95)
  claim(linux, '8a26f4c0e9b1', { kind: 'shell', name: 'api-dev', resources: { cpus: 4, memory_mb: 8192 } }, 'running', 'u-jon', ['dev'], 60 * 6)
  claim(linux, '2d7c18b5f03e', { kind: 'shell', name: 'ci-runner', resources: { cpus: 8, memory_mb: 16_384 } }, 'stopped', 'u-jon', ['ci'], 60 * 26)
  claim(gpu, 'f19e6a3c72d8', { kind: 'shell', name: 'train-llm', resources: { cpus: 16, memory_mb: 65_536 } }, 'running', 'u-priya', ['ml'], 60 * 3)
  claim(gpu, '7b4d0e25a9c6', { kind: 'desktop', name: 'notebook' }, 'stopped', 'u-priya', ['ml'], 60 * 50)

  const day = 60 * 24
  const sec = r.secrets
  sec.add(team.id, 'db-password', 'correct-horse-battery-staple', 'u-jon', { description: 'Postgres password of the app user.', tags: ['db'] }, 30 * day)
  sec.bump(team.id, 'db-password', 'tr0ub4dor-and-3', 'u-jon', 5 * day)
  sec.add(team.id, 'github-token', 'readme-mock-github-token', README_USER, { description: 'Pushes to the app repository.', tags: ['ci'] }, 12 * day)
  sec.add(team.id, 'openai-api-key', 'readme-mock-api-key', 'u-priya', {
    description: 'API key of the agents in the QA dens.',
    tags: ['agents'],
    expires_at: new Date(Date.now() + 21 * 864e5).toISOString(),
  }, 8 * day)
  sec.add(team.id, 'deploy-ssh-key', '-----BEGIN OPENSSH PRIVATE KEY-----\nreadme-mock\n-----END OPENSSH PRIVATE KEY-----\n', 'u-jon', { tags: ['ci'] }, 20 * day)
  sec.addTOTP(team.id, 'github-2fa', 'otpauth://totp/GitHub:qa%40example.com?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=GitHub', README_USER, {
    description: '2FA of the shared QA account.',
    tags: ['agents'],
  }, 3 * day)
  const train = [...gpu.dens.values()].find((b) => b.name === 'train-llm')
  if (train) {
    train.secrets = [{ secret: 'openai-api-key', env: 'OPENAI_API_KEY' }]
    train.secrets_by = 'u-priya'
  }
  return r
}

/** This machine: Docker Desktop with gVisor, a desktop den with a browser agent and a shell den. */
export function seedReadmeStudio(studio: MockNode) {
  studio.realDesktop = true
  studio.engines.seedGVisor(
    { setup: 'docker_desktop', name: 'Docker Desktop', config: '/Users/you/.docker/daemon.json', present: true, version: '20261019.0', latest: '20261019.0', running: 2 },
    ['runc', 'runsc'],
    2,
  )
  studio.images.seed('docker', ['desktop', 'shell'], 'ready')
  addDen(studio, { kind: 'desktop', name: 'agent-browser' }, 'running', 40, undefined, README_DESKTOP)
  addDen(studio, { kind: 'shell', name: 'dev-shell', resources: { cpus: 2, memory_mb: 4096 } }, 'running', 60 * 2, undefined, '93c5e1b8d4f0')
}
