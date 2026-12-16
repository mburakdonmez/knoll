import { createContext, useMemo } from 'react'
import { hubCurrent } from '../api/metrics'
import type { DenUsageEntry, MetricsList, NodeUsageEntry } from '../api/types'
import { useApp } from '../app-context'
import { hubHasFeature, relayHasFeature } from '../lib/features'
import { usePoll } from './usePoll'

/** The usage of every node and den from one hub (or relay) poll. */
export interface HubUsage {
  /** The hub or the relay has the metrics feature. False: show nothing. */
  enabled: boolean
  list?: MetricsList
  error?: unknown
  /** The usage of a den by node ref and den id. */
  den: (nodeRef: string, denId: string) => DenUsageEntry | undefined
  /** The usage of a node by its ref. */
  node: (nodeRef: string) => NodeUsageEntry | undefined
}

/** The hub usage for the usage cells of a table (DenUsageCell, NodeUsageCell). */
export const HubUsageContext = createContext<HubUsage | null>(null)

const key = (nodeRef: string, denId: string) => `${nodeRef}\n${denId}`

/** GET /api/v1/metrics/current of the local hub or the relay, every 10 s, when it has the metrics feature. */
export function useHubUsage(): HubUsage {
  const { client, me, relayInfo } = useApp()
  const enabled = hubHasFeature(me, 'metrics') || (me.context === 'relay' && relayHasFeature(relayInfo, 'metrics'))
  const poll = usePoll(
    async (signal) => (enabled ? hubCurrent(client, signal) : undefined),
    enabled ? 10_000 : 0,
    `hub-usage:${enabled}:${me.team?.id ?? ''}`,
  )
  const list = poll.data
  return useMemo(() => {
    const byDen = new Map((list?.dens ?? []).map((b) => [key(b.node_ref, b.usage.den_id), b]))
    const byNode = new Map((list?.nodes ?? []).map((n) => [n.node_ref, n]))
    return {
      enabled,
      list,
      error: poll.error,
      den: (nodeRef, denId) => byDen.get(key(nodeRef, denId)),
      node: (nodeRef) => byNode.get(nodeRef),
    }
  }, [enabled, list, poll.error])
}
