import { useState, type KeyboardEvent } from 'react'
import { Link, useLocation } from 'wouter'
import type { DenList, Engine, ImageSource, NodeEngine, NodeInfo, NodeSummary, Rule, UpdateMode } from '../api/types'
import type { RelayApi } from '../api/relay'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { EnginePicker } from '../components/EnginePicker'
import { ErrorNote } from '../components/ErrorNote'
import { OnlineBadge } from '../components/StateBadge'
import { NodeSharing } from '../components/NodeSharing'
import { TagEditor } from '../components/TagEditor'
import { EngineImages } from '../components/prepare/PreparationSection'
import { PreparePanel } from '../components/prepare/PreparePanel'
import { PrepareProgress } from '../components/prepare/PrepareProgress'
import { NeedsUpgrade, NodeUpgradeButton, VersionChip } from '../components/fleet/Upgrade'
import { RecordFoldersSection } from '../components/recording/RecordFoldersSection'
import { useHubReleases } from '../hooks/useHubReleases'
import { usePoll, type Poll } from '../hooks/usePoll'
import { useNodeRelay } from '../hooks/useNodeRelay'
import { usePrepare } from '../hooks/usePrepare'
import { useSave } from '../hooks/useSave'
import { useTabFocus } from '../hooks/useTabFocus'
import { can, notAllowed } from '../lib/allowed'
import { hasFeature } from '../lib/features'
import { nextVersion } from '../lib/fleetUpdates'
import { isActive, useJobs } from '../lib/jobs'
import { tabForKey } from '../lib/tabKeys'
import { latestUpgradeJob, openUpgradeView } from '../lib/upgrade'
import { denHref, groupDens, nodeDensHref, nodePlace } from '../lib/dens'
import { platform, relativeTime } from '../lib/format'
import { engineVersion, KINDS } from '../lib/images'
import { DenTable } from './DensPage'
import { CreateDenDialog } from './CreateDenDialog'
import { RulesPanel } from './team/RulesPanel'
import { NodeUsageTab } from './node/UsageTab'

const TABS = ['dens', 'usage', 'runtimes', 'settings'] as const
type Tab = (typeof TABS)[number]
const TAB_LABEL: Record<Tab, string> = { dens: 'Dens', usage: 'Usage', runtimes: 'Runtimes', settings: 'Settings' }

