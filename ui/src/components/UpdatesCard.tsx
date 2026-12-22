import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { Link } from 'wouter'
import { isApiError } from '../api/client'
import type { ImageSource, NodeSummary, Settings, UpdateChannel, UpdateMode, UpdateStatus } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { usePrepare } from '../hooks/usePrepare'
import { useSave } from '../hooks/useSave'
import { relativeTime } from '../lib/format'
import { IMAGE_BUSY, IMAGE_STATE_CLASS, imageStateLabel, KIND_LABEL } from '../lib/images'
import { openExternal } from '../lib/openExternal'
import { readShell } from '../lib/shell'
import {
  DISMISSED_RUNS_KEY,
  INSTALLING_METHODS,
  methodLabel,
  recentRun,
  storedIds,
  storeId,
  updateBusy,
  useUpdates,
  versionLabel,
} from '../lib/updates'
import { ErrorNote } from './ErrorNote'
import { FleetVersionsSlot } from './FleetVersionsSlot'
import { ArrowUpIcon, KindIcon } from './Icons'
import { Markdown } from './Markdown'
import { RunProgress, RunResult } from './UpdateRun'
import { UpgradeButton } from './fleet/Upgrade'
import { useLocalUpgrade } from '../hooks/useUpgrade'
import { eta, overallPercent, progressNumbers, speed } from './engine/format'
import { ExternalGlyph, RefreshGlyph } from './engine/icons'

const MODES: { value: UpdateMode; label: string; hint: string }[] = [
  { value: 'auto', label: 'Auto', hint: 'Installs updates when it is safe.' },
  { value: 'ask', label: 'Ask', hint: 'Installs nothing until you confirm.' },
  { value: 'off', label: 'Off', hint: 'No automatic checks.' },
]

/**
 * The one place for updates in the settings: this app (self, Homebrew or Debian package), the den
 * images of this node, and for operators the relay and the nodes. Without /api/v1/updates (404) only
 * the images show.
 */
