import { useState } from 'react'
import {
  listLocalFolders,
  listRecordFolders,
  makeRecordFolder,
  saveDialog,
  startLocalRecording,
  startRecording,
} from '../../api/recording'
import type { Den, RecordFormat, RecordOptions } from '../../api/types'
import { RECORD_FPS_DEFAULT, RECORD_FPS_MAX } from '../../api/types'
import { useApp } from '../../app-context'
import { startBrowserRecording } from '../../lib/browserRecordings'
import { useJobs } from '../../lib/jobs'
import { asFolder, localMode, NAME_PLACEHOLDER, stampName } from '../../lib/recording'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { FolderPicker } from './FolderPicker'

type Where = 'node' | 'local'

const SCALES = [1, 0.75, 0.5]

/** Size of the video, as the node computes it (internal/recording OutputSize): each side scaled, even, at least 2. */
function outputSize(width: number, height: number, scale: number): [number, number] {
  const even = (v: number) => Math.max(2, Math.floor(Math.trunc(v) / 2) * 2)
  return [even(width * scale), even(height * scale)]
}

/** "75 % (960×600)", or "75 %" without the display size. */
function scaleLabel(scale: number, display: Den['display']): string {
  const pct = `${Math.round(scale * 100)} %`
  if (!display) return pct
  const [w, h] = outputSize(display.width, display.height, scale)
  return `${pct} (${w}×${h})`
}

const MIB = 1024 * 1024

interface Props {
  open: boolean
  nodeRef: string
  den: Den
  onClose: () => void
  /** After a start; the page reloads its recordings. */
  onStarted?: () => void
}

/** The options of a new recording, then Start: on the node, on this machine (local hub) or in this browser. */
export function RecordDialog({ open, onClose, ...rest }: Props) {
  return (
    <Dialog open={open} title="Record the display" onClose={onClose}>
      {open && <RecordForm onClose={onClose} {...rest} />}
    </Dialog>
  )
}

/** A whole number from a field, or null for an empty field; NaN for text that is not one. */
function whole(v: string): number | null {
  const s = v.trim()
  if (!s) return null
  const n = Number(s)
  return Number.isFinite(n) && n > 0 ? n : NaN
}

