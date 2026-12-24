import { useState, type ReactNode } from 'react'
import { ApiError } from '../api/client'
import type { LostLink, NodeLink } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { relayHost } from '../lib/format'
import { ConfirmDialog } from './ConfirmDialog'
import { ErrorNote } from './ErrorNote'

const LOCAL = 'local'

const count = (n: number) => (n === 1 ? '1 den' : `${n} dens`)

function status({ dens, removed_dens: removed = 0 }: LostLink): ReactNode {
  if (removed === 0) return 'Knoll keeps the dens.'
  return (
    <>
      You removed this link. The next start of Knoll deletes {removed < dens && `${removed} of `}its dens, when the engine that has their
      containers is in use{removed < dens && ', and keeps the others'}. If that engine is gone, run <code>knoll den rm --forget</code>.
    </>
  )
}

/** The dens of this machine whose link is not in config.json: what happened, and the ways out. Without such dens it shows nothing. */
export function LostLinks({ links }: { links: NodeLink[] }) {
  const { client } = useApp()
  const lost = usePoll((signal) => client.lostLinks(signal), 5000, 'lost-links')
  const [deleting, setDeleting] = useState<LostLink | null>(null)
  const [moving, setMoving] = useState<LostLink | null>(null)
  const [to, setTo] = useState('')
  const team = links.find((l) => l.id === to)
  const list = lost.data ?? []
  const closeMove = () => {
    setMoving(null)
    setTo('')
  }

  return (
    <>
      {/* An older Knoll has no such endpoint. */}
      {!(lost.error instanceof ApiError && lost.error.status === 404) && <ErrorNote error={lost.error} onRetry={lost.reload} />}
      {list.length > 0 && (
        <div className="callout warn stack tight" role="region" aria-label="Dens without a link">
          <strong>Dens without a link</strong>
          <p className="small">
            The config.json of this machine does not have the links of these dens. For example, the file was deleted or came from an older copy.
            You can use the dens on this machine, but their teams cannot. To give them back, restore the config.json that has the link. Or move or
            delete the dens.
          </p>
          <ul className="link-list" aria-label="Lost links">
            {list.map((l) => (
              <li key={l.id} className="link-row">
                <span className="link-team">
                  <strong>{count(l.dens)}</strong>
                  <span className="muted small">
                    {' '}
                    · link <code>{l.id}</code>
                  </span>
                </span>
                <span className="small">{status(l)}</span>
                <span className="spacer" />
                <button type="button" className="btn small" aria-label={`Move the dens of link ${l.id}`} onClick={() => setMoving(l)}>
                  Move…
                </button>
                <button
                  type="button"
                  className="btn small ghost danger-text"
                  aria-label={`Delete the dens of link ${l.id}`}
                  onClick={() => setDeleting(l)}
                >
                  Delete…
                </button>
              </li>
            ))}
          </ul>
        </div>
      )}

      <ConfirmDialog
        open={moving !== null}
        title="Move dens"
        confirmLabel={moving?.dens === 1 ? 'Move the den' : 'Move the dens'}
        blocked={to === '' ? 'Select where the dens go' : undefined}
        onClose={closeMove}
        onConfirm={async () => {
          await client.moveLinkDens(moving!.id, to === LOCAL ? null : to)
          lost.reload()
        }}
      >
        <p>
          Move {moving && count(moving.dens)} of the lost link <code>{moving?.id}</code>.
        </p>
        <label className="field">
          <span className="label">Move to</span>
          <select value={to} onChange={(e) => setTo(e.target.value)}>
            <option value="">Select…</option>
            {links.map((l) => (
              <option key={l.id} value={l.id}>
                {l.team_name || l.team_id} · {relayHost(l.relay_url)}
              </option>
            ))}
            <option value={LOCAL}>Only this machine</option>
          </select>
        </label>
        {team && (
          <>
            <p className="danger-text">
              <strong>The members of {team.team_name || team.team_id} can then use these dens</strong>, with all files and recordings in them.
            </p>
            <p>All these dens must be stopped before the move.</p>
          </>
        )}
        {to === LOCAL && <p>The dens become local dens. No team sees them.</p>}
        <p>
          Knoll detaches the team secrets and removes the entrances that team members made. Secret values in files and in environment
          variables stay in the dens.
        </p>
      </ConfirmDialog>

      <ConfirmDialog
        open={deleting !== null}
        title="Delete dens"
        confirmLabel={deleting?.dens === 1 ? 'Delete the den' : 'Delete the dens'}
        danger
        typedConfirm={deleting?.id}
        onClose={() => setDeleting(null)}
        onConfirm={async () => {
          try {
            await client.removeLink(deleting!.id, deleting!.den_ids ?? null)
          } catch (e) {
            const now = await client.lostLinks().catch(() => [])
            setDeleting((d) => now.find((l) => l.id === d?.id) ?? d) // the link can have new dens
            throw e
          }
          lost.reload()
        }}
      >
        <p className="danger-text">
          <strong>
            This deletes {deleting && count(deleting.dens)} of the lost link {deleting?.id}
          </strong>
          , with all files in {deleting?.dens === 1 ? 'it' : 'them'}. You cannot undo this.
        </p>
        <p>To keep the dens, use Move, or restore the config.json that has the link.</p>
      </ConfirmDialog>
    </>
  )
}
