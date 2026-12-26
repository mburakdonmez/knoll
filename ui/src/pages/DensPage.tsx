import { createContext, useContext, useId, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import type { Den, DenEntry, DenState, NodeSummary, User } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { DeleteDenDialog } from '../components/DeleteDenDialog'
import { ErrorNote } from '../components/ErrorNote'
import { BoxIcon, BuiltinIcon, ContainerIcon, CpuIcon, DesktopIcon, KindIcon, MemoryIcon, PlayIcon, ShieldIcon, StopIcon, TrashIcon } from '../components/Icons'
import { StateBadge } from '../components/StateBadge'
import { PortsBadge } from '../components/PortsBadge'
import { TemporaryBadge } from '../components/TemporaryBadge'
import { Tip } from '../components/Tip'
import { MiniProgress } from '../components/engine/MiniProgress'
import { DenUsageCell } from '../components/metrics/DenUsageCell'
import { HubUsageContext, useHubUsage } from '../hooks/useHubUsage'
import { usePoll } from '../hooks/usePoll'
import { can, notAllowed } from '../lib/allowed'
import {
  denHref,
  filtersQuery,
  GROUP_BY,
  groupDens,
  matches,
  nodePlace,
  parseFilters,
  placeOf,
  type DenFilters,
  type DenGroup,
  capName,
  startable,
  stateLabel,
  denStateLabel,
  type GroupBy,
} from '../lib/dens'
import { denResources, initials, isolationName, relativeTime, shortAge, shortMemory } from '../lib/format'
import { engineName } from '../lib/images'
import { nodeHref } from '../lib/nodes'
import { useSqueeze } from '../lib/squeeze'
import { CreateDenDialog } from './CreateDenDialog'

const STATES: DenState[] = ['running', 'creating', 'stopped', 'error']
const GROUP_LABEL: Record<GroupBy, string> = { none: 'None', node: 'Node', team: 'Team' }
/** The squeeze level of the den table (lib/squeeze), in order: 1 id, 2 state text, 3 runtime text, 4 usage labels, 5 full node name. */
const SqueezeContext = createContext(0)


/** Every den of every node the user can see, in one table. */
export function DensPage() {
  const { client, me } = useApp()
  const search = useSearch()
  const [, navigate] = useLocation()
  const filters = parseFilters(search)
  const setFilters = (next: Partial<DenFilters>) => {
    const q = filtersQuery({ ...filters, ...next })
    navigate(q ? `/dens?${q}` : '/dens', { replace: true })
  }
  const [fast, setFast] = useState(false)
  const list = usePoll(
    async (signal) => {
      const l = await client.allDens(undefined, signal)
      setFast(l.dens.some((e) => e.den.state === 'creating'))
      return l
    },
    fast ? 1500 : 5000,
    `dens:${me.team?.id ?? ''}`,
  )
  const nodes = usePoll((signal) => client.nodes(signal), 10_000, `nodes:${me.team?.id ?? ''}`)
  // ?new=1 opens the create dialog (links from the notch view and the CLI).
  const [creating, setCreating] = useState(() => new URLSearchParams(search).get('new') === '1')

  const entries = useMemo(() => list.data?.dens ?? [], [list.data])
  const errors = useMemo(() => list.data?.errors ?? [], [list.data])
  const nodeList = useMemo(() => nodes.data ?? [], [nodes.data])
  const nodeOf = (ref: string) => nodeList.find((n) => (n.ref || n.id) === ref)
  const shown = entries.filter((e) => matches(e, filters))
  const shownErrors = errors.filter((x) => {
    const n = nodeOf(x.node_ref)
    return (!filters.node || x.node_ref === filters.node) && (!filters.team || (n && nodePlace(n).key) === filters.team)
  })
  const groups = groupDens(shown, shownErrors, filters.group, nodeOf)
  const filtered = !!(filters.q || filters.node || filters.team || filters.state || filters.kind || filters.tag)
  const mayCreate = nodeList.some((n) => can(n.allowed, 'create'))

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Dens</h1>
          <p className="muted">
            {entries.length} {entries.length === 1 ? 'den' : 'dens'} ·{' '}
            {entries.filter((e) => e.den.state === 'running').length} running
          </p>
        </div>
        <button
          type="button"
          className="btn primary"
          disabled={!mayCreate}
          title={mayCreate ? undefined : 'No node lets you create dens.'}
          onClick={() => setCreating(true)}
        >
          New den
        </button>
      </div>

      <Filters filters={filters} onChange={setFilters} entries={entries} nodes={nodeList} />

      <ErrorNote error={list.error} onRetry={list.reload} />
      {list.loading && <p className="muted">Loading dens…</p>}

      {list.data && entries.length === 0 && errors.length === 0 && (
        <div className="empty card">
          <h2>No dens yet</h2>
          <p className="muted">A den is an isolated Linux environment, with a desktop or with a shell only.</p>
          <button type="button" className="btn primary" disabled={!mayCreate} onClick={() => setCreating(true)}>
            Create a den
          </button>
        </div>
      )}
      {list.data && entries.length > 0 && shown.length === 0 && shownErrors.length === 0 && (
        <p className="muted" role="status">
          No den matches.{' '}
          {filtered && (
            <button type="button" className="btn link" onClick={() => setFilters({ q: '', node: '', team: '', state: '', kind: '', tag: '' })}>
              Clear the filters
            </button>
          )}
        </p>
      )}
      {(shown.length > 0 || shownErrors.length > 0) && (
        <DenTable groups={groups} onChanged={list.reload} teams={filters.group !== 'team' && new Set(entries.map((e) => placeOf(e).key)).size > 1} />
      )}

      <CreateDenDialog
        open={creating}
        nodes={nodeList}
        initialRef={filters.node || undefined}
        onClose={() => {
          setCreating(false)
          if (new URLSearchParams(search).has('new')) setFilters({})
        }}
        onCreated={() => list.reload()}
      />
    </div>
  )
}

