import { useId, useState, type FormEvent } from 'react'
import { saveActivitySettings } from '../../../api/activity'
import type { ActivitySettings, ActivityStatus } from '../../../api/types'
import { useApp } from '../../../app-context'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { detailedLimitText, estimateText } from './format'

interface DialogBase {
  open: boolean
  nodeId: string
  denId: string
  status: ActivityStatus
  onClose: () => void
  onSaved: (s: ActivityStatus) => void
}

/** The strong warning before detailed mode turns on. */
export function DetailedDialog(props: DialogBase) {
  return (
    <Dialog open={props.open} title="Turn on detailed mode" onClose={props.onClose}>
      {props.open && <DetailedForm {...props} />}
    </Dialog>
  )
}

function DetailedForm({ nodeId, denId, status, onClose, onSaved }: DialogBase) {
  const { client } = useApp()
  const [clipboard, setClipboard] = useState(false)
  const [agreed, setAgreed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const estimate = estimateText(status.estimate)

  const turnOn = async () => {
    setBusy(true)
    setError(null)
    try {
      onSaved(await saveActivitySettings(client, nodeId, denId, { mode: 'detailed', clipboard_text: clipboard }))
      onClose()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack">
      <div className="callout error stack" role="alert">
        <strong>Detailed mode stores what people type in this den. Passwords are stored too.</strong>
        <ul className="activity-warn-list">
          <li>Each line typed in the terminal.</li>
          <li>Keys, clicks, scrolls and moves on the display.</li>
          <li>Clipboard events that go into the den (length and hash).</li>
          <li>Text typed through the input API.</li>
        </ul>
      </div>
      <p className="small">{estimate ?? 'Detailed mode uses more disk.'}</p>
      <p className="small">{detailedLimitText(status.settings)}</p>
      <label className="inline-field">
        <input type="checkbox" checked={clipboard} onChange={(e) => setClipboard(e.target.checked)} />
        <span>Include clipboard text</span>
      </label>
      <label className="inline-field">
        <input type="checkbox" checked={agreed} onChange={(e) => setAgreed(e.target.checked)} />
        <span>I understand that typed text and passwords are stored</span>
      </label>
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="button" className="btn danger" disabled={busy || !agreed} onClick={() => void turnOn()}>
          {busy ? 'Working…' : 'Turn on'}
        </button>
      </div>
    </div>
  )
}

const LIMITS = {
  days: { min: 1, max: 3650 },
  mb: { min: 1, max: 102400 },
}

type NumberKey = 'basic_retention_days' | 'basic_max_mb' | 'detailed_retention_days' | 'detailed_max_mb'

const FIELDS: { key: NumberKey; label: string; limit: keyof typeof LIMITS }[] = [
  { key: 'basic_retention_days', label: 'Basic: keep days', limit: 'days' },
  { key: 'basic_max_mb', label: 'Basic: max MB', limit: 'mb' },
  { key: 'detailed_retention_days', label: 'Detailed: keep days', limit: 'days' },
  { key: 'detailed_max_mb', label: 'Detailed: max MB', limit: 'mb' },
]

/** Retention days, caps and clipboard text of the log. */
export function SettingsDialog(props: DialogBase) {
  return (
    <Dialog open={props.open} title="Activity log settings" onClose={props.onClose}>
      {props.open && <SettingsForm {...props} />}
    </Dialog>
  )
}

function SettingsForm({ nodeId, denId, status, onClose, onSaved }: DialogBase) {
  const { client } = useApp()
  const id = useId()
  const [values, setValues] = useState<Record<NumberKey, string>>(() => ({
    basic_retention_days: String(status.settings.basic_retention_days),
    basic_max_mb: String(status.settings.basic_max_mb),
    detailed_retention_days: String(status.settings.detailed_retention_days),
    detailed_max_mb: String(status.settings.detailed_max_mb),
  }))
  const [clipboard, setClipboard] = useState(!!status.settings.clipboard_text)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    const req: Partial<ActivitySettings> = { clipboard_text: clipboard }
    for (const f of FIELDS) req[f.key] = Number(values[f.key])
    try {
      onSaved(await saveActivitySettings(client, nodeId, denId, req))
      onClose()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={(e) => void save(e)}>
      <div className="row activity-settings">
        {FIELDS.map((f) => (
          <label key={f.key} className="field" htmlFor={`${id}-${f.key}`}>
            <span className="label">{f.label}</span>
            <input
              id={`${id}-${f.key}`}
              type="number"
              required
              min={LIMITS[f.limit].min}
              max={LIMITS[f.limit].max}
              step={1}
              value={values[f.key]}
              onChange={(e) => setValues((v) => ({ ...v, [f.key]: e.target.value }))}
            />
          </label>
        ))}
      </div>
      <label className="inline-field">
        <input type="checkbox" checked={clipboard} onChange={(e) => setClipboard(e.target.checked)} />
        <span>Store clipboard text in detailed mode</span>
      </label>
      <p className="help">Without it, clipboard events keep only the length and the hash.</p>
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  )
}
