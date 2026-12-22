import { useId, useState, type FormEvent } from 'react'
import { RelayApi } from '../api/relay'
import type { NodeLink, NodeLinks, NodeSummary } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { isManager } from '../lib/allowed'
import { relayHost } from '../lib/format'
import { ConfirmDialog } from './ConfirmDialog'
import { DeletedDens } from './DeletedDens'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'
import { SharedWith } from './SharedWith'

/** Node page → Settings: the teams a node is shared with, as the node cuts them for the viewer. */
export function NodeSharing({ node }: { node: NodeSummary }) {
  if (node.via === 'local') return <SharedWith />
  return <RemoteSharing node={node} />
}

function RemoteSharing({ node }: { node: NodeSummary }) {
  const { client } = useApp()
  const id = useId()
  const ref = node.ref || node.id
  const poll = usePoll((signal) => client.nodeLinks(ref, signal), node.online ? 15_000 : 0, `node-links:${ref}:${node.online}`)
  const [sharing, setSharing] = useState(false)
  const [removing, setRemoving] = useState<NodeLink | null>(null)
  const nl = poll.data
  // An older node has no such API, and an offline node does not answer: show nothing.
  if (!node.online || !nl || nl.scope === 'none') return null

  return (
    <section className="shared-with stack tight" aria-labelledby={id}>
      <div className="row space-between">
        <h3 id={id} className="h4">
          Shared with
        </h3>
        {nl.scope === 'full' && (
          <button type="button" className="btn small primary" onClick={() => setSharing(true)}>
            Share with another team
          </button>
        )}
      </div>
      {nl.scope === 'team' ? (
        <div className="chips" aria-label="Teams this node is shared with">
          <span className="chip share-chip current">Shared with this team</span>
          {nl.other_teams > 0 && (
            <span className="chip share-chip" title="Only the person who shared this node sees their names.">
              +{nl.other_teams} other {nl.other_teams === 1 ? 'team' : 'teams'}
            </span>
          )}
        </div>
      ) : (
        <ul className="link-list" aria-label="Teams this node is shared with">
          {(nl.links ?? []).map((l) => (
            <li key={l.id} className="link-row">
              <span className={`status-dot ${l.connected ? 'connected' : 'closed'}`} aria-hidden="true" />
              <span className="link-team">
                <strong>{l.team_name || l.team_id}</strong>
                <span className="muted small"> · {relayHost(l.relay_url)}</span>
              </span>
              {l.id === nl.current && <span className="chip share-chip current">This team</span>}
              <span className="spacer" />
              {l.can_remove && (
                <button
                  type="button"
                  className="btn small ghost danger-text"
                  aria-label={`Stop sharing with ${l.team_name || l.team_id}`}
                  onClick={() => setRemoving(l)}
                >
                  Remove
                </button>
              )}
            </li>
          ))}
        </ul>
      )}

      {sharing && <ShareNodeDialog node={node} links={nl} onClose={() => setSharing(false)} onShared={poll.reload} />}
      <ConfirmDialog
        open={removing !== null}
        title="Stop sharing"
        confirmLabel="Stop sharing and delete its dens"
        danger
        typedConfirm={removing?.team_name || undefined}
        onClose={() => setRemoving(null)}
        onConfirm={async () => {
          await client.unshareNode(ref, removing!.id)
          poll.reload()
        }}
      >
        <p>
          Stop sharing {node.name} with <strong>{removing?.team_name}</strong>?
        </p>
        {/* The node counts only the dens of the link that the request comes through. */}
        <DeletedDens count={removing?.id === nl.current ? node.dens.total : null} where={`on ${node.name}`} polled />
        {removing?.id === nl.current && <p>You lose access to the node through this team.</p>}
      </ConfirmDialog>
    </section>
  )
}

/** One relay account that can make a pairing code: the relay itself, or a profile on a local hub. */
interface Account {
  key: string
  label: string
  api: RelayApi
  /** Sent to the node; empty: the relay of the link the request goes through. */
  relayUrl: string
}

/** Makes a pairing code in another team with the viewer's account; the node registers with it and the viewer owns the link. */
function ShareNodeDialog({ node, links, onClose, onShared }: { node: NodeSummary; links: NodeLinks; onClose: () => void; onShared: () => void }) {
  const { client, relay, me } = useApp()
  const ref = node.ref || node.id
  const profiles = usePoll((signal) => (me.context === 'relay' ? Promise.resolve([]) : client.profiles(signal)), 0, 'share-profiles')
  const home = (profiles.data ?? []).find((p) => p.name === node.profile)?.relay_url
  const accounts: Account[] =
    me.context === 'relay' && relay
      ? [{ key: 'relay', label: relayHost(window.location.origin), api: relay, relayUrl: '' }]
      : (profiles.data ?? [])
          .filter((p) => p.valid)
          .map((p) => ({
            key: p.name,
            label: `${p.user.email} · ${relayHost(p.relay_url)}`,
            api: new RelayApi(client, '', p.name),
            relayUrl: p.relay_url === home ? '' : p.relay_url,
          }))
  const [accountKey, setAccountKey] = useState('')
  const account = accounts.find((a) => a.key === accountKey) ?? accounts.find((a) => a.key === node.profile) ?? accounts[0]
  const teams = usePoll(() => (account ? account.api.teams() : Promise.resolve([])), 0, `share-teams:${account?.key ?? ''}`)
  const taken = new Set((links.links ?? []).map((l) => l.team_id))
  const choices = (teams.data ?? []).filter((t) => isManager(t.role) && !taken.has(t.id))
  const [team, setTeam] = useState('')
  const chosen = choices.some((t) => t.id === team) ? team : (choices[0]?.id ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!account || !chosen) return
    setBusy(true)
    setError(null)
    try {
      const pairing = await account.api.createPairing(chosen)
      await client.shareNode(ref, { relay_url: account.relayUrl || undefined, code: pairing.code })
      onShared()
      onClose()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open title={`Share ${node.name}`} onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">The team can then run dens on {node.name}. You can remove it again here.</p>
        {accounts.length > 1 && (
          <label className="field">
            <span className="label">Relay account</span>
            <select value={account?.key ?? ''} onChange={(e) => setAccountKey(e.target.value)}>
              {accounts.map((a) => (
                <option key={a.key} value={a.key}>
                  {a.label}
                </option>
              ))}
            </select>
          </label>
        )}
        <label className="field">
          <span className="label">Team</span>
          <select value={chosen} onChange={(e) => setTeam(e.target.value)} required>
            {teams.loading && <option value="">Loading teams…</option>}
            {choices.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name} ({t.role})
              </option>
            ))}
          </select>
          {teams.data && choices.length === 0 && (
            <span className="help">No other team where you are an owner or manager. Sign in to another relay in Profiles to use its teams.</span>
          )}
        </label>
        <ErrorNote error={teams.error ?? error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !chosen}>
            {busy ? 'Sharing…' : 'Share'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
