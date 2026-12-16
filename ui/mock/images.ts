import type {
  DenKind,
  ImageActionRequest,
  ImageSource,
  ImageState,
  ImageStatus,
  Job,
  PrepareRequest,
  Progress,
  ProgressStep,
} from '../src/api/types.ts'
import { HttpError, type MockEngines } from './engines.ts'
import type { MockJobs } from './jobs.ts'
import { MOCK_VERSION } from './updates.ts'

// Knoll images of the mock engines. A prepare queues jobs: download then load
// (release), or build (build). KNOLL_MOCK_NO_RELEASE=1 or the "no-release"
// scenario: the release has no images, so only "build" works.

const MB = 1_000_000
const VERSION = '7'
const OLD_VERSION = '6'
const KINDS: DenKind[] = ['desktop', 'shell']
const DOWNLOAD: Record<DenKind, number> = { desktop: 870 * MB, shell: 212 * MB }
const SIZE: Record<DenKind, number> = { desktop: 2_400 * MB, shell: 610 * MB }
const RELEASE_DETAIL = 'This development build has no release images.'
const LOAD_MS = 2500
const KIND_TITLE: Record<DenKind, string> = { desktop: 'Desktop', shell: 'Shell' }

/** Switches of the mock that a scenario changes at run time. */
export const imageMock = {
  release: process.env.KNOLL_MOCK_NO_RELEASE !== '1',
  /** Download speed in bytes per second. */
  speed: 24 * MB,
  /** Build time = the last build time × this factor. */
  buildPace: 0.1,
}

interface BuildStep {
  instr: string
  /** Share of the build time. */
  weight: number
  /** Base layer bytes the step downloads. */
  bytes?: number
}

const BUILD_STEPS: Record<DenKind, BuildStep[]> = {
  desktop: [
    { instr: 'FROM debian:bookworm-slim', weight: 6, bytes: 48 * MB },
    { instr: 'ENV DEBIAN_FRONTEND=noninteractive', weight: 1 },
    { instr: 'RUN apt-get update && apt-get install -y xfce4 xfce4-terminal tigervnc', weight: 52 },
    { instr: 'RUN apt-get install -y firefox-esr fonts-noto', weight: 24 },
    { instr: 'RUN useradd -m -s /bin/bash knoll', weight: 2 },
    { instr: 'COPY entrypoint.sh /usr/local/bin/', weight: 1 },
    { instr: 'COPY xstartup /home/knoll/.vnc/', weight: 1 },
    { instr: 'RUN chmod +x /usr/local/bin/entrypoint.sh', weight: 2 },
    { instr: 'RUN rm -rf /var/lib/apt/lists/*', weight: 7 },
    { instr: 'USER knoll', weight: 1 },
    { instr: 'EXPOSE 5900', weight: 1 },
    { instr: 'ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]', weight: 2 },
  ],
  shell: [
    { instr: 'FROM debian:bookworm-slim', weight: 15, bytes: 48 * MB },
    { instr: 'RUN apt-get update && apt-get install -y bash-completion git curl', weight: 60 },
    { instr: 'RUN useradd -m -s /bin/bash knoll', weight: 5 },
    { instr: 'COPY entrypoint.sh /usr/local/bin/', weight: 5 },
    { instr: 'USER knoll', weight: 5 },
    { instr: 'ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]', weight: 10 },
  ],
}

/** Seconds of the last build of each kind (ImageStatus.build_secs). */
const BUILD_SECS: Record<DenKind, number> = { desktop: 252, shell: 95 }

interface Row {
  engine: string
  kind: DenKind
  /** Without jobs: missing, ready, outdated or error. */
  base: ImageState
  source?: ImageSource
  error?: string
  oldVersions: string[]
  /** The last build ran here: build_secs is known. */
  built: boolean
}

/** The knoll images of every engine of one node, prepared by jobs. */
export class MockImages {
  private readonly rows = new Map<string, Row>()
  /** Downloaded bytes (the .part file), kept after a failure so the retry resumes. */
  private readonly partial = new Map<string, number>()

