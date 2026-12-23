import { useEffect, useState } from 'react'
import type { RelayApi } from '../../api/relay'
import type { Progress, UpdateStatus } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { useJobs } from '../../lib/jobs'
import { runPhase, upgradePhase, type UpgradeFollow, type UpgradePhase } from '../../lib/upgrade'
import { useUpdates, versionLabel } from '../../lib/updates'
import { RunSteps } from '../UpdateRun'
import { overallPercent } from '../engine/format'
import { CheckGlyph, CrossGlyph, RefreshGlyph } from '../engine/icons'

const ENDED: readonly UpgradePhase['kind'][] = ['done', 'failed', 'rolled_back']

/**
 * The upgrade of a node or a relay: the bar and the steps of its run, the restart while it does not
 * answer, then the result. `name` is the node or the relay host. compact: the bar without the steps (a row of a list).
 */
export function UpgradeProgressBody({ name, to, phase, compact }: { name: string; to?: string; phase: UpgradePhase; compact?: boolean }) {
  const progress: Progress | undefined = phase.kind === 'waiting' ? undefined : phase.progress
  if (phase.kind === 'done' || phase.kind === 'failed' || phase.kind === 'rolled_back') {
    const ok = phase.kind === 'done'
    return (
      <div className="stack tight" data-testid="upgrade-progress" data-phase={phase.kind}>
        <div className={`update-panel update-result ${ok ? 'ok' : 'failed'}`} role={ok ? 'status' : 'alert'}>
          <div className="update-result-head">
            <span className="update-result-icon" aria-hidden="true">
              {ok ? <CheckGlyph size={12} /> : <CrossGlyph size={12} />}
            </span>
            <span className="strong update-result-text">{phase.text}</span>
          </div>
        </div>
        {progress && !compact && <RunSteps progress={progress} />}
      </div>
    )
  }
  const restarting = phase.kind === 'restarting' || !!progress?.steps?.some((s) => s.id === 'start' && s.state === 'active')
  const pct = progress ? overallPercent(progress) : undefined
  return (
    <div className="update-panel stack tight" data-testid="upgrade-progress" data-phase={phase.kind}>
      <div className="update-progress-head small">
        <span className="with-icon strong">
          <span className="spin update-icon">
            <RefreshGlyph size={14} />
          </span>
          {phase.kind === 'waiting' ? `Waiting for ${name}…` : `Upgrading ${name}${to ? ` to ${versionLabel(to)}` : ''}`}
        </span>
        {pct !== undefined && <span className="muted mono step-numbers">{Math.floor(pct)}%</span>}
      </div>
      <div
        className={pct === undefined ? 'meter indeterminate' : 'meter'}
        role="progressbar"
        aria-label={`Upgrade of ${name}`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
        aria-valuetext={progress?.step || undefined}
      >
        <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
      </div>
      {progress && !compact && <RunSteps progress={progress} />}
      {progress?.step && compact && <span className="muted small">{progress.step}</span>}
      {restarting && (
        <p className="small update-offline with-icon" role="status" data-testid="upgrade-restarting">
          Restarting {name}…
        </p>
      )}
    </div>
  )
}

/** Follows an upgrade until it ends: the job of a node, the run of the relay host, or the update of this app. */
export function UpgradeProgress({ name, to, follow }: { name: string; to?: string; follow: UpgradeFollow }) {
  if (follow.kind === 'job') return <JobProgress name={name} to={to} nodeRef={follow.ref} jobId={follow.jobId} />
  if (follow.kind === 'relay') return <RelayProgress name={name} to={to} api={follow.api} jobId={follow.jobId} />
  return <LocalProgress to={to} />
}

/**
 * The app_update job of a node until it ends. The job list of the node answers through the relay; while
 * the node restarts it does not, and the view shows "Restarting". The new process shows the same job id
 * with the result of the run.
 */
function JobProgress({ name, to, nodeRef, jobId }: { name: string; to?: string; nodeRef: string; jobId: string }) {
  const { client } = useApp()
  const jobs = useJobs()
  const [ended, setEnded] = useState(false)
  // The last steps that the view saw: the new process may not list the job for a moment after its start.
  const [seen, setSeen] = useState<Progress | undefined>(undefined)
  const poll = usePoll((signal) => client.jobs(nodeRef, signal), ended ? 0 : 1000, `upgrade:${nodeRef}:${jobId}`)
  // Until the first poll answers, the Jobs list has the job that the upgrade call returned: no false "Waiting".
  const job = (poll.data ?? jobs?.forNode(nodeRef))?.find((j) => j.id === jobId)
  const phase = upgradePhase(job, poll.error !== undefined, seen)
  if (job?.progress?.steps?.length && job.progress !== seen) setSeen(job.progress)
  if (!ended && ENDED.includes(phase.kind)) setEnded(true)
  return <UpgradeProgressBody name={name} to={to ?? job?.target} phase={phase} />
}

/** The run of the relay host in its update status; while the relay restarts, it does not answer. */
function RelayProgress({ name, to, api, jobId }: { name: string; to?: string; api: RelayApi; jobId?: string }) {
  const [ended, setEnded] = useState(false)
  const [seen, setSeen] = useState<Progress | undefined>(undefined)
  const status = usePoll(
    async () => {
      try {
        return { st: await api.adminUpdate() }
      } catch {
        return { st: undefined } // the relay restarts
      }
    },
    ended ? 0 : 1500,
    `relay-upgrade:${api.relayUrl}:${jobId ?? 'run'}`,
  )
  const live = status.data?.st
  // The run of this upgrade: the job id names it; a relay without jobs has the version only.
  const mine = live?.run && (jobId ? live.run.id === jobId : !to || versionLabel(live.run.to) === versionLabel(to))
  const run = mine ? live?.run : undefined
  const phase: UpgradePhase = run
    ? runPhase(run)
    : live?.state === 'error'
      ? { kind: 'failed', text: live.error || 'The upgrade failed.' }
      : live?.progress
        ? { kind: 'running', progress: live.progress }
        : status.data && !live
          ? { kind: 'restarting', progress: seen }
          : { kind: 'waiting' }
  const progress = phase.kind === 'waiting' ? undefined : phase.progress
  if (progress?.steps?.length && progress !== seen) setSeen(progress)
  if (!ended && ENDED.includes(phase.kind)) setEnded(true)
  return <UpgradeProgressBody name={name} to={to} phase={phase} />
}

/** The update of this app: its download, then the run of the updater; Knoll restarts, and the page reloads when it is back. */
function LocalProgress({ to }: { to?: string }) {
  const updates = useUpdates()
  const st = updates?.status
  const setFast = updates?.setFast
  // The first end state stays: the status goes on, for example to ready when the job that stopped the install ended.
  const [end, setEnd] = useState<UpgradePhase | null>(null)
  const ended = end !== null
  useEffect(() => {
    if (ended) return
    setFast?.(true)
    return () => setFast?.(false)
  }, [setFast, ended])
  const phase = end ?? localPhase(st, !!updates?.error, to)
  if (!ended && ENDED.includes(phase.kind)) setEnd(phase)
  return <UpgradeProgressBody name="Knoll" to={to ?? st?.latest} phase={phase} />
}

/** The phase of the update of this app from its status; down: the status does not answer (Knoll restarts). */
function localPhase(st: UpdateStatus | undefined, down: boolean, to: string | undefined): UpgradePhase {
  const run = st?.run
  if (!st || down) return { kind: 'restarting', progress: run?.progress }
  if (st.state === 'downloading') return { kind: 'running', progress: st.progress }
  if (st.state === 'installing' || run?.state === 'running') return { kind: 'running', progress: run?.progress ?? st.progress }
  // The error of this try, not the result of an older run: a download that failed, or a job that stopped the install.
  if (st.state === 'error' && st.error && st.error !== run?.result) return { kind: 'failed', text: st.error }
  if (run && (!to || versionLabel(run.to) === versionLabel(to))) return runPhase(run)
  if (st.installed) return { kind: 'done', text: st.detail || `Installed ${versionLabel(st.latest ?? '')}` }
  if (st.state === 'error') return { kind: 'failed', text: st.error || 'The update failed.' }
  return { kind: 'waiting' }
}
