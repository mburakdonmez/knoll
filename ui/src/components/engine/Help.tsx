import { useId, useState } from 'react'
import type { EngineAction, HelpItem } from '../../api/types'
import { useApp } from '../../app-context'
import { openExternal } from '../../lib/openExternal'
import { readShell } from '../../lib/shell'
import { CopyButton } from '../CopyButton'
import { ChevronGlyph, CopyGlyph, ExternalGlyph } from './icons'

/** One short status line. The toggle shows the raw `detail` in a box. */
export function ProblemLine({ text, detail }: { text: string; detail?: string }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  return (
    <div className="engine-problem" data-testid="engine-problem">
      <div className="engine-problem-line">
        <span className="engine-problem-text">{text}</span>
        {detail && (
          <button
            type="button"
            className="btn ghost icon small"
            aria-label="Details"
            title="Details"
            aria-expanded={open}
            aria-controls={id}
            onClick={() => setOpen(!open)}
          >
            <ChevronGlyph open={open} />
          </button>
        )}
      </div>
      {detail && open && (
        <div className="engine-detail" id={id}>
          <pre className="mono">{detail}</pre>
          <CopyButton text={detail} label="Copy details" className="btn ghost icon small" icon={<CopyGlyph />} />
        </div>
      )}
    </div>
  )
}

interface HelpRowProps {
  items: HelpItem[]
  /** True when the named engine allows the action now. Other action items do not show. */
  allowed: (engine: string, action: EngineAction) => boolean
  disabled: boolean
  disabledReason?: string
  onAction: (engine: string, action: EngineAction) => void
}

/** Ways to fix the problem: provider links, actions on an engine, and commands to copy. */
export function HelpRow({ items, allowed, disabled, disabledReason, onAction }: HelpRowProps) {
  const { client } = useApp()
  const links = items.filter((h) => h.kind === 'link')
  const actions = items.filter(
    (h): h is Extract<HelpItem, { kind: 'action' }> => h.kind === 'action' && allowed(h.engine, h.action),
  )
  const commands = items.filter((h) => h.kind === 'command')
  return (
    <div className="engine-help" data-testid="engine-help">
      {(actions.length > 0 || links.length > 0) && (
        <div className="engine-help-row">
          {actions.map((h) => (
            <button
              key={`${h.engine}:${h.action}`}
              type="button"
              className="btn small primary"
              disabled={disabled}
              title={disabledReason}
              onClick={() => onAction(h.engine, h.action)}
            >
              {h.label}
            </button>
          ))}
          {links.map((h) => (
            <a
              key={h.url}
              className="btn small provider-link"
              href={h.url}
              target="_blank"
              rel="noreferrer"
              onClick={(ev) => {
                if (readShell() === null) return
                ev.preventDefault()
                void openExternal(client, h.url).catch(() => window.open(h.url, '_blank', 'noopener'))
              }}
            >
              {h.label}
              <ExternalGlyph />
            </a>
          ))}
        </div>
      )}
      {commands.map((h) => (
        <div key={h.command} className="cmd-line">
          <code title={h.label} aria-label={h.label}>
            {h.command}
          </code>
          <CopyButton text={h.command} label={`Copy: ${h.label}`} className="btn ghost icon small" icon={<CopyGlyph />} />
        </div>
      ))}
    </div>
  )
}

/** The input for a custom Docker endpoint, for example unix:///var/run/docker.sock. */
export function EndpointForm({
  disabled,
  disabledReason,
  onConnect,
}: {
  disabled: boolean
  disabledReason?: string
  onConnect: (endpoint: string) => void
}) {
  const [value, setValue] = useState('')
  return (
    <form
      className="engine-endpoint"
      data-testid="engine-endpoint"
      onSubmit={(ev) => {
        ev.preventDefault()
        if (value.trim()) onConnect(value.trim())
      }}
    >
      <input
        className="mono"
        aria-label="Docker endpoint"
        value={value}
        onChange={(ev) => setValue(ev.target.value)}
        placeholder="unix:///var/run/docker.sock"
        spellCheck={false}
        autoComplete="off"
      />
      <button type="submit" className="btn small" disabled={disabled || !value.trim()} title={disabledReason}>
        Connect
      </button>
    </form>
  )
}
