import { useState } from 'react'
import { stopLocalRecording, stopRecording } from '../../api/recording'
import type { Job, JobState, Recording } from '../../api/types'
import { useApp } from '../../app-context'
import { JOB_STATE_CLASS, JOB_STATE_LABEL, useJobs } from '../../lib/jobs'
import { elapsedSec, STOP_REASON_LABEL, useNow } from '../../lib/recording'
import { fileSize } from '../../pages/den/files/format'
import { ErrorNote } from '../ErrorNote'
import { eta } from '../engine/format'
import { RecMark } from '../recording/RecMark'

interface Props {
  title: string
  state: JobState
  elapsedSec: number
  bytes: number
  /** Written by the local hub on this machine. */
  local?: boolean
  error?: string
  /** Why it ended, for example "Time limit". */
  ended?: string
  /** Absent: no Stop. */
  onStop?: () => Promise<unknown>
}

/** A recording in the jobs panel: REC, its length and size while it runs, Stop. Never Retry. */
export function RecordingRow({ title, state, elapsedSec: sec, bytes, local, error, ended, onStop }: Props) {
  const [busy, setBusy] = useState(false)
  const [stopError, setStopError] = useState<unknown>(null)
  const running = state === 'running'
  const stop = async () => {
    setBusy(true)
    setStopError(null)
    try {
      await onStop?.()
    } catch (err) {
      setStopError(err)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className={`job-row rec-row job-${state}`} data-testid="job-row" data-state={state}>
      <div className="job-row-head">
        {running && <RecMark />}
        <span className="job-title">{title}</span>
        {local && <span className="chip local-chip">Local</span>}
        {!running && (
          <span className={`badge ${JOB_STATE_CLASS[state]}`}>
            <span className="badge-dot" aria-hidden="true" />
            {JOB_STATE_LABEL[state]}
          </span>
        )}
        <span className="spacer" />
        {running && onStop && (
          <button type="button" className="btn small" disabled={busy} onClick={() => void stop()}>
            {busy ? 'Stopping…' : 'Stop'}
          </button>
        )}
      </div>
      <span className="muted small mono rec-numbers">
        {eta(sec)} · {fileSize(bytes)}
        {ended && ` · ${ended}`}
      </span>
      {error && <p className="small danger-text job-error">{error}</p>}
      <ErrorNote error={stopError} />
    </div>
  )
}

/** Run time of a finished job in seconds. */
function jobSeconds(j: Job): number {
  if (j.progress?.elapsed_sec !== undefined) return j.progress.elapsed_sec
  if (!j.started_at || !j.finished_at) return 0
  return (Date.parse(j.finished_at) - Date.parse(j.started_at)) / 1000
}

/** A node recording job. Stop needs "use" on the den, not "manage" on the node: a 403 shows in the row. */
export function RecordingJobItem({ nodeRef, job: j }: { nodeRef: string; job: Job }) {
  const { client } = useApp()
  const jobs = useJobs()
  return (
    <RecordingRow
      title={j.title}
      state={j.state}
      elapsedSec={jobSeconds(j)}
      bytes={j.progress?.bytes_done ?? 0}
      error={j.state === 'failed' ? j.error : undefined}
      onStop={
        j.den_id
          ? async () => {
              await stopRecording(client, nodeRef, j.den_id!, j.target)
              jobs?.reload()
            }
          : undefined
      }
    />
  )
}

/** A recording that the local hub writes on this machine. */
export function LocalRecordingItem({ rec }: { rec: Recording }) {
  const { client } = useApp()
  const jobs = useJobs()
  const now = useNow(rec.state === 'running')
  return (
    <RecordingRow
      title={`Record ${rec.den_name}`}
      state={rec.state}
      elapsedSec={elapsedSec(rec, now)}
      bytes={rec.bytes}
      local
      error={rec.error}
      ended={rec.state === 'done' && rec.stop_reason ? STOP_REASON_LABEL[rec.stop_reason] : undefined}
      onStop={async () => {
        await stopLocalRecording(client, rec.id)
        jobs?.reloadLocal()
      }}
    />
  )
}
