import { vi } from 'vitest'
import type { DenUsage, ImageStatus, Job, NodeEngine, NodeUsage } from '../api/types'

/** A job of GET /jobs: a running Desktop build on Docker by default. */
export const job = (over: Partial<Job> = {}): Job => ({
  id: 'j1',
  kind: 'image_build',
  title: 'Build Desktop image',
  node_id: 'n1',
  engine: 'docker',
  target: 'desktop',
  state: 'running',
  created_at: '2026-10-29T10:00:00Z',
  actions: ['cancel'],
  ...over,
})

/** A ready engine row of a node: Docker, the default, by default. */
export const nodeEngine = (over: Partial<NodeEngine> = {}): NodeEngine => ({
  id: 'docker',
  name: 'Docker',
  default: true,
  ready: true,
  engine: 'docker 28.4',
  isolations: ['runc'],
  kinds: ['desktop', 'shell'],
  dens: { running: 0, total: 0 },
  ...over,
})

/** A knoll image row of GET /images. */
export const imageStatus = (over: Partial<ImageStatus> = {}): ImageStatus => ({
  engine: 'docker',
  kind: 'desktop',
  ref: 'knoll/desktop:7',
  version: '7',
  status: 'ready',
  size_bytes: 2_400_000_000,
  download_bytes: 870_000_000,
  available_sources: ['release', 'build'],
  actions: [],
  ...over,
})

const MB = 1024 * 1024

/** A sample of a running desktop den: 1 core and 512 MB limits, on a node with 12 CPUs. */
export const denUsage = (over: Partial<DenUsage> = {}): DenUsage => ({
  den_id: 'b1',
  name: 'dev',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runsc',
  state: 'running',
  at: '2026-11-02T10:00:00Z',
  cpu: 0.5,
  cpu_limit: 1,
  node_cpus: 12,
  memory: 256 * MB,
  memory_limit: 512 * MB,
  net_rx: 210 * MB,
  net_tx: 4 * MB,
  net_rx_rate: 1.5 * MB,
  net_tx_rate: 30 * 1024,
  block_read: 0,
  block_write: 200 * MB,
  block_read_rate: 0,
  block_write_rate: 2 * MB,
  pids: 41,
  disk_rw: 3 * MB,
  disk_home: 100 * MB,
  disk_image: 2400 * MB,
  disk_at: '2026-11-02T09:58:00Z',
  vnc_clients: 1,
  port_conns: 2,
  ...over,
})

/** A sample of a node: 12 CPUs, 32 GB. */
export const nodeUsage = (over: Partial<NodeUsage> = {}): NodeUsage => ({
  node_id: 'n1',
  at: '2026-11-02T10:00:00Z',
  os: 'linux',
  cpus: 12,
  cpu: 3,
  load1: 2.5,
  load5: 2,
  load15: 1.5,
  uptime_sec: 3 * 86_400 + 4 * 3600,
  memory: 8 * 1024 * MB,
  memory_total: 32 * 1024 * MB,
  disk_total: 500 * 1024 * MB,
  disk_free: 300 * 1024 * MB,
  net_rx_rate: MB,
  net_tx_rate: 0,
  dens: 2,
  dens_cpu: 1.5,
  dens_memory: 2 * 1024 * MB,
  engine_cpu: 0.2,
  engine_memory: 300 * MB,
  knoll_cpu: 0.01,
  knoll_memory: 60 * MB,
  engines: [
    { id: 'docker', cpus: 12, memory: 32 * 1024 * MB, dens: 2, cpu: 1.5, memory_used: 2 * 1024 * MB, disk_free: 300 * 1024 * MB, images: 5 * 1024 * MB, containers: 200 * MB, volumes: MB },
  ],
  ...over,
})

export type Handler = (init: RequestInit | undefined, url: URL) => Response | Promise<Response>
export type Routes = Record<string, Handler>

export const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

/** Stubs fetch with "METHOD /path" routes; unknown routes answer 404 with the error envelope. */
export function mockFetch(routes: Routes) {
  // Request bodies in these tests are JSON objects built by the client under test.
  const calls: { method: string; path: string; body: Record<string, unknown> | undefined }[] = []
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://ui.test')
    const method = init?.method ?? 'GET'
    calls.push({ method, path: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined })
    const route = routes[`${method} ${url.pathname}`]
    if (!route) return json(404, { error: { code: 'not_found', message: `no route ${method} ${url.pathname}` } })
    return route(init, url)
  })
  vi.stubGlobal('fetch', fn)
  return calls
}
