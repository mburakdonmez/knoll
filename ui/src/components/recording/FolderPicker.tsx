import { useState, type KeyboardEvent } from 'react'
import { isApiError } from '../../api/client'
import type { FolderEntry, FolderList } from '../../api/types'
import { usePoll } from '../../hooks/usePoll'
import { joinPath } from '../../lib/recording'
import { FolderIcon, NewFolderIcon, UpIcon } from '../../pages/den/files/icons'
import { ErrorNote } from '../ErrorNote'

interface FolderPickerProps {
  /** Part of the poll key, for example "node:n1:b1" or "local". */
  scope: string
  /** One page of folders; "" lists the roots. */
  load: (path: string, signal: AbortSignal) => Promise<FolderList>
  /** Makes a folder; absent: no New folder. */
  mkdir?: (path: string) => Promise<FolderEntry>
  /** The chosen folder. "" takes the default of the list. */
  value: string
  onChange: (path: string) => void
  /** Accessible name, for example "Folder on the node". */
  label: string
  /** Shows a field to type a folder path (folders on this machine). */
  typed?: boolean
}

/** Picks a folder: the roots first, then a click opens and chooses a folder. */
export function FolderPicker({ scope, load, mkdir, value, onChange, label, typed }: FolderPickerProps) {
  const [browse, setBrowse] = useState('')
  const [nonce, setNonce] = useState(0)
  const [creating, setCreating] = useState<string | null>(null)
  const [mkdirError, setMkdirError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const [goTo, setGoTo] = useState('')
  const list = usePoll(
    async (signal) => {
      const page = await load(browse, signal)
      if (browse === '' && !value && page.default) onChange(page.default)
      return page
    },
    0,
    `folders:${scope}:${browse}:${nonce}`,
  )
  const page = list.data
  // A folder that does not exist yet (the default of a den) has nothing to list.
  const missing = browse !== '' && isApiError(list.error, 'not_found')
  const entries: FolderEntry[] = browse === '' ? (page?.roots ?? []).map((r) => ({ name: r, path: r })) : (page?.folders ?? [])
  const parent = page?.parent ?? ''

  const open = (path: string) => {
    setCreating(null)
    setBrowse(path)
    onChange(path)
  }

  const up = () => {
    setCreating(null)
    setBrowse(parent)
    if (parent) onChange(parent)
  }

  const goToTyped = () => {
    if (goTo.trim()) open(goTo.trim())
  }

  // The picker sits inside the form of the record dialog. A nested <form> would
  // submit natively and reload the page, so Enter is handled on the input.
  const onEnter = (action: () => void) => (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== 'Enter') return
    e.preventDefault()
    action()
  }

  const create = async () => {
    const name = (creating ?? '').trim()
    if (!mkdir || !name || !browse) return
    setBusy(true)
    setMkdirError(null)
    try {
      const made = await mkdir(joinPath(browse, name))
      setCreating(null)
      setNonce((n) => n + 1)
      onChange(made.path)
    } catch (err) {
      setMkdirError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="folder-picker" role="group" aria-label={label}>
      <div className="folder-picker-head">
        <button type="button" className="btn ghost small icon" aria-label="Up" title="Up" disabled={browse === ''} onClick={up}>
          <UpIcon />
        </button>
        <span className="mono small folder-picker-path" title={browse}>
          {browse || 'Folders'}
        </span>
        {mkdir && browse !== '' && !missing && (
          <button type="button" className="btn ghost small" onClick={() => setCreating('')}>
            <NewFolderIcon /> New folder
          </button>
        )}
      </div>
      {typed && (
        <div className="folder-picker-new">
          <input
            aria-label="Folder path"
            placeholder="Type a folder path, for example ~/Movies"
            value={goTo}
            onChange={(e) => setGoTo(e.target.value)}
            onKeyDown={onEnter(goToTyped)}
          />
          <button type="button" className="btn small" disabled={!goTo.trim()} onClick={goToTyped}>
            Go
          </button>
        </div>
      )}
      {creating !== null && (
        <div className="folder-picker-new">
          <input
            aria-label="Name of the new folder"
            placeholder="Folder name"
            value={creating}
            autoFocus
            maxLength={255}
            onChange={(e) => setCreating(e.target.value)}
            onKeyDown={onEnter(() => void create())}
          />
          <button type="button" className="btn small primary" disabled={busy || !creating.trim()} onClick={() => void create()}>
            Create
          </button>
          <button type="button" className="btn small" onClick={() => setCreating(null)}>
            Cancel
          </button>
        </div>
      )}
      <ErrorNote error={mkdirError ?? (missing ? null : list.error)} />
      {list.loading ? (
        <p className="muted small folder-picker-note">Loading folders…</p>
      ) : missing ? (
        <p className="muted small folder-picker-note">This folder does not exist yet. Knoll makes it when it saves.</p>
      ) : entries.length === 0 ? (
        <p className="muted small folder-picker-note">No folders here.</p>
      ) : (
        <ul className="folder-list" aria-label="Folders">
          {entries.map((f) => (
            <li key={f.path}>
              <button
                type="button"
                className={f.path === value ? 'folder-item selected' : 'folder-item'}
                title={f.path}
                onClick={() => open(f.path)}
              >
                <FolderIcon />
                <span className={browse === '' ? 'mono' : undefined}>{f.name}</span>
                {f.path === page?.default && <span className="chip">Default</span>}
              </button>
            </li>
          ))}
        </ul>
      )}
      <p className="small folder-picker-value">
        Folder: <span className="mono">{value || '…'}</span>
      </p>
    </div>
  )
}
