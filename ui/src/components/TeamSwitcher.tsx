import { useState, type FormEvent } from 'react'
import { useLocation } from 'wouter'
import type { RelayApi } from '../api/relay'
import type { Team } from '../api/types'
import { useApp } from '../app-context'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'
import { Menu } from './Menu'
import { plansOn } from '../lib/seats'

/** Relay context: the current team, the other teams and "Create team". */
export function TeamSwitcher() {
  const { me, relay, switchTeam } = useApp()
  const [location, navigate] = useLocation()
  const [creating, setCreating] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const teams = me.teams ?? []
  const current = me.team

  const go = async (t: Team) => {
    setError(null)
    try {
      await switchTeam(t.id)
      const tab = location.match(/^\/teams\/[^/]+\/([^/]+)/)?.[1]
      if (location.startsWith('/teams/')) navigate(`/teams/${encodeURIComponent(t.id)}/${tab ?? 'members'}`)
      else if (location.startsWith('/nodes/')) navigate('/nodes')
      else if (location.startsWith('/dens/')) navigate('/dens')
    } catch (err) {
      setError(err)
    }
  }

  return (
    <>
      <Menu
        className="team-switcher"
        ariaLabel={`Team: ${current?.name ?? 'none'}. Switch team`}
        label={
          <span className="menu-label">
            <span className="muted small">Team</span> <strong>{current?.name ?? 'No team'}</strong>
          </span>
        }
      >
        {(close) => (
          <>
            <ul className="menu-list" aria-label="Your teams">
              {teams.map((t) => (
                <li key={t.id}>
                  <button
                    type="button"
                    className={t.id === current?.id ? 'menu-item active' : 'menu-item'}
                    aria-current={t.id === current?.id ? 'true' : undefined}
                    onClick={() => {
                      close()
                      void go(t)
                    }}
                  >
                    <span>{t.name}</span>
                    <span className="muted small">{t.role}</span>
                  </button>
                </li>
              ))}
            </ul>
            <div className="menu-foot">
              {current && (
                <button
                  type="button"
                  className="btn small ghost"
                  onClick={() => {
                    close()
                    navigate(`/teams/${encodeURIComponent(current.id)}/members`)
                  }}
                >
                  Team settings
                </button>
              )}
              <button
                type="button"
                className="btn small"
                onClick={() => {
                  close()
                  setCreating(true)
                }}
              >
                Create team
              </button>
            </div>
          </>
        )}
      </Menu>
      {error ? (
        <span className="sr-only" role="alert">
          Cannot switch team.
        </span>
      ) : null}
      {relay && (
        <CreateTeamDialog
          relay={relay}
          plans={teams.some((t) => plansOn(t))}
          open={creating}
          onClose={() => setCreating(false)}
          onCreated={(t) => {
            void switchTeam(t.id).then(() => navigate(`/teams/${encodeURIComponent(t.id)}/members`))
          }}
        />
      )}
    </>
  )
}

interface CreateProps {
  relay: RelayApi
  /** Plans are on: the text names the plan. */
  plans: boolean
  open: boolean
  onClose: () => void
  onCreated: (t: Team) => void
}

export function CreateTeamDialog({ relay, plans, open, onClose, onCreated }: CreateProps) {
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const close = () => {
    setName('')
    setError(null)
    onClose()
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const t = await relay.createTeam({ name: name.trim() })
      close()
      onCreated(t)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} title="Create a team" onClose={close}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">
          You become the owner. Nodes, dens{plans ? ', members and the plan belong' : ' and members belong'} to one team.
        </p>
        <label className="field">
          <span className="label">Team name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={64} autoFocus />
        </label>
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim()}>
            {busy ? 'Creating…' : 'Create team'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
