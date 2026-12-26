import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import type { ApiClient } from '../api/client'
import { getNotchState, post, subscribeNotchState, type NotchItem, type NotchJobs } from './bridge'
import {
  DeleteIcon,
  DesktopGlyph,
  GearIcon,
  JobsIcon,
  OpenIcon,
  PlusIcon,
  RestartIcon,
  StopIcon,
  TerminalGlyph,
  WindowIcon,
} from './icons'
import { THUMB_LABEL, thumbKind } from './thumb'
import { useLocalRecordings } from './useLocalRecordings'
import { usePreviews } from './usePreviews'

const ERROR_MS = 4000

const denPath = (item: NotchItem) =>
  `/nodes/${encodeURIComponent(item.node_ref)}/dens/${encodeURIComponent(item.id)}`

const open = (path: string) => post({ type: 'open', path })

/** React keys of the rows: unique also when one den comes twice. A repeated
 * key makes React lose track of a row, and the row stays in the page for good. */
function rowKeys(items: NotchItem[]): string[] {
  const seen = new Map<string, number>()
  return items.map((item) => {
    const key = `${item.node_ref}/${item.id}`
    const n = seen.get(key) ?? 0
    seen.set(key, n + 1)
    return n === 0 ? key : `${key}#${n}`
  })
}

export function NotchApp({ client }: { client: ApiClient }) {
  const state = useSyncExternalStore(subscribeNotchState, getNotchState)
  const expanded = !!state?.expanded
  const items = state?.items ?? []
  const keys = rowKeys(items)
  // The row that asks before an action: Delete, or Stop of a den that a stop deletes.
  const [confirm, setConfirm] = useState<string | null>(null)
  const [confirmStop, setConfirmStop] = useState(false)
  const [wasExpanded, setWasExpanded] = useState(expanded)
  if (wasExpanded !== expanded) {
    setWasExpanded(expanded)
    if (!expanded) setConfirm(null)
  }
  const confirming = confirm !== null && expanded && keys.includes(confirm)
  const { urls, failed } = usePreviews(client, items, expanded && !!state?.previews)
  const localRecording = useLocalRecordings(client, expanded && items.length > 0)

  useEffect(() => post({ type: 'ready' }), [])

  // The native panel takes the keyboard only while a confirm is open.
  useEffect(() => {
    if (!confirming) return
    post({ type: 'focus', on: true })
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setConfirm(null)
    }
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('keydown', onKey)
      post({ type: 'focus', on: false })
    }
  }, [confirming])

  if (!state) return null
  // The footer keeps its place at the bottom: rows that do not fit scroll, never the footer.
  return (
    <div className="notch">
      <div className="notch-list">
        {items.length === 0 ? (
          <div className="notch-empty">No running dens</div>
        ) : (
          items.map((item, i) => (
            <Row
              key={keys[i]}
              client={client}
              item={item}
              image={urls[item.id]}
              failed={failed.has(item.id)}
              recording={!!item.recording || localRecording.has(item.id)}
              confirming={confirming && confirm === keys[i] ? (confirmStop ? 'stop' : 'delete') : null}
              onAskDelete={() => {
                setConfirmStop(false)
                setConfirm(keys[i])
              }}
              onAskStop={() => {
                setConfirmStop(true)
                setConfirm(keys[i])
              }}
              onCancel={() => setConfirm(null)}
            />
          ))
        )}
        {state.more > 0 && (
          <button type="button" className="notch-more" onClick={() => open('/dens')}>
            +{state.more} more
          </button>
        )}
      </div>
      <div className="notch-footer">
        <FooterButton label="New den" icon={<PlusIcon />} path="/dens?new=1" />
        <FooterButton label="Open Knoll" icon={<WindowIcon />} path="/" />
        <FooterButton label="Settings" icon={<GearIcon />} path="/settings" />
        <JobsButton jobs={state.jobs} />
      </div>
    </div>
  )
}

/** The Jobs button: opens the Dens page with the Jobs panel. Muted when no job runs. */
function JobsButton({ jobs }: { jobs: NotchJobs }) {
  const total = jobs.running + jobs.queued
  const summary = `Jobs: ${jobs.running} running · ${jobs.queued} queued`
  return (
    <button
      type="button"
      className={`notch-link notch-jobs${jobs.running > 0 ? ' active' : ''}`}
      aria-label={summary}
      onClick={() => open('/dens?jobs=1')}
    >
      <JobsIcon />
      <span>Jobs</span>
      <span className="notch-jobs-count">{total}</span>
    </button>
  )
}

function FooterButton({ label, icon, path }: { label: string; icon: ReactNode; path: string }) {
  return (
    <button type="button" className="notch-link" aria-label={label} onClick={() => open(path)}>
      {icon}
      <span>{label}</span>
    </button>
  )
}

interface RowProps {
  client: ApiClient
  item: NotchItem
  image: string | undefined
  /** The last screenshot fetch failed. */
  failed: boolean
  /** A recording of the den runs, on the node or on this machine. */
  recording: boolean
  /** The row asks before this action. */
  confirming: 'delete' | 'stop' | null
  onAskDelete: () => void
  /** Stop of a den with delete_on_stop: a stop deletes it. */
  onAskStop: () => void
  onCancel: () => void
}

/** The tooltip of the badge of a den with delete_on_stop. */
const TEMPORARY_TIP = 'Temporary: deleted with its files when it stops. Restart keeps it.'

