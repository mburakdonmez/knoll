import { useMemo, useState } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import { RelayApi } from '../api/relay'
import type { Profile } from '../api/types'
import { useApp } from '../app-context'
import { AddProfileDialog } from '../components/AddProfileDialog'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { ErrorNote } from '../components/ErrorNote'
import { ProfileStatus } from '../components/ProfileSwitcher'
import { CreateTeamDialog } from '../components/TeamSwitcher'
import { usePoll } from '../hooks/usePoll'
import { dateTime, relayHost } from '../lib/format'
import { planName } from '../lib/nodes'
import { plansOn } from '../lib/seats'

/** Local hub: every relay account of this machine. */
export function ProfilesPage() {
  const { client } = useApp()
  const [, navigate] = useLocation()
  const search = useSearch()
  const adding = new URLSearchParams(search).get('add') === '1'
  const profiles = usePoll((signal) => client.profiles(signal), 15_000, 'profiles')
  const links = usePoll((signal) => client.links(signal), 0, 'links')
  const [removing, setRemoving] = useState<Profile | null>(null)
  const [error, setError] = useState<unknown>(null)
  const list = profiles.data ?? []
  const linksOf = (p: Profile) => (links.data ?? []).filter((l) => l.profile === p.name)

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Profiles</h1>
          <p className="muted narrow">
            One profile is one account on one relay. This app lists the nodes of every team of every signed-in profile. The
            current profile is the default of the knoll command.
          </p>
        </div>
        <button type="button" className="btn primary" onClick={() => navigate('/profiles?add=1')}>
          Add profile
        </button>
      </div>
      <ErrorNote error={profiles.error ?? error} onRetry={profiles.reload} />
      {profiles.loading && <p className="muted">Loading profiles…</p>}
      {profiles.data && list.length === 0 && (
        <div className="empty card">
          <h2>No relay accounts yet</h2>
          <p className="muted">Add a profile to reach your teams and their nodes from this machine.</p>
        </div>
      )}
      <ul className="profile-list" aria-label="Profiles">
        {list.map((p) => (
          <li key={p.name} className={p.current ? 'card profile-card current' : 'card profile-card'}>
            <div className="row space-between">
              <div>
                <Link href={`/profiles/${encodeURIComponent(p.name)}`} className="node-name">
                  {p.user.name || p.user.email}
                </Link>
                <div className="muted small">
                  {p.user.name ? `${p.user.email} · ${relayHost(p.relay_url)}` : relayHost(p.relay_url)}
                </div>
              </div>
              <div className="with-icon">
                {p.current && <span className="badge role-badge">current</span>}
                <ProfileStatus p={p} />
              </div>
            </div>
            <dl className="facts">
              <div>
                <dt>Relay</dt>
                <dd>
                  <code>{p.relay_url}</code>
                </dd>
              </div>
              <div>
                <dt>Session</dt>
                <dd>{p.valid ? `valid until ${dateTime(p.expires_at)}` : 'expired: sign in again'}</dd>
              </div>
              <div>
                <dt>Profile name</dt>
                <dd className="mono small">{p.name}</dd>
              </div>
            </dl>
            <div className="actions start">
              <Link href={`/profiles/${encodeURIComponent(p.name)}`} className="btn small">
                Teams
              </Link>
              {!p.current && (
                <button
                  type="button"
                  className="btn small"
                  onClick={() => {
                    setError(null)
                    client
                      .useProfile(p.name)
                      .then(() => profiles.reload())
                      .catch(setError)
                  }}
                >
                  Make current
                </button>
              )}
              {!p.valid && (
                <button type="button" className="btn small primary" onClick={() => navigate('/profiles?add=1')}>
                  Sign in again
                </button>
              )}
              <span className="spacer" />
              <button type="button" className="btn small ghost danger-text" onClick={() => setRemoving(p)}>
                Remove
              </button>
            </div>
          </li>
        ))}
      </ul>

      <AddProfileDialog
        open={adding}
        onClose={() => navigate('/profiles', { replace: true })}
        onAdded={() => profiles.reload()}
      />
      <ConfirmDialog
        open={removing !== null}
        title="Remove profile"
        confirmLabel="Remove profile"
        danger
        onClose={() => setRemoving(null)}
        onConfirm={async () => {
          await client.removeProfile(removing!.name)
          profiles.reload()
          links.reload()
        }}
      >
        <p>
          Sign out of <strong>{removing?.user.email}</strong> on {removing && relayHost(removing.relay_url)} and remove the
          profile?
        </p>
        {removing && linksOf(removing).length > 0 && (
          <p className="danger-text">
            This also removes {linksOf(removing).length === 1 ? 'the link' : `the ${linksOf(removing).length} links`} that
            this profile created ({linksOf(removing).map((l) => l.team_name).join(', ')}). Dens created through{' '}
            {linksOf(removing).length === 1 ? 'that link' : 'those links'} are deleted on this node.
          </p>
        )}
      </ConfirmDialog>
    </div>
  )
}

