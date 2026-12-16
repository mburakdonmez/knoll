import { useState } from 'react'
import { useApp } from '../../../app-context'
import { chmodPath, type FileEntry, type FsTarget } from '../../../api/fs'
import { CopyButton } from '../../../components/CopyButton'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import type { FolderSize } from './FileTable'
import { fileSize, fullTime, isDirLike, owner, permString } from './format'
import { CopyIcon, SizeIcon } from './icons'

interface DetailsDialogProps {
  path: string
  entry: FileEntry
  target: FsTarget
  size: FolderSize | undefined
  onFolderSize: () => void
  /** After a mode change. */
  onChanged: () => void
  onClose: () => void
}

const TYPE_NAMES: Record<FileEntry['type'], string> = { file: 'File', dir: 'Folder', link: 'Link', other: 'Special file' }
const OWNER_BITS = [
  { bit: 0o400, label: 'r', title: 'Owner can read' },
  { bit: 0o200, label: 'w', title: 'Owner can write' },
  { bit: 0o100, label: 'x', title: '' },
]

/** Facts of one entry, its folder size and the owner permission bits. Mount it only while it is open. */
export function DetailsDialog({ path, entry, target, size, onFolderSize, onChanged, onClose }: DetailsDialogProps) {
  const { client } = useApp()
  const [mode, setMode] = useState(entry.mode)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const folder = isDirLike(entry)
  const bits = parseInt(mode, 8)

  const toggle = async (bit: number) => {
    const next = (bits ^ bit).toString(8).padStart(4, '0')
    setBusy(true)
    setError(null)
    try {
      const st = await chmodPath(client, target, { path, mode: next })
      setMode(st.mode)
      onChanged()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open title={entry.name} onClose={onClose}>
      <div className="stack" data-testid="fb-details">
        <dl className="fb-facts">
          <dt>Path</dt>
          <dd className="fb-fact-path">
            <code>{path}</code>
            <CopyButton text={path} label="Copy path" className="btn ghost small" icon={<CopyIcon />} />
          </dd>
          <dt>Type</dt>
          <dd>{TYPE_NAMES[entry.type]}</dd>
          {entry.type === 'link' && (
            <>
              <dt>Target</dt>
              <dd>
                <code>{entry.link_target}</code>
                {!entry.link_type && <span className="muted"> (broken)</span>}
              </dd>
            </>
          )}
          <dt>Size</dt>
          <dd>
            {!folder ? (
              fileSize(entry.size)
            ) : size === 'busy' ? (
              <span className="muted">Counting…</span>
            ) : size && size !== 'failed' ? (
              `${size.partial ? '≥ ' : ''}${fileSize(size.bytes)}`
            ) : (
              <button type="button" className="btn small" onClick={onFolderSize}>
                <SizeIcon /> Count
              </button>
            )}
          </dd>
          <dt>Modified</dt>
          <dd>{fullTime(entry.mtime)}</dd>
          <dt>Owner</dt>
          <dd>
            {owner(entry)} <span className="muted">
              ({entry.uid}:{entry.gid})
            </span>
          </dd>
          <dt>Mode</dt>
          <dd>
            <span className="mono">{permString(mode)}</span> <span className="muted mono">{mode}</span>
          </dd>
        </dl>
        {entry.type !== 'link' && (
          <fieldset className="fb-owner-bits" disabled={busy}>
            <legend className="label">Owner can</legend>
            {OWNER_BITS.map((b) => {
              const title = b.bit === 0o100 ? (folder ? 'Owner can open the folder' : 'Owner can run the file') : b.title
              return (
                <label key={b.label} className="inline-field" title={title}>
                  <input type="checkbox" aria-label={title} checked={(bits & b.bit) !== 0} onChange={() => void toggle(b.bit)} />
                  <span className="mono" aria-hidden="true">
                    {b.label}
                  </span>
                </label>
              )
            })}
          </fieldset>
        )}
        <ErrorNote error={error} />
      </div>
    </Dialog>
  )
}
