import type { Den, DenUsage, MetricHistory, MetricNote, MetricPoint, MetricsCurrent, NodeUsage, ProcessList } from '../src/api/types.ts'
import type { MockNode } from './nodes.ts'

// Usage of the mock nodes and dens for screenshots: fixed values from the names, so that a
// page looks the same on each load. The routes are those of a node from 0.2.15.

const MB = 1024 * 1024
const GB = 1024 * MB
const ZERO = '0001-01-01T00:00:00Z'

/** A number from 0 to 1 from a text: the same text gives the same number. */
function seed(text: string): number {
  let h = 7
  for (const c of text) h = (h * 31 + c.charCodeAt(0)) % 10_007
  return h / 10_007
}

function gvisorNotes(b: Den): MetricNote[] {
  if (b.isolation !== 'runsc') return []
  return [
    { metric: 'memory', text: 'gVisor: memory includes the sandbox kernel and its file cache. Files in /tmp use memory.' },
    { metric: 'disk', text: 'gVisor: /tmp is in memory, not on the disk.' },
    { metric: 'pids', text: 'gVisor: this is the number of sandbox threads, not of the processes in the den.' },
  ]
}

export function denUsage(n: MockNode, b: Den): DenUsage {
  const s = seed(b.id)
  const live = b.state === 'running'
  const cpuLimit = b.resources.cpus ?? 0
  const memLimit = (b.resources.memory_mb || Math.min(n.host.memory_mb, 4096)) * MB
  const notes = gvisorNotes(b)
  if (b.engine === 'builtin') notes.unshift({ metric: 'cpu', text: 'The runtime runs in a virtual machine. CPU and memory are shares of that machine.' })
  return {
    den_id: b.id,
    name: b.name,
    kind: b.kind,
    engine: b.engine,
    isolation: b.isolation,
    state: b.state,
    at: live ? new Date().toISOString() : ZERO,
    cpu: live ? Math.round((0.02 + s * 0.9) * (cpuLimit || 2) * 100) / 100 : 0,
    cpu_limit: cpuLimit,
    node_cpus: n.host.cpus,
    memory: live ? Math.round(memLimit * (0.15 + s * 0.6)) : 0,
    memory_limit: memLimit,
    net_rx: live ? Math.round(s * 120 * MB) : 0,
    net_tx: live ? Math.round(s * 70 * MB) : 0,
    net_rx_rate: live ? Math.round(s * 900 * 1024) : 0,
    net_tx_rate: live ? Math.round(s * 120 * 1024) : 0,
    block_read: live ? Math.round(s * 300 * MB) : 0,
    block_write: live ? Math.round(s * 80 * MB) : 0,
    block_read_rate: 0,
    block_write_rate: live ? Math.round(s * 64 * 1024) : 0,
    pids: live ? 40 + Math.round(s * 140) : 0,
    disk_rw: Math.round((5 + s * 40) * MB),
    disk_home: Math.round((60 + s * 300) * MB),
    disk_image: Math.round(2.3 * GB),
    disk_at: new Date().toISOString(),
    vnc_clients: live && b.kind === 'desktop' ? 1 : 0,
    port_conns: 0,
    notes,
  }
}

