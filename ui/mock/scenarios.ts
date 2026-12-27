import type { CreateDenRequest, DenKind, Settings, UpdateStatus } from '../src/api/types.ts'
import { seedClone } from './clones.ts'
import { imageMock } from './images.ts'
import type { JobSpec } from './jobs.ts'
import { inferFeatures } from '../src/lib/features.ts'
import { addDen, LINK_LABEL, makeNode, NODE_FEATURES, runtimeSpec, type MockNode } from './nodes.ts'
import { MOCK_LATEST, MOCK_VERSION, mockRun, type MockUpdates, type RunScenario } from './updates.ts'

// Screenshot scenarios: ?mock=<name> on a page load resets studio and the settings (names in SCENARIOS).
// The page also reads ?theme=light|dark, ?jobs=1|0 (jobs panel) and ?stage=0..3 (onboarding step).

export const LOCAL_NODE = 'n-studio'
/** The link in ?mock=lost-link that the user removed. */
export const REMOVED_LINK = '8a1d5c0e9b27'
const MB = 1_000_000
const KINDS: DenKind[] = ['desktop', 'shell']
/** A node older than the cask upgrade (upgrade_cask): it upgrades its cask only on that Mac. */
const OLD_CASK_VERSION = '0.2.23'

export const SCENARIOS: Record<string, string> = {
  'first-run': 'Not onboarded; no Docker, nothing set up.',
  onboarding: 'Not onboarded; Docker runs but is not the default: Runtime shows Recommended on Built-in.',
  'onboarding-images': 'Not onboarded; Docker is the default, no images: the Images step with the source choice.',
  'onboarding-no-release': 'Like onboarding-images, but the release has no images: only Build locally.',
  jobs: 'A build with steps and layer bytes, a download, a queued load, a failed and a done job; gpu-box downloads too.',
  update: 'Docker (default) has outdated images, Built-in runs with ready images; image updates: Ask.',
  'update-off': 'Like update, with image updates Off.',
  create: 'Docker is the default; the Desktop image is missing, Shell is ready.',
  'create-no-release': 'Like create, but the release has no images: only Build locally.',
  runtimes: 'Docker runs, no default runtime, Built-in not installed: Recommended on Built-in.',
  settings: 'Onboarded; Docker is the default with ready images.',
  'relay-host':
    'Like settings; this machine runs the relay relay.example.org, is in its team Acme without a link, and no profile is signed in there: the note in both forms of New den. After a sign-in as demo@knoll.dev in Profiles, the note names the runner.',
  'link-dens':
    'Like settings; the team Acme has 2 dens on this machine and Home lab has none: Remove on the Profiles page and in Settings → This machine → Shared with.',
  'link-dens-unknown': 'Like link-dens, but the runner is off: the number of dens is not known.',
  'lost-link':
    'Like settings; config.json lost a link with 2 dens, and the den of a removed link waits for the next start: the notice in Settings → This machine → Shared with.',
  'fleet-updates':
    'Settings → Updates → Relay and nodes: linux-box cannot check (no token) and the hub knows v0.3.1, raspberry never checked (unknown), the others are current.',
  'update-running': 'Homebrew: the updater installs v0.3.1 (step Download at 42%), with its app_update job.',
  'update-succeeded': 'Homebrew: the updater installed v0.3.1 some minutes ago. The card and a toast show the result.',
  'update-rolled-back': 'Homebrew: v0.3.1 did not start, the updater put v0.3.0 back. The result has the brew command.',
  ports:
    'Ports tab of agent-browser (linux-box, Acme): every entrance kind, a UDP port, a public route, a limited relay port, a port into this den; studio runs Knoll 0.2.20 (tabs off).',
  recordings:
    'Recordings of agent-browser (linux-box, Acme): one node recording runs, older ones are done, two are on this machine, and the node allows /srv/videos.',
  squeeze:
    'Dens table width check: this machine is Studio-MacBook-Pro with a 30-character den name, running dens with usage and forwarded ports.',
  relays:
    'Relays page: only the relay linux-box.lab.example.org:8443 (operator and member accounts). It cannot install v0.3.1 by itself; the node linux-box on the same machine upgrades it.',
  'relays-manual': 'Like relays, but linux-box runs an older Knoll that does not name its machine: its Upgrade stays off.',
  upgrade:
    'One upgrade dialog everywhere: the relay host and linux-box need a GitHub token (set it on that machine, then Try again), lab-server needs root access, gpu-box refuses (nobody logged in: Try again), build-box runs a Knoll that upgrades its cask only on that Mac (Upgrade off, reason in the tooltip).',
  'upgrade-row':
    'Relay Nodes tab and Nodes page: mac-mini runs the node and the relay in one process (Upgrade upgrades the relay), macbook is this machine (Upgrade is Update now), linux-box is a node.',
  'upgrade-all':
    'Settings → Updates → Upgrade all, slow: nodes three at a time (gpu-box fails), the relay with mac-mini, then this machine; raspberry runs in a container, home-nas is current, old-laptop is offline.',
  'upgrade-all-done': 'Like upgrade-all, with a run that ended a minute ago: the summary, gpu-box failed with Try again.',
  'gvisor-add': 'Runtimes: Docker is OrbStack without gVisor and 2 containers run: Add gVisor.',
  'gvisor-update': 'Runtimes: Knoll added an older gVisor to OrbStack: Update and Remove, and the Default isolation select.',
  'gvisor-external': 'Runtimes: Docker Engine on Linux has a runsc that the user set up: Knoll does not change it.',
  'gvisor-desktop': 'Runtimes: Docker Desktop without gVisor: Add gVisor.',
  'gvisor-unknown': 'Runtimes: a Docker engine that Knoll does not know: the hint line with the install guide link.',
  'den-error':
    'Dens in the state error on studio: dev and temp (temporary) did not become ready and their containers run, job exited, old has no container.',
  'other-engine':
    'Docker answers at the default socket, but dev and job (temporary) are in the engine at another endpoint: the notice on the Docker card, the state and the delete dialog of these dens. here runs.',
  readme:
    'README screenshots: the relay relay.example.com with the team Acme, the nodes linux-box and gpu-server and this machine, all current; desktop dens show a real desktop.',
  clone:
    'Den clone: notebook (gpu-box, Acme) is in the home step of a slow clone job; Clone… on agent-browser (linux-box) offers this node, gpu-box (no Desktop image on Docker) and studio (arm64: Copy is off).',
}