export function NodePage({ nodeRef, tab: rawTab }: { nodeRef: string; tab?: string }) {
  const { client } = useApp()
  const [, navigate] = useLocation()
  const tab: Tab = TABS.includes(rawTab as Tab) ? (rawTab as Tab) : 'dens'
  const summaries = usePoll((signal) => client.nodes(signal), 10_000, 'nodes')
  const summary = summaries.data?.find((n) => (n.ref || n.id) === nodeRef)
  const offline = summary !== undefined && !summary.online && !summary.local
  const info = usePoll((signal) => client.node(nodeRef, signal), offline ? 0 : 15_000, `node:${nodeRef}:${offline}`)
  const [creating, setCreating] = useState(false)
  // The list of the Dens tab also gives the tab count: for this machine seen
  // through a relay it has the local dens that the relay summary does not count.
  const dens = usePoll((signal) => client.allDens(nodeRef, signal), 5000, `node-dens:${nodeRef}`)
  const base = `/nodes/${encodeURIComponent(nodeRef)}`
  const node = info.data
  const engines = node?.engines ?? summary?.engines ?? []
  const name = node?.name ?? summary?.name ?? nodeRef
  const mayCreate = can(summary?.allowed, 'create')
  const noEngine = (node !== undefined || !!summary?.online) && !engines.some((e) => e.ready)
  const blockedReason = offline
    ? 'The node is offline.'
    : noEngine
      ? 'No runtime on this machine.'
      : !mayCreate
        ? notAllowed('create', 'node')
        : undefined
  const notFound = summaries.data !== undefined && summary === undefined
  const reload = () => {
    info.reload()
    summaries.reload()
  }
  const nextRelease = nextVersion(summary?.version, summary?.update, useHubReleases())
  const offerUpgrade = !!summary && !!nextRelease && summary.online && can(summary.allowed, 'upgrade')
  // The last update of Knoll on this node: its progress view stays one click away.
  const upgradeJob = latestUpgradeJob(useJobs()?.forNode(nodeRef) ?? [])
  const upgradeActive = !!upgradeJob && isActive(upgradeJob)

  const denCount = dens.data?.dens.length ?? summary?.dens.total
  const tabList = useTabFocus(tab, denCount !== undefined)
  const onTabKey = (e: KeyboardEvent) => {
    const next = tabForKey(e, TABS, tab)
    if (next && next !== tab) navigate(`${base}/${next}`)
  }

  return (
    <div className="page node-page">
      <nav aria-label="Breadcrumb" className="crumbs">
        <Link href="/nodes">Nodes</Link> <span aria-hidden="true">/</span> <span>{name}</span>
      </nav>
      <div className="page-head">
        <div>
          <h1>
            {name} {summary && <OnlineBadge online={summary.online || summary.local} />}
          </h1>
          <p className="muted small node-meta">
            <span>
              {[
                node ? platform(node.os, node.arch) : summary ? platform(summary.os, summary.arch) : '',
                summary && (nodePlace(summary).detail ? `${nodePlace(summary).label} · ${nodePlace(summary).detail}` : nodePlace(summary).label),
              ]
                .filter(Boolean)
                .join(' · ')}
            </span>
            {(node || summary?.version) && (
              <VersionChip version={node?.version ?? summary?.version} update={summary?.update ?? node?.update} />
            )}
          </p>
          <RuntimeChips engines={engines} />
          {summary?.tags && summary.tags.length > 0 && (
            <div className="chips" aria-label="Tags">
              {summary.tags.map((t) => (
                <span key={t} className="chip tag">
                  {t}
                </span>
              ))}
            </div>
          )}
        </div>
        <div className="actions nowrap">
          {offerUpgrade && summary && <NodeUpgradeButton node={summary} onStarted={reload} />}
          {upgradeJob && !(offerUpgrade && upgradeActive) && (
            <button
              type="button"
              className="btn ghost"
              data-testid="node-upgrade-progress"
              onClick={() => openUpgradeView({ name, from: summary?.version, to: upgradeJob.target, follow: { kind: 'job', ref: nodeRef, jobId: upgradeJob.id } })}
            >
              {upgradeActive ? 'Upgrade progress' : 'Last upgrade'}
            </button>
          )}
          <button
            type="button"
            className="btn primary"
            disabled={!!blockedReason || !summary}
            title={blockedReason}
            onClick={() => setCreating(true)}
          >
            New den
          </button>
        </div>
      </div>
      {notFound && (
        <div className="callout error" role="alert">
          This node is not in your list. It may have been removed. <Link href="/nodes">Back to nodes</Link>
        </div>
      )}
      {offline && (
        <div className="callout warn" role="status">
          This node is offline. Last seen {relativeTime(summary?.last_seen)}.
        </div>
      )}

      <div ref={tabList} role="tablist" aria-label="Node views" className="tabs" onKeyDown={onTabKey}>
        {TABS.map((t) => (
          <Link
            key={t}
            href={`${base}/${t}`}
            role="tab"
            id={`node-tab-${t}`}
            aria-selected={tab === t}
            tabIndex={tab === t ? 0 : -1}
            className={tab === t ? 'tab active' : 'tab'}
            // The selected tab adds no history entry.
            onClick={tab === t ? (e) => e.preventDefault() : undefined}
          >
            {TAB_LABEL[t]}
            {t === 'dens' && denCount !== undefined && <span className="count-pill">{denCount}</span>}
          </Link>
        ))}
      </div>
      <div role="tabpanel" aria-labelledby={`node-tab-${tab}`} className="stack">
        {tab === 'dens' && <DensTab nodeRef={nodeRef} list={dens} />}
        {tab === 'usage' && summary && <NodeUsageTab nodeRef={nodeRef} summary={summary} onChanged={reload} />}
        {tab === 'runtimes' && summary && (offline ? null : <RuntimesTab nodeRef={nodeRef} node={node} summary={summary} onChanged={reload} />)}
        {tab === 'settings' && summary && <SettingsTab node={node} summary={summary} onChanged={reload} />}
      </div>

      <CreateDenDialog
        open={creating}
        nodes={summaries.data ?? []}
        initialRef={nodeRef}
        onClose={() => setCreating(false)}
        onCreated={(b, ref) => navigate(denHref(ref, b.id))}
      />
    </div>
  )
}

/** The dens of this node: GET /api/v1/dens?node=<ref>, the global list filtered to it. */
function DensTab({ nodeRef, list }: { nodeRef: string; list: Poll<DenList> }) {
  const entries = list.data?.dens ?? []
  const errors = list.data?.errors ?? []
  return (
    <>
      <ErrorNote error={list.error} onRetry={list.reload} />
      {list.loading && <p className="muted">Loading dens…</p>}
      {list.data && entries.length === 0 && errors.length === 0 && <p className="muted">No dens on this node.</p>}
      {(entries.length > 0 || errors.length > 0) && (
        <DenTable groups={groupDens(entries, errors, 'none', () => undefined)} onChanged={list.reload} teams={false} />
      )}
      <p className="small">
        <Link href={nodeDensHref(nodeRef)}>Open in Dens</Link>
      </p>
    </>
  )
}

