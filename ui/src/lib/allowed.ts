// `allowed` arrays come from a relay. Without one (the local node on a local
// hub) nothing is checked, so every action is available.

import type { Role } from '../api/types'

export function can(allowed: readonly string[] | undefined, action: string): boolean {
  return allowed === undefined || allowed.includes(action)
}

/** Tooltip for a control that `allowed` disables. */
export function notAllowed(action: string, what: 'node' | 'den'): string {
  return `Not allowed: your role or the team rules do not give you "${action}" on this ${what}. Ask a team manager.`
}

/** Only view: the display shows the screen but sends no input. */
export function viewOnly(allowed: readonly string[] | undefined): boolean {
  return allowed !== undefined && allowed.includes('view') && !allowed.includes('use')
}

export function isManager(role: Role | undefined): boolean {
  return role === 'owner' || role === 'manager'
}
