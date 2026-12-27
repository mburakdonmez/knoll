import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link } from 'wouter'
import { isApiError } from '../api/client'
import { RUNTIMES, type DesktopLoginStatus, type Settings } from '../api/types'
import { useApp } from '../app-context'
import { ErrorNote } from '../components/ErrorNote'
import { AgentsCard } from '../components/AgentsCard'
import { UpdatesCard } from '../components/UpdatesCard'
import { Section } from '../components/Section'
import { RelaySetupCode } from '../components/RelaySetupCode'
import { SharedWith } from '../components/SharedWith'
import { usePoll } from '../hooks/usePoll'
import { useSave } from '../hooks/useSave'
import { isolationName } from '../lib/format'
import { openExternal } from '../lib/openExternal'
import { isDesktopApp, isMacDesktopApp, readShell } from '../lib/shell'

export function SettingsPage() {
  const { client } = useApp()
  const settings = usePoll(() => client.settings(), 5000, 'settings')
  const s = settings.data

  return (
    <div className="page settings">
      <div className="page-head">
        <div>
          <h1>Settings</h1>
          <p className="muted">This Knoll process. Relay accounts are under Profiles.</p>
        </div>
      </div>
      {!s && <ErrorNote error={settings.error} onRetry={settings.reload} />}
      {settings.loading && <p className="muted">Loading settings…</p>}
      {s && (
        <>
          <StatusCard s={s} />
          <UpdatesCard s={s} onSaved={(next) => settings.mutate(() => next)} />
          <RuntimeCard />
          <NodeForm initial={s} onSaved={(next) => settings.mutate(() => next)} />
          <LoginCard s={s} onSaved={(next) => settings.mutate(() => next)} />
          {isDesktopApp() && <CliCard s={s} onSaved={(next) => settings.mutate(() => next)} />}
          <AgentsSettings s={s} onSaved={(next) => settings.mutate(() => next)} />
          {isMacDesktopApp() && <NotchCard s={s} onSaved={(next) => settings.mutate(() => next)} />}
          <RelayHostCard s={s} onSaved={(next) => settings.mutate(() => next)} />
          <AboutCard />
        </>
      )}
    </div>
  )
}

function StatusCard({ s }: { s: Settings }) {
  const { client } = useApp()
  const profiles = usePoll((signal) => client.profiles(signal), 0, 'profiles')
  const links = s.links ?? []
  const connected = links.filter((l) => l.connected).length
  const valid = (profiles.data ?? []).filter((p) => p.valid).length
  return (
    <Section title="Status">
      <dl className="facts wide">
        <div>
          <dt>Runner</dt>
          <dd>{s.runner_enabled !== false ? 'On: this machine runs dens' : 'Off: this process runs no dens'}</dd>
        </div>
        <div>
          <dt>Relay accounts</dt>
          <dd>
            {profiles.data ? `${profiles.data.length} (${valid} signed in)` : '…'} · <Link href="/profiles">Profiles</Link>
          </dd>
        </div>
        <div>
          <dt>Shared with teams</dt>
          <dd className="with-icon">
            <span className={`status-dot ${links.length && connected === links.length ? 'connected' : links.length ? 'connecting' : 'closed'}`} aria-hidden="true" />
            {links.length ? `${connected} of ${links.length} connected` : 'None'} · <a href="#shared-with">Shared with</a>
          </dd>
        </div>
        <div>
          <dt>Relay host</dt>
          <dd>{s.relay_host ? `On: ${s.relay_listen || 'relay listener'}` : 'Off'}</dd>
        </div>
      </dl>
    </Section>
  )
}

