import { useState } from 'react'
import { ROLES, type Member, type Role } from '../../api/types'
import { assignableRoles, roleHelp } from '../../lib/teams'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { isManager } from '../../lib/allowed'
import { relativeTime } from '../../lib/format'
import { plansOn } from '../../lib/seats'
import type { PanelProps } from './TeamPage'
import { Ellipsis } from '../../components/Ellipsis'

export function MembersPanel({ relay, team, user, reloadTeam, onGone }: PanelProps) {
  const members = usePoll(() => relay.members(team.id), 0, `members:${relay.prefix}:${team.id}`)
  const manager = isManager(team.role)
  const groups = usePoll(() => (manager ? relay.groups(team.id) : Promise.resolve([])), 0, `groups:${relay.prefix}:${team.id}:${manager}`)
  const groupName = new Map((groups.data ?? []).map((g) => [g.id, g.name]))
  const [busy, setBusy] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [removing, setRemoving] = useState<Member | null>(null)
  const roles = assignableRoles(team.role)
  const owners = (members.data ?? []).filter((m) => m.role === 'owner').length

  const setRole = async (m: Member, role: Role) => {
    setBusy(m.user.id)
    setError(null)
    try {
      await relay.updateMember(team.id, m.user.id, role)
      members.reload()
      reloadTeam()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(null)
    }
  }

  const list = [...(members.data ?? [])].sort(
    (a, b) => ROLES.indexOf(a.role) - ROLES.indexOf(b.role) || a.user.email.localeCompare(b.user.email),
  )

  return (
    <div className="stack">
      <p className="muted small">
        {team.usage.members} {team.usage.members === 1 ? 'member' : 'members'}
        {plansOn(team) && team.plan.max_members > 0 && ` of ${team.plan.max_members} on the ${team.plan.name} plan`}. Your role:{' '}
        <strong>{team.role}</strong>. {roleHelp(team.role, plansOn(team))}
      </p>
      <ErrorNote error={members.error ?? error} onRetry={members.reload} />
      {members.loading && <p className="muted">Loading members…</p>}
      {list.length > 0 && (
        <div className="table-wrap card flush">
          <table className="table">
            <caption className="sr-only">Members of {team.name}</caption>
            <thead>
              <tr>
                <th scope="col">Member</th>
                <th scope="col">Role</th>
                {manager && <th scope="col">Groups</th>}
                <th scope="col">Joined</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((m) => {
                const self = m.user.id === user.id
                const lastOwner = m.role === 'owner' && owners <= 1
                // Owners change only through an owner; a team keeps one owner.
                const canEdit = roles.length > 0 && !self && (m.role !== 'owner' || team.role === 'owner')
                const canRemove = manager && !self && (m.role !== 'owner' || team.role === 'owner')
                return (
                  <tr key={m.user.id}>
                    <td>
                      <strong><Ellipsis text={m.user.name || m.user.email} /></strong>
                      {self && <span className="muted small"> (you)</span>}
                      {m.user.name && <div className="muted small"><Ellipsis text={m.user.email} /></div>}
                    </td>
                    <td>
                      {canEdit ? (
                        <select
                          aria-label={`Role of ${m.user.email}`}
                          value={m.role}
                          disabled={busy === m.user.id}
                          onChange={(e) => void setRole(m, e.target.value as Role)}
                        >
                          {(roles.includes(m.role) ? roles : [m.role, ...roles]).map((r) => (
                            <option key={r} value={r}>
                              {r}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <span className="badge role-badge" title={roleHelp(m.role, plansOn(team))}>
                          {m.role}
                        </span>
                      )}
                    </td>
                    {manager && (
                      <td>
                        <div className="chips">
                          {m.groups?.length ? (
                            m.groups.map((g) => (
                              <span key={g} className="chip">
                                {groupName.get(g) ?? g}
                              </span>
                            ))
                          ) : (
                            <span className="muted">—</span>
                          )}
                        </div>
                      </td>
                    )}
                    <td className="small muted">{relativeTime(m.joined_at)}</td>
                    <td>
                      <div className="actions end nowrap">
                        {self ? (
                          <button
                            type="button"
                            className="btn small ghost danger-text"
                            disabled={lastOwner}
                            title={lastOwner ? 'A team keeps one owner. Make another member the owner first.' : undefined}
                            onClick={() => setRemoving(m)}
                          >
                            Leave team
                          </button>
                        ) : (
                          canRemove && (
                            <button
                              type="button"
                              className="btn small ghost danger-text"
                              aria-label={`Remove ${m.user.email}`}
                              onClick={() => setRemoving(m)}
                            >
                              Remove
                            </button>
                          )
                        )}
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmDialog
        open={removing !== null}
        title={removing?.user.id === user.id ? 'Leave team' : 'Remove member'}
        confirmLabel={removing?.user.id === user.id ? 'Leave team' : 'Remove member'}
        danger
        onClose={() => setRemoving(null)}
        onConfirm={async () => {
          const m = removing!
          await relay.removeMember(team.id, m.user.id)
          if (m.user.id === user.id) {
            onGone()
            return
          }
          members.reload()
          reloadTeam()
        }}
      >
        {removing?.user.id === user.id ? (
          <p>
            Leave <strong>{team.name}</strong>? You lose access to its nodes and dens. A manager must invite you to come
            back.
          </p>
        ) : (
          <p>
            Remove <strong>{removing?.user.email}</strong> from {team.name}? Their dens stay. They lose access at once.
          </p>
        )}
      </ConfirmDialog>
    </div>
  )
}
