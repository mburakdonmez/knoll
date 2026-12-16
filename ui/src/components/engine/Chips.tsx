import type { Requirement, RequirementKind } from '../../api/types'
import { CheckGlyph, CrossGlyph, KindGlyph, QuestionGlyph } from './icons'

/** What the engine needs, as chips: green when met, red when not, grey when the node cannot tell. */
export function RequirementChips({ items }: { items: Requirement[] }) {
  return (
    <ul className="req-chips" aria-label="Requirements" data-testid="engine-requirements">
      {items.map((r) => {
        const word = r.met === true ? 'met' : r.met === false ? 'not met' : 'unknown'
        return (
          <li
            key={`${r.kind}:${r.label}`}
            className={`req-chip ${r.met === true ? 'req-met' : r.met === false ? 'req-unmet' : 'req-unknown'}`}
            data-kind={r.kind}
            aria-label={`${r.label}: ${word}`}
            title={`${r.label}: ${word}`}
          >
            <KindGlyph kind={r.kind} />
            <span>{r.label}</span>
            <span className="req-state" aria-hidden="true">
              {r.met === true ? <CheckGlyph size={10} /> : r.met === false ? <CrossGlyph size={10} /> : <QuestionGlyph size={10} />}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

/** Read-only numbers, for example "12 CPUs", "15 GB", "873 GB free". */
export function FactChips({ label, items, testId }: { label: string; items: { kind: RequirementKind; label: string }[]; testId: string }) {
  return (
    <ul className="fact-chips" aria-label={label} data-testid={testId}>
      {items.map((f) => (
        <li key={f.kind + f.label} className="fact-chip">
          <KindGlyph kind={f.kind} />
          <span>{f.label}</span>
        </li>
      ))}
    </ul>
  )
}