/** One card per runtime with its images under it; Prepare everything on top. */
function RuntimesTab({ nodeRef, node, summary, onChanged }: { nodeRef: string; node?: NodeInfo; summary: NodeSummary; onChanged: () => void }) {
  const manage = can(summary.allowed, 'manage')
  // A node older than the prepare endpoint gets the upgrade chip, never the prepare, image or job calls.
  const canPrepare = hasFeature(node ?? summary, 'prepare')
  const deniedReason = manage ? undefined : notAllowed('manage', 'node')
  const prep = usePrepare(nodeRef, onChanged)
  const engines = node?.engines ?? summary.engines ?? []
  const def = engines.find((e) => e.default && e.ready)
  const images = node?.images ?? []
  const missing = images.length ? images.filter((i) => i.status === 'missing' || i.status === 'error').map((i) => i.kind) : [...KINDS]
  const outdated = images.filter((i) => i.status === 'outdated').map((i) => i.kind)
  const mode: UpdateMode = node?.image_update_mode ?? 'ask'
  const source: ImageSource = node?.image_source ?? 'release'
  const readyEngine = (e: Engine) => engines.find((x) => x.id === e.id && x.ready)

  return (
    <>
      {!canPrepare && (
        <section className="card stack prep-section" aria-label="Preparation">
          <h2 className="h3">Preparation</h2>
          <NeedsUpgrade node={summary} feature="prepare" onStarted={onChanged} />
        </section>
      )}
      {canPrepare && !def && node && (
        <section className="card stack" aria-label="Prepare this node">
          <h2 className="h3">Prepare this node</h2>
          {manage ? <PreparePanel nodeId={nodeRef} source={node.image_source} onFinish={onChanged} /> : <p className="muted small">{deniedReason}</p>}
        </section>
      )}
      {canPrepare && def && (
        <div className="row space-between">
          <p className="muted small">A runtime is where dens run. New dens use the default one. Each runtime keeps its own images.</p>
          {manage && !prep.running && (missing.length > 0 || outdated.length > 0) && (
            <button
              type="button"
              className="btn small primary"
              disabled={prep.sending}
              onClick={() => void prep.start({ engine: { id: def.id }, images: [...missing, ...outdated] })}
            >
              {prep.sending ? 'Starting…' : 'Prepare everything'}
            </button>
          )}
        </div>
      )}
      {canPrepare && mode === 'ask' && outdated.length > 0 && (
        <div className="callout warn" role="status" data-testid="image-update-banner">
          Den images have an update. Dens start from the old images until you update them.
        </div>
      )}
      {canPrepare && <PrepareProgress nodeRef={nodeRef} prep={prep} manage={manage} />}
      <ErrorNote error={prep.error} />
      <EnginePicker
        nodeId={nodeRef}
        remote={summary ? !summary.local : false}
        deniedReason={deniedReason}
        gvisor={hasFeature(node ?? summary, 'engine_gvisor')}
        extra={(e) => {
          const ready = canPrepare && readyEngine(e)
          return (
            ready && (
              <EngineImages nodeId={nodeRef} engine={ready} named={false} manage={manage} source={source} mode={mode} onIdle={onChanged} />
            )
          )
        }}
      />
    </>
  )
}

