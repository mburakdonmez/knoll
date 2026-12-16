import { useState } from 'react'
import type { AgentChange, AgentHarness, AgentList } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { agentHasKnoll, agentNeedsInstall, agentOutdated } from '../lib/agents'
import { ConfirmDialog } from './ConfirmDialog'
import { ErrorNote } from './ErrorNote'
import { Section } from './Section'

function skillsChip(h: AgentHarness) {
  const s = h.skills
  if (!s) return <span className="badge">No skills support</span>
  switch (s.state) {
    case 'installed':
      return (
        <span className="badge state-running" title={s.owned ? s.dir : `${s.dir}: shared with other agents`}>
          Skills {s.installed}/{s.total} · {s.version}
          {!s.owned && ' (shared)'}
        </span>
      )
    case 'outdated':
      return <span className="badge state-creating">Skills from {s.version}</span>
    case 'partial':
      return (
        <span className="badge state-creating">
          Skills {s.installed}/{s.total}
        </span>
      )
  }
  return <span className="badge">No skills</span>
}

function mcpChip(h: AgentHarness) {
  const m = h.mcp
  if (!m) return <span className="badge">No MCP support</span>
  switch (m.state) {
    case 'installed':
      return <span className="badge state-running">MCP installed</span>
    case 'differs':
      return m.owned ? (
        <span className="badge state-creating" title={m.command}>
          MCP outdated
        </span>
      ) : (
        <span className="badge" title={m.command}>
          MCP set by you
        </span>
      )
    case 'error':
      return <span className="badge state-error">MCP file error</span>
  }
  return <span className="badge">No MCP</span>
}

function initials(name: string) {
  const parts = name.split(/\s+/).filter(Boolean)
  return (parts.length > 1 ? parts[0][0] + parts[1][0] : name.slice(0, 2)).toUpperCase()
}

/** What Remove deletes for h, and what it keeps. */
function removePlan(h: AgentHarness, all: AgentHarness[]) {
  const deletes: string[] = []
  const keeps: string[] = []
  const s = h.skills
  if (s?.paths?.length) {
    const others = all.filter((o) => o.id !== h.id && o.skills?.owned && o.skills.dir === s.dir).map((o) => o.name)
    if (others.length) keeps.push(`The skills in ${s.dir}: also set up for ${others.join(', ')}`)
    else deletes.push(...s.paths)
  }
  const m = h.mcp
  if (m && m.state !== 'none' && m.state !== 'error') {
    if (m.owned || m.state === 'installed') deletes.push(`${m.key} in ${m.file}`)
    else keeps.push(`${m.key} in ${m.file}: Knoll did not write it`)
  }
  return { deletes, keeps }
}

function changeSummary(changes: AgentChange[]) {
  const n = changes.filter((c) => c.action !== 'backup' && !c.action.startsWith('keep')).length
  return n === 0 ? 'Nothing to change.' : `${n} ${n === 1 ? 'change' : 'changes'} written.`
}

interface PanelProps {
  /** Onboarding: only the agents found, no disclosure. */
  compact?: boolean
  onChange?: (l: AgentList) => void
}