  constructor(
    private readonly engines: MockEngines,
    private readonly jobs: MockJobs,
    /** Names of the dens that use the kind on the engine (they block remove). */
    private readonly usedBy: (engine: string, kind: DenKind) => string[],
  ) {}

  /** Seed data: the images of an engine are ready, only an older version is there, or none. */
  seed(engine: string, kinds: DenKind[], state: 'ready' | 'outdated' | 'missing' = 'ready') {
    for (const k of kinds) {
      Object.assign(this.row(engine, k), {
        base: state,
        source: state === 'missing' ? undefined : 'release',
        oldVersions: state === 'outdated' ? [OLD_VERSION] : [],
      })
    }
  }

  private row(engine: string, kind: DenKind): Row {
    const key = `${engine}:${kind}`
    let r = this.rows.get(key)
    if (!r) {
      r = { engine, kind, base: 'missing', oldVersions: [], built: false }
      this.rows.set(key, r)
    }
    return r
  }

  private view(r: Row): ImageStatus {
    const active = this.jobs.active(r.engine, r.kind).filter((j) => j.kind !== 'runtime')
    const running = active.find((j) => j.state === 'running')
    const job = running ?? active[0]
    const status: ImageState = running
      ? running.kind === 'image_download'
        ? 'downloading'
        : running.kind === 'image_load'
          ? 'loading'
          : 'building'
      : job
        ? 'queued'
        : r.base
    const busy = !!job
    const used = this.usedBy(r.engine, r.kind)
    const actions: ImageStatus['actions'] = busy ? ['cancel'] : status === 'ready' ? [] : ['prepare']
    if (!busy && (status === 'ready' || status === 'outdated') && used.length === 0) actions.push('remove')
    if (!busy && (r.base === 'error' || this.jobs.ended(r.engine, r.kind).length > 0)) actions.push('dismiss')
    return structuredClone({
      engine: r.engine,
      kind: r.kind,
      ref: `knoll/${r.kind}:${VERSION}`,
      version: VERSION,
      status,
      size_bytes: status === 'ready' || status === 'outdated' ? SIZE[r.kind] : undefined,
      download_bytes: imageMock.release ? DOWNLOAD[r.kind] : undefined,
      source: r.source,
      progress: running?.progress,
      error: status === 'error' ? r.error : undefined,
      job_id: job?.id,
      build_secs: r.built || r.engine === 'docker' ? BUILD_SECS[r.kind] : undefined,
      available_sources: imageMock.release ? ['release', 'build'] : ['build'],
      release_detail: imageMock.release ? undefined : RELEASE_DETAIL,
      old_versions: r.oldVersions.length ? r.oldVersions : undefined,
      used_by: used.length ? used : undefined,
      actions,
    })
  }

  private check(engine: string) {
    if (!this.engines.ready(engine)) {
      throw new HttpError(409, 'conflict', `the ${engine} runtime does not answer`, { detail: 'engine_not_ready', engine })
    }
  }

  list(engine: string): ImageStatus[] {
    this.check(engine)
    return KINDS.map((k) => this.view(this.row(engine, k)))
  }

  status(engine: string, kind: DenKind): ImageState {
    return this.view(this.row(engine, kind)).status
  }

  act(engine: string, kind: DenKind, req: ImageActionRequest, source: ImageSource): ImageStatus {
    if (!KINDS.includes(kind)) throw new HttpError(404, 'not_found', `no knoll image ${kind}`)
    this.check(engine)
    const r = this.row(engine, kind)
    const allowed = this.view(r).actions ?? []
    if (!allowed.includes(req.action)) {
      throw new HttpError(409, 'conflict', `${req.action} is not possible while the ${kind} image is ${this.view(r).status}`)
    }
    if (req.action === 'prepare') this.prepare(engine, kind, req.source || source)
    if (req.action === 'cancel') for (const j of this.jobs.active(engine, kind)) this.jobs.cancel(j.id)
    if (req.action === 'remove' || req.action === 'dismiss') this.jobs.drop(this.jobs.ended(engine, kind).map((j) => j.id))
    if (req.action === 'remove') Object.assign(r, { base: 'missing', source: undefined, error: undefined, oldVersions: [] })
    if (req.action === 'dismiss' && r.base === 'error') Object.assign(r, { base: 'missing', error: undefined })
    return this.view(r)
  }

