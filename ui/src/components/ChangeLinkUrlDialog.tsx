import { useState, type FormEvent } from 'react'
import type { NodeLink } from '../api/types'
import { useApp } from '../app-context'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'

/** Moves a link to a new URL of its relay. The link keeps its dens. */
export function ChangeLinkUrlDialog({ link, onClose, onChanged }: { link: NodeLink; onClose: () => void; onChanged: () => void }) {
  const { client } = useApp()
  const [url, setUrl] = useState(link.relay_url)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const close = () => {
    if (!busy) onClose()
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await client.setLinkUrl(link.id, url.trim())
      onChanged()
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <Dialog open title="Change relay URL" onClose={close}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">
          Use this when the relay of <strong>{link.team_name || link.team_id}</strong> has a new URL. The link and its dens stay. Knoll first
          makes sure that the new URL is the same relay and team. If it is not, nothing changes.
        </p>
        <label className="field">
          <span className="label">Relay URL</span>
          <input type="url" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://relay.example.org" required spellCheck={false} />
          <span className="help">The public URL of the relay (its --public-url).</span>
        </label>
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || url.trim() === '' || url.trim() === link.relay_url}>
            {busy ? 'Checking…' : 'Change URL'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
