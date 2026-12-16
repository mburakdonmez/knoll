import type { Settings } from '../api/types'
import { CopyButton } from './CopyButton'

/** The owner setup code of the relay of this process, while it has no owner. Only the local hub shows it. */
export function RelaySetupCode({ settings }: { settings: Settings }) {
  const code = settings.relay_setup_code
  if (!settings.relay_host || !code) return null
  return (
    <div className="callout stack tight" role="note" aria-label="Owner setup code">
      <p className="small">
        The relay has no owner yet. Create the owner account on it with this owner setup code: the first account, or
        the account with the owner email of the relay. Nobody can take the owner account before.
      </p>
      <div className="row">
        <code className="pairing-code">{code}</code>
        <CopyButton text={code} />
      </div>
    </div>
  )
}
