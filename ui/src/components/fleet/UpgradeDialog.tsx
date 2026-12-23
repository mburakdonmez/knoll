import { useEffect, useState } from 'react'
import { upgradeRefusal, type UpgradeRefusal } from '../../api/client'
import type { Job } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { openJobsPanel, restartJobs, useJobs, waitLeft } from '../../lib/jobs'
import { onUpgrade, type UpgradeOpen, type UpgradeTarget, type UpgradeView } from '../../lib/upgrade'
import { versionLabel } from '../../lib/updates'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { UpgradeProgress } from './UpgradeProgress'

/** The one upgrade dialog of the app, for openUpgrade and openUpgradeView. Layout mounts it once. */
export function UpgradeDialogHost() {
  const [open, setOpen] = useState<{ n: number; o: UpgradeOpen } | null>(null)
  useEffect(
    () =>
      onUpgrade(
        (o) => setOpen((prev) => ({ n: (prev?.n ?? 0) + 1, o })),
        (o) => setOpen((prev) => (prev && 'button' in prev.o && 'button' in o && prev.o.button === o.button ? { n: prev.n, o } : prev)),
      ),
    [],
  )
  if (!open) return null
  return <UpgradeDialog key={open.n} open={open.o} onClose={() => setOpen(null)} />
}

/**
 * The upgrade of one target in three steps: the confirm with what restarts; when the target refuses, why and
 * what removes the reason (root access in the app, a GitHub token on that machine), then Try again; then the
 * progress until the end. The confirm follows the target of its button until the user starts the upgrade.
 */
