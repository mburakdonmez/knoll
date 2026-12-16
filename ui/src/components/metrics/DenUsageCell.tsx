import { useContext } from 'react'
import { HubUsageContext } from '../../hooks/useHubUsage'
import { cores, coresValue, cpuCapacity, percent, sampled, share, size } from '../../lib/metrics'

/** CPU and memory as two small bars on one line; the exact values are the title and the accessible name. `labels={false}`: bars only. */
function UsageBars({
  cpu,
  cpuCap,
  memory,
  memoryCap,
  labels = true,
}: {
  cpu: number
  cpuCap: number
  memory: number
  memoryCap: number
  labels?: boolean
}) {
  const cpuShare = share(cpu, cpuCap)
  const memShare = share(memory, memoryCap)
  const title = [
    `CPU ${coresValue(cpu)} of ${cores(cpuCap)}${cpuCap > 0 ? ` (${percent(cpu, cpuCap)})` : ''}`,
    `Memory ${size(memory)} of ${size(memoryCap)}${memoryCap > 0 ? ` (${percent(memory, memoryCap)})` : ''}`,
  ].join(' · ')
  return (
    <span className={labels ? 'usage-cell' : 'usage-cell bare'} title={title} aria-label={title} role="img">
      <span className="usage-cell-bar">
        {labels && 'CPU'}
        <span className={cpuShare >= 0.9 ? 'usage-meter full' : 'usage-meter'}>
          <span style={{ width: `${Math.round(cpuShare * 100)}%` }} />
        </span>
      </span>
      <span className="usage-cell-bar">
        {labels && 'Mem'}
        <span className={memShare >= 0.9 ? 'usage-meter full' : 'usage-meter'}>
          <span style={{ width: `${Math.round(memShare * 100)}%` }} />
        </span>
      </span>
    </span>
  )
}

/**
 * CPU and memory of one den from the hub usage of the table (HubUsageContext).
 * Nothing without the metrics feature; "—" while the den has no sample. `labels={false}`: bars only.
 */
export function DenUsageCell({ nodeRef, denId, labels = true }: { nodeRef: string; denId: string; labels?: boolean }) {
  const hub = useContext(HubUsageContext)
  if (!hub?.enabled) return null
  const u = hub.den(nodeRef, denId)?.usage
  if (!u || !sampled(u.at)) return <span className="muted">—</span>
  return <UsageBars cpu={u.cpu} cpuCap={cpuCapacity(u)} memory={u.memory} memoryCap={u.memory_limit} labels={labels} />
}

/** CPU and memory of one node from the hub usage of the table; "—" when the hub has no usage of the node. */
export function NodeUsageCell({ nodeRef }: { nodeRef: string }) {
  const hub = useContext(HubUsageContext)
  if (!hub?.enabled) return null
  const u = hub.node(nodeRef)?.node
  if (!u || !sampled(u.at)) return <span className="muted">—</span>
  return <UsageBars cpu={u.cpu} cpuCap={u.cpus} memory={u.memory} memoryCap={u.memory_total} />
}
