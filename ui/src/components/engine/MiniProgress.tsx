import type { Progress } from '../../api/types'
import { overallPercent, progressNumbers } from './format'

/** A thin bar for a table row: the numbers line shows as its tooltip. */
export function MiniProgress({ label, progress }: { label: string; progress: Progress }) {
  const pct = overallPercent(progress)
  const numbers = progressNumbers(progress)
  return (
    <div
      className={pct === undefined ? 'meter mini indeterminate' : 'meter mini'}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
      aria-valuetext={numbers || progress.step}
      title={[progress.step, numbers].filter(Boolean).join(' · ')}
    >
      <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
    </div>
  )
}
