import type { NodeInfo, NodeSummary, RelayInfo, Secret } from '../api/types'
import { canSecret, secretsGate, type SecretsGate } from '../lib/secrets'
import { useNodeRelay } from './useNodeRelay'
import { usePoll } from './usePoll'

export interface DenSecretsSource {
  /** Why dens on this node cannot get secrets, or null. */
  gate: SecretsGate | null
  /** The team secrets that the user may use. */
  usable: Secret[]
  error?: unknown
  /** The node belongs to a team on a relay. */
  linked: boolean
  relayInfo?: RelayInfo | null
  /** The secrets list loads. */
  loading: boolean
}

/** Whether dens on `node` can get team secrets, and the secrets the user may attach. */
export function useSecretsGate(node: NodeSummary | undefined, info?: NodeInfo): DenSecretsSource {
  const nr = useNodeRelay(node)
  const linked = !!nr && node?.via !== 'local'
  const prefix = nr?.relay.prefix ?? ''
  const relayInfo = usePoll(() => (linked ? nr!.relay.info() : Promise.resolve(null)), 0, `relay-info:${prefix}:${linked}`)
  const versioned = node ? { ...node, version: info?.version ?? node.version, api_features: info?.api_features ?? node.api_features } : undefined
  const local = secretsGate(versioned, linked, undefined)
  const gate =
    local && local.needs === undefined && linked && relayInfo.error ? { reason: 'The relay does not answer.' } : secretsGate(versioned, linked, relayInfo.data)
  const open = linked && !gate
  const list = usePoll(() => (open ? nr!.relay.secrets(nr!.team) : Promise.resolve([])), 0, `secrets:${prefix}:${nr?.team ?? ''}:${open}`)
  return {
    gate,
    usable: (list.data ?? []).filter((s) => canSecret(s, 'use')),
    error: list.error,
    linked,
    relayInfo: relayInfo.data,
    loading: open && list.loading,
  }
}