export function nodeUsage(n: MockNode, dens: Den[]): NodeUsage {
  const s = seed(n.info.id)
  const used = dens.filter((b) => b.state === 'running').map((b) => denUsage(n, b))
  const sum = (f: (u: DenUsage) => number) => used.reduce((t, u) => t + f(u), 0)
  const memTotal = n.host.memory_mb * MB
  const diskTotal = Math.max(n.host.disk_free_mb * MB * 1.6, 64 * GB)
  return {
    node_id: n.info.id,
    at: new Date().toISOString(),
    os: n.info.os,
    cpus: n.host.cpus,
    cpu: Math.round((sum((u) => u.cpu) + n.host.cpus * (0.05 + s * 0.25)) * 100) / 100,
    load1: 0.4 + s * 2,
    load5: 0.3 + s * 1.5,
    load15: 0.2 + s,
    uptime_sec: Math.round(3600 * (5 + s * 200)),
    memory: Math.round(sum((u) => u.memory) + memTotal * (0.2 + s * 0.3)),
    memory_total: memTotal,
    disk_total: diskTotal,
    disk_free: n.host.disk_free_mb * MB,
    net_rx_rate: Math.round(s * 2 * MB),
    net_tx_rate: Math.round(s * 300 * 1024),
    dens: used.length,
    dens_cpu: sum((u) => u.cpu),
    dens_memory: sum((u) => u.memory),
    engine_cpu: 0.05 + s * 0.2,
    engine_memory: Math.round((300 + s * 400) * MB),
    knoll_cpu: 0.01 + s * 0.03,
    knoll_memory: Math.round((40 + s * 30) * MB),
    engines: [],
    notes: [],
  }
}

function history(url: URL, nodeId: string, u: { cpu: number; memory: number; limit: number }, denId?: string): MetricHistory {
  const to = Number(url.searchParams.get('to')) || Date.now() / 1000
  const from = Number(url.searchParams.get('from')) || to - 3600
  const step = Number(url.searchParams.get('step')) || 10
  const points: MetricPoint[] = []
  for (let t = from, i = 0; t <= to && i < 400; t += step, i++) {
    const w = 0.6 + 0.4 * Math.sin(i / 6)
    points.push({
      t: new Date(t * 1000).toISOString(),
      cpu: u.cpu * w,
      cpu_max: u.cpu * (w + 0.2),
      memory: u.memory * (0.9 + 0.1 * w),
      memory_max: u.memory,
      net_rx_rate: 200_000 * w,
      net_tx_rate: 40_000 * w,
      block_read_rate: 0,
      block_write_rate: 30_000 * w,
      pids: 100,
      disk: 180 * MB,
    })
  }
  return {
    den_id: denId,
    node_id: nodeId,
    from: new Date(from * 1000).toISOString(),
    to: new Date(to * 1000).toISOString(),
    step,
    cpu_limit: 0,
    memory_limit: u.limit,
    points,
  }
}

/** The body of a GET /api/v1/metrics/... route of the Node API, or undefined for another route. */
export function metricsRoute(n: MockNode, dens: Den[], method: string, rest: string, url: URL): unknown {
  if (method !== 'GET' || !rest.startsWith('/metrics/')) return undefined
  if (rest === '/metrics/current') {
    return { node: nodeUsage(n, dens), dens: dens.map((b) => denUsage(n, b)) } satisfies MetricsCurrent
  }
  if (rest === '/metrics/node') {
    const u = nodeUsage(n, dens)
    return history(url, n.info.id, { cpu: u.cpu, memory: u.memory, limit: u.memory_total })
  }
  const pm = rest.match(/^\/metrics\/dens\/([^/]+)\/processes$/)
  if (pm) {
    return {
      at: new Date().toISOString(),
      total: 3,
      processes: [
        { pid: 1, user: 'root', name: 'init', command: '/sbin/init', state: 'S', cpu: 0, memory: 8 * MB },
        { pid: 42, user: 'knoll', name: 'xfce4-session', command: 'xfce4-session', state: 'S', cpu: 0.02, memory: 60 * MB },
        { pid: 77, user: 'knoll', name: 'firefox', command: 'firefox', state: 'S', cpu: 0.3, memory: 420 * MB },
      ],
    } satisfies ProcessList
  }
  const bm = rest.match(/^\/metrics\/dens\/([^/]+)$/)
  const b = bm && dens.find((x) => x.id === decodeURIComponent(bm[1]))
  if (b) {
    const u = denUsage(n, b)
    return history(url, n.info.id, { cpu: u.cpu, memory: u.memory, limit: u.memory_limit }, b.id)
  }
  return undefined
}
