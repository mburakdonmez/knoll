import { useContext, useId, useRef, useState } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import type { NodeSummary, Pairing } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Dialog } from '../components/Dialog'
import { ErrorNote } from '../components/ErrorNote'
import { BoxIcon, BuiltinIcon, ContainerIcon, OsIcon, PencilIcon, ShieldIcon } from '../components/Icons'
import { OnlineBadge } from '../components/StateBadge'
import { PairingCode } from '../components/PairingCode'
import { TagEditor } from '../components/TagEditor'
import { Tip } from '../components/Tip'
import { CopyField } from '../components/CopyButton'
import { useHubReleases } from '../hooks/useHubReleases'
import { HubUsageContext, useHubUsage } from '../hooks/useHubUsage'
import { usePoll } from '../hooks/usePoll'
import { useNodeRelay } from '../hooks/useNodeRelay'
import { usePrepare } from '../hooks/usePrepare'
import { can, isManager, notAllowed } from '../lib/allowed'
import { nodePlace } from '../lib/dens'
import { explainError } from '../lib/errors'
import { isolationName, platform, relativeTime } from '../lib/format'
import { KINDS } from '../lib/images'
import { useSqueeze } from '../lib/squeeze'
import { isActive, useJobs } from '../lib/jobs'
import {
  groupNodes,
  matchesNode,
  NODE_GROUP_BY,
  nodeFiltersQuery,
  nodeHref,
  parseNodeFilters,
  type NodeFilters,
  type NodeGroup,
  type NodeGroupBy,
} from '../lib/nodes'
import { plansOn } from '../lib/seats'
import { UsageCard } from '../components/Usage'
import { MiniProgress } from '../components/engine/MiniProgress'
import { NeedsUpgrade, NodeUpgradeButton, VersionChip } from '../components/fleet/Upgrade'
import { hasFeature } from '../lib/features'
import { nextVersion } from '../lib/fleetUpdates'
import { FleetSummary, FleetUsage } from '../components/metrics/FleetUsage'
import { NodeUsageCell } from '../components/metrics/DenUsageCell'

const GROUP_LABEL: Record<NodeGroupBy, string> = { none: 'None', team: 'Team' }

/** Hints of the default runtime of a node, for example "Install gVisor for stronger isolation." */
function nodeHints(n: NodeSummary): string[] {
  return (n.engines ?? []).filter((e) => e.default).flatMap((e) => e.hints ?? [])
}

export function NodesPage() {
  const { client, me } = useApp()
  const search = useSearch()
  const [, navigate] = useLocation()
  const filters = parseNodeFilters(search)
  const setFilters = (next: Partial<NodeFilters>) => {
    const q = nodeFiltersQuery({ ...filters, ...next })
    navigate(q ? `/nodes?${q}` : '/nodes', { replace: true })
  }
  const nodes = usePoll((signal) => client.nodes(signal), 5000, `nodes:${me.team?.id ?? ''}`)
  const [pairing, setPairing] = useState(false)
  const relayCtx = me.context === 'relay'
  const canPair = relayCtx && isManager(me.team?.role)
  const hub = useHubUsage()

  const list = nodes.data ?? []
  const hinted = list.filter((n) => nodeHints(n).length > 0)
  const shown = list.filter((n) => matchesNode(n, filters))
  // A relay shows the nodes of one team: no Team column, filter or group.
  const byTeam = !relayCtx && filters.group === 'team'
  const groups: NodeGroup[] = byTeam ? groupNodes(shown) : [{ key: 'all', title: '', nodes: shown }]
  const filtered = !!(filters.q || filters.team || filters.state || filters.tag)

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Nodes</h1>
          <p className="muted">
            {relayCtx ? `Machines of the team ${me.team?.name ?? ''} that run dens.` : 'Machines that run dens for you.'}
          </p>
          <FleetSummary hub={hub} />
        </div>
        {relayCtx ? (
          <button
            type="button"
            className="btn primary"
            disabled={!canPair}
            title={canPair ? undefined : 'Only owners and managers add nodes to the team.'}
            onClick={() => setPairing(true)}
          >
            Add a node
          </button>
        ) : (
          <Link href="/settings#shared-with" className="btn">
            Share this machine with a team
          </Link>
        )}
      </div>

      {hinted.map((n) => (
        <div key={n.ref || n.id} className="callout warn" role="note">
          <div>
            <strong>{n.name}:</strong>
            <ul className="hint-list">
              {nodeHints(n).map((h) => (
                <li key={h}>{h}</li>
              ))}
            </ul>
          </div>
        </div>
      ))}

      {relayCtx && me.team && plansOn(me.team) && (
        <UsageCard plan={me.team.plan} usage={me.team.usage} planHref={`/teams/${encodeURIComponent(me.team.id)}/plan`} />
      )}

      {list.length > 0 && <Filters filters={filters} onChange={setFilters} nodes={list} teams={!relayCtx} />}

      <ErrorNote error={nodes.error} onRetry={nodes.reload} />

      {nodes.loading && <p className="muted">Loading nodes…</p>}

      {!nodes.loading && list.length === 0 && !nodes.error && (
        <div className="empty card">
          <h2>No nodes yet</h2>
          {relayCtx ? (
            <p className="muted">
              Install Knoll on a machine, then select <strong>Add a node</strong> to get a pairing code.
            </p>
          ) : (
            <p className="muted">
              This Knoll runs without a runner. Add a relay account in <Link href="/profiles">Profiles</Link> to see the
              nodes of your teams.
            </p>
          )}
        </div>
      )}
      {list.length > 0 && shown.length === 0 && (
        <p className="muted" role="status">
          No node matches.{' '}
          {filtered && (
            <button type="button" className="btn link" onClick={() => setFilters({ q: '', team: '', state: '', tag: '' })}>
              Clear the filters
            </button>
          )}
        </p>
      )}
      {shown.length > 0 && (
        <HubUsageContext value={hub}>
          <NodeTable groups={groups} onChanged={nodes.reload} teams={!relayCtx && !byTeam} />
        </HubUsageContext>
      )}

      <FleetUsage hub={hub} />

      {canPair && me.team && <PairingDialog open={pairing} onClose={() => setPairing(false)} />}
    </div>
  )
}

