import { useEffect, useState, type FormEvent } from 'react'
import { isApiError } from '../api/client'
import type { DeviceAuth, Profile, ProfileLoginMethod } from '../api/types'
import { useApp } from '../app-context'
import { Dialog } from './Dialog'
import { ErrorNote } from './ErrorNote'
import { CopyButton } from './CopyButton'
import { relayHost } from '../lib/format'
import { openExternal } from '../lib/openExternal'

interface Props {
  open: boolean
  onClose: () => void
  onAdded: (p: Profile) => void
  /** A fixed relay: the dialog skips the URL step and adds an account on this relay. */
  relayUrl?: string
}

const METHODS: { id: ProfileLoginMethod; label: string; help: string }[] = [
  { id: 'device', label: 'Browser', help: 'Approve the sign-in in a browser where you are signed in to the relay.' },
  { id: 'password', label: 'Password', help: 'Sign in or sign up with an email and a password.' },
  { id: 'token', label: 'One-time token', help: 'Paste a login token from Account → Sign in another device.' },
]

/** Adds a relay account (profile) on a local hub: relay URL, then one login form. With relayUrl, only the login form. */
export function AddProfileDialog({ open, onClose, onAdded, relayUrl }: Props) {
  const { client } = useApp()
  const [urlStep, setStep] = useState<'url' | 'login'>('url')
  const [typedUrl, setUrl] = useState('')
  const step = relayUrl ? 'login' : urlStep
  const url = relayUrl ?? typedUrl
  const [name, setName] = useState('')
  const [method, setMethod] = useState<ProfileLoginMethod>('device')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [signup, setSignup] = useState(false)
  const [setupCode, setSetupCode] = useState('')
  const [token, setToken] = useState('')
  const [device, setDevice] = useState<DeviceAuth | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [openFailed, setOpenFailed] = useState(false)

  const reset = () => {
    setStep('url')
    setMethod('device')
    setPassword('')
    setToken('')
    setDevice(null)
    setBusy(false)
    setError(null)
  }
  const close = () => {
    reset()
    onClose()
  }
  const finish = (p: Profile) => {
    reset()
    setUrl('')
    setName('')
    setEmail('')
    onAdded(p)
    onClose()
  }

  // Device login: poll until the user approves in the browser.
  useEffect(() => {
    if (!device) return
    let cancelled = false
    let timer: number | undefined
    const deadline = Date.now() + device.expires_in * 1000
    const poll = async () => {
      if (cancelled) return
      if (Date.now() > deadline) {
        setError(new Error('The code expired. Start again.'))
        setDevice(null)
        return
      }
      try {
        const r = await client.profileLoginPoll({ relay_url: url.trim(), device_code: device.device_code, name: name.trim() || undefined })
        if (cancelled) return
        if (r.profile) finish(r.profile)
        else timer = window.setTimeout(() => void poll(), Math.max(1, device.interval) * 1000)
      } catch (err) {
        if (cancelled) return
        if (isApiError(err) && err.status === 428) {
          timer = window.setTimeout(() => void poll(), Math.max(1, device.interval) * 1000)
          return
        }
        setError(isApiError(err, 'forbidden') ? new Error('The sign-in was denied in the browser.') : err)
        setDevice(null)
      }
    }
    timer = window.setTimeout(() => void poll(), Math.max(1, device.interval) * 1000)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
    // finish and the form values are read at poll time on purpose.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [device, client])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    if (step === 'url') {
      try {
        const u = new URL(url.trim())
        if (u.protocol !== 'https:' && u.protocol !== 'http:') throw new Error()
        setStep('login')
      } catch {
        setError(new Error('Enter the full relay URL, for example https://relay.example.org.'))
      }
      return
    }
    setBusy(true)
    try {
      const base = { relay_url: url.trim(), name: name.trim() || undefined }
      const r =
        method === 'password'
          ? await client.profileLogin({
              ...base,
              method,
              email: email.trim(),
              password,
              signup,
              setup_code: (signup && setupCode.trim()) || undefined,
            })
          : method === 'token'
            ? await client.profileLogin({ ...base, method, token: token.trim() })
            : await client.profileLogin({ ...base, method })
      if (r.profile) {
        finish(r.profile)
        return
      }
      if (r.device) {
        setDevice(r.device)
        void openExternal(client, r.device.verification_uri_complete).catch(() => setOpenFailed(true))
      }
      setBusy(false)
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} title={relayUrl ? `Add an account on ${relayHost(relayUrl)}` : 'Add a relay account'} onClose={close}>
      <form className="stack" onSubmit={(e) => void submit(e)}>
        {step === 'url' ? (
          <>
            <p className="muted small">
              A profile is one account on one relay. Its teams and nodes show up here, and the knoll command can use it.
            </p>
            <label className="field">
              <span className="label">Relay URL</span>
              <input
                type="url"
                value={url}
                onChange={(e) => setUrl(e.target.value)}
                placeholder="https://relay.example.org"
                required
                autoFocus
                spellCheck={false}
              />
              <span className="help">Use https. Plain http works only for a relay on this machine.</span>
            </label>
            <details className="small">
              <summary>Profile name</summary>
              <label className="field">
                <span className="label">Name (default: email@relay host)</span>
                <input value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} />
              </label>
            </details>
          </>
        ) : (
          <>
            <p className="small">
              Relay: <code>{url.trim()}</code>
              {!relayUrl && (
                <>
                  {' '}
                  <button type="button" className="link-button" onClick={reset}>
                    Change
                  </button>
                </>
              )}
            </p>
            <div className="segmented" role="tablist" aria-label="Sign-in method">
              {METHODS.map((m) => (
                <button
                  key={m.id}
                  type="button"
                  role="tab"
                  aria-selected={method === m.id}
                  className={method === m.id ? 'active' : ''}
                  disabled={!!device}
                  onClick={() => {
                    setMethod(m.id)
                    setError(null)
                  }}
                >
                  {m.label}
                </button>
              ))}
            </div>
            <p className="muted small">{METHODS.find((m) => m.id === method)?.help}</p>
            {method === 'password' && (
              <>
                <label className="field">
                  <span className="label">Email</span>
                  <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} autoComplete="email" required />
                </label>
                <label className="field">
                  <span className="label">Password</span>
                  <input
                    type="password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    autoComplete={signup ? 'new-password' : 'current-password'}
                    minLength={signup ? 8 : undefined}
                    required
                  />
                </label>
                <label className="inline-field">
                  <input type="checkbox" checked={signup} onChange={(e) => setSignup(e.target.checked)} />
                  <span>Create a new account on this relay</span>
                </label>
                {signup && (
                  <label className="field">
                    <span className="label">Owner setup code (optional)</span>
                    <input
                      value={setupCode}
                      onChange={(e) => setSetupCode(e.target.value)}
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="ABCD-EFGH-JKMN-PQRS"
                    />
                    <span className="help">Only for the first account on a new relay. That account becomes the owner.</span>
                  </label>
                )}
              </>
            )}
            {method === 'token' && (
              <label className="field">
                <span className="label">One-time login token</span>
                <input
                  className="mono"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                  placeholder="wl_…"
                  required
                  spellCheck={false}
                  autoComplete="off"
                />
              </label>
            )}
            {method === 'device' && device && (
              <div className="device-box stack tight" aria-live="polite">
                <span className="label">Code</span>
                <code className="pairing-code">{device.user_code}</code>
                <p className="small">
                  A browser window opens the approval page. Check that it shows this code, then select Approve. Waiting…
                </p>
                <div className="actions start">
                  <button
                    type="button"
                    className="btn small"
                    onClick={() => {
                      setOpenFailed(false)
                      openExternal(client, device.verification_uri_complete).catch(() => setOpenFailed(true))
                    }}
                  >
                    Open the approval page
                  </button>
                  <CopyButton text={device.verification_uri_complete} label="Copy link" />
                </div>
                {openFailed && <p className="small danger">The browser did not open. Copy the link and open it yourself.</p>}
              </div>
            )}
          </>
        )}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={close}>
            Cancel
          </button>
          {!(step === 'login' && method === 'device' && device) && (
            <button type="submit" className="btn primary" disabled={busy}>
              {busy
                ? 'Please wait…'
                : step === 'url'
                  ? 'Continue'
                  : method === 'device'
                    ? 'Sign in with the browser'
                    : method === 'token'
                      ? 'Sign in with the token'
                      : signup
                        ? 'Sign up'
                        : 'Sign in'}
            </button>
          )}
        </div>
      </form>
    </Dialog>
  )
}
