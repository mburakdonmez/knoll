import { useState, type KeyboardEvent } from 'react'
import { TAG_RE } from '../lib/rules'
import { ErrorNote } from './ErrorNote'

const MAX_TAGS = 16

interface Props {
  tags: string[]
  /** Saves the new list. Without it the chips are read only. */
  onSave?: (tags: string[]) => Promise<void>
  /** Why the tags cannot be edited, shown as a tooltip. */
  disabledReason?: string
  label: string
  /** Start in edit mode, for example in a dialog. */
  editing?: boolean
}

/** Tag chips. Edit mode: remove with ×, add with Enter or comma. */
export function TagEditor({ tags, onSave, disabledReason, label, editing: startEditing = false }: Props) {
  const [editing, setEditing] = useState(startEditing)
  const [draft, setDraft] = useState<string[]>(tags)
  const [input, setInput] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const add = () => {
    const t = input.trim().toLowerCase()
    if (!t) return true
    if (!TAG_RE.test(t)) {
      setError(new Error('A tag has 1 to 32 characters: lowercase letters, digits and "-".'))
      return false
    }
    if (draft.length >= MAX_TAGS && !draft.includes(t)) {
      setError(new Error(`At most ${MAX_TAGS} tags.`))
      return false
    }
    setError(null)
    if (!draft.includes(t)) setDraft([...draft, t])
    setInput('')
    return true
  }

  const onKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter' || e.key === ',') {
      e.preventDefault()
      add()
    } else if (e.key === 'Backspace' && !input && draft.length) {
      setDraft(draft.slice(0, -1))
    }
  }

  const save = async () => {
    if (!add() || !onSave) return
    const t = input.trim().toLowerCase()
    const next = t && !draft.includes(t) ? [...draft, t] : draft
    setBusy(true)
    setError(null)
    try {
      await onSave(next)
      setEditing(false)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  if (!editing) {
    return (
      <div className="tags" aria-label={label}>
        {tags.length ? (
          tags.map((t) => (
            <span key={t} className="chip tag">
              {t}
            </span>
          ))
        ) : (
          <span className="muted small">No tags</span>
        )}
        {(onSave || disabledReason) && (
          <button
            type="button"
            className="btn small ghost"
            disabled={!onSave}
            title={disabledReason}
            aria-label={`Edit ${label.toLowerCase()}`}
            onClick={() => {
              setDraft(tags)
              setInput('')
              setError(null)
              setEditing(true)
            }}
          >
            Edit tags
          </button>
        )}
      </div>
    )
  }

  return (
    <div className="stack tight">
      <div className="tags editing" aria-label={label}>
        {draft.map((t) => (
          <span key={t} className="chip tag">
            {t}
            <button
              type="button"
              className="chip-remove"
              aria-label={`Remove tag ${t}`}
              onClick={() => setDraft(draft.filter((x) => x !== t))}
            >
              ×
            </button>
          </span>
        ))}
        <input
          className="tag-input"
          value={input}
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={onKey}
          placeholder="add tag"
          aria-label="New tag"
          maxLength={32}
          autoFocus
          spellCheck={false}
        />
      </div>
      <ErrorNote error={error} />
      <div className="actions start">
        <button type="button" className="btn small primary" disabled={busy} onClick={() => void save()}>
          {busy ? 'Saving…' : 'Save tags'}
        </button>
        <button type="button" className="btn small" disabled={busy} onClick={() => setEditing(false)}>
          Cancel
        </button>
      </div>
    </div>
  )
}