/** Search, team, state and tag filters, and the group switch. `teams`: the Team filter and group (local hub). */
function Filters({
  filters,
  onChange,
  nodes,
  teams,
}: {
  filters: NodeFilters
  onChange: (f: Partial<NodeFilters>) => void
  nodes: NodeSummary[]
  teams: boolean
}) {
  const id = useId()
  const places = new Map<string, string>()
  for (const n of nodes) {
    const p = nodePlace(n)
    places.set(p.key, p.detail ? `${p.label} (${p.detail})` : p.label)
  }
  const tags = [...new Set(nodes.flatMap((n) => n.tags ?? []))].sort()
  const select = (label: string, key: 'team' | 'state' | 'tag', all: string, options: [string, string][]) => (
    <label className="filter">
      <span className="sr-only">{label}</span>
      <select aria-label={label} value={filters[key]} onChange={(e) => onChange({ [key]: e.target.value })}>
        <option value="">{all}</option>
        {options.map(([v, text]) => (
          <option key={v} value={v}>
            {text}
          </option>
        ))}
      </select>
    </label>
  )

  return (
    <div className="toolbar table-filters" role="search" aria-label="Filter nodes">
      <input
        type="search"
        className="filter-search"
        aria-label="Search nodes"
        placeholder="Search name, team, tag"
        value={filters.q}
        onChange={(e) => onChange({ q: e.target.value })}
      />
      {teams && places.size > 1 && select('Team', 'team', 'All teams', [...places.entries()])}
      {select('State', 'state', 'Any state', [
        ['online', 'Online'],
        ['offline', 'Offline'],
      ])}
      {tags.length > 0 && select('Tag', 'tag', 'Any tag', tags.map((t) => [t, t]))}
      {teams && (
        <>
          <span className="spacer" />
          <div className="toolbar-group">
            <span className="muted small" id={`${id}-group`}>
              Group
            </span>
            <div className="segmented compact" role="radiogroup" aria-labelledby={`${id}-group`}>
              {NODE_GROUP_BY.map((g) => (
                <button
                  key={g}
                  type="button"
                  role="radio"
                  aria-checked={filters.group === g}
                  className={filters.group === g ? 'active' : undefined}
                  onClick={() => onChange({ group: g })}
                >
                  {GROUP_LABEL[g]}
                </button>
              ))}
            </div>
          </div>
        </>
      )}
    </div>
  )
}

/**
 * The node table; one body per group, one line per node. Icons with tooltips keep it narrow.
 * `teams` shows the Team column (local hub, not grouped by team).
 */
