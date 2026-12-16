import { createContext, useContext, useEffect, useState } from 'react'
import type { DenKind, Job, JobKind, JobState, NodeSummary, Recording } from '../api/types'

/** The jobs of one online node, as GET /jobs lists them. */
export interface NodeJobs {
  node: NodeSummary
  jobs: Job[]
  error?: unknown
}

export interface JobsState {
  /** Online nodes with their jobs, in node list order. */
  nodes: NodeJobs[]
  /** Running and queued jobs over all nodes, plus running local recordings. */
  active: number
  /** The jobs of a node by its ref; empty until the first answer. */
  forNode: (ref: string) => Job[]
  /** Shows jobs that a request just queued, before the next poll. */
  add: (ref: string, jobs: Job[]) => void
  cancel: (ref: string, id: string) => Promise<void>
  retry: (ref: string, id: string) => Promise<void>
  /** Error of the last cancel or retry, with the job it was for. */
  actionError: { id: string; error: unknown } | null
  reload: () => void
  /** Local hub: the recordings of this machine, newest first. Null elsewhere. */
  local: Recording[] | null
  localError?: unknown
  reloadLocal: () => void
}

export const JobsContext = createContext<JobsState | null>(null)

/** The jobs of every node. Null outside the app (unit tests of single components). */
export function useJobs(): JobsState | null {
  return useContext(JobsContext)
}

const OPEN_KEY = 'knoll.jobs.open'

const OPEN_EVENT = 'knoll:jobs-open'

/** Opens the jobs side panel from anywhere, for example after an upgrade starts. */
export function openJobsPanel() {
  localStorage.setItem(OPEN_KEY, '1')
  window.dispatchEvent(new Event(OPEN_EVENT))
}

/** Open state of the jobs side panel, kept in localStorage. */
export function useJobsPanelOpen(): [boolean, (open: boolean) => void] {
  const [open, setOpen] = useState(() => localStorage.getItem(OPEN_KEY) === '1')
  useEffect(() => {
    const onOpen = () => setOpen(true)
    window.addEventListener(OPEN_EVENT, onOpen)
    return () => window.removeEventListener(OPEN_EVENT, onOpen)
  }, [])
  const set = (next: boolean) => {
    if (next) localStorage.setItem(OPEN_KEY, '1')
    else localStorage.removeItem(OPEN_KEY)
    setOpen(next)
  }
  return [open, set]
}

export const ACTIVE: readonly JobState[] = ['queued', 'running']

export function isActive(j: Pick<Job, 'state'>): boolean {
  return ACTIVE.includes(j.state)
}

/** Poll every second while a job runs or waits, else every 5 s. */
export function jobsInterval(lists: Iterable<Job[]>): number {
  for (const list of lists) if (list.some(isActive)) return 1000
  return 5000
}

/** Running first, then queued in run order, then the newest finished ones. */
export function groupJobs(jobs: Job[], finishedMax = 5): { running: Job[]; queued: Job[]; finished: Job[] } {
  return {
    running: jobs.filter((j) => j.state === 'running'),
    queued: jobs.filter((j) => j.state === 'queued'),
    finished: jobs.filter((j) => !isActive(j)).slice(0, finishedMax),
  }
}

/** Adds or replaces jobs by id and keeps the server order of the others. */
export function mergeJobs(list: Job[], add: Job[]): Job[] {
  const byId = new Map(add.map((j) => [j.id, j]))
  const out = list.map((j) => byId.get(j.id) ?? j)
  for (const j of add) if (!list.some((x) => x.id === j.id)) out.push(j)
  return out
}

export const JOB_STATE_LABEL: Record<JobState, string> = {
  queued: 'Waiting',
  running: 'Running',
  done: 'Done',
  failed: 'Failed',
  canceled: 'Canceled',
}

export const JOB_STATE_CLASS: Record<JobState, string> = {
  queued: 'state-stopped',
  running: 'state-creating',
  done: 'state-running',
  failed: 'state-error',
  canceled: 'state-stopped',
}

const IMAGE_JOBS: readonly JobKind[] = ['image_download', 'image_load', 'image_build']

export const isImageJob = (j: Pick<Job, 'kind'>) => IMAGE_JOBS.includes(j.kind)

/**
 * The current chain of jobs of an image in a node's job list: the chain of
 * the active job, else of the newest one. Null when nothing runs, waits or
 * failed, so a ready image shows no steps.
 */
export function imageChain(jobs: Job[], engine: string, kind: DenKind): Job[] | null {
  const mine = jobs.filter((j) => isImageJob(j) && j.target === kind && (j.engine ?? '') === engine)
  if (mine.length === 0) return null
  const rank = (j: Job) => (isActive(j) ? 1e15 : 0) + Date.parse(j.created_at)
  const best = (list: Job[]) => list.reduce<Job | undefined>((a, b) => (!a || rank(b) > rank(a) ? b : a), undefined)
  const top = best(mine)!
  const steps: JobKind[] = top.kind === 'image_build' ? ['image_build'] : ['image_download', 'image_load']
  const chain = steps.map((k) => best(mine.filter((j) => j.kind === k))).filter((j): j is Job => !!j)
  return chain.some((j) => isActive(j) || j.state === 'failed' || j.state === 'canceled') ? chain : null
}

