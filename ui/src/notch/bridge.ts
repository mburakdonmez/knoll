// Bridge between the native app and the notch page.
// Native → page: window.knollNotch.set(state). Page → native: post(msg).

export interface NotchItem {
  id: string
  name: string
  node_ref: string
  node_name: string
  kind: 'desktop' | 'shell'
  state: string
  last_active_at?: string
  /** A desktop den and previews are on. */
  preview: boolean
  /** A recording written on the node runs (Den.recording). */
  recording?: boolean
  /** A stop deletes the den (Den.delete_on_stop). */
  delete_on_stop?: boolean
}

/** Active jobs on all nodes. */
export interface NotchJobs {
  running: number
  queued: number
}

export interface NotchState {
  expanded: boolean
  running: number
  items: NotchItem[]
  /** Running dens not in items. */
  more: number
  jobs: NotchJobs
  previews: boolean
  width: number
  height: number
}

export type NotchMessage =
  | { type: 'ready' }
  | { type: 'open'; path: string }
  | { type: 'focus'; on: boolean }
  | { type: 'refresh' }

declare global {
  interface Window {
    knollNotch?: { set(state: NotchState): void }
    webkit?: { messageHandlers?: { knollNotch?: { postMessage(msg: NotchMessage): void } } }
  }
}

let current: NotchState | null = null
const listeners = new Set<() => void>()

// Keeps the last state, so a call before React mounts is not lost.
export function setNotchState(state: NotchState): void {
  current = state
  for (const fn of listeners) fn()
}

export function getNotchState(): NotchState | null {
  return current
}

export function subscribeNotchState(fn: () => void): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

export function installBridge(w: Window = window): void {
  w.knollNotch = { set: setNotchState }
}

/** Sends a message to the native app; a no-op outside it. */
export function post(msg: NotchMessage): void {
  window.webkit?.messageHandlers?.knollNotch?.postMessage(msg)
}

/** For tests: forget the state. */
export function resetNotchState(): void {
  current = null
}
