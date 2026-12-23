import { useLayoutEffect, useRef, useState, type KeyboardEvent, type MouseEvent } from 'react'
import { axisTime, niceMax, pointTime, segments } from '../../lib/metrics'

export interface ChartSeries {
  label: string
  /** One value per time. */
  values: number[]
  /** A CSS color; by default the next color of the chart. */
  color?: string
}

export interface MetricChartProps {
  title: string
  /** Start of each step, in ms, ascending. */
  times: number[]
  series: ChartSeries[]
  /** Seconds between two points: a longer distance is a gap in the line. */
  step: number
  /** The time axis, in ms. */
  from: number
  to: number
  /** A value with its unit: "1.2 MB/s". */
  format: (v: number) => string
  /** Values are bytes: the y-axis uses steps of a 1024 unit. */
  bytes?: boolean
  /** A dashed line, for example the memory limit. */
  limit?: { value: number; label: string }
  height?: number
}

const COLORS = ['var(--primary)', 'var(--focus)', 'var(--warn)']
const PAD = { left: 64, right: 10, top: 10, bottom: 22 }
const DEFAULT_WIDTH = 640

/** The width of the element, from a ResizeObserver; the default where the browser has none. */
function useWidth() {
  const ref = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(DEFAULT_WIDTH)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(([e]) => {
      const w = Math.floor(e.contentRect.width)
      if (w > 0) setWidth(w)
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [])
  return [ref, width] as const
}

/** A line and area chart in SVG: several series, gaps for missing steps, a crosshair on hover. */
export function MetricChart({ title, times, series, step, from, to, format, bytes, limit, height = 180 }: MetricChartProps) {
  const [plotRef, width] = useWidth()
  const [hover, setHover] = useState<number | null>(null)
  const innerW = Math.max(1, width - PAD.left - PAD.right)
  const innerH = Math.max(1, height - PAD.top - PAD.bottom)
  const span = Math.max(1, to - from)
  const top = niceMax(Math.max(0, ...series.flatMap((s) => s.values), limit && limit.value > 0 ? limit.value : 0), bytes)
  const x = (t: number) => PAD.left + ((t - from) / span) * innerW
  const y = (v: number) => PAD.top + innerH * (1 - Math.min(1, Math.max(0, v) / top))
  const base = PAD.top + innerH
  const runs = segments(times, step)
  const colored = series.map((s, i) => ({ ...s, color: s.color ?? COLORS[i % COLORS.length] }))
  const ticks = [0, top / 2, top]
  const rangeSec = span / 1000
  const xTicks = [from, from + span / 2, to]

  const nearest = (t: number) => {
    let best = 0
    for (let i = 1; i < times.length; i++) if (Math.abs(times[i] - t) < Math.abs(times[best] - t)) best = i
    return best
  }
  const onMove = (e: MouseEvent<SVGSVGElement>) => {
    if (times.length === 0) return
    const r = e.currentTarget.getBoundingClientRect()
    const px = (e.clientX - r.left) * (r.width > 0 ? width / r.width : 1)
    setHover(nearest(from + ((px - PAD.left) / innerW) * span))
  }
  const onKey = (e: KeyboardEvent) => {
    // With a modifier the key is a shortcut of the browser, for example Back.
    if (times.length === 0 || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return
    const i = hover ?? times.length - 1
    if (e.key === 'ArrowLeft') setHover(Math.max(0, i - 1))
    else if (e.key === 'ArrowRight') setHover(Math.min(times.length - 1, i + 1))
    else if (e.key === 'Escape') setHover(null)
    else return
    e.preventDefault()
  }

  const last = times.length - 1
  const summary =
    last < 0 ? `${title}: no data` : `${title}, last value: ${colored.map((s) => `${s.label} ${format(s.values[last])}`).join(', ')}`
  const hx = hover === null ? 0 : x(times[hover])

  return (
    <figure className="metric-chart" aria-label={title}>
      <figcaption>
        <span className="metric-chart-title">{title}</span>
        <span className="metric-legend">
          {colored.map((s) => (
            <span key={s.label}>
              <i style={{ background: s.color }} aria-hidden="true" />
              {s.label}
            </span>
          ))}
          {limit && limit.value > 0 && (
            <span>
              <i className="limit" aria-hidden="true" />
              {limit.label} {format(limit.value)}
            </span>
          )}
        </span>
      </figcaption>
      <div className="metric-chart-plot" ref={plotRef}>
        <svg
          width={width}
          height={height}
          viewBox={`0 0 ${width} ${height}`}
          role="img"
          aria-label={summary}
          tabIndex={0}
          onMouseMove={onMove}
          onMouseLeave={() => setHover(null)}
          onKeyDown={onKey}
          onBlur={() => setHover(null)}
        >
          {ticks.map((v) => (
            <g key={v} className="metric-grid">
              <line x1={PAD.left} x2={width - PAD.right} y1={y(v)} y2={y(v)} />
              <text x={PAD.left - 6} y={y(v)} dy="0.32em" textAnchor="end">
                {format(v)}
              </text>
            </g>
          ))}
          {xTicks.map((t, i) => (
            <text key={i} className="metric-axis" x={x(t)} y={height - 6} textAnchor={i === 0 ? 'start' : i === 2 ? 'end' : 'middle'}>
              {axisTime(t, rangeSec)}
            </text>
          ))}
          {colored.map((s) =>
            runs.map(([a, b]) => {
              const pts = times.slice(a, b + 1).map((t, k) => `${x(t).toFixed(1)},${y(s.values[a + k]).toFixed(1)}`)
              const line = `M${pts.join('L')}${a === b ? 'l0.01,0' : ''}`
              return (
                <g key={`${s.label}:${a}`}>
                  <path className="metric-area" d={`${line}L${x(times[b]).toFixed(1)},${base}L${x(times[a]).toFixed(1)},${base}Z`} fill={s.color} />
                  <path className="metric-line" d={line} stroke={s.color} data-series={s.label} />
                </g>
              )
            }),
          )}
          {limit && limit.value > 0 && (
            <line className="metric-limit" x1={PAD.left} x2={width - PAD.right} y1={y(limit.value)} y2={y(limit.value)} data-testid="limit-line" />
          )}
          {hover !== null && (
            <g className="metric-cross">
              <line x1={hx} x2={hx} y1={PAD.top} y2={base} />
              {colored.map((s) => (
                <circle key={s.label} cx={hx} cy={y(s.values[hover])} r={3} fill={s.color} />
              ))}
            </g>
          )}
        </svg>
        {times.length === 0 && <p className="metric-empty muted small">No data for this range.</p>}
        {hover !== null && (
          <div
            className="metric-tip"
            role="status"
            style={hx > width / 2 ? { right: width - hx + 8 } : { left: hx + 8 }}
          >
            <div className="muted">{pointTime(times[hover])}</div>
            {colored.map((s) => (
              <div key={s.label}>
                <i style={{ background: s.color }} aria-hidden="true" />
                {s.label}: <strong>{format(s.values[hover])}</strong>
              </div>
            ))}
          </div>
        )}
      </div>
    </figure>
  )
}