const RUN_SCENARIOS: Record<string, RunScenario | undefined> = {
  'update-running': 'running',
  'update-succeeded': 'succeeded',
  'update-rolled-back': 'rolled-back',
}
const UPDATE_RUN_ID = 'jupdate01'

/** studio: this machine (macOS), with or without Docker. */
export function makeStudio(docker: boolean): MockNode {
  return makeNode(
    { version: MOCK_VERSION, backend: 'docker', id: LOCAL_NODE, name: 'studio', os: 'darwin', arch: 'arm64', engine: docker ? 'Docker Desktop 4.40' : '' },
    true,
    true,
    docker ? ['runc'] : null,
  )
}

/** Resets the mock to a scenario. False for an unknown name. */
export function applyScenario(
  name: string,
  nodes: Map<string, MockNode>,
  updates: MockUpdates,
  patchSettings: (s: Partial<Settings>) => void,
): boolean {
  if (!(name in SCENARIOS)) return false
  for (const n of nodes.values()) n.jobs.clear()
  Object.assign(imageMock, { release: !name.endsWith('no-release'), speed: 24 * MB, buildPace: 0.1 })

  const studio = makeStudio(name !== 'first-run')
  nodes.set(LOCAL_NODE, studio)
  const settings: Partial<Settings> = {
    onboarded: !name.startsWith('onboarding') && name !== 'first-run',
    image_update_mode: name === 'update-off' ? 'off' : 'ask',
    image_source: 'release',
    runner_enabled: true,
    relay_host: name === 'relay-host',
  }
  patchSettings(settings)
  studio.settings = { image_update_mode: settings.image_update_mode!, image_source: 'release' }

  // The updater scenarios: Homebrew, a run of the updater and its app_update job with the same id and steps.
  const runKind = RUN_SCENARIOS[name]
  updates.reset(runKind && { kind: runKind, id: UPDATE_RUN_ID }, name === 'readme' ? 'idle' : undefined)
  if (runKind) {
    const run = mockRun(runKind, UPDATE_RUN_ID)
    const spec: JobSpec = {
      id: UPDATE_RUN_ID,
      kind: 'app_update',
      title: `Update Knoll to ${run.to}`,
      target: run.to,
      heavy: false,
      noRetry: true,
      tick: (report) => {
        report(structuredClone(run.progress))
        return false
      },
    }
    if (run.state === 'running') studio.jobs.enqueue(spec)
    else studio.jobs.seedFinished(spec, run.state === 'succeeded' ? 'done' : 'failed', 3, run.state === 'succeeded' ? undefined : run.result, run.progress)
  }

  switch (name) {
    case 'onboarding':
    case 'runtimes':
      studio.engines.defaultId = ''
      break
    case 'onboarding-images':
    case 'onboarding-no-release':
      studio.images.seed('docker', KINDS, 'missing')
      break
    case 'create':
    case 'create-no-release':
      studio.images.seed('docker', ['desktop'], 'missing')
      break
    case 'squeeze': {
      studio.info.name = 'Studio-MacBook-Pro'
      studio.engines.seedRunning()
      studio.images.seed('builtin', KINDS, 'ready')
      addDen(studio, { kind: 'desktop', name: 'agent-browser-with-a-long-name', engine: 'builtin', isolation: 'runsc' }, 'running', 30).ports = [5173, 8080]
      addDen(studio, { kind: 'shell', name: 'dev-shell', engine: 'builtin', resources: { cpus: 2, memory_mb: 4096 } }, 'running', 120)
      addDen(studio, { kind: 'shell', name: 'build-box', engine: 'builtin' }, 'stopped', 600)
      break
    }
    case 'den-error': {
      studio.images.seed('docker', KINDS, 'ready')
      const notReady = 'not ready after 3m0s: dial tcp 127.0.0.1:5900: connect: connection refused'
      const failed = (req: CreateDenRequest, container: 'running' | 'exited' | 'gone', error: string, temporary = false) => {
        const b = addDen(studio, req, 'error', 30, undefined, req.name)
        Object.assign(b, { error, delete_on_stop: temporary || undefined })
        studio.failed.set(b.id, container)
      }
      failed({ kind: 'desktop', name: 'dev' }, 'running', notReady)
      failed({ kind: 'desktop', name: 'temp' }, 'running', notReady, true)
      failed({ kind: 'shell', name: 'job' }, 'exited', 'container exited (code 1)')
      failed({ kind: 'shell', name: 'old' }, 'gone', 'the container was removed outside knoll')
      break
    }
    case 'other-engine': {
      studio.images.seed('docker', KINDS, 'ready')
      studio.engines.homeEndpoint = 'unix:///Users/you/.orbstack/run/docker.sock'
      const error =
        'The container of this den is not in the Docker engine that Knoll uses now. Its files stay in its own engine. ' +
        'To use the den, select that engine in Runtimes (custom endpoint). ' +
        'If that engine or the container was removed, or the engine was reset, remove the den from Knoll only (knoll den rm --forget).'
      for (const [name, kind] of [['dev', 'desktop'], ['job', 'shell']] as const) {
        const b = addDen(studio, { kind, name }, 'stopped', 30, undefined, name)
        Object.assign(b, { error, engine_other: true, delete_on_stop: name === 'job' || undefined })
      }
      addDen(studio, { kind: 'shell', name: 'here' }, 'running', 5, undefined, 'here')
      break
    }
    case 'gvisor-add':
      studio.engines.seedGVisor({ setup: 'orbstack', name: 'OrbStack', config: '/Users/you/.orbstack/config/docker.json', latest: '20261019.0', running: 2 }, ['runc'], 2)
      studio.images.seed('docker', KINDS, 'ready')
      break
    case 'gvisor-update':
      studio.engines.seedGVisor({ setup: 'orbstack', name: 'OrbStack', config: '/Users/you/.orbstack/config/docker.json', latest: '20261019.0', running: 2, present: true, version: '20250601.0' }, ['runc', 'runsc'], 2)
      studio.images.seed('docker', KINDS, 'ready')
      break
    case 'gvisor-external':
      studio.engines.seedGVisor(
        { setup: 'linux', name: 'Docker Engine', config: '/etc/docker/daemon.json', latest: '20261019.0', running: 0, present: true },
        ['runc', 'runsc'],
        0,
      )
      studio.images.seed('docker', KINDS, 'ready')
      break
    case 'gvisor-desktop':
      studio.engines.seedGVisor(
        { setup: 'docker_desktop', name: 'Docker Desktop', config: '/Users/you/.docker/daemon.json', latest: '20261019.0', running: 4 },
        ['runc'],
        4,
      )
      studio.images.seed('docker', KINDS, 'ready')
      break
    case 'gvisor-unknown':
      studio.engines.seedGVisor(undefined, ['runc'], 0)
      studio.images.seed('docker', KINDS, 'ready')
      break
    case 'update':
    case 'update-off':
      studio.engines.seedRunning()
      studio.images.seed('builtin', KINDS, 'ready')
      studio.images.seed('docker', KINDS, 'outdated')
      break
    case 'upgrade': {
      const status = (version: string, over: Partial<UpdateStatus>): UpdateStatus => ({
        current: version,
        latest: MOCK_LATEST,
        channel: 'stable',
        mode: 'ask',
        state: 'available',
        method: 'self',
        last_check_at: new Date().toISOString(),
        ...over,
      })
      const set = (id: string, version: string, update: UpdateStatus, features = NODE_FEATURES) => {
        const n = nodes.get(id)
        if (n) Object.assign(n.info, { version, update, api_features: features })
      }
      const noToken = { state: 'error', latest: undefined, auth_required: true, error: 'the release source needs a GitHub token (HTTP 404): GitHub limits requests without a token, or the source is private' } as const
      set('n-wsl', MOCK_VERSION, status(MOCK_VERSION, noToken))
      set('n-lab', MOCK_VERSION, status(MOCK_VERSION, { method: 'deb', method_label: 'Debian package', root_setup: true, root_helper: { state: 'missing', setup: 'prompt' } }))
      const mini = nodes.get('n-nas')
      if (mini) mini.info.name = 'build-box'
      set('n-nas', OLD_CASK_VERSION, status(OLD_CASK_VERSION, { method: 'homebrew', method_label: 'Homebrew', command: 'brew upgrade --cask mburakdonmez/knoll/knoll', detail: 'Installed with Homebrew' }), inferFeatures(OLD_CASK_VERSION, null))
      // A Mac whose user is not logged in to its desktop: the refusal has no remedy, only Try again.
      set('n-gpu', MOCK_VERSION, status(MOCK_VERSION, {
        method: 'homebrew',
        method_label: 'Homebrew',
        command: 'brew upgrade --cask mburakdonmez/knoll/knoll',
        detail: 'Nobody is logged in to the desktop of that Mac',
      }))
      set('n-pi', MOCK_LATEST, status(MOCK_LATEST, {}))
      break
    }
    case 'upgrade-row':
    case 'upgrade-all':
    case 'upgrade-all-done': {
      const status = (version: string, over: Partial<UpdateStatus> = {}): UpdateStatus => ({
        current: version,
        latest: MOCK_LATEST,
        channel: 'stable',
        mode: 'ask',
        state: version === MOCK_LATEST ? 'idle' : 'available',
        method: 'self',
        last_check_at: new Date().toISOString(),
        ...over,
      })
      const set = (id: string, version: string, over: Partial<UpdateStatus> = {}) => {
        const n = nodes.get(id)
        if (n) Object.assign(n.info, { version, update: status(version, over), api_features: NODE_FEATURES })
      }
      studio.engines.seedRunning()
      studio.images.seed('docker', KINDS, 'ready')
      studio.info.name = 'macbook'
      patchSettings({ node_name: 'macbook' })
      Object.assign(studio.info, { version: MOCK_VERSION, update: status(MOCK_VERSION) })
      set('n-wsl', MOCK_VERSION, { method: 'system', method_label: 'System' })
      if (name !== 'upgrade-row') {
        set('n-gpu', MOCK_VERSION)
        set('n-lab', MOCK_VERSION, { method: 'deb', method_label: 'Debian package' })
        set('n-nas', MOCK_LATEST)
        set('n-pi', MOCK_VERSION, { method: 'image', method_label: 'Container' })
      }
      break
    }
    case 'fleet-updates': {
      const status = (version: string, over: Partial<UpdateStatus>): UpdateStatus => ({
        current: version,
        channel: 'stable',
        mode: 'ask',
        state: 'idle',
        method: 'self',
        last_check_at: new Date().toISOString(),
        ...over,
      })
      const set = (id: string, version: string, update: UpdateStatus) => {
        const n = nodes.get(id)
        if (n) Object.assign(n.info, { version, update, api_features: NODE_FEATURES })
      }
      set('n-wsl', MOCK_VERSION, status(MOCK_VERSION, {
        state: 'error',
        auth_required: true,
        error: 'the release source needs a GitHub token (HTTP 404): GitHub limits requests without a token, or the source is private',
      }))
      set('n-gpu', MOCK_LATEST, status(MOCK_LATEST, { latest: MOCK_LATEST }))
      set('n-lab', MOCK_LATEST, status(MOCK_LATEST, { latest: MOCK_LATEST }))
      set('n-nas', MOCK_LATEST, status(MOCK_LATEST, { latest: MOCK_LATEST }))
      set('n-pi', MOCK_LATEST, status(MOCK_LATEST, { mode: 'off', last_check_at: undefined }))
      break
    }
    case 'link-dens':
    case 'link-dens-unknown':
      studio.images.seed('docker', KINDS, 'ready')
      addDen(studio, { kind: 'desktop', name: 'agent-browser' }, 'running', 30, { [LINK_LABEL]: 'l-t-acme' })
      addDen(studio, { kind: 'shell', name: 'build-box' }, 'stopped', 600, { [LINK_LABEL]: 'l-t-acme' })
      addDen(studio, { kind: 'shell', name: 'my-shell' }, 'running', 120)
      patchSettings({ runner_enabled: name === 'link-dens' })
      break
    case 'lost-link':
      studio.images.seed('docker', KINDS, 'ready')
      addDen(studio, { kind: 'desktop', name: 'agent-browser' }, 'running', 30, { [LINK_LABEL]: '3f9c2a1b7d4e' })
      addDen(studio, { kind: 'shell', name: 'build-box' }, 'stopped', 600, { [LINK_LABEL]: '3f9c2a1b7d4e' })
      addDen(studio, { kind: 'shell', name: 'old-shell' }, 'stopped', 900, { [LINK_LABEL]: REMOVED_LINK })
      break
    case 'clone':
      seedClone(nodes)
      break
    case 'jobs': {
      // Slow enough to stay on screen: the base layer pulls for about 30 s, the build takes 4 min.
      Object.assign(imageMock, { speed: 1.5 * MB, buildPace: 1 })
      studio.images.seed('docker', KINDS, 'missing')
      studio.jobs.seedFinished(
        { kind: 'app_update', title: `Download Knoll ${MOCK_LATEST}`, target: MOCK_LATEST, heavy: false, tick: () => true },
        'done',
        40,
      )
      studio.jobs.seedFinished(
        runtimeSpec(studio, 'builtin', { action: 'install' }),
        'failed',
        12,
        'Boot the VM: the step did not end within 60 s.',
      )
      studio.images.prepare('docker', 'desktop', 'build')
      studio.images.prepare('docker', 'shell', 'release', [], { bytes: 96 * MB })
      const gpu = nodes.get('n-gpu')
      if (gpu) {
        gpu.images.seed('docker', KINDS, 'outdated')
        gpu.images.prepare('docker', 'desktop', 'release', [], { bytes: 310 * MB })
      }
      break
    }
  }
  return true
}
