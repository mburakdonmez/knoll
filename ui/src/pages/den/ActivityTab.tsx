import { Fragment, useEffect, useId, useRef, useState, useSyncExternalStore } from 'react'
import {
  activityStatus,
  deleteActivity,
  exportActivityResponse,
  exportActivityToLocal,
  listActivity,
  saveActivitySettings,
  verifyActivity,
  type ActivityFormat,
  type ActivityQuery,
} from '../../api/activity'
import { isApiError } from '../../api/client'
import { saveDialog } from '../../api/recording'
import { ACTIVITY_GROUPS, type ActivityEvent, type ActivityGroup, type ActivityStatus, type ActivityVerify, type Den, type NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { Menu } from '../../components/Menu'
import { usePoll } from '../../hooks/usePoll'
import { notAllowed } from '../../lib/allowed'
import { hasFeature } from '../../lib/features'
import { dateTime, relativeTime } from '../../lib/format'
import { isDesktopApp } from '../../lib/shell'
import { DetailedDialog, SettingsDialog } from './activity/ActivityDialogs'
import { actorInitials, actorTitle, basicLimitText, detailedLimitText, detailRows, GROUP_LABELS, MB, megabytes, sizeLevel } from './activity/format'
import { GroupIcon } from './activity/GroupIcon'
import { SessionView } from './activity/SessionView'
import { saveDownload } from './files/download'

const PAGE = 100
/** Seconds of one follow request. */
const FOLLOW_WAIT = 25

const RANGES: Record<string, { label: string; ms: number }> = {
  '1h': { label: 'Last hour', ms: 3600_000 },
  '24h': { label: 'Last 24 hours', ms: 86_400_000 },
  '7d': { label: 'Last 7 days', ms: 7 * 86_400_000 },
}

interface Props {
  nodeId: string
  den: Den
  node: NodeSummary | undefined
  active: boolean
  mayManage: boolean
  /** Opens the Recordings tab (session view link). */
  onOpenRecordings?: () => void
}

/** The Activity tab of a den: who did what, with mode, size, export, verify and the session view. */
export function ActivityTab(props: Props) {
  const { node } = props
  if (!node) return <p className="muted">Loading activity…</p>
  if (!hasFeature(node, 'activity')) {
    return (
      <div className="callout" role="note">
        <p>The activity log needs a newer Knoll on {node.name}.</p>
        <NeedsUpgrade node={node} feature="activity" />
      </div>
    )
  }
  return <ActivityView {...props} />
}

function subscribeVisible(fn: () => void) {
  document.addEventListener('visibilitychange', fn)
  return () => document.removeEventListener('visibilitychange', fn)
}

interface ListState {
  key: string
  events: ActivityEvent[]
  before: number
  error?: unknown
}

/** New entries first, without the seqs the list has. */
function merge(newer: ActivityEvent[], older: ActivityEvent[]): ActivityEvent[] {
  const seen = new Set(older.map((e) => e.seq))
  return [...newer.filter((e) => !seen.has(e.seq)), ...older].sort((a, b) => b.seq - a.seq)
}

interface ListKey {
  node: string
  den: string
  nonce: number
  query: ActivityQuery
}

/** The list key is JSON that this file writes; effects read the query back from it. */
function parseKey(key: string): ListKey {
  const parsed: ListKey = JSON.parse(key)
  return parsed
}

function pause(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    const t = window.setTimeout(resolve, ms)
    signal.addEventListener('abort', () => {
      window.clearTimeout(t)
      resolve()
    })
  })
}

