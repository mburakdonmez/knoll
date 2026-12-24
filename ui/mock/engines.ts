import type {
  DenCounts,
  Capacity,
  Engine,
  EngineAction,
  EngineActionRequest,
  EngineGVisor,
  EngineResources,
  EngineStatus,
  HelpItem,
  ProgressStep,
  Requirement,
} from '../src/api/types.ts'

export class HttpError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** Extra fields of the error envelope: detail, kind, engine. */
    readonly extra?: Record<string, string | boolean>,
  ) {
    super(message)
  }
}

const MB = 1_000_000
/** All parallel downloads together, in bytes per second. */
const DOWNLOAD_SPEED = 28 * MB
const TICK_MS = 250
/** KNOLL_MOCK_ENGINE_FAIL=<step id> makes the builtin engine fail at that step (for example "boot"). */
const FAIL_AT = process.env.KNOLL_MOCK_ENGINE_FAIL ?? ''

interface StepSpec {
  id: string
  label: string
  /** Relative share. The progress scales all steps of one action to 100. */
  weight: number
  /** The engine status while this step runs. */
  status: EngineStatus
  /** Download size. Downloads run in parallel before the other steps. */
  bytes?: number
  ms?: number
}

const MAC_INSTALL: StepSpec[] = [
  { id: 'lima', label: 'Lima', weight: 4, status: 'installing', bytes: 38 * MB },
  { id: 'image', label: 'Debian image', weight: 30, status: 'installing', bytes: 322 * MB },
  { id: 'docker', label: 'Docker', weight: 8, status: 'installing', bytes: 74 * MB },
  { id: 'gvisor', label: 'gVisor', weight: 6, status: 'installing', bytes: 64 * MB },
  { id: 'unpack', label: 'Unpack', weight: 8, status: 'installing', ms: 1500 },
  { id: 'create', label: 'Create the VM', weight: 10, status: 'installing', ms: 1500 },
  { id: 'boot', label: 'Boot the VM', weight: 14, status: 'installing', ms: 2500 },
  { id: 'copy', label: 'Copy the runtime', weight: 8, status: 'installing', ms: 1200 },
  { id: 'setup', label: 'Set up Docker and gVisor', weight: 10, status: 'installing', ms: 1800 },
  { id: 'ready', label: 'Check the runtime', weight: 2, status: 'installing', ms: 500 },
]
const LINUX_INSTALL: StepSpec[] = [
  { id: 'containerd', label: 'containerd', weight: 25, status: 'installing', bytes: 41 * MB },
  { id: 'gvisor', label: 'gVisor', weight: 35, status: 'installing', bytes: 64 * MB },
  { id: 'unpack', label: 'Unpack', weight: 15, status: 'installing', ms: 1000 },
  { id: 'service', label: 'Set up the system service', weight: 20, status: 'installing', ms: 1500 },
  { id: 'ready', label: 'Check the runtime', weight: 5, status: 'installing', ms: 500 },
]
const MAC_START: StepSpec[] = [
  { id: 'start', label: 'Start the VM', weight: 70, status: 'starting', ms: 2500 },
  { id: 'start-check', label: 'Check the runtime', weight: 30, status: 'starting', ms: 700 },
]
const LINUX_START: StepSpec[] = [
  { id: 'start', label: 'Start the system service', weight: 80, status: 'starting', ms: 1200 },
  { id: 'start-check', label: 'Check the runtime', weight: 20, status: 'starting', ms: 500 },
]
const STOP: StepSpec[] = [{ id: 'stop', label: 'Stop the runtime', weight: 100, status: 'stopping', ms: 900 }]
const CLEANUP: StepSpec[] = [{ id: 'cleanup', label: 'Clean up', weight: 100, status: 'stopping', ms: 800 }]

const DOCKER_NOT_FOUND =
  'No Docker engine found (DOCKER_HOST, docker context, /var/run/docker.sock, ~/.docker/run/docker.sock, ~/.orbstack/run/docker.sock, ~/.colima/default/docker.sock, ~/.rd/docker.sock).'

