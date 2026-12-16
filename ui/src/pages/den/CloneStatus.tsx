import { useState } from 'react'
import { Link } from 'wouter'
import { isApiError } from '../../api/client'
import type { Den, NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { MiniProgress } from '../../components/engine/MiniProgress'
import { usePoll } from '../../hooks/usePoll'
import { denHref } from '../../lib/dens'
import { openJobsPanel, useJobs } from '../../lib/jobs'

interface Tracked {
  /** The clone id. */
  peer: string
  /** Hub ref of the node of the clone. */
  ref: string
  jobId?: string
}

/**
 * The clone of a den on its page: "Copying for clone …" with the progress and Show job while the job
 * copies the den, then Open clone when the job is done, or why the clone is gone.
 */
export function CloneStatus({ den: b, nodeRef, nodes }: { den: Den; nodeRef: string; nodes: NodeSummary[] | undefined }) {
  const { client } = useApp()
  const jobs = useJobs()
  const c = b.clone?.role === 'source' ? b.clone : undefined
  const peerNode = c?.node ? nodes?.find((n) => n.id === c.node) : undefined
  const peerRef = !c ? undefined : c.node ? peerNode && (peerNode.ref || peerNode.id) : nodeRef
  const [tracked, setTracked] = useState<Tracked | null>(null)
  if (c && peerRef && (tracked?.peer !== c.peer || tracked.ref !== peerRef)) setTracked({ peer: c.peer, ref: peerRef, jobId: c.job_id })
  const [closed, setClosed] = useState(false)
  const copying = !!c
  const peer = usePoll(
    (signal) => (tracked ? client.den(tracked.ref, tracked.peer, signal) : Promise.resolve(undefined)),
    copying ? 3000 : 0,
    `clone-peer:${tracked?.ref ?? ''}:${tracked?.peer ?? ''}:${copying}`,
  )
  const jobId = c?.job_id ?? tracked?.jobId
  const job = jobId ? jobs?.forNode(nodeRef).find((j) => j.id === jobId) : undefined
  const name = peer.data?.name

  if (copying) {
    const progress = job?.progress ?? peer.data?.progress
    return (
      <div className="callout clone-status" role="status" data-testid="clone-copying">
        <div className="stack">
          <span>
            <strong>Copying for clone {name ?? '…'}.</strong> Start, Stop and Delete wait until the copy ends.
          </span>
          {progress && <MiniProgress label={`Copying ${b.name}`} progress={progress} />}
        </div>
        <button type="button" className="btn small" onClick={openJobsPanel}>
          Show job
        </button>
      </div>
    )
  }
  if (!tracked || closed) return null
  const close = (
    <button type="button" className="btn ghost icon small" aria-label="Close" onClick={() => setClosed(true)}>
      ×
    </button>
  )
  if (peer.data && peer.data.state !== 'creating') {
    return (
      <div className="callout ok clone-status" role="status" data-testid="clone-done">
        <span>
          Clone <strong>{peer.data.name}</strong> is ready. It has no forwards, entrances, routes or secrets.
        </span>
        <Link href={denHref(tracked.ref, tracked.peer)} className="btn small">
          Open clone
        </Link>
        {close}
      </div>
    )
  }
  if (isApiError(peer.error, 'not_found') || job?.state === 'failed' || job?.state === 'canceled') {
    return (
      <div className="callout error clone-status" role="alert" data-testid="clone-gone">
        <span>
          The clone did not finish{job?.error ? `: ${job.error}` : ''}. Nothing of it stays, and {b.name} is unchanged.
        </span>
        {close}
      </div>
    )
  }
  return null
}
