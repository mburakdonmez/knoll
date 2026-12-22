import { useEffect, useRef, useState } from 'react'
import { Terminal, type ITheme } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { useApp } from '../../app-context'
import { isDark } from '../../lib/theme'

const DARK: ITheme = { background: '#14110f', foreground: '#e8e2d9', cursor: '#d9b77e', selectionBackground: '#4a3f33' }
const LIGHT: ITheme = { background: '#fbf8f3', foreground: '#2a241e', cursor: '#7a5a2e', selectionBackground: '#e3d6c2' }

type Status = 'connecting' | 'open' | 'closed'

interface Props {
  nodeId: string
  denId: string
  active: boolean
  /** Each new value puts the focus in the terminal, now and when its connection opens. Null: the focus stays. */
  focusRequest: object | null
}

export function TerminalView({ nodeId, denId, active, focusRequest }: Props) {
  const { client } = useApp()
  const focusOnOpen = useRef(false)
  const hostRef = useRef<HTMLDivElement>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const [status, setStatus] = useState<Status>('connecting')
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const host = hostRef.current
    if (!host) return
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace',
      fontSize: 13,
      scrollback: 5000,
      theme: isDark() ? DARK : LIGHT,
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(host)
    termRef.current = term
    fitRef.current = fit
    try {
      fit.fit()
    } catch {
      // Hidden host has no size yet; the resize observer fits later.
    }

    const ws = new WebSocket(client.wsUrl(nodeId, denId, 'terminal', { cols: term.cols, rows: term.rows }))
    ws.binaryType = 'arraybuffer'
    const encoder = new TextEncoder()
    const sendResize = () => {
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
    }
    ws.onopen = () => {
      setStatus('open')
      sendResize()
      if (focusOnOpen.current) term.focus()
    }
    ws.onmessage = (e: MessageEvent<ArrayBuffer | string>) => {
      term.write(typeof e.data === 'string' ? e.data : new Uint8Array(e.data))
    }
    ws.onclose = (e) => {
      setStatus('closed')
      term.write(`\r\n\x1b[2m[connection closed${e.reason ? `: ${e.reason}` : ''}]\x1b[0m\r\n`)
    }
    const dataSub = term.onData((d) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(encoder.encode(d))
    })
    const binarySub = term.onBinary((d) => {
      if (ws.readyState !== WebSocket.OPEN) return
      const buf = new Uint8Array(d.length)
      for (let i = 0; i < d.length; i++) buf[i] = d.charCodeAt(i) & 0xff
      ws.send(buf)
    })
    const resizeSub = term.onResize(sendResize)

    const observer = new ResizeObserver(() => {
      if (host.offsetWidth > 0 && host.offsetHeight > 0) fit.fit()
    })
    observer.observe(host)

    const media = window.matchMedia?.('(prefers-color-scheme: dark)')
    const themeObserver = new MutationObserver(() => {
      term.options.theme = isDark() ? DARK : LIGHT
    })
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
    const onMedia = () => {
      term.options.theme = isDark() ? DARK : LIGHT
    }
    media?.addEventListener('change', onMedia)

    return () => {
      observer.disconnect()
      themeObserver.disconnect()
      media?.removeEventListener('change', onMedia)
      dataSub.dispose()
      binarySub.dispose()
      resizeSub.dispose()
      ws.onclose = null
      ws.close()
      term.dispose()
      termRef.current = null
      fitRef.current = null
    }
  }, [client, nodeId, denId, attempt])

  useEffect(() => {
    focusOnOpen.current = active && focusRequest !== null
    if (!active) return
    try {
      fitRef.current?.fit()
    } catch {
      // Not laid out yet.
    }
    if (focusRequest) termRef.current?.focus()
  }, [active, focusRequest])

  return (
    <div className="terminal-frame">
      <div className="toolbar" role="toolbar" aria-label="Terminal controls">
        <span className={`status-dot ${status === 'open' ? 'connected' : status}`} aria-hidden="true" />
        <span className="small" role="status">
          {status === 'connecting' ? 'Connecting…' : status === 'open' ? 'Connected: bash as user knoll' : 'Disconnected'}
        </span>
        <span className="spacer" />
        {status === 'closed' && (
          <button
            type="button"
            className="btn small primary"
            onClick={() => {
              focusOnOpen.current = true
              setStatus('connecting')
              setAttempt((n) => n + 1)
            }}
          >
            Reconnect
          </button>
        )}
      </div>
      <div ref={hostRef} className="terminal-host" aria-label="Terminal" />
    </div>
  )
}