export function UpdatesCard({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const updates = useUpdates()
  const status = updates?.status
  const setFast = updates?.setFast
  const busy = updateBusy(status)
  const ref = useRef<HTMLElement>(null)
  const scrolled = useRef(false)
  const titleId = useId()

  useEffect(() => {
    if (!setFast) return
    setFast(busy)
    return () => setFast(false)
  }, [busy, setFast])

  // /settings#updates (the header badge) scrolls here once the card shows.
  useEffect(() => {
    if (!status || scrolled.current) return
    scrolled.current = true
    if (window.location.hash === '#updates') ref.current?.scrollIntoView?.({ block: 'start' })
  }, [status])

  if (!updates || (!status && !updates.error)) return null
  return (
    <section className="card stack update-card" id="updates" aria-labelledby={titleId} ref={ref}>
      {status ? (
        <AppSection titleId={titleId} status={status} s={s} onSaved={onSaved} />
      ) : (
        <>
          <h2 id={titleId} className="h3">
            Updates
          </h2>
          {/* Without self-update (404) the image settings still apply. */}
          {!isApiError(updates.error, 'not_found') && <ErrorNote error={updates.error} onRetry={updates.reload} />}
        </>
      )}
      <ImagesSection s={s} onSaved={onSaved} />
      <FleetVersionsSlot />
    </section>
  )
}

/** Card head and the "This app" section: version, method, mode and the update offer or its progress. */
function AppSection({
  titleId,
  status,
  s,
  onSaved,
}: {
  titleId: string
  status: UpdateStatus
  s: Settings
  onSaved: (s: Settings) => void
}) {
  const { client } = useApp()
  const updates = useUpdates()!
  const [checking, setChecking] = useState(false)
  const [checkError, setCheckError] = useState<unknown>(null)
  // Sticky from "installing": the card waits for the server to restart and reloads the page.
  const [restarting, setRestarting] = useState(false)
  // The server went down: it restarts.
  const [down, setDown] = useState(false)
  const [dismissed, setDismissed] = useState(() => storedIds(DISMISSED_RUNS_KEY))
  const self = status.method === 'self'
  // The updater process installs and restarts Knoll: its run has the steps and, at the end, the result.
  const run = status.run
  const running = run?.state === 'running' ? run : undefined
  const result = recentRun(run) && !dismissed.includes(run.id) ? run : undefined
  // A server without runs restarts by itself after a self-update; the updater always restarts Knoll.
  const legacy = useRef(true)
  useEffect(() => {
    if (run) legacy.current = false
  }, [run])
  if (status.state === 'installing' && !restarting) setRestarting(true)
  // An install that ends without a restart (ready: restart by hand, or error) stops the wait.
  if (restarting && !down && status.state !== 'installing' && (!self || run)) setRestarting(false)

  useEffect(() => {
    if (!restarting) return
    let stop = false
    let sawDown = false
    const start = Date.now()
    let timer = 0
    const tick = async () => {
      const up = await client.healthy()
      if (stop) return
      if (!up) {
        sawDown = true
        setDown(true)
      }
      // Reload when the new process answers: the run of the new process has the steps this page missed.
      // A self-update server without runs that never went down gets 20 s. Package managers take as long as they take.
      else if (sawDown || (self && legacy.current && Date.now() - start > 20_000)) {
        window.location.reload()
        return
      }
      timer = window.setTimeout(tick, 1000)
    }
    timer = window.setTimeout(tick, 1000)
    return () => {
      stop = true
      window.clearTimeout(timer)
    }
  }, [restarting, self, client])

  const unsupported = status.state === 'unsupported'
  const isChecking = checking || status.state === 'checking'
  const newer = !!status.latest && status.latest !== status.current
  // The badge names the method; the detail line stays for what the badge does not say.
  const showDetail =
    !!status.detail && (!INSTALLING_METHODS.includes(status.method) || status.state === 'ready' || unsupported)
  const checkNow = async () => {
    setChecking(true)
    setCheckError(null)
    try {
      updates.set(await client.checkUpdates())
    } catch (err) {
      setCheckError(err)
    } finally {
      setChecking(false)
    }
  }

  return (
    <>
      <div className="update-head">
        <h2 id={titleId} className="h3">
          Updates
        </h2>
        <span className="spacer" />
        {!unsupported && (
          <>
            <span className="muted small update-checked" title={status.last_check_at}>
              {isChecking ? 'Checking…' : `Checked ${relativeTime(status.last_check_at)}`}
            </span>
            <button
              type="button"
              className="btn small"
              disabled={isChecking || restarting || status.state === 'downloading'}
              onClick={() => void checkNow()}
            >
              <span className={isChecking ? 'update-icon spin' : 'update-icon'}>
                <RefreshGlyph size={14} />
              </span>
              Check now
            </button>
          </>
        )}
      </div>
      <div className="update-section stack tight" data-testid="update-app">
        <div className="update-section-head">
          <h3 className="update-section-title">This app</h3>
          <div className="update-versions" data-testid="update-versions">
            <span className="update-version">{versionLabel(status.current)}</span>
            {newer && (
              <>
                <span className="update-arrow" aria-label="to">
                  →
                </span>
                <span className="update-version new">{versionLabel(status.latest!)}</span>
              </>
            )}
          </div>
          <span className="badge update-method" title={status.detail} data-testid="update-method">
            {methodLabel(status)}
          </span>
          {!newer && status.state === 'idle' && status.last_check_at && (
            <span className="badge state-running">Up to date</span>
          )}
        </div>
        {showDetail && <p className="muted small update-detail">{status.detail}</p>}
        {!unsupported && <UpdateControls s={s} status={status} onSaved={onSaved} />}
        <ErrorNote error={checkError} />
        {running ? (
          <RunProgress run={running} offline={down} />
        ) : restarting && (down || (self && !run) || status.state !== 'installing') ? (
          <div className="update-panel with-icon" role="status">
            <span className="spin">
              <RefreshGlyph size={16} />
            </span>
            <span>Restarting… the page reloads when Knoll is back.</span>
          </div>
        ) : (
          <>
            {result && (
              <RunResult
                run={result}
                onDismiss={() => setDismissed(storeId(DISMISSED_RUNS_KEY, result.id))}
              />
            )}
            {status.state === 'installing' ? (
              <InstallProgress status={status} />
            ) : status.state === 'downloading' ? (
              <DownloadProgress status={status} />
            ) : status.state === 'available' || status.state === 'ready' ? (
              <UpdateOffer status={status} />
            ) : status.state === 'error' && status.error && status.error !== result?.result ? (
              <div className="callout error small update-error" role="alert">
                <span>{status.error}</span>
              </div>
            ) : null}
          </>
        )}
        {!unsupported && (status.auth_required || s.update_token_set) && (
          <TokenField set={!!s.update_token_set} onSaved={onSaved} onChanged={() => void checkNow()} />
        )}
      </div>
    </>
  )
}

const IMAGE_MODES: { value: UpdateMode; label: string; hint: string }[] = [
  { value: 'auto', label: 'Auto', hint: 'Updates the images after an app update.' },
  { value: 'ask', label: 'Ask', hint: 'Offers the image update here and on the node page.' },
  { value: 'off', label: 'Off', hint: 'Shows outdated images only.' },
]

const IMAGE_SOURCES: { value: ImageSource; label: string; hint: string }[] = [
  { value: 'release', label: 'Download', hint: 'Downloads the signed images of this release.' },
  { value: 'build', label: 'Build locally', hint: 'Builds the images on this node. This takes some minutes.' },
]

/** "Images": the den images of this node with their update, and the image settings. */
function ImagesSection({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 10_000, 'nodes')
  const local = nodes.data?.find((n) => n.local)
  const mode = s.image_update_mode ?? 'ask'
  return (
    <div className="update-section stack tight" data-testid="update-images">
      <div className="update-section-head">
        <h3 className="update-section-title">Images</h3>
        {local?.images?.length ? (
          <ul className="update-images" aria-label="Den images">
            {local.images.map((img) => (
              <li key={img.kind} className="update-image">
                <KindIcon kind={img.kind} size={14} />
                <span>{KIND_LABEL[img.kind] ?? img.kind}</span>
                <span className={`badge ${IMAGE_STATE_CLASS[img.status] ?? ''}`}>{imageStateLabel(img.status, mode)}</span>
              </li>
            ))}
          </ul>
        ) : null}
        {local && <ImageUpdateAction node={local} mode={mode} onChanged={nodes.reload} />}
      </div>
      <ImageUpdateControls s={s} onSaved={onSaved} />
    </div>
  )
}

/** "Update" for the outdated images of this node: the same prepare as the node page, with a link to its progress. */
function ImageUpdateAction({ node, mode, onChanged }: { node: NodeSummary; mode: UpdateMode; onChanged: () => void }) {
  const prep = usePrepare(node.ref, onChanged)
  const images = node.images ?? []
  const def = node.engines?.find((e) => e.default && e.ready)
  const outdated = images.filter((i) => i.status === 'outdated').map((i) => i.kind)
  const busy = prep.running || images.some((i) => IMAGE_BUSY.includes(i.status))
  const href = `/nodes/${encodeURIComponent(node.ref)}`
  return (
    <>
      <span className="spacer" />
      {busy ? (
        <span className="with-icon small" role="status">
          <span className="spin update-icon">
            <RefreshGlyph size={14} />
          </span>
          Updating images…
          <Link href={href}>Details</Link>
        </span>
      ) : (
        def &&
        mode !== 'off' &&
        outdated.length > 0 && (
          <button
            type="button"
            className="btn small primary"
            disabled={prep.sending}
            onClick={() => void prep.start({ engine: { id: def.id }, images: outdated })}
          >
            {prep.sending ? 'Starting…' : 'Update images'}
          </button>
        )
      )}
      {prep.error ? (
        <div className="update-controls-error">
          <ErrorNote error={prep.error} />
        </div>
      ) : null}
    </>
  )
}

/** Image updates (auto, ask, off) and the image source (download or build) of this node. */
function ImageUpdateControls({ s, onSaved }: { s: Settings; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const [pending, setPending] = useState<Partial<Settings>>({})
  const mode = pending.image_update_mode ?? s.image_update_mode ?? 'ask'
  const source = pending.image_source ?? s.image_source ?? 'release'
  const put = (patch: Partial<Settings>) => {
    setPending(patch)
    void save.run(async () => client.saveSettings({ ...(await client.settings()), ...patch })).finally(() => setPending({}))
  }
  const group = <T extends string>(
    label: string,
    name: string,
    items: { value: T; label: string; hint: string }[],
    value: T,
    patch: (v: T) => Partial<Settings>,
  ) => (
    <div className="update-control">
      <span className="muted small" aria-hidden="true">
        {label}
      </span>
      <div className="segmented update-modes" role="radiogroup" aria-label={name}>
        {items.map((m) => (
          <button
            key={m.value}
            type="button"
            role="radio"
            aria-checked={value === m.value}
            className={value === m.value ? 'active' : undefined}
            title={m.hint}
            disabled={save.busy}
            onClick={() => m.value !== value && put(patch(m.value))}
          >
            {m.label}
          </button>
        ))}
      </div>
    </div>
  )
  return (
    <div className="update-controls image-update-controls" data-testid="image-update-controls">
      {group('Updates', 'Image updates', IMAGE_MODES, mode, (image_update_mode) => ({ image_update_mode }))}
      <span className="muted small">{IMAGE_MODES.find((m) => m.value === mode)?.hint}</span>
      {group('Source', 'Image source', IMAGE_SOURCES, source, (image_source) => ({ image_source }))}
      {save.error ? (
        <div className="update-controls-error">
          <ErrorNote error={save.error} />
        </div>
      ) : null}
    </div>
  )
}

function UpdateControls({ s, status, onSaved }: { s: Settings; status: UpdateStatus; onSaved: (s: Settings) => void }) {
  const { client } = useApp()
  const updates = useUpdates()!
  const save = useSave(onSaved)
  const [mode, setMode] = useState<UpdateMode | null>(null)
  const [channel, setChannel] = useState<UpdateChannel | null>(null)
  const modeNow = mode ?? s.update_mode ?? status.mode ?? 'ask'
  const channelNow = channel ?? s.update_channel ?? status.channel ?? 'stable'
  const channelId = useId()

  const put = (patch: Partial<Settings>) =>
    save
      .run(async () => client.saveSettings({ ...(await client.settings()), ...patch }))
      .finally(() => {
        setMode(null)
        setChannel(null)
        updates.reload()
      })

  return (
    <div className="update-controls">
      <div className="update-control">
        <div className="segmented update-modes" role="radiogroup" aria-label="Update mode">
          {MODES.map((m) => (
            <button
              key={m.value}
              type="button"
              role="radio"
              aria-checked={modeNow === m.value}
              className={modeNow === m.value ? 'active' : undefined}
              title={m.hint}
              disabled={save.busy}
              onClick={() => {
                if (m.value === modeNow) return
                setMode(m.value)
                void put({ update_mode: m.value })
              }}
            >
              {m.label}
            </button>
          ))}
        </div>
        <span className="muted small">{MODES.find((m) => m.value === modeNow)?.hint}</span>
      </div>
      <label className="inline-field update-channel" htmlFor={channelId}>
        <span className="muted small">Channel</span>
        <select
          id={channelId}
          value={channelNow}
          disabled={save.busy}
          onChange={(e) => {
            const update_channel = e.target.value as UpdateChannel
            setChannel(update_channel)
            void put({ update_channel })
          }}
        >
          <option value="stable">Stable</option>
          <option value="beta">Beta</option>
        </select>
      </label>
      {save.error ? (
        <div className="update-controls-error">
          <ErrorNote error={save.error} />
        </div>
      ) : null}
    </div>
  )
}

function DownloadProgress({ status }: { status: UpdateStatus }) {
  const p = status.progress
  const pct = p ? overallPercent(p) : undefined
  const numbers = [
    pct !== undefined && `${Math.floor(pct)}%`,
    !!p?.bytes_per_sec && speed(p.bytes_per_sec),
    !!p?.eta_sec && `${eta(p.eta_sec)} left`,
  ].filter(Boolean)
  return (
    <div className="update-panel stack tight" data-testid="update-progress">
      <div className="update-progress-head small">
        <span>Downloading {status.latest ? versionLabel(status.latest) : 'the update'}</span>
        <span className="muted mono step-numbers" aria-live="polite">
          {numbers.join(' · ')}
        </span>
      </div>
      <div
        className={pct === undefined ? 'meter indeterminate' : 'meter'}
        role="progressbar"
        aria-label="Download"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
      >
        <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
      </div>
    </div>
  )
}

/** Homebrew or dpkg installs the update: their step, and the sizes of a download or the percent when it is known. */
function InstallProgress({ status }: { status: UpdateStatus }) {
  const p = status.progress
  const pct = p ? overallPercent(p) : undefined
  const numbers = p ? progressNumbers(p) : ''
  return (
    <div className="update-panel stack tight" data-testid="update-installing">
      <div className="update-progress-head small">
        <span className="with-icon">
          <span className="spin update-icon">
            <RefreshGlyph size={14} />
          </span>
          {p?.step || 'Installing…'}
        </span>
        {numbers && <span className="muted mono step-numbers">{numbers}</span>}
      </div>
      <div
        className={pct === undefined ? 'meter indeterminate' : 'meter'}
        role="progressbar"
        aria-label="Install"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct === undefined ? undefined : Math.round(pct)}
      >
        <span style={pct === undefined ? undefined : { width: `${pct}%` }} />
      </div>
    </div>
  )
}

function publishedDate(iso: string | undefined): string {
  if (!iso) return ''
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return ''
  return new Date(t).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' })
}

/** An update is there: version, date, the action of this installation and the notes. */
function UpdateOffer({ status }: { status: UpdateStatus }) {
  const date = publishedDate(status.published_at)
  return (
    <div className="update-panel stack tight" data-testid="update-offer">
      <div className="update-offer-head">
        <span className="update-offer-icon" aria-hidden="true">
          <ArrowUpIcon size={14} />
        </span>
        <span className="strong">{status.latest ? versionLabel(status.latest) : 'New version'}</span>
        {status.state === 'ready' && status.method === 'self' && <span className="badge state-running">Downloaded</span>}
        {date && <span className="muted small">{date}</span>}
        <span className="spacer" />
        <UpdateAction status={status} />
      </div>
      {status.state === 'ready' && status.error && (
        <div className="callout warn small" role="alert" data-testid="update-waits">
          <span>{status.error}</span>
        </div>
      )}
      {status.notes_md && (
        <div className="update-more">
          <details className="update-notes">
            <summary className="small">Release notes</summary>
            <Markdown source={status.notes_md} className="small" />
          </details>
        </div>
      )}
    </div>
  )
}

/**
 * The action of this installation: the UpgradeButton of this app for the methods that install (the same
 * dialog as a node or a relay), or the download page for a manual install. A package that is installed
 * already only waits for a restart.
 */
function UpdateAction({ status }: { status: UpdateStatus }) {
  const { client } = useApp()
  const target = useLocalUpgrade()
  const installs = INSTALLING_METHODS.includes(status.method) || (status.method === 'service' && status.state === 'available')
  const waitsForRestart = status.installed && status.method !== 'self'
  if (installs && !waitsForRestart && (status.state === 'available' || status.state === 'ready')) {
    return <UpgradeButton target={target} small />
  }
  if (status.method === 'none' && status.release_url) {
    const url = status.release_url
    return (
      <a
        className="btn small primary"
        href={url}
        target="_blank"
        rel="noreferrer"
        onClick={(ev) => {
          if (readShell() === null) return
          ev.preventDefault()
          void openExternal(client, url).catch(() => window.open(url, '_blank', 'noopener'))
        }}
      >
        Download
        <ExternalGlyph />
      </a>
    )
  }
  return null
}

/** Optional GitHub token for the release source: the GitHub limit for requests without a token, or a private fork. The value is write only: the UI never shows it again. */
function TokenField({ set, onSaved, onChanged }: { set: boolean; onSaved: (s: Settings) => void; onChanged: () => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  const [value, setValue] = useState('')
  const inputId = useId()

  const put = (update_token: string) =>
    save.run(async () => {
      const next = await client.saveSettings({ ...(await client.settings()), update_token })
      setValue('')
      onChanged()
      return next
    })

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (value.trim()) void put(value.trim())
  }

  return (
    <form className="token-field" onSubmit={submit} data-testid="github-token">
      <label htmlFor={inputId} className="small strong token-field-label">
        GitHub token
      </label>
      <span className={set ? 'badge state-running' : 'badge'} data-testid="github-token-state">
        {set ? 'set' : 'not set'}
      </span>
      <input
        id={inputId}
        type="password"
        className="mono"
        value={value}
        onChange={(e) => setValue(e.target.value)}
        placeholder={set ? 'Replace token' : 'ghp_…'}
        autoComplete="off"
        spellCheck={false}
      />
      <button type="submit" className="btn" disabled={save.busy || !value.trim()}>
        Save
      </button>
      {set && (
        <button type="button" className="btn ghost" disabled={save.busy} onClick={() => void put('')}>
          Remove
        </button>
      )}
      {save.error ? (
        <div className="token-field-error">
          <ErrorNote error={save.error} />
        </div>
      ) : null}
    </form>
  )
}