function dockerHelp(os: string, builtinSupported: boolean): HelpItem[] {
  const links: HelpItem[] =
    os === 'darwin'
      ? [
          { kind: 'link', label: 'Docker Desktop', url: 'https://www.docker.com/products/docker-desktop/' },
          { kind: 'link', label: 'OrbStack', url: 'https://orbstack.dev/' },
          { kind: 'link', label: 'Colima', url: 'https://github.com/abiosoft/colima' },
          { kind: 'link', label: 'Rancher Desktop', url: 'https://rancherdesktop.io/' },
        ]
      : os === 'windows'
        ? [
            { kind: 'link', label: 'Docker Desktop', url: 'https://www.docker.com/products/docker-desktop/' },
            { kind: 'link', label: 'Rancher Desktop', url: 'https://rancherdesktop.io/' },
          ]
        : [
            { kind: 'link', label: 'Docker Engine', url: 'https://docs.docker.com/engine/install/' },
            { kind: 'command', label: 'Start Docker and start it at boot', command: 'sudo systemctl enable --now docker' },
          ]
  return builtinSupported ? [{ kind: 'action', label: 'Use Built-in', engine: 'builtin', action: 'set_default' }, ...links] : links
}

function requirementsOf(os: string, arch: string): Requirement[] {
  if (os === 'darwin') {
    return [
      { kind: 'os', label: 'macOS 13+', met: true },
      { kind: 'arch', label: 'Apple silicon', met: arch === 'arm64' },
      { kind: 'other', label: 'Virtualization', met: true },
      { kind: 'cpu', label: '4 CPUs', met: true },
      { kind: 'memory', label: '4 GB memory', met: true },
      { kind: 'disk', label: '3 GB free', met: true },
    ]
  }
  if (os === 'linux') {
    return [
      { kind: 'os', label: 'systemd', met: true },
      { kind: 'arch', label: arch === 'arm64' ? 'arm64' : 'x86_64', met: true },
      { kind: 'other', label: 'nftables', met: arch !== 'arm64' },
      { kind: 'other', label: 'Root once', met: null },
      { kind: 'disk', label: '600 MB free', met: true },
    ]
  }
  return [{ kind: 'os', label: 'macOS or Linux', met: false }]
}

interface RunStep extends ProgressStep {
  spec: StepSpec
  elapsed: number
}

/** The two engine options of one mock node, with timed install/start/stop and cancel. Both can run at once. */
export class MockEngines {
  private readonly docker: Engine
  private readonly builtin: Engine
  private readonly os: string
  /** The engine of new dens when the request names none. */
  defaultId: '' | 'docker' | 'builtin' = ''
  /** Called when the builtin engine is removed, so the node drops its dens. */
  onRemove: ((id: string) => void) | null = null
  /** Dens on an engine, for the engine rows. */
  counts: (id: string) => DenCounts = () => ({ running: 0, total: 0 })
  /** Dens of this node whose container is in another engine (Den.engine_other). */
  elsewhere: (id: string) => number = () => 0
  /** The endpoint of the engine that has those dens: a connect to it gives them back (onHome). */
  homeEndpoint = ''
  onHome: (() => void) | null = null
  /** The queued or running runtime job of an engine, for Engine.job_id. */
  jobOf: (id: string) => string | undefined = () => undefined
  private timer: Timer | undefined
  /** The VM exists: a cancel or a failure falls back to "stopped", not "not_installed". */
  private installed = false
  /** Downloaded bytes for each download step, kept after a cancel so the next install resumes. */
  private readonly cache = new Map<string, number>()
  /** The gVisor of the Docker engine that Knoll can add (absent: Knoll does not know this Docker). */
  gvisor: EngineGVisor | undefined
  /** The default isolation of each engine (set_isolation); absent: runsc when the engine has it. */
  private readonly isolation = new Map<string, string>()
  /** Running containers of the Docker engine, for the restart confirm. */
  dockerContainers = 0

