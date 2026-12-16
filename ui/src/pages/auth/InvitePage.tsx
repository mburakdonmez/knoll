import { useEffect, useState } from 'react'
import { useLocation, useSearch } from 'wouter'
import type { RelayApi } from '../../api/relay'
import { saveTeam } from '../../api/token'
import type { InviteInfo, Me, RelayInfo } from '../../api/types'
import { ErrorNote } from '../../components/ErrorNote'
import { Logo } from '../../components/Logo'
import { dateTime } from '../../lib/format'
import { SignInPage } from './SignInPage'

interface Props {
  relay: RelayApi
  info: RelayInfo
  /** Null when nobody is signed in. */
  me: Me | null
  pathToken?: string
  onSignedIn: () => void
}

/** /invite?token=wi_… (or /invite/<token>): see the invite, then accept it signed in or sign up with it. */
export function InvitePage({ relay, info, me, pathToken, onSignedIn }: Props) {
  const search = useSearch()
  const [, navigate] = useLocation()
  const token = pathToken ?? new URLSearchParams(search).get('token') ?? ''
  const [invite, setInvite] = useState<InviteInfo | null>(null)
  const [loadError, setLoadError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  useEffect(() => {
    if (!token) return
    let cancelled = false
    relay
      .inviteInfo(token)
      .then((i) => !cancelled && setInvite(i))
      .catch((err: unknown) => !cancelled && setLoadError(err))
    return () => {
      cancelled = true
    }
  }, [relay, token])

  const accept = async () => {
    setBusy(true)
    setError(null)
    try {
      const team = await relay.acceptInvite(token)
      saveTeam(team.id)
      navigate('/', { replace: true })
      onSignedIn()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  const head = (
    <div className="auth-brand">
      <Logo size={44} />
      <div>
        <h1>Team invite</h1>
        <p className="muted small">{info.name || 'Knoll relay'}</p>
      </div>
    </div>
  )

  if (!token || loadError) {
    return (
      <main className="auth-page">
        <div className="auth-card card stack">
          {head}
          <div className="callout error" role="alert">
            This invite link is not valid. It may have expired or been used. Ask the team manager for a new invite.
          </div>
          {loadError ? <ErrorNote error={loadError} /> : null}
          <a className="btn" href="/">
            Open Knoll
          </a>
        </div>
      </main>
    )
  }
  if (!invite) {
    return (
      <div className="center-page" aria-busy="true">
        <Logo size={48} />
        <p className="muted">Opening the invite…</p>
      </div>
    )
  }

  const summary = (
    <section className="stack invite-summary" aria-label="Invite">
      <p>
        You are invited to join <strong>{invite.team_name}</strong> as <strong>{invite.role}</strong>.
      </p>
      <p className="muted small">
        For {invite.email}. Valid until {dateTime(invite.expires_at)}.
      </p>
    </section>
  )

  if (me?.user) {
    const otherEmail = me.user.email.toLowerCase() !== invite.email.toLowerCase()
    return (
      <main className="auth-page">
        <div className="auth-card card stack">
          {head}
          {summary}
          {otherEmail && (
            <div className="callout warn" role="note">
              You are signed in as {me.user.email}. The invite is for {invite.email}. The relay may refuse it.
            </div>
          )}
          <ErrorNote error={error} />
          <div className="actions">
            <a className="btn" href="/">
              Not now
            </a>
            <button type="button" className="btn primary" disabled={busy} onClick={() => void accept()}>
              {busy ? 'Joining…' : `Join ${invite.team_name}`}
            </button>
          </div>
        </div>
      </main>
    )
  }

  return (
    <main className="auth-page">
      <div className="stack invite-flow">
        <div className="auth-card card stack">
          {head}
          {summary}
          <p className="muted small">
            {invite.has_user
              ? 'Sign in with this email to accept.'
              : 'Create your account with this email. The invite joins you to the team and confirms your email.'}
          </p>
          <ErrorNote error={error} />
        </div>
        <SignInPage
          embedded
          relay={relay}
          info={info}
          invite={invite.has_user ? undefined : { token, email: invite.email }}
          initialMode={invite.has_user ? 'signin' : 'signup'}
          onSignedIn={() => {
            // Sign-up with the invite token joined already; a sign-in still has to accept.
            if (invite.has_user) void accept()
            else {
              navigate('/', { replace: true })
              onSignedIn()
            }
          }}
        />
      </div>
    </main>
  )
}
