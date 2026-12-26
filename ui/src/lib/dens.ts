import type { Den, DenEntry, DenListError, DenState, DenKind, NodeSummary } from '../api/types'
import { profileHost, relayHost } from './format'

export const LOCAL_LABEL = 'This machine'

export type GroupBy = 'none' | 'node' | 'team'
export const GROUP_BY: readonly GroupBy[] = ['none', 'node', 'team']

/** Filters of the Dens page, kept in the query string. Empty values do not filter. */
export interface DenFilters {
  q: string
  node: string
  team: string
  state: '' | DenState
  kind: '' | DenKind
  tag: string
  group: GroupBy
}

const KEYS = ['q', 'node', 'team', 'state', 'kind', 'tag', 'group'] as const

export function parseFilters(search: string): DenFilters {
  const p = new URLSearchParams(search)
  const group = p.get('group')
  return {
    q: p.get('q') ?? '',
    node: p.get('node') ?? '',
    team: p.get('team') ?? '',
    state: (p.get('state') ?? '') as DenFilters['state'],
    kind: (p.get('kind') ?? '') as DenFilters['kind'],
    tag: p.get('tag') ?? '',
    group: GROUP_BY.includes(group as GroupBy) ? (group as GroupBy) : 'none',
  }
}

/** The query string of filters, without "?"; defaults are left out. */
export function filtersQuery(f: DenFilters): string {
  const p = new URLSearchParams()
  for (const k of KEYS) {
    const v = f[k]
    if (v && !(k === 'group' && v === 'none')) p.set(k, v)
  }
  return p.toString()
}

/** The Dens page filtered to one node, for links from the node page. */
export const nodeDensHref = (ref: string) => `/dens?node=${encodeURIComponent(ref)}`

/** The den page; `tab` selects one of its tabs, else the first tab shows. */
export const denHref = (nodeRef: string, id: string, tab?: string) =>
  `/dens/${encodeURIComponent(nodeRef)}/${encodeURIComponent(id)}${tab ? `/${tab}` : ''}`

/** Start helps this den. Not a temporary den in error: a node of v0.3.1 deletes it on Start. */
export const startable = (b: Den) => !b.engine_other && (b.state === 'stopped' || (b.state === 'error' && !b.delete_on_stop))

/**
 * Why the user cannot turn off Delete when stopped now, or undefined. The node needs the container of the den. The den can
 * be in the state error: a node of v0.3.2 or older then refuses the change, and its error shows.
 */
export const keepBlocked = (b: Den): string | undefined =>
  b.state === 'creating'
    ? 'Wait until the den runs'
    : b.engine_other
      ? 'The container of this den is in another engine'
      : b.state === 'stopped' && b.error
        ? 'The runtime of this den must answer first'
        : undefined

/** The state text of a den: its container can be in another engine than the one in use. */
export const denStateLabel = (b: Den) => (b.engine_other ? 'In another engine' : stateLabel(b.state))

/** Where a node or den belongs: this machine, or a team seen through a profile. */
export interface Place {
  key: string
  label: string
  /** The profile and relay host, for a team. */
  detail?: string
  /** The relay host alone, for a team: the short form for group headers. */
  host?: string
}

type Placed = Pick<DenEntry, 'via' | 'profile' | 'team_id' | 'team_name' | 'relay_url'>

export function placeOf(e: Placed): Place {
  if (e.via === 'local' || (!e.team_id && !e.profile)) return { key: 'local', label: LOCAL_LABEL }
  const host = e.relay_url ? relayHost(e.relay_url) : ''
  return {
    key: `${e.profile ?? ''}\u0000${e.team_id ?? ''}`,
    label: e.team_name || e.team_id || 'Team',
    detail: [e.profile, host && !e.profile?.endsWith(host) ? host : ''].filter(Boolean).join(' · ') || undefined,
    host: host || profileHost(e.profile) || undefined,
  }
}

export function nodePlace(n: NodeSummary): Place {
  return placeOf({ via: n.via, profile: n.profile, team_id: n.team_id, team_name: n.team_name })
}

export function matches(e: DenEntry, f: DenFilters): boolean {
  const b = e.den
  if (f.node && e.node_ref !== f.node) return false
  if (f.team && placeOf(e).key !== f.team) return false
  if (f.state && b.state !== f.state) return false
  if (f.kind && b.kind !== f.kind) return false
  if (f.tag && !(b.tags ?? []).includes(f.tag)) return false
  const q = f.q.trim().toLowerCase()
  if (!q) return true
  const place = placeOf(e)
  return [b.name, b.id, e.node_name, place.label, place.detail ?? '', b.state, b.kind, ...(b.tags ?? [])].some((s) =>
    s.toLowerCase().includes(q),
  )
}

export interface DenGroup {
  key: string
  title: string
  /** Short text after the title: the relay host of a team, or the team of a node. */
  detail?: string
  /** Tooltip of the header: the full profile and relay host of a team. */
  hint?: string
  dens: DenEntry[]
  errors: DenListError[]
}

/**
 * Sorts the dens by name and groups them. Errors go to the group of their
 * node; `nodeOf` gives the place of a node that has no den.
 */
export function groupDens(
  entries: DenEntry[],
  errors: DenListError[],
  by: GroupBy,
  nodeOf: (ref: string) => NodeSummary | undefined,
): DenGroup[] {
  const sorted = [...entries].sort((a, b) => a.den.name.localeCompare(b.den.name) || a.node_name.localeCompare(b.node_name))
  if (by === 'none') return [{ key: 'all', title: '', dens: sorted, errors }]
  const groups = new Map<string, DenGroup>()
  const group = (key: string, title: string, detail?: string, hint?: string) => {
    let g = groups.get(key)
    if (!g) {
      g = { key, title, detail, hint, dens: [], errors: [] }
      groups.set(key, g)
    }
    return g
  }
  for (const e of sorted) {
    const place = placeOf(e)
    if (by === 'node') group(e.node_ref, e.node_name, place.label, place.detail).dens.push(e)
    else group(place.key, place.label, place.host, place.detail).dens.push(e)
  }
  for (const x of errors) {
    const n = nodeOf(x.node_ref)
    const place: Place = n ? nodePlace(n) : { key: 'unknown', label: 'Other' }
    if (by === 'node') group(x.node_ref, x.node_name, place.label, place.detail).errors.push(x)
    else group(place.key, place.label, place.host, place.detail).errors.push(x)
  }
  const rank = (g: DenGroup) => (g.key === 'local' || g.detail === LOCAL_LABEL ? 0 : 1)
  return [...groups.values()].sort(
    (a, b) => rank(a) - rank(b) || `${a.title}${a.detail ?? ''}`.localeCompare(`${b.title}${b.detail ?? ''}`),
  )
}

/** The den tables show at most NAME_MAX characters of a name, then "…". */
export const NAME_MAX = 18

/** Up to max + 1 code points: the full name. Longer: the first `max` code points and "…" (never "…" for one character). */
export function capName(name: string, max = NAME_MAX): string {
  const chars = Array.from(name)
  return chars.length > max + 1 ? `${chars.slice(0, max).join('')}…` : name
}

const STATE_LABELS: Record<DenState, string> = {
  creating: 'Creating',
  running: 'Running',
  stopped: 'Stopped',
  error: 'Error',
}

/** The name of a state: "Running", "Stopped" and so on. */
export function stateLabel(state: DenState): string {
  return STATE_LABELS[state] ?? state
}
