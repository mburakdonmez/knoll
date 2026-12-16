import type { HistoryQuery } from '../api/metrics'
import type { DenUsage, MetricNote, NodeUsage } from '../api/types'
import { cpus } from './format'

/** A history range of the range picker, and the step that the node gets for it. */
export interface MetricRange {
  id: '1h' | '24h' | '7d' | '30d' | '1y'
  label: string
  /** Seconds. */
  seconds: number
  /** Seconds between two points. */
  step: number
}

export const RANGES: readonly MetricRange[] = [
  { id: '1h', label: '1 h', seconds: 3600, step: 10 },
  { id: '24h', label: '24 h', seconds: 86_400, step: 300 },
  { id: '7d', label: '7 d', seconds: 7 * 86_400, step: 1800 },
  { id: '30d', label: '30 d', seconds: 30 * 86_400, step: 7200 },
  { id: '1y', label: '1 y', seconds: 365 * 86_400, step: 86_400 },
]

export type RangeId = MetricRange['id']

export function rangeOf(id: RangeId): MetricRange {
  return RANGES.find((r) => r.id === id) ?? RANGES[0]
}

/** How often to load a history again: every step, from 10 s to 5 min. */
export function historyInterval(r: MetricRange): number {
  return Math.min(300_000, Math.max(10_000, r.step * 1000))
}

/** The history request of a range that ends now. */
export function rangeQuery(r: MetricRange, now = Date.now()): HistoryQuery {
  const to = now / 1000
  return { from: to - r.seconds, to, step: r.step }
}

const UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']

function short(n: number): string {
  const s = n < 10 ? n.toFixed(1) : String(Math.round(n))
  return s.endsWith('.0') ? s.slice(0, -2) : s
}

/** Bytes with a unit of 1024: "512 B", "3.2 MB", "120 MB", "1.5 GB". */
export function size(bytes: number): string {
  let n = Math.max(0, bytes || 0)
  let u = 0
  while (n >= 1024 && u < UNITS.length - 1) {
    n /= 1024
    u++
  }
  return u === 0 ? `${Math.round(n)} B` : `${short(n)} ${UNITS[u]}`
}

/** Bytes per second: "1.2 MB/s". */
export function rate(bytesPerSec: number): string {
  return `${size(bytesPerSec)}/s`
}

/** A number of cores: "0.25", "1.5", "12". */
export function coresValue(n: number): string {
  const v = Math.max(0, n || 0)
  if (v === 0) return '0'
  if (v < 1) return String(Math.round(v * 100) / 100)
  if (v < 10) return String(Math.round(v * 10) / 10)
  return String(Math.round(v))
}

/** Cores: "0.25 cores", "1 core". */
export function cores(n: number): string {
  const v = coresValue(n)
  return `${v} ${v === '1' ? 'core' : 'cores'}`
}

/** "25%" of part in whole; empty when whole is 0. */
export function percent(part: number, whole: number): string {
  if (!(whole > 0)) return ''
  return `${Math.round((Math.max(0, part) / whole) * 100)}%`
}

/** The share of part in whole, from 0 to 1; 0 when whole is 0. */
export function share(part: number, whole: number): number {
  if (!(whole > 0)) return 0
  return Math.min(1, Math.max(0, part / whole))
}

/** Uptime: "3 d 4 h", "5 h 12 min", "12 min". */
export function uptime(sec: number): string {
  const m = Math.floor(Math.max(0, sec) / 60)
  const h = Math.floor(m / 60)
  const d = Math.floor(h / 24)
  if (d > 0) return `${d} d ${h % 24} h`
  if (h > 0) return `${h} h ${m % 60} min`
  return `${m} min`
}

/** The node has a sample: Go sends the zero time ("0001-01-01T00:00:00Z") for none. */
export function sampled(at: string | undefined): boolean {
  if (!at) return false
  const t = Date.parse(at)
  return !Number.isNaN(t) && t > 0
}

/** The CPU capacity of a den in cores: its limit, else the CPUs of its engine. */
export function cpuCapacity(u: Pick<DenUsage, 'cpu_limit' | 'node_cpus'>): number {
  return u.cpu_limit > 0 ? u.cpu_limit : u.node_cpus
}

/** The notes of one metric. */
export function notesFor(notes: readonly MetricNote[] | null | undefined, metric: string): MetricNote[] {
  return (notes ?? []).filter((n) => n.metric === metric)
}

/** Notes without duplicates (the same metric and text). */
export function uniqueNotes(...lists: (readonly MetricNote[] | null | undefined)[]): MetricNote[] {
  const seen = new Set<string>()
  const out: MetricNote[] = []
  for (const n of lists.flatMap((l) => l ?? [])) {
    const k = `${n.metric}\n${n.text}`
    if (seen.has(k)) continue
    seen.add(k)
    out.push(n)
  }
  return out
}

/** "14:05" for a range up to a day, else "3 Nov" (or "3 Nov 2026" for a year). */
export function axisTime(ms: number, rangeSec: number): string {
  const d = new Date(ms)
  if (rangeSec <= 86_400) return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
  if (rangeSec <= 31 * 86_400) return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' })
  return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' })
}

/** The time of a hovered point: date and time. */
export function pointTime(ms: number): string {
  return new Date(ms).toLocaleString(undefined, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })
}

/** A round top for the y-axis, at least `max`. With `bytes`, round in KB, MB or GB. */
export function niceMax(max: number, bytes = false): number {
  if (!(max > 0)) return 1
  const base = bytes ? 1024 : 1000
  const unit = bytes && max >= 1024 ? base ** Math.floor(Math.log(max) / Math.log(base)) : 1
  const m = max / unit
  const mag = 10 ** Math.floor(Math.log10(m))
  const nice = [1, 2, 2.5, 5, 10].map((f) => f * mag).find((v) => v >= m) ?? 10 * mag
  return nice * unit
}

