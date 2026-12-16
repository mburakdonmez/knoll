import { useEffect, useRef, useState } from 'react'
import type { Job, PrepareRequest } from '../api/types'
import { useApp } from '../app-context'
import { isActive, useJobs } from '../lib/jobs'

export interface PrepareControl {
  /** The jobs the last start queued, fresh from the jobs poll. */
  jobs: Job[]
  /** A job of the last start waits or runs. */
  running: boolean
  /** Error of the last start. */
  error: unknown
  /** True while the start request runs. */
  sending: boolean
  start: (req: PrepareRequest) => Promise<Job[] | null>
}

/**
 * POST /prepare of a node: queues the runtime and image jobs and follows them in the
 * jobs poll. `onFinish` runs when the last of them ends, for callers that reload the node.
 */
export function usePrepare(nodeRef: string, onFinish?: () => void): PrepareControl {
  const { client } = useApp()
  const all = useJobs()
  const [started, setStarted] = useState<Job[]>([])
  const [error, setError] = useState<unknown>(null)
  const [sending, setSending] = useState(false)
  const fresh = all?.forNode(nodeRef) ?? []
  const jobs = started.map((j) => fresh.find((x) => x.id === j.id) ?? j)
  const running = jobs.some(isActive)

  const finishRef = useRef(onFinish)
  useEffect(() => {
    finishRef.current = onFinish
  })
  const wasRunning = useRef(false)
  useEffect(() => {
    if (wasRunning.current && !running) finishRef.current?.()
    wasRunning.current = running
  }, [running])

  const start = async (req: PrepareRequest) => {
    setSending(true)
    setError(null)
    try {
      const queued = await client.prepare(nodeRef, req)
      setStarted(queued)
      all?.add(nodeRef, queued)
      return queued
    } catch (err) {
      setError(err)
      return null
    } finally {
      setSending(false)
    }
  }

  return { jobs, running, error, sending, start }
}
