import type { RelayApi } from '../api/relay'
import type { SecretsHealth, SecretsStoreStatus } from '../api/types'
import { usePoll } from '../hooks/usePoll'
import { count, dateTime, relayHost } from '../lib/format'
import { announceSecretsStore } from '../lib/secrets'
import { ErrorNote } from './ErrorNote'
import { StoreChoice } from './secrets/StoreChoice'
import { StoreKeyActions, UnlockForm } from './secrets/StoreKeyActions'

const HEALTH: Record<SecretsHealth, { cls: string; label: string }> = {
  ok: { cls: 'state-running', label: 'Ready' },
  locked: { cls: 'state-creating', label: 'Locked' },
  missing_key: { cls: 'state-error', label: 'Key missing' },
  error: { cls: 'state-error', label: 'Error' },
  off: { cls: '', label: 'Off' },
}

/**
 * The master key store of a relay for its operator (GET /api/v1/admin/secrets). Show it only to the operator of a
 * relay with the secrets feature. With `manage` (relay feature secrets_admin) the operator can unlock, lock,
 * rotate, back up, restore and choose the store; without it the card only reads.
 */
export function SecretsStoreCard({
  relay,
  manage = false,
  relayName,
  onChanged,
}: {
  relay: RelayApi
  manage?: boolean
  relayName?: string
  /** Runs after an action changed the store state (the relay info shows the health). */
  onChanged?: () => void
}) {
  const st = usePoll(() => relay.adminSecrets(), 0, `admin-secrets:${relay.relayUrl}:${relay.prefix}`)
  const s = st.data
  const h = s ? (HEALTH[s.health] ?? HEALTH.error) : null
  const setStatus = (next: SecretsStoreStatus) => {
    st.mutate(() => next)
    onChanged?.()
    announceSecretsStore()
  }
  return (
    <section className="secrets-store stack tight" aria-label="Secret store">
      <div className="secrets-store-head">
        <strong>Secret store</strong>
        {s && h && <span className={`badge ${h.cls}`}>{h.label}</span>}
        {s && <span className="chip">{s.store || s.setting || 'none'}</span>}
      </div>
      <ErrorNote error={st.error} onRetry={st.reload} />
      {s && !manage && <ReadOnly s={s} />}
      {s && manage && (
        <>
          {s.health === 'locked' && <UnlockForm relay={relay} onStatus={setStatus} />}
          <Detail s={s} />
          <Facts s={s} />
          <StoreKeyActions
            relay={relay}
            status={s}
            relayName={relayName || relayHost(relay.relayUrl) || window.location.host}
            onStatus={setStatus}
          />
          <StoreChoice relay={relay} status={s} onStatus={setStatus} onReloadStatus={st.reload} />
        </>
      )}
    </section>
  )
}

function Detail({ s }: { s: SecretsStoreStatus }) {
  // The facts list shows the location: a detail that only repeats it adds nothing.
  const repeat = s.health === 'ok' && !!s.location && s.detail === `The master key is in ${s.location}.`
  return (
    <>
      {s.detail && !repeat && <p className={s.health === 'ok' && !s.detail.startsWith('WARNING') ? 'muted small' : 'small warn-text'}>{s.detail}</p>}
      {s.warning && <p className="small warn-text">{s.warning}</p>}
      <ClockNote s={s} />
    </>
  )
}

/** The clock check of the relay (relay feature totp): a warning when the clock is off, a quiet line when the check failed. */
function ClockNote({ s }: { s: SecretsStoreStatus }) {
  const c = s.clock
  if (!c) return null
  if (c.error) return <p className="muted small">Clock check failed: {c.error}</p>
  if (c.ok) return null
  const sec = Math.round(Math.abs(c.offset_ms) / 1000)
  return (
    <p className="small warn-text" role="note">
      The relay clock is off by {sec} s compared with {c.source} ({c.offset_ms > 0 ? 'ahead' : 'behind'}). TOTP codes of the
      relay can fail. Set the time of the relay host, for example with NTP.
    </p>
  )
}

/** Relays before secrets_admin: the facts, and the CLI for changes. */
function ReadOnly({ s }: { s: SecretsStoreStatus }) {
  return (
    <>
      <Detail s={s} />
      <p className="muted small">
        {s.secrets} {s.secrets === 1 ? 'secret' : 'secrets'} · {s.versions} {s.versions === 1 ? 'version' : 'versions'}
        {s.enabled && ` · ${s.keys} ${s.keys === 1 ? 'key' : 'keys'}`}
        {s.created_at && ` · key made ${dateTime(s.created_at)}`}
        {s.setting && s.setting !== s.store && ` · setting ${s.setting}`}
      </p>
      <p className="muted small">
        {s.setting_flag !== undefined ? (
          <>
            Manage the key on the relay details page (<strong>Relays</strong> → <strong>Details</strong> → <strong>Settings</strong>), or with{' '}
            <code>knoll admin secrets</code>.
          </>
        ) : (
          <>
            Use <code>knoll admin secrets</code> to rotate, move or back up the key.
          </>
        )}
      </p>
    </>
  )
}

function Facts({ s }: { s: SecretsStoreStatus }) {
  const flag = s.setting_flag || 'auto'
  return (
    <dl className="facts secrets-store-facts">
      <div>
        <dt>Store</dt>
        <dd>{s.store || s.setting || 'none'}</dd>
      </div>
      {s.location && (
        <div>
          <dt>Where</dt>
          <dd>{s.location}</dd>
        </div>
      )}
      <div>
        <dt>Setting</dt>
        <dd>
          {s.setting_stored ? (
            <>
              Stored on the relay. It replaces the --secrets-store flag (<code>{flag}</code>).
            </>
          ) : (
            'From the --secrets-store flag.'
          )}
        </dd>
      </div>
      <div>
        <dt>Key made</dt>
        <dd>{dateTime(s.key_made_at || s.created_at)}</dd>
      </div>
      <div>
        <dt>Last rotation</dt>
        <dd>{s.rotated_at ? dateTime(s.rotated_at) : 'Never'}</dd>
      </div>
      <div>
        <dt>Secrets</dt>
        <dd>
          {count(s.secrets, 'secret')} · {count(s.versions, 'version')}
        </dd>
      </div>
    </dl>
  )
}
