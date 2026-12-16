import { useState, type FormEvent } from 'react'
import type { RelayApi } from '../../api/relay'
import { ROLES, type AdminLoginLink, type AdminUser, type Role } from '../../api/types'
import { usePoll } from '../../hooks/usePoll'
import { dateTime, relativeTime } from '../../lib/format'
import { joinNames, type RelayTabProps } from '../../lib/relays'
import { relayPlansOn } from '../../lib/seats'
import { roleHelp } from '../../lib/teams'
import { ConfirmDialog } from '../ConfirmDialog'
import { CopyField } from '../CopyButton'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { Menu } from '../Menu'

/** A one-time sign-in link to show after a create or a reset. */
interface ShownLink {
  email: string
  link: AdminLoginLink
  reset: boolean
}

/** Operator: every user of the relay. With the manage feature: add, disable, reset and delete. */
export function UsersTab({ view, manage, onChanged }: RelayTabProps) {
  const api = view.api
  const users = usePoll(() => api.adminUsers(), 30_000, `relay-users:${view.url}:${api.prefix}`)
  const [q, setQ] = useState('')
  const [adding, setAdding] = useState(false)
  const [shown, setShown] = useState<ShownLink | null>(null)
  const [disabling, setDisabling] = useState<AdminUser | null>(null)
  const [resetting, setResetting] = useState<AdminUser | null>(null)
  const [deleting, setDeleting] = useState<AdminUser | null>(null)
  const [error, setError] = useState<unknown>(null)

  const needle = q.trim().toLowerCase()
  const list = (users.data ?? [])
    .filter((u) => !needle || u.user.email.toLowerCase().includes(needle) || (u.user.name ?? '').toLowerCase().includes(needle))
    .sort((a, b) => a.user.email.localeCompare(b.user.email))
  const changed = () => {
    users.reload()
    onChanged()
  }
  const enable = async (u: AdminUser) => {
    setError(null)
    try {
      await api.adminSetDisabled(u.user.id, false)
      changed()
    } catch (err) {
      setError(err)
    }
  }

  return (
    <>
      <div className="row space-between">
        <input
          type="search"
          className="filter-search"
          aria-label="Search users"
          placeholder="Search email or name"
          value={q}
          onChange={(e) => setQ(e.target.value)}
        />
        {manage && (
          <button type="button" className="btn primary" onClick={() => setAdding(true)}>
            Add user
          </button>
        )}
      </div>
      <ErrorNote error={users.error ?? error} onRetry={users.reload} />
      {users.loading && <p className="muted">Loading users…</p>}
      {users.data && list.length === 0 && <p className="muted">{needle ? 'No user matches the search.' : 'No users on this relay.'}</p>}
      {list.length > 0 && (
        <div className="table-wrap card flush relay-table-wrap">
          <table className="table relay-table">
            <caption className="sr-only">Users of the relay</caption>
            <thead>
              <tr>
                <th scope="col">Email</th>
                <th scope="col">Name</th>
                <th scope="col" className="cell-state">State</th>
                <th scope="col" className="cell-num">Teams</th>
                <th scope="col" className="cell-date">Last seen</th>
                <th scope="col" className="cell-date">Created</th>
                {manage && (
                  <th scope="col" className="cell-actions">
                    <span className="sr-only">Actions</span>
                  </th>
                )}
              </tr>
            </thead>
            <tbody>
              {list.map((u) => (
                <tr key={u.user.id}>
                  <td title={u.user.email}>{u.user.email}</td>
                  <td title={u.user.name}>{u.user.name || <span className="muted">—</span>}</td>
                  <td>
                    {u.disabled ? <span className="badge state-error">Disabled</span> : <span className="badge state-running">Active</span>}{' '}
                    {u.operator && <span className="badge accent">Operator</span>}
                  </td>
                  <td>{u.teams}</td>
                  <td title={dateTime(u.last_seen_at)}>{u.last_seen_at ? relativeTime(u.last_seen_at) : 'never'}</td>
                  <td title={dateTime(u.user.created_at)}>{u.user.created_at ? relativeTime(u.user.created_at) : '—'}</td>
                  {manage && (
                    <td className="cell-actions">
                      {/* The operator account has no row actions: it cannot be disabled, reset or deleted from here. */}
                      {!u.operator && (
                        <Menu label="Actions" ariaLabel={`Actions for ${u.user.email}`} className="row-menu">
                          {(close) => (
                            <ul className="menu-list">
                              <li>
                                <button
                                  type="button"
                                  className="menu-item"
                                  onClick={() => {
                                    close()
                                    if (u.disabled) void enable(u)
                                    else setDisabling(u)
                                  }}
                                >
                                  {u.disabled ? 'Enable' : 'Disable'}
                                </button>
                              </li>
                              <li>
                                <button
                                  type="button"
                                  className="menu-item"
                                  onClick={() => {
                                    close()
                                    setResetting(u)
                                  }}
                                >
                                  Reset login
                                </button>
                              </li>
                              <li>
                                <button
                                  type="button"
                                  className="menu-item danger-text"
                                  onClick={() => {
                                    close()
                                    setDeleting(u)
                                  }}
                                >
                                  Delete
                                </button>
                              </li>
                            </ul>
                          )}
                        </Menu>
                      )}
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {manage && (
        <AddUserDialog
          api={api}
          plans={relayPlansOn(view.info)}
          open={adding}
          onClose={() => setAdding(false)}
          onCreated={(email, link) => {
            setAdding(false)
            setShown({ email, link, reset: false })
            changed()
          }}
        />
      )}
      <LinkDialog shown={shown} onClose={() => setShown(null)} />
      <ConfirmDialog
        open={!!disabling}
        title={`Disable ${disabling?.user.email ?? ''}`}
        confirmLabel="Disable user"
        danger
        onClose={() => setDisabling(null)}
        onConfirm={async () => {
          await api.adminSetDisabled(disabling!.user.id, true)
          changed()
        }}
      >
        <p>Knoll signs the user out on every device. The API tokens of the user stop working. You can enable the user again.</p>
      </ConfirmDialog>
      <ConfirmDialog
        open={!!resetting}
        title={`Reset the login of ${resetting?.user.email ?? ''}`}
        confirmLabel="Reset login"
        danger
        onClose={() => setResetting(null)}
        onConfirm={async () => {
          const u = resetting!
          const link = await api.adminResetUser(u.user.id)
          setShown({ email: u.user.email, link, reset: true })
          changed()
        }}
      >
        <p>
          Knoll ends every session of the user and removes the password. The old password stops working. You get a new one-time
          sign-in link for the user.
        </p>
      </ConfirmDialog>
      {deleting && <DeleteUserDialog api={api} user={deleting} onClose={() => setDeleting(null)} onDeleted={changed} />}
    </>
  )
}

/** The one-time sign-in link of a new or reset user, to copy and send. */
function LinkDialog({ shown, onClose }: { shown: ShownLink | null; onClose: () => void }) {
  return (
    <Dialog open={!!shown} title={`Sign-in link for ${shown?.email ?? ''}`} onClose={onClose}>
      {shown && (
        <div className="stack">
          <p>
            {shown.reset
              ? 'Every session of the user ended. The old password stops working. '
              : 'The user has no password yet. '}
            Send this link to the user. It works one time and stays valid for 7 days, until {dateTime(shown.link.expires_at)}.
          </p>
          <CopyField value={shown.link.login_link} label="Sign-in link" />
          <p className="muted small">After the sign-in, the user sets a password on the Account page.</p>
          <div className="actions">
            <button type="button" className="btn primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      )}
    </Dialog>
  )
}

function AddUserDialog({
  api,
  plans,
  open,
  onClose,
  onCreated,
}: {
  api: RelayApi
  plans: boolean
  open: boolean
  onClose: () => void
  onCreated: (email: string, link: AdminLoginLink) => void
}) {
  const teams = usePoll(() => (open ? api.adminTeams() : Promise.resolve([])), 0, `relay-add-user-teams:${api.prefix}:${open}`)
  const [email, setEmail] = useState('')
  const [name, setName] = useState('')
  const [team, setTeam] = useState('')
  const [role, setRole] = useState<Role>('member')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const close = () => {
    setEmail('')
    setName('')
    setTeam('')
    setRole('member')
    setError(null)
    onClose()
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const addr = email.trim()
      const link = await api.adminCreateUser({ email: addr, name: name.trim() || undefined, team: team || undefined, role: team ? role : undefined })
      close()
      onCreated(addr, link)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} title="Add a user" onClose={close}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">The user gets no password. You get a one-time sign-in link to send to the user.</p>
        <label className="field">
          <span className="label">Email</span>
          <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} required autoComplete="off" autoFocus />
        </label>
        <label className="field">
          <span className="label">Name (optional)</span>
          <input value={name} onChange={(e) => setName(e.target.value)} maxLength={100} autoComplete="off" />
        </label>
        <div className="row">
          <label className="field grow">
            <span className="label">Team</span>
            <select value={team} onChange={(e) => setTeam(e.target.value)}>
              <option value="">A new team of the user</option>
              {(teams.data ?? []).map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            <span className="label">Role</span>
            <select value={role} disabled={!team} onChange={(e) => setRole(e.target.value as Role)}>
              {ROLES.map((r) => (
                <option key={r} value={r}>
                  {r}
                </option>
              ))}
            </select>
          </label>
        </div>
        <p className="muted small">{team ? roleHelp(role, plans) : 'The user becomes the owner of a new team, like after a sign-up.'}</p>
        <ErrorNote error={error ?? teams.error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !email.trim()}>
            {busy ? 'Adding…' : 'Add user'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

/** Typed confirm with what the delete does to each team of the user. It stays blocked while the user is the last owner of a shared team. */
function DeleteUserDialog({ api, user, onClose, onDeleted }: { api: RelayApi; user: AdminUser; onClose: () => void; onDeleted: () => void }) {
  const detail = usePoll(() => api.adminUser(user.user.id), 0, `relay-user:${api.prefix}:${user.user.id}`)
  const d = detail.data
  const names = (k: 'leave' | 'delete' | 'blocked') => (d?.teams ?? []).filter((t) => t.on_delete === k).map((t) => t.name)
  const gone = names('delete')
  const left = names('leave')
  const blocked = names('blocked')
  const email = user.user.email
  const reason = !d ? 'Loading the user…' : blocked.length ? `Transfer the ownership of ${joinNames(blocked)} first.` : undefined

  return (
    <ConfirmDialog
      open
      title={`Delete ${email}`}
      confirmLabel="Delete user"
      danger
      typedConfirm={email}
      blocked={reason}
      onClose={onClose}
      onConfirm={async () => {
        await api.adminDeleteUser(user.user.id)
        onDeleted()
      }}
    >
      <div className="stack tight">
        <p>Knoll deletes the account of {email}. You cannot undo this.</p>
        <ErrorNote error={detail.error} onRetry={detail.reload} />
        {detail.loading && <p className="muted small">Loading the teams of the user…</p>}
        {gone.length > 0 && <p>These teams have no other members. Knoll deletes them too: {joinNames(gone)}.</p>}
        {left.length > 0 && <p>The user leaves these teams: {joinNames(left)}.</p>}
        {blocked.length > 0 && (
          <p className="danger-text" role="note">
            The user is the last owner of {joinNames(blocked)}, and other members stay. Transfer the ownership of {joinNames(blocked)}{' '}
            first.
          </p>
        )}
        {d && d.dens > 0 && (
          <p>
            {d.dens === 1 ? 'One den of the user keeps' : `${d.dens} dens of the user keep`} running on their nodes. The
            creator of {d.dens === 1 ? 'this den' : 'these dens'} becomes unknown.
          </p>
        )}
      </div>
    </ConfirmDialog>
  )
}