function AgentsSettings({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const [pending, setPending] = useState<boolean | null>(null)
  return (
    <AgentsCard
      autoUpdate={pending ?? s.agents_auto_update !== false}
      saving={save.busy}
      saveError={save.error}
      onAutoUpdate={(agents_auto_update) => {
        setPending(agents_auto_update)
        void save
          .run(async () => client.saveSettings({ ...(await client.settings()), agents_auto_update }))
          .finally(() => setPending(null))
      }}
    />
  )
}

function RelayHostCard({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const [pending, setPending] = useState<boolean | null>(null)
  const on = pending ?? !!s.relay_host
  return (
    <Section
      title="Host a relay"
      description="This process also runs a relay. Browsers and other nodes then connect to it. It keeps its own accounts and teams in relay.db and talks to no other Knoll server."
    >
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={on}
          aria-checked={on}
          disabled={save.busy}
          onChange={(e) => {
            const relay_host = e.target.checked
            setPending(relay_host)
            void save
              .run(async () => client.saveSettings({ ...(await client.settings()), relay_host }))
              .finally(() => setPending(null))
          }}
        />
        <span>Run a relay in this process</span>
      </label>
      {s.relay_host && s.relay_listen && (
        <p className="small">
          Relay listener: <code>{s.relay_listen}</code>. Open it in a browser to create the first account.
        </p>
      )}
      {on && isDesktopApp() && <p className="muted small">While it runs a relay, Knoll starts again after a crash.</p>}
      <RelaySetupCode settings={s} />
      <ErrorNote error={save.error} />
      {s.relay_host && s.public_url !== undefined && <RelayOptionsForm s={s} onSaved={onSaved} />}
    </Section>
  )
}

const RELAY_OPTIONS = [
  { key: 'relay_listen', label: 'Listener', example: '127.0.0.1:7780', hint: 'The address and port of the relay on this machine. 0.0.0.0:7780 lets other machines connect.' },
  { key: 'public_url', label: 'Public URL', example: 'https://relay.example.com', hint: 'The address that people and nodes use. Links in invites have it.' },
  { key: 'trusted_proxy', label: 'Trusted proxy', example: '127.0.0.1', hint: 'The IP addresses of your reverse proxy, separated by commas. Leave it empty without a proxy.' },
  { key: 'routes_url', label: 'Routes URL', example: 'https://*.apps.example.com', hint: 'The address of the routes of dens. A value that the operator set on the relay wins.' },
] as const

type RelayOptions = Partial<Record<(typeof RELAY_OPTIONS)[number]['key'], string>>

function RelayOptionsForm({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const [edit, setEdit] = useState<RelayOptions>({})
  const save = useSave((next) => {
    setEdit({})
    onSaved(next)
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    void save.run(async () => client.saveSettings({ ...(await client.settings()), ...edit }))
  }
  return (
    <form className="stack" aria-label="Relay options" onSubmit={submit}>
      {RELAY_OPTIONS.map((o) => (
        <label className="field" key={o.key}>
          <span className="label">{o.label}</span>
          <input
            value={edit[o.key] ?? s[o.key] ?? ''}
            placeholder={o.example}
            required={o.key === 'relay_listen'}
            spellCheck={false}
            autoCapitalize="off"
            onChange={(e) => {
              const value = e.target.value
              setEdit((cur) => ({ ...cur, [o.key]: value }))
            }}
          />
          <span className="muted small">{o.hint}</span>
        </label>
      ))}
      <p className="muted small">Save starts the relay again. Nodes and people connect again after some seconds.</p>
      <ErrorNote error={save.error} />
      <div className="actions start">
        <button type="submit" className="btn primary" disabled={save.busy}>
          {save.busy ? 'Saving…' : 'Save'}
        </button>
        {save.saved && <span className="ok-text small" role="status">Saved.</span>}
      </div>
    </form>
  )
}

/** States that ask the user to do something. */
const LOGIN_WARN: Partial<Record<DesktopLoginStatus['state'], true>> = { approval: true, user_off: true, conflict: true, error: true }

/** Start the desktop app at login. Under `knoll serve` alone the endpoint answers 404: the switch is off and disabled. */
function LoginCard({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const status = usePoll((signal) => client.desktopLogin(signal), 5000, 'desktop-login')
  const [pending, setPending] = useState<boolean | null>(null)
  const [openError, setOpenError] = useState<unknown>(null)
  const timers = useRef<number[]>([])
  useEffect(() => () => timers.current.forEach((t) => window.clearTimeout(t)), [])
  const st = status.data
  const unavailable = isApiError(status.error, 'not_found')
  const on = !unavailable && (pending ?? !!s.start_at_login)
  const recheck = () => {
    timers.current.forEach((t) => window.clearTimeout(t))
    timers.current = [1000, 3000].map((ms) => window.setTimeout(status.reload, ms))
  }

  return (
    <Section title="Start at login">
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={on}
          aria-checked={on}
          aria-describedby="start-at-login-hint"
          disabled={save.busy || unavailable}
          onChange={(e) => {
            const start_at_login = e.target.checked
            setPending(start_at_login)
            void save
              .run(async () => client.saveSettings({ ...(await client.settings()), start_at_login }))
              .finally(() => {
                setPending(null)
                recheck() // the app applies the change within about a second
              })
          }}
        />
        <span>Start Knoll when you log in</span>
      </label>
      <p id="start-at-login-hint" className="muted small">
        {unavailable
          ? 'Only the desktop app can start at login.'
          : 'Knoll opens in the background, with the menu bar icon (tray), not the window.'}
      </p>
      {st && !unavailable && st.state !== 'on' && st.state !== 'off' && (
        <div className={LOGIN_WARN[st.state] ? 'callout warn' : 'muted small'} role="status">
          <div>
            {st.message}
            {st.state === 'conflict' && st.entry && (
              <div className="small">
                <code>{st.entry}</code>
              </div>
            )}
          </div>
          {st.open_settings && (
            <div className="actions start">
              <button
                type="button"
                className="btn small"
                onClick={() => {
                  setOpenError(null)
                  client.openLoginItems().then(recheck, setOpenError)
                }}
              >
                Open Login Items
              </button>
            </div>
          )}
        </div>
      )}
      {!unavailable && status.error ? <ErrorNote error={status.error} /> : null}
      <ErrorNote error={openError} />
      <ErrorNote error={save.error} />
    </Section>
  )
}

/** Desktop app: keep the `knoll` command on the PATH. */
function CliCard({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const status = usePoll((signal) => client.desktopCli(signal), 0, 'desktop-cli')
  const [pending, setPending] = useState<boolean | null>(null)
  const on = pending ?? s.install_cli !== false
  const timers = useRef<number[]>([])
  useEffect(() => () => timers.current.forEach((t) => window.clearTimeout(t)), [])
  const st = status.data
  // Outside the desktop app the endpoint answers 404: show only the toggle.
  const hidden = isApiError(status.error, 'not_found')

  return (
    <Section title="Command line" description="The desktop app ships the knoll command and keeps it on the PATH.">
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={on}
          aria-checked={on}
          disabled={save.busy}
          onChange={(e) => {
            const install_cli = e.target.checked
            setPending(install_cli)
            void save
              .run(async () => client.saveSettings({ ...(await client.settings()), install_cli }))
              .finally(() => {
                setPending(null)
                // The app applies the change within about a second.
                timers.current.forEach((t) => window.clearTimeout(t))
                timers.current = [1500, 3500, 6000].map((ms) => window.setTimeout(status.reload, ms))
              })
          }}
        />
        <span>Keep the knoll command on the PATH</span>
      </label>
      {st && !hidden && (
        <div className={st.state === 'conflict' || st.state === 'error' ? 'callout warn' : 'muted small'} role="status">
          <div>
            {st.message}
            {st.path && (
              <>
                {' '}
                <code>{st.path}</code>
              </>
            )}
            {st.path_note && <div className="small">{st.path_note}</div>}
          </div>
        </div>
      )}
      {!hidden && status.error ? <ErrorNote error={status.error} /> : null}
      <ErrorNote error={save.error} />
    </Section>
  )
}

function NodeForm({ initial, onSaved }: { initial: Settings; onSaved: (s: Settings) => void }) {
  const { client, reloadMe } = useApp()
  const [name, setName] = useState(initial.node_name)
  const [runtime, setRuntime] = useState(initial.default_runtime || 'auto')
  const save = useSave(onSaved)

  const submit = (e: FormEvent) => {
    e.preventDefault()
    void save.run(async () => {
      const current = await client.settings()
      const next = await client.saveSettings({ ...current, node_name: name.trim(), default_runtime: runtime })
      void reloadMe().catch(() => {})
      return next
    })
  }

  return (
    <Section title="This machine">
      <form className="stack" onSubmit={submit}>
        <div className="row">
          <label className="field">
            <span className="label">Node name</span>
            <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={64} />
          </label>
          <label className="field">
            <span className="label">Default isolation</span>
            <select value={runtime} onChange={(e) => setRuntime(e.target.value)}>
              {RUNTIMES.map((r) => (
                <option key={r} value={r}>
                  {isolationName(r)}
                </option>
              ))}
            </select>
          </label>
        </div>
        <ErrorNote error={save.error} />
        <div className="actions start">
          <button type="submit" className="btn primary" disabled={save.busy}>
            {save.busy ? 'Saving…' : 'Save'}
          </button>
          {save.saved && <span className="ok-text small" role="status">Saved.</span>}
        </div>
      </form>
      <SharedWith />
    </Section>
  )
}

function RuntimeCard() {
  const { client } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 10_000, 'nodes')
  const local = nodes.data?.find((n) => n.local)
  if (!nodes.data) return null
  const def = local?.engines?.find((e) => e.default && e.ready)
  return (
    <Section title="Runtime" description="Where the dens of this machine run.">
      {local ? (
        <div className="actions start">
          <span className="with-icon">
            <span className={`status-dot ${local.ready ? 'connected' : 'closed'}`} aria-hidden="true" />
            {def ? (local.ready ? `${def.name} is ready.` : `${def.name} runs. Some images are not prepared.`) : 'No runtime on this machine.'}
          </span>
          <span className="spacer" />
          <Link
            href={`/nodes/${encodeURIComponent(local.id)}${local.ready ? '/runtimes' : ''}`}
            className={local.ready ? 'btn small' : 'btn small primary'}
          >
            {local.ready ? 'Manage runtimes' : 'Prepare'}
          </Link>
        </div>
      ) : (
        <p className="muted small">This Knoll runs without a runner, so it needs no runtime.</p>
      )}
    </Section>
  )
}

const NOTCH_MAX_CHOICES = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]

function NotchCard({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  // Show the new value at once; the saved settings replace it when the PUT answers.
  const [pending, setPending] = useState<Partial<Settings> | null>(null)
  const view = { ...s, ...pending }
  const on = !!view.notch_view
  const maxItems = view.notch_max_items ?? 5
  const previews = view.notch_previews ?? true
  const saveField = (field: Partial<Settings>) => {
    setPending(field)
    void save.run(async () => client.saveSettings({ ...(await client.settings()), ...field })).finally(() => setPending(null))
  }
  return (
    <Section title="Notch view" description="Shows the running den count beside the notch. Hover it to see the running dens.">
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={on}
          aria-checked={on}
          disabled={save.busy}
          onChange={(e) => saveField({ notch_view: e.target.checked })}
        />
        <span>Show running dens next to the notch</span>
      </label>
      <label className="inline-field">
        <span>Max dens shown</span>
        <select
          value={maxItems}
          disabled={!on || save.busy}
          onChange={(e) => saveField({ notch_max_items: Number(e.target.value) })}
        >
          {NOTCH_MAX_CHOICES.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </select>
      </label>
      <label className="inline-field">
        <input
          type="checkbox"
          role="switch"
          checked={previews}
          aria-checked={previews}
          disabled={!on || save.busy}
          onChange={(e) => saveField({ notch_previews: e.target.checked })}
        />
        <span>Desktop previews</span>
      </label>
      <ErrorNote error={save.error} />
    </Section>
  )
}

/** The license of Knoll, the no-warranty statement and the license files that the local server serves at /licenses/. */
function AboutCard() {
  const { client } = useApp()
  const link = (file: string, text: string) => {
    const url = new URL(`/licenses/${file}`, window.location.href).href
    return (
      <a
        href={url}
        target="_blank"
        rel="noreferrer"
        onClick={(ev) => {
          if (readShell() === null) return
          ev.preventDefault()
          void openExternal(client, url).catch(() => window.open(url, '_blank', 'noopener'))
        }}
      >
        {text}
      </a>
    )
  }
  return (
    <Section title="About">
      <p>
        Knoll is free software under the Apache License 2.0. You may use, change and redistribute it, also commercially. A
        redistribution must keep the LICENSE and NOTICE files.
      </p>
      <p>
        Knoll comes with <strong>absolutely no warranty</strong>: it is provided &ldquo;as is&rdquo;, and no contributor is
        liable for any damages from its use.
      </p>
      <p>
        {link('LICENSE', 'License')} · {link('NOTICE', 'Notice')} · {link('THIRD_PARTY_LICENSES', 'Open source licenses')}
      </p>
    </Section>
  )
}

