import type { Pairing } from '../api/types'

export function PairingCode({ pairing }: { pairing: Pairing }) {
  return (
    <div className="pairing" aria-live="polite">
      <span className="label">Pairing code</span>
      <code className="pairing-code">{pairing.code}</code>
      <span className="muted small">Valid until {new Date(pairing.expires_at).toLocaleTimeString()}</span>
    </div>
  )
}
