import { useState, type ReactNode } from 'react'
import type { HistoryQuery } from '../../api/metrics'
import type { MetricHistory, MetricPoint } from '../../api/types'
import { usePoll } from '../../hooks/usePoll'
import { historyInterval, rangeOf, rangeQuery, type RangeId } from '../../lib/metrics'
import { ErrorNote } from '../ErrorNote'
import { MetricChart, type MetricChartProps } from './MetricChart'
import { RangePicker } from './RangePicker'

/** One chart of a history: its series read from the points. */
export interface ChartDef extends Pick<MetricChartProps, 'title' | 'format' | 'bytes' | 'limit'> {
  series: { label: string; get: (p: MetricPoint) => number }[]
}

interface Props {
  /** Loads the history of the range. */
  load: (q: HistoryQuery, signal: AbortSignal) => Promise<MetricHistory>
  /** A new key drops the loaded history. */
  pollKey: string
  charts: (h: MetricHistory) => ChartDef[]
  /** Called with each loaded history, for its notes. */
  children?: (h: MetricHistory | undefined) => ReactNode
}

/** The range picker and the charts of a history, loaded again every step. */
export function UsageHistory({ load, pollKey, charts, children }: Props) {
  const [rangeId, setRangeId] = useState<RangeId>('1h')
  const range = rangeOf(rangeId)
  const history = usePoll(
    (signal) => load(rangeQuery(range), signal),
    historyInterval(range),
    `${pollKey}:${rangeId}`,
  )
  const h = history.data
  const times = (h?.points ?? []).map((p) => Date.parse(p.t))
  return (
    <section className="stack" aria-label="History">
      <div className="usage-head">
        <h2 className="h3">History</h2>
        <RangePicker value={rangeId} onChange={setRangeId} />
      </div>
      <ErrorNote error={history.error} onRetry={history.reload} />
      {history.loading && <p className="muted">Loading history…</p>}
      {h && (
        <div className="metric-charts">
          {charts(h).map((c) => (
            <MetricChart
              key={c.title}
              title={c.title}
              format={c.format}
              bytes={c.bytes}
              limit={c.limit}
              times={times}
              step={h.step || range.step}
              from={Date.parse(h.from)}
              to={Date.parse(h.to)}
              series={c.series.map((s) => ({ label: s.label, values: (h.points ?? []).map(s.get) }))}
            />
          ))}
        </div>
      )}
      {children?.(h)}
    </section>
  )
}
