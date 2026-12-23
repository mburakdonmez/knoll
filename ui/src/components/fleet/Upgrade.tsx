import { useId, useLayoutEffect, useRef } from 'react'
import type { NodeSummary, UpdateStatus } from '../../api/types'
import { useHubReleases } from '../../hooks/useHubReleases'
import { useNodeUpgrade } from '../../hooks/useUpgrade'
import { FEATURE_SINCE, hasFeature } from '../../lib/features'
import { nextVersion } from '../../lib/fleetUpdates'
import { openUpgrade, openUpgradeView, updateUpgrade, upgradeBlocked, type UpgradeTarget } from '../../lib/upgrade'
import { versionLabel } from '../../lib/updates'
import { ArrowUpIcon } from '../Icons'
import { Tip } from '../Tip'

/**
 * "v0.2.90", and "↑ v0.2.91" beside it when the node's check or the hub knows a newer version for the channel.
 * compact: only "↑ v0.2.91" when there is an update; its tooltip names the running version.
 */
export function VersionChip({ version, update, next: known, compact }: { version?: string; update?: UpdateStatus; next?: string; compact?: boolean }) {
  const releases = useHubReleases()
  if (!version) return null
  const next = known ?? nextVersion(version, update, releases)
  return (
    <span className="version-chips">
      {!(compact && next) && (
        <span className="chip version-chip" title={`Knoll ${versionLabel(version)}`}>
          {versionLabel(version)}
        </span>
      )}
      {next && (
        <span
          className="chip version-update"
          title={compact ? `Knoll ${versionLabel(version)}. Update available: ${versionLabel(next)}` : `Update available: ${versionLabel(next)}`}
        >
          <ArrowUpIcon size={11} />
          {versionLabel(next)}
          <span className="sr-only"> available</span>
        </span>
      )}
    </span>
  )
}

/**
 * The one Upgrade button of a node, a relay or this app. It opens the upgrade dialog (confirm, then the
 * remedies of a refusal, then the progress), shows the progress of an upgrade that runs, or stays disabled
 * with the reason as its tooltip when the target can never upgrade from here.
 */
export function UpgradeButton({
  target,
  label,
  small,
  ariaLabel,
  iconOnly,
}: {
  target: UpgradeTarget | null
  label?: string
  small?: boolean
  ariaLabel?: string
  /** The arrow only, with the label as its name (a squeezed table row). */
  iconOnly?: boolean
}) {
  const id = useId()
  const opened = useRef(false)
  // The node list can load after the click: the open confirm follows the target of its button, before the
  // next paint, so that it never shows two states at once.
  useLayoutEffect(() => {
    if (opened.current && target) updateUpgrade(target, id)
  })
  if (!target) return null
  const text = label ?? target.confirmLabel
  const name = ariaLabel ?? (iconOnly ? text : undefined)
  const shown = iconOnly ? null : <> {text}</>
  const size = small ? ' small' : ''
  const running = target.running
  if (running) {
    return (
      <button
        type="button"
        className={`btn ghost${size}`}
        data-testid="upgrade-button"
        data-state="running"
        onClick={() => openUpgradeView({ name: target.name, from: target.from, to: target.to, follow: running })}
      >
        Upgrading…
      </button>
    )
  }
  if (target.blocked) {
    return (
      <Tip text={target.blocked} className="upgrade-blocked">
        <button type="button" className={`btn primary${size}`} disabled aria-label={name} data-testid="upgrade-button" data-state="blocked">
          <ArrowUpIcon size={12} />
          {shown}
        </button>
      </Tip>
    )
  }
  return (
    <button
      type="button"
      className={`btn primary${size}`}
      aria-label={name}
      title={iconOnly ? text : undefined}
      data-testid="upgrade-button"
      data-state="ready"
      onClick={() => {
        opened.current = true
        openUpgrade(target, id)
      }}
    >
      <ArrowUpIcon size={12} />
      {shown}
    </button>
  )
}

/** UpgradeButton of a node. known: the version that the caller knows when the node does not. */
export function NodeUpgradeButton({
  node,
  known,
  small,
  iconOnly,
  onStarted,
}: {
  node: NodeSummary
  known?: string | null
  small?: boolean
  iconOnly?: boolean
  onStarted?: () => void
}) {
  // Upgrade in every row, also for this machine, whose dialog confirms with Update now.
  return <UpgradeButton target={useNodeUpgrade(node, known, onStarted)} label="Upgrade" small={small} iconOnly={iconOnly} />
}

/** Compact "Needs Knoll vX" chip for a feature the node lacks, with Upgrade when the user may. */
export function NeedsUpgrade({ node, feature, onStarted }: { node: NodeSummary | undefined; feature: string; onStarted?: () => void }) {
  if (!node || hasFeature(node, feature)) return null
  const since = FEATURE_SINCE[feature] ?? '?'
  const blocked = upgradeBlocked(node)
  return (
    <span className="needs-upgrade" data-feature={feature}>
      <span
        className="chip warn-chip"
        title={`${node.name} runs Knoll ${versionLabel(node.version ?? '?')}. This needs ${versionLabel(since)}.${blocked ? ` ${blocked}` : ''}`}
      >
        Needs Knoll {versionLabel(since)}
      </span>
      {!blocked && <NodeUpgradeButton node={node} small onStarted={onStarted} />}
    </span>
  )
}
