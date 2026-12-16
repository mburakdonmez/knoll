import { Link } from 'wouter'
import { nodeCurrent, nodeHistory } from '../../api/metrics'
import type { DenUsage, MetricHistory, NodeSummary, NodeUsage } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { UsageHistory, type ChartDef } from '../../components/metrics/UsageHistory'
import { NoteList, TileGrid } from '../../components/metrics/UsageTiles'
import { usePoll } from '../../hooks/usePoll'
import { denHref } from '../../lib/dens'
import { hasFeature } from '../../lib/features'
import { engineName } from '../../lib/images'
import { cores, nodeTiles, rate, sampled, size, uniqueNotes } from '../../lib/metrics'

/** Metrics with a node tile: their notes show in the tile. */
const TILE_METRICS: Record<string, true> = { host_cpu: true, memory: true, disk: true, network: true, engine: true }
const TOP = 5

/** The Usage tab of a node: totals, engines, top dens, history and notes. */
export function NodeUsageTab({ nodeRef, summary, onChanged }: { nodeRef: string; summary: NodeSummary; onChanged: () => void }) {
  if (!summary.online && !summary.local) return <p className="muted">The node is offline.</p>
  if (!hasFeature(summary, 'metrics')) {
    return (
      <div className="callout" role="note">
        <p>Usage needs a newer Knoll on {summary.name}.</p>
        <NeedsUpgrade node={summary} feature="metrics" onStarted={onChanged} />
      </div>
    )
  }
  return <NodeUsageView nodeRef={nodeRef} />
}

function nodeCharts(h: MetricHistory, n: NodeUsage | undefined): ChartDef[] {
  return [
    {
      title: 'CPU',
      format: cores,
      series: [{ label: 'Host', get: (p) => p.cpu }],
      limit: { value: h.cpu_limit || (n?.cpus ?? 0), label: 'CPUs' },
    },
    {
      title: 'Memory',
      format: size,
      bytes: true,
      series: [{ label: 'Used', get: (p) => p.memory }],
      limit: { value: h.memory_limit || (n?.memory_total ?? 0), label: 'Total' },
    },
    {
      title: 'Network',
      format: rate,
      bytes: true,
      series: [
        { label: 'In', get: (p) => p.net_rx_rate },
        { label: 'Out', get: (p) => p.net_tx_rate },
      ],
    },
    {
      title: 'Disk',
      format: size,
      bytes: true,
      series: [{ label: 'Used', get: (p) => p.disk }],
      limit: { value: n?.disk_total ?? 0, label: 'Size' },
    },
    { title: 'Dens running', format: (v) => String(Math.round(v)), series: [{ label: 'Running', get: (p) => p.dens ?? 0 }] },
  ]
}

function NodeUsageView({ nodeRef }: { nodeRef: string }) {
  const { client } = useApp()
  const current = usePoll((signal) => nodeCurrent(client, nodeRef, signal), 10_000, `node-usage:${nodeRef}`)
  const n = current.data?.node
  const live = (current.data?.dens ?? []).filter((b) => sampled(b.at))
  const byCpu = [...live].sort((a, b) => b.cpu - a.cpu).slice(0, TOP)
  const byMemory = [...live].sort((a, b) => b.memory - a.memory).slice(0, TOP)

  return (
    <div className="stack usage-tab">
      <ErrorNote error={current.error} onRetry={current.reload} />
      {current.loading && <p className="muted">Loading usage…</p>}
      {n && <TileGrid tiles={nodeTiles(n)} notes={n.notes} label="Node usage" />}
      {n && (n.engines ?? []).length > 0 && (
        <div className="table-wrap card flush">
          <table className="table">
            <caption className="sr-only">Runtimes</caption>
            <thead>
              <tr>
                <th scope="col">Runtime</th>
                <th scope="col">Dens</th>
                <th scope="col">CPU</th>
                <th scope="col">Memory</th>
                <th scope="col">Disk free</th>
                <th scope="col">Images</th>
                <th scope="col">Containers</th>
                <th scope="col">Volumes</th>
              </tr>
            </thead>
            <tbody>
              {(n.engines ?? []).map((e) => (
                <tr key={e.id}>
                  <td>{engineName(e.id)}</td>
                  <td className="small">{e.dens}</td>
                  <td className="small">
                    {cores(e.cpu)} of {e.cpus}
                  </td>
                  <td className="small">
                    {size(e.memory_used)} of {size(e.memory)}
                  </td>
                  <td className="small">{size(e.disk_free)}</td>
                  <td className="small">{size(e.images)}</td>
                  <td className="small">{size(e.containers)}</td>
                  <td className="small">{size(e.volumes)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {current.data && (
        <div className="top-dens">
          <TopList title="Top dens by CPU" nodeRef={nodeRef} dens={byCpu} value={(b) => cores(b.cpu)} />
          <TopList title="Top dens by memory" nodeRef={nodeRef} dens={byMemory} value={(b) => size(b.memory)} />
        </div>
      )}
      <UsageHistory
        load={(q, signal) => nodeHistory(client, nodeRef, q, signal)}
        pollKey={`node-hist:${nodeRef}`}
        charts={(h) => nodeCharts(h, n)}
      >
        {(h) => <NoteList notes={uniqueNotes(n?.notes, h?.notes).filter((x) => !n || !TILE_METRICS[x.metric])} />}
      </UsageHistory>
    </div>
  )
}

function TopList({
  title,
  nodeRef,
  dens,
  value,
}: {
  title: string
  nodeRef: string
  dens: DenUsage[]
  value: (b: DenUsage) => string
}) {
  return (
    <section className="card stack" aria-label={title}>
      <h2 className="h3">{title}</h2>
      {dens.length === 0 ? (
        <p className="muted small">No running dens.</p>
      ) : (
        <ol className="top-list">
          {dens.map((b) => (
            <li key={b.den_id}>
              <Link href={denHref(nodeRef, b.den_id)}>{b.name}</Link>
              <span className="muted small">{value(b)}</span>
            </li>
          ))}
        </ol>
      )}
    </section>
  )
}
