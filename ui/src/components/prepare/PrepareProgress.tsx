import type { DenKind, Job } from '../../api/types'
import type { PrepareControl } from '../../hooks/usePrepare'
import { isImageJob } from '../../lib/jobs'
import { JobItem } from '../jobs/JobRow'
import { ImagePipeline } from './ImagePipeline'

/** The jobs of the last prepare in run order: the runtime job as a row, each image as its steps. */
export function PrepareProgress({ nodeRef, prep, manage }: { nodeRef: string; prep: PrepareControl; manage: boolean }) {
  if (prep.jobs.length === 0) return null
  const images = new Map<string, Job[]>()
  for (const j of prep.jobs.filter(isImageJob)) {
    const key = `${j.engine ?? ''}/${j.target}`
    images.set(key, [...(images.get(key) ?? []), j])
  }
  return (
    <ul className="plain-list jobs-list" aria-label="Prepare jobs" data-testid="prepare-jobs">
      {prep.jobs
        .filter((j) => !isImageJob(j))
        .map((j) => (
          <li key={j.id} data-job={j.id}>
            <JobItem nodeRef={nodeRef} job={j} manage={manage} />
          </li>
        ))}
      {[...images.entries()].map(([key, chain]) => (
        <li key={key} data-job={chain[0].id}>
          <ImagePipeline nodeRef={nodeRef} kind={chain[0].target as DenKind} chain={chain} manage={manage} />
        </li>
      ))}
    </ul>
  )
}
