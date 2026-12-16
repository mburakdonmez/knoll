import type { LatestReleases, NodeSummary, UpdateStatus } from '../api/types'
import { versionCore } from './features'

/** current: the node, or the hub for it, knows the newest version, and the node runs it. unknown: neither the node nor the hub knows. */
export type FleetUpdateKind = 'current' | 'available' | 'unknown'

export interface FleetUpdateState {
  kind: FleetUpdateKind
  /** The newer version, from the node's check or from the hub. */
  next?: string
  /** One short line on why the node cannot check. */
  hint?: string
}

/** Pre-release identifiers of "0.3.0-beta.1" (["beta", "1"]), [] for a release. Build data after "+" does not count. */
function preParts(v: string): string[] {
  const m = /^v?\d+\.\d+\.\d+-([0-9A-Za-z.-]+)/.exec(v.trim())
  return m ? m[1].split('.') : []
}

/** -1, 0 or 1 like semver: the x.y.z core, then a release is newer than its pre-releases. */
export function compareRelease(a: string, b: string): number {
  const x = versionCore(a)
  const y = versionCore(b)
  if (!x || !y) return 0
  for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] < y[i] ? -1 : 1
  const p = preParts(a)
  const q = preParts(b)
  if (p.length === 0 || q.length === 0) return p.length === q.length ? 0 : p.length === 0 ? 1 : -1
  for (let i = 0; i < Math.min(p.length, q.length); i++) {
    if (p[i] === q[i]) continue
    const pn = /^\d+$/.test(p[i])
    const qn = /^\d+$/.test(q[i])
    if (pn && qn) return Number(p[i]) < Number(q[i]) ? -1 : 1
    if (pn !== qn) return pn ? -1 : 1
    return p[i] < q[i] ? -1 : 1
  }
  return p.length === q.length ? 0 : p.length < q.length ? -1 : 1
}

/** Why the node has no newest version of its own; undefined when its check worked. */
export function checkHint(u: UpdateStatus): string | undefined {
  if (u.state === 'unsupported') return 'This build of Knoll does not update.'
  if (u.latest) return undefined
  if (u.auth_required) return 'This node cannot check for updates: it needs a GitHub token.'
  if (u.error) return 'This node cannot check for updates.'
  if (u.mode === 'off') return 'Update checks are off on this node.'
  return 'This node has not checked for updates yet.'
}

/** The hint of a node that runs the newest version that the hub reads for it: the node cannot check by itself. */
function hubCheckedHint(u: UpdateStatus): string {
  if (u.auth_required) return 'Checked by this machine; the node cannot check by itself (no GitHub token).'
  return `Checked by this machine. ${checkHint(u) ?? ''}`.trim()
}

/**
 * The newer version for a node or relay host: the newer of its own check and the newest release that the hub reads for
 * its channel, or null. The node checks every few hours, so the hub often knows a new release first.
 */
export function nextVersion(version: string | undefined, u: UpdateStatus | undefined, releases: LatestReleases | null | undefined): string | null {
  if (!u || !version || !versionCore(version) || u.state === 'unsupported') return null
  const hub = u.channel === 'beta' ? releases?.beta : releases?.stable
  return [u.latest, hub].filter((v): v is string => !!v && compareRelease(v, version) > 0).sort(compareRelease).pop() ?? null
}

/**
 * The update state of a node. The newest version that the hub reads for the node's channel stands in for a check
 * that failed or never ran: it shows an update that the node cannot see, or that the node runs the newest version.
 * Without the node's check and the hub's version the node is unknown, never current.
 */
export function nodeUpdateState(node: NodeSummary, releases: LatestReleases | null | undefined): FleetUpdateState {
  const u = node.update
  const version = node.version
  if (!u) return { kind: 'unknown', hint: 'This node does not report its updates.' }
  const hint = checkHint(u)
  if (!version || !versionCore(version) || u.state === 'unsupported') return { kind: 'unknown', hint }
  const next = nextVersion(version, u, releases)
  if (next) return { kind: 'available', next, hint }
  if (u.latest) return { kind: 'current' }
  const hub = u.channel === 'beta' ? releases?.beta : releases?.stable
  if (hub && versionCore(hub)) return { kind: 'current', hint: hubCheckedHint(u) }
  return { kind: 'unknown', hint }
}

/** The summary line of "Relay and nodes". */
export function fleetSummary(states: FleetUpdateState[]): string {
  if (states.length === 0) return 'No other node is online.'
  const n = (k: FleetUpdateKind) => states.filter((s) => s.kind === k).length
  const current = n('current')
  if (current === states.length) return 'All online nodes run the newest Knoll of their channel.'
  const available = n('available')
  const unknown = n('unknown')
  return [
    current > 0 && `${current} up to date`,
    available > 0 && `${available} ${available === 1 ? 'update' : 'updates'} available`,
    unknown > 0 && `${unknown} unknown`,
  ]
    .filter(Boolean)
    .join(' · ')
}