  constructor(os: string, dockerRuntimes: string[] | null, arch: string, host: Capacity) {
    this.os = os
    const builtinSupported = os === 'darwin' || os === 'linux'
    this.docker = {
      id: 'docker',
      name: 'Docker',
      description: 'Docker Desktop, OrbStack, Colima or Docker Engine.',
      status: dockerRuntimes ? 'running' : 'not_found',
      detail: dockerRuntimes ? undefined : DOCKER_NOT_FOUND,
      help: dockerRuntimes ? undefined : dockerHelp(os, builtinSupported),
      default: false,
      isolations: dockerRuntimes ?? [],
      dens: { running: 0, total: 0 },
      endpoint: dockerRuntimes ? 'unix:///var/run/docker.sock' : undefined,
      actions: [],
    }
    this.builtin = {
      id: 'builtin',
      name: 'Built-in (gVisor)',
      description: 'Docker Engine with gVisor, run by Knoll.',
      status: builtinSupported ? 'not_installed' : 'unsupported',
      detail: builtinSupported ? undefined : 'The built-in runtime needs macOS or Linux.',
      default: false,
      isolations: [],
      dens: { running: 0, total: 0 },
      actions: [],
      requirements: requirementsOf(os, arch),
      resources: os === 'darwin' ? { cpus: 4, memory_mb: 4096, disk_gb: 40 } : undefined,
      host: { ...host },
    }
    if (dockerRuntimes) this.defaultId = 'docker'
  }

  private engine(id: string): Engine {
    if (id === 'docker') return this.docker
    if (id === 'builtin') return this.builtin
    throw new HttpError(404, 'not_found', `no runtime ${id}`)
  }

  private actionsFor(e: Engine): EngineAction[] {
    const isDefault = this.defaultId === e.id
    const list = (a: EngineAction[]) => (isDefault ? a.filter((x) => x !== 'set_default') : a)
    if (e.id === 'docker') return e.status === 'running' ? [...list(['set_default', 'refresh']), ...this.isolationActions(e), ...this.gvisorActions()] : ['refresh']
    switch (e.status) {
      case 'not_installed':
        return list(['set_default', 'install'])
      case 'stopped':
        return list(['set_default', 'start', 'remove'])
      case 'running':
        return [...list(['set_default', 'stop', 'remove']), ...this.isolationActions(e)]
      case 'installing':
      case 'starting':
        return ['cancel', 'remove']
      case 'error':
        return list(this.installed ? ['set_default', 'start', 'remove', 'refresh'] : ['set_default', 'install', 'remove', 'refresh'])
      default:
        return []
    }
  }

  private isolationActions(e: Engine): EngineAction[] {
    return (e.isolations?.length ?? 0) > 1 ? ['set_isolation'] : []
  }

  private gvisorActions(): EngineAction[] {
    const g = this.gvisor
    if (!g || g.problem || (g.present && !g.version)) return []
    if (!g.present) return ['add_gvisor']
    return g.version !== g.latest ? ['update_gvisor', 'remove_gvisor'] : ['remove_gvisor']
  }

  /** The isolation of a create that names none on engine id. */
  defaultIsolation(id: string): string | undefined {
    const iso = this.isolations(id)
    if (iso.length === 0) return undefined
    return this.isolation.get(id) ?? (iso.includes('runsc') ? 'runsc' : 'runc')
  }

  private view(e: Engine): Engine {
    // Like the server: an action item shows only while its engine allows that action.
    const help = e.help?.filter((h) => h.kind !== 'action' || this.actionsFor(this.engine(h.engine)).includes(h.action))
    // Recommended only while no engine is the default, and never on a running one.
    const recommended = this.defaultId === '' && e.id === 'builtin' && e.status !== 'running' && e.status !== 'unsupported'
    const job = this.jobOf(e.id)
    const busy = e.status === 'installing' || e.status === 'starting' || e.status === 'stopping'
    return structuredClone({
      ...e,
      help,
      default: this.defaultId === e.id,
      recommended: recommended || undefined,
      dens: this.counts(e.id),
      other_engines: this.elsewhere(e.id) ? [{ dens: this.elsewhere(e.id), endpoint: this.homeEndpoint || undefined }] : undefined,
      job_id: job,
      default_isolation: this.defaultIsolation(e.id),
      gvisor: e.id === 'docker' && this.gvisor && e.status === 'running' ? { ...this.gvisor, running: this.dockerContainers } : undefined,
      // A queued runtime job: only cancel.
      actions: job && !busy ? ['cancel'] : this.actionsFor(e),
    })
  }

