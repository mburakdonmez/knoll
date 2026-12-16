import { useEffect, useState } from 'react'
import { listActivity } from '../../../api/activity'
import { listRecordings } from '../../../api/recording'
import type { ActivityEvent, Den, NodeSummary } from '../../../api/types'
import { useApp } from '../../../app-context'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { usePoll } from '../../../hooks/usePoll'
import { hasFeature } from '../../../lib/features'
import { dateTime } from '../../../lib/format'
import { fileName } from '../../../lib/recording'
import { displayInputs, offset, type InputKind } from './format'

interface Props {
  session: string | null
  nodeId: string
  den: Den
  node: NodeSummary | undefined
  mayManage: boolean
  onClose: () => void
  /** Opens the Recordings tab. */
  onOpenRecordings?: () => void
}

/** The entries of one terminal or display connection: input lines, replay and the input timeline. */
export function SessionView(props: Props) {
  return (
    <Dialog open={props.session !== null} title="Session" onClose={props.onClose} wide>
      {props.session && <SessionBody {...props} session={props.session} />}
    </Dialog>
  )
}

function SessionBody({ session, nodeId, den, node, mayManage, onOpenRecordings }: Props & { session: string }) {
  const { client } = useApp()
  const page = usePoll(
    (signal) => listActivity(client, nodeId, den.id, { session, detailed: mayManage, limit: 1000 }, signal),
    0,
    `activity-session:${nodeId}:${den.id}:${session}`,
  )
  const events = [...(page.data?.events ?? [])].reverse()
  const terminal = events.some((e) => e.action.startsWith('terminal.'))
  const start = events.length ? Date.parse(events[0].time) : 0
  const end = events.length ? Date.parse(events[events.length - 1].time) : 0
  const actor = events.find((e) => e.actor.label)?.actor.label

  return (
    <div className="stack activity-session">
      <ErrorNote error={page.error} onRetry={page.reload} />
      {page.loading && <p className="muted">Loading session…</p>}
      {events.length > 0 && (
        <dl className="facts wide">
          <div>
            <dt>Kind</dt>
            <dd>{terminal ? 'Terminal' : 'Display'}</dd>
          </div>
          <div>
            <dt>From</dt>
            <dd>{dateTime(events[0].time)}</dd>
          </div>
          <div>
            <dt>To</dt>
            <dd>{dateTime(events[events.length - 1].time)}</dd>
          </div>
          {actor && (
            <div>
              <dt>By</dt>
              <dd>{actor}</dd>
            </div>
          )}
        </dl>
      )}
      {!terminal && events.length > 0 && (
        <SessionRecording nodeId={nodeId} den={den} node={node} start={start} end={end} onOpen={onOpenRecordings} />
      )}
      {!page.loading &&
        (terminal ? <TerminalLines events={events} detailed={mayManage} /> : <DisplayTimeline events={events} detailed={mayManage} />)}
    </div>
  )
}

const SPEEDS = { '1x': 1, '4x': 4, instant: 0 } as const
type Speed = keyof typeof SPEEDS

/** The terminal input lines, with a replay at their real timing. */
function TerminalLines({ events, detailed }: { events: ActivityEvent[]; detailed: boolean }) {
  const lines = events.filter((e) => e.action === 'terminal.input')
  const [speed, setSpeed] = useState<Speed>('1x')
  // null: every line shows; a number: the replay shows that many lines.
  const [shown, setShown] = useState<number | null>(null)
  const playing = shown !== null && shown < lines.length
  // The wait before the next line: its real gap to the line before.
  const gap = playing && shown > 0 ? Math.max(0, Date.parse(lines[shown].time) - Date.parse(lines[shown - 1].time)) : 0

  useEffect(() => {
    if (!playing) return
    const timer = window.setTimeout(() => setShown((n) => (n === null ? n : n + 1)), SPEEDS[speed] ? gap / SPEEDS[speed] : 0)
    return () => window.clearTimeout(timer)
  }, [playing, shown, gap, speed])

  if (lines.length === 0) {
    return <p className="muted small">{detailed ? 'No terminal input in this session. Detailed mode was off.' : 'Terminal input needs manage on the den.'}</p>
  }
  const visible = shown === null ? lines : lines.slice(0, shown)
  const first = Date.parse(lines[0].time)
  return (
    <div className="stack">
      <div className="toolbar" role="toolbar" aria-label="Replay">
        <button
          type="button"
          className="btn small"
          onClick={() => (playing ? setShown(null) : setShown(speed === 'instant' ? null : 0))}
        >
          {playing ? 'Stop' : '▶ Play'}
        </button>
        <div className="segmented compact" role="radiogroup" aria-label="Replay speed">
          {(Object.keys(SPEEDS) as Speed[]).map((s) => (
            <button key={s} type="button" role="radio" aria-checked={speed === s} className={speed === s ? 'active' : ''} onClick={() => setSpeed(s)}>
              {s === 'instant' ? 'Instant' : s}
            </button>
          ))}
        </div>
        <span className="muted small">{lines.length} lines</span>
      </div>
      <ol className="activity-lines" aria-label="Terminal input">
        {visible.map((e) => (
          <li key={e.seq}>
            <time className="muted mono" dateTime={e.time} title={dateTime(e.time)}>
              {offset(Date.parse(e.time) - first)}
            </time>
            <code>{String(e.details?.text ?? e.text)}</code>
          </li>
        ))}
      </ol>
    </div>
  )
}