function RecordForm({ nodeRef, den, onClose, onStarted }: Omit<Props, 'open'>) {
  const { client, me } = useApp()
  const jobs = useJobs()
  const mode = localMode(me)
  const [where, setWhere] = useState<Where>('node')
  const [nodeDir, setNodeDir] = useState('')
  const [name, setName] = useState('')
  const [localDir, setLocalDir] = useState('')
  const [localFile, setLocalFile] = useState('')
  // The desktop app answered 404 on the save dialog: use the folder picker.
  const [noDialog, setNoDialog] = useState(false)
  const [format, setFormat] = useState<RecordFormat>('mp4')
  const [fps, setFps] = useState(String(RECORD_FPS_DEFAULT))
  const [scale, setScale] = useState<number>(1)
  const [maxMin, setMaxMin] = useState('')
  const [maxMb, setMaxMb] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const fpsN = Number(fps)
  const fpsOk = Number.isInteger(fpsN) && fpsN >= 1 && fpsN <= RECORD_FPS_MAX
  const minutes = whole(maxMin)
  const megabytes = whole(maxMb)
  const problem = !fpsOk
    ? `Set a frame rate from 1 to ${RECORD_FPS_MAX}.`
    : Number.isNaN(minutes)
      ? 'Set the maximum duration in minutes, or leave it empty.'
      : Number.isNaN(megabytes)
        ? 'Set the maximum size in MB, or leave it empty.'
        : null
  const picker = mode === 'hub' || (mode === 'desktop' && noDialog)

  const options = (): RecordOptions => {
    const o: RecordOptions = { format, fps: fpsN, scale }
    if (minutes) o.max_duration_sec = Math.round(minutes * 60)
    if (megabytes) o.max_bytes = Math.round(megabytes * MIB)
    return o
  }

  const chooseFile = async () => {
    setError(null)
    try {
      const res = await saveDialog(client, { title: 'Save recording', default_name: `${stampName(den.name)}.${format}` })
      if (res === null) setNoDialog(true)
      else if (!res.canceled && res.path) setLocalFile(res.path)
    } catch (err) {
      setError(err)
    }
  }

  const start = async () => {
    if (problem) return
    setBusy(true)
    setError(null)
    try {
      if (where === 'node') {
        await startRecording(client, nodeRef, den.id, { ...options(), dir: nodeDir || undefined, name: name.trim() || undefined })
        jobs?.reload()
      } else if (mode === 'browser') {
        const file = `${stampName(den.name)}.${format}`
        const rec = await startBrowserRecording(client, { nodeRef, denId: den.id, denName: den.name }, options(), file)
        if (!rec) {
          setBusy(false)
          return
        }
      } else {
        const path = picker ? (localDir ? asFolder(localDir) : undefined) : localFile || undefined
        await startLocalRecording(client, { node: nodeRef, den: den.id, ...options(), path })
        jobs?.reloadLocal()
      }
      onStarted?.()
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  const localLabel = mode === 'browser' ? 'In this browser' : 'On this machine'
  const hint =
    where === 'node'
      ? 'Keeps running when you log out or close Knoll.'
      : mode === 'browser'
        ? 'Keep this tab open.'
        : 'Needs this machine on.'

  return (
    <form
      className="stack record-form"
      onSubmit={(e) => {
        e.preventDefault()
        void start()
      }}
    >
      <div className="field">
        <span className="label" id="record-where">
          Where
        </span>
        <div className="segmented" role="radiogroup" aria-labelledby="record-where">
          {(['node', 'local'] as const).map((w) => (
            <button
              key={w}
              type="button"
              role="radio"
              aria-checked={where === w}
              className={where === w ? 'active' : undefined}
              onClick={() => setWhere(w)}
            >
              {w === 'node' ? 'On the node' : localLabel}
            </button>
          ))}
        </div>
        <span className="muted small">{hint}</span>
      </div>

      {where === 'node' && (
        <>
          <FolderPicker
            scope={`node:${nodeRef}:${den.id}`}
            load={(path, signal) => listRecordFolders(client, nodeRef, den.id, path, signal)}
            mkdir={(path) => makeRecordFolder(client, nodeRef, den.id, path)}
            value={nodeDir}
            onChange={setNodeDir}
            label="Folder on the node"
          />
          <label className="field">
            <span className="label">File name</span>
            <input aria-label="File name" value={name} placeholder={NAME_PLACEHOLDER} onChange={(e) => setName(e.target.value)} spellCheck={false} />
            <span className="muted small">.{format} is added. An existing file is never replaced.</span>
          </label>
        </>
      )}

      {where === 'local' && mode === 'desktop' && !noDialog && (
        <div className="field">
          <span className="label">File</span>
          <div className="record-file">
            <span className="mono small">{localFile || 'The default folder'}</span>
            <button type="button" className="btn small" onClick={() => void chooseFile()}>
              Choose…
            </button>
          </div>
        </div>
      )}
      {where === 'local' && picker && (
        <FolderPicker
          scope="local"
          load={(path, signal) => listLocalFolders(client, path, signal)}
          value={localDir}
          onChange={setLocalDir}
          label="Folder on this machine"
          typed
        />
      )}
      {where === 'local' && mode === 'browser' && (
        <p className="muted small">The browser asks where to save the file, or downloads it when you stop.</p>
      )}

      <div className="row record-options">
        <label className="field">
          <span className="label">Format</span>
          <select value={format} onChange={(e) => setFormat(e.target.value as RecordFormat)}>
            <option value="mp4">MP4</option>
            <option value="webm">WebM</option>
          </select>
        </label>
        <label className="field">
          <span className="label">Frame rate</span>
          <input type="number" min={1} max={RECORD_FPS_MAX} inputMode="numeric" value={fps} onChange={(e) => setFps(e.target.value)} />
        </label>
        <label className="field">
          <span className="label" id="record-scale-label">
            Resolution scale
          </span>
          <select
            aria-labelledby="record-scale-label"
            aria-describedby="record-scale-help"
            value={scale}
            onChange={(e) => setScale(Number(e.target.value))}
          >
            {SCALES.map((s) => (
              <option key={s} value={s}>
                {scaleLabel(s, den.display)}
              </option>
            ))}
          </select>
          <span className="help" id="record-scale-help">
            Smaller video: smaller file, less CPU.
          </span>
        </label>
        <label className="field">
          <span className="label">Max duration (min)</span>
          <input type="number" min={1} inputMode="numeric" placeholder="No limit" value={maxMin} onChange={(e) => setMaxMin(e.target.value)} />
        </label>
        <label className="field">
          <span className="label">Max size (MB)</span>
          <input type="number" min={1} inputMode="numeric" placeholder="No limit" value={maxMb} onChange={(e) => setMaxMb(e.target.value)} />
        </label>
      </div>
      <p className="muted small">No audio: the desktop has no audio source.</p>
      {problem && <p className="small danger-text">{problem}</p>}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || !!problem}>
          {busy ? 'Starting…' : 'Start recording'}
        </button>
      </div>
    </form>
  )
}
