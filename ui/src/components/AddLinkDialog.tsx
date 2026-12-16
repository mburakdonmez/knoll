import { useState, type FormEvent } from 'react'
import { Link } from 'wouter'
import { RelayApi } from '../api/relay'
import type { NodeLink } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { isManager } from '../lib/allowed'
import { relayHost } from '../lib/format'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'

interface Props {
  open: boolean
  onClose: () => void
  onAdded: (l: NodeLink) => void
}

/** Links this node to a team: with a profile session, or with a pairing code (no profile needed). */
export function AddLinkDialog({ open, onClose, onAdded }: Props) {
  const { client } = useApp()
  const [mode, setMode] = useState<'profile' | 'code'>('profile')
  const profiles = usePoll((signal) => (open ? client.profiles(signal) : Promise.resolve([])), 0, `link-profiles:${open}`)
  const valid = (profiles.data ?? []).filter((p) => p.valid)
  const [profile, setProfile] = useState('')
  const chosen = profile || valid.find((p) => p.current)?.name || valid[0]?.name || ''
  const teams = usePoll(
    () => (chosen ? new RelayApi(client, '', chosen).teams() : Promise.resolve([])),
    0,
    `link-teams:${chosen}`,
  )
  const linkable = (teams.data ?? []).filter((t) => isManager(t.role))
  const [team, setTeam] = useState('')
  const chosenTeam = linkable.some((t) => t.id === team) ? team : (linkable[0]?.id ?? '')
  const [url, setUrl] = useState('')
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const close = () => {
    setError(null)
    setCode('')
    onClose()
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const l =
        mode === 'profile'
          ? await client.createLink({ profile: chosen, team: chosenTeam })
          : await client.createLink({ relay_url: url.trim(), code: code.trim() })
      onAdded(l)
      close()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} title="Share this machine with a team" onClose={close}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">
          The team can then reach this node through its relay. Dens created through a link are visible only through that
          link and here.
        </p>
        <div className="segmented" role="tablist" aria-label="How to link">
          <button
            type="button"
            role="tab"
            aria-selected={mode === 'profile'}
            className={mode === 'profile' ? 'active' : ''}
            onClick={() => setMode('profile')}
          >
            With a profile
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={mode === 'code'}
            className={mode === 'code' ? 'active' : ''}
            onClick={() => setMode('code')}
          >
            With a pairing code
          </button>
        </div>

        {mode === 'profile' ? (
          valid.length === 0 && profiles.data ? (
            <div className="callout" role="note">
              <span>
                No signed-in profile. <Link href="/profiles?add=1">Add a relay account</Link> first, or use a pairing code.
              </span>
            </div>
          ) : (
            <>
              <label className="field">
                <span className="label">Profile</span>
                <select value={chosen} onChange={(e) => setProfile(e.target.value)}>
                  {valid.map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.user.email} · {relayHost(p.relay_url)}
                    </option>
                  ))}
                </select>
              </label>
              <label className="field">
                <span className="label">Team</span>
                <select value={chosenTeam} onChange={(e) => setTeam(e.target.value)} required>
                  {teams.loading && <option value="">Loading teams…</option>}
                  {linkable.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name} ({t.role})
                    </option>
                  ))}
                </select>
                {teams.data && linkable.length === 0 && (
                  <span className="help">You are not an owner or manager of any team there. Ask for a pairing code.</span>
                )}
              </label>
              <ErrorNote error={teams.error} />
            </>
          )
        ) : (
          <>
            <label className="field">
              <span className="label">Relay URL</span>
              <input
                type="url"
                value={url}
                onChange={(e) => setUrl(e.target.value)}
                placeholder="https://relay.example.org"
                required
                spellCheck={false}
              />
            </label>
            <label className="field">
              <span className="label">Pairing code</span>
              <input
                className="mono"
                value={code}
                onChange={(e) => setCode(e.target.value.toUpperCase())}
                autoComplete="one-time-code"
                placeholder="ABCD-EFGH"
                required
                spellCheck={false}
              />
              <span className="help">A team manager creates it on the relay page under Nodes → Add a node.</span>
            </label>
          </>
        )}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || (mode === 'profile' && !chosenTeam)}>
            {busy ? 'Sharing…' : 'Share'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
