import { useState, type FormEvent } from 'react'
import { DEN_ACTIONS, NODE_ACTIONS, SECRET_ACTIONS, type TeamSettings } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { isManager } from '../../lib/allowed'
import { relayHasFeature } from '../../lib/features'
import { ACTION_HELP, offeredActions, SECRET_ACTION_HELP } from '../../lib/rules'
import { plansOn } from '../../lib/seats'
import type { PanelProps } from './TeamPage'

export function SettingsPanel({ relay, team, reloadTeam, onGone, secrets }: PanelProps) {
  const manager = isManager(team.role)
  const [name, setName] = useState(team.name)
  const [nodeActions, setNodeActions] = useState<string[]>(team.settings.member_node_actions)
  const [denActions, setDenActions] = useState<string[]>(team.settings.member_den_actions)
  const [secretActions, setSecretActions] = useState<string[]>(team.settings.member_secret_actions ?? ['list', 'use'])
  // Den actions of relay features show only on relays with the feature. A stored action stays.
  const info = usePoll(() => relay.info(), 0, `team-settings-relay-info:${relay.prefix}`)
  const denOffered = offeredActions(DEN_ACTIONS, (f) => relayHasFeature(info.data, f), team.settings.member_den_actions)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const [deleting, setDeleting] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      // Keep the canonical order of the actions.
      const settings: TeamSettings = {
        member_node_actions: NODE_ACTIONS.filter((a) => nodeActions.includes(a)),
        member_den_actions: DEN_ACTIONS.filter((a) => denActions.includes(a)),
      }
      // Older relays do not know the secret defaults.
      if (secrets) settings.member_secret_actions = SECRET_ACTIONS.filter((a) => secretActions.includes(a))
      await relay.updateTeam(team.id, { name: name.trim(), settings })
      setSaved(true)
      reloadTeam()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const checks = (all: readonly string[], value: string[], set: (v: string[]) => void, label: string, help: Record<string, string>) => (
    <fieldset className="field">
      <legend className="label">{label}</legend>
      <div className="check-row">
        {all.map((a) => (
          <label key={a} className="inline-field" title={help[a]}>
            <input
              type="checkbox"
              checked={value.includes(a)}
              disabled={!manager}
              onChange={(e) => set(e.target.checked ? [...value, a] : value.filter((x) => x !== a))}
            />
            <span>
              {a} <span className="muted small">({help[a]})</span>
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  )

  return (
    <div className="stack">
      <form className="card stack" onSubmit={(e) => void submit(e)} aria-label="Team settings">
        <label className="field">
          <span className="label">Team name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} disabled={!manager} required maxLength={64} />
          <span className="help">
            Slug: <code>{team.slug}</code> · id <code>{team.id}</code>
          </span>
        </label>
        <div>
          <h3 className="h3">Member defaults</h3>
          <p className="muted small">
            What members may do when no rule matches. Members always have full control of the dens they create. Viewers
            get view.
          </p>
        </div>
        {checks(NODE_ACTIONS, nodeActions, setNodeActions, 'On nodes', ACTION_HELP)}
        {checks(denOffered, denActions, setDenActions, 'On dens of other members', ACTION_HELP)}
        {secrets && checks(SECRET_ACTIONS, secretActions, setSecretActions, 'On secrets', SECRET_ACTION_HELP)}
        <ErrorNote error={error} />
        {manager ? (
          <div className="actions start">
            <button type="submit" className="btn primary" disabled={busy}>
              {busy ? 'Saving…' : 'Save'}
            </button>
            {saved && (
              <span className="ok-text small" role="status">
                Saved.
              </span>
            )}
          </div>
        ) : (
          <p className="muted small">Only owners and managers change the team settings.</p>
        )}
      </form>

      {team.role === 'owner' && (
        <section className="card stack danger-zone" aria-label="Delete team">
          <h3 className="h3">Delete team</h3>
          <p className="muted small">
            Removes the team, its members, rules, invites and node links. The dens keep running on their machines.
            {plansOn(team) && ' Cancel a paid plan first.'}
          </p>
          <div className="actions start">
            <button type="button" className="btn danger" onClick={() => setDeleting(true)}>
              Delete team
            </button>
          </div>
        </section>
      )}
      <ConfirmDialog
        open={deleting}
        title="Delete team"
        confirmLabel="Delete team"
        danger
        typedConfirm={team.name}
        onClose={() => setDeleting(false)}
        onConfirm={async () => {
          await relay.deleteTeam(team.id)
          onGone()
        }}
      >
        <p>
          Delete <strong>{team.name}</strong> for all its members? You cannot undo this.
        </p>
      </ConfirmDialog>
    </div>
  )
}
