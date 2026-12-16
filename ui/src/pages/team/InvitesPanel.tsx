import { useState, type FormEvent } from 'react'
import type { Invite, Role } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { CopyButton, CopyField } from '../../components/CopyButton'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { dateTime } from '../../lib/format'
import { plansOn } from '../../lib/seats'
import { assignableRoles, roleHelp } from '../../lib/teams'
import type { PanelProps } from './TeamPage'
import { Ellipsis } from '../../components/Ellipsis'

export function InvitesPanel({ relay, team, reloadTeam }: PanelProps) {
  const invites = usePoll(() => relay.invites(team.id), 0, `invites:${relay.prefix}:${team.id}`)
  const members = usePoll(() => relay.members(team.id), 0, `members:${relay.prefix}:${team.id}`)
  const roles = assignableRoles(team.role).reverse()
  const [email, setEmail] = useState('')
  const [role, setRole] = useState<Role>('member')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [created, setCreated] = useState<Invite | null>(null)
  const [revoking, setRevoking] = useState<Invite | null>(null)

  const pending = (invites.data ?? []).filter((i) => !i.accepted_at)
  const memberCount = members.data?.length ?? team.usage.members
  // With plans off the team has no member limit and the UI does not mention one.
  const max = plansOn(team) ? team.plan.max_members : 0
  const used = memberCount + pending.length
  const full = max > 0 && used >= max

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setCreated(null)
    try {
      const inv = await relay.createInvite(team.id, { email: email.trim(), role })
      setCreated(inv)
      setEmail('')
      invites.reload()
      reloadTeam()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack">
      <section className="card stack" aria-label="Invite a member">
        <div>
          <h2 className="h3">Invite a member</h2>
          <p className={full ? 'small danger-text' : 'muted small'} role="status">
            {max > 0
              ? `${used} of ${max} member places used: ${memberCount} ${memberCount === 1 ? 'member' : 'members'} and ${pending.length} pending ${pending.length === 1 ? 'invite' : 'invites'}. Pending invites count.`
              : `${memberCount} ${memberCount === 1 ? 'member' : 'members'} and ${pending.length} pending ${pending.length === 1 ? 'invite' : 'invites'}.`}
            {full && ' The team is full: add seats on the Plan tab or revoke an invite.'}
          </p>
        </div>
        <form className="row align-end" onSubmit={(e) => void submit(e)}>
          <label className="field grow">
            <span className="label">Email</span>
            <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} required autoComplete="off" />
          </label>
          <label className="field">
            <span className="label">Role</span>
            <select value={role} onChange={(e) => setRole(e.target.value as Role)}>
              {roles.map((r) => (
                <option key={r} value={r}>
                  {r}
                </option>
              ))}
            </select>
          </label>
          <button type="submit" className="btn primary" disabled={busy || full} title={full ? 'The team is full.' : undefined}>
            {busy ? 'Inviting…' : 'Send invite'}
          </button>
        </form>
        <p className="muted small">{roleHelp(role, plansOn(team))}</p>
        <ErrorNote error={error} />
        {created && (
          <div className="callout ok stack tight" role="status">
            {created.emailed ? (
              <span>
                Invite emailed to <strong>{created.email}</strong>.
              </span>
            ) : (
              <span>
                This relay sends no email. Give this link to <strong>{created.email}</strong> yourself:
              </span>
            )}
            {created.link && !created.emailed && <CopyField value={created.link} label="Invite link" />}
          </div>
        )}
      </section>

      <ErrorNote error={invites.error} onRetry={invites.reload} />
      {invites.data && pending.length === 0 && <p className="muted">No pending invites.</p>}
      {pending.length > 0 && (
        <div className="table-wrap card flush">
          <table className="table">
            <caption className="sr-only">Pending invites</caption>
            <thead>
              <tr>
                <th scope="col">Email</th>
                <th scope="col">Role</th>
                <th scope="col">Sent</th>
                <th scope="col">Expires</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {pending.map((i) => (
                <tr key={i.id}>
                  <td><Ellipsis text={i.email} /></td>
                  <td>
                    <span className="badge role-badge">{i.role}</span>
                  </td>
                  <td className="small">{i.emailed ? 'By email' : 'Link only'}</td>
                  <td className="small muted">{dateTime(i.expires_at)}</td>
                  <td>
                    <div className="actions end nowrap">
                      {i.link && <CopyButton text={i.link} label="Copy link" />}
                      <button
                        type="button"
                        className="btn small ghost danger-text"
                        aria-label={`Revoke invite for ${i.email}`}
                        onClick={() => setRevoking(i)}
                      >
                        Revoke
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmDialog
        open={revoking !== null}
        title="Revoke invite"
        confirmLabel="Revoke invite"
        danger
        onClose={() => setRevoking(null)}
        onConfirm={async () => {
          await relay.revokeInvite(team.id, revoking!.id)
          invites.reload()
          reloadTeam()
        }}
      >
        <p>
          Revoke the invite for <strong>{revoking?.email}</strong>? The link stops working.
        </p>
      </ConfirmDialog>
    </div>
  )
}