const KIND_LABEL: Record<InputKind, string> = { key: 'Keys', click: 'Clicks', release: 'Releases', move: 'Moves', scroll: 'Scrolls' }
const LIST_CAP = 300

/** The display input on a time axis and as a list. */
function DisplayTimeline({ events, detailed }: { events: ActivityEvent[]; detailed: boolean }) {
  const inputs = displayInputs(events)
  const [all, setAll] = useState(false)
  if (inputs.length === 0) {
    return <p className="muted small">{detailed ? 'No display input in this session. Detailed mode was off.' : 'Display input needs manage on the den.'}</p>
  }
  const first = inputs[0].at
  const span = Math.max(1, inputs[inputs.length - 1].at - first)
  const counts = new Map<InputKind, number>()
  for (const i of inputs) counts.set(i.kind, (counts.get(i.kind) ?? 0) + 1)
  const listed = all ? inputs : inputs.slice(0, LIST_CAP)
  return (
    <div className="stack">
      <div className="chips" aria-label="Input counts">
        {[...counts].map(([k, n]) => (
          <span key={k} className={`chip activity-kind k-${k}`}>
            {KIND_LABEL[k]} {n}
          </span>
        ))}
      </div>
      <div className="activity-axis" role="img" aria-label={`Display input over ${offset(span)}`}>
        {inputs.map((i, n) => (
          <span key={n} className={`k-${i.kind}`} style={{ left: `${((i.at - first) / span) * 100}%` }} title={`${offset(i.at - first)} ${i.text}`} />
        ))}
      </div>
      <div className="activity-axis-scale muted small">
        <span>{offset(0)}</span>
        <span>{offset(span)}</span>
      </div>
      <ol className="activity-lines" aria-label="Display input">
        {listed.map((i, n) => (
          <li key={n}>
            <time className="muted mono" title={dateTime(new Date(i.at).toISOString())}>
              {offset(i.at - first)}
            </time>
            <span className={`activity-kind-dot k-${i.kind}`} aria-hidden="true" />
            <span>{i.text}</span>
          </li>
        ))}
      </ol>
      {!all && inputs.length > LIST_CAP && (
        <button type="button" className="btn small" onClick={() => setAll(true)}>
          Show all {inputs.length}
        </button>
      )}
    </div>
  )
}

/** A link to a node recording that covers the session time. */
function SessionRecording(props: { nodeId: string; den: Den; node: NodeSummary | undefined; start: number; end: number; onOpen?: () => void }) {
  const { nodeId, den, node, start, end, onOpen } = props
  const { client } = useApp()
  const enabled = den.kind === 'desktop' && !!node && hasFeature(node, 'record')
  const recs = usePoll(
    async (signal) => (enabled ? listRecordings(client, nodeId, den.id, signal) : []),
    0,
    `activity-session-recs:${nodeId}:${den.id}:${enabled}`,
  )
  const rec = recs.data?.find((r) => {
    const from = Date.parse(r.started_at)
    const to = r.ended_at ? Date.parse(r.ended_at) : Infinity
    return from <= end && to >= start
  })
  if (!rec) return null
  return (
    <div className="callout ok" role="note">
      <span>
        Recording <span className="mono">{fileName(rec.path)}</span> covers this session.
      </span>
      {onOpen && (
        <button type="button" className="btn small" onClick={onOpen}>
          Open recordings
        </button>
      )}
    </div>
  )
}
