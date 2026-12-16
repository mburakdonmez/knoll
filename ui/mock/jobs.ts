import type { Job, JobKind, JobState, Progress } from '../src/api/types.ts'
import { HttpError } from './engines.ts'

// The node job queue (internal/jobs): FIFO, one heavy job per engine at a time,
// After deps, cancel, retry and a retention of one hour for finished jobs.

const TICK_MS = 250
const RETENTION_MS = 60 * 60_000

export interface JobSpec {
  kind: JobKind
  title: string
  engine?: string
  target: string
  /** runtime, image_load, image_build: one heavy job per engine at a time. */
  heavy: boolean
  /** Ids that must end "done" first. */
  after?: string[]
  /** Called when the job starts (also after a retry). */
  start?: () => void
  /** Called every tick while the job runs: true when it is done; throws an Error to fail. */
  tick: (report: (p: Progress) => void) => boolean
  /** Cleanup after a cancel. */
  onCancel?: () => void
  /** Cleanup after a failure. */
  onFail?: () => void
  /** The job id; default: a new one. An app_update job has the id of its update run. */
  id?: string
  /** Recording jobs: the den that is recorded. */
  denId?: string
  /** No Retry after a failure (app_update jobs of the updater). */
  noRetry?: boolean
}

interface Row {
  job: Job
  spec: JobSpec
  seq: number
  /** The dep that failed or was canceled and took this job with it. */
  cause?: string
}

let seq = 0
const newId = () => `j${Date.now().toString(36).slice(-4)}${Math.random().toString(36).slice(2, 7)}`
const now = () => new Date().toISOString()

export class MockJobs {
  private rows: Row[] = []
  private timer: Timer | undefined

  constructor(private readonly nodeId: string) {}

  enqueue(spec: JobSpec): Job {
    const row: Row = {
      seq: ++seq,
      spec,
      job: {
        id: spec.id ?? newId(),
        kind: spec.kind,
        title: spec.title,
        node_id: this.nodeId,
        engine: spec.engine,
        target: spec.target,
        den_id: spec.denId,
        state: 'queued',
        created_at: now(),
        actions: ['cancel'],
      },
    }
    this.rows.push(row)
    this.wake()
    return structuredClone(row.job)
  }

  /** Seed data: a job that ended some minutes ago. Retry works on failed and canceled ones. */
  seedFinished(spec: JobSpec, state: Extract<JobState, 'done' | 'failed' | 'canceled'>, minutesAgo: number, error?: string, progress?: Progress) {
    const j = this.row(this.enqueue(spec).id)
    const end = new Date(Date.now() - minutesAgo * 60_000)
    Object.assign(j.job, {
      state,
      error,
      progress,
      created_at: new Date(end.getTime() - 3 * 60_000).toISOString(),
      started_at: new Date(end.getTime() - 2 * 60_000).toISOString(),
      finished_at: end.toISOString(),
      actions: state === 'done' || spec.noRetry ? [] : ['retry'],
    })
  }

  /** Running and queued jobs first, in run order; then finished ones, newest first. */
  list(): Job[] {
    const cut = Date.now() - RETENTION_MS
    this.rows = this.rows.filter((r) => !r.job.finished_at || Date.parse(r.job.finished_at) > cut)
    const running = this.rows.filter((r) => r.job.state === 'running')
    const queued = this.rows.filter((r) => r.job.state === 'queued').sort((a, b) => a.seq - b.seq)
    const finished = this.rows
      .filter((r) => r.job.finished_at)
      .sort((a, b) => Date.parse(b.job.finished_at!) - Date.parse(a.job.finished_at!))
    return structuredClone([...running, ...queued, ...finished].map((r) => r.job))
  }

  get(id: string): Job {
    return structuredClone(this.row(id).job)
  }

  /** The queued or running job of a kind, engine and target. */
  find(kind: JobKind, engine?: string, target?: string): Job | undefined {
    const r = this.rows.find(
      (x) =>
        x.job.kind === kind &&
        (engine === undefined || x.job.engine === engine) &&
        (target === undefined || x.job.target === target) &&
        (x.job.state === 'queued' || x.job.state === 'running'),
    )
    return r && structuredClone(r.job)
  }

  /** Queued or running jobs of an engine and target, in run order. */
  active(engine: string, target: string): Job[] {
    return this.list().filter((j) => j.engine === engine && j.target === target && (j.state === 'queued' || j.state === 'running'))
  }

