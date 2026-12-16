import { useState } from 'react'
import { denHistory, denProcesses, nodeCurrent } from '../../api/metrics'
import type { Den, NodeSummary, ProcessList } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { UsageHistory, type ChartDef } from '../../components/metrics/UsageHistory'
import { NoteList, UsageTiles } from '../../components/metrics/UsageTiles'
import { usePoll } from '../../hooks/usePoll'
import { notAllowed } from '../../lib/allowed'
import { hasFeature } from '../../lib/features'
import { relativeTime } from '../../lib/format'
import { cores, rate, sampled, size, uniqueNotes } from '../../lib/metrics'

/** Metrics with a tile: their notes show in the tile. */
const TILE_METRICS: Record<string, true> = { cpu: true, memory: true, disk: true, network: true, block_io: true, pids: true }

interface Props {
  nodeId: string
  den: Den
  node: NodeSummary | undefined
  mayUse: boolean
}

/** The Usage tab of a den: live tiles, history charts, facts, notes and processes. */
export function UsageTab({ nodeId, den, node, mayUse }: Props) {
  if (!node) return <p className="muted">Loading usage…</p>
  if (!hasFeature(node, 'metrics')) {
    return (
      <div className="callout" role="note">
        <p>Usage needs a newer Knoll on {node.name}.</p>
        <NeedsUpgrade node={node} feature="metrics" />
      </div>
    )
  }
  return <DenUsageView nodeId={nodeId} den={den} mayUse={mayUse} />
}

function denCharts(h: { cpu_limit: number; memory_limit: number }): ChartDef[] {
  return [
    { title: 'CPU', format: cores, series: [{ label: 'CPU', get: (p) => p.cpu }], limit: { value: h.cpu_limit, label: 'Limit' } },
    {
      title: 'Memory',
      format: size,
      bytes: true,
      series: [{ label: 'Memory', get: (p) => p.memory }],
      limit: { value: h.memory_limit, label: 'Limit' },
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
      title: 'Block IO',
      format: rate,
      bytes: true,
      series: [
        { label: 'Read', get: (p) => p.block_read_rate },
        { label: 'Write', get: (p) => p.block_write_rate },
      ],
    },
    { title: 'Disk', format: size, bytes: true, series: [{ label: 'Disk', get: (p) => p.disk }] },
  ]
}

function DenUsageView({ nodeId, den, mayUse }: { nodeId: string; den: Den; mayUse: boolean }) {
  const { client } = useApp()
  const current = usePoll((signal) => nodeCurrent(client, nodeId, signal), 10_000, `usage-now:${nodeId}:${den.id}`)
  const u = current.data?.dens?.find((b) => b.den_id === den.id)
  const live = !!u && sampled(u.at)
  const recording = !!u && ((u.recording_cpu ?? 0) > 0 || (u.recording_memory ?? 0) > 0)

  return (
    <div className="stack usage-tab">
      <ErrorNote error={current.error} onRetry={current.reload} />
      {current.loading && <p className="muted">Loading usage…</p>}
      {current.data && !live && (
        <p className="muted" role="note">
          No live values: the node measures a den while it runs.
        </p>
      )}
      {u && <UsageTiles usage={u} />}
      {u && (
        <dl className="facts wide usage-facts" aria-label="Connections">
          {den.kind === 'desktop' && (
            <div>
              <dt>Display clients</dt>
              <dd>{u.vnc_clients}</dd>
            </div>
          )}
          <div>
            <dt>Port connections</dt>
            <dd>{u.port_conns}</dd>
          </div>
          {recording && (
            <div>
              <dt>Recording encoder</dt>
              <dd>
                {cores(u.recording_cpu ?? 0)} · {size(u.recording_memory ?? 0)}
              </dd>
            </div>
          )}
          <div>
            <dt>Last activity</dt>
            <dd>{relativeTime(u.last_active_at)}</dd>
          </div>
        </dl>
      )}
      <UsageHistory
        load={(q, signal) => denHistory(client, nodeId, den.id, q, signal)}
        pollKey={`usage-hist:${nodeId}:${den.id}`}
        charts={denCharts}
      >
        {(h) => <NoteList notes={uniqueNotes(u?.notes, h?.notes).filter((n) => !u || !TILE_METRICS[n.metric])} />}
      </UsageHistory>

      <Processes nodeId={nodeId} den={den} mayUse={mayUse} />
    </div>
  )
}

/** The top processes of a running den, on request (GET .../processes, needs "use"). */
function Processes({ nodeId, den, mayUse }: { nodeId: string; den: Den; mayUse: boolean }) {
  const { client } = useApp()
  const [list, setList] = useState<ProcessList | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const running = den.state === 'running'
  const reason = !mayUse ? notAllowed('use', 'den') : !running ? 'Start the den first' : undefined

  const load = async () => {
    setBusy(true)
    setError(null)
    try {
      setList(await denProcesses(client, nodeId, den.id))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card stack" aria-label="Processes">
      <div className="usage-head">
        <h2 className="h3">Processes</h2>
        <button type="button" className="btn small" disabled={busy || !!reason} title={reason} onClick={() => void load()}>
          {busy ? 'Reading…' : list ? 'Refresh' : 'Show processes'}
        </button>
      </div>
      <ErrorNote error={error} />
      {list && (
        <>
          <p className="muted small">
            {list.total} processes in the den. The top {list.processes?.length ?? 0} by CPU, {relativeTime(list.at)}.
          </p>
          <div className="table-wrap">
            <table className="table process-table">
              <caption className="sr-only">Processes</caption>
              <thead>
                <tr>
                  <th scope="col">PID</th>
                  <th scope="col">Name</th>
                  <th scope="col">User</th>
                  <th scope="col">CPU</th>
                  <th scope="col">Memory</th>
                  <th scope="col">State</th>
                  <th scope="col">Command</th>
                </tr>
              </thead>
              <tbody>
                {(list.processes ?? []).map((p) => (
                  <tr key={p.pid}>
                    <td className="mono">{p.pid}</td>
                    <td>{p.name}</td>
                    <td className="small">{p.user}</td>
                    <td className="small">{cores(p.cpu)}</td>
                    <td className="small">{size(p.memory)}</td>
                    <td className="small mono">{p.state}</td>
                    <td className="small mono process-command" title={p.command}>
                      {p.command}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  )
}
