import { useState, type ReactNode } from 'react'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'

interface ConfirmProps {
  open: boolean
  title: string
  children: ReactNode
  confirmLabel: string
  danger?: boolean
  onConfirm: () => Promise<void>
  onClose: () => void
  /** When set, the user must type this text before the confirm button works. */
  typedConfirm?: string
  /** When set, the confirm button stays off and shows this reason as its tooltip. */
  blocked?: string
}

export function ConfirmDialog(props: ConfirmProps) {
  const { open, title, children, confirmLabel, danger, onConfirm, onClose, typedConfirm, blocked } = props
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [typed, setTyped] = useState('')
  const typedOk = !typedConfirm || typed.trim() === typedConfirm

  const close = () => {
    if (busy) return
    setError(null)
    setTyped('')
    onClose()
  }

  return (
    <Dialog open={open} title={title} onClose={close}>
      <div className="stack">
        <div>{children}</div>
        {typedConfirm && (
          <label className="field">
            <span className="label">
              Type <code>{typedConfirm}</code> to confirm
            </span>
            <input
              className="mono"
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoComplete="off"
              spellCheck={false}
            />
          </label>
        )}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            Cancel
          </button>
          <button
            type="button"
            className={danger ? 'btn danger' : 'btn primary'}
            disabled={busy || !typedOk || !!blocked}
            title={blocked}
            onClick={async () => {
              setBusy(true)
              setError(null)
              try {
                await onConfirm()
                setBusy(false)
                setTyped('')
                onClose()
              } catch (err) {
                setBusy(false)
                setError(err)
              }
            }}
          >
            {busy ? 'Working…' : confirmLabel}
          </button>
        </div>
      </div>
    </Dialog>
  )
}
