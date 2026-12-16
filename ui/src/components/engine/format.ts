import type { Capacity, EngineResources, Progress, ProgressStep } from '../../api/types'

const MB = 1_000_000

/** Bytes as whole megabytes, without the unit: 412 345 678 → "412". */
export function megabytes(bytes: number): string {
  return String(Math.round(bytes / MB))
}

/** Download speed: "8.4 MB/s" under 10 MB/s, "18 MB/s" above. */
export function speed(bytesPerSec: number): string {
  const mbs = bytesPerSec / MB
  return `${mbs < 10 ? mbs.toFixed(1) : Math.round(mbs)} MB/s`
}

/** Seconds as m:ss, or h:mm:ss from one hour. */
export function eta(sec: number): string {
  const s = Math.max(0, Math.round(sec))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

/** True while some download of the progress still runs. */
export function downloading(p: Progress): boolean {
  return !!p.bytes_total && (p.bytes_done ?? 0) < p.bytes_total
}

/**
 * Overall percent: the server value, else the weighted sum of the steps. The server leaves out a
 * percent of 0, so an active step without bytes counts as not started here: else the bar jumps
 * forward at the start of a step and back when its first bytes come.
 */
export function overallPercent(p: Progress): number | undefined {
  if (typeof p.percent === 'number') return Math.max(0, Math.min(100, p.percent))
  if (!p.steps?.length) return undefined
  const sum = p.steps.reduce((acc, s) => acc + (s.state === 'active' && !s.bytes_total ? 0 : (s.weight * segmentFill(s)) / 100), 0)
  return Math.min(100, sum)
}

/**
 * The line of numbers under the bar: "412 of 870 MB · 18 MB/s · 0:25 left", or "42%" when
 * `withPercent` and nothing else is known. The step text is not part of it.
 */
export function progressNumbers(p: Progress, withPercent = true): string {
  const parts: string[] = []
  if (downloading(p)) {
    parts.push(`${megabytes(p.bytes_done ?? 0)} of ${megabytes(p.bytes_total ?? 0)} MB`)
    if (p.bytes_per_sec && p.bytes_per_sec > 0) parts.push(speed(p.bytes_per_sec))
  } else if (withPercent) {
    const pct = overallPercent(p)
    if (pct !== undefined) parts.push(`${Math.floor(pct)}%`)
  }
  if (p.eta_sec && p.eta_sec > 0) parts.push(`${eta(p.eta_sec)} left`)
  return parts.join(' · ')
}

/** How full a segment is drawn, in percent of its own width. */
export function segmentFill(s: ProgressStep): number {
  switch (s.state) {
    case 'done':
    case 'failed':
      return 100
    case 'pending':
      return 0
    case 'active':
      if (s.bytes_total) return Math.min(100, ((s.bytes_done ?? 0) / s.bytes_total) * 100)
      return 100
  }
}

const STATE_WORD: Record<ProgressStep['state'], string> = {
  pending: 'Waiting',
  active: 'Running',
  done: 'Done',
  failed: 'Failed',
}

/** Tooltip of a segment: "Debian image · 120 of 322 MB", or "Unpack · Done". */
export function segmentTip(s: ProgressStep): string {
  if (s.bytes_total) return `${s.label} · ${megabytes(s.bytes_done ?? 0)} of ${megabytes(s.bytes_total)} MB`
  return `${s.label} · ${STATE_WORD[s.state]}`
}

/** GB with at most one decimal: 4096 MB → "4", 15 872 MB → "15.5". */
export function gigabytes(mb: number): string {
  return String(Math.round((mb / 1024) * 10) / 10)
}

/** Read-only chips of the host: "12 CPUs", "15.5 GB", "873 GB free". */
export function hostChips(h: Capacity): { kind: 'cpu' | 'memory' | 'disk'; label: string }[] {
  return [
    { kind: 'cpu', label: `${h.cpus} ${h.cpus === 1 ? 'CPU' : 'CPUs'}` },
    { kind: 'memory', label: `${gigabytes(h.memory_mb)} GB` },
    { kind: 'disk', label: `${Math.floor(h.disk_free_mb / 1024)} GB free` },
  ]
}

/** Read-only chips of the VM size: "4 CPUs", "4 GB", "40 GB disk". */
export function resourceChips(r: EngineResources): { kind: 'cpu' | 'memory' | 'disk'; label: string }[] {
  const out: { kind: 'cpu' | 'memory' | 'disk'; label: string }[] = []
  if (r.cpus) out.push({ kind: 'cpu', label: `${r.cpus} ${r.cpus === 1 ? 'CPU' : 'CPUs'}` })
  if (r.memory_mb) out.push({ kind: 'memory', label: `${gigabytes(r.memory_mb)} GB` })
  if (r.disk_gb) out.push({ kind: 'disk', label: `${r.disk_gb} GB disk` })
  return out
}

export interface ResourceInput {
  cpus: string
  memoryGb: string
  diskGb: string
}

export interface ResourceLimits {
  maxCpus?: number
  maxMemoryGb?: number
  minDiskGb: number
  maxDiskGb?: number
}

/** Input limits from the host: the VM cannot get more than the machine has. */
export function resourceLimits(current: EngineResources, host?: Capacity): ResourceLimits {
  return {
    maxCpus: host?.cpus,
    maxMemoryGb: host ? Math.floor((host.memory_mb / 1024) * 10) / 10 : undefined,
    minDiskGb: 10,
    maxDiskGb: host ? (current.disk_gb ?? 0) + Math.floor(host.disk_free_mb / 1024) : undefined,
  }
}

export function resourceInput(r: EngineResources): ResourceInput {
  return {
    cpus: r.cpus ? String(r.cpus) : '',
    memoryGb: r.memory_mb ? gigabytes(r.memory_mb) : '',
    diskGb: r.disk_gb ? String(r.disk_gb) : '',
  }
}

/** The reason why the input is not valid, or null. */
export function resourceProblem(v: ResourceInput, l: ResourceLimits): string | null {
  const cpus = Number(v.cpus)
  if (!v.cpus.trim() || !Number.isInteger(cpus) || cpus < 1) return 'Set 1 or more CPUs.'
  if (l.maxCpus !== undefined && cpus > l.maxCpus) return `This machine has ${l.maxCpus} CPUs.`
  const mem = Number(v.memoryGb)
  if (!v.memoryGb.trim() || !Number.isFinite(mem) || mem < 1) return 'Set 1 GB of memory or more.'
  if (l.maxMemoryGb !== undefined && mem > l.maxMemoryGb) return `This machine has ${l.maxMemoryGb} GB of memory.`
  const disk = Number(v.diskGb)
  if (!v.diskGb.trim() || !Number.isInteger(disk) || disk < l.minDiskGb) return `Set ${l.minDiskGb} GB of disk or more.`
  if (l.maxDiskGb !== undefined && disk > l.maxDiskGb) return `Only ${l.maxDiskGb} GB of disk fit on this machine.`
  return null
}

export function toResources(v: ResourceInput): EngineResources {
  return {
    cpus: Math.round(Number(v.cpus)),
    memory_mb: Math.round(Number(v.memoryGb) * 1024),
    disk_gb: Math.round(Number(v.diskGb)),
  }
}
