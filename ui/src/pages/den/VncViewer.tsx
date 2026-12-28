import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import type RFB from '@novnc/novnc'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { Dialog } from '../../components/Dialog'
import { KeyIcon } from '../../components/Icons'
import { Menu } from '../../components/Menu'
import { notAllowed } from '../../lib/allowed'
import { reconnectDelay, useDisplayPrefs, type DisplayPrefs } from '../../lib/displayPrefs'
import { ClipboardBlocked, readLocalClipboard, writeLocalClipboard } from '../../lib/localClipboard'
import { closeScreenWindow, openScreenWindow, screenPath, useScreenPoppedOut } from '../../lib/screenWindow'
import { MicrophoneControl } from './MicrophoneControl'
import { SoundControl } from './SoundControl'

type Status =
  | { kind: 'connecting' }
  | { kind: 'connected'; name: string }
  | { kind: 'reconnecting'; attempt: number; reason: string }
  | { kind: 'closed'; reason: string }

/** Below this toolbar width the toggles move into the menu. */
const NARROW_PX = 1040

const CLIP_HINT = 'The browser blocks the clipboard. Allow clipboard access for this site, or use Clipboard… in the menu.'

interface VncViewerProps {
  nodeId: string
  den: Den
  /** The caller has only "view"; the relay drops input anyway, so do not offer it. */
  forceViewOnly?: boolean
  /** The screen-only window: the toolbar shows on hover, and there is no Pop out. */
  popout?: boolean
  /** Starts a stopped den; without it the viewer only says that the den is stopped. */
  onStart?: () => void
  /** Opens the secret picker on the clipboard action; without it the toolbar has no key button. */
  onSecrets?: () => void
}

export function VncViewer({ nodeId, den, forceViewOnly = false, popout = false, onStart, onSecrets }: VncViewerProps) {
  const { client } = useApp()
  const path = screenPath(nodeId, den.id)
  const poppedOut = useScreenPoppedOut(path)
  const [popError, setPopError] = useState<string | null>(null)

  if (!popout && poppedOut) {
    return (
      <div className="vnc-frame">
        <div className="vnc-placeholder" role="status">
          <p>Shown in a separate window.</p>
          <button type="button" className="btn primary" onClick={() => void closeScreenWindow(client, path)}>
            Bring back
          </button>
        </div>
      </div>
    )
  }
  const popOut = async () => {
    setPopError(null)
    try {
      await openScreenWindow(client, nodeId, den)
    } catch (err) {
      setPopError(err instanceof Error ? err.message : String(err))
    }
  }
  return (
    <Screen
      nodeId={nodeId}
      den={den}
      forceViewOnly={forceViewOnly}
      popout={popout}
      onStart={onStart}
      onSecrets={onSecrets}
      onPopOut={popout ? undefined : () => void popOut()}
      note={popError}
    />
  )
}

interface ScreenProps extends VncViewerProps {
  onPopOut?: () => void
  note: string | null
}

