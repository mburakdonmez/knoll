import { useCallback, useMemo, useState, type ReactNode } from 'react'
import { listLocalRecordings } from '../../api/recording'
import type { Job, Recording } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { hasFeature } from '../../lib/features'
import { JobsContext, isActive, jobsInterval, mergeJobs, type JobsState, type NodeJobs } from '../../lib/jobs'

type JobMap = Record<string, { jobs: Job[]; error?: unknown }>

const refOf = (n: { ref: string; id: string }) => n.ref || n.id

const NO_RECORDINGS: Recording[] = []

/**
 * Polls GET /jobs of every online node that has jobs: every second while a job runs or waits, else every 5 s.
 * A local hub also polls its recordings: every 2 s while one runs, else every 10 s.
 */
export function JobsProvider({ children }: { children: ReactNode }) {
  const { client, me } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 10_000, `jobs-nodes:${me.team?.id ?? ''}`)
  // Nodes older than 0.2.2 have no jobs endpoint.
  const online = useMemo(() => (nodes.data ?? []).filter((n) => n.online && hasFeature(n, 'jobs')), [nodes.data])
  // Jobs belong to the machine: one node seen through several teams or profiles is polled and shown once (this machine first).
  const machines = useMemo(
    () => [...online].sort((a, b) => Number(b.local) - Number(a.local)).filter((n, i, all) => all.findIndex((o) => o.id === n.id) === i),
    [online],
  )
  // Every ref of a machine maps to the ref that the poll uses.
  const canon = useMemo(() => {
    const byId = new Map(machines.map((n) => [n.id, refOf(n)]))
    return new Map(online.map((n) => [refOf(n), byId.get(n.id) ?? refOf(n)]))
  }, [online, machines])
  const refs = machines.map(refOf).join('\n')
  const [fast, setFast] = useState(false)
  const [actionError, setActionError] = useState<JobsState['actionError']>(null)

  const poll = usePoll<JobMap>(
    async (signal) => {
      const out: JobMap = {}
      await Promise.all(
        refs
          .split('\n')
          .filter(Boolean)
          .map(async (ref) => {
            try {
              out[ref] = { jobs: await client.jobs(ref, signal) }
            } catch (error) {
              out[ref] = { jobs: [], error }
            }
          }),
      )
      setFast(jobsInterval(Object.values(out).map((x) => x.jobs)) === 1000)
      return out
    },
    refs ? (fast ? 1000 : 5000) : 0,
    `jobs:${refs}`,
  )
  const { data, mutate, reload } = poll
  const loading = nodes.loading || (refs !== '' && poll.loading)

  const add = useCallback(
    (ref: string, jobs: Job[]) => {
      if (jobs.length === 0) return
      const key = canon.get(ref) ?? ref
      mutate((prev) => ({ ...prev, [key]: { jobs: mergeJobs(prev?.[key]?.jobs ?? [], jobs) } }))
      if (jobs.some(isActive)) setFast(true)
    },
    [mutate, canon],
  )

  const act = useCallback(
    async (ref: string, id: string, call: () => Promise<Job>) => {
      setActionError(null)
      try {
        add(ref, [await call()])
      } catch (error) {
        setActionError({ id, error })
      } finally {
        reload()
      }
    },
    [add, reload],
  )

  const isLocal = me.context === 'local'
  const [localFast, setLocalFast] = useState(false)
  const localPoll = usePoll(
    async (signal) => {
      if (!isLocal) return null
      const list = await listLocalRecordings(client, signal)
      setLocalFast(list.some((r) => r.state === 'running'))
      return list
    },
    isLocal ? (localFast ? 2000 : 10_000) : 0,
    `local-recordings:${isLocal}`,
  )
  const local = isLocal ? (localPoll.data ?? NO_RECORDINGS) : null
  const reloadLocal = localPoll.reload

  const value = useMemo<JobsState>(() => {
    const list: NodeJobs[] = machines.map((node) => ({ node, jobs: data?.[refOf(node)]?.jobs ?? [], error: data?.[refOf(node)]?.error }))
    const recording = (local ?? []).filter((r) => r.state === 'running').length
    return {
      nodes: list,
      loading,
      active: list.reduce((sum, n) => sum + n.jobs.filter(isActive).length, 0) + recording,
      forNode: (ref) => data?.[canon.get(ref) ?? ref]?.jobs ?? [],
      add,
      cancel: (ref, id) => act(ref, id, () => client.cancelJob(ref, id)),
      retry: (ref, id) => act(ref, id, () => client.retryJob(ref, id)),
      actionError,
      reload,
      local,
      localError: localPoll.error,
      reloadLocal,
    }
  }, [machines, loading, canon, data, add, act, client, actionError, reload, local, localPoll.error, reloadLocal])

  return <JobsContext.Provider value={value}>{children}</JobsContext.Provider>
}
