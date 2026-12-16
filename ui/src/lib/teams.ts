import { ROLES, type Role } from '../api/types'

const ROLE_HELP: Record<Role, string> = {
  owner: 'Everything, also billing, owner changes and deleting the team.',
  manager: 'Everything except billing, owner changes and deleting the team. Not limited by rules.',
  member: 'The team defaults and the rules. Full control of the dens they create.',
  viewer: 'Sees nodes and dens, unless a rule allows more.',
}

/** With plans off there is no billing to name. */
const ROLE_HELP_NO_PLANS: Record<Role, string> = {
  ...ROLE_HELP,
  owner: 'Everything, also owner changes and deleting the team.',
  manager: 'Everything except owner changes and deleting the team. Not limited by rules.',
}

/** What a role may do. `plans`: the relay has plans on. */
export function roleHelp(role: Role, plans: boolean): string {
  return (plans ? ROLE_HELP : ROLE_HELP_NO_PLANS)[role]
}

/** Roles the caller may give: only an owner makes owners. */
export function assignableRoles(callerRole: Role): Role[] {
  if (callerRole === 'owner') return [...ROLES]
  if (callerRole === 'manager') return ['manager', 'member', 'viewer']
  return []
}

/** The slug that the relay makes from a name (internal/relay/store.go slugify); '' for no letters or digits. */
export function slugify(name: string): string {
  let out = ''
  let dash = false
  for (const ch of name.toLowerCase()) {
    if ((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
      out += ch
      dash = false
    } else if (out.length > 0 && !dash) {
      out += '-'
      dash = true
    }
    if (out.length >= 32) break
  }
  return out.replace(/^-+|-+$/g, '')
}