/** One profile: its teams, with links to team management and the account page. */
export function ProfilePage({ name }: { name: string }) {
  const { client } = useApp()
  const relay = useMemo(() => new RelayApi(client, '', name), [client, name])
  const profiles = usePoll((signal) => client.profiles(signal), 0, 'profiles')
  const p = profiles.data?.find((x) => x.name === name)
  const teams = usePoll(() => relay.teams(), 0, `profile-teams:${name}`)
  const [creating, setCreating] = useState(false)
  const [, navigate] = useLocation()
  const base = `/profiles/${encodeURIComponent(name)}`

  return (
    <div className="page">
      <nav aria-label="Breadcrumb" className="crumbs">
        <Link href="/profiles">Profiles</Link> <span aria-hidden="true">/</span> <span>{name}</span>
      </nav>
      <div className="page-head">
        <div>
          <h1>{p ? p.user.email : name}</h1>
          <p className="muted">{p ? <code>{p.relay_url}</code> : ' '}</p>
        </div>
        <div className="actions nowrap">
          <Link href={`${base}/account`} className="btn">
            Account
          </Link>
          <button type="button" className="btn primary" onClick={() => setCreating(true)} disabled={p && !p.valid}>
            Create team
          </button>
        </div>
      </div>
      {p && !p.valid && (
        <div className="callout warn" role="alert">
          <span>
            The session of this profile expired. <Link href="/profiles?add=1">Sign in again</Link> with the same relay.
          </span>
        </div>
      )}
      <ErrorNote error={teams.error} onRetry={teams.reload} />
      {teams.loading && <p className="muted">Loading teams…</p>}
      {teams.data && teams.data.length === 0 && <p className="muted">No teams on this relay.</p>}
      <ul className="node-grid" aria-label="Teams">
        {(teams.data ?? []).map((t) => (
          <li key={t.id} className="card node-card">
            <div className="node-card-head">
              <Link href={`${base}/teams/${encodeURIComponent(t.id)}/members`} className="node-name">
                {t.name}
              </Link>
              <span className="badge role-badge">{t.role}</span>
            </div>
            {plansOn(t) && <p className="muted small">{planName(t.plan)}</p>}
            <dl className="facts">
              <div>
                <dt>Members</dt>
                <dd>{t.usage.members}</dd>
              </div>
              <div>
                <dt>Nodes</dt>
                <dd>{t.usage.nodes}</dd>
              </div>
              <div>
                <dt>Dens</dt>
                <dd>{t.usage.dens}</dd>
              </div>
            </dl>
            <div className="actions start">
              <Link href={`${base}/teams/${encodeURIComponent(t.id)}/members`} className="btn small">
                Manage
              </Link>
              {plansOn(t) && (
                <Link href={`${base}/teams/${encodeURIComponent(t.id)}/plan`} className="btn small ghost">
                  Plan
                </Link>
              )}
            </div>
          </li>
        ))}
      </ul>
      <CreateTeamDialog
        relay={relay}
        plans={(teams.data ?? []).some((t) => plansOn(t))}
        open={creating}
        onClose={() => setCreating(false)}
        onCreated={(t) => navigate(`${base}/teams/${encodeURIComponent(t.id)}/members`)}
      />
    </div>
  )
}
