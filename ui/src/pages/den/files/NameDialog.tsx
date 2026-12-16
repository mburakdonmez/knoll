import { useState } from 'react'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { validName } from './paths'

interface NameDialogProps {
  title: string
  label: string
  initial: string
  /** Rename: the same name does nothing, so the button stays off. */
  requireChange?: boolean
  confirmLabel: string
  /** Throw to keep the dialog open with the error. */
  onSubmit: (name: string) => Promise<void>
  onClose: () => void
}

/** Asks for one file or folder name. Mount it only while it is open. */
export function NameDialog({ title, label, initial, requireChange, confirmLabel, onSubmit, onClose }: NameDialogProps) {
  const [name, setName] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const ok = validName(name.trim()) && !(requireChange && name.trim() === initial)

  return (
    <Dialog open title={title} onClose={() => !busy && onClose()}>
      <form
        className="stack"
        data-testid="fb-name-dialog"
        onSubmit={async (e) => {
          e.preventDefault()
          if (!ok || busy) return
          setBusy(true)
          setError(null)
          try {
            await onSubmit(name.trim())
            onClose()
          } catch (err) {
            setError(err)
            setBusy(false)
          }
        }}
      >
        <label className="field">
          <span className="label">{label}</span>
          <input
            className="mono"
            value={name}
            autoFocus
            spellCheck={false}
            autoComplete="off"
            onFocus={(e) => {
              // Select the name without its extension, as file managers do.
              const dot = e.currentTarget.value.lastIndexOf('.')
              e.currentTarget.setSelectionRange(0, dot > 0 ? dot : e.currentTarget.value.length)
            }}
            onChange={(e) => setName(e.target.value)}
          />
          {name.includes('/') && <span className="help danger-text">A name cannot contain "/".</span>}
        </label>
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={!ok || busy}>
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
