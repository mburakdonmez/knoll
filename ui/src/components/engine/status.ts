import type { Engine, EngineStatus } from '../../api/types'
import { dateTime } from '../../lib/format'

export const STATUS_LABEL: Record<EngineStatus, string> = {
  unsupported: 'Not supported',
  not_found: 'Not found',
  not_installed: 'Not installed',
  installing: 'Installing',
  stopped: 'Stopped',
  starting: 'Starting',
  running: 'Running',
  stopping: 'Stopping',
  error: 'Error',
}

export const STATUS_CLASS: Record<EngineStatus, string> = {
  unsupported: 'state-stopped',
  not_found: 'state-error',
  not_installed: 'state-stopped',
  installing: 'state-creating',
  stopped: 'state-stopped',
  starting: 'state-creating',
  running: 'state-running',
  stopping: 'state-creating',
  error: 'state-error',
}

/** The short status line of a card with a problem. */
export const PROBLEM_TEXT: Partial<Record<EngineStatus, string>> = {
  not_found: 'Not running',
  error: 'The last action failed',
  unsupported: 'Not available on this machine',
}

export const BUSY: readonly EngineStatus[] = ['installing', 'starting', 'stopping']

export const statusLabel = (e: Engine) => (e.no_answer_since ? 'No answer' : (STATUS_LABEL[e.status] ?? e.status))

/** The problem line of an engine, with the detail behind a toggle, or null. */
export function engineProblem(e: Engine): { text: string; detail?: string } | null {
  if (e.no_answer_since) return { text: `${e.detail ?? 'The runtime does not answer.'} No answer since ${dateTime(e.no_answer_since)}.` }
  // Docker runs, but Knoll cannot use another endpoint, for example a bad DOCKER_HOST.
  if (e.id === 'docker' && e.status === 'running' && e.detail) return { text: 'Knoll cannot use one endpoint', detail: e.detail }
  const text = PROBLEM_TEXT[e.status]
  if (!text) return null
  // An unsupported runtime says why in a sentence for people, for example "Built-in runtime: off (set by the node)".
  return e.status === 'unsupported' && e.detail ? { text: e.detail } : { text, detail: e.detail }
}
