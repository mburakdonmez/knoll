import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { RELAY_FEATURE_SINCE } from '../../lib/features'
import { versionLabel } from '../../lib/updates'
import type { SoundFeature, SoundPeers } from './useSoundPeers'

/** Names the version that the old node or relay of peers needs for feature. what is what it cannot carry. */
export function OldPeer({ peers, feature, what }: { peers: SoundPeers; feature: SoundFeature; what: string }) {
  return peers.old === 'node' ? (
    <p className="small">
      <NeedsUpgrade node={peers.node} feature={feature} onStarted={peers.reload} /> The node cannot carry {what}.
    </p>
  ) : (
    <p className="small">
      <span className="chip warn-chip">Needs Knoll {versionLabel(RELAY_FEATURE_SINCE[feature])} on the relay</span> The relay cannot
      carry {what}.
    </p>
  )
}
