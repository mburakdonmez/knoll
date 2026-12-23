import { createContext, useContext } from 'react'
import type { Progress, UpdateMethod, UpdateRun, UpdateStatus } from '../api/types'

/** The self-update status, polled once by the layout on a local hub. */
export interface UpdatesState {
  status?: UpdateStatus
  error?: unknown
  reload: () => void
  /** Replaces the status with the answer of a POST. */
  set: (s: UpdateStatus) => void
  /** Poll every second (the settings card shows a download or a restart). */
  setFast: (fast: boolean) => void
}

export const UpdatesContext = createContext<UpdatesState | null>(null)

/** Null outside a local hub. */
export function useUpdates(): UpdatesState | null {
  return useContext(UpdatesContext)
}

/** Methods that install an update by themselves: "Update now", and Auto mode, apply them. */
export const INSTALLING_METHODS: readonly UpdateMethod[] = ['self', 'homebrew', 'deb', 'system']

const METHOD_LABEL: Record<UpdateMethod, string> = {
  self: 'Self',
  homebrew: 'Homebrew',
  deb: 'Debian package',
  service: 'Service',
  system: 'System',
  image: 'Container',
  none: 'Manual',
}

/** Badge text of the install method: the server's method_label, else the name of the method. */
export function methodLabel(s: UpdateStatus): string {
  return s.method_label || METHOD_LABEL[s.method] || s.method
}

/** The update is downloaded, and its install waits for a job. */
export function updateWaits(s: UpdateStatus): boolean {
  return s.state === 'error' && !!s.waits_until && !!s.latest
}

/** The update can start: it is there, or it is downloaded. */
export function offersUpdate(s: UpdateStatus): boolean {
  return s.state === 'available' || s.state === 'ready' || updateWaits(s)
}

/** The header shows the badge: an update waits for the user. Auto mode installs it alone for the installing methods. */
export function showUpdateBadge(s: UpdateStatus | undefined): boolean {
  if (!s || !offersUpdate(s)) return false
  return !(s.mode === 'auto' && INSTALLING_METHODS.includes(s.method))
}

/** States in which the card polls every second. */
export function updateBusy(s: UpdateStatus | undefined): boolean {
  return s?.state === 'downloading' || s?.state === 'installing' || s?.state === 'checking'
}

/** "v0.2.1"; versions arrive with or without the "v". */
export function versionLabel(v: string): string {
  return v.startsWith('v') ? v : `v${v}`
}

/** A finished run shows its result (card and toast) this long after it ended. */
export const RUN_RESULT_MS = 24 * 60 * 60_000

/** The run ended less than a day ago. */
export function recentRun(run: UpdateRun | undefined, now = Date.now()): run is UpdateRun & { finished_at: string } {
  if (!run || run.state === 'running' || !run.finished_at) return false
  const t = Date.parse(run.finished_at)
  return !Number.isNaN(t) && now - t < RUN_RESULT_MS
}

/** The result line of a finished run: the server text, else one made from the state. */
export function runResult(run: UpdateRun): string {
  if (run.result) return run.result
  if (run.state === 'succeeded') return `Updated to ${versionLabel(run.to)}`
  if (run.state === 'rolled_back') return `Update failed, back on ${versionLabel(run.from)}`
  return 'Update failed'
}

/** The percent of the active step from progress.step ("Download v0.2.91 42%" → "42%"), or "". */
export function activeStepPercent(progress: Progress, label: string): string {
  const step = progress.step ?? ''
  if (!step.startsWith(label)) return ''
  return /^\s+(\d+%)$/.exec(step.slice(label.length))?.[1] ?? ''
}

/** Run ids whose result block the user closed. */
export const DISMISSED_RUNS_KEY = 'knoll.updates.dismissed'
/** Run ids that showed their toast. */
export const TOASTED_RUNS_KEY = 'knoll.updates.toasted'
const KEPT_IDS = 20

export function storedIds(key: string): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(key) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

/** Adds id to the list in localStorage and keeps the newest 20. */
export function storeId(key: string, id: string): string[] {
  const next = [...storedIds(key).filter((x) => x !== id), id].slice(-KEPT_IDS)
  localStorage.setItem(key, JSON.stringify(next))
  return next
}
