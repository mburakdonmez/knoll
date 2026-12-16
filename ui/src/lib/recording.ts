import { useEffect, useState } from 'react'
import type { Me, Recording, StopReason } from '../api/types'
import { isDesktopApp } from './shell'

/**
 * Where "this machine" is for a save or a local recording:
 * desktop: the desktop app (native save dialog, then the local hub writes),
 * hub: a browser on a local hub (folder picker over /api/v1/local/folders),
 * browser: a browser on a relay without a local hub (the browser saves).
 */
export type LocalMode = 'desktop' | 'hub' | 'browser'

export function localMode(me: Pick<Me, 'context'>): LocalMode {
  if (me.context !== 'local') return 'browser'
  return isDesktopApp() ? 'desktop' : 'hub'
}

/** The current time, new every second while `active`. */
export function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active) return
    const t = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(t)
  }, [active])
  return now
}

/** Seconds recorded so far: from the start while it runs, else the length of all parts. */
export function elapsedSec(r: Pick<Recording, 'state' | 'started_at' | 'duration_sec'>, now: number): number {
  if (r.state !== 'running') return r.duration_sec
  const t = Date.parse(r.started_at)
  return Number.isNaN(t) ? r.duration_sec : Math.max(r.duration_sec, (now - t) / 1000)
}

export const STOP_REASON_LABEL: Record<StopReason, string> = {
  user: 'Stopped',
  max_duration: 'Time limit',
  max_size: 'Size limit',
  den_stopped: 'Den stopped',
  restart: 'Knoll stopped',
}

/** Running recordings of one den. Local recordings match by node ref when they carry one. */
export function runningFor(list: readonly Recording[] | undefined, nodeRef: string, denId: string): Recording[] {
  return (list ?? []).filter((r) => r.state === 'running' && r.den_id === denId && (!r.node_ref || r.node_ref === nodeRef))
}

/** Recordings of one den, any state. */
export function ofDen(list: readonly Recording[] | undefined, nodeRef: string, denId: string): Recording[] {
  return (list ?? []).filter((r) => r.den_id === denId && (!r.node_ref || r.node_ref === nodeRef))
}

function separator(path: string): string {
  return path.includes('\\') && !path.includes('/') ? '\\' : '/'
}

/** "dir/name" with the separator of `dir`. */
export function joinPath(dir: string, name: string): string {
  const sep = separator(dir)
  return dir.endsWith(sep) ? dir + name : dir + sep + name
}

/** A folder path that ends in its separator: the local hub then adds the default file name. */
export function asFolder(dir: string): string {
  return dir.endsWith('/') || dir.endsWith('\\') ? dir : dir + separator(dir)
}

/** The last element of a node or local path. */
export function fileName(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean)
  return parts[parts.length - 1] ?? path
}

/** "dev-2026-10-31-142530": the default file name of a den, without the extension. */
export function stampName(den: string, at: Date = new Date()): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${den}-${at.getFullYear()}-${p(at.getMonth() + 1)}-${p(at.getDate())}-${p(at.getHours())}${p(at.getMinutes())}${p(at.getSeconds())}`
}

/** The default name of a node file; the node fills it in. */
export const NAME_PLACEHOLDER = '{den}-{date}-{time}'
