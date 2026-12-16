import { useEffect, useState, type ReactNode } from 'react'
import { useLocation, useSearch } from 'wouter'
import type { RelayApi } from '../../api/relay'
import { isApiError } from '../../api/client'
import { saveSessionToken } from '../../api/token'
import { ErrorNote } from '../../components/ErrorNote'
import { Logo } from '../../components/Logo'

// Email tokens work once. React runs effects twice in development, so each
// token is sent only once per page load.
const sent = new Map<string, Promise<unknown>>()
function once<T>(key: string, fn: () => Promise<T>): Promise<T> {
  let p = sent.get(key) as Promise<T> | undefined
  if (!p) {
    p = fn()
    sent.set(key, p)
  }
  return p
}

type Result = { kind: 'working' } | { kind: 'ok' } | { kind: 'error'; error: unknown }

function useTokenCall(name: string, call: (token: string) => Promise<void>): { token: string; result: Result } {
  const token = new URLSearchParams(useSearch()).get('token') ?? ''
  const [result, setResult] = useState<{ token: string; result: Result } | null>(null)

  useEffect(() => {
    if (!token) return
    let cancelled = false
    once(`${name}:${token}`, () => call(token))
      .then(() => !cancelled && setResult({ token, result: { kind: 'ok' } }))
      .catch((error: unknown) => !cancelled && setResult({ token, result: { kind: 'error', error } }))
    return () => {
      cancelled = true
    }
  }, [name, call, token])

  if (!token) return { token, result: { kind: 'error', error: new Error('The link has no token. Open the full link from the email.') } }
  return { token, result: result?.token === token ? result.result : { kind: 'working' } }
}

function Shell({ title, children }: { title: string; children: ReactNode }) {
  return (
    <main className="auth-page">
      <div className="auth-card card stack">
        <div className="auth-brand">
          <Logo size={44} />
          <h1>{title}</h1>
        </div>
        {children}
      </div>
    </main>
  )
}

/** /login/email?token=we_…: the sign-in link from the email. */
export function EmailLinkPage({ relay, onSignedIn }: { relay: RelayApi; onSignedIn: () => void }) {
  const [, navigate] = useLocation()
  const [call] = useState(() => async (token: string) => {
    const session = await relay.emailLinkVerify(token)
    saveSessionToken(session.token)
  })
  const { result } = useTokenCall('email-link', call)

  useEffect(() => {
    if (result.kind !== 'ok') return
    navigate('/', { replace: true })
    onSignedIn()
  }, [result.kind, navigate, onSignedIn])

  return (
    <Shell title="Signing you in">
      {result.kind === 'working' && <p className="muted">Checking the sign-in link…</p>}
      {result.kind === 'ok' && <p role="status">Signed in. Opening Knoll…</p>}
      {result.kind === 'error' && (
        <>
          <div className="callout error" role="alert">
            This sign-in link does not work. It may have expired or been used already. Request a new link.
          </div>
          {!isApiError(result.error, 'unauthorized') && !isApiError(result.error, 'not_found') && <ErrorNote error={result.error} />}
          <a className="btn primary" href="/">
            Back to sign-in
          </a>
        </>
      )}
    </Shell>
  )
}

/** /verify-email?token=wv_…: confirms the email address of an account. */
export function VerifyEmailPage({ relay, onDone }: { relay: RelayApi; onDone: () => void }) {
  const [, navigate] = useLocation()
  const [call] = useState(() => (token: string) => relay.verifyEmail(token))
  const { result } = useTokenCall('verify-email', call)
  return (
    <Shell title="Confirm your email">
      {result.kind === 'working' && <p className="muted">Confirming your email…</p>}
      {result.kind === 'ok' && (
        <>
          <div className="callout ok" role="status">
            Your email is confirmed.
          </div>
          <button
            type="button"
            className="btn primary"
            onClick={() => {
              navigate('/', { replace: true })
              onDone()
            }}
          >
            Open Knoll
          </button>
        </>
      )}
      {result.kind === 'error' && (
        <>
          <div className="callout error" role="alert">
            This confirmation link does not work. It may have expired or been used already. Sign in and send a new one.
          </div>
          {!isApiError(result.error, 'unauthorized') && !isApiError(result.error, 'not_found') && <ErrorNote error={result.error} />}
          <a className="btn" href="/">
            Open Knoll
          </a>
        </>
      )}
    </Shell>
  )
}

/** Signed in, but the relay needs a confirmed email first. */
export function UnverifiedPage({ relay, onSignOut, onRetry }: { relay: RelayApi; onSignOut: () => void; onRetry: () => void }) {
  const [busy, setBusy] = useState(false)
  const [sent, setSent] = useState(false)
  const [error, setError] = useState<unknown>(null)
  return (
    <Shell title="Confirm your email">
      <p>This relay needs a confirmed email. Open the link in the email that the relay sent you, then select Continue.</p>
      {sent && (
        <div className="callout ok" role="status">
          A new email is on its way.
        </div>
      )}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn ghost" onClick={onSignOut}>
          Sign out
        </button>
        <button
          type="button"
          className="btn"
          disabled={busy}
          onClick={() => {
            setBusy(true)
            setError(null)
            relay
              .verifyEmail('')
              .then(() => setSent(true))
              .catch(setError)
              .finally(() => setBusy(false))
          }}
        >
          Send the email again
        </button>
        <button type="button" className="btn primary" onClick={onRetry}>
          Continue
        </button>
      </div>
    </Shell>
  )
}
