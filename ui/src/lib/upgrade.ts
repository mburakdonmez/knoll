import type { RelayApi } from '../api/relay'
import type { Job, NodeSummary, Progress, UpdateRun, UpdateStatus } from '../api/types'
import { can } from './allowed'
import { hasFeature } from './features'
import { isActive, useJobs } from './jobs'
import { versionLabel } from './updates'

/** The node runs the desktop app that Homebrew installed (a cask): its update command names --cask. */
export function isCask(update: UpdateStatus | undefined): boolean {
  return update?.method === 'homebrew' && !!update.command?.includes('--cask')
}

/**
 * Why the node can never upgrade from here, known before a click: offline, no permission (with the role that
 * has it), a Knoll too old for it, or a container. Null when the node can try: every other reason comes
 * from the node after the click, with its in-app remedy. A node that also runs the relay upgrades as the
 * relay (useNodeUpgrade), and this machine with Update now: neither is a reason here.
 */
export function upgradeBlocked(node: NodeSummary): string | null {
  if (!node.online) return 'The node is offline.'
  const v = versionLabel(node.version ?? '?')
  if (!hasFeature(node, 'upgrade')) return `Knoll ${v} on ${node.name} cannot upgrade from here. Upgrade it once on that machine.`
  if (!can(node.allowed, 'upgrade')) {
    return node.update?.relay_host
      ? `${node.name} also runs the relay: upgrading it restarts the relay, so it needs the relay operator role.`
      : `Not allowed: upgrading ${node.name} needs the "upgrade" action. Team owners and managers have it, and a team rule can give it to others. Ask a team manager.`
  }
  if (isCask(node.update) && !hasFeature(node, 'upgrade_cask')) return `Knoll ${v} on this Mac cannot upgrade from here. Upgrade it once in its own app.`
  if (node.update?.method === 'image') return `${node.name} runs in a container. It upgrades with a new image on its machine.`
  return null
}

/** How the progress view follows an upgrade that runs. */
export type UpgradeFollow =
  /** A node: its app_update job (GET /api/v1/nodes/{ref}/jobs). */
  | { kind: 'job'; ref: string; jobId: string }
  /** The relay host: the run in its update status (GET /api/v1/admin/update). jobId: the run of this upgrade. */
  | { kind: 'relay'; api: RelayApi; jobId?: string }
  /** This app: its update status (GET /api/v1/updates). */
  | { kind: 'local' }

/** A started upgrade: how to follow it, and the version that the target installs (it checks for the newest release first). */
export type UpgradeStarted = UpgradeFollow & { to?: string }

/**
 * One thing that upgrades: a node, the relay host, or this app. Every place with an Upgrade button builds
 * one (useNodeUpgrade, useRelayUpgrade, useLocalUpgrade) and gives it to UpgradeButton; UpgradeDialog
 * runs the rest: the confirm, the remedies of a refusal, then the progress.
 */
export interface UpgradeTarget {
  kind: 'node' | 'relay' | 'local'
  name: string
  from?: string
  to?: string
  /** The lines of the confirm: what quits, restarts or loses the connection. */
  notes: string[]
  confirmLabel: string
  danger?: boolean
  /** The node whose jobs the restart cancels: the confirm names them. Undefined when the upgrade restarts nothing. */
  jobsRef?: string
  /** The jobs that the restart cancels are not known yet: the confirm says so. */
  jobsLoading?: boolean
  /** The upgrade waited for jobs, until this time at most (UpdateStatus.waits_until). */
  waitsUntil?: string
  /** Why it cannot upgrade from here at all (an old Knoll): the button stays, disabled, with this tooltip. */
  blocked?: string | null
  /** The upgrade that runs now: the button shows its progress. */
  running?: UpgradeFollow
  /** Starts the upgrade. A refusal throws 409 manual_update (upgradeRefusal). */
  start: () => Promise<UpgradeStarted>
  /** Sets up root access on the target (feature root_helper). */
  setupRoot?: () => Promise<unknown>
  onStarted?: () => void
}

/** The progress of an upgrade that runs, without a confirm: the Jobs panel and the node page open it. */
export interface UpgradeView {
  name: string
  from?: string
  to?: string
  follow: UpgradeFollow
}

/** What the upgrade dialog shows: the confirm of the target of a button (its id), or the progress of a run. */
export type UpgradeOpen = { target: UpgradeTarget; button: string } | { view: UpgradeView }

const OPEN_EVENT = 'knoll:upgrade'
const TARGET_EVENT = 'knoll:upgrade-target'