function Filters({
  filters,
  onChange,
  entries,
  nodes,
}: {
  filters: DenFilters
  onChange: (f: Partial<DenFilters>) => void
  entries: DenEntry[]
  nodes: NodeSummary[]
}) {
  const id = useId()
  const places = new Map<string, string>()
  for (const n of nodes) {
    const p = nodePlace(n)
    places.set(p.key, p.detail ? `${p.label} (${p.detail})` : p.label)
  }
  for (const e of entries) {
    const p = placeOf(e)
    if (!places.has(p.key)) places.set(p.key, p.detail ? `${p.label} (${p.detail})` : p.label)
  }
  const tags = [...new Set(entries.flatMap((e) => e.den.tags ?? []))].sort()
  const nodeOptions = nodes.length
    ? nodes.map((n) => ({ ref: n.ref || n.id, name: n.name, place: nodePlace(n).label }))
    : [...new Map(entries.map((e) => [e.node_ref, { ref: e.node_ref, name: e.node_name, place: placeOf(e).label }])).values()]
  const select = (label: string, key: keyof DenFilters, all: string, options: [string, string][]) => (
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
    <div className="toolbar table-filters" role="search" aria-label="Filter dens">
      <input
        type="search"
        className="filter-search"
        aria-label="Search dens"
        placeholder="Search name, node, team, tag"
        value={filters.q}
        onChange={(e) => onChange({ q: e.target.value })}
      />
      {select(
        'Node',
        'node',
        'All nodes',
        nodeOptions.map((n) => [n.ref, places.size > 1 ? `${n.name} · ${n.place}` : n.name]),
      )}
      {places.size > 1 && select('Team', 'team', 'All teams', [...places.entries()])}
      {select('State', 'state', 'Any state', STATES.map((s) => [s, s[0].toUpperCase() + s.slice(1)]))}
      {select('Kind', 'kind', 'Any kind', [
        ['desktop', 'Desktop'],
        ['shell', 'Shell'],
      ])}
      {tags.length > 0 && select('Tag', 'tag', 'Any tag', tags.map((t) => [t, t]))}
      <span className="spacer" />
      <div className="toolbar-group">
        <span className="muted small" id={`${id}-group`}>
          Group
        </span>
        <div className="segmented compact" role="radiogroup" aria-labelledby={`${id}-group`}>
          {GROUP_BY.filter((g) => g !== 'team' || places.size > 1).map((g) => (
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
    </div>
  )
}

/**
 * The den table; one body per group, one line per den. Icons with
 * tooltips keep it narrow. `teams` shows the team after each node name.
 */
export function DenTable({ groups, onChanged, teams }: { groups: DenGroup[]; onChanged: () => void; teams: boolean }) {
  const { client, reloadMe, me } = useApp()
  const [busy, setBusy] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [deleting, setDeleting] = useState<DenEntry | null>(null)
  // A stop of a den with delete_on_stop deletes it: it asks first.
  const [stopping, setStopping] = useState<DenEntry | null>(null)
  const usage = useHubUsage()
  const tags = groups.some((g) => g.dens.some((e) => (e.den.tags?.length ?? 0) > 0))
  const columns = (tags ? 9 : 8) + (usage.enabled ? 1 : 0)
  const wrap = useRef<HTMLDivElement>(null)
  const table = useRef<HTMLTableElement>(null)
  // The text in the rows: when it changes, the squeeze starts again at level 0.
  const content = [
    teams,
    usage.enabled,
    ...groups.flatMap((g) => [
      g.key,
      ...g.dens.map((e) =>
        [e.node_name, e.den.name, denStateLabel(e.den), e.den.isolation, e.den.ports?.length, e.den.tags?.join(), e.den.delete_on_stop].join(),
      ),
    ]),
  ].join('|')
  const squeeze = useSqueeze(wrap, table, content)

  // Dens whose start the user ended with Stop: the node then refuses the start, and nobody needs this error.
  const ended = useRef(new Set<string>())

  /** Starts a den; false when it fails (the error shows above the table). Stop and Delete stay possible: they end it. */
  const start = async (e: DenEntry): Promise<boolean> => {
    const key = e.node_ref + e.den.id
    ended.current.delete(key)
    setError(null)
    try {
      await client.startDen(e.node_ref, e.den.id)
      onChanged()
      return true
    } catch (err) {
      if (!ended.current.has(key)) setError(err)
      return false
    }
  }

  /** Stops a den; false when it fails (the error shows above the table). */
  const stop = async (e: DenEntry): Promise<boolean> => {
    const key = e.node_ref + e.den.id
    ended.current.add(key)
    setBusy(key)
    setError(null)
    try {
      await client.stopDen(e.node_ref, e.den.id)
      onChanged()
      return true
    } catch (err) {
      ended.current.delete(key)
      setError(err)
      return false
    } finally {
      setBusy(null)
    }
  }

  return (
    <HubUsageContext value={usage}>
      <ErrorNote error={error} />
      <div ref={wrap} className="table-wrap card flush compact-wrap" data-scroll={squeeze.scroll || undefined}>
        <SqueezeContext value={squeeze.level}>
        <table ref={table} className="table compact-table den-table" data-squeeze={squeeze.level}>
          <caption className="sr-only">Dens</caption>
          <thead>
            <tr>
              <th scope="col" className="c-name">
                Name
              </th>
              <th scope="col" className="c-state">
                State
              </th>
              <th scope="col" className="c-node">
                Node
              </th>
              <th scope="col" className="c-runtime">
                Runtime
              </th>
              <th scope="col" className="c-res">
                Resources
              </th>
              {usage.enabled && (
                <th scope="col" className="c-usage">
                  Usage
                </th>
              )}
              {tags && (
                <th scope="col" className="c-tags">
                  Tags
                </th>
              )}
              <th scope="col" className="c-by">
                <abbr title="Created by">By</abbr>
              </th>
              <th scope="col" className="c-age">
                Age
              </th>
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
                    {g.detail && <span className="muted small"> · {g.detail}</span>}
                    <span className="muted small"> · {g.dens.length}</span>
                  </th>
                </tr>
              )}
              {g.dens.map((e) => (
                <Row
                  key={e.node_ref + e.den.id}
                  e={e}
                  teams={teams}
                  tags={tags}
                  me={me.user}
                  busy={busy === e.node_ref + e.den.id}
                  onStart={() => start(e)}
                  onStop={async () => {
                    if (!e.den.delete_on_stop) return stop(e)
                    setStopping(e)
                    return false
                  }}
                  onDelete={() => setDeleting(e)}
                />
              ))}
              {g.errors.map((x) => (
                <tr key={`err:${x.node_ref}`} className="error-row" data-testid="node-error">
                  <td colSpan={columns}>
                    <span className="badge state-error">
                      <span className="badge-dot" aria-hidden="true" />
                      {x.listed ? 'Not valid' : 'Unreachable'}
                    </span>{' '}
                    <Link href={x.profile ? '/profiles' : `/nodes/${encodeURIComponent(x.node_ref)}`} className="strong">
                      {x.node_name}
                    </Link>{' '}
                    <span className="muted small">{x.error}</span>
                  </td>
                </tr>
              ))}
            </tbody>
          ))}
        </table>
        </SqueezeContext>
      </div>
      <ConfirmDialog
        open={stopping !== null}
        title="Stop and delete den"
        confirmLabel="Stop and delete"
        danger
        onClose={() => setStopping(null)}
        onConfirm={async () => {
          const e = stopping!
          await client.stopDen(e.node_ref, e.den.id)
          onChanged()
          void reloadMe().catch(() => {})
        }}
      >
        <p>
          <strong>{stopping?.den.name}</strong> is deleted when it stops (Delete when stopped). Its container and all
          files in it are removed. You cannot undo this.
        </p>
      </ConfirmDialog>
      <DeleteDenDialog
        open={deleting !== null}
        nodeId={deleting?.node_ref ?? ''}
        den={deleting?.den}
        nodeName={deleting?.node_name}
        onClose={() => setDeleting(null)}
        onDeleted={() => {
          setError(null) // also the error of a start that the delete ended
          onChanged()
          void reloadMe().catch(() => {})
        }}
      />
    </HubUsageContext>
  )
}

