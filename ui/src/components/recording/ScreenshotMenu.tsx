import { useState } from 'react'
import { listRecordFolders, makeRecordFolder, saveLocalScreenshot, saveNodeScreenshot } from '../../api/recording'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { saveBlob } from '../../lib/format'
import { NAME_PLACEHOLDER, stampName } from '../../lib/recording'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { CameraIcon } from '../Icons'
import { Menu } from '../Menu'
import { FolderPicker } from './FolderPicker'
import { useLocalDestination } from './useLocalDestination'

interface Props {
  nodeRef: string
  den: Den
  /** The node has the record feature and the caller has "use": offer Save on node. */
  saveOnNode: boolean
  disabled?: boolean
  /** A line for the page after a copy or a save; null clears it. */
  onNotice: (text: string | null) => void
  onError: (err: unknown) => void
}

const canCopyImage = () => typeof ClipboardItem !== 'undefined' && typeof navigator.clipboard?.write === 'function'

/** Camera button: copy the display to the clipboard, save it on this machine, or save it on the node. */
export function ScreenshotMenu({ nodeRef, den, saveOnNode, disabled, onNotice, onError }: Props) {
  const { client } = useApp()
  const local = useLocalDestination()
  const [busy, setBusy] = useState(false)
  const [onNode, setOnNode] = useState(false)

  const run = async (fn: () => Promise<string | null>) => {
    setBusy(true)
    onError(null)
    onNotice(null)
    try {
      onNotice(await fn())
    } catch (err) {
      onError(err)
    } finally {
      setBusy(false)
    }
  }

  const copy = () =>
    run(async () => {
      // WebKit needs the item during the click: give it the pending PNG.
      const png = client.screenshot(nodeRef, den.id)
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': png })])
      return 'Copied to the clipboard.'
    })

  const saveHere = () =>
    run(async () => {
      const name = `${stampName(den.name)}.png`
      if (local.mode === 'browser') {
        saveBlob(await client.screenshot(nodeRef, den.id), name)
        return null
      }
      const path = await local.choose('Save screenshot', name)
      if (path === null) return null
      const saved = await saveLocalScreenshot(client, { node: nodeRef, den: den.id, path })
      return `Saved: ${saved.path}`
    })

  return (
    <>
      <Menu label={<CameraIcon />} ariaLabel="Screenshot" className="shot-menu">
        {(close) => (
          <ul className="menu-list">
            <li>
              <button
                type="button"
                className="menu-item"
                disabled={disabled || busy || !canCopyImage()}
                title={canCopyImage() ? undefined : 'This browser cannot copy images.'}
                onClick={() => {
                  close()
                  void copy()
                }}
              >
                Copy to clipboard
              </button>
            </li>
            <li>
              <button
                type="button"
                className="menu-item"
                disabled={disabled || busy}
                onClick={() => {
                  close()
                  void saveHere()
                }}
              >
                Save to this machine…
              </button>
            </li>
            {saveOnNode && (
              <li>
                <button
                  type="button"
                  className="menu-item"
                  disabled={disabled || busy}
                  onClick={() => {
                    close()
                    onNotice(null)
                    setOnNode(true)
                  }}
                >
                  Save on node…
                </button>
              </li>
            )}
          </ul>
        )}
      </Menu>
      {local.dialog}
      {onNode && (
        <NodeShotDialog
          nodeRef={nodeRef}
          den={den}
          onClose={() => setOnNode(false)}
          onSaved={(path) => {
            setOnNode(false)
            onNotice(`Saved on the node: ${path}`)
          }}
        />
      )}
    </>
  )
}

interface NodeShotProps {
  nodeRef: string
  den: Den
  onClose: () => void
  onSaved: (path: string) => void
}

/** Folder and file name on the node host, then POST .../screenshot. */
function NodeShotDialog({ nodeRef, den, onClose, onSaved }: NodeShotProps) {
  const { client } = useApp()
  const [dir, setDir] = useState('')
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const save = async () => {
    setBusy(true)
    setError(null)
    try {
      const saved = await saveNodeScreenshot(client, nodeRef, den.id, { dir: dir || undefined, name: name.trim() || undefined })
      onSaved(saved.path)
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <Dialog open title="Save screenshot on node" onClose={onClose}>
      <div className="stack">
        <FolderPicker
          scope={`node:${nodeRef}:${den.id}`}
          load={(path, signal) => listRecordFolders(client, nodeRef, den.id, path, signal)}
          mkdir={(path) => makeRecordFolder(client, nodeRef, den.id, path)}
          value={dir}
          onChange={setDir}
          label="Folder on the node"
        />
        <label className="field">
          <span className="label">File name</span>
          <input aria-label="File name" value={name} placeholder={NAME_PLACEHOLDER} onChange={(e) => setName(e.target.value)} spellCheck={false} />
          <span className="muted small">.png is added. An existing file is never replaced.</span>
        </label>
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button type="button" className="btn primary" disabled={busy} onClick={() => void save()}>
            {busy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </div>
    </Dialog>
  )
}