function NodeTable({ groups, onChanged, teams }: { groups: NodeGroup[]; onChanged: () => void; teams: boolean }) {
  const { me } = useApp()
  const wrap = useRef<HTMLDivElement>(null)
  const table = useRef<HTMLTableElement>(null)
  // The text in the rows: when it changes, the squeeze starts again at level 0.
  const content = groups.map((g) => g.nodes.map((n) => [n.ref || n.id, n.name, n.version, n.update?.latest, n.online, n.ready, (n.tags ?? []).join()].join()).join(';')).join('|')
  const squeeze = useSqueeze(wrap, table, content)
  const level = squeeze.level
  const usage = !!useContext(HubUsageContext)?.enabled
  // Tags show when a node has tags, or when a node of a relay may get them (useNodeRelay).
  const tags = me.context === 'relay' || groups.some((g) => g.nodes.some((n) => (n.tags?.length ?? 0) > 0 || !!n.profile))
  const columns = 7 + (teams ? 1 : 0) + (usage ? 1 : 0) + (tags ? 1 : 0)
  return (
    <div ref={wrap} className="table-wrap card flush compact-wrap" data-scroll={squeeze.scroll || undefined}>
      <table ref={table} className="table compact-table node-table" data-squeeze={level}>
        <caption className="sr-only">Nodes</caption>
        <thead>
          <tr>
            <th scope="col" className="c-name">
              Name
            </th>
            <th scope="col" className="c-state">
              State
            </th>
            {teams && (
              <th scope="col" className="c-team">
                Team
              </th>
            )}
            <th scope="col" className="c-version">
              Version
            </th>
            <th scope="col" className="c-runtime">
              Runtimes
            </th>
            <th scope="col" className="c-iso">
              <abbr title="Isolation">Iso.</abbr>
            </th>
            <th scope="col" className="c-dens">
              Dens
            </th>
            {usage && (
              <th scope="col" className="c-usage">
                Usage
              </th>
            )}
            {tags && (
              <th scope="col" className="c-tags">
                Tags
              </th>
            )}
            <th scope="col" className="c-act">
              <span className="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        {groups.map((g) => (
          <tbody key={g.key} aria-label={g.title || undefined}>
            {g.title && (
              <tr className="group-row">
                <th scope="rowgroup" colSpan={columns} title={g.hint}>
                  {g.title}
                  {g.subtitle && <span className="muted small"> · {g.subtitle}</span>}
                  <span className="muted small"> · {g.nodes.length}</span>
                </th>
              </tr>
            )}
            {g.nodes.map((n) => (
              <NodeRow key={n.ref || n.id} n={n} teams={teams} usage={usage} tags={tags} level={level} onChanged={onChanged} />
            ))}
          </tbody>
        ))}
      </table>
    </div>
  )
}

interface RowProps {
  n: NodeSummary
  teams: boolean
  usage: boolean
  tags: boolean
  /** The squeeze level of the table (NODE_SQUEEZE). */
  level: number
  onChanged: () => void
}

/** Squeeze levels of the nodes table (lib/squeeze), in order: 1 current version chip, 2 running count, 3 tags after the first, 4 Upgrade text. */
const NODE_SQUEEZE = { version: 1, running: 2, tags: 3, upgradeText: 4 } as const

