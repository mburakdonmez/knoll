import { useCallback, useEffect, useRef, useState } from 'react'
import type { ApiClient } from '../../../api/client'
import { uploadFile, type FsTarget } from '../../../api/fs'
import { parentPath } from './paths'

/** Uploads that run at the same time. */
export const PARALLEL_UPLOADS = 3

export type UploadState = 'queued' | 'running' | 'done' | 'failed' | 'canceled'

export interface UploadItem {
  id: number
  /** Target path in the den. */
  path: string
  size: number
  loaded: number
  state: UploadState
  error?: unknown
}

interface Job {
  path: string
  file: Blob
  target: FsTarget
  abort?: () => void
}

/**
 * A queue of XMLHttpRequest uploads, PARALLEL_UPLOADS at a time.
 * onFinished gets the folder of each file that the server stored.
 */
export function useUploads(client: ApiClient, onFinished: (dir: string) => void) {
  const [items, setItems] = useState<UploadItem[]>([])
  const jobs = useRef(new Map<number, Job>())
  const queue = useRef<number[]>([])
  const running = useRef(0)
  const nextId = useRef(1)
  const finished = useRef(onFinished)
  useEffect(() => {
    finished.current = onFinished
  })

  const patch = useCallback((id: number, change: Partial<UploadItem>) => {
    setItems((all) => all.map((it) => (it.id === id ? { ...it, ...change } : it)))
  }, [])

  const pump = useCallback(
    function next() {
      while (running.current < PARALLEL_UPLOADS && queue.current.length > 0) {
        const id = queue.current.shift()!
        const job = jobs.current.get(id)
        if (!job) continue
        running.current++
        patch(id, { state: 'running' })
        const up = uploadFile(client, job.target, job.path, job.file, (loaded) => patch(id, { loaded }))
        job.abort = up.abort
        up.done
          .then(
            () => {
              patch(id, { state: 'done', loaded: job.file.size })
              finished.current(parentPath(job.path))
            },
            (error: unknown) => {
              const canceled = error instanceof DOMException && error.name === 'AbortError'
              patch(id, canceled ? { state: 'canceled' } : { state: 'failed', error })
            },
          )
          .finally(() => {
            running.current--
            jobs.current.delete(id)
            next()
          })
      }
    },
    [client, patch],
  )

  /** Queues files: each `path` is the full target path in the den. */
  const add = useCallback(
    (files: { path: string; file: Blob }[], target: FsTarget) => {
      const added: UploadItem[] = files.map(({ path, file }) => {
        const id = nextId.current++
        jobs.current.set(id, { path, file, target })
        queue.current.push(id)
        return { id, path, size: file.size, loaded: 0, state: 'queued' }
      })
      setItems((all) => [...all, ...added])
      pump()
    },
    [pump],
  )

  const cancel = useCallback(
    (id: number) => {
      const i = queue.current.indexOf(id)
      if (i >= 0) {
        queue.current.splice(i, 1)
        jobs.current.delete(id)
        patch(id, { state: 'canceled' })
        return
      }
      jobs.current.get(id)?.abort?.()
    },
    [patch],
  )

  const cancelAll = useCallback(() => {
    for (const id of [...queue.current, ...jobs.current.keys()]) cancel(id)
  }, [cancel])

  /** Drops the rows of finished, failed and canceled uploads. */
  const clear = useCallback(() => setItems((all) => all.filter((it) => it.state === 'queued' || it.state === 'running')), [])

  return { items, add, cancel, cancelAll, clear }
}
