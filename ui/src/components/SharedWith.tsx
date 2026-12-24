import { useEffect, useId, useState } from 'react'
import type { NodeLink } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { relayHost } from '../lib/format'
import { linkDens } from '../lib/linkDens'
import { AddLinkDialog } from './AddLinkDialog'
import { ChangeLinkUrlDialog } from './ChangeLinkUrlDialog'
import { ConfirmDialog } from './ConfirmDialog'
import { DeletedDens } from './DeletedDens'
import { ErrorNote } from './ErrorNote'
import { LostLinks } from './LostLinks'

/** Settings → This machine: the teams this machine is shared with (node links). */
export function SharedWith() {
  const { client } = useApp()
  const id = useId()
  const links = usePoll((signal) => client.links(signal), 5000, 'links')
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<NodeLink | null>(null)
  const [moving, setMoving] = useState<NodeLink | null>(null)
  const dens = usePoll((signal) => linkDens(client, removing ? [removing] : [], signal), 0, `link-dens:${removing?.id ?? ''}`)
  const removingDens = removing ? dens.data?.[removing.id] : undefined
  const list = links.data ?? []

  // /links redirects to #shared-with: bring the section into view once it renders.
  useEffect(() => {
    if (window.location.hash === '#shared-with') document.getElementById('shared-with')?.scrollIntoView?.({ block: 'start' })
  }, [])

  return (
    <section id="shared-with" className="shared-with stack tight" aria-labelledby={id}>
      <div className="row space-between">
        <div>
          <h3 id={id} className="h4">
            Shared with
          </h3>
          <p className="muted small">Teams that can run dens on this machine.</p>
        </div>
        <button type="button" className="btn small primary" onClick={() => setAdding(true)}>
          Share this machine with a team
        </button>
      </div>
      <ErrorNote error={links.error} onRetry={links.reload} />
      {links.loading && <p className="muted small">Loading…</p>}
      {links.data && list.length === 0 && <p className="muted small">No team yet. Only you can use this machine.</p>}
      {list.length > 0 && (
        <ul className="link-list" aria-label="Teams this machine is shared with">
          {list.map((l) => (
            <li key={l.id} className="link-row">
              <span className={`status-dot ${l.connected ? 'connected' : 'closed'}`} aria-hidden="true" />
              <span className="link-team">
                <strong>{l.team_name || l.team_id}</strong>
                <span className="muted small"> · {relayHost(l.relay_url)}</span>
              </span>
              <span className="small">{l.connected ? 'Connected' : 'Not connected'}</span>
              {l.error && <span className="small danger-text">{l.error}</span>}
              <span className="spacer" />
              <button
                type="button"
                className="btn small ghost"
                aria-label={`Change the relay URL of ${l.team_name || l.team_id}`}
                onClick={() => setMoving(l)}
              >
                Change URL
              </button>
              <button
                type="button"
                className="btn small ghost danger-text"
                aria-label={`Stop sharing with ${l.team_name || l.team_id}`}
                onClick={() => setRemoving(l)}
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
      <LostLinks links={list} />

      <AddLinkDialog open={adding} onClose={() => setAdding(false)} onAdded={() => links.reload()} />
      {moving && <ChangeLinkUrlDialog link={moving} onClose={() => setMoving(null)} onChanged={() => links.reload()} />}
      <ConfirmDialog
        open={removing !== null}
        title="Stop sharing"
        confirmLabel="Stop sharing and delete its dens"
        danger
        typedConfirm={removing?.team_name || undefined}
        blocked={dens.loading ? 'Knoll counts the dens of this link' : undefined}
        onClose={() => setRemoving(null)}
        onConfirm={async () => {
          try {
            await client.removeLink(removing!.id, removingDens ?? null)
          } catch (e) {
            dens.reload() // the link can have new dens
            throw e
          }
          links.reload()
        }}
      >
        <p>
          Stop sharing this machine with <strong>{removing?.team_name}</strong> on {removing && relayHost(removing.relay_url)}?
        </p>
        <DeletedDens count={removingDens && removingDens.length} where="here" />
        <p>
          Dens of other teams and your own dens stay. If only the URL of the relay changed, use <strong>Change URL</strong> instead: it keeps the
          dens.
        </p>
      </ConfirmDialog>
    </section>
  )
}
