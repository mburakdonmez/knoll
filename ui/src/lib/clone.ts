import type { ApiClient } from '../api/client'
import type { Den, ClonePlan, CloneProblem, CloneRequest, CloneSource, NodeSummary } from '../api/types'
import { can } from './allowed'
import { FEATURE_SINCE, hasFeature, RELAY_FEATURE_SINCE } from './features'
import { versionLabel } from './updates'

/** The fixed note of every clone: what it does not get. */
export const CLONE_NOTE = 'The clone gets no forwards, entrances, routes or secrets. Port settings are copied.'

/** Shown with "Copy while it runs". */
export const LIVE_WARNING =
  'Files in /home/knoll can change during the copy. A browser profile or a database file can be damaged. Stop programs that write files first.'

export interface PlannedClone {
  /** Absent when the plan stopped before the source node answered. */
  source?: CloneSource
  /** The request of the clone call: node is absent for the source node, else the relay id of the target. */
  request: CloneRequest
  plan: ClonePlan
}

const refOf = (n: NodeSummary) => n.ref || n.id

export const sameNode = (src: NodeSummary, dst: NodeSummary) => src.id === dst.id

/** The nodes a clone of a den on src may go to: src first, then the online nodes of its team with "create". */
export function cloneTargets(src: NodeSummary, nodes: NodeSummary[], linkScoped: boolean): NodeSummary[] {
  if (!linkScoped || !src.team_id) return [src]
  const others = nodes
    .filter((n) => !sameNode(n, src) && n.profile === src.profile && n.team_id === src.team_id)
    .filter((n) => (n.online || n.local) && can(n.allowed, 'create'))
    .sort((a, b) => a.name.localeCompare(b.name))
  return [src, ...others]
}

/** A den made through a team can go to other nodes of the team; one made on this machine cannot. */
export const linkScoped = (src: NodeSummary) => src.via !== 'local' && !!src.team_id

function needsUpgrade(message: string): CloneProblem {
  return { code: 'needs_upgrade', message }
}

/**
 * The plan of a clone of b from node src to node dst: the source facts of src, then the check of dst.
 * It adds the blockers that only the client sees (an old node or relay, another team, a local den) and
 * then does not ask dst. relayClone: whether the relay of the team grants clones; undefined while unknown.
 */
export async function planClone(
  client: ApiClient,
  src: NodeSummary,
  b: Den,
  dst: NodeSummary,
  req: CloneRequest,
  relayClone: boolean | undefined,
  signal?: AbortSignal,
): Promise<PlannedClone> {
  const same = sameNode(src, dst)
  const request: CloneRequest = { ...req, node: same ? undefined : dst.id }
  const blockers: CloneProblem[] = []
  const since = versionLabel(FEATURE_SINCE.clone)
  if (!hasFeature(src, 'clone')) blockers.push(needsUpgrade(`${src.name} runs Knoll ${versionLabel(src.version ?? '?')}. A clone needs ${since}.`))
  if (!same) {
    if (!hasFeature(dst, 'clone')) blockers.push(needsUpgrade(`${dst.name} runs Knoll ${versionLabel(dst.version ?? '?')}. A clone needs ${since}.`))
    if (src.profile !== dst.profile || src.team_id !== dst.team_id)
      blockers.push({ code: 'other_team', message: `${dst.name} is not in the team of ${b.name}. A clone stays in the team of its den.` })
    else if (relayClone === false)
      blockers.push(needsUpgrade(`A clone to another node needs Knoll ${versionLabel(RELAY_FEATURE_SINCE.clone)} on the relay. The relay operator must update it.`))
  }
  const plan: ClonePlan = {
    engine: req.engine ?? '',
    isolation: req.isolation ?? '',
    name: req.name || `${b.name}-copy`,
    transfer_bytes: 0,
    downtime_sec: 0,
    steps: [],
    blockers,
    warnings: [],
  }
  if (blockers.length) return { request, plan }
  const source = await client.cloneSource(refOf(src), b.id, signal)
  if (!same && !source.link_scoped) {
    blockers.push({
      code: 'needs_relay',
      message: `${b.name} is local to ${src.name}. Clone it on this node, or create it through a team.`,
    })
    return { source, request, plan }
  }
  const checked = await client.checkClone(refOf(dst), { source, request }, signal)
  return { source, request, plan: { ...checked, steps: checked.steps ?? [], blockers: checked.blockers ?? [], warnings: checked.warnings ?? [] } }
}

/** The words of a step of a clone job or plan. */
export function cloneStepLabel(step: string, source: string, plan: Pick<ClonePlan, 'engine'>, target: string): string {
  switch (step) {
    case 'stop':
      return `Stop ${source}`
    case 'commit':
      return 'Save the files outside /home/knoll'
    case 'home':
      return 'Copy /home/knoll'
    case 'start-source':
      return `Start ${source} again`
    case 'image':
      return `Load the files on ${plan.engine}`
    case 'create':
      return 'Create and start the clone'
    case 'prepare':
      return `Prepare the clone on ${target}`
    case 'send-image':
      return `Send the files outside /home/knoll to ${target}`
    case 'send-home':
      return `Send /home/knoll to ${target}`
    case 'finish':
      return `Finish the clone on ${target}`
    case 'cleanup':
      return 'Clean up'
  }
  return step
}
