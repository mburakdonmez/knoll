import { explainError } from '../../../lib/errors'
import { fileSize } from './format'
import type { UploadItem } from './useUploads'

interface UploadTrayProps {
  items: UploadItem[]
  onCancel: (id: number) => void
  onCancelAll: () => void
  onClear: () => void
}

const STATE_TEXT: Record<UploadItem['state'], string> = {
  queued: 'Waiting',
  running: '',
  done: 'Done',
  failed: 'Failed',
  canceled: 'Canceled',
}

/** Progress of the uploads: one summary bar and one row for each file. */
export function UploadTray({ items, onCancel, onCancelAll, onClear }: UploadTrayProps) {
  if (items.length === 0) return null
  const total = items.reduce((n, it) => n + it.size, 0)
  const loaded = items.reduce((n, it) => n + (it.state === 'done' ? it.size : it.loaded), 0)
  const done = items.filter((it) => it.state === 'done').length
  const failed = items.filter((it) => it.state === 'failed').length
  const active = items.some((it) => it.state === 'queued' || it.state === 'running')
  const pct = total > 0 ? (loaded / total) * 100 : active ? 0 : 100

  return (
    <section className="fb-uploads card" aria-label="Uploads" data-testid="fb-uploads">
      <div className="fb-uploads-head">
        <strong className="small" data-testid="fb-uploads-summary">
          {done} of {items.length} uploaded{failed > 0 && `, ${failed} failed`} · {fileSize(loaded)} of {fileSize(total)}
        </strong>
        <span className="spacer" />
        {active ? (
          <button type="button" className="btn ghost small" onClick={onCancelAll}>
            Cancel all
          </button>
        ) : (
          <button type="button" className="btn ghost small" onClick={onClear}>
            Clear
          </button>
        )}
      </div>
      <Bar label="All uploads" pct={pct} />
      <ul className="fb-upload-list">
        {items.map((it) => {
          const p = it.size > 0 ? (it.loaded / it.size) * 100 : it.state === 'done' ? 100 : 0
          return (
            <li key={it.id} className={`fb-upload ${it.state}`} data-state={it.state} data-path={it.path}>
              <span className="fb-upload-name mono" title={it.path}>
                {it.path}
              </span>
              {it.state === 'running' ? <Bar label={`Upload of ${it.path}`} pct={p} /> : <span className="fb-upload-state small">{STATE_TEXT[it.state]}</span>}
              <span className="muted small fb-upload-size">{fileSize(it.size)}</span>
              {(it.state === 'queued' || it.state === 'running') && (
                <button type="button" className="btn ghost small icon fb-upload-cancel" aria-label={`Cancel upload of ${it.path}`} title="Cancel" onClick={() => onCancel(it.id)}>
                  ×
                </button>
              )}
              {it.state === 'failed' && (
                <span className="danger-text small fb-upload-error" title={explainError(it.error).detail}>
                  {explainError(it.error).title}
                </span>
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

function Bar({ label, pct }: { label: string; pct: number }) {
  return (
    <div className="meter mini fb-progress" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}>
      <span style={{ width: `${pct}%` }} />
    </div>
  )
}
