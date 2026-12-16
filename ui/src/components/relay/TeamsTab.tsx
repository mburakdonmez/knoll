import { useState, type FormEvent } from 'react'
import { Link } from 'wouter'
import type { RelayApi } from '../../api/relay'
import type { AdminTeam, Team } from '../../api/types'
import { usePoll } from '../../hooks/usePoll'
import { describeLimits, limitsForm, NO_LIMITS, parseLimits, type LimitsForm } from '../../lib/entranceLimits'
import { dateTime, relativeTime } from '../../lib/format'
import { planName } from '../../lib/nodes'
import { relayHasFeature } from '../../lib/features'
import { slugify } from '../../lib/teams'
import { accountTeams, isRelayOperator, teamHref, type RelayAccount, type RelayTabProps } from '../../lib/relays'
import { relayPlansOn } from '../../lib/seats'
import { ConfirmDialog } from '../ConfirmDialog'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { Menu } from '../Menu'
import { LimitFields } from './EntrancesCard'

/** The operator sees every team of the relay. A member sees their own teams. */
export function TeamsTab({ view, manage, onChanged }: RelayTabProps) {
  const operator = isRelayOperator(view)
  const api = view.api
  const admin = usePoll(
    () => (operator ? api.adminTeams() : Promise.resolve([])),
    operator ? 30_000 : 0,
    `relay-teams:${view.url}:${api.prefix}:${operator}`,
  )
  const mine = new Map(accountTeams(view.accounts).map((m) => [m.team.id, m]))
  const rows: AdminTeam[] = operator ? (admin.data ?? []) : [...mine.values()].map((m) => m.team)
  const plans = relayPlansOn(view.info)
  const limits = operator && relayHasFeature(view.info, 'entrance_limits')
  const [limiting, setLimiting] = useState<AdminTeam | null>(null)
  const [renaming, setRenaming] = useState<AdminTeam | null>(null)
  const [transferring, setTransferring] = useState<AdminTeam | null>(null)
  const [deleting, setDeleting] = useState<AdminTeam | null>(null)
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<{ team: Team; owner?: string } | null>(null)
  const changed = () => {
    admin.reload()
    onChanged()
  }
  // The account that makes the team: the operator's account, else the first one.
  const account = view.accounts.find((a) => a.api === api)
  const createdMine = created && !created.owner ? (mine.get(created.team.id)?.account ?? account) : undefined

  return (
    <>
      <div className="row space-between">
        <span />
        <button type="button" className="btn primary" onClick={() => setCreating(true)} disabled={!account?.me}>
          New team
        </button>
      </div>
      {created && (
        <div className="callout ok" role="status">
          Created the team {created.team.name}
          {created.owner ? ` for ${created.owner}.` : '. '}
          {createdMine && <Link href={teamHref(createdMine, created.team.id)}>Open the team</Link>}
        </div>
      )}
      <ErrorNote error={admin.error} onRetry={admin.reload} />
      {operator && admin.loading && <p className="muted">Loading teams…</p>}
      {(!operator || admin.data) && rows.length === 0 && <p className="muted">No teams.</p>}
      {rows.length > 0 && (
        <div className="table-wrap card flush relay-table-wrap">
          <table className="table relay-table">
            <caption className="sr-only">Teams of the relay</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">{operator ? 'Owners' : 'Your role'}</th>
                <th scope="col" className="cell-num">Members</th>
                <th scope="col" className="cell-num">Nodes</th>
                <th scope="col" className="cell-num">Dens</th>
                {plans && <th scope="col" className="cell-date">Plan</th>}
                <th scope="col" className="cell-date">Created</th>
                {manage && (
                  <th scope="col" className="cell-actions">
                    <span className="sr-only">Actions</span>
                  </th>
                )}
              </tr>
            </thead>
            <tbody>
              {rows.map((t) => {
                const member = mine.get(t.id)
                const owners = (t.owners ?? []).map((o) => o.email).join(', ')
                return (
                  <tr key={t.id}>
                    <td title={t.entrance_limits ? `${t.name}\nOwn entrance limits: ${describeLimits(t.entrance_limits)}` : t.name}>
                      {member ? <Link href={teamHref(member.account, t.id)}>{t.name}</Link> : t.name}
                      {limits && t.entrance_limits && (
                        <>
                          {' '}
                          <span className="chip" title={`Own entrance limits: ${describeLimits(t.entrance_limits)}`}>
                            Limits
                          </span>
                        </>
                      )}
                    </td>
                    <td title={operator ? owners : t.role}>{operator ? owners || <span className="muted">—</span> : t.role}</td>
                    <td>{t.usage.members}</td>
                    <td>{t.usage.nodes}</td>
                    <td>{t.usage.dens}</td>
                    {plans && <td title={planName(t.plan)}>{planName(t.plan)}</td>}
                    <td title={dateTime(t.created_at)}>{t.created_at ? relativeTime(t.created_at) : '—'}</td>
                    {manage && (
                      <td className="cell-actions">
                        <Menu label="Actions" ariaLabel={`Actions for ${t.name}`} className="row-menu">
                          {(close) => (
                            <ul className="menu-list">
                              <li>
                                <button
                                  type="button"
                                  className="menu-item"
                                  onClick={() => {
                                    close()
                                    setRenaming(t)
                                  }}
                                >
                                  Rename
                                </button>
                              </li>
                              <li>
                                <button
                                  type="button"
                                  className="menu-item"
                                  onClick={() => {
                                    close()
                                    setTransferring(t)
                                  }}
                                >
                                  Transfer ownership
                                </button>
                              </li>
                              {limits && (
                                <li>
                                  <button
                                    type="button"
                                    className="menu-item"
                                    onClick={() => {
                                      close()
                                      setLimiting(t)
                                    }}
                                  >
                                    Entrance limits
                                  </button>
                                </li>
                              )}
                              <li>
                                <button
                                  type="button"
                                  className="menu-item danger-text"
                                  onClick={() => {
                                    close()
                                    setDeleting(t)
                                  }}
                                >
                                  Delete
                                </button>
                              </li>
                            </ul>
                          )}
                        </Menu>
                      </td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}

      {creating && account && (
        <NewTeamDialog
          api={api}
          account={account}
          ownerPicker={operator && relayHasFeature(view.info, 'teams_admin')}
          onClose={() => setCreating(false)}
          onDone={(team, owner) => {
            setCreated({ team, owner })
            changed()
          }}
        />
      )}
      {renaming && <RenameDialog api={api} team={renaming} onClose={() => setRenaming(null)} onDone={changed} />}
      {transferring && <TransferDialog api={api} team={transferring} onClose={() => setTransferring(null)} onDone={changed} />}
      {limiting && <LimitsDialog api={api} team={limiting} onClose={() => setLimiting(null)} onDone={changed} />}
      <ConfirmDialog
        open={!!deleting}
        title={`Delete the team ${deleting?.name ?? ''}`}
        confirmLabel="Delete team"
        danger
        typedConfirm={deleting?.name}
        onClose={() => setDeleting(null)}
        onConfirm={async () => {
          await api.adminDeleteTeam(deleting!.id)
          changed()
        }}
      >
        {deleting && (
          <p>
            {deleting.usage.nodes === 1 ? '1 node gets unlinked, and its tunnel closes.' : `${deleting.usage.nodes} nodes get unlinked, and their tunnels close.`}{' '}
            {deleting.usage.members === 1 ? '1 member loses' : `${deleting.usage.members} members lose`} access. The den records of
            the team go. The dens keep running on their machines until the owner of the machine deletes them. You cannot undo this.
          </p>
        )}
      </ConfirmDialog>
    </>
  )
}

interface DialogProps {
  api: RelayApi
  team: AdminTeam
  onClose: () => void
  onDone: () => void
}

function RenameDialog({ api, team, onClose, onDone }: DialogProps) {
  const [name, setName] = useState(team.name)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.adminRenameTeam(team.id, name.trim())
      onDone()
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }
  return (
    <Dialog open title={`Rename ${team.name}`} onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <label className="field">
          <span className="label">Team name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={64} autoFocus />
        </label>
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim() || name.trim() === team.name}>
            {busy ? 'Saving…' : 'Rename team'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

/** Picks the new owner from the active users of the relay. */
function TransferDialog({ api, team, onClose, onDone }: DialogProps) {
  const users = usePoll(() => api.adminUsers(), 0, `relay-transfer-users:${api.prefix}`)
  const owners = new Set((team.owners ?? []).map((o) => o.id))
  const choices = (users.data ?? []).filter((u) => !u.disabled && !owners.has(u.user.id)).sort((a, b) => a.user.email.localeCompare(b.user.email))
  const [user, setUser] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await api.adminTransferTeam(team.id, user)
      onDone()
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }
  return (
    <Dialog open title={`Transfer the ownership of ${team.name}`} onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">
          The user becomes the owner. Knoll adds the user to the team when necessary. The other owners become managers.
        </p>
        <label className="field">
          <span className="label">New owner</span>
          <select value={user} onChange={(e) => setUser(e.target.value)} required>
            <option value="">Choose a user</option>
            {choices.map((u) => (
              <option key={u.user.id} value={u.user.id}>
                {u.user.email}
              </option>
            ))}
          </select>
        </label>
        <ErrorNote error={error ?? users.error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !user}>
            {busy ? 'Saving…' : 'Transfer ownership'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

/** The entrance limits of one team: the relay defaults, or an override (relay feature entrance_limits). */
function LimitsDialog({ api, team, onClose, onDone }: DialogProps) {
  const defaults = usePoll(() => api.adminEntrances(), 0, `relay-entrances:${api.prefix}`)
  const [own, setOwn] = useState(!!team.entrance_limits)
  const [form, setForm] = useState<LimitsForm>(() => limitsForm(team.entrance_limits ?? NO_LIMITS))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    let entrance_limits: AdminTeam['entrance_limits'] = null
    try {
      if (own) entrance_limits = parseLimits(form)
    } catch (err) {
      setError(err)
      return
    }
    setBusy(true)
    try {
      await api.adminUpdateTeam(team.id, { entrance_limits })
      onDone()
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }
  return (
    <Dialog open title={`Entrance limits of ${team.name}`} onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <p className="muted small">The limits apply to the public and link entrances of the team, together. 0 or empty: no limit.</p>
        <fieldset className="field">
          <legend className="label">Limits</legend>
          <label className="inline-field">
            <input type="radio" name="limits" checked={!own} onChange={() => setOwn(false)} />
            <span>
              Use the relay defaults
              {defaults.data && <span className="muted small"> ({describeLimits(defaults.data.limits)})</span>}
            </span>
          </label>
          <label className="inline-field">
            <input type="radio" name="limits" checked={own} onChange={() => setOwn(true)} />
            <span>Own limits for this team</span>
          </label>
        </fieldset>
        {own && <LimitFields value={form} disabled={busy} onChange={(patch) => setForm((f) => ({ ...f, ...patch }))} />}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || (!own && !team.entrance_limits)}>
            {busy ? 'Saving…' : 'Save limits'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

const SLUG = /^[a-z0-9][a-z0-9-]{0,39}$/

/**
 * Makes a team. The owner is the caller; with ownerPicker (operator, relay
 * feature teams_admin) any active user of the relay.
 */
function NewTeamDialog({
  api,
  account,
  ownerPicker,
  onClose,
  onDone,
}: {
  api: RelayApi
  account: RelayAccount
  ownerPicker: boolean
  onClose: () => void
  /** owner is the email of another owner, undefined for the caller. */
  onDone: (team: Team, owner?: string) => void
}) {
  const users = usePoll(() => (ownerPicker ? api.adminUsers() : Promise.resolve([])), 0, `relay-new-team-users:${api.prefix}:${ownerPicker}`)
  const me = account.me?.user
  const [name, setName] = useState('')
  const [slug, setSlug] = useState<string | null>(null)
  const [q, setQ] = useState('')
  const [owner, setOwner] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const shownSlug = slug ?? slugify(name)
  const slugBad = slug !== null && slug !== '' && !SLUG.test(slug)
  const needle = q.trim().toLowerCase()
  const choices = (users.data ?? [])
    .filter((u) => !u.disabled && u.user.id !== me?.id && (!needle || u.user.email.toLowerCase().includes(needle) || u.user.id === owner))
    .sort((a, b) => a.user.email.localeCompare(b.user.email))
  const ownerEmail = (users.data ?? []).find((u) => u.user.id === owner)?.user.email

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    const req = { name: name.trim(), slug: slug?.trim() || undefined }
    try {
      const team = ownerPicker ? await api.adminCreateTeam({ ...req, owner_id: owner || undefined }) : await account.api.createTeam(req)
      onDone(team, owner ? ownerEmail : undefined)
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }
  return (
    <Dialog open title="New team" onClose={onClose}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        <label className="field">
          <span className="label">Name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} autoFocus />
        </label>
        <label className="field">
          <span className="label">Slug</span>
          <input
            className="mono"
            value={shownSlug}
            onChange={(e) => setSlug(e.target.value)}
            placeholder="made from the name"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={slugBad}
          />
          <span className={slugBad ? 'help danger' : 'help'}>
            {slugBad
              ? 'Use a-z, 0-9 and -. Start with a letter or a digit.'
              : slug === null
                ? 'Made from the name. Knoll adds -2 when it is taken.'
                : 'For links and the CLI.'}
          </span>
        </label>
        {ownerPicker ? (
          <fieldset className="field">
            <legend className="label">Owner</legend>
            <input
              type="search"
              aria-label="Search users by email"
              placeholder="Search by email"
              value={q}
              onChange={(e) => setQ(e.target.value)}
            />
            <select aria-label="Owner" value={owner} onChange={(e) => setOwner(e.target.value)}>
              <option value="">Me ({me?.email})</option>
              {choices.map((u) => (
                <option key={u.user.id} value={u.user.id}>
                  {u.user.email}
                </option>
              ))}
            </select>
            <span className="help">The owner can add members and nodes. The free team limit does not apply.</span>
          </fieldset>
        ) : (
          <p className="small">
            Owner: you ({me?.email})
          </p>
        )}
        <ErrorNote error={error ?? users.error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy || !name.trim() || slugBad}>
            {busy ? 'Creating…' : 'Create team'}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
