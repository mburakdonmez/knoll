import { useMemo } from 'react'
import type { ApiClient } from '../api/client'
import { RelayApi } from '../api/relay'
import type { Job, NodeSummary, UpdateStatus } from '../api/types'
import { useApp } from '../app-context'
import { relayHasFeature } from '../lib/features'
import { nextVersion } from '../lib/fleetUpdates'
import { relayHost } from '../lib/format'
import { useJobs, type JobsState } from '../lib/jobs'
import { isRelayOperator, relayHostNode, relayInstalls, type RelayView } from '../lib/relays'
import { isCask, upgradeBlocked, useUpgradeJob, type UpgradeStarted, type UpgradeTarget } from '../lib/upgrade'
import { versionLabel, useUpdates } from '../lib/updates'
import { useHubReleases } from './useHubReleases'
import { usePoll } from './usePoll'

/** The confirm lines of a node upgrade: what restarts, the app that quits and starts again, and the relay that restarts too. */
function nodeNotes(node: NodeSummary, restartsRelay = !!node.update?.restarts_relay): string[] {
  const notes = ['The node restarts. Dens keep running.']
  if (isCask(node.update)) notes.push(`The Knoll app on ${node.name} quits, Homebrew upgrades it, and the app starts again.`)
  if (restartsRelay) notes.push(`This also upgrades and restarts the relay on ${node.name}.`)
  return notes
}

/** The restart can cancel jobs that this app did not read yet. */
const jobsLoading = (jobs: JobsState | null, st: UpdateStatus | undefined) => !st?.no_restart && !!jobs?.loading

/** The upgrade of a node to next: the same in every place that shows it. */
function nodeTarget(client: ApiClient, jobs: JobsState | null, node: NodeSummary, next: string | undefined): UpgradeTarget {
  const ref = node.ref || node.id
  return {
    kind: 'node',
    name: node.name,
    from: node.version,
    to: next,
    notes: nodeNotes(node),
    confirmLabel: 'Upgrade',
    jobsRef: node.update?.no_restart ? undefined : ref,
    jobsLoading: jobsLoading(jobs, node.update),
    waitsUntil: node.update?.waits_until,
    blocked: upgradeBlocked(node),
    start: async () => {
      const res = await client.upgradeNode(ref, next)
      if (res.job) jobs?.add(ref, [res.job])
      return { kind: 'job', ref, jobId: res.job?.id ?? '', to: res.status.latest }
    },
    setupRoot: node.api_features?.includes('root_helper') ? () => client.setupRootHelper(ref) : undefined,
  }
}

/** The upgrade of a node that also runs the relay: the relay upgrade of the relay operator, with its confirm and progress. */
function hostNodeTarget(api: RelayApi, jobs: JobsState | null, node: NodeSummary, next: string | undefined, job: Job | undefined): UpgradeTarget {
  const ref = node.ref || node.id
  const st = node.update
  const runs = st?.state === 'downloading' || st?.state === 'installing' || st?.run?.state === 'running'
  return {
    kind: 'relay',
    name: node.name,
    from: node.version,
    to: next,
    notes: [
      `${node.name} also runs the relay: it upgrades as the relay.`,
      'The relay restarts too, and every node and user loses it for a few seconds. Dens keep running.',
    ],
    confirmLabel: 'Upgrade',
    danger: true,
    jobsRef: st?.no_restart ? undefined : ref,
    jobsLoading: jobsLoading(jobs, st),
    waitsUntil: st?.waits_until,
    blocked: upgradeBlocked(node),
    running: job ? { kind: 'relay', api, jobId: job.id } : runs ? { kind: 'relay', api, jobId: st?.run?.state === 'running' ? st.run.id : undefined } : undefined,
    start: async (): Promise<UpgradeStarted> => {
      const res = await api.upgradeRelay(next)
      if (res.job) jobs?.add(ref, [res.job])
      return { kind: 'relay', api, jobId: res.job?.id, to: res.status.latest }
    },
  }
}

/**
 * The upgrade of a node: null when no newer version is known and none runs. known: the version that the
 * caller knows when the node does not. This machine upgrades with Update now (the dialog of Settings →
 * Updates); a node that also runs the relay upgrades as the relay, for the relay operator.
 */
export function useNodeUpgrade(node: NodeSummary | undefined, known?: string | null, onStarted?: () => void): UpgradeTarget | null {
  const { client, relay } = useApp()
  const jobs = useJobs()
  const releases = useHubReleases()
  const local = useLocalUpgrade()
  const ref = node ? node.ref || node.id : ''
  const job = useUpgradeJob(ref)
  const profile = node?.profile
  const profileRelay = useMemo(() => (profile ? new RelayApi(client, '', profile) : null), [client, profile])
  if (!node) return null
  const next = nextVersion(node.version, node.update, releases) ?? known ?? undefined
  const hostApi = node.update?.relay_host ? (profileRelay ?? (node.via === 'relay' ? relay : null)) : null
  if (hostApi) {
    if (!next && !job && node.update?.run?.state !== 'running') return null
    const t = hostNodeTarget(hostApi, jobs, node, next ?? job?.target, job)
    t.onStarted = onStarted
    return t
  }
  if ((node.via === 'local' || node.via === 'self') && local) {
    if (!next && !local.running) return null
    return { ...local, name: node.name, to: local.to ?? next, onStarted }
  }
  if (!next && !job) return null
  const t = nodeTarget(client, jobs, node, next ?? job?.target)
  if (job) t.running = { kind: 'job', ref, jobId: job.id }
  t.onStarted = onStarted
  return t
}

