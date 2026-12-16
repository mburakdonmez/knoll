import { useState } from 'react'
import { Link } from 'wouter'
import type { NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { useHubReleases } from '../../hooks/useHubReleases'
import { usePoll } from '../../hooks/usePoll'
import { relayHasFeature } from '../../lib/features'
import { nextVersion } from '../../lib/fleetUpdates'
import { dateTime, platform, relativeTime } from '../../lib/format'
import { nodeHref } from '../../lib/nodes'
import { accountTeams, isRelayOperator, nodeTeams, type RelayTabProps } from '../../lib/relays'
import { AddNodeDialog } from './AddNodeDialog'
import { ConfirmDialog } from '../ConfirmDialog'
import { ErrorNote } from '../ErrorNote'
import { OnlineBadge } from '../StateBadge'
import { NodeUpgradeButton, VersionChip } from '../fleet/Upgrade'

/** The operator sees every node of the relay. A member sees the nodes of their teams. */
export function NodesTab({ view, manage, onChanged }: RelayTabProps) {
  const { client } = useApp()
  const operator = isRelayOperator(view)
  const api = view.api
  const key = view.accounts.map((a) => `${a.profile ?? ''}:${(a.me?.teams ?? []).map((t) => t.id).join(',')}`).join(';')
  const nodes = usePoll(
    async () => {
      if (operator) return api.adminNodes()
      const lists = await Promise.all(
        accountTeams(view.accounts).map(async ({ team, account }) =>
          (await account.api.nodes(team.id)).map((n) => ({ ...n, team_id: n.team_id ?? team.id, team_name: n.team_name ?? team.name })),
        ),
      )
      return lists.flat()
    },
    30_000,
    `relay-nodes:${view.url}:${operator}:${key}`,
  )
  // The nodes this Knoll reaches: they link to the node page and upgrade through it.
  const hub = usePoll((signal) => client.nodes(signal), 30_000, 'relay-hub-nodes')
  const releases = useHubReleases()
  const profiles = new Set(view.accounts.map((a) => a.profile))
  const reachable = (n: NodeSummary) =>
    (hub.data ?? []).find((h) => h.via !== 'local' && h.id === n.id && (h.team_id ?? n.team_id) === n.team_id && profiles.has(h.profile))
  const [unlinking, setUnlinking] = useState<NodeSummary | null>(null)
  const [adding, setAdding] = useState(false)
  const allTeams = operator && relayHasFeature(view.info, 'install')
  const admin = usePoll(() => (allTeams ? api.adminTeams() : Promise.resolve([])), 0, `relay-node-teams:${view.url}:${api.prefix}:${allTeams}`)
  const teams = nodeTeams(view, admin.data)
  const list = [...(nodes.data ?? [])].sort((a, b) => (a.team_name ?? '').localeCompare(b.team_name ?? '') || a.name.localeCompare(b.name))

  return (
    <>
      {teams.length > 0 && (
        <div className="row space-between">
          <span />
          <button type="button" className="btn primary" onClick={() => setAdding(true)}>
            Add a node
          </button>
        </div>
      )}
      {adding && (
        <AddNodeDialog
          view={view}
          teams={teams}
          onClose={() => setAdding(false)}
          onConnected={() => {
            nodes.reload()
            onChanged()
          }}
        />
      )}
      <ErrorNote error={nodes.error} onRetry={nodes.reload} />
      {nodes.loading && <p className="muted">Loading nodes…</p>}
      {nodes.data && list.length === 0 && <p className="muted">No nodes.</p>}
      {list.length > 0 && (
        <div className="table-wrap card flush relay-table-wrap">
          <table className="table relay-table">
            <caption className="sr-only">Nodes of the relay</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Team</th>
                <th scope="col" className="cell-date">State</th>
                <th scope="col" className="cell-state">Version</th>
                <th scope="col" className="cell-state">Platform</th>
                <th scope="col" className="cell-num">Dens</th>
                <th scope="col" className="cell-date">Last seen</th>
                <th scope="col" className="cell-actions">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((n) => {
                const h = reachable(n)
                const upgrade = !!h && !!nextVersion(h.version, h.update, releases)
                return (
                  <tr key={`${n.team_id}/${n.id}`}>
                    <td title={n.name}>{n.name}</td>
                    <td title={n.team_name}>{n.team_name ?? '—'}</td>
                    <td>
                      <OnlineBadge online={n.online} />
                    </td>
                    <td>{n.version ? <VersionChip version={n.version} update={n.update ?? h?.update} /> : <span className="muted">—</span>}</td>
                    <td title={platform(n.os, n.arch)}>{n.os ? platform(n.os, n.arch) : '—'}</td>
                    <td>{n.dens?.total ?? 0}</td>
                    <td title={dateTime(n.last_seen)}>{n.online ? 'now' : n.last_seen ? relativeTime(n.last_seen) : '—'}</td>
                    <td className="cell-actions">
                      <div className="actions end nowrap">
                        {h && (
                          <Link href={nodeHref(h)} className="btn small" aria-label={`Open ${n.name}`}>
                            Open
                          </Link>
                        )}
                        {upgrade && h && <NodeUpgradeButton node={h} small onStarted={nodes.reload} />}
                        {manage && n.team_id && (
                          <button
                            type="button"
                            className="btn small ghost danger-text"
                            aria-label={`Unlink ${n.name}`}
                            onClick={() => setUnlinking(n)}
                          >
                            Unlink
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmDialog
        open={!!unlinking}
        title={`Unlink ${unlinking?.name ?? ''}`}
        confirmLabel="Unlink node"
        danger
        typedConfirm={unlinking?.name}
        onClose={() => setUnlinking(null)}
        onConfirm={async () => {
          await api.adminUnlinkNode(unlinking!.team_id!, unlinking!.id)
          nodes.reload()
          onChanged()
        }}
      >
        {unlinking && (
          <p>
            The node leaves the team {unlinking.team_name ?? unlinking.team_id} and its tunnel closes. The node token stops working. Pair
            the node again to add it back.
          </p>
        )}
      </ConfirmDialog>
    </>
  )
}
