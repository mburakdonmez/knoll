import { Link } from 'wouter'
import type { MetricsList, NodeUsageEntry } from '../../api/types'
import type { HubUsage } from '../../hooks/useHubUsage'
import { denHref } from '../../lib/dens'
import { count } from '../../lib/format'
import { nodeHref } from '../../lib/nodes'
import { versionLabel } from '../../lib/updates'
import { cores, coresValue, cpuCapacity, percent, sampled, size } from '../../lib/metrics'
import { ErrorNote } from '../ErrorNote'
import { Tip } from '../Tip'

const TOP = 10

/** One entry per machine: a node seen through several profiles counts once. */
function machines(list: MetricsList): NodeUsageEntry[] {
  const seen = new Set<string>()
  return (list.nodes ?? []).filter((e) => {
    const id = e.node.node_id || e.node_ref
    if (seen.has(id)) return false
    seen.add(id)
    return true
  })
}

/** "CPU 13% · Memory 19% · 3 nodes" of the online nodes with the metrics feature; the exact numbers are in the tooltips. */
export function FleetSummary({ hub }: { hub: HubUsage }) {
  if (!hub.enabled || !hub.list) return null
  const nodes = machines(hub.list)
  if (nodes.length === 0) return null
  const sum = (f: (e: NodeUsageEntry) => number) => nodes.reduce((t, e) => t + f(e), 0)
  const cpu = sum((e) => e.node.cpu)
  const cpus = sum((e) => e.node.cpus)
  const mem = sum((e) => e.node.memory)
  const memTotal = sum((e) => e.node.memory_total)
  return (
    <p className="usage-summary small" aria-label="Usage summary">
      <Tip text={`${coresValue(cpu)} of ${cores(cpus)}`}>
        CPU <strong>{percent(cpu, cpus) || coresValue(cpu)}</strong>
      </Tip>
      <Tip text={`${size(mem)} of ${size(memTotal)}`}>
        Memory <strong>{percent(mem, memTotal) || size(mem)}</strong>
      </Tip>
      <span className="muted">{count(nodes.length, 'node')}</span>
    </p>
  )
}

/** The dens that use the most CPU across nodes, and the nodes the hub could not read. */
export function FleetUsage({ hub }: { hub: HubUsage }) {
  if (!hub.enabled) return null
  const list = hub.list
  const top = (list?.dens ?? [])
    .filter((b) => sampled(b.usage.at))
    .sort((a, b) => b.usage.cpu - a.usage.cpu || b.usage.memory - a.usage.memory)
    .slice(0, TOP)
  const errors = list?.errors ?? []
  if (!list && !hub.error) return null
  return (
    <section className="card stack" aria-label="Usage">
      <h2 className="h3">Usage</h2>
      <ErrorNote error={list ? undefined : hub.error} />
      {list && top.length === 0 && <p className="muted small">No running dens.</p>}
      {top.length > 0 && (
        <div className="table-wrap">
          <table className="table">
            <caption className="sr-only">Top dens by CPU</caption>
            <thead>
              <tr>
                <th scope="col">Den</th>
                <th scope="col">CPU</th>
                <th scope="col">Memory</th>
                <th scope="col">Node</th>
              </tr>
            </thead>
            <tbody>
              {top.map((b) => (
                <tr key={`${b.node_ref}\n${b.usage.den_id}`} data-testid="top-den">
                  <td>
                    <Link href={denHref(b.node_ref, b.usage.den_id)}>{b.usage.name}</Link>
                  </td>
                  <td className="small">
                    {cores(b.usage.cpu)} <span className="muted">{percent(b.usage.cpu, cpuCapacity(b.usage))}</span>
                  </td>
                  <td className="small">
                    {size(b.usage.memory)} <span className="muted">{percent(b.usage.memory, b.usage.memory_limit)}</span>
                  </td>
                  <td className="small">
                    <Link href={nodeHref({ ref: b.node_ref, id: b.node_id })}>{b.node_name}</Link>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {errors.length > 0 && (
        <ul className="usage-errors small" aria-label="Nodes without usage">
          {errors.map((e) => (
            <li key={e.node_ref}>
              <Link href={nodeHref({ ref: e.node_ref, id: e.node_ref })}>{e.node_name}</Link>{' '}
              {e.needs_version ? (
                <span className="chip warn-chip">Needs Knoll {versionLabel(e.needs_version)}</span>
              ) : (
                <span className="muted">{e.error}</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