/**
 * The relay operator's upgrade of the relay host: the relay host itself, or, when it cannot install, the one
 * node on the same machine that restarts the relay service. Null for others and when there is nothing to do.
 */
export function useRelayUpgrade(view: RelayView, onStarted?: () => void): UpgradeTarget | null {
  const { client } = useApp()
  const jobs = useJobs()
  const releases = useHubReleases()
  const { info, update: st } = view
  const active = isRelayOperator(view) && !!info && !!st
  // Only a relay that cannot install and names its machine and service looks for the node on that machine.
  const viaNode = active && !!st && !relayInstalls(st) && !!st.relay_host && !!st.machine && !!st.unit
  const nodes = usePoll((signal) => (viaNode ? client.nodes(signal) : Promise.resolve([])), viaNode ? 30_000 : 0, `relay-host-node:${view.url}:${viaNode}`)
  const node = viaNode && st ? relayHostNode(st, nodes.data ?? []) : null
  const nodeJob = useUpgradeJob(node ? node.ref || node.id : '')
  if (!active || !info || !st) return null
  const host = relayHost(view.url)
  const next = nextVersion(info.version, st, releases) ?? undefined
  const drop = 'Every node and user loses the relay for a short time.'

  if (node) {
    if (!next && !nodeJob) return null
    const t = nodeTarget(client, jobs, node, next)
    t.name = host
    t.from = info.version
    t.danger = true
    t.notes = [
      `The relay cannot install updates by itself. The node ${node.name} runs on the same machine and upgrades Knoll there.`,
      ...nodeNotes(node, true),
      drop,
    ]
    if (nodeJob) t.running = { kind: 'job', ref: node.ref || node.id, jobId: nodeJob.id }
    t.onStarted = onStarted
    return t
  }

  const runs = st.state === 'downloading' || st.state === 'installing' || st.run?.state === 'running'
  if (!next && !runs) return null
  const v = versionLabel(info.version)
  const files = relayHasFeature(info, 'update_token')
  // The node of the relay process, when it runs dens too: the restart of the relay cancels its jobs. A relay that names its
  // node decides. An older relay is the one of the profile through which a node with relay_host shows.
  const own = jobs?.nodes.find(({ node: n }) =>
    st.node ? n.id === st.node : n.update?.relay_host && view.accounts.some((a) => a.profile === n.profile),
  )?.node
  return {
    kind: 'relay',
    name: host,
    from: info.version,
    to: next,
    notes: [`The relay restarts. ${drop}`],
    confirmLabel: 'Upgrade relay',
    danger: true,
    jobsRef: own && !st.no_restart ? own.ref || own.id : undefined,
    jobsLoading: jobsLoading(jobs, st) || (viaNode && nodes.loading),
    waitsUntil: st.waits_until,
    blocked: relayBlocked(info, st, v, files),
    running: runs ? { kind: 'relay', api: view.api, jobId: st.run?.state === 'running' ? st.run.id : undefined } : undefined,
    start: async (): Promise<UpgradeStarted> => {
      const res = await view.api.upgradeRelay(next)
      return { kind: 'relay', api: view.api, jobId: res.job?.id, to: res.status.latest }
    },
    onStarted,
  }
}

/** Why the relay host can never upgrade from here: a Knoll without the upgrade, or one that cannot take the release files of a hub. */
function relayBlocked(info: NonNullable<RelayView['info']>, st: UpdateStatus, v: string, files: boolean): string | null {
  if (!relayHasFeature(info, 'upgrade')) return `Knoll ${v} on this relay cannot upgrade from here. Upgrade it once on its machine.`
  if (st.method === 'image') return 'The relay runs in a container. It upgrades with a new image on its machine.'
  if (st.auth_required && !files) return `Knoll ${v} on this relay cannot read the releases or take the release files from here. Upgrade it once on its machine.`
  return null
}

const CONFIRM_NOTE: Partial<Record<UpdateStatus['method'], string>> = {
  self: 'Knoll restarts. Running dens keep running.',
  homebrew: 'Homebrew upgrades Knoll, then Knoll restarts. Running dens keep running.',
  deb: 'Knoll installs the package, then restarts. Running dens keep running.',
  system: 'Knoll installs the new version, restarts its services, then restarts. Running dens keep running.',
  service: 'Knoll installs the new version. Running dens keep running.',
}

/** The update of this app (Settings, Updates): the same dialog as a node, through POST /api/v1/updates/apply. */
export function useLocalUpgrade(): UpgradeTarget | null {
  const { client } = useApp()
  const updates = useUpdates()
  const jobs = useJobs()
  const node = jobs?.nodes.find((n) => n.node.local)?.node
  const st = updates?.status
  if (!updates || !st) return null
  const runs = st.state === 'downloading' || st.state === 'installing'
  const restart = st.state === 'ready' && st.method === 'self'
  return {
    kind: 'local',
    name: 'Knoll',
    from: st.current,
    to: st.latest,
    notes: [CONFIRM_NOTE[st.method] ?? 'Knoll installs the new version.'],
    confirmLabel: restart ? 'Restart to update' : st.method === 'service' ? 'Install' : 'Update now',
    jobsRef: node && !st.no_restart ? node.ref || node.id : undefined,
    jobsLoading: jobsLoading(jobs, st),
    waitsUntil: st.waits_until,
    running: runs ? { kind: 'local' } : undefined,
    start: async () => {
      const res = await client.applyUpdate()
      updates.set(res)
      return { kind: 'local', to: res.latest }
    },
  }
}
