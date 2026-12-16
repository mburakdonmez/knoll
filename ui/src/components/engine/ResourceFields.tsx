import type { ResourceInput, ResourceLimits } from './format'
import { KindGlyph } from './icons'

interface Props {
  value: ResourceInput
  limits: ResourceLimits
  onChange: (v: ResourceInput) => void
  /** Why the value is not valid, or null. */
  problem: string | null
  problemId: string
  disabled?: boolean
}

/** CPUs, memory and disk of the VM, prefilled with the numbers it runs with or would use. */
export function ResourceFields({ value, limits, onChange, problem, problemId, disabled }: Props) {
  const fields = [
    { key: 'cpus', kind: 'cpu', label: 'CPUs', unit: '', min: 1, max: limits.maxCpus, step: 1 },
    { key: 'memoryGb', kind: 'memory', label: 'Memory', unit: 'GB', min: 1, max: limits.maxMemoryGb, step: 0.1 },
    { key: 'diskGb', kind: 'disk', label: 'Disk', unit: 'GB', min: limits.minDiskGb, max: limits.maxDiskGb, step: 1 },
  ] as const
  return (
    <fieldset className="engine-resources" data-testid="engine-resources" disabled={disabled}>
      <legend className="sr-only">Resources</legend>
      {fields.map((f) => (
        <label key={f.key} className="unit-field" title={f.max === undefined ? undefined : `${f.min} to ${f.max}`}>
          <span className="unit-field-label">
            <KindGlyph kind={f.kind} />
            {f.label}
          </span>
          <span className="unit-field-box">
            <input
              type="number"
              inputMode="decimal"
              aria-label={f.unit ? `${f.label} (${f.unit})` : f.label}
              min={f.min}
              max={f.max}
              step={f.step}
              value={value[f.key]}
              aria-invalid={problem ? true : undefined}
              aria-describedby={problem ? problemId : undefined}
              onChange={(ev) => onChange({ ...value, [f.key]: ev.target.value })}
            />
            {f.unit && (
              <span className="unit" aria-hidden="true">
                {f.unit}
              </span>
            )}
          </span>
        </label>
      ))}
      {problem && (
        <p id={problemId} className="field-problem small" role="status">
          {problem}
        </p>
      )}
    </fieldset>
  )
}
