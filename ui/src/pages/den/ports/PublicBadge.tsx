import { listEntrances } from '../../../api/entrances'
import { useApp } from '../../../app-context'
import { Tip } from '../../../components/Tip'
import { usePoll } from '../../../hooks/usePoll'
import { hubHasFeature, relayHasFeature } from '../../../lib/features'
import { WhoIcon } from './icons'
import { addressOf, isPublic } from './model'

const POLL_MS = 15_000

/** The Public badge of the den header: shows while an entrance of the den is open to anyone. */
export function PublicBadge({ nodeId, denId }: { nodeId: string; denId: string }) {
  const { client, me, relayInfo } = useApp()
  const on = me.context === 'relay' ? relayHasFeature(relayInfo, 'routes') : hubHasFeature(me, 'entrances')
  const list = usePoll(
    async (signal) => (on ? (await listEntrances(client, { node: nodeId, den: denId }, signal)).entrances.filter(isPublic) : []),
    on ? POLL_MS : 0,
    `public:${nodeId}:${denId}:${on}`,
  )
  const open = list.data ?? []
  if (open.length === 0) return null
  return (
    <Tip text={`Anyone on the internet can reach ${open.map((e) => addressOf(e)).join(', ')}`} className="badge state-error public-badge">
      <WhoIcon who="public" size={12} /> Public
    </Tip>
  )
}
