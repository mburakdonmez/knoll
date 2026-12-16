import { useState } from 'react'
import { listLocalFolders, saveDialog } from '../../api/recording'
import { useApp } from '../../app-context'
import { asFolder, localMode } from '../../lib/recording'
import { Dialog } from '../Dialog'
import { FolderPicker } from './FolderPicker'

interface Ask {
  title: string
  resolve: (path: string | null) => void
}

/**
 * Asks where on this machine a file goes. The desktop app shows its native
 * save dialog; a browser on a local hub shows a folder picker over
 * /api/v1/local/folders (the file gets the default name). Render `dialog`.
 * `mode` "browser": there is no local hub, the caller saves in the browser.
 */
export function useLocalDestination() {
  const { client, me } = useApp()
  const mode = localMode(me)
  const [ask, setAsk] = useState<Ask | null>(null)
  const [dir, setDir] = useState('')

  /** The path, or null when the user cancels. */
  const choose = async (title: string, defaultName: string): Promise<string | null> => {
    if (mode === 'desktop') {
      const res = await saveDialog(client, { title, default_name: defaultName })
      if (res) return res.canceled || !res.path ? null : res.path
      // 404: the server has no desktop app; use the folder picker.
    }
    return new Promise((resolve) => {
      setDir('')
      setAsk({ title, resolve })
    })
  }

  const answer = (path: string | null) => {
    ask?.resolve(path)
    setAsk(null)
  }

  const dialog = (
    <Dialog open={ask !== null} title={ask?.title ?? ''} onClose={() => answer(null)}>
      <div className="stack">
        <FolderPicker
          scope="local"
          load={(path, signal) => listLocalFolders(client, path, signal)}
          value={dir}
          onChange={setDir}
          label="Folder on this machine"
          typed
        />
        <div className="actions">
          <button type="button" className="btn" onClick={() => answer(null)}>
            Cancel
          </button>
          <button type="button" className="btn primary" disabled={!dir} onClick={() => answer(asFolder(dir))}>
            Save here
          </button>
        </div>
      </div>
    </Dialog>
  )

  return { mode, choose, dialog }
}
