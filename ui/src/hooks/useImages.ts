import { useEffect, useRef, useState } from 'react'
import type { DenKind, ImageAction, ImageSource, ImageStatus } from '../api/types'
import { useApp } from '../app-context'
import { IMAGE_BUSY } from '../lib/images'
import { useJobs } from '../lib/jobs'
import { usePoll } from './usePoll'

export interface ImagesControl {
  list?: ImageStatus[]
  loadError: unknown
  /** Error of the last action, with the kind it was for. */
  actionError: { kind: DenKind; error: unknown } | null
  /** The kind and action of the request that runs now. */
  pending: { kind: DenKind; action: ImageAction } | null
  act: (kind: DenKind, action: ImageAction, source?: ImageSource) => Promise<void>
  reload: () => void
}

/**
 * The knoll images of one engine (GET /images?engine=). Polls every second
 * while a job of one waits or runs. `engine` null disables the requests.
 * `onIdle` runs when the last job of the images ends.
 */
export function useImages(nodeId: string, engine: string | null, onIdle?: () => void): ImagesControl {
  const { client } = useApp()
  const jobs = useJobs()
  const [busy, setBusy] = useState(false)
  const [pending, setPending] = useState<ImagesControl['pending']>(null)
  const [actionError, setActionError] = useState<ImagesControl['actionError']>(null)
  const poll = usePoll(
    async (signal) => {
      if (engine === null) return undefined
      const list = await client.images(nodeId, engine, signal)
      setBusy(list.some((i) => IMAGE_BUSY.includes(i.status)))
      return list
    },
    engine !== null && busy ? 1000 : 0,
    `images:${nodeId}:${engine ?? '-'}`,
  )

  const idleRef = useRef(onIdle)
  useEffect(() => {
    idleRef.current = onIdle
  })
  const wasBusy = useRef(false)
  useEffect(() => {
    if (wasBusy.current && !busy) idleRef.current?.()
    wasBusy.current = busy
  }, [busy])

  const act = async (kind: DenKind, action: ImageAction, source?: ImageSource) => {
    setPending({ kind, action })
    setActionError(null)
    try {
      const next = await client.imageAction(nodeId, kind, { action, engine: engine || undefined, source })
      poll.mutate((prev) => prev?.map((i) => (i.kind === next.kind ? next : i)))
      setBusy(IMAGE_BUSY.includes(next.status))
    } catch (err) {
      setActionError({ kind, error: err })
    } finally {
      setPending(null)
      poll.reload()
      jobs?.reload()
    }
  }

  return { list: poll.data, loadError: poll.error, actionError, pending, act, reload: poll.reload }
}
