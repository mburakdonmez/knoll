import { isApiError } from '../api/client'
import type { TeamPlan } from '../api/types'
import { limit } from './format'
import { plansOn } from './seats'

export interface Explained {
  title: string
  detail: string
}

/** Server messages are lowercase fragments ("den x not found"): show them as sentences. */
function sentence(msg: string): string {
  const s = msg.trim()
  if (!s) return ''
  const capped = s[0].toUpperCase() + s.slice(1)
  return /[.!?]$/.test(capped) ? capped : `${capped}.`
}

export function explainError(err: unknown, plan?: TeamPlan): Explained {
  if (!isApiError(err)) {
    return { title: 'Something went wrong', detail: sentence(err instanceof Error ? err.message : String(err)) }
  }
  const msg = sentence(err.message)
  // Entrance errors (R7): say what to do.
  switch (err.detail) {
    case 'missing_permission':
      return { title: 'Permission needed', detail: `${msg} Ask a team manager for the permission ${err.permission ?? 'that this needs'}.` }
    case 'mode_off':
      return { title: 'Turned off on the relay', detail: msg }
    case 'range_full':
      return { title: 'No free relay port', detail: `${msg} Ask the operator for a larger range.` }
    case 'limit':
      return { title: 'Team limit reached', detail: msg }
  }
  switch (err.code) {
    case 'quota_exceeded': {
      // A known team with plans off has no plan to name.
      if (plan && !plansOn({ plan })) return { title: 'Limit reached', detail: msg }
      const limits = plan
        ? ` The ${plan.name} plan of this team allows ${limit(plan.max_members)} members, ${limit(plan.max_nodes)} nodes and ${limit(plan.max_dens)} dens.`
        : ''
      return {
        title: 'Plan limit reached',
        detail: `${msg}${limits} Make room, or ask the team owner to add seats under Team → Plan.`,
      }
    }
    case 'unavailable':
      return { title: 'Not reachable', detail: msg }
    case 'unauthorized':
      return { title: 'Not signed in', detail: msg || 'Your session ended. Sign in again.' }
    case 'forbidden':
      return { title: 'Not allowed', detail: msg }
    case 'email_unverified':
      return { title: 'Confirm your email', detail: msg || 'Open the link in the email from this relay.' }
    case 'not_found':
      return { title: 'Not found', detail: msg }
    case 'conflict':
      return { title: 'Not possible now', detail: msg }
    case 'bad_request':
      return { title: 'Check the input', detail: msg }
    default:
      return { title: 'Server error', detail: msg }
  }
}
