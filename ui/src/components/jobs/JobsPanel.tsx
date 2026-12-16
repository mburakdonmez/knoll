import { isApiError } from '../../api/client'
import type { Job, Recording } from '../../api/types'
import { can } from '../../lib/allowed'
import { groupJobs, useJobs, type NodeJobs } from '../../lib/jobs'
import { ErrorNote } from '../ErrorNote'
import { CrossGlyph } from '../engine/icons'
import { JobItem } from './JobRow'
import { LocalRecordingItem } from './RecordingRow'

/** Header button: the number of running and queued jobs over every node, and the running recordings of this machine. */
export function JobsButton({ open, onToggle }: { open: boolean; onToggle: () => void }) {
  const jobs = useJobs()
  const active = jobs?.active ?? 0
  return (
    <button
      type="button"
      className={open ? 'btn small jobs-button active' : 'btn small jobs-button'}
      aria-expanded={open}
      aria-controls="jobs-panel"
      aria-label={active ? `Jobs, ${active} running or waiting` : 'Jobs'}
      title="Jobs"
      onClick={onToggle}
    >
      <span>Jobs</span>
      {active > 0 && (
        <span className="jobs-badge" data-testid="jobs-badge">
          {active}
        </span>
      )}
    </button>
  )
}

/** Right side panel: the jobs of every online node, grouped by node, and the recordings of this machine. */
export function JobsPanel({ onClose }: { onClose: () => void }) {
  const jobs = useJobs()
  if (!jobs) return null
  const groups = jobs.nodes.filter((n) => n.jobs.length > 0 || n.error)
  const local = jobs.local ?? []
  // A local hub always has the endpoint; a 404 is an older server during development.
  const localError = isApiError(jobs.localError, 'not_found') ? null : jobs.localError
  const showLocal = local.length > 0 || !!localError
  return (
    <aside id="jobs-panel" className="jobs-panel" aria-label="Jobs">
      <div className="jobs-panel-head">
        <h2 className="h3">Jobs</h2>
        <span className="spacer" />
        <button type="button" className="btn ghost icon small" aria-label="Close jobs" title="Close" onClick={onClose}>
          <CrossGlyph size={14} />
        </button>
      </div>
      {groups.length === 0 && !showLocal && (
        <p className="muted small">No jobs. Downloads, builds, runtime installs and recordings show here.</p>
      )}
      {showLocal && <LocalGroup list={local} error={localError} />}
      {groups.map((g) => (
        <NodeGroup key={g.node.ref || g.node.id} group={g} />
      ))}
    </aside>
  )
}

/** Recordings that the local hub writes on this machine: the running ones, then the 5 newest that ended. */
function LocalGroup({ list, error }: { list: Recording[]; error: unknown }) {
  const running = list.filter((r) => r.state === 'running')
  const ended = list.filter((r) => r.state !== 'running').slice(0, 5)
  const row = (r: Recording) => (
    <li key={r.id} data-recording={r.id}>
      <LocalRecordingItem rec={r} />
    </li>
  )
  return (
    <section className="jobs-group" aria-label="This machine · Local">
      <h3 className="jobs-node">This machine · Local</h3>
      <ErrorNote error={error} />
      {running.length > 0 && (
        <ul className="plain-list jobs-list" aria-label="Recordings on this machine">
          {running.map(row)}
        </ul>
      )}
      {ended.length > 0 && (
        <ul className="plain-list jobs-list" aria-label="Recent recordings on this machine">
          {ended.map(row)}
        </ul>
      )}
    </section>
  )
}

function NodeGroup({ group }: { group: NodeJobs }) {
  const ref = group.node.ref || group.node.id
  const manage = can(group.node.allowed, 'manage')
  const { running, queued, finished } = groupJobs(group.jobs)
  const row = (j: Job) => (
    <li key={j.id} data-job={j.id}>
      <JobItem nodeRef={ref} nodeName={group.node.name} job={j} manage={manage} />
    </li>
  )
  return (
    <section className="jobs-group" aria-label={group.node.name}>
      <h3 className="jobs-node">{group.node.name}</h3>
      <ErrorNote error={group.error} />
      {running.length + queued.length > 0 && (
        <ul className="plain-list jobs-list" aria-label={`Active jobs on ${group.node.name}`}>
          {running.map(row)}
          {queued.map(row)}
        </ul>
      )}
      {finished.length > 0 && (
        <ul className="plain-list jobs-list" aria-label={`Recent jobs on ${group.node.name}`}>
          {finished.map(row)}
        </ul>
      )}
    </section>
  )
}
