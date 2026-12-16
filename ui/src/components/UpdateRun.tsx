import type { Progress, ProgressStep, UpdateRun } from '../api/types'
import { relativeTime } from '../lib/format'
import { activeStepPercent, runResult, versionLabel } from '../lib/updates'
import { overallPercent, progressNumbers } from './engine/format'
import { CheckGlyph, CrossGlyph, RefreshGlyph } from './engine/icons'

const STEP_STATE: Record<ProgressStep['state'], string> = {
  pending: 'waiting',
  active: 'running',
  done: 'done',
  failed: 'failed',
}

function StepIcon({ state }: { state: ProgressStep['state'] }) {
  if (state === 'done') return <CheckGlyph size={12} />
  if (state === 'failed') return <CrossGlyph size={12} />
  if (state === 'active') {
    return (
      <span className="spin update-icon">
        <RefreshGlyph size={12} />
      </span>
    )
  }
  return <span className="update-step-dot" />
}

/** The steps of an update run (or its app_update job), each with its state; the active one with its sizes or percent. */
export function RunSteps({ progress }: { progress: Progress }) {
  const steps = progress.steps ?? []
  if (steps.length === 0) return null
  return (
    <ol className="update-steps" aria-label="Update steps">
      {steps.map((s) => {
        // A download step shows its sizes while it runs; the overall percent is in the head, not here.
        const numbers = s.state !== 'active' ? '' : s.bytes_total ? progressNumbers(progress, false) : activeStepPercent(progress, s.label)
        return (
          <li key={s.id} className={`update-step step-${s.state}`} data-step={s.id} data-state={s.state}>
            <span className="update-step-icon" aria-hidden="true">
              <StepIcon state={s.state} />
            </span>
            <span className="update-step-label">{s.label}</span>
            {numbers && <span className="muted mono step-numbers">{numbers}</span>}
            <span className="sr-only">{STEP_STATE[s.state]}</span>
          </li>
        )
      })}
    </ol>
  )
}

/**
 * The updater installs: the bar, the steps and the last output line. `offline`: Knoll restarts and
 * the API does not answer. The page reloads when it is back and shows the steps it did not see.
 */
export function RunProgress({ run, offline }: { run: UpdateRun; offline?: boolean }) {
  const pct = overallPercent(run.progress)
  const last = run.log?.length ? run.log[run.log.length - 1] : ''
  return (
    <div className="update-panel stack tight" data-testid="update-run">
      <div className="update-progress-head small">
        <span className="with-icon strong">
          <span className="spin update-icon">
            <RefreshGlyph size={14} />
          </span>
          Updating to {versionLabel(run.to)}
        </span>
        {pct !== undefined && <span className="muted mono step-numbers">{Math.floor(pct)}%</span>}
      </div>
      <div
        className={pct === undefined ? 'meter indeterminate' : 'meter'}
        role="progressbar"
        aria-label="Update"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
        aria-valuetext={run.progress.step || undefined}
      >
        <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
      </div>
      <RunSteps progress={run.progress} />
      {last && (
        <p className="muted small mono update-log" title={last} data-testid="update-log">
          {last}
        </p>
      )}
      {offline && (
        <p className="small update-offline" role="status">
          Knoll restarts. The page reloads when Knoll is back.
        </p>
      )}
    </div>
  )
}

/** The end of a run: the result, what Homebrew lists after a failure, the details and a dismiss button. */
export function RunResult({ run, onDismiss }: { run: UpdateRun; onDismiss: () => void }) {
  const ok = run.state === 'succeeded'
  const brew = !!run.command && /^brew\s/.test(run.command)
  const note = brew ? brewNote(run) : ''
  return (
    <div
      className={`update-panel stack tight update-result ${ok ? 'ok' : 'failed'}`}
      role={ok ? 'status' : 'alert'}
      data-testid="update-result"
      data-state={run.state}
    >
      <div className="update-result-head">
        <span className="update-result-icon" aria-hidden="true">
          {ok ? <CheckGlyph size={12} /> : <CrossGlyph size={12} />}
        </span>
        <span className="strong update-result-text">{runResult(run)}</span>
        <span className="muted small update-result-time" title={run.finished_at}>
          {relativeTime(run.finished_at)}
        </span>
        <button type="button" className="btn ghost icon small" aria-label="Dismiss" title="Dismiss" onClick={onDismiss}>
          <CrossGlyph size={14} />
        </button>
      </div>
      {!ok && run.error && (
        <details className="update-notes">
          <summary className="small">Details</summary>
          <pre className="small update-result-error">{run.error}</pre>
        </details>
      )}
      {note && <p className="small update-result-note">{note}</p>}
    </div>
  )
}

/**
 * What Homebrew lists after a failed update. pkg_version is the version that Homebrew lists: brew can fail
 * before its install (it lists the old version) or after it (the new one).
 */
function brewNote(run: UpdateRun): string {
  const listed = run.pkg_version
  const to = versionLabel(run.to)
  const later = 'Update again when a newer version is out.'
  if (listed === undefined) return `Homebrew still lists ${to}. ${later}` // older servers
  if (listed === run.to) {
    return run.state === 'rolled_back' ? `Homebrew lists ${to}, but Knoll is back on ${versionLabel(run.from)}. ${later}` : `Homebrew lists ${to}. ${later}`
  }
  return listed === run.from
    ? `Homebrew still lists ${versionLabel(run.from)}. Update again to try once more.`
    : `Homebrew lists ${versionLabel(listed)}. Update again to try once more.`
}