/** The runs of points without a gap, as [first, last] indexes. A gap is a distance over 1.5 steps. */
export function segments(times: readonly number[], stepSec: number): [number, number][] {
  const out: [number, number][] = []
  const gap = stepSec * 1000 * 1.5
  let start = 0
  for (let i = 1; i <= times.length; i++) {
    if (i === times.length || times[i] - times[i - 1] > gap) {
      if (times.length > 0) out.push([start, i - 1])
      start = i
    }
  }
  return out
}

/**
 * One usage tile: a metric key (for its notes), a value and a short token under it.
 * The tile shows the detail in its tooltip only.
 */
export interface TileData {
  metric: string
  label: string
  value: string
  /** A very short token beside the meter, for example "35%". */
  short?: string
  /** The tooltip of the tile: the exact numbers. */
  detail?: string
  /** 0 to 1: a meter under the value. */
  share?: number
}

/** The tiles of one den: CPU, memory, disk, network, block IO and PIDs. */
export function denTiles(u: DenUsage): TileData[] {
  const live = sampled(u.at)
  const cap = cpuCapacity(u)
  const none = '—'
  return [
    {
      metric: 'cpu',
      label: 'CPU',
      value: live ? cores(u.cpu) : none,
      short: live && cap > 0 ? percent(u.cpu, cap) : undefined,
      detail: live && cap > 0 ? `${percent(u.cpu, cap)} of ${cores(cap)}${u.cpu_limit > 0 ? ' (limit)' : ''}` : undefined,
      share: live && cap > 0 ? share(u.cpu, cap) : undefined,
    },
    {
      metric: 'memory',
      label: 'Memory',
      value: live ? size(u.memory) : none,
      short: live && u.memory_limit > 0 ? percent(u.memory, u.memory_limit) : undefined,
      detail: live && u.memory_limit > 0 ? `${percent(u.memory, u.memory_limit)} of ${size(u.memory_limit)}` : undefined,
      share: live && u.memory_limit > 0 ? share(u.memory, u.memory_limit) : undefined,
    },
    {
      metric: 'disk',
      label: 'Disk',
      value: u.disk_at ? size(u.disk_rw + u.disk_home) : none,
      detail: u.disk_at ? `Changes ${size(u.disk_rw)} · home ${size(u.disk_home)} · image ${size(u.disk_image)}` : undefined,
    },
    {
      metric: 'network',
      label: 'Network in/out',
      value: live ? `↓ ${rate(u.net_rx_rate)}` : none,
      short: live ? `↑ ${rate(u.net_tx_rate)}` : undefined,
      detail: live ? `Now: ${rate(u.net_rx_rate)} in, ${rate(u.net_tx_rate)} out\nSince start: ${size(u.net_rx)} in, ${size(u.net_tx)} out` : undefined,
    },
    {
      metric: 'block_io',
      label: 'Block IO',
      value: live ? `R ${rate(u.block_read_rate)}` : none,
      short: live ? `W ${rate(u.block_write_rate)}` : undefined,
      detail: live
        ? `Now: ${rate(u.block_read_rate)} read, ${rate(u.block_write_rate)} written\nSince start: ${size(u.block_read)} read, ${size(u.block_write)} written`
        : undefined,
    },
    { metric: 'pids', label: 'PIDs', value: live ? String(u.pids) : none },
  ]
}

/** The tiles of a node: host CPU, memory, disk, network, uptime, dens, engine and Knoll. */
export function nodeTiles(n: NodeUsage): TileData[] {
  const diskUsed = Math.max(0, n.disk_total - n.disk_free)
  return [
    {
      metric: 'host_cpu',
      label: 'Host CPU',
      value: cores(n.cpu),
      short: percent(n.cpu, n.cpus),
      detail: `${percent(n.cpu, n.cpus)} of ${cpus(n.cpus)} · load ${n.load1.toFixed(2)} ${n.load5.toFixed(2)} ${n.load15.toFixed(2)}`,
      share: share(n.cpu, n.cpus),
    },
    {
      metric: 'memory',
      label: 'Memory',
      value: size(n.memory),
      short: percent(n.memory, n.memory_total),
      detail: `${percent(n.memory, n.memory_total)} of ${size(n.memory_total)}`,
      share: share(n.memory, n.memory_total),
    },
    {
      metric: 'disk',
      label: 'Disk',
      value: size(diskUsed),
      short: percent(diskUsed, n.disk_total),
      detail: `${size(n.disk_free)} free of ${size(n.disk_total)}`,
      share: share(diskUsed, n.disk_total),
    },
    {
      metric: 'network',
      label: 'Network in/out',
      value: `↓ ${rate(n.net_rx_rate)}`,
      short: `↑ ${rate(n.net_tx_rate)}`,
      detail: `${rate(n.net_rx_rate)} in, ${rate(n.net_tx_rate)} out`,
    },
    { metric: 'uptime', label: 'Uptime', value: uptime(n.uptime_sec) },
    {
      metric: 'dens',
      label: 'Dens',
      value: String(n.dens),
      short: 'running',
      detail: `The running dens use ${cores(n.dens_cpu)} and ${size(n.dens_memory)}.`,
    },
    { metric: 'engine', label: 'Engine', value: cores(n.engine_cpu), short: size(n.engine_memory), detail: `Memory ${size(n.engine_memory)}` },
    { metric: 'knoll', label: 'Knoll', value: cores(n.knoll_cpu), short: size(n.knoll_memory), detail: `The Knoll process: ${cores(n.knoll_cpu)}, ${size(n.knoll_memory)}` },
  ]
}
