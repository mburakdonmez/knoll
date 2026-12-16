import { RANGES, type RangeId } from '../../lib/metrics'

/** 1 h, 24 h, 7 d, 30 d or 1 y of history. */
export function RangePicker({ value, onChange }: { value: RangeId; onChange: (id: RangeId) => void }) {
  return (
    <div className="segmented range-picker" role="radiogroup" aria-label="Time range">
      {RANGES.map((r) => (
        <button
          key={r.id}
          type="button"
          role="radio"
          aria-checked={value === r.id}
          className={value === r.id ? 'active' : ''}
          onClick={() => onChange(r.id)}
        >
          {r.label}
        </button>
      ))}
    </div>
  )
}
