import { useState } from 'react'
import type { Progress } from '../../api/types'
import { overallPercent, progressNumbers, segmentFill, segmentTip } from './format'
import { CheckGlyph, CrossGlyph } from './icons'

interface Props {
  /** Name of the running action, for example "Installing". */
  label: string
  progress?: Progress
  /** Question of the inline confirm, for example "Stop install?". Absent: no cancel button. */
  cancelQuestion?: string
  cancelDisabled?: boolean
  onCancel?: () => void
  /** Show progress.step as its own line above the numbers (jobs). */
  showStep?: boolean
}

/** Progress of a long action: one segment for each step, the step text when asked, and one line of numbers. */
export function StepProgress({ label, progress, cancelQuestion, cancelDisabled, onCancel, showStep }: Props) {
  const [confirm, setConfirm] = useState(false)
  const steps = progress?.steps ?? []
  const pct = progress ? overallPercent(progress) : undefined
  const stepText = showStep ? progress?.step : undefined
  const numbers = progress ? progressNumbers(progress, !stepText) : ''
  const current = progress?.step || label

  return (
    <div className="step-progress" data-testid="engine-progress">
      <div className="step-progress-row">
        <div
          className={steps.length ? 'seg-bar' : pct === undefined ? 'meter indeterminate' : 'meter'}
          role="progressbar"
          aria-label={label}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
          aria-valuetext={current}
        >
          {steps.length > 0 ? (
            steps.map((s) => (
              <span
                key={s.id}
                className={`seg seg-${s.state}${s.bytes_total ? ' seg-download' : ''}`}
                style={{ width: `${s.weight}%` }}
                data-step={s.id}
                data-tip={segmentTip(s)}
                tabIndex={0}
                aria-label={segmentTip(s)}
              >
                <span className="seg-fill" style={{ width: `${segmentFill(s)}%` }} />
                {s.state === 'done' && (
                  <span className="seg-mark">
                    <CheckGlyph size={9} />
                  </span>
                )}
              </span>
            ))
          ) : (
            <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
          )}
        </div>
        {cancelQuestion && !confirm && (
          <button
            type="button"
            className="btn ghost icon small engine-cancel"
            aria-label="Cancel"
            title="Cancel"
            disabled={cancelDisabled}
            onClick={() => setConfirm(true)}
          >
            <CrossGlyph size={14} />
          </button>
        )}
      </div>
      {stepText && <div className="small step-line">{stepText}</div>}
      <div className="step-progress-foot small">
        <span className="muted mono step-numbers" data-testid="engine-progress-numbers" aria-live="polite">
          {numbers}
        </span>
        {cancelQuestion && confirm && (
          <span className="inline-confirm" role="group" aria-label={cancelQuestion}>
            <span>{cancelQuestion}</span>
            <button
              type="button"
              className="btn small danger"
              disabled={cancelDisabled}
              onClick={() => {
                setConfirm(false)
                onCancel?.()
              }}
            >
              Yes
            </button>
            <button type="button" className="btn small" onClick={() => setConfirm(false)}>
              No
            </button>
          </span>
        )}
      </div>
    </div>
  )
}