  /**
   * Queues the jobs of one image: download + load (release) or build (build), all after `after`.
   * `head` (seed data) starts the download or the build part way.
   */
  prepare(engine: string, kind: DenKind, source: ImageSource, after: string[] = [], head: { bytes?: number; buildMs?: number } = {}): Job[] {
    if (source === 'release' && !imageMock.release) {
      throw new HttpError(400, 'bad_request', `${RELEASE_DETAIL} Use source build to build the images on this node.`)
    }
    const r = this.row(engine, kind)
    const existing = this.jobs.active(engine, kind)
    if (existing.length) return existing
    Object.assign(r, { source, error: undefined })
    if (source === 'build') return [this.jobs.enqueue(this.buildSpec(r, after, head.buildMs))]
    if (head.bytes) this.partial.set(`${engine}:${kind}`, head.bytes)
    const dl = this.jobs.enqueue(this.downloadSpec(r, after))
    const load = this.jobs.enqueue(this.loadSpec(r, [dl.id]))
    return [dl, load]
  }

  private fail(r: Row, message: string) {
    Object.assign(r, { base: 'error', error: message })
  }

  private downloadSpec(r: Row, after: string[]) {
    const key = `${r.engine}:${r.kind}`
    const total = DOWNLOAD[r.kind]
    return {
      kind: 'image_download' as const,
      title: `Download ${KIND_TITLE[r.kind]} image`,
      engine: r.engine,
      target: r.kind,
      heavy: false,
      after,
      tick: (report: (p: Progress) => void) => {
        const speed = imageMock.speed * (0.85 + Math.random() * 0.3)
        const done = Math.min(total, Math.round((this.partial.get(key) ?? 0) + speed / 4))
        this.partial.set(key, done)
        report({
          step: `knoll-image-${r.kind}-${MOCK_VERSION}-linux-arm64.tar.zst`,
          percent: (done / total) * 100,
          bytes_done: done,
          bytes_total: total,
          bytes_per_sec: speed,
          eta_sec: Math.ceil((total - done) / speed),
        })
        return done >= total
      },
      // Cancel deletes the .part file: nothing stays.
      onCancel: () => this.partial.delete(key),
      onFail: () => this.fail(r, 'The download failed. Retry resumes it.'),
    }
  }

  private loadSpec(r: Row, after: string[]) {
    let elapsed = 0
    return {
      kind: 'image_load' as const,
      title: `Load ${KIND_TITLE[r.kind]} image`,
      engine: r.engine,
      target: r.kind,
      heavy: true,
      after,
      start: () => {
        elapsed = 0
      },
      tick: (report: (p: Progress) => void) => {
        elapsed += 250
        report({ step: 'Load the image into the runtime', percent: Math.min(99, (elapsed / LOAD_MS) * 100) })
        if (elapsed < LOAD_MS) return false
        this.partial.delete(`${r.engine}:${r.kind}`)
        Object.assign(r, { base: 'ready', oldVersions: [] })
        return true
      },
      onFail: () => this.fail(r, 'The runtime did not load the image.'),
    }
  }

