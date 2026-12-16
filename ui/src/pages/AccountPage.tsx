import { useState, type FormEvent, type ReactNode } from 'react'
import { Link } from 'wouter'
import type { RelayApi } from '../api/relay'
import type { APIToken, LoginToken, User } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { CopyField } from '../components/CopyButton'
import { ErrorNote } from '../components/ErrorNote'
import { Section } from '../components/Section'
import { usePoll } from '../hooks/usePoll'
import { dateTime, relativeTime } from '../lib/format'

/** The signed-in user on one relay: name, password, sessions, tokens. */
export function AccountPage({ relay }: { relay: RelayApi }) {
  const { client } = useApp()
  const who = usePoll(() => relay.me(), 0, `relay-me:${relay.prefix}`)
  const profiles = usePoll(
    (signal) => (relay.profile === undefined ? Promise.resolve([]) : client.profiles(signal)),
    0,
    `account-profiles:${relay.prefix}`,
  )
  const relayUrl = relay.profile === undefined ? relay.relayUrl : (profiles.data?.find((p) => p.name === relay.profile)?.relay_url ?? '')
  const user = who.data?.user

  return (
    <div className="page settings">
      {relay.profile !== undefined && (
        <nav aria-label="Breadcrumb" className="crumbs">
          <Link href="/profiles">Profiles</Link> <span aria-hidden="true">/</span>{' '}
          <Link href={`/profiles/${encodeURIComponent(relay.profile)}`}>{relay.profile}</Link>{' '}
          <span aria-hidden="true">/</span> <span>Account</span>
        </nav>
      )}
      <div className="page-head">
        <div>
          <h1>Account</h1>
          <p className="muted">
            {user ? user.email : ' '}
            {relayUrl && ` on ${relayUrl}`}
          </p>
        </div>
      </div>
      <ErrorNote error={who.error} onRetry={who.reload} />
      {who.loading && <p className="muted">Loading your account…</p>}
      {user && (
        <>
          <NameCard relay={relay} user={user} onSaved={who.reload} />
          <PasswordCard relay={relay} noPassword={!!who.data?.no_password} onSaved={who.reload} />
          <LoginTokenCard relay={relay} relayUrl={relayUrl} />
          <SessionsCard relay={relay} />
          <TokensCard relay={relay} relayUrl={relayUrl} />
        </>
      )}
    </div>
  )
}

function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [done, setDone] = useState(false)
  const run = async (fn: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    setDone(false)
    try {
      await fn()
      setDone(true)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, done, run }
}

function Saved({ show, children = 'Saved.' }: { show: boolean; children?: ReactNode }) {
  return show ? (
    <span className="ok-text small" role="status">
      {children}
    </span>
  ) : null
}

function NameCard({ relay, user, onSaved }: { relay: RelayApi; user: User; onSaved: () => void }) {
  const { reloadMe } = useApp()
  const [name, setName] = useState(user.name ?? '')
  const a = useAction()
  const submit = (e: FormEvent) => {
    e.preventDefault()
    void a.run(async () => {
      await relay.updateMe(name.trim())
      onSaved()
      void reloadMe().catch(() => {})
    })
  }
  return (
    <Section title="Profile">
      <form className="stack" onSubmit={submit}>
        <div className="row">
          <label className="field">
            <span className="label">Name</span>
            <input value={name} onChange={(e) => setName(e.target.value)} maxLength={80} autoComplete="name" />
          </label>
          <div className="field">
            <span className="label">Email</span>
            <span className="with-icon">
              {user.email}
              <span className={`badge ${user.email_verified ? 'state-running' : 'state-stopped'}`}>
                {user.email_verified ? 'Confirmed' : 'Not confirmed'}
              </span>
            </span>
          </div>
        </div>
        <ErrorNote error={a.error} />
        <div className="actions start">
          <button type="submit" className="btn primary" disabled={a.busy}>
            {a.busy ? 'Saving…' : 'Save'}
          </button>
          <Saved show={a.done} />
        </div>
      </form>
    </Section>
  )
}

