import { useEffect, useState } from 'react'
import type { ApiClient } from '../../../api/client'
import { fsDetail, PREVIEW_BYTES, readFile, statPath, writeFile, type FileEntry, type FsTarget } from '../../../api/fs'
import { useApp } from '../../../app-context'
import { CopyButton } from '../../../components/CopyButton'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { fileSize, looksLikeText, mimeType, previewKind } from './format'
import { CopyIcon, DownloadIcon, EditIcon } from './icons'

/** Images and PDFs above this size get no preview. */
const MAX_MEDIA_BYTES = 50 * 1024 * 1024

interface Loaded {
  kind: 'text' | 'image' | 'pdf' | 'none'
  text?: string
  url?: string
  /** The text is the first PREVIEW_BYTES of a larger file. */
  truncated?: boolean
  mtime: string
  reason?: string
}

async function loadPreview(client: ApiClient, t: FsTarget, path: string, entry: FileEntry, signal: AbortSignal): Promise<Loaded> {
  const regular = entry.type === 'file' || (entry.type === 'link' && entry.link_type === 'file')
  if (!regular) return { kind: 'none', mtime: entry.mtime, reason: 'This is not a regular file.' }
  const kind = previewKind(entry.name)
  if (kind === 'image' || kind === 'pdf') {
    if (entry.size > MAX_MEDIA_BYTES) return { kind: 'none', mtime: entry.mtime, reason: 'The file is too large to preview.' }
    const { blob, mtime } = await readFile(client, t, path, undefined, signal)
    const url = URL.createObjectURL(new Blob([blob], { type: mimeType(entry.name) }))
    return { kind, url, mtime: mtime || entry.mtime }
  }
  const { blob, mtime } = await readFile(client, t, path, PREVIEW_BYTES, signal)
  const bytes = new Uint8Array(await blob.arrayBuffer()).subarray(0, PREVIEW_BYTES)
  if (kind === 'unknown' && !looksLikeText(bytes)) return { kind: 'none', mtime: mtime || entry.mtime, reason: 'No preview for this file type.' }
  return {
    kind: 'text',
    text: new TextDecoder().decode(bytes),
    truncated: entry.size > PREVIEW_BYTES,
    mtime: mtime || entry.mtime,
  }
}

interface PreviewDialogProps {
  path: string
  /** The entry as it was when the user opened it. */
  entry: FileEntry
  target: FsTarget
  onDownload: () => void
  /** After a save: the list shows the new size and time. */
  onSaved: () => void
  onClose: () => void
}

