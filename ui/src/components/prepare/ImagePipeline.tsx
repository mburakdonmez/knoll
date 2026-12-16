import type { DenKind, Job, JobKind } from '../../api/types'
import { isActive, useJobs } from '../../lib/jobs'
import { KIND_LABEL } from '../../lib/images'
import { ErrorNote } from '../ErrorNote'
import { CloseIcon, KindIcon } from '../Icons'
import { JobRow } from '../jobs/JobRow'

const STEP_LABEL: Partial<Record<JobKind, string>> = { image_download: 'Download', image_load: 'Load', image_build: 'Build' }
type StepState = 'done' | 'active' | 'waiting' | 'failed'

function stepState(j: Job): StepState {
  if (j.state === 'done') return 'done'
  if (j.state === 'running') return 'active'
  if (j.state === 'failed' || j.state === 'canceled') return 'failed'
  return 'waiting'
}

interface Props {
  nodeRef: string
  kind: DenKind
  /** In run order: download, load; or build. */
  chain: Job[]
  /** "manage" on the node: Cancel and Retry. */
  manage: boolean
  /** Drops the failed or canceled steps from the list. Absent: no Dismiss (the node cannot, or no manage). */
  onDismiss?: () => void
}

/** One image as steps: ① Download → ② Load → Ready, or ① Build → Ready, with the bar of the active step. */
export function ImagePipeline({ nodeRef, kind, chain, manage, onDismiss }: Props) {
  const jobs = useJobs()
  const name = KIND_LABEL[kind] ?? kind
  const current = chain.find((j) => isActive(j))
  const failed = chain.find((j) => j.state === 'failed' || j.state === 'canceled')
  const ready = chain.every((j) => j.state === 'done')
  // Cancel of the first job that waits or runs: the jobs after it are canceled with it.
  const cancel = current && manage && jobs && current.actions?.includes('cancel') ? () => void jobs.cancel(nodeRef, current.id) : undefined
  const retry = failed && manage && jobs && failed.actions?.includes('retry') ? () => void jobs.retry(nodeRef, failed.id) : undefined

  return (
    <div className="pipeline" data-testid={`pipeline-${kind}`}>
      <ol className="pipe-steps" aria-label={`${name} image steps`}>
        <li className="pipe-name with-icon">
          <KindIcon kind={kind} /> {name}
        </li>
        {chain.map((j, i) => {
          const st = stepState(j)
          return (
            <li key={j.id} className={`pipe-step ${st}`} data-state={st} aria-current={st === 'active' ? 'step' : undefined}>
              <span className="pipe-mark" aria-hidden="true">
                {st === 'done' ? '✓' : st === 'failed' ? '!' : i + 1}
              </span>
              {STEP_LABEL[j.kind] ?? j.title}
              <span className="sr-only">: {j.state}</span>
            </li>
          )
        })}
        <li className={`pipe-step ${ready ? 'done' : 'waiting'}`} data-state={ready ? 'done' : 'waiting'}>
          <span className="pipe-mark" aria-hidden="true">
            {ready ? '✓' : chain.length + 1}
          </span>
          Ready
        </li>
      </ol>
      {current && (
        <JobRow
          state={current.state}
          label={`${STEP_LABEL[current.kind] ?? current.title} ${name} image`}
          progress={current.progress}
          cancelQuestion={`Stop the ${name} image? Nothing it made stays.`}
          onCancel={cancel}
        />
      )}
      {!current && failed && (
        <div className="pipe-failed">
          <span className="small danger-text">{failed.error || `${STEP_LABEL[failed.kind] ?? failed.title} was canceled.`}</span>
          {retry && (
            <button type="button" className="btn small" onClick={retry}>
              Retry
            </button>
          )}
          {onDismiss && (
            <button type="button" className="btn small ghost icon" aria-label={`Dismiss the ${name} image steps`} title="Dismiss" onClick={onDismiss}>
              <CloseIcon size={14} />
            </button>
          )}
        </div>
      )}
      {jobs?.actionError && chain.some((j) => j.id === jobs.actionError!.id) && <ErrorNote error={jobs.actionError.error} />}
    </div>
  )
}
