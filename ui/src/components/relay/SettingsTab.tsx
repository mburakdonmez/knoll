import { useState } from 'react'
import type { AdminSettings, SignupMode } from '../../api/types'
import { useHubReleases } from '../../hooks/useHubReleases'
import { usePoll } from '../../hooks/usePoll'
import { relayHasFeature } from '../../lib/features'
import { nextVersion } from '../../lib/fleetUpdates'
import { relayHost } from '../../lib/format'
import type { RelayTabProps } from '../../lib/relays'
import { versionLabel } from '../../lib/updates'
import { CopyField } from '../CopyButton'
import { ErrorNote } from '../ErrorNote'
import { SecretsStoreCard } from '../SecretsStoreCard'
import { VersionChip } from '../fleet/Upgrade'
import { EntrancesCard } from './EntrancesCard'
import { UpgradeButton } from '../fleet/Upgrade'
import { useRelayUpgrade } from '../../hooks/useUpgrade'

const SIGNUP: Record<SignupMode, string> = {
  open: 'open: anyone can sign up',
  invite: 'invite: only with an invite',
  closed: 'closed: nobody can sign up',
}

/** Operator: who may sign up, the public URL, the operator email, the entrances, the secrets key store and the relay upgrade. */
export function SettingsTab({ view, manage, onChanged }: RelayTabProps) {
  const info = view.info
  const releases = useHubReleases()
  const upgrade = useRelayUpgrade(view, onChanged)
  return (
    <>
      {manage ? (
        <SignupSettings view={view} onChanged={onChanged} />
      ) : (
        info && (
          <section className="card stack" aria-label="Sign-up">
            <h2 className="h3">Sign-up</h2>
            <p>{SIGNUP[info.signup]}</p>
          </section>
        )
      )}
      {manage && relayHasFeature(info, 'routes') && <EntrancesCard view={view} onChanged={onChanged} />}
      {relayHasFeature(info, 'secrets') && (
        <div className="card">
          <SecretsStoreCard relay={view.api} manage={relayHasFeature(info, 'secrets_admin')} relayName={relayHost(view.url) || info?.name} onChanged={onChanged} />
        </div>
      )}
      {info && (
        <section className="card stack" aria-label="Relay version">
          <h2 className="h3">Version</h2>
          <p>
            <VersionChip version={info.version} update={view.update} />
          </p>
          {view.update ? (
            nextVersion(info.version, view.update, releases) ? (
              <div className="actions start">
                <UpgradeButton target={upgrade} label="Upgrade relay" small />
              </div>
            ) : (
              <p className="muted small">Knoll {versionLabel(info.version)} is the newest version for this relay.</p>
            )
          ) : (
            <p className="muted small">This relay does not update itself. Update Knoll on the relay host.</p>
          )}
        </section>
      )}
    </>
  )
}

function SignupSettings({ view, onChanged }: Pick<RelayTabProps, 'view' | 'onChanged'>) {
  const api = view.api
  const settings = usePoll(() => api.adminSettings(), 0, `relay-settings:${view.url}:${api.prefix}`)
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const s = settings.data

  const save = async (signup: SignupMode | '') => {
    setBusy(true)
    setSaved(false)
    setError(null)
    try {
      const next: AdminSettings = await api.adminUpdateSettings({ signup })
      settings.mutate(() => next)
      setSaved(true)
      onChanged()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <ErrorNote error={settings.error} onRetry={settings.reload} />
      {settings.loading && <p className="muted">Loading the settings…</p>}
      {s && (
        <>
          <section className="card stack" aria-label="Sign-up">
            <h2 className="h3">Sign-up</h2>
            <label className="field">
              <span className="label">Who may sign up</span>
              <select value={s.signup_stored ? s.signup : ''} disabled={busy} onChange={(e) => void save(e.target.value as SignupMode | '')}>
                {/* Without a stored value the flag applies: its option shows the mode it gives. */}
                <option value="">Use the --signup flag ({s.signup_flag})</option>
                {(Object.keys(SIGNUP) as SignupMode[]).map((m) => (
                  <option key={m} value={m}>
                    {SIGNUP[m]}
                  </option>
                ))}
              </select>
            </label>
            <p className="muted small">
              {s.signup_stored
                ? `The relay stores this value. It replaces the --signup flag (${s.signup_flag}).`
                : `The --signup flag of the relay sets this value. A change here is stored on the relay and replaces the flag.`}
            </p>
            <ErrorNote error={error} />
            {saved && (
              <span className="ok-text small" role="status">
                Saved.
              </span>
            )}
          </section>
          <section className="card stack" aria-label="Relay address">
            <h2 className="h3">Relay</h2>
            <div className="field">
              <span className="label">Public URL</span>
              {s.public_url ? <CopyField value={s.public_url} label="Public URL" /> : <span className="muted">Not set</span>}
            </div>
            <div className="field">
              <span className="label">Operator email</span>
              <span>{s.owner_email || '—'}</span>
            </div>
          </section>
        </>
      )}
    </>
  )
}