  cancel(id: string): Job {
    const r = this.row(id)
    if (r.job.state !== 'queued' && r.job.state !== 'running') {
      throw new HttpError(409, 'conflict', `job ${id} is ${r.job.state}: only a queued or running job can be canceled`)
    }
    this.end(r, 'canceled')
    r.spec.onCancel?.()
    return structuredClone(r.job)
  }

  retry(id: string): Job {
    const r = this.row(id)
    if (r.job.state !== 'failed' && r.job.state !== 'canceled') {
      throw new HttpError(409, 'conflict', `job ${id} is ${r.job.state}: only a failed or canceled job can be retried`)
    }
    this.requeue(r)
    for (const dep of this.rows.filter((x) => x.cause === id)) this.requeue(dep)
    this.wake()
    return structuredClone(r.job)
  }

  /** Failed and canceled jobs of an engine and target, newest first. */
  ended(engine: string, target: string): Job[] {
    return this.list().filter((j) => j.engine === engine && j.target === target && (j.state === 'failed' || j.state === 'canceled'))
  }

  /** Drops jobs from the list, like an image dismiss on the node. */
  drop(ids: string[]) {
    this.rows = this.rows.filter((r) => !ids.includes(r.job.id))
  }

  /** Drops every job (scenario switch). */
  clear() {
    for (const r of this.rows) if (r.job.state === 'running') r.spec.onCancel?.()
    this.rows = []
  }

  private requeue(r: Row) {
    r.seq = ++seq
    r.cause = undefined
    Object.assign(r.job, { state: 'queued', error: undefined, progress: undefined, started_at: undefined, finished_at: undefined, actions: ['cancel'] })
  }

  private row(id: string): Row {
    const r = this.rows.find((x) => x.job.id === id)
    if (!r) throw new HttpError(404, 'not_found', `job ${id} not found`)
    return r
  }

  private end(r: Row, state: JobState, error?: string) {
    // Like the server: done has every step done and 100 %; failed and canceled keep the steps where they stopped.
    const p = r.job.progress
    if (p) {
      const steps = p.steps?.map((s) => ({
        ...s,
        state: state === 'done' ? ('done' as const) : s.state === 'active' ? (state === 'failed' ? ('failed' as const) : ('pending' as const)) : s.state,
      }))
      r.job.progress = { step: p.step, percent: state === 'done' ? 100 : p.percent, steps }
    }
    Object.assign(r.job, { state, error, finished_at: now(), actions: state === 'done' || r.spec.noRetry ? [] : ['retry'] })
  }

  private wake() {
    if (!this.timer) this.timer = setInterval(() => this.loop(), TICK_MS)
  }

  private loop() {
    const queued = this.rows.filter((r) => r.job.state === 'queued').sort((a, b) => a.seq - b.seq)
    for (const r of queued) {
      const deps = (r.spec.after ?? []).map((id) => this.rows.find((x) => x.job.id === id)).filter((x): x is Row => !!x)
      const failed = deps.find((d) => d.job.state === 'failed')
      const canceled = deps.find((d) => d.job.state === 'canceled')
      if (failed || canceled) {
        r.cause = (failed ?? canceled)!.job.id
        this.end(r, failed ? 'failed' : 'canceled', failed ? `${failed.job.title} failed` : undefined)
        continue
      }
      if (deps.some((d) => d.job.state !== 'done')) continue
      if (r.spec.heavy && r.spec.engine) {
        const busy = this.rows.some((x) => x.spec.heavy && x.spec.engine === r.spec.engine && x.job.state === 'running')
        const earlier = queued.some((x) => x.seq < r.seq && x.spec.heavy && x.spec.engine === r.spec.engine)
        if (busy || earlier) continue
      }
      Object.assign(r.job, { state: 'running', started_at: now() })
      try {
        r.spec.start?.()
      } catch (err) {
        this.end(r, 'failed', err instanceof Error ? err.message : String(err))
        r.spec.onFail?.()
      }
    }
    for (const r of this.rows.filter((x) => x.job.state === 'running')) {
      try {
        if (r.spec.tick((p) => (r.job.progress = p))) this.end(r, 'done')
      } catch (err) {
        this.end(r, 'failed', err instanceof Error ? err.message : String(err))
        r.spec.onFail?.()
      }
    }
    if (!this.rows.some((r) => r.job.state === 'queued' || r.job.state === 'running')) {
      clearInterval(this.timer)
      this.timer = undefined
    }
  }
}
