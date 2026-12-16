import { useEffect } from 'react'
import { relayHasFeature } from '../lib/features'
import { relayHost } from '../lib/format'
import { sourceKey, type RelaySource } from '../lib/relays'
import { onSecretsStoreChange, secretsLocked } from '../lib/secrets'
import { usePoll } from './usePoll'
import { useRelaySources } from './useRelaySources'

/** A relay whose secret store is locked. */
export interface LockedRelay {
  url: string
  /** The relay host, else its name. */
  name: string
  /** One of the accounts is the operator: it can unlock. */
  operator: boolean
}

/** How often the banner asks the relays again. */
export const LOCKED_POLL_MS = 60_000

/**
 * The lock state of one relay, or null when its secrets are not locked. Only a
 * relay with secrets off asks for the accounts: the banner then needs the
 * operator flag, and an older relay tells only its operator that it is locked.
 */
export async function loadLock(src: RelaySource): Promise<LockedRelay | null> {
  try {
    const first = await src.apis[0].api.info()
    if (!relayHasFeature(first, 'secrets') || first.secrets?.enabled !== false) return null
    const mes = await Promise.all(src.apis.map(({ api }) => api.me().catch(() => null)))
    const op = mes.findIndex((m) => m?.operator)
    const info = op > 0 ? await src.apis[op].api.info() : first
    if (!secretsLocked(info)) return null
    return { url: src.url, name: relayHost(src.url) || info.name, operator: op >= 0 }
  } catch {
    // A relay that does not answer shows on the Relays page, not here.
    return null
  }
}

/** The relays of the profiles (local hub) or this relay with a locked secret store. Asks again after a store change. */
export function useLockedSecrets(): { locked: LockedRelay[]; loaded: boolean } {
  const { local, profiles, list } = useRelaySources()
  const key = list.map(sourceKey).join(';')
  const poll = usePoll(
    async () => (await Promise.all(list.map(loadLock))).filter((l): l is LockedRelay => l !== null),
    list.length ? LOCKED_POLL_MS : 0,
    `secrets-locked:${key}`,
  )
  const { reload } = poll
  useEffect(() => onSecretsStoreChange(reload), [reload])
  // Loaded: the list of relays is known and each relay answered (or failed).
  return { locked: poll.data ?? [], loaded: (!local || profiles.data !== undefined) && poll.data !== undefined }
}
