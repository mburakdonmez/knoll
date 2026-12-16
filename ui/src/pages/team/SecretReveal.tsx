import { useState } from 'react'
import type { RelayApi } from '../../api/relay'
import type { SecretValue } from '../../api/types'
import { CopyButton } from '../../components/CopyButton'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { useCountdown } from '../../hooks/useCountdown'
import { REVEAL_SECONDS } from '../../lib/secrets'

interface Props {
  relay: RelayApi
  teamId: string
  /** The secret to reveal; null closes the dialog. */
  name: string | null
  version?: number
  /** A TOTP secret: the value is its seed, as an otpauth URI. */
  totp?: boolean
  onClose: () => void
}

/** Confirm, then show the value for REVEAL_SECONDS with a countdown and Copy. */
export function SecretReveal({ relay, teamId, name, version = 0, totp = false, onClose }: Props) {
  const [value, setValue] = useState<SecretValue | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const close = () => {
    setValue(null)
    setError(null)
    onClose()
  }

  const reveal = async () => {
    if (!name) return
    setBusy(true)
    setError(null)
    try {
      setValue(await relay.revealSecret(teamId, name, version))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const label = version ? `${name}, version ${version}` : name
  return (
    <Dialog open={name !== null} title={`${totp ? 'Reveal seed of' : 'Reveal'} ${name ?? ''}`} onClose={close}>
      {value ? (
        <RevealedValue value={value} onHide={close} />
      ) : (
        <div className="stack">
          <p>
            Show the value of <strong>{label}</strong>? The relay records this in the audit log. The value hides after{' '}
            {REVEAL_SECONDS} s.
          </p>
          {totp && (
            <p className="muted small">
              This is the TOTP seed as an otpauth URI, not a code. With the seed, a person can make every future code.
            </p>
          )}
          <ErrorNote error={error} />
          <div className="actions">
            <button type="button" className="btn" onClick={close} disabled={busy}>
              Cancel
            </button>
            <button type="button" className="btn primary" onClick={() => void reveal()} disabled={busy}>
              {busy ? 'Working…' : 'Show value'}
            </button>
          </div>
        </div>
      )}
    </Dialog>
  )
}

/** The value with its countdown. Mounted once for each reveal. */
export function RevealedValue({ value, onHide }: { value: SecretValue; onHide: () => void }) {
  const left = useCountdown(REVEAL_SECONDS, onHide)
  return (
    <div className="stack">
      {value.encoding === 'base64' && <p className="muted small">Binary value, shown as base64.</p>}
      <pre className="secret-value" aria-label={`Value of ${value.name}`}>
        {value.value}
      </pre>
      <div className="actions">
        <span className="muted small grow" role="timer" aria-live="off">
          Hides in {left} s
        </span>
        <CopyButton text={value.value} />
        <button type="button" className="btn primary" onClick={onHide}>
          Hide
        </button>
      </div>
    </div>
  )
}
