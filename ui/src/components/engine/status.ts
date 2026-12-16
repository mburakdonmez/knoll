import type { EngineStatus } from '../../api/types'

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
