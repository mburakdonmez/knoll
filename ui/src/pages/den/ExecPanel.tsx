import { useState, type FormEvent } from 'react'
import type { ExecResult } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'

interface Run {
  id: number
  command: string
  result: ExecResult
}

const MAX_RUNS = 20

export function ExecPanel({ nodeId, denId }: { nodeId: string; denId: string }) {
  const { client } = useApp()
  const [command, setCommand] = useState('')
  const [workdir, setWorkdir] = useState('')
  const [user, setUser] = useState('')
  const [timeout, setTimeoutSec] = useState('60')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [runs, setRuns] = useState<Run[]>([])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const shell = command.trim()
    if (!shell) return
    setBusy(true)
    setError(null)
    try {
      const result = await client.exec(nodeId, denId, {
        shell,
        workdir: workdir.trim() || undefined,
        user: user.trim() || undefined,
        timeout_sec: Number(timeout) || undefined,
      })
      setRuns((r) => [{ id: Date.now(), command: shell, result }, ...r].slice(0, MAX_RUNS))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack">
      <form className="card stack" onSubmit={(e) => void submit(e)}>
        <label className="field">
          <span className="label">Command</span>
          <input
            className="mono"
            value={command}
            onChange={(e) => setCommand(e.target.value)}
            placeholder="ls -la ~"
            spellCheck={false}
            autoComplete="off"
            aria-describedby="exec-help"
          />
          <span id="exec-help" className="help">
            Runs with <code>/bin/bash -lc</code>. Use the Terminal tab for interactive programs.
          </span>
        </label>
        <div className="row">
          <label className="field">
            <span className="label">Working folder</span>
            <input className="mono" value={workdir} onChange={(e) => setWorkdir(e.target.value)} placeholder="/home/knoll" />
          </label>
          <label className="field">
            <span className="label">User</span>
            <input className="mono" value={user} onChange={(e) => setUser(e.target.value)} placeholder="knoll" />
          </label>
          <label className="field">
            <span className="label">Timeout (s)</span>
            <input type="number" min={1} max={3600} value={timeout} onChange={(e) => setTimeoutSec(e.target.value)} />
          </label>
        </div>
        <div className="actions start">
          <button type="submit" className="btn primary" disabled={busy || !command.trim()}>
            {busy ? 'Running…' : 'Run'}
          </button>
        </div>
      </form>
      <ErrorNote error={error} />
      <ol className="runs" aria-label="Command results" aria-live="polite">
        {runs.map((r) => (
          <li key={r.id} className="card run">
            <div className="run-head">
              <code className="mono strong">$ {r.command}</code>
              <span className={r.result.exit_code === 0 && !r.result.timed_out ? 'badge state-running' : 'badge state-error'}>
                {r.result.timed_out ? 'timed out' : `exit ${r.result.exit_code}`}
              </span>
              <span className="muted small">{r.result.duration_ms} ms</span>
            </div>
            {r.result.stdout && <pre className="out">{r.result.stdout}</pre>}
            {r.result.stderr && <pre className="out err">{r.result.stderr}</pre>}
            {!r.result.stdout && !r.result.stderr && <p className="muted small">No output.</p>}
          </li>
        ))}
      </ol>
    </div>
  )
}
