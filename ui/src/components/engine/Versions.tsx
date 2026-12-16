import type { Engine, EngineAction, EngineActionRequest, EngineVersion } from '../../api/types'

interface Props {
  engine: Engine
  disabled: boolean
  disabledReason?: string
  /** The action of this card that runs now. */
  pending: EngineAction | null
  onAction: (req: EngineActionRequest) => Promise<void>
}

function versionText(v: EngineVersion): string {
  const have = v.installed ?? 'unknown'
  if (!v.outdated) return have
  return v.action ? `${have} → ${v.pinned}` : `${have} (this Knoll has ${v.pinned})`
}

/**
 * The versions of the built-in runtime, the setting engine_auto_update, and Update gVisor when the
 * automatic update is off or failed. Docker and Lima are reported only.
 */
export function BuiltinVersions({ engine: e, disabled, disabledReason, pending, onAction }: Props) {
  const versions = e.versions ?? []
  if (versions.length === 0) return null
  const gv = versions.find((v) => v.component === 'gvisor')
  const auto = e.auto_update
  const last = auto?.last
  const failed = !!last?.error && last.to === gv?.pinned
  const canUpdate = !!gv?.outdated && !!e.actions?.includes('update_gvisor')
  const offerButton = canUpdate && (!auto?.on || failed)

  return (
    <div className="engine-versions" data-testid="engine-versions">
      <ul className="engine-version-list small" aria-label="Versions">
        {versions.map((v) => (
          <li key={v.component} data-component={v.component}>
            <span className="muted">{v.name}</span> <span className={v.outdated && v.action ? 'warn-text' : undefined}>{versionText(v)}</span>
          </li>
        ))}
      </ul>
      {auto && (
        <label className="inline-field small">
          <input
            type="checkbox"
            role="switch"
            checked={auto.on}
            aria-checked={auto.on}
            disabled={disabled}
            title={disabledReason}
            onChange={(ev) => void onAction({ action: 'set_auto_update', auto_update: ev.target.checked })}
          />
          <span>Update gVisor automatically after a Knoll update</span>
        </label>
      )}
      {failed && (
        <p className="small warn-text" data-testid="gvisor-update-error">
          The gVisor update failed: {last?.error}
        </p>
      )}
      {canUpdate && auto?.on && !failed && (
        <p className="small muted" data-testid="gvisor-update-note">
          Knoll updates gVisor when no den starts. Running dens keep running.
        </p>
      )}
      {offerButton && gv && (
        <div className="engine-actions">
          <button type="button" className="btn" disabled={disabled} title={disabledReason} onClick={() => void onAction({ action: 'update_gvisor' })}>
            {pending === 'update_gvisor' ? 'Working…' : gv.installed ? `Update gVisor ${gv.installed} → ${gv.pinned}` : `Update gVisor to ${gv.pinned}`}
          </button>
        </div>
      )}
    </div>
  )
}