  private buildSpec(r: Row, after: string[], headMs = 0) {
    const steps = BUILD_STEPS[r.kind]
    const total = steps.reduce((a, s) => a + s.weight, 0)
    const ms = () => BUILD_SECS[r.kind] * 1000 * imageMock.buildPace
    let elapsed = 0
    let layer = 0
    // Seed data starts the first run part way; a retry starts from the beginning.
    let head = headMs
    return {
      kind: 'image_build' as const,
      title: `Build ${KIND_TITLE[r.kind]} image`,
      engine: r.engine,
      target: r.kind,
      heavy: true,
      after,
      start: () => {
        elapsed = head
        layer = head > 0 ? (steps[0].bytes ?? 0) : 0
        head = 0
      },
      tick: (report: (p: Progress) => void) => {
        // Base layers download first, then the time runs.
        const base = steps[0]
        const pulling = !!base.bytes && layer < base.bytes
        let speed = 0
        if (pulling) {
          speed = imageMock.speed * (0.85 + Math.random() * 0.3)
          layer = Math.min(base.bytes!, layer + speed / 4)
        } else elapsed += 250
        const frac = Math.min(1, elapsed / ms())
        let acc = 0
        let current = steps.length - 1
        const out: ProgressStep[] = steps.map((s, i) => {
          const from = acc / total
          acc += s.weight
          const to = acc / total
          const state = i === 0 && pulling ? 'active' : frac >= to ? 'done' : frac >= from ? 'active' : 'pending'
          if (state === 'active') current = Math.min(current, i)
          // Like the server: a step not seen yet in the build output has only its number.
          return {
            id: String(i + 1),
            label: state === 'pending' ? `Step ${i + 1}` : s.instr.split(' ').slice(0, 2).join(' '),
            state,
            weight: Math.round((s.weight / total) * 1000) / 10,
          }
        })
        const instr = steps[current].instr
        const line = `Step ${current + 1}/${steps.length} · ${instr.length > 48 ? `${instr.slice(0, 47)}…` : instr}`
        const layerPct = base.bytes ? Math.floor((layer / base.bytes) * 100) : 0
        report({
          step: pulling ? `${line} · 2d429b9e73a6 Downloading ${layerPct}%` : line,
          percent: Math.min(99, frac * 100),
          steps: out,
          bytes_done: pulling ? Math.round(layer) : undefined,
          bytes_total: pulling ? base.bytes : undefined,
          bytes_per_sec: pulling ? speed : undefined,
          // Only with the time of an earlier build.
          eta_sec: this.view(r).build_secs ? Math.max(0, Math.ceil((ms() - elapsed) / 1000)) : undefined,
        })
        if (frac < 1) return false
        Object.assign(r, { base: 'ready', oldVersions: [], built: true })
        return true
      },
      onFail: () => this.fail(r, 'The build failed.'),
    }
  }
}

/** POST /prepare of one node: a runtime job when needed, then the image jobs after it. */
export class MockPrepare {
  constructor(
    private readonly engines: MockEngines,
    private readonly images: MockImages,
    private readonly jobs: MockJobs,
    /** Queues the runtime job of an engine action (see nodes.ts). */
    private readonly runtimeJob: (engine: string, action: 'set_default' | 'start', resources?: PrepareRequest['engine']) => Job,
  ) {}

  start(req: PrepareRequest, defaultSource: ImageSource): Job[] {
    const engine = req.engine?.id || this.engines.defaultId
    if (!engine) throw new HttpError(400, 'bad_request', 'this node has no default runtime. Name one in engine.id')
    const kinds = req.images ?? []
    for (const k of kinds) if (!KINDS.includes(k)) throw new HttpError(400, 'bad_request', `unknown image kind ${k}`)
    const source = req.source || defaultSource
    if (source === 'release' && !imageMock.release && kinds.length) {
      throw new HttpError(400, 'bad_request', `${RELEASE_DETAIL} Use source build to build the images on this node.`)
    }
    const e = this.engines.get(engine)
    if (e.status === 'unsupported') throw new HttpError(409, 'conflict', `${e.name} is not available on this machine`)
    if (e.id === 'docker' && e.status !== 'running') throw new HttpError(400, 'bad_request', 'no Docker engine answers. Start Docker, then try again')
    const out: Job[] = []
    let after: string[] = []
    if (this.engines.ready(engine)) {
      // set_default on a ready engine is instant.
      if (req.engine?.make_default) this.engines.defaultId = engine as 'docker' | 'builtin'
    } else {
      const job = this.jobs.find('runtime', engine) ?? this.runtimeJob(engine, req.engine?.make_default || !this.engines.defaultId ? 'set_default' : 'start', req.engine)
      out.push(job)
      after = [job.id]
    }
    for (const k of kinds) {
      if (this.engines.ready(engine) && this.images.status(engine, k) === 'ready') continue
      out.push(...this.images.prepare(engine, k, source, after))
    }
    return out
  }
}