  list(): Engine[] {
    const all = [this.view(this.docker), this.view(this.builtin)]
    // The default first, like the server.
    return all.sort((a, b) => Number(b.default) - Number(a.default))
  }

  /** The engine answers: dens can run on it. */
  ready(id: string): boolean {
    return (id === 'docker' || id === 'builtin') && this.engine(id).status === 'running'
  }

  isolations(id: string): string[] {
    return this.ready(id) ? (this.engine(id).isolations ?? []) : []
  }

  /** VM size of the builtin engine (macOS), or undefined where the engine shares the host. */
  resources(id: string): EngineResources | undefined {
    return this.engine(id).resources
  }

  /** The engine row, for a prepare and a runtime job. */
  get(id: string): Engine {
    return this.engine(id)
  }

  /** install, start, and set_default of an engine that must install or start first: they run as a runtime job. */
  needsJob(id: string, action: EngineAction): boolean {
    if (action === 'install' || action === 'start') return true
    return action === 'set_default' && id === 'builtin' && this.builtin.status !== 'running'
  }

  /** Checks an action before its runtime job is queued; the job runs act() when it starts. */
  validate(id: string, req: EngineActionRequest) {
    const e = this.engine(id)
    if (!this.actionsFor(e).includes(req.action)) {
      throw new HttpError(409, 'conflict', `${req.action} is not possible while ${e.name} is ${e.status.replace('_', ' ')}`)
    }
    if (e.id === 'builtin') this.checkResources(e, req)
  }

  /** Seed data: the gVisor state of the Docker engine (screenshots). */
  seedGVisor(gvisor: EngineGVisor | undefined, isolations: string[], containers: number) {
    this.gvisor = gvisor
    this.docker.isolations = isolations
    this.dockerContainers = containers
  }

  /** Seed data: the built-in runtime is installed and runs. */
  seedRunning() {
    this.installed = true
    Object.assign(this.builtin, {
      status: 'running',
      isolations: ['runsc', 'runc'],
      endpoint: 'unix:///Users/you/.knoll/engine/docker.sock',
      progress: undefined,
      detail: undefined,
    })
  }

  private checkResources(e: Engine, req: EngineActionRequest) {
    const r = req.resources
    if (!r) return
    if (!e.resources) throw new HttpError(400, 'bad_request', 'this runtime shares the host and takes no resources')
    const h = e.host!
    if (r.cpus !== undefined && (r.cpus < 1 || r.cpus > h.cpus)) throw new HttpError(400, 'bad_request', `cpus must be 1 to ${h.cpus}`)
    if (r.memory_mb !== undefined && (r.memory_mb < 1024 || r.memory_mb > h.memory_mb)) {
      throw new HttpError(400, 'bad_request', `memory must be 1024 to ${h.memory_mb} MB`)
    }
    if (r.disk_gb !== undefined) {
      if (r.disk_gb < 10) throw new HttpError(400, 'bad_request', 'disk must be 10 GB or more')
      const grow = r.disk_gb - (e.resources.disk_gb ?? 0)
      if (grow * 1024 > h.disk_free_mb) throw new HttpError(400, 'bad_request', 'the disk does not fit in the free disk space')
    }
    e.resources = { ...e.resources, ...r }
  }

