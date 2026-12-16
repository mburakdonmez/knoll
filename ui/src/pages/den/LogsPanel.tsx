import { useEffect, useRef, useState } from 'react'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'

const TAILS = [200, 1000, 5000] as const

export function LogsPanel({ nodeId, denId, active }: { nodeId: string; denId: string; active: boolean }) {
  const { client } = useApp()
  const [tail, setTail] = useState<number>(200)
  const [follow, setFollow] = useState(true)
  const logs = usePoll(
    (signal) => client.logs(nodeId, denId, tail, signal),
    active && follow ? 3000 : 0,
    `logs:${nodeId}:${denId}:${tail}`,
  )
  const pre = useRef<HTMLPreElement>(null)

  useEffect(() => {
    const el = pre.current
    if (el && follow) el.scrollTop = el.scrollHeight
  }, [logs.data, follow])

  return (
    <div className="stack">
      <p className="muted small logs-hint">Output of the den's main process</p>
      <div className="toolbar" role="toolbar" aria-label="Log controls">
        <label className="inline-field">
          <span className="small">Lines</span>
          <select value={tail} onChange={(e) => setTail(Number(e.target.value))}>
            {TAILS.map((t) => (
              <option key={t} value={t}>
                {t}
              </option>
            ))}
          </select>
        </label>
        <label className="inline-field">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} />
          <span className="small">Follow</span>
        </label>
        <span className="spacer" />
        <button type="button" className="btn small" onClick={logs.reload}>
          Refresh
        </button>
      </div>
      <ErrorNote error={logs.error} />
      <pre ref={pre} className="log-view" tabIndex={0} aria-label="Den logs">
        {logs.loading ? 'Loading…' : logs.data || 'No log output yet.'}
      </pre>
    </div>
  )
}
