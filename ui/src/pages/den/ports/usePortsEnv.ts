import type { RelayApi } from '../../../api/relay'
import type { Den, NodeSummary } from '../../../api/types'
import { useApp } from '../../../app-context'
import { useNodeRelay } from '../../../hooks/useNodeRelay'
import { usePoll, type Poll } from '../../../hooks/usePoll'
import { hubHasFeature, relayHasFeature } from '../../../lib/features'
import type { PortsEnv } from './model'

/** Where the list of entrances comes from: /api/v1/entrances, the old local forwards, or nothing. */
export type ListSource = 'entrances' | 'forwards' | 'none'

export interface PortsContext {
  env: PortsEnv
  nodes: Poll<NodeSummary[]>
  node?: NodeSummary
  relay: { relay: RelayApi; team: string } | null
  source: ListSource
}

/** The hub, node and relay facts of the Ports tab and the Public badge. */
export function usePortsEnv(nodeId: string, den: Den | undefined): PortsContext {
  const { client, me, relayInfo: appRelayInfo } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 0, 'nodes')
  const node = nodes.data?.find((n) => (n.ref || n.id) === nodeId)
  const nr = useNodeRelay(node)
  const relayContext = me.context === 'relay'
  /** A node of this machine without a relay has no relay entrances. */
  const viaRelay = relayContext || (!!nr && node?.via !== 'local')
  const ask = !relayContext && viaRelay
  const info = usePoll(() => (ask ? nr!.relay.info() : Promise.resolve(null)), 0, `ports-relay-info:${nr?.relay.prefix ?? ''}:${ask}`)
  const relayInfo = relayContext ? appRelayInfo : info.data
  const env: PortsEnv = {
    context: me.context,
    hubForwards: hubHasFeature(me, 'forwards'),
    hubEntrances: hubHasFeature(me, 'entrances'),
    hubUDP: hubHasFeature(me, 'udp'),
    node,
    relay: viaRelay,
    relayInfo,
    relayError: relayContext ? undefined : info.error,
    allowed: den?.allowed,
  }
  const source: ListSource = relayContext
    ? relayHasFeature(relayInfo, 'routes')
      ? 'entrances'
      : 'none'
    : env.hubEntrances
      ? 'entrances'
      : env.hubForwards
        ? 'forwards'
        : 'none'
  return { env, nodes, node, relay: viaRelay ? nr : null, source }
}