/** Preview of a file: text (first 1 MiB), image, PDF. Small text files can be edited. Mount it only while it is open. */
export function PreviewDialog({ path, entry, target, onDownload, onSaved, onClose }: PreviewDialogProps) {
  const { client } = useApp()
  const [nonce, setNonce] = useState(0)
  const [state, setState] = useState<{ nonce: number; loaded?: Loaded; error?: unknown }>({ nonce: -1 })
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [saved, setSaved] = useState<{ text: string; mtime: string } | null>(null)
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState<unknown>(null)
  const [conflict, setConflict] = useState(false)
  const [askDiscard, setAskDiscard] = useState(false)
  const [note, setNote] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    let url = ''
    loadPreview(client, target, path, entry, ctl.signal).then(
      (loaded) => {
        url = loaded.url ?? ''
        if (ctl.signal.aborted) {
          if (url) URL.revokeObjectURL(url)
          return
        }
        setState({ nonce, loaded })
      },
      (error: unknown) => {
        if (!ctl.signal.aborted) setState({ nonce, error })
      },
    )
    return () => {
      ctl.abort()
      if (url) URL.revokeObjectURL(url)
    }
  }, [client, target, path, entry, nonce])

  const current = state.nonce === nonce ? state : { nonce }
  const loaded = current.loaded
  const text = saved?.text ?? loaded?.text ?? ''
  const mtime = saved?.mtime ?? loaded?.mtime ?? entry.mtime
  const editable = loaded?.kind === 'text' && !loaded.truncated
  const dirty = editing && draft !== text

  const save = async (ifMtime?: string) => {
    setSaving(true)
    setSaveError(null)
    setNote('')
    try {
      await writeFile(client, target, path, new Blob([draft]), ifMtime)
      const st = await statPath(client, target, path)
      setSaved({ text: draft, mtime: st.mtime })
      setConflict(false)
      setEditing(false)
      setNote('Saved.')
      onSaved()
    } catch (err) {
      if (fsDetail(err) === 'modified') setConflict(true)
      else setSaveError(err)
    } finally {
      setSaving(false)
    }
  }

  const reload = () => {
    setSaved(null)
    setConflict(false)
    setEditing(false)
    setSaveError(null)
    setNote('')
    setNonce((n) => n + 1)
  }

  const close = () => {
    if (saving) return
    if (dirty) setAskDiscard(true)
    else onClose()
  }

  return (
    <Dialog open title={entry.name} wide onClose={close}>
      <div className="stack fb-preview" data-testid="fb-preview">
        <div className="fb-preview-head">
          <code className="fb-preview-path" title={path}>
            {path}
          </code>
          <span className="muted small">{fileSize(saved ? new Blob([saved.text]).size : entry.size)}</span>
          <span className="spacer" />
          {editable && !editing && (
            <button
              type="button"
              className="btn small"
              onClick={() => {
                setDraft(text)
                setEditing(true)
                setNote('')
              }}
            >
              <EditIcon /> Edit
            </button>
          )}
          <button type="button" className="btn small" onClick={onDownload}>
            <DownloadIcon /> Download
          </button>
          <CopyButton text={path} label="Copy path" className="btn ghost small" icon={<CopyIcon />} />
        </div>

        {!loaded && !current.error && <p className="muted">Loading…</p>}
        <ErrorNote error={current.error} onRetry={reload} />

        {loaded?.kind === 'text' &&
          (editing ? (
            <textarea
              className="mono fb-editor"
              aria-label="File content"
              value={draft}
              spellCheck={false}
              autoFocus
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
                  e.preventDefault()
                  if (!saving) void save(mtime)
                }
              }}
            />
          ) : (
            <pre className="mono fb-text" tabIndex={0}>
              {text || <span className="muted">Empty file.</span>}
            </pre>
          ))}
        {loaded?.truncated && <p className="muted small">Shows the first 1 MiB. Download the file to see all of it.</p>}
        {loaded?.kind === 'image' && <img className="fb-image" src={loaded.url} alt={entry.name} />}
        {loaded?.kind === 'pdf' && <iframe className="fb-pdf" src={loaded.url} title={entry.name} />}
        {loaded?.kind === 'none' && (
          <div className="empty card">
            <p className="muted">{loaded.reason}</p>
            <button type="button" className="btn primary" onClick={onDownload}>
              <DownloadIcon /> Download
            </button>
          </div>
        )}

        {conflict && (
          <div className="callout warn" role="alert" data-testid="fb-conflict">
            <div>
              <strong>The file changed in the den.</strong> Reload it, or overwrite it with your text.
            </div>
            <div className="actions nowrap">
              <button type="button" className="btn small" onClick={reload} disabled={saving}>
                Reload
              </button>
              <button type="button" className="btn small danger" onClick={() => void save()} disabled={saving}>
                Overwrite
              </button>
            </div>
          </div>
        )}
        {askDiscard && (
          <div className="callout warn" role="alert">
            <div>Your changes are not saved.</div>
            <div className="actions nowrap">
              <button type="button" className="btn small" onClick={() => setAskDiscard(false)}>
                Keep editing
              </button>
              <button type="button" className="btn small danger" onClick={onClose}>
                Discard
              </button>
            </div>
          </div>
        )}
        <ErrorNote error={saveError} />
        {note && (
          <p className="ok-text small" role="status">
            {note}
          </p>
        )}
        {editing && (
          <div className="actions">
            <button
              type="button"
              className="btn"
              disabled={saving}
              onClick={() => {
                setEditing(false)
                setConflict(false)
                setAskDiscard(false)
              }}
            >
              Cancel
            </button>
            <button type="button" className="btn primary" disabled={saving || !dirty} onClick={() => void save(mtime)}>
              {saving ? 'Saving…' : 'Save'}
            </button>
          </div>
        )}
      </div>
    </Dialog>
  )
}
