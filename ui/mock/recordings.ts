import { randomBytes } from 'node:crypto'
import type { Den, FolderList, Recording, RecordingRequest, RecordFolders, StopReason } from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import type { JobSpec, MockJobs } from './jobs.ts'

// Screen recordings of the mock: the recordings and record folders of a node (Node API), and the
// recordings of this machine (/api/v1/local/...). The bytes grow while a recording runs; no file exists.

/** Bytes per second of a mock recording (mp4, 15 fps, a quiet desktop). */
const RATE = 24_000

/** "2026-10-31-145535": {date}-{time} of a file name, in UTC. */
export const stamp = (d: Date) => d.toISOString().slice(0, 19).replace('T', '-').replace(/:/g, '')
const join = (dir: string, name: string) => `${dir.replace(/\/$/, '')}/${name}`
const parentOf = (p: string) => p.slice(0, p.lastIndexOf('/')) || '/'

export interface SeedRecording {
  den: Den
  where: Recording['where']
  path: string
  /** Minutes since the start. */
  startedMin: number
  durationSec: number
  bytes: number
  stop?: StopReason
  nodeRef?: string
}

export class MockRecordings {
  allowed: string[] = []
  private list: Recording[] = []
  private readonly dirs = new Set<string>()
  /** The dens with a recording, for their `recording` flag (true while a node recording runs). */
  private readonly dens = new Map<string, Den>()

  /** `root`: the default folder ($KNOLL_HOME/recordings on a node, ~/Movies/Knoll on this machine). */
  constructor(
    readonly root: string,
    private readonly jobs?: MockJobs,
  ) {}

  reset() {
    this.list = []
    this.allowed = []
    this.dirs.clear()
    for (const b of this.dens.values()) b.recording = undefined
    this.dens.clear()
  }

  folders(): RecordFolders {
    return { default: this.root, allowed: [...this.allowed] }
  }

  setFolders(allowed: string[]): RecordFolders {
    for (const a of allowed) if (!a.startsWith('/')) throw new HttpError(400, 'bad_request', `folder ${a} is not absolute`)
    this.allowed = [...new Set(allowed)]
    return this.folders()
  }

  private roots() {
    return [this.root, ...this.allowed]
  }

  private inside(p: string) {
    return this.roots().some((r) => p === r || p.startsWith(`${r}/`))
  }

  /** GET record/folders?path=: "" lists the roots, else the folders inside one. */
  listFolders(b: Den | null, path: string): FolderList {
    const roots = this.roots()
    const out: FolderList = { path: '', roots, default: b ? join(this.root, b.name) : this.root, folders: [] }
    if (!path) return { ...out, folders: roots.map((r) => ({ name: r, path: r })) }
    if (!this.inside(path)) throw new HttpError(403, 'forbidden', `folder ${path} is not inside the allowed record folders`)
    const sub = [...this.dirs].filter((d) => parentOf(d) === path).sort()
    return { ...out, path, parent: roots.includes(path) ? undefined : parentOf(path), folders: sub.map((d) => ({ name: d.slice(path.length + 1), path: d })) }
  }

  mkdir(path: string) {
    if (!this.inside(path)) throw new HttpError(403, 'forbidden', `folder ${path} is not inside the allowed record folders`)
    for (let d = path; !this.roots().includes(d) && d !== '/'; d = parentOf(d)) this.dirs.add(d)
    return { name: path.slice(path.lastIndexOf('/') + 1), path }
  }

  /** Newest first, with the size and length of a running recording now. */
  all(denId?: string): Recording[] {
    return this.list.filter((r) => !denId || r.den_id === denId).map((r) => this.view(r))
  }

  get(id: string): Recording {
    return this.view(this.row(id))
  }

  /** Node or local recording of a den: a running one and its job (node) until Stop. */
  start(b: Den, where: Recording['where'], req: RecordingRequest & { path?: string }, nodeRef?: string): Recording {
    if (b.kind !== 'desktop') throw new HttpError(409, 'conflict', 'shell dens have no display')
    if (b.state !== 'running') throw new HttpError(409, 'conflict', 'the den is not running')
    const now = new Date()
    const dir = req.dir || req.path?.replace(/\/[^/]*\.(mp4|webm)$/, '') || join(this.root, b.name)
    if (where === 'node' && !this.inside(dir)) throw new HttpError(403, 'forbidden', `folder ${dir} is not inside the allowed record folders`)
    const name = (req.name || '{den}-{date}-{time}').replace('{den}', b.name).replace('{date}-{time}', stamp(now)).replace('{date}', stamp(now).slice(0, 10))
    const r = this.add({ den: b, where, path: join(dir, `${name}.${req.format ?? 'mp4'}`), startedMin: 0, durationSec: 0, bytes: 0, nodeRef })
    Object.assign(r, { format: req.format ?? 'mp4', fps: req.fps, scale: req.scale, max_duration_sec: req.max_duration_sec, max_bytes: req.max_bytes })
    return this.view(r)
  }

