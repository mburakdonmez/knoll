import { useState, type FormEvent } from 'react'
import { ENTRANCE_MODES, type EntranceMode, type EntranceSettings, type EntranceSettingsRequest } from '../../api/entrances'
import { usePoll } from '../../hooks/usePoll'
import { limitsForm, parseLimits, portRangeError, sameLimits, type LimitsForm } from '../../lib/entranceLimits'
import { relayHasFeature } from '../../lib/features'
import type { RelayTabProps } from '../../lib/relays'
import { ErrorNote } from '../ErrorNote'

/** One line of help for each mode. public and port carry a warning. */
const MODE_HELP: Record<EntranceMode, { label: string; help: string; open?: boolean }> = {
  team: { label: 'Team', help: 'Routes for the members of the team, after they sign in.' },
  link: { label: 'Link', help: 'Routes with a secret link: whoever has the link opens the route.' },
  public: { label: 'Public', help: 'Routes without a sign-in.', open: true },
  port: { label: 'Relay ports', help: 'TCP and UDP ports of the relay, from the relay port range.', open: true },
  connect: { label: 'Connect', help: 'Team members open a den port on their machine with knoll connect.' },
}

/** The relay feature each mode needs to show. */
const MODE_FEATURE: Record<EntranceMode, string> = { team: 'routes', link: 'routes', public: 'routes', port: 'relay_ports', connect: 'connect' }

interface Form {
  modes: EntranceMode[]
  routesUrl: string
  relayPorts: string
  limits: LimitsForm
}

/** A stored value equal to the flag shows as empty: the flag applies. */
function formOf(s: EntranceSettings): Form {
  return {
    modes: [...s.modes],
    routesUrl: s.routes_url === s.routes_url_flag ? '' : s.routes_url,
    relayPorts: s.relay_ports === s.relay_ports_flag ? '' : s.relay_ports,
    limits: limitsForm(s.limits),
  }
}

/** The changed fields only. Throws an Error with a message for the user. */
function entrancesRequest(s: EntranceSettings, f: Form, limits: boolean): EntranceSettingsRequest {
  const base = formOf(s)
  const req: EntranceSettingsRequest = {}
  const sorted = (m: EntranceMode[]) => [...m].sort().join(',')
  if (sorted(f.modes) !== sorted(base.modes)) req.modes = ENTRANCE_MODES.filter((m) => f.modes.includes(m))
  if (f.routesUrl.trim() !== base.routesUrl) req.routes_url = f.routesUrl.trim()
  if (f.relayPorts.trim() !== base.relayPorts) {
    const err = portRangeError(f.relayPorts)
    if (err) throw new Error(err)
    req.relay_ports = f.relayPorts.trim()
  }
  if (limits) {
    const l = parseLimits(f.limits)
    if (!sameLimits(l, s.limits)) req.limits = l
  }
  return req
}

/** Operator: the entrance modes, the routes host, the relay port range and the default limits (relay feature routes). */
export function EntrancesCard({ view, onChanged }: Pick<RelayTabProps, 'view' | 'onChanged'>) {
  const api = view.api
  const info = view.info
  const settings = usePoll(() => api.adminEntrances(), 0, `relay-entrances:${view.url}:${api.prefix}`)
  const s = settings.data
  return (
    <section className="card stack" aria-label="Entrances">
      <h2 className="h3">Entrances</h2>
      <p className="muted small">The ways into den ports that the relay serves: routes, relay ports and connect entrances.</p>
      <ErrorNote error={settings.error} onRetry={settings.reload} />
      {settings.loading && !s && <p className="muted">Loading the entrance settings…</p>}
      {s && (
        <EntrancesForm
          settings={s}
          ports={relayHasFeature(info, 'relay_ports')}
          connect={relayHasFeature(info, 'connect')}
          limits={relayHasFeature(info, 'entrance_limits')}
          save={async (req) => {
            const next = await api.adminUpdateEntrances(req)
            settings.mutate(() => next)
            onChanged()
            return next
          }}
        />
      )}
    </section>
  )
}