function Screen({ nodeId, den, forceViewOnly = false, popout, onStart, onSecrets, onPopOut, note }: ScreenProps) {
  const { client } = useApp()
  const path = screenPath(nodeId, den.id)
  const toolbarRef = useRef<HTMLDivElement>(null)
  const screenRef = useRef<HTMLDivElement>(null)
  const rfbRef = useRef<RFB | null>(null)
  const [prefs, setPref] = useDisplayPrefs()
  const [status, setStatus] = useState<Status>({ kind: 'connecting' })
  const [conn, setConn] = useState(0)
  const [narrow, setNarrow] = useState(false)
  const [clipOpen, setClipOpen] = useState(false)
  const [remoteClip, setRemoteClip] = useState('')
  const [clipDraft, setClipDraft] = useState('')
  const [clipHint, setClipHint] = useState<string | null>(null)
  const viewOnly = forceViewOnly || prefs.viewOnly
  const running = den.state === 'running'

  const url = client.wsUrl(nodeId, den.id, 'vnc')
  const password = den.vnc_password ?? ''
  const live = useRef({ prefs, viewOnly, attempt: 0, lastLocal: '', lastRemote: '', authFailed: false })
  const retry = useRef<number | undefined>(undefined)

  useEffect(() => {
    live.current.prefs = prefs
    live.current.viewOnly = viewOnly
    const rfb = rfbRef.current
    if (!rfb) return
    rfb.scaleViewport = prefs.scale
    rfb.viewOnly = viewOnly
  }, [prefs, viewOnly])

  const toLocal = useCallback(
    (text: string) => {
      setRemoteClip(text)
      live.current.lastRemote = text
      if (!live.current.prefs.syncClipboard) return
      writeLocalClipboard(client, text).then(
        () => setClipHint(null),
        (err: unknown) => setClipHint(err instanceof ClipboardBlocked ? CLIP_HINT : `Clipboard: ${String(err)}`),
      )
    },
    [client],
  )

  useEffect(() => {
    const target = screenRef.current
    if (!target || !running) return
    let rfb: RFB | null = null
    let cancelled = false
    const credentials = { password }
    live.current.authFailed = false

    void import('@novnc/novnc')
      .then(({ default: RFBClass }) => {
        if (cancelled) return
        rfb = new RFBClass(target, url, { credentials, shared: true })
        rfbRef.current = rfb
        rfb.scaleViewport = live.current.prefs.scale
        rfb.viewOnly = live.current.viewOnly
        rfb.background = 'transparent'
        rfb.addEventListener('connect', () => {
          live.current.attempt = 0
          setStatus({ kind: 'connected', name: den.name })
        })
        rfb.addEventListener('desktopname', (e) => setStatus({ kind: 'connected', name: e.detail.name }))
        rfb.addEventListener('credentialsrequired', () => rfb?.sendCredentials(credentials))
        rfb.addEventListener('securityfailure', (e) => {
          live.current.authFailed = true
          setStatus({ kind: 'closed', reason: `The display refused the password${e.detail.reason ? `: ${e.detail.reason}` : '.'}` })
        })
        rfb.addEventListener('disconnect', (e) => {
          rfbRef.current = null
          if (cancelled || live.current.authFailed) return
          const reason = e.detail.clean ? 'The display connection closed.' : 'The display connection was lost.'
          if (!live.current.prefs.autoReconnect) {
            setStatus({ kind: 'closed', reason })
            return
          }
          const attempt = ++live.current.attempt
          setStatus({ kind: 'reconnecting', attempt, reason })
          retry.current = window.setTimeout(() => setConn((n) => n + 1), reconnectDelay(attempt))
        })
        rfb.addEventListener('clipboard', (e) => toLocal(e.detail.text))
      })
      .catch((err: unknown) => {
        if (!cancelled) setStatus({ kind: 'closed', reason: `Cannot start the viewer: ${String(err)}` })
      })

    return () => {
      cancelled = true
      window.clearTimeout(retry.current)
      rfbRef.current = null
      try {
        rfb?.disconnect()
      } catch {
        // Already disconnected.
      }
    }
  }, [url, password, den.name, conn, running, toLocal])

  // Local → den: when the view gets focus or the pointer, send a changed local clipboard.
  useEffect(() => {
    if (!prefs.syncClipboard || viewOnly) return
    const target = screenRef.current
    const send = (text: string) => {
      const l = live.current
      if (!text || text === l.lastLocal || text === l.lastRemote || !rfbRef.current) return
      l.lastLocal = text
      rfbRef.current.clipboardPasteFrom(text)
    }
    const pull = () => {
      readLocalClipboard(client).then(
        (text) => {
          setClipHint(null)
          send(text)
        },
        (err: unknown) => setClipHint(err instanceof ClipboardBlocked ? CLIP_HINT : `Clipboard: ${String(err)}`),
      )
    }
    const onPaste = (e: ClipboardEvent) => send(e.clipboardData?.getData('text/plain') ?? '')
    window.addEventListener('focus', pull)
    target?.addEventListener('pointerenter', pull)
    target?.addEventListener('focusin', pull)
    target?.addEventListener('paste', onPaste)
    return () => {
      window.removeEventListener('focus', pull)
      target?.removeEventListener('pointerenter', pull)
      target?.removeEventListener('focusin', pull)
      target?.removeEventListener('paste', onPaste)
    }
  }, [prefs.syncClipboard, viewOnly, client])

  useEffect(() => {
    const el = toolbarRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(([e]) => setNarrow(e.contentRect.width < NARROW_PX))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const reconnect = () => {
    window.clearTimeout(retry.current)
    live.current.attempt = 0
    setStatus({ kind: 'connecting' })
    setConn((n) => n + 1)
  }
  const cancelRetry = () => {
    window.clearTimeout(retry.current)
    setStatus((s) => (s.kind === 'reconnecting' ? { kind: 'closed', reason: s.reason } : s))
  }

  const toggles: { key: keyof DisplayPrefs; label: string; disabled?: boolean; title?: string }[] = [
    { key: 'scale', label: 'Scale to fit' },
    { key: 'viewOnly', label: 'View only', disabled: forceViewOnly, title: forceViewOnly ? notAllowed('use', 'den') : undefined },
    { key: 'syncClipboard', label: 'Sync clipboard' },
    { key: 'autoReconnect', label: 'Auto-reconnect' },
  ]
  const switches = (className: string): ReactNode =>
    toggles.map((t) => (
      <label key={t.key} className={className} title={t.title}>
        <input
          type="checkbox"
          role="switch"
          checked={t.key === 'viewOnly' ? viewOnly : prefs[t.key]}
          aria-checked={t.key === 'viewOnly' ? viewOnly : prefs[t.key]}
          disabled={t.disabled}
          onChange={(e) => setPref(t.key, e.target.checked)}
        />
        <span>{t.label}</span>
      </label>
    ))

  const statusText = !running
    ? 'The den is stopped.'
    : status.kind === 'connecting'
      ? 'Connecting…'
      : status.kind === 'connected'
        ? `Connected to ${status.name}`
        : status.kind === 'reconnecting'
          ? `Reconnecting… (attempt ${status.attempt})`
          : status.reason
  const dot = !running ? 'closed' : status.kind === 'reconnecting' ? 'connecting' : status.kind

  return (
    <div className={popout ? 'vnc-frame popout' : 'vnc-frame'}>
      <div ref={toolbarRef} className="toolbar vnc-toolbar" role="toolbar" aria-label="Display controls">
        <span className={`status-dot ${dot}`} aria-hidden="true" />
        <span className="small" role="status">
          {statusText}
        </span>
        {!running && onStart && (
          <button type="button" className="btn small primary" onClick={onStart}>
            Start
          </button>
        )}
        {running && status.kind === 'reconnecting' && (
          <button type="button" className="btn small" onClick={cancelRetry}>
            Cancel
          </button>
        )}
        {running && status.kind === 'closed' && (
          <button type="button" className="btn small primary" onClick={reconnect}>
            Reconnect
          </button>
        )}
        <span className="spacer" />
        {!narrow && switches('port-switch vnc-switch')}
        <SoundControl nodeId={nodeId} den={den} narrow={narrow} />
        <MicrophoneControl key={path} nodeId={nodeId} den={den} viewOnly={viewOnly} mayUse={!forceViewOnly} />
        <button
          type="button"
          className="btn small"
          disabled={status.kind !== 'connected' || viewOnly}
          onClick={() => rfbRef.current?.sendCtrlAltDel()}
        >
          Ctrl+Alt+Del
        </button>
        {onSecrets && (
          <button type="button" className="btn small icon" onClick={onSecrets} aria-label="Use a secret" title="Put a team secret in the den clipboard">
            <KeyIcon />
          </button>
        )}
        {onPopOut && (
          <button type="button" className="btn small" onClick={onPopOut} title="Open the screen in its own window">
            Pop out
          </button>
        )}
        <Menu label="More" ariaLabel="More display controls" className="vnc-menu">
          {(close) => (
            <div className="menu-list">
              {narrow && <div className="vnc-menu-switches">{switches('port-switch vnc-switch')}</div>}
              <button
                type="button"
                className="menu-item"
                onClick={() => {
                  close()
                  setClipDraft(remoteClip)
                  setClipOpen(true)
                }}
              >
                Clipboard…
              </button>
            </div>
          )}
        </Menu>
      </div>
      {(note ?? clipHint) && (
        <p className="muted small vnc-note" role="note">
          {note ?? clipHint}
        </p>
      )}
      <div
        ref={screenRef}
        className={prefs.scale ? 'vnc-screen scaled' : 'vnc-screen'}
        aria-label={`Desktop of ${den.name}`}
        role="application"
      />
      <Dialog open={clipOpen} title="Clipboard" onClose={() => setClipOpen(false)}>
        <div className="stack">
          <p className="muted small">
            Text copied in the den shows here. Edit it, then send it to the den clipboard and paste there with
            Ctrl+V.
          </p>
          <textarea
            className="mono"
            rows={8}
            value={clipDraft}
            onChange={(e) => setClipDraft(e.target.value)}
            aria-label="Clipboard text"
          />
          <div className="actions">
            <button
              type="button"
              className="btn"
              disabled={!clipDraft}
              onClick={() => void writeLocalClipboard(client, clipDraft).catch(() => setClipHint(CLIP_HINT))}
            >
              Copy to this device
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={status.kind !== 'connected' || viewOnly}
              onClick={() => {
                rfbRef.current?.clipboardPasteFrom(clipDraft)
                setClipOpen(false)
              }}
            >
              Send to den
            </button>
          </div>
        </div>
      </Dialog>
    </div>
  )
}
