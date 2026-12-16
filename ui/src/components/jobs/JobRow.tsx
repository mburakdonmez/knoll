import { useState } from 'react'
import { useLocation } from 'wouter'
import type { Job, JobAction, JobState, Progress } from '../../api/types'
import { useApp } from '../../app-context'
import { denHref } from '../../lib/dens'
import { JOB_STATE_CLASS, JOB_STATE_LABEL, useJobs } from '../../lib/jobs'
import { openUpgradeView } from '../../lib/upgrade'
import { ErrorNote } from '../ErrorNote'
import { RunSteps } from '../UpdateRun'
import { StepProgress } from '../engine/StepProgress'
import { eta } from '../engine/format'
import { CrossGlyph } from '../engine/icons'
import { RecordingJobItem } from './RecordingRow'

interface Props {
  /** Shown above the bar, for example "Build Desktop image". Absent where the card names the work. */
  title?: string
  state: JobState
  /** Name of the bar for screen readers, for example "Installing". Default: the title. */
  label?: string
  progress?: Progress
  error?: string
  /** Run time of a finished job, for example "4:12". */
  duration?: string
  /** Question of the inline confirm of a running job. Absent: no cancel. */
  cancelQuestion?: string
  onCancel?: () => void
  onRetry?: () => void
  /** True while a request of this row runs. */
  disabled?: boolean
}

/**
 * One job (or the job of an engine or image): while it runs a segmented bar, the step text and one
 * line of numbers; while it waits "Waiting"; after the end its state, run time and error.
 */
export function JobRow({ title, state, label, progress, error, duration, cancelQuestion, onCancel, onRetry, disabled }: Props) {
  const name = label ?? title ?? JOB_STATE_LABEL[state]
  return (
    <div className={`job-row job-${state}`} data-testid="job-row" data-state={state}>
      {(title || state !== 'running') && (
        <div className="job-row-head">
          {title && <span className="job-title">{title}</span>}
          {title && state !== 'running' && (
            <span className={`badge ${JOB_STATE_CLASS[state]}`}>
              <span className="badge-dot" aria-hidden="true" />
              {JOB_STATE_LABEL[state]}
            </span>
          )}
          {duration && <span className="muted small mono">{duration}</span>}
          {!title && state === 'queued' && <span className="muted small">Waits for the jobs before it.</span>}
          <span className="spacer" />
          {state === 'queued' && onCancel && (
            <button type="button" className="btn ghost icon small" aria-label="Cancel" title="Cancel" disabled={disabled} onClick={onCancel}>
              <CrossGlyph size={14} />
            </button>
          )}
          {(state === 'failed' || state === 'canceled') && onRetry && (
            <button type="button" className="btn small" disabled={disabled} onClick={onRetry}>
              Retry
            </button>
          )}
        </div>
      )}
      {state === 'running' && (
        <StepProgress
          label={name}
          progress={progress}
          showStep={!!title}
          cancelQuestion={onCancel ? (cancelQuestion ?? 'Stop?') : undefined}
          cancelDisabled={disabled}
          onCancel={onCancel}
        />
      )}
      {state === 'failed' && error && <p className="small danger-text job-error">{error}</p>}
    </div>
  )
}

/** Run time of a finished job as m:ss, or undefined while it runs. */
function runTime(j: Job): string | undefined {
  if (!j.started_at || !j.finished_at) return undefined
  return eta((Date.parse(j.finished_at) - Date.parse(j.started_at)) / 1000)
}

/**
 * A job of the jobs list with its node actions: Cancel while it waits or runs, Retry after a
 * failure or a cancel. Without "manage" on the node the row has no buttons.
 * A recording job has its own row: Stop, and no Retry. An update of Knoll opens its progress view.
 */
export function JobItem({ nodeRef, nodeName, job: j, manage }: { nodeRef: string; nodeName?: string; job: Job; manage: boolean }) {
  const all = useJobs()
  if (j.kind === 'recording') return <RecordingJobItem nodeRef={nodeRef} job={j} />
  const may = (a: JobAction) => !!all && manage && !!j.actions?.includes(a)
  return (
    <>
      <JobRow
        title={j.title}
        state={j.state}
        progress={j.progress}
        error={j.error}
        duration={runTime(j)}
        cancelQuestion={`Stop ${j.title.toLowerCase()}?`}
        onCancel={may('cancel') ? () => void all!.cancel(nodeRef, j.id) : undefined}
        onRetry={may('retry') ? () => void all!.retry(nodeRef, j.id) : undefined}
      />
      {/* An app update that failed: which step failed, and the rollback steps after it. */}
      {j.kind === 'app_update' && j.state === 'failed' && j.progress && <RunSteps progress={j.progress} />}
      {j.kind === 'app_update' && nodeName && (
        <button
          type="button"
          className="btn small ghost job-progress-link"
          onClick={() => openUpgradeView({ name: nodeName ?? nodeRef, to: j.target, follow: { kind: 'job', ref: nodeRef, jobId: j.id } })}
        >
          {j.state === 'running' || j.state === 'queued' ? 'Show progress' : 'Show steps'}
        </button>
      )}
      {j.kind === 'den_clone' && j.state === 'done' && <OpenClone nodeRef={nodeRef} cloneId={j.target} />}
      {all?.actionError?.id === j.id && <ErrorNote error={all.actionError.error} />}
    </>
  )
}

/** Opens the clone of a done den_clone job. The job names the clone, not its node: the den list finds it. */
function OpenClone({ nodeRef, cloneId }: { nodeRef: string; cloneId: string }) {
  const { client } = useApp()
  const [, navigate] = useLocation()
  const [error, setError] = useState<unknown>(null)
  const open = async () => {
    setError(null)
    try {
      const list = await client.allDens()
      const e = list.dens?.find((x) => x.den.id === cloneId)
      if (!e) throw new Error('The clone is gone: someone deleted it.')
      navigate(denHref(e.node_ref || nodeRef, cloneId))
    } catch (err) {
      setError(err)
    }
  }
  return (
    <>
      <button type="button" className="btn small ghost job-progress-link" onClick={() => void open()}>
        Open clone
      </button>
      <ErrorNote error={error} />
    </>
  )
}
