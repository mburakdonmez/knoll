import { useMemo } from 'react'
import { RelayApi } from '../api/relay'
import type { NodeSummary } from '../api/types'
import { useApp } from '../app-context'

/**
 * The relay and team that a node belongs to, for relay-only calls (tags,
 * forget). Null for the local node on a local hub, which has no relay.
 */
export function useNodeRelay(node: NodeSummary | undefined): { relay: RelayApi; team: string } | null {
  const { client, relay, me } = useApp()
  const profile = node?.profile
  const team = node?.team_id ?? (me.context === 'relay' ? me.team?.id : undefined)
  return useMemo(() => {
    if (!node || !team) return null
    if (me.context === 'relay' && relay) return { relay, team }
    if (profile) return { relay: new RelayApi(client, '', profile), team }
    return null
  }, [client, relay, me.context, node, profile, team])
}