function ActivityView({ nodeId, den, node, active, mayManage, onOpenRecordings }: Props) {
  const { client } = useApp()
  const id = useId()
  const status = usePoll((signal) => activityStatus(client, nodeId, den.id, signal), active ? 15_000 : 0, `activity-status:${nodeId}:${den.id}`)

  const [actor, setActor] = useState('')
  const [groups, setGroups] = useState<ActivityGroup[]>([])
  const [qInput, setQInput] = useState('')
  const [q, setQ] = useState('')
  const [range, setRange] = useState('')
  const [since, setSince] = useState('')
  const [follow, setFollow] = useState(true)
  const [open, setOpen] = useState<Set<number>>(() => new Set())
  const [session, setSession] = useState<string | null>(null)
  const [nonce, setNonce] = useState(0)
  const visible = useSyncExternalStore(subscribeVisible, () => !document.hidden)

  // The search box applies after a short pause in typing.
  useEffect(() => {
    const t = window.setTimeout(() => setQ(qInput.trim()), 300)
    return () => window.clearTimeout(t)
  }, [qInput])

  const query: ActivityQuery = { actor, group: groups, q, since, detailed: mayManage }
  const key = JSON.stringify({ node: nodeId, den: den.id, nonce, query })
  const [list, setList] = useState<ListState>({ key: '', events: [], before: 0 })
  const latest = useRef(0)
  const loaded = list.key === key && !list.error

  useEffect(() => {
    const ctl = new AbortController()
    const { query: q } = parseKey(key)
    listActivity(client, nodeId, den.id, { ...q, limit: PAGE }, ctl.signal).then(
      (p) => {
        latest.current = p.latest
        setList({ key, events: p.events, before: p.before ?? 0 })
      },
      (error: unknown) => {
        if (!ctl.signal.aborted) setList({ key, events: [], before: 0, error })
      },
    )
    return () => ctl.abort()
  }, [client, nodeId, den.id, key])

  // Follow: long polls for newer entries while the tab shows and the page is visible.
  useEffect(() => {
    if (!follow || !active || !visible || !loaded) return
    const ctl = new AbortController()
    const { query: q } = parseKey(key)
    void (async () => {
      while (!ctl.signal.aborted) {
        const started = Date.now()
        try {
          const p = await listActivity(client, nodeId, den.id, { ...q, after: latest.current, wait: FOLLOW_WAIT }, ctl.signal)
          if (ctl.signal.aborted) return
          latest.current = Math.max(latest.current, p.latest)
          if (p.events.length > 0) setList((l) => (l.key === key ? { ...l, events: merge(p.events, l.events) } : l))
          // A node that answers at once (no wait) is not asked in a tight loop.
          else if (Date.now() - started < 1000) await pause(2000, ctl.signal)
        } catch {
          if (ctl.signal.aborted) return
          await pause(5000, ctl.signal)
        }
      }
    })()
    return () => ctl.abort()
  }, [client, nodeId, den.id, key, follow, active, visible, loaded])

  const [olderBusy, setOlderBusy] = useState(false)
  const [olderError, setOlderError] = useState<unknown>(null)
  const loadOlder = async () => {
    setOlderBusy(true)
    setOlderError(null)
    try {
      const p = await listActivity(client, nodeId, den.id, { ...query, before: list.before, limit: PAGE })
      setList((l) => (l.key === key ? { ...l, events: merge(l.events, p.events), before: p.before ?? 0 } : l))
    } catch (err) {
      setOlderError(err)
    } finally {
      setOlderBusy(false)
    }
  }

  const actors = [...new Set(list.events.map((e) => e.actor.label).filter(Boolean))].sort()
  if (actor && !actors.includes(actor)) actors.unshift(actor)
  const toggleGroup = (g: ActivityGroup) => setGroups((gs) => (gs.includes(g) ? gs.filter((x) => x !== g) : [...gs, g]))
  const toggleOpen = (seq: number) =>
    setOpen((s) => {
      const next = new Set(s)
      if (!next.delete(seq)) next.add(seq)
      return next
    })

  return (
    <div className="stack activity-tab">
      <ErrorNote error={status.error} onRetry={status.reload} />
      {status.data && (
        <LogHead
          status={status.data}
          nodeId={nodeId}
          den={den}
          mayManage={mayManage}
          onStatus={(s) => {
            status.mutate(() => s)
            status.reload()
          }}
          onDeleted={() => setNonce((n) => n + 1)}
        />
      )}

      <div className="toolbar activity-filters" role="toolbar" aria-label="Activity filters">
        <label className="inline-field">
          <span className="small">Actor</span>
          <select value={actor} onChange={(e) => setActor(e.target.value)} aria-label="Actor">
            <option value="">Everyone</option>
            {actors.map((a) => (
              <option key={a} value={a}>
                {a}
              </option>
            ))}
          </select>
        </label>
        <input
          type="search"
          className="activity-search"
          placeholder="Search"
          aria-label="Search activity"
          value={qInput}
          onChange={(e) => setQInput(e.target.value)}
        />
        <label className="inline-field">
          <span className="small">Time</span>
          <select
            value={range}
            aria-label="Time range"
            onChange={(e) => {
              const r = RANGES[e.target.value]
              setRange(e.target.value)
              setSince(r ? new Date(Date.now() - r.ms).toISOString() : '')
            }}
          >
            <option value="">Any time</option>
            {Object.entries(RANGES).map(([k, r]) => (
              <option key={k} value={k}>
                {r.label}
              </option>
            ))}
          </select>
        </label>
        <span className="spacer" />
        <label className="inline-field">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} />
          <span className="small">Follow</span>
        </label>
      </div>
      <div className="chips activity-groups" role="group" aria-label="Groups">
        {ACTIVITY_GROUPS.map((g) => (
          <button key={g} type="button" className="chip activity-group" aria-pressed={groups.includes(g)} onClick={() => toggleGroup(g)}>
            <GroupIcon group={g} size={12} /> {GROUP_LABELS[g]}
          </button>
        ))}
      </div>

      <ErrorNote error={list.key === key ? list.error : undefined} onRetry={() => setNonce((n) => n + 1)} />
      {list.key !== key && <p className="muted">Loading activity…</p>}
      {loaded && list.events.length === 0 && (
        <div className="empty card">
          <p className="muted">No entries match.</p>
        </div>
      )}
      {list.key === key && list.events.length > 0 && (
        <div className="table-wrap card flush">
          <table className="table activity-table" aria-labelledby={`${id}-cap`}>
            <caption id={`${id}-cap`} className="sr-only">
              Activity
            </caption>
            <thead>
              <tr>
                <th scope="col">Time</th>
                <th scope="col">
                  <abbr title="Actor">By</abbr>
                </th>
                <th scope="col">Action</th>
                <th scope="col">Result</th>
                <th scope="col">
                  <span className="sr-only">Details</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.events.map((e) => (
                <Fragment key={e.seq}>
                  <tr data-seq={e.seq} className={e.detailed ? 'detailed' : undefined}>
                    <td className="c-time">
                      <time dateTime={e.time} title={dateTime(e.time)}>
                        {relativeTime(e.time)}
                      </time>
                    </td>
                    <td className="c-actor">
                      <span className="avatar" title={actorTitle(e.actor)} aria-label={e.actor.label}>
                        {actorInitials(e.actor)}
                      </span>
                    </td>
                    <td className="c-text">
                      <GroupIcon group={e.group} />
                      <span className="activity-text" title={e.action}>
                        {e.text || e.action}
                      </span>
                      {e.session && (
                        <button type="button" className="link-button" onClick={() => setSession(e.session!)}>
                          Open session
                        </button>
                      )}
                    </td>
                    <td className="c-result">
                      <span className={`chip result-${e.result}`}>{e.result}</span>
                    </td>
                    <td className="c-more">
                      <button
                        type="button"
                        className="btn ghost small icon"
                        aria-expanded={open.has(e.seq)}
                        aria-label={`Details of entry ${e.seq}`}
                        onClick={() => toggleOpen(e.seq)}
                      >
                        {open.has(e.seq) ? '▾' : '▸'}
                      </button>
                    </td>
                  </tr>
                  {open.has(e.seq) && (
                    <tr className="activity-details-row">
                      <td colSpan={5}>
                        <dl className="activity-details">
                          <dt>Actor</dt>
                          <dd>{actorTitle(e.actor)}</dd>
                          <dt>Time</dt>
                          <dd>{dateTime(e.time)}</dd>
                          {detailRows(e).map(([k, v]) => (
                            <Fragment key={k}>
                              <dt>{k}</dt>
                              <dd className="mono">{v}</dd>
                            </Fragment>
                          ))}
                        </dl>
                      </td>
                    </tr>
                  )}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ErrorNote error={olderError} />
      {loaded && list.before > 0 && (
        <div className="actions start">
          <button type="button" className="btn small" disabled={olderBusy} onClick={() => void loadOlder()}>
            {olderBusy ? 'Loading…' : 'Load older'}
          </button>
        </div>
      )}

      <SessionView
        session={session}
        nodeId={nodeId}
        den={den}
        node={node}
        mayManage={mayManage}
        onClose={() => setSession(null)}
        onOpenRecordings={
          onOpenRecordings &&
          (() => {
            setSession(null)
            onOpenRecordings()
          })
        }
      />
    </div>
  )
}

/** A size bar: warn from 80 %, danger at the cap. */
function SizeBar({ label, used, capMb }: { label: string; used: number; capMb: number }) {
  const cap = capMb * MB
  const level = sizeLevel(used, cap)
  const pct = cap > 0 ? Math.min(100, (used / cap) * 100) : 0
  return (
    <div className="meter-wrap activity-size">
      <div className="meter-label small">
        <span>{label}</span>
        <span className="muted">
          {megabytes(used)} of {capMb} MB
        </span>
      </div>
      <div
        className={level === 'ok' ? 'meter' : `meter ${level}`}
        role="progressbar"
        aria-label={`${label} size`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(pct)}
      >
        <span style={{ width: `${pct}%` }} />
      </div>
    </div>
  )
}

interface HeadProps {
  status: ActivityStatus
  nodeId: string
  den: Den
  mayManage: boolean
  onStatus: (s: ActivityStatus) => void
  onDeleted: () => void
}

/** Mode switch, size bars, retention and the log actions. */
function LogHead({ status, nodeId, den, mayManage, onStatus, onDeleted }: HeadProps) {
  const { client } = useApp()
  const s = status.settings
  const detailed = s.mode === 'detailed'
  const [dialog, setDialog] = useState<'detailed' | 'basic' | 'settings' | 'delete' | null>(null)
  const [verify, setVerify] = useState<ActivityVerify | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [notice, setNotice] = useState('')

  const run = async (fn: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    try {
      await fn()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const exportLog = (format: ActivityFormat) =>
    run(async () => {
      const name = `${den.name}-activity.${format}`
      const withDetailed = mayManage
      if (isDesktopApp()) {
        // The webview cannot save a browser download: the app asks where, and its hub writes the file.
        const res = await saveDialog(client, { title: 'Export activity', default_name: name })
        if (res) {
          if (res.canceled || !res.path) return
          try {
            const saved = await exportActivityToLocal(client, { node: nodeId, den: den.id, format, detailed: withDetailed, path: res.path })
            setNotice(`Saved: ${saved.path}`)
            return
          } catch (err) {
            if (!isApiError(err, 'not_found')) throw err
          }
        }
      }
      const saved = await saveDownload(name, () => exportActivityResponse(client, nodeId, den.id, format, withDetailed))
      setNotice(saved ? `Exported ${name}.` : '')
    })

  return (
    <div className="card activity-head">
      <div className="row space-between">
        <div className="activity-mode">
          <span className="label">Mode</span>
          {mayManage ? (
            <div className="segmented compact" role="radiogroup" aria-label="Activity mode">
              <button type="button" role="radio" aria-checked={!detailed} className={detailed ? '' : 'active'} onClick={() => detailed && setDialog('basic')}>
                Basic
              </button>
              <button type="button" role="radio" aria-checked={detailed} className={detailed ? 'active' : ''} onClick={() => !detailed && setDialog('detailed')}>
                Detailed
              </button>
            </div>
          ) : (
            <span className="badge" title={notAllowed('manage', 'den')} data-testid="activity-mode">
              {detailed ? 'Detailed' : 'Basic'}
            </span>
          )}
          {detailed && status.capturing && <span className="chip warn-chip">Stores typed text</span>}
        </div>
        <div className="actions">
          <Menu label="Export" ariaLabel="Export activity">
            {(close) => (
              <>
                {(['jsonl', 'csv'] as const).map((f) => (
                  <button
                    key={f}
                    type="button"
                    className="menu-item"
                    disabled={busy}
                    onClick={() => {
                      close()
                      void exportLog(f)
                    }}
                  >
                    {f === 'jsonl' ? 'JSON Lines' : 'CSV'}
                  </button>
                ))}
              </>
            )}
          </Menu>
          <button
            type="button"
            className="btn small"
            disabled={busy}
            onClick={() => void run(async () => setVerify(await verifyActivity(client, nodeId, den.id)))}
          >
            Verify
          </button>
          <button
            type="button"
            className="btn small"
            disabled={!mayManage}
            title={mayManage ? undefined : notAllowed('manage', 'den')}
            onClick={() => setDialog('settings')}
          >
            Settings
          </button>
          <button
            type="button"
            className="btn small ghost danger-text"
            disabled={!mayManage}
            title={mayManage ? undefined : notAllowed('manage', 'den')}
            onClick={() => setDialog('delete')}
          >
            Delete log
          </button>
        </div>
      </div>

      <div className="row activity-sizes">
        <SizeBar label="Basic log" used={status.basic_bytes} capMb={s.basic_max_mb} />
        {(detailed || status.detailed_bytes > 0) && <SizeBar label="Detailed log" used={status.detailed_bytes} capMb={s.detailed_max_mb} />}
      </div>
      <p className="muted small">
        {basicLimitText(s)} {detailed && detailedLimitText(s)}
      </p>
      {status.paused && (
        <div className="callout warn" role="status">
          Detailed logging is paused. {status.paused_message || (status.paused === 'disk_low' ? 'The node disk is almost full.' : 'The detailed log reached its cap.')}
        </div>
      )}
      {status.deleted_at && (
        <p className="muted small">The den is deleted. The log stays 7 days from {dateTime(status.deleted_at)}.</p>
      )}
      {verify && (
        <div className={verify.ok ? 'callout ok' : 'callout error'} role="status" data-testid="activity-verify">
          <span>
            {verify.ok
              ? `Verify OK: ${verify.checked} entries match their hashes.`
              : `Verify failed${verify.broken_at ? ` at entry #${verify.broken_at}` : ''}. ${verify.problem ?? ''}`}
          </span>
          <button type="button" className="btn ghost icon small" aria-label="Close" onClick={() => setVerify(null)}>
            ×
          </button>
        </div>
      )}
      {notice && <p className="small">{notice}</p>}
      <ErrorNote error={error} />

      <DetailedDialog
        open={dialog === 'detailed'}
        nodeId={nodeId}
        denId={den.id}
        status={status}
        onClose={() => setDialog(null)}
        onSaved={onStatus}
      />
      <SettingsDialog
        open={dialog === 'settings'}
        nodeId={nodeId}
        denId={den.id}
        status={status}
        onClose={() => setDialog(null)}
        onSaved={onStatus}
      />
      <ConfirmDialog
        open={dialog === 'basic'}
        title="Turn off detailed mode"
        confirmLabel="Turn off"
        onClose={() => setDialog(null)}
        onConfirm={async () => onStatus(await saveActivitySettings(client, nodeId, den.id, { mode: 'basic' }))}
      >
        <p>New input is no longer stored. The detailed entries stay until retention removes them.</p>
      </ConfirmDialog>
      <ConfirmDialog
        open={dialog === 'delete'}
        title="Delete activity log"
        confirmLabel="Delete log"
        danger
        typedConfirm={den.name}
        onClose={() => setDialog(null)}
        onConfirm={async () => {
          onStatus(await deleteActivity(client, nodeId, den.id, den.name))
          onDeleted()
        }}
      >
        <p>
          Delete every entry of <strong>{den.name}</strong>? Only the entries about the log itself stay. You cannot undo this.
        </p>
      </ConfirmDialog>
    </div>
  )
}
