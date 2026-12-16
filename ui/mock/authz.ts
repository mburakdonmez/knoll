import type { Role, Rule, TeamSettings } from '../src/api/types.ts'
import { DEN_ACTIONS, NODE_ACTIONS } from '../src/api/types.ts'

// A small copy of internal/authz for the mock relay. The real engine is Go.

export interface Caller {
  userId: string
  role: Role
  groups: string[]
}

export interface Target {
  kind: 'node' | 'den'
  nodeId: string
  denId?: string
  nodeTags: string[]
  denTags?: string[]
  creatorId?: string
}

export function subjectMatches(subject: string, c: Caller): boolean {
  if (subject === 'everyone') return true
  if (subject === `user:${c.userId}` || subject === `role:${c.role}`) return true
  return c.groups.some((g) => subject === `group:${g}`)
}

function resourceMatches(resource: string, t: Target): boolean {
  if (t.kind === 'node') {
    return resource === 'nodes:*' || resource === `node:${t.nodeId}` || t.nodeTags.some((tag) => resource === `node-tag:${tag}`)
  }
  return (
    resource === 'dens:*' ||
    resource === `den:${t.nodeId}/${t.denId}` ||
    (t.denTags ?? []).some((tag) => resource === `den-tag:${tag}`)
  )
}

function decideOne(settings: TeamSettings, rules: Rule[], c: Caller, t: Target, action: string): boolean {
  if (c.role === 'owner' || c.role === 'manager') return true
  const matching = rules.filter((r) => r.actions.includes(action) && subjectMatches(r.subject, c) && resourceMatches(r.resource, t))
  if (matching.some((r) => r.effect === 'deny')) return false
  if (matching.some((r) => r.effect === 'allow')) return true
  // internal/authz byDefault: the creator gets every den action except expose.public and expose.port (D2b).
  if (t.kind === 'den' && t.creatorId === c.userId && action !== 'expose.public' && action !== 'expose.port') return true
  // D3: whoever may view a den may connect to it.
  if (t.kind === 'den' && action === 'connect') return decideOne(settings, rules, c, t, 'view')
  if (c.role === 'viewer') return action === 'view'
  if (t.kind === 'node') return settings.member_node_actions.includes(action)
  return settings.member_den_actions.includes(action)
}

export function decide(settings: TeamSettings, rules: Rule[], c: Caller, t: Target, action: string): boolean {
  const valid: readonly string[] = t.kind === 'node' ? NODE_ACTIONS : DEN_ACTIONS
  if (!valid.includes(action)) return false
  if (t.kind === 'den' && !decideOne(settings, rules, c, { ...t, kind: 'node' }, 'view')) return false
  if (action === 'forward') return decideForward(settings, rules, c, t)
  return decideOne(settings, rules, c, t, action)
}

// internal/authz decideForward: a rule on forward wins, else the answer for use.
function decideForward(settings: TeamSettings, rules: Rule[], c: Caller, t: Target): boolean {
  if (c.role === 'owner' || c.role === 'manager') return true
  const matching = rules.filter((r) => r.actions.includes('forward') && subjectMatches(r.subject, c) && resourceMatches(r.resource, t))
  if (matching.some((r) => r.effect === 'deny')) return false
  if (matching.some((r) => r.effect === 'allow')) return true
  return decideOne(settings, rules, c, t, 'use')
}

export function allowed(settings: TeamSettings, rules: Rule[], c: Caller, t: Target): string[] {
  const all: readonly string[] = t.kind === 'node' ? NODE_ACTIONS : DEN_ACTIONS
  return all.filter((a) => decide(settings, rules, c, t, a)).sort()
}