function SettingsTab({ node, summary, onChanged }: { node?: NodeInfo; summary: NodeSummary; onChanged: () => void }) {
  const { client, reloadMe } = useApp()
  const nr = useNodeRelay(summary)
  const manage = can(summary.allowed, 'manage')
  const local = summary.via === 'local'
  const save = useSave(() => onChanged())
  const [name, setName] = useState(summary.name)
  const [forget, setForget] = useState(false)
  const [, navigate] = useLocation()
  const saveName = () =>
    void save.run(async () => {
      if (local) return client.saveSettings({ ...(await client.settings()), node_name: name.trim() })
      await nr!.relay.updateNode(nr!.team, summary.id, { name: name.trim() })
      return client.settings()
    })
  const saveSetting = (patch: { image_source?: ImageSource; image_update_mode?: UpdateMode }) =>
    void save.run(async () => client.saveSettings({ ...(await client.settings()), ...patch }))
  const editable = local || (!!nr && manage)

  return (
    <>
      <section className="card stack" aria-label="Node settings">
        <div className="row">
          <label className="field">
            <span className="label">Node name</span>
            <input value={name} disabled={!editable} onChange={(e) => setName(e.target.value)} maxLength={100} />
          </label>
          <label className="field">
            <span className="label">Image source</span>
            <select value={node?.image_source ?? 'release'} disabled={!local} onChange={(e) => saveSetting({ image_source: e.target.value as ImageSource })}>
              <option value="release">Download</option>
              <option value="build">Build locally</option>
            </select>
          </label>
          <label className="field">
            <span className="label">Image updates</span>
            <select
              value={node?.image_update_mode ?? 'ask'}
              disabled={!local}
              onChange={(e) => saveSetting({ image_update_mode: e.target.value as UpdateMode })}
            >
              <option value="auto">Auto</option>
              <option value="ask">Ask</option>
              <option value="off">Off</option>
            </select>
          </label>
        </div>
        {!local && <p className="muted small">The image settings belong to the node. Change them in Knoll on {summary.name}.</p>}
        {editable && (
          <div className="actions start">
            <button type="button" className="btn primary" disabled={save.busy || !name.trim() || name === summary.name} onClick={saveName}>
              Save name
            </button>
            {save.saved && <span className="ok-text small">Saved.</span>}
          </div>
        )}
        <ErrorNote error={save.error} />
        {nr && (
          <TagEditor
            label={`Tags of ${summary.name}`}
            tags={summary.tags ?? []}
            onSave={
              manage
                ? async (tags) => {
                    await nr.relay.updateNode(nr.team, summary.id, { tags })
                    onChanged()
                  }
                : undefined
            }
            disabledReason={manage ? undefined : notAllowed('manage', 'node')}
          />
        )}
        <NodeSharing node={summary} />
      </section>

      {(summary.online || summary.local) && <RecordFoldersSection node={summary} onChanged={onChanged} />}

      {nr && <NodePermissions relay={nr.relay} teamId={nr.team} node={summary} />}

      {nr && manage && (
        <section className="card stack danger-zone" aria-label="Danger zone">
          <h2 className="h3">Danger zone</h2>
          <div className="row space-between">
            <p className="small">Remove {summary.name} from the team {summary.team_name}. Its link stops working.</p>
            <button type="button" className="btn ghost danger-text" onClick={() => setForget(true)}>
              Remove from team
            </button>
          </div>
          <ConfirmDialog
            open={forget}
            title="Remove node"
            confirmLabel="Remove node"
            danger
            typedConfirm={summary.name}
            onClose={() => setForget(false)}
            onConfirm={async () => {
              await nr.relay.forgetNode(nr.team, summary.id)
              await reloadMe().catch(() => {})
              navigate('/nodes')
            }}
          >
            <p>
              Remove <strong>{summary.name}</strong> from {summary.team_name}? Its link stops working. Its dens stay on the machine
              until the owner of the machine deletes them there, for example with <code>knoll link rm</code>.
            </p>
          </ConfirmDialog>
        </section>
      )}
    </>
  )
}

/** The team rules that match this node: node:<id>, its tags, nodes:*. */
function NodePermissions({ relay, teamId, node }: { relay: RelayApi; teamId: string; node: NodeSummary }) {
  const team = usePoll(() => relay.team(teamId), 0, `perm-team:${relay.prefix}:${teamId}`)
  const tags = node.tags ?? []
  const only = (r: Rule) => r.resource === `node:${node.id}` || r.resource === 'nodes:*' || tags.some((t) => r.resource === `node-tag:${t}`)
  return (
    <section className="card stack" aria-label="Permissions">
      <h2 className="h3">Permissions</h2>
      <ErrorNote error={team.error} onRetry={team.reload} />
      {team.data && <RulesPanel relay={relay} team={team.data} only={only} />}
    </section>
  )
}

/** The ready runtimes of the node as chips, the default first and marked. */
function RuntimeChips({ engines }: { engines: NodeEngine[] }) {
  const ready = engines.filter((e) => e.ready).sort((a, b) => Number(b.default) - Number(a.default))
  if (ready.length === 0) return null
  return (
    <ul className="chips runtime-chips" aria-label="Running runtimes">
      {ready.map((e) => (
        <li
          key={e.id}
          className={e.default ? 'chip runtime-chip default' : 'chip runtime-chip'}
          title={[e.default ? 'Default runtime.' : '', e.os ? `Runs ${platform(e.os, e.arch ?? '')}.` : ''].filter(Boolean).join(' ') || undefined}
        >
          {e.default && (
            <span className="runtime-chip-mark" aria-hidden="true">
              ★
            </span>
          )}
          {e.name}
          {e.engine && <span className="muted"> · {engineVersion(e.engine)}</span>}
          {e.default && <span className="sr-only">, default</span>}
        </li>
      ))}
    </ul>
  )
}