/** The AI agent harnesses of this machine, with Install, Update and Remove. */
export function AgentsPanel({ compact, onChange }: PanelProps) {
  const { client } = useApp()
  const list = usePoll((signal) => client.agents(signal), 0, 'agents')
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>(null)
  const [last, setLast] = useState('')
  const [removing, setRemoving] = useState<AgentHarness | null>(null)
  const l = list.data

  const apply = (next: AgentList) => {
    list.mutate(() => next)
    onChange?.(next)
  }
  const run = async (label: string, fn: () => Promise<{ changes: AgentChange[]; list: AgentList }>) => {
    setBusy(label)
    setError(null)
    setLast('')
    try {
      const res = await fn()
      apply(res.list)
      setLast(changeSummary(res.changes))
    } catch (err) {
      setError(err)
      list.reload()
    } finally {
      setBusy('')
    }
  }

  if (!l) return list.error ? <ErrorNote error={list.error} onRetry={list.reload} /> : <p className="muted small">Looking for AI agents…</p>

  const found = l.harnesses.filter((h) => h.found)
  const rows = compact ? found : [...found, ...l.harnesses.filter((h) => !h.found)]
  const toInstall = found.filter(agentNeedsInstall)
  const installAll = () =>
    run('all', async () => {
      const changes: AgentChange[] = []
      let next = l
      for (const h of toInstall) {
        const res = await client.installAgent(h.id)
        changes.push(...res.changes)
        next = res.list
      }
      return { changes, list: next }
    })

  return (
    <div className="stack">
      <div className="agents-toolbar">
        <span className="muted small">
          {found.length ? `${found.length} of ${l.harnesses.length} agents found on this machine.` : 'No AI agents found on this machine.'}
        </span>
        <button type="button" className="btn primary" disabled={!!busy || toInstall.length === 0} onClick={() => void installAll()}>
          {busy === 'all' ? 'Installing…' : 'Install for all found'}
        </button>
      </div>
      <ul className="agent-rows" aria-label="AI agents">
        {rows.map((h) => (
          <li key={h.id} className={h.found ? 'agent-row' : 'agent-row not-found'} aria-label={h.name}>
            <span className="agent-icon" aria-hidden="true">
              {initials(h.name)}
            </span>
            <div className="agent-main">
              <div className="agent-name">
                <strong>{h.name}</strong>
                {h.found ? (
                  <span className="badge state-running" title={h.found_at}>
                    Found
                  </span>
                ) : (
                  <span className="badge">Not found</span>
                )}
              </div>
              <div className="chips">
                {skillsChip(h)}
                {mcpChip(h)}
              </div>
              {h.mcp?.state === 'error' && <div className="small danger-text">{h.mcp.error}</div>}
              {!h.skills && <div className="muted small">This agent has no skills support: Knoll installs the MCP server only.</div>}
            </div>
            <div className="agent-actions">
              {agentOutdated(h) ? (
                <button type="button" className="btn primary" disabled={!!busy} onClick={() => void run(h.id, () => client.installAgent(h.id))}>
                  {busy === h.id ? 'Updating…' : 'Update'}
                </button>
              ) : (
                agentNeedsInstall(h) && (
                  <button
                    type="button"
                    className={h.found ? 'btn primary' : 'btn'}
                    disabled={!!busy || h.mcp?.state === 'error'}
                    onClick={() => void run(h.id, () => client.installAgent(h.id))}
                  >
                    {busy === h.id ? 'Installing…' : 'Install'}
                  </button>
                )
              )}
              {agentHasKnoll(h) && (
                <button type="button" className="btn" disabled={!!busy} onClick={() => setRemoving(h)}>
                  Remove
                </button>
              )}
            </div>
          </li>
        ))}
      </ul>
      {last && (
        <p className="muted small" role="status">
          {last}
        </p>
      )}
      <ErrorNote error={error} />
      {!compact && <WhatGetsInstalled l={l} />}
      {removing && (
        <RemoveDialog
          h={removing}
          all={l.harnesses}
          onClose={() => setRemoving(null)}
          onConfirm={async () => {
            const res = await client.removeAgent(removing.id)
            apply(res.list)
            setLast(changeSummary(res.changes))
          }}
        />
      )}
    </div>
  )
}

function RemoveDialog({ h, all, onClose, onConfirm }: { h: AgentHarness; all: AgentHarness[]; onClose: () => void; onConfirm: () => Promise<void> }) {
  const { deletes, keeps } = removePlan(h, all)
  return (
    <ConfirmDialog open title={`Remove Knoll from ${h.name}?`} confirmLabel="Remove" danger onConfirm={onConfirm} onClose={onClose}>
      {deletes.length > 0 && (
        <>
          <p>Knoll deletes:</p>
          <ul className="path-list">
            {deletes.map((p) => (
              <li key={p}>
                <code>{p}</code>
              </li>
            ))}
          </ul>
        </>
      )}
      {keeps.length > 0 && (
        <>
          <p>Knoll keeps:</p>
          <ul className="path-list">
            {keeps.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </>
      )}
      <p className="muted small">Every other line of the config files stays. A copy of each file is in &lt;file&gt;.knoll-backup.</p>
    </ConfirmDialog>
  )
}

function WhatGetsInstalled({ l }: { l: AgentList }) {
  return (
    <details className="advanced">
      <summary className="small">What gets installed</summary>
      <div className="stack small">
        <p>
          <strong>Skills</strong> of Knoll {l.version}: folders with a <code>SKILL.md</code> and a <code>.knoll-skill</code> marker. Knoll
          deletes only folders with the marker.
        </p>
        <ul className="path-list">
          {l.skills.map((s) => (
            <li key={s.name}>
              <code>{s.name}</code>: {s.description}
            </li>
          ))}
        </ul>
        <p>
          <strong>MCP server</strong> <code>knoll</code>: runs <code>{l.command} mcp</code>. Knoll adds, changes or removes only this entry, and
          keeps a copy of the file before its first change.
        </p>
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>Agent</th>
                <th>Skills folder</th>
                <th>MCP entry</th>
              </tr>
            </thead>
            <tbody>
              {l.harnesses.map((h) => (
                <tr key={h.id}>
                  <td>{h.name}</td>
                  <td>{h.skills ? <code>{h.skills.dir}</code> : 'Not supported'}</td>
                  <td>
                    {h.mcp ? (
                      <>
                        <code>{h.mcp.key}</code> in <code>{h.mcp.file}</code>
                      </>
                    ) : (
                      'Not supported'
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </details>
  )
}

/** Settings → AI agents. */
export function AgentsCard(props: { autoUpdate: boolean; onAutoUpdate: (on: boolean) => void; saving: boolean; saveError?: unknown }) {
  const { autoUpdate, onAutoUpdate, saving, saveError } = props
  return (
    <Section
      title="AI agents"
      description="Give the AI agents on this machine the Knoll skills and the Knoll MCP server, so they can use dens."
    >
      <AgentsPanel />
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={autoUpdate}
          aria-checked={autoUpdate}
          disabled={saving}
          onChange={(e) => onAutoUpdate(e.target.checked)}
        />
        <span>Update the skills that Knoll installed after each Knoll update</span>
      </label>
      <ErrorNote error={saveError} />
    </Section>
  )
}
