import type { ReactNode } from 'react'
import { ROUTE_DEFAULTS, type HeaderOp, type HeaderOpKind, type PathRewrite, type RouteOptions } from '../../../api/entrances'

/** Path rewrites and header operations: at most this many of each (the relay takes 16). */
const MAX_RULES = 16

interface Props {
  value: RouteOptions
  onChange: (next: RouteOptions) => void
  /** The public prefix of the route, for the help texts: /f/<team>/<name>/. */
  prefix: string
}

/** The path rewrite of a route: off by default, the app gets /x for <prefix>x (strip_prefix true). */
export function KeepPathCheck({ keep, onChange, prefix, compact }: { keep: boolean; onChange: (keep: boolean) => void; prefix: string; compact?: boolean }) {
  const help = keep ? `the app gets ${prefix}x` : `off: the app gets /x for ${prefix}x`
  return (
    <label className="check" title={compact ? help : undefined}>
      <input type="checkbox" checked={keep} onChange={(e) => onChange(e.target.checked)} />
      <span>
        Keep the path{!compact && <span className="muted small"> {help}</span>}
      </span>
    </label>
  )
}

/** The options of an HTTP route (cloudflared originRequest style). Each field shows its default. */
export function RouteOptionsEditor({ value, onChange, prefix }: Props) {
  const v = { ...ROUTE_DEFAULTS, ...value }
  const set = (patch: RouteOptions) => onChange({ ...value, ...patch })
  const https = v.origin_scheme === 'https'
  const advancedCount = (value.rewrites?.length ?? 0) + (value.request_headers?.length ?? 0) + (value.response_headers?.length ?? 0)

  const check = (key: 'redirect_rewrite' | 'cookie_path_rewrite' | 'websocket', label: string, help: string) => (
    <label className="check">
      <input type="checkbox" checked={v[key]} onChange={(e) => set({ [key]: e.target.checked })} />
      <span>
        {label} <span className="muted small">{help}</span>
      </span>
    </label>
  )

  return (
    <fieldset className="stack route-options">
      <legend className="label">Route options</legend>
      <div className="route-grid">
        <label className="field">
          <span className="label small">Origin</span>
          <select aria-label="Origin scheme" value={v.origin_scheme} onChange={(e) => set({ origin_scheme: e.target.value as 'http' | 'https' })}>
            <option value="http">http (default)</option>
            <option value="https">https</option>
          </select>
        </label>
        <label className="field">
          <span className="label small">Add path prefix</span>
          <input type="text" placeholder="none" value={v.add_prefix} onChange={(e) => set({ add_prefix: e.target.value })} />
        </label>
        <label className="field">
          <span className="label small">Host header</span>
          <input type="text" placeholder="the host of the route" value={v.host_header} onChange={(e) => set({ host_header: e.target.value })} />
        </label>
        <label className="field">
          <span className="label small">Connect timeout (s)</span>
          <input
            type="number"
            min={1}
            max={600}
            value={v.connect_timeout_sec}
            onChange={(e) => set({ connect_timeout_sec: Number(e.target.value) || ROUTE_DEFAULTS.connect_timeout_sec })}
          />
        </label>
        <label className="field">
          <span className="label small">Idle timeout (s)</span>
          <input
            type="number"
            min={1}
            max={86400}
            value={v.idle_timeout_sec}
            onChange={(e) => set({ idle_timeout_sec: Number(e.target.value) || ROUTE_DEFAULTS.idle_timeout_sec })}
          />
        </label>
        {https && (
          <label className="field">
            <span className="label small">TLS server name (SNI)</span>
            <input type="text" placeholder="localhost" value={v.origin_server_name} onChange={(e) => set({ origin_server_name: e.target.value })} />
          </label>
        )}
      </div>
      <div className="route-checks">
        <KeepPathCheck keep={!v.strip_prefix} onChange={(keep) => set({ strip_prefix: !keep })} prefix={prefix} />
        <label className="check">
          <input
            type="checkbox"
            checked={v.path_fallback && v.strip_prefix}
            disabled={!v.strip_prefix}
            onChange={(e) => set({ path_fallback: e.target.checked })}
          />
          <span>
            Find absolute paths <span className="muted small">/assets/x and fetch('/api') of the app page go to this route</span>
          </span>
        </label>
        {check('redirect_rewrite', 'Rewrite redirects', `Location: /x becomes ${prefix}x`)}
        {check('cookie_path_rewrite', 'Rewrite cookie paths', `Path=/ becomes Path=${prefix}`)}
        {check('websocket', 'WebSocket', 'allow Upgrade requests')}
        {https && (
          <label className="check">
            <input type="checkbox" checked={!v.no_tls_verify} onChange={(e) => set({ no_tls_verify: !e.target.checked })} />
            <span>
              Verify the TLS certificate <span className="muted small">off by default: apps in dens often use their own certificates</span>
            </span>
          </label>
        )}
      </div>

      <details className="route-advanced">
        <summary>
          Advanced{advancedCount > 0 && <span className="chip small">{advancedCount}</span>}
        </summary>
        <div className="stack">
          <RuleList<PathRewrite>
            title="Path rewrites"
            help="Regular expressions (RE2), in order, on the path after the prefix."
            items={value.rewrites ?? []}
            empty={{ match: '', replace: '' }}
            onChange={(rewrites) => set({ rewrites })}
            row={(r, update) => (
              <>
                <input type="text" aria-label="Match" placeholder="^/old/(.*)" value={r.match} onChange={(e) => update({ ...r, match: e.target.value })} />
                <span aria-hidden="true">→</span>
                <input type="text" aria-label="Replace" placeholder="/new/$1" value={r.replace} onChange={(e) => update({ ...r, replace: e.target.value })} />
              </>
            )}
          />
          <HeaderOps title="Request headers" help="The relay always sets X-Forwarded-For, -Proto, -Host and -Prefix." items={value.request_headers ?? []} onChange={(request_headers) => set({ request_headers })} />
          <HeaderOps title="Response headers" items={value.response_headers ?? []} onChange={(response_headers) => set({ response_headers })} />
        </div>
      </details>
    </fieldset>
  )
}

