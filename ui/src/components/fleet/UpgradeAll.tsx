import { useState } from 'react'
import type { UpgradeAll, UpgradeAllTarget } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { hubHasFeature } from '../../lib/features'
import { versionLabel } from '../../lib/updates'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { ArrowUpIcon } from '../Icons'
import { UpgradeProgress, UpgradeProgressBody } from './UpgradeProgress'

/** The parts of the run, in order: the nodes, then the relay hosts and the nodes that restart a relay, then this machine. */
const PHASES = ['Nodes, three at a time', 'Relay hosts, one at a time', 'This machine, last']

function count(run: UpgradeAll, state: UpgradeAllTarget['state']): number {
  return run.targets.filter((t) => t.state === state).length
}

/** "Upgraded 4 · Skipped 2 · Failed 1": the counts that are not zero. */
function upgradeAllSummary(run: UpgradeAll): string {
  const parts: [string, number][] = [
    ['Upgraded', count(run, 'done')],
    ['Running', count(run, 'running')],
    ['Waiting', count(run, 'pending')],
    ['Failed', count(run, 'failed')],
    ['Canceled', count(run, 'canceled')],
    ['Skipped', count(run, 'skipped')],
  ]
  return parts
    .filter(([, n]) => n > 0)
    .map(([label, n]) => `${label} ${n}`)
    .join(' · ')
}

/**
 * Upgrade all (Settings → Updates): every node and relay host that the user may upgrade, then this machine.
 * It shows the last run when there is one: the hub keeps it while this machine restarts.
 */
export function UpgradeAllButton() {
  const { client, me } = useApp()
  // plan: a new upgrade of all (or the one that runs); last: the summary of the last run.
  const [open, setOpen] = useState<'plan' | 'last' | null>(null)
  const on = hubHasFeature(me, 'upgrade_all')
  const last = usePoll((signal) => (on ? client.upgradeAllRun(signal).catch(() => null) : Promise.resolve(null)), on && open === null ? 10_000 : 0, `upgrade-all-last:${on}`)
  if (!on) return null
  const run = last.data
  return (
    <>
      {run && run.state !== 'running' && (
        <button type="button" className="btn small ghost" data-testid="upgrade-all-last" onClick={() => setOpen('last')}>
          Last upgrade of all: {upgradeAllSummary(run)}
        </button>
      )}
      <button type="button" className="btn small primary" data-testid="upgrade-all" onClick={() => setOpen('plan')}>
        <ArrowUpIcon size={12} /> {run?.state === 'running' ? 'Upgrading all…' : 'Upgrade all'}
      </button>
      {open && <UpgradeAllDialog last={open === 'last' || run?.state === 'running' ? (run ?? null) : null} onClose={() => setOpen(null)} />}
    </>
  )
}

/**
 * The upgrade of all in three steps: the plan with every target (from → to, or why it is skipped) and one
 * confirm; then a row for each target with the progress of its upgrade; then the summary, with Try again on
 * each failed target. last: the run to show (the running one, or the last one for its summary); null: a new plan.
 */
