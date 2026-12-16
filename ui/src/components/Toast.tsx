import { useEffect, type ReactNode } from 'react'
import { CheckGlyph, CrossGlyph } from './engine/icons'

/**
 * A short message in the bottom right corner of the page. `ok` closes itself after `autoHideMs`;
 * `error` stays until the user closes it.
 */
export function Toast({
  tone,
  children,
  onClose,
  autoHideMs = 8000,
}: {
  tone: 'ok' | 'error'
  children: ReactNode
  onClose: () => void
  autoHideMs?: number
}) {
  useEffect(() => {
    if (tone !== 'ok') return
    const t = window.setTimeout(onClose, autoHideMs)
    return () => window.clearTimeout(t)
  }, [tone, autoHideMs, onClose])
  return (
    <div className={`toast toast-${tone}`} role={tone === 'ok' ? 'status' : 'alert'} data-testid="toast">
      <span className="toast-icon" aria-hidden="true">
        {tone === 'ok' ? <CheckGlyph size={12} /> : <CrossGlyph size={12} />}
      </span>
      <div className="toast-body small">{children}</div>
      <button type="button" className="btn ghost icon small" aria-label="Close" title="Close" onClick={onClose}>
        <CrossGlyph size={14} />
      </button>
    </div>
  )
}
