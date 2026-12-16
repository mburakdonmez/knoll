import { useEffect, useState, type FormEvent } from 'react'
import { useLocation, useSearch } from 'wouter'
import { isApiError } from '../../api/client'
import type { RelayApi } from '../../api/relay'
import type { DeviceInfo } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { dateTime, normalizeUserCode } from '../../lib/format'

type State =
  | { kind: 'enter' }
  | { kind: 'loading' }
  | { kind: 'pending'; device: DeviceInfo }
  | { kind: 'invalid'; error: unknown }
  | { kind: 'done'; approved: boolean; device: DeviceInfo }

/** /device?code=ABCD-EFGH: a signed-in user approves or denies a login of the CLI or an app. */
export function DevicePage({ relay }: { relay: RelayApi }) {
  const { me } = useApp()
  const search = useSearch()
  const [, navigate] = useLocation()
  const code = normalizeUserCode(new URLSearchParams(search).get('code') ?? '')
  const [result, setResult] = useState<{ code: string; state: State } | null>(null)
  const state: State = !code ? { kind: 'enter' } : result?.code === code ? result.state : { kind: 'loading' }
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  useEffect(() => {
    if (!code) return
    let cancelled = false
    relay
      .deviceInfo(code)
      .then((device) => !cancelled && setResult({ code, state: { kind: 'pending', device } }))
      .catch((err: unknown) => !cancelled && setResult({ code, state: { kind: 'invalid', error: err } }))
    return () => {
      cancelled = true
    }
  }, [relay, code])

  const decide = async (device: DeviceInfo, approve: boolean) => {
    setBusy(true)
    setError(null)
    try {
      await relay.deviceApprove(device.user_code, approve)
      setResult({ code, state: { kind: 'done', approved: approve, device } })
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const enter = (e: FormEvent) => {
    e.preventDefault()
    navigate(`/device?code=${encodeURIComponent(normalizeUserCode(typed))}`)
  }

  return (
    <div className="page narrow-page">
      <div className="page-head">
        <div>
          <h1>Approve a sign-in</h1>
          <p className="muted">Another device asks to sign in to {me.user?.email ?? 'your account'} on this relay.</p>
        </div>
      </div>

      {state.kind === 'loading' && <p className="muted">Checking the code…</p>}

      {state.kind === 'enter' && (
        <form className="card stack" onSubmit={enter}>
          <label className="field">
            <span className="label">Code shown on the other device</span>
            <input
              className="mono device-code-input"
              value={typed}
              onChange={(e) => setTyped(e.target.value.toUpperCase())}
              placeholder="ABCD-EFGH"
              autoComplete="one-time-code"
              required
              autoFocus
              spellCheck={false}
            />
          </label>
          <div className="actions start">
            <button type="submit" className="btn primary">
              Continue
            </button>
          </div>
        </form>
      )}

      {state.kind === 'invalid' && (
        <div className="card stack">
          <div className="callout error" role="alert">
            {isApiError(state.error, 'not_found')
              ? `The code ${code} is not valid or expired. Codes work for 10 minutes. Start the sign-in again on the other device.`
              : 'Cannot check this code.'}
          </div>
          {!isApiError(state.error, 'not_found') && <ErrorNote error={state.error} />}
          <div className="actions start">
            <button type="button" className="btn" onClick={() => navigate('/device')}>
              Enter another code
            </button>
          </div>
        </div>
      )}

      {state.kind === 'pending' && (
        <section className="card stack" aria-label="Sign-in request">
          <dl className="facts wide">
            <div>
              <dt>Device</dt>
              <dd>
                <strong>{state.device.client || 'Unknown client'}</strong>
              </dd>
            </div>
            <div>
              <dt>Code</dt>
              <dd>
                <code className="pairing-code">{state.device.user_code}</code>
              </dd>
            </div>
            <div>
              <dt>Expires</dt>
              <dd>{dateTime(state.device.expires_at)}</dd>
            </div>
          </dl>
          <div className="callout warn" role="note">
            Approve only if you started this sign-in yourself and the code is the same as on your device. The device gets
            full access to your account.
          </div>
          <ErrorNote error={error} />
          <div className="actions start">
            <button type="button" className="btn primary" disabled={busy} onClick={() => void decide(state.device, true)}>
              Approve
            </button>
            <button type="button" className="btn danger" disabled={busy} onClick={() => void decide(state.device, false)}>
              Deny
            </button>
          </div>
        </section>
      )}

      {state.kind === 'done' && (
        <div className={state.approved ? 'callout ok' : 'callout'} role="status">
          {state.approved
            ? `Approved. ${state.device.client || 'The device'} is now signed in. You can close this page.`
            : 'Denied. The device is not signed in.'}
        </div>
      )}
    </div>
  )
}