  act(id: string, req: EngineActionRequest): Engine {
    const e = this.engine(id)
    // Like the server: cancel on an engine that is not busy changes nothing.
    if (req.action === 'cancel' && e.status !== 'installing' && e.status !== 'starting') return this.view(e)
    // A custom endpoint works also while Docker is not found.
    const endpointUse = e.id === 'docker' && (req.action === 'refresh' || req.action === 'set_default') && !!req.endpoint
    if (!endpointUse && !this.actionsFor(e).includes(req.action)) {
      throw new HttpError(409, 'conflict', `${req.action} is not possible while ${e.name} is ${e.status.replace('_', ' ')}`)
    }
    if (e.id === 'builtin' && req.action !== 'cancel') this.checkResources(e, req)
    switch (req.action) {
      case 'refresh':
        if (endpointUse) this.connect(req.endpoint!)
        break
      case 'set_default':
        if (e.id === 'docker') {
          if (req.endpoint) this.connect(req.endpoint)
          this.defaultId = 'docker'
          break
        }
        this.defaultId = 'builtin'
        if (e.status === 'not_installed' || (e.status === 'error' && !this.installed)) this.run(this.installSteps().concat(this.startSteps()), 'running')
        else if (e.status === 'stopped' || e.status === 'error') this.run(this.startSteps(), 'running')
        break
      case 'install':
        this.run(this.installSteps(), 'stopped')
        break
      case 'start':
        this.run(this.startSteps(), 'running')
        break
      case 'stop':
        this.run(STOP, 'stopped')
        break
      case 'cancel':
        this.cancel()
        break
      case 'set_isolation':
        if (!req.isolation || (req.isolation !== 'auto' && !(e.isolations ?? []).includes(req.isolation))) {
          throw new HttpError(409, 'conflict', `the ${e.name} runtime has no ${req.isolation}`)
        }
        if (req.isolation === 'auto') this.isolation.delete(e.id)
        else this.isolation.set(e.id, req.isolation)
        break
      case 'add_gvisor':
      case 'update_gvisor':
        Object.assign(this.gvisor!, { present: true, version: this.gvisor!.latest })
        e.isolations = ['runc', 'runsc']
        break
      case 'remove_gvisor':
        Object.assign(this.gvisor!, { present: false, version: undefined })
        e.isolations = ['runc']
        if (this.isolation.get('docker') === 'runsc') this.isolation.delete('docker')
        break
      case 'remove':
        clearInterval(this.timer)
        this.timer = undefined
        this.installed = false
        this.cache.clear()
        Object.assign(e, { status: 'not_installed', isolations: [], progress: undefined, detail: undefined, endpoint: undefined })
        if (this.defaultId === 'builtin') this.defaultId = ''
        this.onRemove?.('builtin')
        break
    }
    return this.view(e)
  }

  private connect(endpoint: string) {
    if (!/^(unix|tcp|npipe):\/\//.test(endpoint)) {
      throw new HttpError(400, 'bad_request', 'the endpoint must start with unix://, tcp:// or npipe://')
    }
    // Mock rule: tcp:// endpoints and sockets named docker.sock answer.
    if (!endpoint.startsWith('tcp://') && !endpoint.endsWith('docker.sock')) {
      throw new HttpError(409, 'conflict', `no Docker engine answers at ${endpoint}`)
    }
    Object.assign(this.docker, { status: 'running', detail: undefined, help: undefined, isolations: ['runc'], endpoint })
    if (endpoint === this.homeEndpoint) this.onHome?.()
  }

  private installSteps(): StepSpec[] {
    return this.os === 'darwin' ? MAC_INSTALL : LINUX_INSTALL
  }

  private startSteps(): StepSpec[] {
    return this.os === 'darwin' ? MAC_START : LINUX_START
  }

  private cancel() {
    const e = this.builtin
    clearInterval(this.timer)
    this.timer = undefined
    for (const s of e.progress?.steps ?? []) if (s.bytes_total) this.cache.set(s.id, s.bytes_done ?? 0)
    this.run(CLEANUP, this.installed ? 'stopped' : 'not_installed')
  }