interface RowProps {
  e: DenEntry
  teams: boolean
  tags: boolean
  me?: User
  busy: boolean
  onStart: () => Promise<boolean>
  onStop: () => Promise<boolean>
  onDelete: () => void
}

/** "Built-in runtime" or "Docker runtime": the engine part of the Runtime tooltip. */
function runtimeLabel(engine: string): string {
  if (engine === 'builtin') return 'Built-in runtime'
  if (engine === 'docker') return 'Docker runtime'
  return `${engineName(engine)} runtime`
}

function Row({ e, teams, tags, me, busy, onStart, onStop, onDelete }: RowProps) {
  const b = e.den
  const usageOn = !!useContext(HubUsageContext)?.enabled
  const level = useContext(SqueezeContext)
  const href = denHref(e.node_ref, b.id)
  const mayUse = can(b.allowed, 'use')
  const mayDelete = can(b.allowed, 'delete')
  const place = placeOf(e)
  const kind = b.kind === 'desktop' ? 'Desktop' : 'Shell'
  const creator = b.created_by
  const mine = !!creator && !!me && (creator.id === me.id || creator.email === me.email)
  const who = creator ? (mine ? `you (${creator.email})` : creator.name ? `${creator.name} (${creator.email})` : creator.email) : ''
  const age = shortAge(b.created_at)
  const created = b.created_at ? new Date(b.created_at).toLocaleString() : ''
  const isolation = isolationName(b.isolation)
  const team = place.key === 'local' ? '' : [place.label, place.detail].filter(Boolean).join(' · ')
  const { cpus: cpu, memory_mb: mem } = b.resources
  const shown = capName(b.name)
  const cut = shown !== b.name
  const details = [`ID ${b.id}`, who && `Created by ${who}`, created && `Created ${created}`].filter(Boolean).join('\n')
  const link = (
    <Link href={href} className="strong row-name" aria-label={cut ? b.name : undefined} title={cut ? undefined : details}>
      {shown}
    </Link>
  )
  const nodeLink = (
    <Link href={nodeHref({ ref: e.node_ref, id: e.node_id })} className="node-link">
      {e.node_name}
    </Link>
  )
  const nodeTip = [level >= 5 ? e.node_name : '', team && `Team ${team}`].filter(Boolean).join('\n')
  return (
    <tr className="item" data-testid="den-row">
      <td className="c-name">
        <span className="name-line">
          <Tip text={`${kind} den`} className="kind-icon">
            <KindIcon kind={b.kind} />
            <span className="sr-only">{kind}</span>
          </Tip>
          {cut ? (
            <Tip text={`${b.name}\n${details}`} focusable={false} className="name-tip">
              {link}
            </Tip>
          ) : (
            link
          )}
          {level < 1 && b.id !== b.name && <span className="row-id muted small mono">{b.id}</span>}
        </span>
      </td>
      <td className="c-state">
        <span className="name-line">
          <PowerChip b={b} mayUse={mayUse} iconOnly={level >= 2} onStart={onStart} onStop={onStop} />
          <PortsBadge nodeRef={e.node_ref} den={b} />
          {b.clone?.role === 'source' && (
            <Tip text="A clone job copies this den now" className="chip copying-chip">
              Copying
            </Tip>
          )}
          <TemporaryBadge on={b.delete_on_stop} />
          {b.state === 'creating' && b.progress && <MiniProgress label={`Creating ${b.name}`} progress={b.progress} />}
        </span>
      </td>
      <td className="c-node">
        <span className="name-line">
          {nodeTip ? (
            <Tip text={nodeTip} focusable={false} className="node-tip">
              {nodeLink}
            </Tip>
          ) : (
            nodeLink
          )}
          {level < 5 && teams && team && <span className="muted small team-name">{place.label}</span>}
        </span>
      </td>
      <td className="c-runtime">
        <Tip text={`${runtimeLabel(b.engine)} · ${isolation}`} className="name-line">
          {b.engine === 'builtin' ? <BuiltinIcon /> : <ContainerIcon />}
          {b.isolation === 'runsc' ? <ShieldIcon /> : <BoxIcon />}
          {level < 3 && <span className="small runtime-text">{b.isolation === 'runsc' ? 'gVisor' : b.isolation}</span>}
          <span className="sr-only">
            {runtimeLabel(b.engine)}, {isolation}
          </span>
        </Tip>
      </td>
      <td className="c-res">
        <span className="name-line">
          <Tip text={denResources(b.resources)} className="name-line small">
            {cpu || mem ? (
              <>
                <CpuIcon size={14} />
                <span aria-hidden="true">{cpu || '–'}</span>
                <MemoryIcon size={14} />
                <span aria-hidden="true">{mem ? shortMemory(mem) : '–'}</span>
              </>
            ) : (
              <span aria-hidden="true">—</span>
            )}
            <span className="sr-only">{denResources(b.resources)}</span>
          </Tip>
          {b.display && (
            <Tip text={`Display ${b.display.width}×${b.display.height}`} className="muted">
              <DesktopIcon size={14} />
              <span className="sr-only">
                Display {b.display.width}×{b.display.height}
              </span>
            </Tip>
          )}
        </span>
      </td>
      {usageOn && (
        <td className="c-usage">
          <DenUsageCell nodeRef={e.node_ref} denId={b.id} labels={level < 4} />
        </td>
      )}
      {tags && (
        <td className="c-tags">
          {b.tags?.length ? (
            <span className="chips nowrap">
              {b.tags.slice(0, 2).map((t) => (
                <span key={t} className="chip tag">
                  {t}
                </span>
              ))}
              {b.tags.length > 2 && (
                <Tip text={b.tags.slice(2).join(', ')} className="chip">
                  +{b.tags.length - 2}
                </Tip>
              )}
            </span>
          ) : null}
        </td>
      )}
      <td className="c-by">
        {creator ? (
          <Tip text={`Created by ${who}`}>
            <span className={mine ? 'avatar mine' : 'avatar'} aria-hidden="true">
              {mine ? 'you' : initials(creator.name, creator.email)}
            </span>
            <span className="sr-only">Created by {who}</span>
          </Tip>
        ) : (
          <span className="muted">
            <span aria-hidden="true">—</span>
            <span className="sr-only">No creator</span>
          </span>
        )}
      </td>
      <td className="c-age">
        {age ? (
          <Tip text={`Created ${created} (${relativeTime(b.created_at)})`} className="small muted">
            {age}
          </Tip>
        ) : (
          <span className="muted">—</span>
        )}
      </td>
      <td className="c-act">
        <div className="actions end nowrap">
          <Link href={href} className="btn small">
            Open
          </Link>
          <Tip text={mayDelete ? 'Delete' : notAllowed('delete', 'den')} focusable={!mayDelete}>
            <button
              type="button"
              className="btn small icon ghost trash-btn"
              aria-label={`Delete ${b.name}`}
              disabled={busy || !mayDelete}
              onClick={onDelete}
            >
              <TrashIcon size={15} />
            </button>
          </Tip>
        </div>
      </td>
    </tr>
  )
}