export function UpgradeDialog({ open, onClose }: { open: UpgradeOpen; onClose: () => void }) {
  const [started, setStarted] = useState<UpgradeTarget | null>(null)
  const target = started ?? ('target' in open ? open.target : null)
  const [view, setView] = useState<UpgradeView | null>('view' in open ? open.view : null)
  const [refusal, setRefusal] = useState<UpgradeRefusal | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const name = target?.name ?? view?.name ?? ''
  // A refusal with an action that removes it: that action is the main button, Try again the second one.
  const remedy = !!refusal && !!target && !!refusal.rootSetup && !!target.setupRoot

  /** Runs before (a remedy, or nothing), then starts the upgrade; a refusal shows its reason and remedies. */
  const run = async (before?: () => Promise<unknown>) => {
    if (!target) return
    setStarted(target)
    setBusy(true)
    setError(null)
    try {
      if (before) await before()
      const { to, ...follow } = await target.start()
      setRefusal(null)
      // The target checks for the newest release first: it can install a newer version than the confirm named.
      setView({ name: target.name, from: target.from, to: to || target.to, follow })
      target.onStarted?.()
    } catch (err) {
      const r = upgradeRefusal(err)
      if (r) setRefusal(r)
      else setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open title={`Upgrade ${name}`} onClose={() => !busy && onClose()}>
      <div className="stack upgrade-dialog" data-testid="upgrade-dialog" data-step={view ? 'progress' : refusal ? 'refusal' : 'confirm'}>
        {view ? (
          <UpgradeProgress name={view.name} to={view.to} follow={view.follow} />
        ) : target && refusal ? (
          <Refusal target={target} refusal={refusal} busy={busy} onRemedy={run} />
        ) : (
          target && (
            <Confirm
              target={target}
              onShowJobs={() => {
                onClose()
                openJobsPanel()
              }}
            />
          )
        )}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {view || refusal ? 'Close' : 'Cancel'}
          </button>
          {target && !view && (
            <button
              type="button"
              className={!refusal ? (target.danger ? 'btn danger' : 'btn primary') : remedy ? 'btn' : 'btn primary'}
              disabled={busy}
              onClick={() => void run()}
            >
              {busy ? 'Working…' : refusal ? 'Try again' : target.confirmLabel}
            </button>
          )}
        </div>
      </div>
    </Dialog>
  )
}

function Confirm({ target, onShowJobs }: { target: UpgradeTarget; onShowJobs: () => void }) {
  return (
    <div className="stack tight">
      <p>
        {versionLabel(target.from ?? '?')} → <strong>{target.to ? versionLabel(target.to) : 'newest'}</strong>.
      </p>
      {target.notes.map((n) => (
        <p key={n}>{n}</p>
      ))}
      {target.jobsLoading && <p className="muted small">Knoll still reads the jobs that the restart cancels.</p>}
      {target.jobsRef && <RestartJobs nodeRef={target.jobsRef} remote={target.kind === 'node'} waitsUntil={target.waitsUntil} onShowJobs={onShowJobs} />}
    </div>
  )
}

/**
 * The jobs of the target that its restart cancels, what to do, and the limit of the wait. Nothing without such a job.
 * remote: the status comes from the node list. An older relay drops waits_until and no_restart from it, so the dialog
 * asks the node itself, one time.
 */
function RestartJobs({ nodeRef, remote, waitsUntil, onShowJobs }: { nodeRef: string; remote: boolean; waitsUntil?: string; onShowJobs: () => void }) {
  const { client } = useApp()
  const jobs = useJobs()
  const { waits, stuck } = restartJobs(jobs?.forNode(nodeRef) ?? [])
  const ask = remote && waits.length + stuck.length > 0
  const node = usePoll(async (signal) => (ask ? (await client.node(nodeRef, signal)).update : undefined), 0, `restart-jobs:${nodeRef}:${ask}`)
  if (waits.length + stuck.length === 0 || node.data?.no_restart) return null
  const left = waitLeft(node.data?.waits_until ?? waitsUntil)
  const one = waits.length === 1
  return (
    <div className="callout warn small" role="status" data-testid="upgrade-jobs">
      <div className="stack tight">
        {left === null ? (
          <span>
            <strong>The restart cancels {jobNames([...waits, ...stuck])}.</strong> The first refusal was more than 6 hours ago, so Knoll does not wait.
          </span>
        ) : (
          <>
            {waits.length > 0 && (
              <span>
                <strong>The restart cancels {jobNames(waits)}.</strong> Wait until {one ? 'the job ends' : 'the jobs end'}, or cancel {one ? 'it' : 'them'} in
                the Jobs panel. Knoll waits at most {left}. After that, the next try runs, and the restart cancels {one ? 'the job' : 'the jobs'}.
              </span>
            )}
            {stuck.length > 0 && (
              <span>
                Knoll does not wait for {jobNames(stuck)}: more than 6 hours passed. The restart cancels {stuck.length === 1 ? 'this job' : 'these jobs'}.
              </span>
            )}
          </>
        )}
        <div className="actions start">
          <button type="button" className="btn small" onClick={onShowJobs}>
            Show jobs
          </button>
        </div>
      </div>
    </div>
  )
}

/** “Build Desktop image”, “Load Desktop image” (waiting) and “Build Shell image” */
function jobNames(jobs: Job[]): string {
  const names = jobs.map((j) => `“${j.title}”${j.state === 'queued' ? ' (waiting)' : ''}`)
  const last = names.pop() ?? ''
  return names.length > 0 ? `${names.join(', ')} and ${last}` : last
}

/** Why the target refuses, and what removes the reason, when there is something. */
function Refusal({
  target,
  refusal,
  busy,
  onRemedy,
}: {
  target: UpgradeTarget
  refusal: UpgradeRefusal
  busy: boolean
  onRemedy: (before: () => Promise<unknown>) => Promise<void>
}) {
  return (
    <div className="stack tight" data-testid="upgrade-refusal">
      <div className="callout warn small" role="alert">
        <span>
          <strong>{target.name} cannot upgrade now.</strong> {refusal.reason}
        </span>
      </div>
      {refusal.needsToken && (
        <p className="muted small" data-testid="token-hint">
          {tokenHint(target)}
        </p>
      )}
      {refusal.rootSetup && target.setupRoot && (
        <div className="actions start">
          <button type="button" className="btn primary" disabled={busy} onClick={() => void onRemedy(target.setupRoot!)}>
            Set up root access
          </button>
        </div>
      )}
    </div>
  )
}

/**
 * Where the target gets a GitHub token: only on its own machine. A token never goes from this machine to
 * another one; a target that cannot read the releases upgrades with the release files of this machine.
 */
function tokenHint(target: UpgradeTarget): string {
  switch (target.kind) {
    case 'local':
      return 'Set a GitHub token in Settings → Updates, then select Try again.'
    case 'relay':
      return 'Set a GitHub token on the relay host (Settings → Updates on that machine, or KNOLL_RELEASE_TOKEN), then select Try again.'
    default:
      return `Set a GitHub token in Settings → Updates on ${target.name}, then select Try again.`
  }
}
