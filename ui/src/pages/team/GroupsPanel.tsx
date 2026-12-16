import { useState, type FormEvent } from 'react'
import type { Group, Member } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import type { PanelProps } from './TeamPage'
import { Ellipsis } from '../../components/Ellipsis'

export function GroupsPanel({ relay, team }: PanelProps) {
  const groups = usePoll(() => relay.groups(team.id), 0, `groups:${relay.prefix}:${team.id}`)
  const members = usePoll(() => relay.members(team.id), 0, `members:${relay.prefix}:${team.id}`)
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const create = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await relay.createGroup(team.id, { name: name.trim(), members: [] })
      setName('')
      groups.reload()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack">
      <p className="muted small">Groups collect members, so that one rule covers all of them. A group has no access by itself.</p>
      <form className="row align-end card" onSubmit={(e) => void create(e)} aria-label="Create a group">
        <label className="field grow">
          <span className="label">New group</span>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="ops" required maxLength={64} />
        </label>
        <button type="submit" className="btn primary" disabled={busy || !name.trim()}>
          {busy ? 'Creating…' : 'Create group'}
        </button>
      </form>
      <ErrorNote error={error ?? groups.error ?? members.error} onRetry={groups.reload} />
      {groups.data && groups.data.length === 0 && <p className="muted">No groups yet.</p>}
      <div className="group-grid">
        {(groups.data ?? []).map((g) => (
          <GroupCard key={g.id} group={g} members={members.data ?? []} onChanged={groups.reload} panel={{ relay, team }} />
        ))}
      </div>
    </div>
  )
}

interface CardProps {
  group: Group
  members: Member[]
  onChanged: () => void
  panel: Pick<PanelProps, 'relay' | 'team'>
}

function GroupCard({ group, members, onChanged, panel: { relay, team } }: CardProps) {
  const [chosen, setChosen] = useState<string[]>(group.members ?? [])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const dirty = [...chosen].sort().join() !== [...(group.members ?? [])].sort().join()

  const save = async () => {
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      await relay.updateGroup(team.id, group.id, { members: chosen })
      setSaved(true)
      onChanged()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card stack" aria-label={`Group ${group.name}`}>
      <div className="row space-between">
        <h3 className="h3">{group.name}</h3>
        <span className="muted small">
          {group.members?.length ?? 0} {group.members?.length === 1 ? 'member' : 'members'}
        </span>
      </div>
      <fieldset className="check-list">
        <legend className="sr-only">Members of {group.name}</legend>
        {members.map((m) => (
          <label key={m.user.id} className="inline-field">
            <input
              type="checkbox"
              checked={chosen.includes(m.user.id)}
              onChange={(e) =>
                setChosen(e.target.checked ? [...chosen, m.user.id] : chosen.filter((id) => id !== m.user.id))
              }
            />
            <span className="member-pick">
              <Ellipsis text={m.user.name || m.user.email} /> <span className="muted small">{m.role}</span>
            </span>
          </label>
        ))}
      </fieldset>
      <ErrorNote error={error} />
      <div className="actions start">
        <button type="button" className="btn small primary" disabled={busy || !dirty} onClick={() => void save()}>
          {busy ? 'Saving…' : 'Save members'}
        </button>
        {saved && !dirty && (
          <span className="ok-text small" role="status">
            Saved.
          </span>
        )}
        <span className="spacer" />
        <button type="button" className="btn small ghost danger-text" onClick={() => setDeleting(true)}>
          Delete group
        </button>
      </div>
      <ConfirmDialog
        open={deleting}
        title="Delete group"
        confirmLabel="Delete group"
        danger
        onClose={() => setDeleting(false)}
        onConfirm={async () => {
          await relay.deleteGroup(team.id, group.id)
          onChanged()
        }}
      >
        <p>
          Delete the group <strong>{group.name}</strong>? Rules for this group stop to apply. The members stay in the team.
        </p>
      </ConfirmDialog>
    </section>
  )
}