function NodeRow({ n, teams, usage, tags, level, onChanged }: RowProps) {
  const { reloadMe } = useApp()
  const nr = useNodeRelay(n)
  const [forget, setForget] = useState(false)
  const [tagging, setTagging] = useState(false)
  const href = nodeHref(n)
  const ref = n.ref || n.id
  const manage = can(n.allowed, 'manage')
  const engines = n.engines ?? []
  const ready = engines.filter((e) => e.ready).sort((a, b) => Number(b.default) - Number(a.default))
  const def = engines.find((e) => e.default)
  const notPrepared = n.online && !n.ready
  const updateOffered =
    n.online && (n.image_update_mode ?? 'ask') === 'ask' && !!n.images?.some((i) => i.status === 'outdated')
  const prep = usePrepare(ref, onChanged)
  const all = useJobs()
  // Runtime and image jobs of the node; app updates show only in the jobs panel.
  const active = (all?.forNode(ref) ?? []).filter((j) => isActive(j) && j.kind !== 'app_update')
  const runningJob = active.find((j) => j.state === 'running')
  const failed = prep.jobs.find((j) => j.state === 'failed')
  const busy = active.length > 0 || prep.running
  const missing = (n.images ?? []).filter((i) => i.status === 'missing' || i.status === 'error').map((i) => i.kind)
  const canPrepare = hasFeature(n, 'prepare')
  const offerUpgrade = !!nextVersion(n.version, n.update, useHubReleases()) && n.online && can(n.allowed, 'upgrade')
  const place = nodePlace(n)
  const where = n.local ? (n.via === 'self' ? 'This machine, via relay' : 'This machine') : 'Via relay'
  const isolations = def?.isolations ?? []
  const nodeTags = n.tags ?? []
  const shownTags = level >= NODE_SQUEEZE.tags ? 1 : 2

  return (
    <tr className={n.online ? 'item' : 'item offline'} data-testid="node-row" aria-label={n.name}>
      <td className="c-name">
        <span className="name-line">
          <Tip text={`${platform(n.os, n.arch)} · ${where}`} className="kind-icon">
            <OsIcon os={n.os} />
            <span className="sr-only">{platform(n.os, n.arch)}</span>
          </Tip>
          <Link href={href} className="strong row-name" title={`ID ${n.id}`}>
            {n.name}
          </Link>
        </span>
      </td>
      <td className="c-state">
        <span className="name-line">
          {n.online ? (
            <OnlineBadge online />
          ) : (
            <Tip text={`Last seen ${relativeTime(n.last_seen)}`}>
              <OnlineBadge online={false} />
            </Tip>
          )}
          {notPrepared && <span className="badge state-creating">Not prepared</span>}
          {updateOffered && (
            <Tip text="Den images have an update. Open the node to update them." focusable={false}>
              <Link href={href} className="badge state-creating update-chip">
                Image update
              </Link>
            </Tip>
          )}
          {runningJob ? (
            <MiniProgress label={`Preparing ${n.name}`} progress={runningJob.progress ?? { step: runningJob.title }} />
          ) : (
            active.length > 0 && (
              <Tip text={active.length === 1 ? '1 job waits.' : `${active.length} jobs wait.`} className="chip">
                {active.length} waiting
              </Tip>
            )
          )}
          {(failed?.error || prep.error != null) && (
            <Tip text={failed?.error || explainError(prep.error).detail} className="badge state-error">
              <span className="badge-dot" aria-hidden="true" />
              Failed
            </Tip>
          )}
        </span>
      </td>
      {teams && (
        <td className="c-team">
          <Tip text={[place.label, place.detail, where].filter(Boolean).join(' · ')} className="small team-cell">
            {place.label}
          </Tip>
        </td>
      )}
      <td className="c-version">{n.online && <VersionChip version={n.version} update={n.update} compact={level >= NODE_SQUEEZE.version} />}</td>
      <td className="c-runtime">
        {ready.length > 0 ? (
          <Tip text={ready.map((e) => `${e.name} runtime${e.default ? ' (default)' : ''}`).join(' · ')} className="name-line">
            {ready.map((e) => (
              <span key={e.id} className={e.default ? 'runtime-icon default' : 'runtime-icon'}>
                {e.id === 'builtin' ? <BuiltinIcon /> : <ContainerIcon />}
                {e.default && <span aria-hidden="true">★</span>}
              </span>
            ))}
            <span className="sr-only">{ready.map((e) => `${e.name}${e.default ? ', default' : ''}`).join('; ')}</span>
          </Tip>
        ) : n.online ? (
          <Tip text="No runtime on this machine." className="chip warn-chip">
            No runtime
          </Tip>
        ) : (
          <span className="muted">—</span>
        )}
      </td>
      <td className="c-iso">
        {isolations.length > 0 ? (
          <Tip text={isolations.map(isolationName).join(' · ')} className="name-line">
            {isolations.map((r) => (r === 'runsc' ? <ShieldIcon key={r} /> : <BoxIcon key={r} />))}
            <span className="sr-only">{isolations.map(isolationName).join(', ')}</span>
          </Tip>
        ) : (
          <span className="muted">—</span>
        )}
      </td>
      <td className="c-dens">
        <Tip text={`${n.dens.total} ${n.dens.total === 1 ? 'den' : 'dens'}, ${n.dens.running} running`} className="small">
          {n.dens.total} {level < NODE_SQUEEZE.running && <span className="muted">· {n.dens.running} running</span>}
        </Tip>
      </td>
      {usage && (
        <td className="c-usage">
          <NodeUsageCell nodeRef={ref} />
        </td>
      )}
      {tags && (
        <td className="c-tags">
          <span className="chips nowrap">
            {nodeTags.slice(0, shownTags).map((t) => (
              <span key={t} className="chip tag">
                {t}
              </span>
            ))}
            {nodeTags.length > shownTags && (
              <Tip text={nodeTags.slice(shownTags).join(', ')} className="chip">
                +{nodeTags.length - shownTags}
              </Tip>
            )}
            {nr && (
              <button
                type="button"
                className="btn ghost icon small"
                aria-label={`Edit tags of ${n.name}`}
                disabled={!manage}
                title={manage ? 'Edit tags' : notAllowed('manage', 'node')}
                onClick={() => setTagging(true)}
              >
                <PencilIcon size={13} />
              </button>
            )}
          </span>
        </td>
      )}
      <td className="c-act">
        <div className="actions end nowrap">
          <Link href={href} className="btn small">
            Open
          </Link>
          {notPrepared && !canPrepare && <NeedsUpgrade node={n} feature="prepare" onStarted={onChanged} />}
          {notPrepared &&
            canPrepare &&
            manage &&
            !busy &&
            (def ? (
              <button
                type="button"
                className="btn small primary"
                disabled={prep.sending}
                onClick={() => void prep.start({ engine: { id: def.id }, images: n.images?.length ? missing : [...KINDS] })}
              >
                {prep.sending ? 'Starting…' : 'Prepare'}
              </button>
            ) : (
              <Link href={href} className="btn small primary">
                Prepare
              </Link>
            ))}
          {offerUpgrade && <NodeUpgradeButton node={n} small iconOnly={level >= NODE_SQUEEZE.upgradeText} onStarted={onChanged} />}
          {nr && !n.online && (
            <button
              type="button"
              className="btn small ghost danger-text"
              aria-label={`Remove ${n.name}`}
              disabled={!manage}
              title={manage ? undefined : notAllowed('manage', 'node')}
              onClick={() => setForget(true)}
            >
              Remove
            </button>
          )}
        </div>
        {nr && (
          <>
            <Dialog open={tagging} title={`Tags of ${n.name}`} onClose={() => setTagging(false)}>
              <TagEditor
                label={`Tags of ${n.name}`}
                tags={nodeTags}
                editing
                onSave={async (next) => {
                  await nr.relay.updateNode(nr.team, n.id, { tags: next })
                  onChanged()
                  setTagging(false)
                }}
              />
            </Dialog>
            <ConfirmDialog
              open={forget}
              title="Remove node"
              confirmLabel="Remove node"
              danger
              onClose={() => setForget(false)}
              onConfirm={async () => {
                await nr.relay.forgetNode(nr.team, n.id)
                onChanged()
                await reloadMe().catch(() => {})
              }}
            >
              <p>
                Remove <strong>{n.name}</strong> from this team? Its link stops working. Its dens stay on the machine
                until the owner of the machine deletes them there, for example with <code>knoll link rm</code>.
              </p>
            </ConfirmDialog>
          </>
        )}
      </td>
    </tr>
  )
}

function PairingDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { me, relay } = useApp()
  const team = me.team!
  const atLimit = plansOn(team) && team.plan.max_nodes > 0 && team.usage.nodes >= team.plan.max_nodes
  const [code, setCode] = useState<Pairing | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const relayUrl = relay?.relayUrl ?? window.location.origin

  const create = async () => {
    setBusy(true)
    setError(null)
    try {
      setCode(await relay!.createPairing(team.id))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog
      open={open}
      title={`Add a node to ${team.name}`}
      onClose={() => {
        setCode(null)
        setError(null)
        onClose()
      }}
    >
      <div className="stack">
        {atLimit && (
          <div className="callout warn" role="note">
            The plan of this team allows {team.plan.max_nodes} nodes and the team has {team.usage.nodes}. Remove a node or
            add seats first, or the relay refuses the new one.
          </div>
        )}
        <ol className="steps">
          <li>Install Knoll on the machine.</li>
          <li>Create a pairing code here. The code works once, for 15 minutes.</li>
          <li>
            On the new node, open Knoll, go to <strong>Links → Add a link → Pairing code</strong>, and enter the relay URL
            and the code. Or run the command below.
          </li>
        </ol>
        <div className="field">
          <span className="label">Relay URL</span>
          <CopyField value={relayUrl} label="Relay URL" />
        </div>
        {code ? (
          <>
            <PairingCode pairing={code} />
            <CopyField value={`knoll link add --relay ${relayUrl} --code ${code.code}`} label="Command" />
          </>
        ) : null}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn primary" disabled={busy} onClick={() => void create()}>
            {busy ? 'Creating…' : code ? 'New code' : 'Create pairing code'}
          </button>
        </div>
      </div>
    </Dialog>
  )
}
