import { useState, type FormEvent } from 'react'
import { denArchiveName, exportDenResponse, exportDenToLocal } from '../../api/denArchive'
import { saveDialog } from '../../api/recording'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { LIVE_WARNING } from '../../lib/clone'
import { isDesktopApp } from '../../lib/shell'
import { saveDownload } from './files/download'

interface Props {
  open: boolean
  den: Den
  nodeRef: string
  onClose: () => void
  /** The export ended: the text tells where the file is. */
  onExported: (notice: string) => void
}

export function ExportDenDialog({ open, den, nodeRef, onClose, onExported }: Props) {
  return (
    <Dialog open={open} title={`Export ${den.name}`} onClose={onClose}>
      {/* Mounted only while open, so every opening starts from a clean form. */}
      {open && <ExportForm den={den} nodeRef={nodeRef} onClose={onClose} onExported={onExported} />}
    </Dialog>
  )
}

function ExportForm({ den: b, nodeRef, onClose, onExported }: Omit<Props, 'open'>) {
  const { client } = useApp()
  const [live, setLive] = useState(false)
  // A stop deletes a den with Delete when stopped: Knoll always copies it while it runs.
  const temporary = !!b.delete_on_stop
  const running = b.state === 'running'
  const copyLive = running && (live || temporary)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const name = denArchiveName(b.name)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      if (isDesktopApp()) {
        // The webview cannot save a browser download: the app asks where, and its hub writes the file.
        const res = await saveDialog(client, { title: 'Export den', default_name: name })
        if (res) {
          if (res.canceled || !res.path) return
          const saved = await exportDenToLocal(client, { node: nodeRef, den: b.id, live: copyLive || undefined, path: res.path })
          onExported(`Saved: ${saved.path}`)
          onClose()
          return
        }
        // 404: no save dialog on this server; fall back to the browser download.
      }
      if (await saveDownload(name, () => exportDenResponse(client, nodeRef, b.id, copyLive))) {
        onExported(`Exported ${name}.`)
        onClose()
      }
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={(e) => void submit(e)}>
      <p>
        One archive file with the files inside and outside /home/knoll and the settings of {b.name}: kind, resources,
        display, environment, labels and port settings. Import it on any node with <strong>New den</strong>, or with{' '}
        <code>knoll den import</code>.
      </p>
      <p className="small muted" data-testid="export-note">
        The archive has no attached secrets, forwards, entrances or routes, but it has the environment and all of
        /home/knoll (keys, tokens, browser profiles): keep it private. The node copies the den to its disk first: it needs
        free disk for the image and /home/knoll.
      </p>
      {running && (
        <label className="check-row">
          <input type="checkbox" checked={copyLive} disabled={temporary || busy} onChange={(e) => setLive(e.target.checked)} />
          <span>Copy while it runs</span>
        </label>
      )}
      {running && temporary && (
        <span className="help" data-testid="export-temporary">
          {b.name} has Delete when stopped: a stop would delete it, so Knoll copies it while it runs.
        </span>
      )}
      {running && !copyLive && (
        <p data-testid="export-downtime">
          <strong>{b.name} stops for a short time while Knoll copies it, then starts again.</strong>
        </p>
      )}
      {copyLive && (
        <div className="callout warn" role="note" data-testid="export-live-warning">
          {LIVE_WARNING}
        </div>
      )}
      {busy && (
        <div className="meter-wrap" aria-live="polite" data-testid="export-progress">
          <span className="meter-label">Exporting {name}…</span>
          <div className="meter indeterminate" role="progressbar" aria-label="Export">
            <span />
          </div>
        </div>
      )}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || b.state === 'creating'}>
          {busy ? 'Exporting…' : 'Export'}
        </button>
      </div>
    </form>
  )
}