/** Opens the upgrade dialog with the confirm of target, for the button with this id. */
export function openUpgrade(target: UpgradeTarget, button: string) {
  window.dispatchEvent(new CustomEvent<UpgradeOpen>(OPEN_EVENT, { detail: { target, button } }))
}

/** Gives the open confirm of the button its new target, for example when the node list loads after the click. */
export function updateUpgrade(target: UpgradeTarget, button: string) {
  window.dispatchEvent(new CustomEvent<UpgradeOpen>(TARGET_EVENT, { detail: { target, button } }))
}

/** Opens the upgrade dialog on the progress of a run: the Jobs panel, the node page. */
export function openUpgradeView(view: UpgradeView) {
  window.dispatchEvent(new CustomEvent<UpgradeOpen>(OPEN_EVENT, { detail: { view } }))
}

/** The app_update job that runs on the node now, if any. */
export function useUpgradeJob(ref: string) {
  const jobs = useJobs()
  return (jobs?.forNode(ref) ?? []).find((j) => j.kind === 'app_update' && isActive(j))
}

/** Listens for openUpgrade and openUpgradeView (open), and for updateUpgrade (update). */
export function onUpgrade(open: (o: UpgradeOpen) => void, update: (o: UpgradeOpen) => void): () => void {
  const onOpen = (e: Event) => open((e as CustomEvent<UpgradeOpen>).detail)
  const onUpdate = (e: Event) => update((e as CustomEvent<UpgradeOpen>).detail)
  window.addEventListener(OPEN_EVENT, onOpen)
  window.addEventListener(TARGET_EVENT, onUpdate)
  return () => {
    window.removeEventListener(OPEN_EVENT, onOpen)
    window.removeEventListener(TARGET_EVENT, onUpdate)
  }
}

/** The phase of a remote upgrade that the view shows. */
export type UpgradePhase =
  | { kind: 'waiting' } // the node does not show the job yet
  | { kind: 'running'; progress?: Progress }
  | { kind: 'restarting'; progress?: Progress } // the node does not answer: it restarts into the new version
  | { kind: 'done'; text: string; progress?: Progress }
  | { kind: 'rolled_back'; text: string; progress?: Progress }
  | { kind: 'failed'; text: string; progress?: Progress }

/**
 * The phase from the last job list of the node. unreachable: the last poll failed. last: the progress
 * that the view saw before (a job that is gone while the node restarts is not "waiting").
 */
export function upgradePhase(job: Job | undefined, unreachable: boolean, last?: Progress): UpgradePhase {
  if (!job || unreachable) return last ? { kind: 'restarting', progress: last } : { kind: 'waiting' }
  const progress = job.progress ?? last
  switch (job.state) {
    case 'queued':
    case 'running':
      return { kind: 'running', progress }
    case 'done':
      return { kind: 'done', text: doneText(job, progress), progress }
    case 'canceled':
      return { kind: 'failed', text: 'The upgrade was canceled.', progress }
  }
  const error = job.error ?? ''
  // "Update failed, back on v0.2.8: <reason>" is a rollback: the old version runs again.
  const back = /^Update failed, back on v[^:]*: ([\s\S]*)$/.exec(error)
  if (back || progress?.steps?.some((s) => s.id === 'restore' && s.state === 'done')) {
    return { kind: 'rolled_back', text: `Rolled back: ${back ? back[1] : error}`, progress }
  }
  return { kind: 'failed', text: error.replace(/^Update failed, still on v[^:]*: /, 'Update failed: ') || 'The upgrade failed.', progress }
}

function doneText(job: Job, progress?: Progress): string {
  const step = progress?.step ?? ''
  if (/^(Updated|Installed) /.test(step)) return step
  return `Updated to ${versionLabel(job.target)}`
}

/** The newest app_update job of a node: the active one, else the newest that ended. */
export function latestUpgradeJob(jobs: Job[]): Job | undefined {
  const mine = jobs.filter((j) => j.kind === 'app_update').sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))
  return mine.find((j) => j.state === 'running' || j.state === 'queued') ?? mine[0]
}

/** The phase of an update run (the run file of the relay host, in its update status). */
export function runPhase(run: UpdateRun): UpgradePhase {
  const progress = run.progress
  switch (run.state) {
    case 'running':
      return { kind: 'running', progress }
    case 'succeeded':
      return { kind: 'done', text: run.result || `Updated to ${versionLabel(run.to)}`, progress }
    case 'rolled_back': {
      const reason = /^Update failed, back on v[^:]*: ([\s\S]*)$/.exec(run.result ?? '')?.[1] ?? run.error ?? ''
      return { kind: 'rolled_back', text: `Rolled back: ${reason}`, progress }
    }
  }
  return { kind: 'failed', text: run.result || 'The upgrade failed.', progress }
}