  stop(id: string, reason: StopReason = 'user'): Recording {
    const r = this.row(id)
    if (r.state === 'running') Object.assign(r, this.view(r), { state: 'done', stop_reason: reason, ended_at: new Date().toISOString() })
    const b = this.dens.get(r.den_id)
    if (b && !this.list.some((x) => x.den_id === b.id && x.where === 'node' && x.state === 'running')) b.recording = undefined
    return this.view(r)
  }

  delete(id: string) {
    const r = this.row(id)
    if (r.state === 'running') throw new HttpError(409, 'conflict', 'the recording runs: stop it first')
    this.list = this.list.filter((x) => x !== r)
  }

  /** Seed data. A recording without `stop` runs, with a running job on a node. */
  add(s: SeedRecording): Recording {
    const started = new Date(Date.now() - s.startedMin * 60_000)
    const running = !s.stop
    const r: Recording = {
      id: `rec_${randomBytes(6).toString('hex')}`,
      where: s.where,
      node_id: s.den.node_id,
      node_ref: s.where === 'local' ? s.nodeRef : undefined,
      den_id: s.den.id,
      den_name: s.den.name,
      state: running ? 'running' : 'done',
      stop_reason: s.stop,
      path: s.path,
      parts: [],
      width: s.den.display?.width,
      height: s.den.display?.height,
      audio: false,
      format: 'mp4',
      bytes: s.bytes,
      duration_sec: s.durationSec,
      started_at: started.toISOString(),
      ended_at: running ? undefined : new Date(started.getTime() + s.durationSec * 1000).toISOString(),
    }
    this.list.unshift(r)
    this.list.sort((a, b) => Date.parse(b.started_at) - Date.parse(a.started_at))
    this.dens.set(s.den.id, s.den)
    if (s.where === 'node' && running) s.den.recording = true
    if (s.where === 'node' && this.jobs) r.job_id = this.job(r, s.den)
    return r
  }

  private job(r: Recording, b: Den): string {
    const spec: JobSpec = {
      kind: 'recording',
      title: `Record ${b.name}`,
      target: r.id,
      denId: b.id,
      heavy: false,
      tick: (report) => {
        const v = this.view(r)
        report({ step: 'Record', elapsed_sec: v.duration_sec, bytes_done: v.bytes })
        return r.state !== 'running'
      },
    }
    if (r.state === 'running') return this.jobs!.enqueue(spec).id
    const endedMin = (Date.now() - Date.parse(r.ended_at!)) / 60_000
    this.jobs!.seedFinished(spec, 'done', endedMin, undefined, { step: 'Record', elapsed_sec: r.duration_sec, bytes_done: r.bytes })
    return ''
  }

  private view(r: Recording): Recording {
    if (r.state !== 'running') return structuredClone(r)
    const sec = Math.round((Date.now() - Date.parse(r.started_at)) / 1000)
    const bytes = sec * RATE
    return { ...structuredClone(r), duration_sec: sec, bytes, parts: [{ path: r.path, bytes, duration_sec: sec, started_at: r.started_at }] }
  }

  private row(id: string): Recording {
    const r = this.list.find((x) => x.id === id)
    if (!r) throw new HttpError(404, 'not_found', `recording ${id} not found`)
    return r
  }
}

/** The recording routes of the Node API: /record/folders and /dens/{id}/(recordings|record/folders)[/...]. */
export async function recordingsApi(
  rec: MockRecordings,
  method: string,
  rest: string,
  url: URL,
  den: (id: string) => Den,
  body: <T>() => Promise<T>,
): Promise<{ status: number; body?: unknown } | null> {
  if (rest === '/record/folders') {
    if (method === 'GET') return { status: 200, body: rec.folders() }
    if (method === 'PUT') return { status: 200, body: rec.setFolders((await body<{ allowed?: string[] }>()).allowed ?? []) }
    return null
  }
  const f = rest.match(/^\/dens\/([^/]+)\/record\/folders$/)
  if (f && method === 'GET') return { status: 200, body: rec.listFolders(den(f[1]), url.searchParams.get('path') ?? '') }
  if (f && method === 'POST') return { status: 201, body: rec.mkdir((await body<{ path: string }>()).path) }
  const m = rest.match(/^\/dens\/([^/]+)\/recordings(?:\/([^/]+)(\/stop)?)?$/)
  if (!m) return null
  const b = den(m[1])
  const id = m[2] && decodeURIComponent(m[2])
  if (!id && method === 'GET') return { status: 200, body: rec.all(b.id) }
  if (!id && method === 'POST') return { status: 201, body: rec.start(b, 'node', await body<RecordingRequest>()) }
  if (id && !m[3] && method === 'GET') return { status: 200, body: rec.get(id) }
  if (id && m[3] && method === 'POST') return { status: 200, body: rec.stop(id) }
  if (id && !m[3] && method === 'DELETE') {
    rec.delete(id)
    return { status: 204 }
  }
  return null
}
