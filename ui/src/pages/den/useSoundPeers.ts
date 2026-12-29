import type { Den, NodeSummary } from '../../api/types'
import { hasFeature, relayHasFeature } from '../../lib/features'
import { usePortsEnv } from './ports/usePortsEnv'

export type SoundFeature = 'audio' | 'microphone'

export interface SoundPeers {
  /** The node and the relay have the feature, as far as this page knows. */
  usable: boolean
  /** The one that does not have it. */
  old: 'node' | 'relay' | null
  node?: NodeSummary
  reload: () => void
}

/** Whether the node of den and the relay before it can carry the sound feature. */
export function useSoundPeers(nodeId: string, den: Den, feature: SoundFeature): SoundPeers {
  const { env, node, nodes } = usePortsEnv(nodeId, den)
  const oldRelay = env.relay && !!env.relayInfo && !relayHasFeature(env.relayInfo, feature)
  const old = node && !hasFeature(node, feature) ? 'node' : oldRelay ? 'relay' : null
  // Without the node list or the relay info, the connection itself tells.
  const known = nodes.error !== undefined || (!!nodes.data && (!env.relay || !!env.relayInfo || env.relayError !== undefined))
  return { usable: known && !old, old, node, reload: nodes.reload }
}
