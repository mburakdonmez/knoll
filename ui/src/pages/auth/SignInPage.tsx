import { useState, type FormEvent, type ReactNode } from 'react'
import type { RelayApi } from '../../api/relay'
import { saveSessionToken } from '../../api/token'
import type { PlanCatalog, RelayInfo } from '../../api/types'
import { ErrorNote } from '../../components/ErrorNote'
import { Logo } from '../../components/Logo'
import { freeLimits, freeSeatsText, limitsText, relayPlansOn, seatText, usd } from '../../lib/seats'

type Mode = 'signin' | 'signup' | 'email'

interface Props {
  relay: RelayApi
  info: RelayInfo
  onSignedIn: () => void
  /** Sign-up with an invite: the email is fixed and the invite joins its team. */
  invite?: { token: string; email: string }
  /** Start in this mode (an invite for a new user starts with sign-up). */
  initialMode?: 'signin' | 'signup'
  /** Shown above the form, for example why sign-in is needed. */
  note?: ReactNode
  /** Render only the card, inside another page. */
  embedded?: boolean
}

export function SignInPage({ relay, info, onSignedIn, invite, initialMode = 'signin', note, embedded }: Props) {
  const [operator, setOperator] = useState(false)
  // A relay without owner takes the first account with its owner setup code, whatever the signup mode.
  const ownerSetup = !!info.owner_setup && !invite
  // Without email checks, the owner email signs up with the code too; other emails leave the field empty.
  const ownerEmailSetup = !!info.owner_setup_email
  const canSignUp = info.signup === 'open' || !!invite || operator || ownerSetup
  const [mode, setMode] = useState<Mode>((initialMode === 'signup' && canSignUp) || ownerSetup ? 'signup' : 'signin')
  const [name, setName] = useState('')
  const [email, setEmail] = useState(invite?.email ?? '')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [setupCode, setSetupCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [sentTo, setSentTo] = useState<string | null>(null)
  const signingUp = mode === 'signup' && canSignUp
  const deviceNote =
    !note && window.location.pathname === '/device' ? 'Sign in to approve the login of your other device.' : null

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    if (signingUp && password !== confirm) {
      setError(new Error('The two passwords are not the same.'))
      return
    }
    setBusy(true)
    try {
      if (mode === 'email') {
        await relay.emailLink(email.trim())
        setSentTo(email.trim())
        setBusy(false)
        return
      }
      const creds = { email: email.trim(), password, client: 'browser' }
      const session = signingUp
        ? await relay.signup({
            ...creds,
            name: name.trim() || undefined,
            invite: invite?.token,
            setup_code: ownerSetup ? setupCode.trim() : (ownerEmailSetup && setupCode.trim()) || undefined,
          })
        : await relay.login(creds)
      saveSessionToken(session.token)
      onSignedIn()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  const tab = (m: Mode, label: string) => (
    <button
      type="button"
      role="tab"
      aria-selected={mode === m}
      className={mode === m ? 'active' : ''}
      onClick={() => {
        setMode(m)
        setError(null)
        setSentTo(null)
      }}
    >
      {label}
    </button>
  )

  const card = (
    <div className="auth-card card">
      {!embedded && (
        <div className="auth-brand">
          <Logo size={44} />
          <div>
            <h1>Knoll</h1>
            <p className="muted small">
              {info.name || 'Relay'} · {info.version}
            </p>
          </div>
        </div>
      )}

      {(note || deviceNote) && (
        <div className="callout" role="note">
          {note ?? deviceNote}
        </div>
      )}

      {(canSignUp || info.email_login) && (
        <div className="segmented" role="tablist" aria-label="Sign-in method">
          {tab('signin', 'Sign in')}
          {info.email_login && !invite && tab('email', 'Email link')}
          {canSignUp && tab('signup', 'Sign up')}
        </div>
      )}

      {mode === 'email' && sentTo ? (
        <div className="stack" role="status">
          <h2 className="h3">Check your email</h2>
          <p>
            If an account exists for <strong>{sentTo}</strong>, it gets an email with a sign-in link. Open the link on
            this device. It works once.
          </p>
          <button type="button" className="btn" onClick={() => setSentTo(null)}>
            Use another email
          </button>
        </div>
      ) : (
        <form className="stack" onSubmit={(e) => void submit(e)}>
          <h2 className="h3">
            {signingUp ? 'Create an account' : mode === 'email' ? 'Email me a sign-in link' : 'Sign in to your relay'}
          </h2>
          {signingUp && (
            <label className="field">
              <span className="label">Name (optional)</span>
              <input value={name} onChange={(e) => setName(e.target.value)} autoComplete="name" maxLength={80} />
            </label>
          )}
          <label className="field">
            <span className="label">Email</span>
            <input
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              autoComplete="email"
              readOnly={!!invite && signingUp}
              required
              autoFocus={!invite}
            />
          </label>
          {mode !== 'email' && (
            <label className="field">
              <span className="label">Password</span>
              <input
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete={signingUp ? 'new-password' : 'current-password'}
                minLength={signingUp ? 8 : undefined}
                required
              />
            </label>
          )}
          {signingUp && (
            <label className="field">
              <span className="label">Password again</span>
              <input
                type="password"
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                autoComplete="new-password"
                required
              />
            </label>
          )}
          {signingUp && (ownerSetup || ownerEmailSetup) && (
            <label className="field">
              <span className="label">{ownerSetup ? 'Owner setup code' : 'Owner setup code (owner account only)'}</span>
              <input
                value={setupCode}
                onChange={(e) => setSetupCode(e.target.value)}
                autoComplete="off"
                spellCheck={false}
                placeholder="ABCD-EFGH-JKMN-PQRS"
                required={ownerSetup}
              />
              <span className="muted small">
                {ownerSetup
                  ? 'This relay has no owner yet. The first account becomes its owner.'
                  : 'This relay has no owner yet. The account with its owner email needs the code. Other accounts leave it empty.'}{' '}
                Find the code in the output of knoll serve, in the Knoll app on the relay machine, or in the file
                relay-setup-code of the Knoll home.
              </span>
            </label>
          )}
          <ErrorNote error={error} />
          <button type="submit" className="btn primary block" disabled={busy}>
            {busy
              ? 'Please wait…'
              : signingUp
                ? invite
                  ? 'Create account and join'
                  : 'Create account'
                : mode === 'email'
                  ? 'Email me a link'
                  : 'Sign in'}
          </button>
          {!canSignUp && (
            <p className="muted small">
              {info.signup === 'invite'
                ? 'Sign-up on this relay needs an invite. Open the invite link from your email.'
                : 'Sign-up is closed on this relay. Ask its owner for an account.'}{' '}
              <button type="button" className="link-button" onClick={() => setOperator(true)}>
                I operate this relay
              </button>
            </p>
          )}
        </form>
      )}

      {relayPlansOn(info) && <PlanBox plans={info.plans} />}
    </div>
  )

  return embedded ? card : <main className="auth-page">{card}</main>
}

/** The free limits and the seat price. Only for a relay with plans on. */
function PlanBox({ plans }: { plans: PlanCatalog }) {
  const seats = freeSeatsText(plans)
  return (
    <section className="plan-box" aria-label="Plan limits">
      <h2 className="h3">Plans</h2>
      <ul>
        <li>
          <strong>Free:</strong> {limitsText(freeLimits(plans))} per team
        </li>
        <li>
          <strong>Paid:</strong> {usd(plans.seat_price_usd)} per seat per month. {seatText(plans)}
          {seats && `; ${seats}`}.
        </li>
      </ul>
      <p className="muted small">Nodes are your own machines. Dens run on them, not on the relay.</p>
    </section>
  )
}