/** Change the password. Without a password yet (created by the operator, or after a reset): set the first one. */
function PasswordCard({ relay, noPassword, onSaved }: { relay: RelayApi; noPassword: boolean; onSaved: () => void }) {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [again, setAgain] = useState('')
  const a = useAction()
  const submit = (e: FormEvent) => {
    e.preventDefault()
    void a.run(async () => {
      if (next !== again) throw new Error('The two new passwords are not the same.')
      // The relay ignores the current password when the account has none.
      await relay.changePassword(noPassword ? '' : current, next)
      setCurrent('')
      setNext('')
      setAgain('')
      if (noPassword) onSaved()
    })
  }
  return (
    <Section
      title={noPassword ? 'Set a password' : 'Password'}
      description={
        noPassword
          ? 'Your account has no password yet. Set one to sign in with your email and password.'
          : 'Other sessions stay signed in. Revoke them below if you need to.'
      }
    >
      <form className="stack" onSubmit={submit}>
        <div className="row">
          {!noPassword && (
            <label className="field">
              <span className="label">Current password</span>
              <input type="password" value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" required />
            </label>
          )}
          <label className="field">
            <span className="label">New password</span>
            <input type="password" value={next} onChange={(e) => setNext(e.target.value)} autoComplete="new-password" minLength={8} required />
          </label>
          <label className="field">
            <span className="label">New password again</span>
            <input type="password" value={again} onChange={(e) => setAgain(e.target.value)} autoComplete="new-password" required />
          </label>
        </div>
        <ErrorNote error={a.error} />
        <div className="actions start">
          <button type="submit" className="btn primary" disabled={a.busy}>
            {a.busy ? 'Saving…' : noPassword ? 'Set password' : 'Change password'}
          </button>
          <Saved show={a.done}>Password saved.</Saved>
        </div>
      </form>
    </Section>
  )
}

function LoginTokenCard({ relay, relayUrl }: { relay: RelayApi; relayUrl: string }) {
  const { me } = useApp()
  const [token, setToken] = useState<LoginToken | null>(null)
  const a = useAction()
  return (
    <Section
      title="Sign in another device"
      description="A one-time login token signs in the knoll command or another app without your password. It works once, for 10 minutes."
    >
      {token && (
        <div className="stack tight">
          <CopyField value={token.token} label="Login token" />
          <CopyField value={`knoll login --relay ${relayUrl} --token ${token.token}`} label="Command" />
          <p className="muted small">Valid until {dateTime(token.expires_at)}. Anyone with it can sign in as you once.</p>
        </div>
      )}
      <ErrorNote error={a.error} />
      <div className="actions start">
        <button type="button" className="btn primary" disabled={a.busy} onClick={() => void a.run(async () => setToken(await relay.loginToken()))}>
          {a.busy ? 'Creating…' : token ? 'New login token' : 'Create login token'}
        </button>
        {me.context === 'relay' && (
          <Link href="/device" className="btn">
            Enter a device code
          </Link>
        )}
      </div>
    </Section>
  )
}