  /** Runs the steps on a timer: downloads in parallel first, then the other steps one by one. */
  private run(specs: StepSpec[], final: EngineStatus) {
    clearInterval(this.timer)
    const e = this.builtin
    const total = specs.reduce((s, x) => s + x.weight, 0)
    const steps: RunStep[] = specs.map((spec) => {
      const done = spec.bytes ? Math.min(spec.bytes, this.cache.get(spec.id) ?? 0) : 0
      return {
        spec,
        elapsed: 0,
        id: spec.id,
        label: spec.label,
        weight: Math.round((spec.weight / total) * 1000) / 10,
        state: spec.bytes && done >= spec.bytes ? 'done' : 'pending',
        bytes_total: spec.bytes,
        bytes_done: spec.bytes ? done : undefined,
      }
    })
    let speed = 0

    const publish = () => {
      const downloads = steps.filter((s) => s.bytes_total)
      const bytesTotal = downloads.reduce((a, s) => a + (s.bytes_total ?? 0), 0)
      const bytesDone = downloads.reduce((a, s) => a + (s.bytes_done ?? 0), 0)
      const downloadingNow = bytesTotal > 0 && bytesDone < bytesTotal
      const active = steps.filter((s) => s.state === 'active' || s.state === 'failed')
      const percent = steps.reduce((a, s) => {
        const f =
          s.state === 'done' ? 1 : s.state !== 'active' ? 0 : s.bytes_total ? (s.bytes_done ?? 0) / s.bytes_total : s.elapsed / (s.spec.ms ?? 1)
        return a + s.weight * f
      }, 0)
      e.status = (active[0] ?? steps.find((s) => s.state === 'pending') ?? steps[steps.length - 1]).spec.status
      e.progress = {
        step: active.map((s) => s.label).join(', '),
        percent: Math.min(99, percent),
        steps: steps.map((s) => ({
          id: s.id,
          label: s.label,
          state: s.state,
          weight: s.weight,
          bytes_done: s.bytes_done,
          bytes_total: s.bytes_total,
        })),
        bytes_done: bytesTotal ? bytesDone : undefined,
        bytes_total: bytesTotal || undefined,
        bytes_per_sec: downloadingNow ? speed : undefined,
        eta_sec: downloadingNow && speed > 0 ? Math.ceil((bytesTotal - bytesDone) / speed) : undefined,
      }
    }

    const tick = () => {
      const downloads = steps.filter((s) => s.bytes_total && s.state !== 'done')
      if (downloads.length > 0) {
        speed = DOWNLOAD_SPEED * (0.85 + Math.random() * 0.3)
        const share = (speed * TICK_MS) / 1000 / downloads.length
        for (const s of downloads) {
          s.state = 'active'
          s.bytes_done = Math.min(s.bytes_total!, Math.round((s.bytes_done ?? 0) + share))
          if (s.bytes_done >= s.bytes_total!) {
            s.state = 'done'
            this.cache.set(s.id, s.bytes_done)
          }
        }
        publish()
        return
      }
      const s = steps.find((x) => x.state !== 'done')
      if (!s) {
        clearInterval(this.timer)
        this.timer = undefined
        // After a cancel the cache stays, so the next install resumes the downloads.
        if (specs !== CLEANUP) this.cache.clear()
        e.status = final
        e.progress = undefined
        e.detail = undefined
        e.isolations = final === 'running' ? ['runsc', 'runc'] : []
        e.endpoint = final === 'running' ? 'unix:///Users/you/.knoll/engine/docker.sock' : undefined
        if (final === 'not_installed' && this.defaultId === 'builtin') this.defaultId = ''
        return
      }
      if (s.state === 'pending' && FAIL_AT && s.id === FAIL_AT && specs !== CLEANUP) {
        s.state = 'failed'
        clearInterval(this.timer)
        this.timer = undefined
        publish()
        e.status = 'error'
        e.detail = `${s.label}: the step did not end within 60 s (mock failure, KNOLL_MOCK_ENGINE_FAIL=${FAIL_AT})`
        e.progress!.bytes_per_sec = undefined
        e.progress!.eta_sec = undefined
        return
      }
      s.state = 'active'
      s.elapsed += TICK_MS
      if (s.elapsed >= (s.spec.ms ?? 0)) s.state = 'done'
      if (s.state === 'done' && s.spec.status === 'installing' && s.id === 'ready') this.installed = true
      publish()
    }

    publish()
    this.timer = setInterval(tick, TICK_MS)
  }
}