function Row({ client, item, image, failed, recording, confirming, onAskDelete, onAskStop, onCancel }: RowProps) {
  const [busy, setBusy] = useState(false)
  // A restart runs, for up to some minutes. Stop and Delete stay possible: the node then ends it.
  const [starting, setStarting] = useState(false)
  const userEnded = useRef(false)
  const [error, setError] = useState<string | null>(null)
  const errorTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(() => () => clearTimeout(errorTimer.current), [])

  const run = async (action: () => Promise<unknown>, start = false) => {
    const setRuns = start ? setStarting : setBusy
    userEnded.current = !start
    setRuns(true)
    setError(null)
    clearTimeout(errorTimer.current)
    try {
      await action()
    } catch (err) {
      // After Stop or Delete, the node says that they ended the restart: the user knows it.
      if (start && userEnded.current) return
      userEnded.current = false
      setError(err instanceof Error ? err.message : String(err))
      errorTimer.current = setTimeout(() => setError(null), ERROR_MS)
    } finally {
      setRuns(false)
      post({ type: 'refresh' })
    }
  }
  const running = item.state === 'running'
  const temporary = !!item.delete_on_stop
  const stop = () => {
    onCancel()
    void run(() => client.stopDen(item.node_ref, item.id))
  }
  // A stop and a start would delete a den with delete_on_stop; its node has the restart call.
  const restart = () =>
    run(async () => {
      if (temporary) return client.restartDen(item.node_ref, item.id)
      if (running) await client.stopDen(item.node_ref, item.id)
      if (!userEnded.current) await client.startDen(item.node_ref, item.id)
    }, true)
  const remove = () => {
    onCancel()
    void run(() => client.deleteDen(item.node_ref, item.id))
  }

  const working = busy || starting
  const rowClass = `notch-row${working ? ' busy' : ''}`
  if (confirming === 'stop') {
    return (
      <div className={`${rowClass} confirm`}>
        <span className="notch-confirm-text" title={TEMPORARY_TIP}>
          {item.name} is deleted when it stops. Stop?
        </span>
        <button type="button" className="notch-btn danger" onClick={stop}>
          Stop and delete
        </button>
        <button type="button" className="notch-btn" onClick={onCancel} autoFocus>
          Cancel
        </button>
      </div>
    )
  }
  if (confirming) {
    return (
      <div className={`${rowClass} confirm`}>
        <span className="notch-confirm-text">Delete {item.name}?</span>
        <button type="button" className="notch-btn danger" onClick={remove}>
          Delete
        </button>
        <button type="button" className="notch-btn" onClick={onCancel} autoFocus>
          Cancel
        </button>
      </div>
    )
  }
  return (
    <div className={rowClass} data-tip={`${item.name} · ${item.node_name}`} onClick={() => open(denPath(item))}>
      <Thumb kind={thumbKind(item, image, failed)} image={image} />
      <span className={`notch-dot ${working ? 'spin' : dotClass(item.state)}`} aria-label={working ? 'Working' : item.state} />
      <div className="notch-text">
        <div className="notch-name">
          {item.name}
          {recording && (
            <span className="notch-rec" title="Recording">
              REC
            </span>
          )}
          {temporary && (
            <span className="notch-temp" title={TEMPORARY_TIP} aria-label="Temporary">
              TEMP
            </span>
          )}
        </div>
        {error ? (
          <div className="notch-error" title={error}>
            {error}
          </div>
        ) : (
          <div className="notch-node">{item.node_name}</div>
        )}
      </div>
      <div className="notch-actions" onClick={(e) => e.stopPropagation()}>
        <IconButton label="Open" onClick={() => open(denPath(item))}>
          <OpenIcon />
        </IconButton>
        <IconButton label="Stop" disabled={busy || !(running || starting)} onClick={temporary ? onAskStop : stop}>
          <StopIcon />
        </IconButton>
        <IconButton label="Restart" disabled={working} onClick={() => void restart()}>
          <RestartIcon />
        </IconButton>
        <IconButton label="Delete" danger disabled={busy} onClick={onAskDelete}>
          <DeleteIcon />
        </IconButton>
      </div>
    </div>
  )
}

function Thumb({ kind, image }: { kind: ReturnType<typeof thumbKind>; image: string | undefined }) {
  if (kind === 'image') {
    return (
      <div className="notch-thumb" data-thumb="image">
        <img src={image} alt="" draggable={false} />
      </div>
    )
  }
  return (
    <div className={`notch-thumb placeholder ${kind}`} data-thumb={kind} role="img" aria-label={THUMB_LABEL[kind]}>
      {kind === 'shell' ? <TerminalGlyph /> : <DesktopGlyph />}
    </div>
  )
}

function IconButton(props: {
  label: string
  danger?: boolean
  disabled?: boolean
  onClick: () => void
  children: ReactNode
}) {
  return (
    <button
      type="button"
      className={`notch-icon${props.danger ? ' danger' : ''}`}
      aria-label={props.label}
      disabled={props.disabled}
      onClick={props.onClick}
    >
      {props.children}
    </button>
  )
}

function dotClass(state: string): string {
  switch (state) {
    case 'running':
      return 'running'
    case 'creating':
    case 'starting':
    case 'stopping':
      return 'creating'
    case 'error':
      return 'error'
    default:
      return 'stopped'
  }
}