function EntrancesForm({
  settings: s,
  ports,
  connect,
  limits,
  save,
}: {
  settings: EntranceSettings
  ports: boolean
  connect: boolean
  limits: boolean
  /** Gives the stored settings. */
  save: (req: EntranceSettingsRequest) => Promise<EntranceSettings>
}) {
  const [form, setForm] = useState<Form>(() => formOf(s))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const has: Record<string, boolean> = { routes: true, relay_ports: ports, connect }
  // A mode that is on stays in the list, also without its feature.
  const modes = ENTRANCE_MODES.filter((m) => has[MODE_FEATURE[m]] || s.modes.includes(m))
  const set = (patch: Partial<Form>) => {
    setForm((f) => ({ ...f, ...patch }))
    setSaved(false)
  }
  const setLimit = (patch: Partial<LimitsForm>) => set({ limits: { ...form.limits, ...patch } })
  let req: EntranceSettingsRequest | null = null
  let invalid: string | null = null
  try {
    req = entrancesRequest(s, form, limits)
  } catch (err) {
    invalid = err instanceof Error ? err.message : String(err)
  }
  const changed = invalid !== null || (req !== null && Object.keys(req).length > 0)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    if (invalid !== null || !req) {
      setError(new Error(invalid ?? 'Nothing to save'))
      return
    }
    setBusy(true)
    try {
      setForm(formOf(await save(req)))
      setSaved(true)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={(e) => void submit(e)} aria-label="Entrance settings">
      <fieldset className="field">
        <legend className="label">Modes</legend>
        <div className="stack">
          {modes.map((m) => (
            <label key={m} className="inline-field">
              <input
                type="checkbox"
                checked={form.modes.includes(m)}
                disabled={busy}
                onChange={(e) => set({ modes: e.target.checked ? [...form.modes, m] : form.modes.filter((x) => x !== m) })}
              />
              <span>
                {MODE_HELP[m].label} <span className="muted small">({MODE_HELP[m].help})</span>
                {MODE_HELP[m].open && <span className="warn-text small"> Anyone on the internet can reach them.</span>}
              </span>
            </label>
          ))}
        </div>
      </fieldset>
      <label className="field">
        <span className="label">Routes URL</span>
        <input
          type="text"
          inputMode="url"
          className="mono"
          value={form.routesUrl}
          disabled={busy}
          placeholder={s.routes_url_flag || 'https://*.apps.relay.example.org'}
          onChange={(e) => set({ routesUrl: e.target.value })}
          spellCheck={false}
        />
        <span className="help">
          Each route needs its own address. https://*.apps.example.org gives each route a host. https://host:28100-28149 gives each
          route a port. Empty: the --routes-url flag applies ({s.routes_url_flag || 'not set: no routes'}). Now:{' '}
          {s.routes_url || 'no routes'}.
        </span>
        {s.routes_mode === 'shared' && (
          <span className="warn-text small" role="alert">
            One shared address: the apps of all routes can read each other with the cookies of a visitor. Routes run only while the relay
            has one team. Use a host or a port for each route.
          </span>
        )}
      </label>
      {(ports || s.relay_ports !== '') && (
        <label className="field">
          <span className="label">Relay port range</span>
          <input
            className="mono"
            value={form.relayPorts}
            disabled={busy}
            placeholder={s.relay_ports_flag || '20000-20099'}
            onChange={(e) => set({ relayPorts: e.target.value })}
            spellCheck={false}
          />
          <span className="help">
            The ports for relay ports, as a-b. Open them in the firewall of the relay host. Empty: the --relay-ports flag applies (
            {s.relay_ports_flag || 'not set: no relay ports'}).
          </span>
        </label>
      )}
      {limits && (
        <fieldset className="field">
          <legend className="label">Default limits of each team</legend>
          <p className="help">For the public and link entrances of a team, together. 0 or empty: no limit. The Teams tab sets an override for one team.</p>
          <LimitFields value={form.limits} disabled={busy} onChange={setLimit} />
        </fieldset>
      )}
      <ErrorNote error={error} />
      <div className="actions start">
        <button type="submit" className="btn primary" disabled={busy || !changed}>
          {busy ? 'Saving…' : 'Save'}
        </button>
        {saved && (
          <span className="ok-text small" role="status">
            Saved.
          </span>
        )}
      </div>
    </form>
  )
}

/** Bandwidth, connections and requests per minute; empty is no limit. */
export function LimitFields({ value, disabled, onChange }: { value: LimitsForm; disabled?: boolean; onChange: (patch: Partial<LimitsForm>) => void }) {
  return (
    <div className="row">
      <label className="field">
        <span className="label">Bandwidth (MB/s)</span>
        <input type="number" min={0} step="any" inputMode="decimal" value={value.bandwidth} disabled={disabled} placeholder="No limit" onChange={(e) => onChange({ bandwidth: e.target.value })} />
      </label>
      <label className="field">
        <span className="label">Connections</span>
        <input type="number" min={0} step={1} inputMode="numeric" value={value.connections} disabled={disabled} placeholder="No limit" onChange={(e) => onChange({ connections: e.target.value })} />
      </label>
      <label className="field">
        <span className="label">Requests per minute</span>
        <input type="number" min={0} step={1} inputMode="numeric" value={value.requests} disabled={disabled} placeholder="No limit" onChange={(e) => onChange({ requests: e.target.value })} />
      </label>
    </div>
  )
}