export function UpgradeAllDialog({ last, onClose }: { last: UpgradeAll | null; onClose: () => void }) {
  const { client } = useApp()
  const [run, setRun] = useState<UpgradeAll | null>(last)
  const [planning, setPlanning] = useState(!last)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const plan = usePoll((signal) => (planning ? client.upgradeAllPlan(signal) : Promise.resolve(null)), 0, `upgrade-all-plan:${planning}`)
  const running = !planning && run?.state === 'running'
  // While this machine restarts, the hub does not answer: the last run stays.
  const poll = usePoll((signal) => (running ? client.upgradeAllRun(signal) : Promise.resolve(null)), running ? 1500 : 0, `upgrade-all-run:${running}`)
  if (running && poll.data && poll.data !== run) setRun(poll.data)

  const act = async (fn: () => Promise<UpgradeAll>) => {
    setBusy(true)
    setError(null)
    try {
      setRun(await fn())
      setPlanning(false)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const shown = planning ? plan.data : run
  const pending = shown ? count(shown, 'pending') : 0
  const restarts = !!shown?.targets.some((t) => t.state === 'pending' && t.restarts_relay)
  const step = planning ? 'confirm' : running ? 'progress' : 'summary'
  return (
    <Dialog open wide title="Upgrade all" onClose={() => !busy && onClose()}>
      <div className="stack upgrade-all" data-testid="upgrade-all-dialog" data-step={step}>
        {planning && plan.loading && <p className="muted">Reading every node, relay and this machine…</p>}
        <ErrorNote error={planning ? plan.error : undefined} onRetry={plan.reload} />
        {shown && !planning && (
          <p className="strong" role="status" data-testid="upgrade-all-summary">
            {running ? 'Upgrading. ' : 'Done. '}
            {upgradeAllSummary(shown)}
          </p>
        )}
        {shown && <TargetList run={shown} step={step} busy={busy} onRetry={(id) => void act(() => client.retryUpgradeAll(id))} />}
        {planning && shown && (
          <p className="muted small">
            {pending === 0
              ? 'Nothing to upgrade.'
              : `${restarts ? 'Each relay restart drops its nodes and users for a few seconds. ' : ''}A failed target does not stop the others. A target fails while it has a job that its restart cancels. When its first refusal is more than 6 hours ago, the next try runs, and the restart cancels the job.`}
          </p>
        )}
        <ErrorNote error={error} />
        <div className="actions">
          {running && pending > 0 && (
            <button type="button" className="btn" disabled={busy} onClick={() => void act(() => client.cancelUpgradeAll())}>
              Cancel the rest
            </button>
          )}
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {planning ? 'Cancel' : 'Close'}
          </button>
          {planning && pending > 0 && (
            <button type="button" className={restarts ? 'btn danger' : 'btn primary'} disabled={busy} onClick={() => void act(() => client.startUpgradeAll())}>
              {busy ? 'Starting…' : `Upgrade ${pending}`}
            </button>
          )}
          {!planning && !running && (
            <button type="button" className="btn" disabled={busy} onClick={() => setPlanning(true)}>
              New upgrade of all
            </button>
          )}
        </div>
      </div>
    </Dialog>
  )
}

/** The targets in the order of the run, under the heading of their part. */
function TargetList({ run, step, busy, onRetry }: { run: UpgradeAll; step: string; busy: boolean; onRetry: (id: string) => void }) {
  return (
    <div className="stack tight upgrade-all-list">
      {PHASES.map((title, phase) => {
        const ts = run.targets.filter((t) => (t.kind === 'local' ? 2 : t.kind === 'relay' || t.restarts_relay ? 1 : 0) === phase)
        if (ts.length === 0) return null
        return (
          <section key={title} className="stack tight" aria-label={title}>
            <h3 className="update-section-title">{title}</h3>
            <ul className="plain-list fleet-updates">
              {ts.map((t) => (
                <TargetRow key={t.id} t={t} step={step} busy={busy} onRetry={onRetry} />
              ))}
            </ul>
          </section>
        )
      })}
    </div>
  )
}

const STATE_LABEL: Record<UpgradeAllTarget['state'], string> = {
  pending: 'Waiting',
  running: 'Upgrading',
  done: 'Upgraded',
  skipped: 'Skipped',
  failed: 'Failed',
  canceled: 'Canceled',
}

const STATE_CLASS: Partial<Record<UpgradeAllTarget['state'], string>> = {
  running: 'state-creating',
  done: 'state-running',
  failed: 'state-error',
}

function TargetRow({ t, step, busy, onRetry }: { t: UpgradeAllTarget; step: string; busy: boolean; onRetry: (id: string) => void }) {
  const versions = t.to ? `${versionLabel(t.from ?? '?')} → ${versionLabel(t.to)}` : t.from ? versionLabel(t.from) : ''
  return (
    <li className="node-meta upgrade-all-row" data-state={t.state} aria-label={t.name}>
      <span className="strong">{t.name}</span>
      {t.node && <span className="muted small">with node {t.node}</span>}
      {versions && t.state !== 'skipped' && <span className="chip version-chip">{versions}</span>}
      {(step !== 'confirm' || t.state === 'skipped') && <span className={`badge ${STATE_CLASS[t.state] ?? ''}`}>{STATE_LABEL[t.state]}</span>}
      {t.restarts_relay && t.state === 'pending' && step === 'confirm' && <span className="muted small">restarts the relay</span>}
      {t.reason && (
        <span className={`small fleet-hint ${t.state === 'failed' ? 'danger-text' : 'muted'}`} data-testid="upgrade-all-reason">
          {t.reason}
        </span>
      )}
      {step === 'summary' && (t.state === 'failed' || t.state === 'canceled') && (
        <button type="button" className="btn small" disabled={busy} onClick={() => onRetry(t.id)}>
          Try again
        </button>
      )}
      {t.state === 'running' && (
        <div className="fleet-hint">
          {t.kind === 'local' ? (
            <UpgradeProgress name={t.name} to={t.to} follow={{ kind: 'local' }} />
          ) : (
            <UpgradeProgressBody compact name={t.name} to={t.to} phase={t.progress ? { kind: 'running', progress: t.progress } : { kind: 'waiting' }} />
          )}
        </div>
      )}
    </li>
  )
}
