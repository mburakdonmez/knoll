import type { NodeSummary, TeamPlan } from '../api/types'
import { nodePlace } from './dens'
import { profileHost } from './format'

export const nodeHref = (n: Pick<NodeSummary, 'ref' | 'id'>) => `/nodes/${encodeURIComponent(n.ref || n.id)}`

export interface NodeGroup {
  key: string
  title: string
  /** Short text after the title: the relay host of the team. */
  subtitle?: string
  /** Tooltip of the header: the full profile name. */
  hint?: string
  nodes: NodeSummary[]
}

/** Local hub: this machine first, then one group per profile and team. */
export function groupNodes(list: NodeSummary[]): NodeGroup[] {
  const groups = new Map<string, NodeGroup>()
  for (const n of list) {
    const key = n.profile ? `${n.profile}\u0000${n.team_id ?? ''}` : 'local'
    let g = groups.get(key)
    if (!g) {
      g = n.profile
        ? { key, title: n.team_name || n.team_id || 'Team', subtitle: profileHost(n.profile), hint: n.profile, nodes: [] }
        : { key, title: 'This machine', nodes: [] }
      groups.set(key, g)
    }
    g.nodes.push(n)
  }
  return [...groups.values()].sort((a, b) =>
    a.key === 'local' ? -1 : b.key === 'local' ? 1 : `${a.title}${a.hint}`.localeCompare(`${b.title}${b.hint}`),
  )
}

export type NodeGroupBy = 'none' | 'team'
export const NODE_GROUP_BY: readonly NodeGroupBy[] = ['none', 'team']

/** Filters of the Nodes page, kept in the query string. Empty values do not filter; the default group is Team. */
export interface NodeFilters {
  q: string
  team: string
  state: '' | 'online' | 'offline'
  tag: string
  group: NodeGroupBy
}

const FILTER_KEYS = ['q', 'team', 'state', 'tag', 'group'] as const

export function parseNodeFilters(search: string): NodeFilters {
  const p = new URLSearchParams(search)
  const state = p.get('state')
  return {
    q: p.get('q') ?? '',
    team: p.get('team') ?? '',
    state: state === 'online' || state === 'offline' ? state : '',
    tag: p.get('tag') ?? '',
    group: p.get('group') === 'none' ? 'none' : 'team',
  }
}

/** The query string of node filters, without "?"; defaults are left out. */
export function nodeFiltersQuery(f: NodeFilters): string {
  const p = new URLSearchParams()
  for (const k of FILTER_KEYS) {
    const v = f[k]
    if (v && !(k === 'group' && v === 'team')) p.set(k, v)
  }
  return p.toString()
}

export function matchesNode(n: NodeSummary, f: NodeFilters): boolean {
  const place = nodePlace(n)
  if (f.team && place.key !== f.team) return false
  if (f.state && n.online !== (f.state === 'online')) return false
  if (f.tag && !(n.tags ?? []).includes(f.tag)) return false
  const q = f.q.trim().toLowerCase()
  if (!q) return true
  return [n.name, n.id, n.os, n.arch, place.label, place.detail ?? '', ...(n.tags ?? [])].some((s) => s.toLowerCase().includes(q))
}

export function planName(plan: TeamPlan): string {
  if (plan.name === 'paid') return `Paid plan · ${plan.paid_seats} ${plan.paid_seats === 1 ? 'seat' : 'seats'}`
  return 'Free plan'
}

