import { useState } from 'react'
import { stopLocalRecording, stopRecording } from '../../api/recording'
import type { Recording } from '../../api/types'
import { useApp } from '../../app-context'
import { BROWSER_ID_PREFIX, stopBrowserRecording } from '../../lib/browserRecordings'
import { useJobs } from '../../lib/jobs'
import { elapsedSec, useNow } from '../../lib/recording'
import { eta } from '../engine/format'
import { RecMark } from './RecMark'

interface Props {
  nodeRef: string
  running: Recording[]
  /** After a stop of a node recording. */
  onStopped: () => void
  onError: (err: unknown) => void
}

/** Red REC, the time recorded so far and Stop recording, for each recording of the den that runs. */
export function RecIndicator({ nodeRef, running, onStopped, onError }: Props) {
  const { client } = useApp()
  const jobs = useJobs()
  const now = useNow(running.length > 0)
  const [stopping, setStopping] = useState<ReadonlySet<string>>(() => new Set())
  if (running.length === 0) return null

  const stop = async (r: Recording) => {
    setStopping((s) => new Set(s).add(r.id))
    onError(null)
    try {
      if (r.where === 'node') {
        await stopRecording(client, nodeRef, r.den_id, r.id)
        jobs?.reload()
        onStopped()
      } else if (r.id.startsWith(BROWSER_ID_PREFIX)) {
        stopBrowserRecording(r.id)
      } else {
        await stopLocalRecording(client, r.id)
        jobs?.reloadLocal()
      }
    } catch (err) {
      onError(err)
    } finally {
      setStopping((s) => {
        const next = new Set(s)
        next.delete(r.id)
        return next
      })
    }
  }

  return (
    <span className="rec-indicators" role="status" aria-label="Recording">
      {running.map((r) => (
        <span key={r.id} className="rec-indicator">
          <RecMark />
          <span className="mono small">{eta(elapsedSec(r, now))}</span>
          {r.where === 'local' && <span className="chip local-chip">Local</span>}
          <button type="button" className="btn small record-button" disabled={stopping.has(r.id)} onClick={() => void stop(r)}>
            <span className="rec-dot" aria-hidden="true" /> {stopping.has(r.id) ? 'Stopping…' : 'Stop recording'}
          </button>
        </span>
      ))}
    </span>
  )
}
