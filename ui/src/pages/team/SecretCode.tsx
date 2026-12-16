import { useEffect, useState } from 'react'
import type { RelayApi } from '../../api/relay'
import type { SecretOTP } from '../../api/types'
import { CopyButton } from '../../components/CopyButton'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { useCountdown } from '../../hooks/useCountdown'
import { groupCode } from '../../lib/totp'

interface Props {
  relay: RelayApi
  teamId: string
  /** The TOTP secret; null closes the dialog. */
  name: string | null
  onClose: () => void
}

/**
 * Shows the current code of a TOTP secret. Each code is an audit entry, so
 * the dialog never gets a new code by itself: New code asks the relay again.
 */
export function SecretCode({ relay, teamId, name, onClose }: Props) {
  return (
    <Dialog open={name !== null} title={`Code of ${name ?? ''}`} onClose={onClose}>
      {name !== null && <CodeLoader relay={relay} teamId={teamId} name={name} onClose={onClose} />}
    </Dialog>
  )
}

function CodeLoader({ relay, teamId, name, onClose }: Props & { name: string }) {
  const [otp, setOtp] = useState<SecretOTP | null>(null)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState<unknown>(null)
  // Each request makes a new code: `round` starts one.
  const [round, setRound] = useState(0)

  useEffect(() => {
    let live = true
    relay.secretOTP(teamId, name).then(
      (o) => {
        if (!live) return
        setOtp(o)
        setError(null)
        setBusy(false)
      },
      (err: unknown) => {
        if (!live) return
        setError(err)
        setBusy(false)
      },
    )
    return () => {
      live = false
    }
  }, [relay, teamId, name, round])

  const again = () => {
    setBusy(true)
    setRound((r) => r + 1)
  }

  return (
    <div className="stack">
      {otp && <ShownCode key={`${otp.code}:${otp.expires_at}`} otp={otp} busy={busy} onNew={again} />}
      {!otp && busy && <p className="muted">Getting the code…</p>}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose}>
          Done
        </button>
      </div>
    </div>
  )
}

/** The code, a ring that counts down to its expiry, Copy, and New code after the expiry. Mounted once for each code. */
export function ShownCode({ otp, busy, onNew }: { otp: SecretOTP; busy: boolean; onNew: () => void }) {
  // expires_in is relative to the answer, so a wrong browser clock does not change it.
  const left = useCountdown(otp.expires_in, () => {})
  const expired = left === 0
  const period = otp.period || otp.expires_in || 1
  const r = 20
  const length = 2 * Math.PI * r
  const part = Math.min(1, left / period)
  return (
    <div className="stack">
      <div className={expired ? 'totp-code expired' : 'totp-code'}>
        <span className="totp-digits mono" aria-label="Current code">
          {groupCode(otp.code)}
        </span>
        <svg className="totp-ring" viewBox="0 0 48 48" width="48" height="48" aria-hidden="true">
          <circle className="totp-ring-track" cx="24" cy="24" r={r} />
          <circle
            className="totp-ring-left"
            cx="24"
            cy="24"
            r={r}
            strokeDasharray={length}
            strokeDashoffset={length * (1 - part)}
            transform="rotate(-90 24 24)"
          />
          <text x="24" y="28" textAnchor="middle">
            {left}
          </text>
        </svg>
      </div>
      <div className="actions">
        <span className={expired ? 'small warn-text grow' : 'muted small grow'} role="timer" aria-live="off">
          {expired ? 'Expired' : `Expires in ${left} s`}
        </span>
        {expired ? (
          <button type="button" className="btn primary" onClick={onNew} disabled={busy}>
            {busy ? 'Working…' : 'New code'}
          </button>
        ) : (
          <CopyButton text={otp.code} label="Copy code" className="btn" />
        )}
      </div>
      <p className="muted small">The relay wrote an entry to the audit log of the secret. A new code makes a new entry.</p>
    </div>
  )
}
