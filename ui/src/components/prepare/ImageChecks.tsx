import type { DenKind, ImageStatus } from '../../api/types'
import { KIND_LABEL, KINDS, sizeText } from '../../lib/images'
import { KindIcon } from '../Icons'

interface Props {
  /** The images of the runtime, for their sizes. */
  images?: ImageStatus[]
  /** Kinds that dens can use already: checked and locked. */
  ready: DenKind[]
  checked: Record<DenKind, boolean>
  onChange: (next: Record<DenKind, boolean>) => void
  disabled?: boolean
}

/** Desktop and Shell checkboxes with their download sizes. */
export function ImageChecks({ images, ready, checked, onChange, disabled }: Props) {
  return (
    <fieldset className="field" disabled={disabled}>
      <legend className="label">Images</legend>
      <div className="image-checks">
        {KINDS.map((k) => {
          const img = images?.find((i) => i.kind === k)
          const done = ready.includes(k)
          return (
            <label key={k} className={`image-check${done ? ' ready' : ''}`}>
              <input
                type="checkbox"
                checked={done || checked[k]}
                disabled={done}
                onChange={(ev) => onChange({ ...checked, [k]: ev.target.checked })}
              />
              <KindIcon kind={k} />
              <span>{KIND_LABEL[k]}</span>
              {done ? (
                <span className="badge state-running">Ready</span>
              ) : img?.download_bytes ? (
                <span className="muted small mono">{sizeText(img.download_bytes)}</span>
              ) : null}
            </label>
          )
        })}
      </div>
    </fieldset>
  )
}
