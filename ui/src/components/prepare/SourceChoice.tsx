import type { ImageSource, ImageStatus } from '../../api/types'
import { sourceAvailable, sourceText } from '../../lib/images'

const SOURCES: readonly ImageSource[] = ['release', 'build']

interface Props {
  /** The images to prepare: their sizes, build times and sources. */
  imgs: ImageStatus[]
  value: ImageSource
  onChange: (s: ImageSource) => void
  disabled?: boolean
}

/**
 * Download (size) or Build locally (time). When the release cannot give the images, the
 * reason shows and the user selects Build: the choice never changes by itself.
 */
export function SourceChoice({ imgs, value, onChange, disabled }: Props) {
  const releaseDetail = sourceAvailable('release', imgs)
    ? undefined
    : (imgs.find((i) => i.release_detail)?.release_detail ?? 'The release images are not available.')
  return (
    <div className="source-choice stack tight">
      <div className="segmented" role="radiogroup" aria-label="Image source">
        {SOURCES.map((s) => {
          // A source that cannot prepare the images never shows as selected.
          const on = value === s && sourceAvailable(s, imgs)
          return (
            <button
              key={s}
              type="button"
              role="radio"
              aria-checked={on}
              className={on ? 'active' : undefined}
              disabled={disabled || !sourceAvailable(s, imgs)}
              onClick={() => onChange(s)}
            >
              {sourceText(s, imgs)}
            </button>
          )
        })}
      </div>
      {releaseDetail && (
        <p className="muted small" data-testid="release-detail">
          {releaseDetail} Select Build locally to build the images on this node.
        </p>
      )}
    </div>
  )
}
