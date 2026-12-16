import { useState, type FormEvent } from 'react'
import { getRecordFolders, saveRecordFolders } from '../../api/recording'
import type { NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { can, notAllowed } from '../../lib/allowed'
import { hasFeature } from '../../lib/features'
import { ErrorNote } from '../ErrorNote'
import { NeedsUpgrade } from '../fleet/Upgrade'

/** Node Settings: the default recording folder and the allowed folders (GET/PUT /api/v1/record/folders). */
export function RecordFoldersSection({ node, onChanged }: { node: NodeSummary; onChanged?: () => void }) {
  const ref = node.ref || node.id
  const recordable = hasFeature(node, 'record')
  return (
    <section className="card stack" aria-label="Recording folders">
      <h2 className="h3">Recording folders</h2>
      {recordable ? (
        <FoldersEditor nodeRef={ref} editable={node.via === 'local' || can(node.allowed, 'manage')} />
      ) : (
        <NeedsUpgrade node={node} feature="record" onStarted={onChanged} />
      )}
    </section>
  )
}

function FoldersEditor({ nodeRef, editable }: { nodeRef: string; editable: boolean }) {
  const { client } = useApp()
  const folders = usePoll((signal) => getRecordFolders(client, nodeRef, signal), 0, `record-folders:${nodeRef}`)
  const [draft, setDraft] = useState<string[] | null>(null)
  const [adding, setAdding] = useState('')
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const current = folders.data?.allowed ?? []
  const list = draft ?? current
  const changed = draft !== null && draft.join('\n') !== current.join('\n')

  const add = (e: FormEvent) => {
    e.preventDefault()
    const path = adding.trim()
    if (!path) return
    if (!list.includes(path)) setDraft([...list, path])
    setAdding('')
    setSaved(false)
  }

  const save = async () => {
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      const next = await saveRecordFolders(client, nodeRef, list)
      folders.mutate(() => next)
      setDraft(null)
      setSaved(true)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  if (folders.loading) return <p className="muted small">Loading folders…</p>
  return (
    <>
      <ErrorNote error={folders.error} />
      <p className="muted small">Recordings and screenshots on the node go only into these folders and their subfolders.</p>
      {folders.data && (
        <div className="field">
          <span className="label">Default folder</span>
          <span className="mono small">{folders.data.default}</span>
          <span className="muted small">Each den writes into a subfolder with its name.</span>
        </div>
      )}
      <div className="field">
        <span className="label">Allowed folders</span>
        {list.length === 0 ? (
          <span className="muted small">No other folders.</span>
        ) : (
          <ul className="plain-list record-folders" aria-label="Allowed folders">
            {list.map((p) => (
              <li key={p}>
                <span className="mono small">{p}</span>
                {editable && (
                  <button
                    type="button"
                    className="chip-remove"
                    aria-label={`Remove ${p}`}
                    title="Remove"
                    onClick={() => {
                      setDraft(list.filter((x) => x !== p))
                      setSaved(false)
                    }}
                  >
                    ×
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
      {editable ? (
        <>
          <form className="record-folder-add" onSubmit={add}>
            <input
              className="mono"
              aria-label="Folder path"
              placeholder="/srv/recordings"
              value={adding}
              spellCheck={false}
              onChange={(e) => setAdding(e.target.value)}
            />
            <button type="submit" className="btn small" disabled={!adding.trim()}>
              Add
            </button>
          </form>
          <ErrorNote error={error} />
          <div className="actions start">
            <button type="button" className="btn primary" disabled={busy || !changed} onClick={() => void save()}>
              {busy ? 'Saving…' : 'Save'}
            </button>
            {saved && <span className="ok-text small">Saved.</span>}
          </div>
        </>
      ) : (
        <p className="muted small">{notAllowed('manage', 'node')}</p>
      )}
    </>
  )
}
