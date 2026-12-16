import { Link } from 'wouter'
import { useApp } from '../../app-context'
import { useHubReleases } from '../../hooks/useHubReleases'
import { usePoll } from '../../hooks/usePoll'
import { fleetSummary, nodeUpdateState } from '../../lib/fleetUpdates'
import { nodeHref } from '../../lib/nodes'
import { NodeUpgradeButton, VersionChip } from './Upgrade'
import { UpgradeAllButton } from './UpgradeAll'

/**
 * The other nodes: a summary, then each node with an update (with Upgrade), an unknown state, or a current state
 * that this machine checked for it. A node that cannot check gets the newest version that the hub reads.
 * Relays upgrade on the Relays page.
 */
export function FleetUpdates() {
  const { client } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 30_000, 'fleet-updates')
  const releases = useHubReleases()
  const rows = (nodes.data ?? []).filter((n) => n.online && n.via === 'relay').map((n) => ({ n, state: nodeUpdateState(n, releases) }))
  const shown = rows.filter((r) => r.state.kind !== 'current' || r.state.hint)
  return (
    <div className="update-section stack tight" data-testid="update-fleet" role="group" aria-label="Relay and nodes">
      <div className="update-section-head">
        <h3 className="update-section-title">Relay and nodes</h3>
        <span className="update-section-actions">
          <UpgradeAllButton />
        </span>
      </div>
      <p className="muted small" data-testid="fleet-summary">
        {nodes.data ? fleetSummary(rows.map((r) => r.state)) : 'Loading nodes…'}
      </p>
      {shown.length > 0 && (
        <ul className="plain-list fleet-updates" aria-label="Node updates">
          {shown.map(({ n, state }) => (
            <li key={n.ref || n.id} className="node-meta" data-state={state.kind}>
              <Link href={nodeHref(n)} className="strong">
                {n.name}
              </Link>
              <VersionChip version={n.version} next={state.next} />
              {state.kind === 'available' ? (
                <NodeUpgradeButton node={n} known={state.next} small onStarted={nodes.reload} />
              ) : state.kind === 'current' ? (
                <span className="chip">Up to date</span>
              ) : (
                <span className="chip unknown-chip" title="Knoll cannot tell if a newer version exists for this node.">
                  Unknown
                </span>
              )}
              {state.hint && (
                <span className="muted small fleet-hint" title={n.update?.error}>
                  {state.hint}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
      <p className="muted small">
        Relays upgrade on the <Link href="/relays">Relays</Link> page.
      </p>
    </div>
  )
}