interface Pending {
  label: 'Starting' | 'Stopping'
  /** The state at the click; the chip shows `label` until the state changes. */
  from: DenState
}

/**
 * The state chip of a row, with its start and stop buttons inside it. After a click it shows "Starting" or "Stopping"
 * until the next poll gives a new state. "Starting" keeps the stop button: a stop ends the start. Creating shows a spinner and no button. `iconOnly` moves the state text
 * into the tooltip (and keeps it for screen readers).
 */
function PowerChip({
  b,
  mayUse,
  iconOnly: icons,
  onStart,
  onStop,
}: {
  b: Den
  mayUse: boolean
  iconOnly: boolean
  onStart: () => Promise<boolean>
  onStop: () => Promise<boolean>
}) {
  const [pending, setPending] = useState<Pending | null>(null)
  // Clear the optimistic label as soon as the den leaves the state of the click.
  if (pending && pending.from !== b.state) setPending(null)

  const error = b.state === 'error' || b.state === 'stopped' ? b.error : undefined // stopped: its engine is away, silent or another one
  // Nothing else in the row tells it, so this text stays also where the other states are icons.
  const iconOnly = icons && !b.engine_other
  const state = denStateLabel(b)
  /** The tooltip text: the state name when the chip shows the icon only, then the other lines. */
  const tip = (label: string, ...lines: (string | undefined)[]) => [iconOnly ? label : '', ...lines].filter(Boolean).join('\n')
  const run = async (label: Pending['label'], fn: () => Promise<boolean>) => {
    const mine: Pending = { label, from: b.state }
    setPending(mine)
    const ok = await fn()
    // A stop that ended a start changes no state. A newer click keeps its label.
    if (!ok || (label === 'Stopping' && mine.from === 'stopped')) setPending((p) => (p === mine ? null : p))
  }
  const stopButton = (
    <Tip text="Stop" focusable={false} className="chip-action-tip">
      <button type="button" className="chip-action" aria-label={`Stop ${b.name}`} onClick={() => void run('Stopping', onStop)}>
        <StopIcon size={10} />
      </button>
    </Tip>
  )
  if (pending || b.state === 'creating') {
    const label = pending?.label ?? stateLabel('creating')
    const badge = (
      <StateBadge state="creating" label={label} spin iconOnly={iconOnly}>
        {pending?.label === 'Starting' && stopButton}
      </StateBadge>
    )
    const text = tip(label, error)
    return text ? <Tip text={text}>{badge}</Tip> : badge
  }

  if (!mayUse) {
    return (
      <Tip text={tip(state, error, notAllowed('use', 'den'))}>
        <StateBadge state={b.state} label={state} iconOnly={iconOnly} />
      </Tip>
    )
  }

  const badge = (
    <StateBadge state={b.state} label={state} iconOnly={iconOnly}>
      {startable(b) && (
        <Tip text="Start" focusable={false} className="chip-action-tip">
          <button type="button" className="chip-action" aria-label={`Start ${b.name}`} onClick={() => void run('Starting', onStart)}>
            <PlayIcon size={10} />
          </button>
        </Tip>
      )}
      {b.state !== 'stopped' && stopButton}
    </StateBadge>
  )
  const text = tip(state, error)
  return text ? (
    <Tip text={text} focusable={false}>
      {badge}
    </Tip>
  ) : (
    badge
  )
}