function SessionsCard({ relay }: { relay: RelayApi }) {
  const sessions = usePoll(() => relay.sessions(), 0, `sessions:${relay.prefix}`)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState<string | null>(null)
  return (
    <Section title="Sessions" description="Every browser, app and CLI that is signed in to this account.">
      <ErrorNote error={sessions.error ?? error} onRetry={sessions.reload} />
      {sessions.data && (
        <div className="table-wrap flush">
          <table className="table">
            <caption className="sr-only">Sessions</caption>
            <thead>
              <tr>
                <th scope="col">Client</th>
                <th scope="col">Last used</th>
                <th scope="col">Expires</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {sessions.data.map((s) => (
                <tr key={s.id}>
                  <td>
                    {s.client || 'Unknown client'}
                    {s.current && (
                      <>
                        {' '}
                        <span className="badge state-running">This session</span>
                      </>
                    )}
                  </td>
                  <td className="small muted">{relativeTime(s.last_used_at)}</td>
                  <td className="small muted">{dateTime(s.expires_at)}</td>
                  <td>
                    <div className="actions end">
                      {!s.current && (
                        <button
                          type="button"
                          className="btn small ghost danger-text"
                          disabled={busy === s.id}
                          aria-label={`Revoke session ${s.client}`}
                          onClick={() => {
                            setBusy(s.id)
                            setError(null)
                            relay
                              .revokeSession(s.id)
                              .then(() => sessions.reload())
                              .catch(setError)
                              .finally(() => setBusy(null))
                          }}
                        >
                          Revoke
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Section>
  )
}

function TokensCard({ relay, relayUrl }: { relay: RelayApi; relayUrl: string }) {
  const tokens = usePoll(() => relay.tokens(), 0, `tokens:${relay.prefix}`)
  const teams = usePoll(() => relay.teams(), 0, `teams:${relay.prefix}`)
  const [name, setName] = useState('')
  const [team, setTeam] = useState('')
  const [days, setDays] = useState('90')
  const [created, setCreated] = useState<APIToken | null>(null)
  const [revoking, setRevoking] = useState<APIToken | null>(null)
  const a = useAction()
  const teamName = new Map((teams.data ?? []).map((t) => [t.id, t.name]))

  const submit = (e: FormEvent) => {
    e.preventDefault()
    void a.run(async () => {
      const t = await relay.createToken({
        name: name.trim(),
        team_id: team || undefined,
        expires_in_days: Number(days) || undefined,
      })
      setCreated(t)
      setName('')
      tokens.reload()
    })
  }

  return (
    <Section title="API tokens" description="Long-lived tokens for CI, scripts and MCP over HTTP. Use one as a bearer token.">
      {created?.token && (
        <div className="callout ok stack tight" role="status">
          <span>
            <strong>Copy the token now.</strong> The relay shows it only once.
          </span>
          <CopyField value={created.token} label="API token" />
          <CopyField value={`knoll login --relay ${relayUrl} --api-token ${created.token}`} label="Command" />
        </div>
      )}
      <form className="row align-end" onSubmit={submit} aria-label="Create an API token">
        <label className="field grow">
          <span className="label">Name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="ci" required maxLength={64} />
        </label>
        <label className="field">
          <span className="label">Team</span>
          <select value={team} onChange={(e) => setTeam(e.target.value)}>
            <option value="">All my teams</option>
            {(teams.data ?? []).map((t) => (
              <option key={t.id} value={t.id}>
                Only {t.name}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="label">Expires</span>
          <select value={days} onChange={(e) => setDays(e.target.value)}>
            <option value="30">in 30 days</option>
            <option value="90">in 90 days</option>
            <option value="365">in 1 year</option>
            <option value="0">never</option>
          </select>
        </label>
        <button type="submit" className="btn primary" disabled={a.busy}>
          {a.busy ? 'Creating…' : 'Create token'}
        </button>
      </form>
      <ErrorNote error={a.error ?? tokens.error} onRetry={tokens.reload} />
      {tokens.data && tokens.data.length === 0 && <p className="muted small">No API tokens.</p>}
      {tokens.data && tokens.data.length > 0 && (
        <div className="table-wrap flush">
          <table className="table">
            <caption className="sr-only">API tokens</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Token</th>
                <th scope="col">Team</th>
                <th scope="col">Last used</th>
                <th scope="col">Expires</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {tokens.data.map((t) => (
                <tr key={t.id}>
                  <td>{t.name}</td>
                  <td className="mono small">{t.prefix}…</td>
                  <td className="small">{t.team_id ? (teamName.get(t.team_id) ?? t.team_id) : 'All teams'}</td>
                  <td className="small muted">{t.last_used_at ? relativeTime(t.last_used_at) : 'never'}</td>
                  <td className="small muted">{t.expires_at ? dateTime(t.expires_at) : 'never'}</td>
                  <td>
                    <div className="actions end">
                      <button
                        type="button"
                        className="btn small ghost danger-text"
                        aria-label={`Revoke token ${t.name}`}
                        onClick={() => setRevoking(t)}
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
        title="Revoke API token"
        confirmLabel="Revoke token"
        danger
        onClose={() => setRevoking(null)}
        onConfirm={async () => {
          await relay.revokeToken(revoking!.id)
          if (created?.id === revoking!.id) setCreated(null)
          tokens.reload()
        }}
      >
        <p>
          Revoke <strong>{revoking?.name}</strong>? Scripts that use it stop to work at once.
        </p>
      </ConfirmDialog>
    </Section>
  )
}
