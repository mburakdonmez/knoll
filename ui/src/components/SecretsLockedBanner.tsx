import { useState } from 'react'
import { Link } from 'wouter'
import { useLockedSecrets } from '../hooks/useLockedSecrets'
import { focusUnlock, joinNames, unlockHref } from '../lib/relays'
import { LockIcon } from './Icons'
import { CrossGlyph } from './engine/icons'

/** The locked relays that the user dismissed, for this browser session. */
export const DISMISS_KEY = 'knoll.secretsLocked.dismissed'

/**
 * On every page, under the top bar: the relays with a locked secret store. The operator gets an Unlock link for
 * each, a member the advice to ask the operator. Dismiss hides it for the session, until the list changes.
 */
export function SecretsLockedBanner() {
  const { locked, loaded } = useLockedSecrets()
  const [dismissed, setDismissed] = useState(() => sessionStorage.getItem(DISMISS_KEY))
  const signature = locked
    .map((l) => l.url)
    .sort()
    .join(' ')

  // All unlocked: a new lock later shows again, also on the same relays.
  if (loaded && locked.length === 0 && dismissed !== null) {
    sessionStorage.removeItem(DISMISS_KEY)
    setDismissed(null)
  }

  if (locked.length === 0 || dismissed === signature) return null
  const names = locked.map((l) => l.name)
  const asks = locked.filter((l) => !l.operator).map((l) => l.name)
  const unlocks = locked.filter((l) => l.operator)
  const dismiss = () => {
    sessionStorage.setItem(DISMISS_KEY, signature)
    setDismissed(signature)
  }

  return (
    <div className="callout warn secrets-locked-banner" role="region" aria-label="Locked secrets">
      <div className="secrets-locked-text">
        <LockIcon size={16} />
        <span>
          <strong>Secrets are locked on {locked.length === 1 ? names[0] : `${locked.length} relays: ${joinNames(names)}`}.</strong> Dens that use
          secrets do not start.
          {asks.length > 0 &&
            (asks.length === locked.length
              ? ' Ask the relay operator to unlock them.'
              : ` Ask the operator of ${joinNames(asks)} to unlock them.`)}
        </span>
      </div>
      <div className="actions">
        {unlocks.map((l) => (
          <Link key={l.url} href={unlockHref(l.url)} className="btn small primary" onClick={() => window.setTimeout(focusUnlock)}>
            {locked.length === 1 ? 'Unlock' : `Unlock ${l.name}`}
          </Link>
        ))}
        <button type="button" className="btn ghost icon small" aria-label="Dismiss" title="Dismiss" onClick={dismiss}>
          <CrossGlyph size={14} />
        </button>
      </div>
    </div>
  )
}