function HeaderOps({ title, help, items, onChange }: { title: string; help?: string; items: HeaderOp[]; onChange: (next: HeaderOp[]) => void }) {
  return (
    <RuleList<HeaderOp>
      title={title}
      help={help}
      items={items}
      empty={{ op: 'set', name: '', value: '' }}
      onChange={onChange}
      row={(h, update) => (
        <>
          <select aria-label="Operation" value={h.op} onChange={(e) => update({ ...h, op: e.target.value as HeaderOpKind })}>
            <option value="set">set</option>
            <option value="add">add</option>
            <option value="remove">remove</option>
          </select>
          <input type="text" aria-label="Header name" placeholder="X-Header" value={h.name} onChange={(e) => update({ ...h, name: e.target.value })} />
          {h.op !== 'remove' && (
            <input type="text" aria-label="Header value" placeholder="value" value={h.value} onChange={(e) => update({ ...h, value: e.target.value })} />
          )}
        </>
      )}
    />
  )
}

interface RuleListProps<T> {
  title: string
  help?: string
  items: T[]
  empty: T
  onChange: (next: T[]) => void
  row: (item: T, update: (next: T) => void) => ReactNode
}

function RuleList<T>({ title, help, items, empty, onChange, row }: RuleListProps<T>) {
  return (
    <div role="group" aria-label={title} className="rule-list">
      <span className="label small">{title}</span>
      {help && <span className="muted small">{help}</span>}
      {items.map((item, i) => (
        <div key={i} className="rule-row">
          {row(item, (next) => onChange(items.map((x, j) => (j === i ? next : x))))}
          <button type="button" className="btn small ghost" aria-label={`Remove ${title.toLowerCase()} ${i + 1}`} onClick={() => onChange(items.filter((_, j) => j !== i))}>
            ×
          </button>
        </div>
      ))}
      <button type="button" className="btn small" disabled={items.length >= MAX_RULES} onClick={() => onChange([...items, empty])}>
        + Add
      </button>
    </div>
  )
}
