import { useState, type ReactNode } from 'react'
import type { DenKind, ImageSource, ImageStatus, Settings } from '../api/types'
import { useApp } from '../app-context'
import { AgentsPanel } from '../components/AgentsCard'
import { agentNeedsInstall } from '../lib/agents'
import { EnginePicker } from '../components/EnginePicker'
import { ErrorNote } from '../components/ErrorNote'
import { Logo } from '../components/Logo'
import { CheckGlyph } from '../components/engine/icons'
import { AddLinkDialog } from '../components/AddLinkDialog'
import { AddProfileDialog } from '../components/AddProfileDialog'
import { ProfileStatus } from '../components/ProfileSwitcher'
import { RelaySetupCode } from '../components/RelaySetupCode'
import { ImageChecks } from '../components/prepare/ImageChecks'
import { PrepareProgress } from '../components/prepare/PrepareProgress'
import { SourceChoice } from '../components/prepare/SourceChoice'
import { useImages } from '../hooks/useImages'
import { usePoll } from '../hooks/usePoll'
import { usePrepare } from '../hooks/usePrepare'
import { relayHost } from '../lib/format'
import { IMAGE_USABLE, KINDS, sourceAvailable } from '../lib/images'

const STAGES = ['Runtime', 'Images', 'Relay', 'AI agents', 'Done'] as const
const RUNTIME = 0
const IMAGES = 1
const RELAY = 2
const AGENTS = 3
const DONE = 4
/** The stage survives a reload of the page. */
const STAGE_KEY = 'knoll.onboarding.stage'

function storedStage(): number {
  const n = Number(sessionStorage.getItem(STAGE_KEY))
  return Number.isInteger(n) && n >= RUNTIME && n <= DONE ? n : RUNTIME
}

interface Props {
  initial: Settings
  onDone: (s: Settings) => void
}

/** First-run setup for the local context: runtime, images, relay accounts and links, done. */
export function OnboardingPage({ initial, onDone }: Props) {
  const { client } = useApp()
  const [stage, setStageRaw] = useState(storedStage)
  const [settings, setSettings] = useState(initial)
  const [skipped, setSkipped] = useState<Record<number, boolean>>({})
  const [finishing, setFinishing] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [agentsSet, setAgentsSet] = useState(false)
  const nodes = usePoll((signal) => client.nodes(signal), 0, 'nodes')
  const local = nodes.data?.find((n) => n.local)
  // Without a runner this Knoll needs no runtime and no images: setup starts at Relay.
  const noRunner = !!nodes.data && !local
  const current = noRunner && stage < RELAY ? RELAY : stage
  const first = noRunner ? RELAY : RUNTIME
  // The default runtime, for Continue and the summary. The Runtime step reloads it every 2 s.
  const engines = usePoll(
    async (signal) => (local ? client.engines(local.id, signal) : []),
    local && current === RUNTIME ? 2000 : 0,
    `onboarding-engines:${local?.id ?? ''}:${current}`,
  )
  const def = engines.data?.find((e) => e.default)

  const setStage = (n: number) => {
    sessionStorage.setItem(STAGE_KEY, String(n))
    setStageRaw(n)
  }
  const skip = () => {
    setSkipped((s) => ({ ...s, [current]: true }))
    setStage(current + 1)
  }
  const next = () => {
    setSkipped((s) => ({ ...s, [current]: false }))
    setStage(current + 1)
  }

  const finish = async () => {
    setFinishing(true)
    setError(null)
    try {
      const saved = await client.saveSettings({ ...(await client.settings()), onboarded: true })
      sessionStorage.removeItem(STAGE_KEY)
      onDone(saved)
    } catch (err) {
      setError(err)
      setFinishing(false)
    }
  }

  const back = current > first && (
    <button type="button" className="btn" onClick={() => setStage(current - 1)}>
      Back
    </button>
  )
  const footer = (done: boolean) => (
    <div className="actions">
      {back}
      {done ? (
        <button type="button" className="btn primary" onClick={next}>
          Continue
        </button>
      ) : (
        <button type="button" className="btn" onClick={skip}>
          Skip
        </button>
      )}
    </div>
  )

  return (
    <main className="onboarding">
      <header className="onboarding-head">
        <div className="with-icon">
          <Logo size={36} />
          <div>
            <h1>Welcome to Knoll</h1>
            <p className="muted small">Set up this machine in a few short steps. You can skip each step.</p>
          </div>
        </div>
        <button type="button" className="btn ghost" disabled={finishing} onClick={() => void finish()}>
          Skip setup
        </button>
      </header>

      <ol className="stepper" aria-label="Setup steps">
        {STAGES.map((label, i) => (
          <li
            key={label}
            className={i === current ? 'current' : i < current ? 'done' : ''}
            aria-current={i === current ? 'step' : undefined}
          >
            <span className="stepper-num" aria-hidden="true">
              {i < current ? <CheckGlyph size={12} /> : i + 1}
            </span>
            {label}
            {i < current && (skipped[i] || (noRunner && i < RELAY)) && <span className="muted small"> · skipped</span>}
          </li>
        ))}
      </ol>
      <p className="sr-only" aria-live="polite">
        Step {current + 1} of {STAGES.length}: {STAGES[current]}
      </p>

      <ErrorNote error={error} />
      {nodes.error ? <ErrorNote error={nodes.error} onRetry={nodes.reload} /> : null}

      {current === RUNTIME && (
        <section className="stack" aria-label="Runtime">
          <p className="narrow">
            Dens run in a runtime. Use Docker if this machine has it, or let Knoll install its own runtime with gVisor
            isolation. Select <strong>Make default</strong> on one of them.
          </p>
          {local && <EnginePicker nodeId={local.id} />}
          {footer(!!def && (def.status === 'running' || !!def.job_id))}
        </section>
      )}

      {current === IMAGES && local && (
        <ImagesStage nodeId={local.id} source={settings.image_source ?? 'release'} footer={footer} />
      )}

      {current === RELAY && (
        <RelayStage
          hasRunner={!!local}
          settings={settings}
          onSettings={setSettings}
          onError={setError}
          footer={footer}
        />
      )}

      {current === AGENTS && (
        <section className="stack" aria-label="AI agents">
          <p className="narrow">
            Connect your AI agents. Knoll installs its skills and its MCP server into an agent, so the agent can create and use dens. Select
            Install for each agent that should use Knoll. You can change this later in Settings.
          </p>
          <AgentsPanel compact onChange={(l) => setAgentsSet(l.harnesses.some((h) => h.found && !agentNeedsInstall(h)))} />
          {footer(agentsSet)}
        </section>
      )}
      {current === DONE && (
        <DoneStage
          runtime={def?.status === 'running' ? def.name : def ? `${def.name}, being set up` : local ? 'Not set up' : 'Not needed'}
          settings={settings}
          back={back}
          finishing={finishing}
          onFinish={() => void finish()}
        />
      )}
    </main>
  )
}

/** Desktop and Shell images of the default runtime: sizes, the source, Prepare, then the jobs. */
function ImagesStage({ nodeId, source, footer }: { nodeId: string; source: ImageSource; footer: (done: boolean) => ReactNode }) {
  const { client } = useApp()
  const [checked, setChecked] = useState<Record<DenKind, boolean>>({ desktop: true, shell: true })
  const [pick, setPick] = useState<ImageSource>(source)
  const engines = usePoll((signal) => client.engines(nodeId, signal), 3000, `onboarding-engines:${nodeId}`)
  const list = engines.data ?? []
  const def = list.find((e) => e.default)
  // Sizes come from the default runtime when it answers, else from any runtime that answers.
  const sizeEngine = def?.status === 'running' ? def.id : (list.find((e) => e.status === 'running')?.id ?? null)
  const images = useImages(nodeId, sizeEngine)
  const prep = usePrepare(nodeId, () => images.reload())
  const image = (k: DenKind) => images.list?.find((i) => i.kind === k)
  const ready = def && sizeEngine === def.id ? KINDS.filter((k) => IMAGE_USABLE.includes(image(k)?.status ?? 'missing')) : []
  const want = KINDS.filter((k) => checked[k] && !ready.includes(k))
  const wantImgs = want.map(image).filter((i): i is ImageStatus => i !== undefined)
  const queued = prep.jobs.length > 0

  return (
    <section className="stack" aria-label="Images">
      <p className="narrow">
        Dens start from the Desktop and Shell images. Download them from the signed Knoll release, or build them on this
        machine.
      </p>
      {engines.data && !def ? (
        <div className="callout" role="note">
          No runtime is the default yet. Go back and select one, or skip this step and prepare the images later on the node
          page.
        </div>
      ) : (
        <>
          <ImageChecks images={images.list} ready={ready} checked={checked} onChange={setChecked} disabled={queued} />
          {want.length > 0 && !queued && <SourceChoice imgs={wantImgs} value={pick} onChange={setPick} />}
          <PrepareProgress nodeRef={nodeId} prep={prep} manage />
          <ErrorNote error={prep.error} />
          {!queued && want.length > 0 && (
            <div className="actions start">
              <button
                type="button"
                className="btn primary"
                disabled={!def || prep.sending || !sourceAvailable(pick, wantImgs)}
                onClick={() => void prep.start({ engine: { id: def!.id }, images: want, source: pick }).then(() => images.reload())}
              >
                {prep.sending ? 'Starting…' : 'Prepare'}
              </button>
            </div>
          )}
          {queued && <p className="muted small">The jobs keep running when you continue. The Jobs panel shows them.</p>}
        </>
      )}
      {footer(queued || (ready.length === KINDS.length && !!def))}
    </section>
  )
}

function RelayStage({
  hasRunner,
  settings,
  onSettings,
  onError,
  footer,
}: {
  hasRunner: boolean
  settings: Settings
  onSettings: (s: Settings) => void
  onError: (err: unknown) => void
  footer: (done: boolean) => ReactNode
}) {
  const { client } = useApp()
  const [addingProfile, setAddingProfile] = useState(false)
  const [addingLink, setAddingLink] = useState(false)
  const [hostBusy, setHostBusy] = useState(false)
  const profiles = usePoll((signal) => client.profiles(signal), 0, 'onboarding-profiles')
  const links = usePoll((signal) => client.links(signal), 0, 'onboarding-links')
  const any = (profiles.data ?? []).length > 0 || (links.data ?? []).length > 0 || !!settings.relay_host

  return (
    <section className="stack" aria-label="Relay">
      <p className="narrow">
        Use Knoll on this machine only, or add relays to reach the nodes of your teams. You can also share this
        machine with a team, so the team can run dens here.
      </p>

      <section className="card stack" aria-label="Relay accounts">
        <div className="row space-between">
          <div>
            <h2 className="h3">Relay accounts</h2>
            <p className="muted small">One profile per account and relay. The knoll command uses the same profiles.</p>
          </div>
          <button type="button" className="btn primary" onClick={() => setAddingProfile(true)}>
            Add profile
          </button>
        </div>
        {(profiles.data ?? []).length === 0 ? (
          <p className="muted small">No relay accounts yet.</p>
        ) : (
          <ul className="plain-list">
            {(profiles.data ?? []).map((p) => (
              <li key={p.name} className="with-icon">
                <strong>{p.user.email}</strong> <span className="muted small">{relayHost(p.relay_url)}</span>
                <ProfileStatus p={p} />
              </li>
            ))}
          </ul>
        )}
      </section>

      {hasRunner && (
        <section className="card stack" aria-label="Shared with">
          <div className="row space-between">
            <div>
              <h2 className="h3">Shared with</h2>
              <p className="muted small">Teams that can run dens on this machine.</p>
            </div>
            <button type="button" className="btn" onClick={() => setAddingLink(true)}>
              Share this machine with a team
            </button>
          </div>
          {(links.data ?? []).length === 0 ? (
            <p className="muted small">No team yet.</p>
          ) : (
            <ul className="plain-list">
              {(links.data ?? []).map((l) => (
                <li key={l.id} className="with-icon">
                  <span className={`status-dot ${l.connected ? 'connected' : 'closed'}`} aria-hidden="true" />
                  <strong>{l.team_name}</strong> <span className="muted small">{relayHost(l.relay_url)}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
      )}

      <section className="card stack" aria-label="Host a relay">
        <label className="inline-field">
          <input
            type="checkbox"
            role="switch"
            checked={!!settings.relay_host}
            aria-checked={!!settings.relay_host}
            disabled={hostBusy}
            onChange={(e) => {
              const relay_host = e.target.checked
              setHostBusy(true)
              onError(null)
              client
                .settings()
                .then((cur) => client.saveSettings({ ...cur, relay_host }))
                .then(onSettings)
                .catch(onError)
                .finally(() => setHostBusy(false))
            }}
          />
          <span>
            <strong>Host a relay here</strong>
            <span className="muted small">
              {' '}
              It keeps its own accounts. By default only this machine connects to it (127.0.0.1:7780).
            </span>
          </span>
        </label>
        <RelaySetupCode settings={settings} />
      </section>

      <AddProfileDialog open={addingProfile} onClose={() => setAddingProfile(false)} onAdded={() => profiles.reload()} />
      <AddLinkDialog open={addingLink} onClose={() => setAddingLink(false)} onAdded={() => links.reload()} />
      {footer(any)}
    </section>
  )
}

function DoneStage({
  runtime,
  settings,
  back,
  finishing,
  onFinish,
}: {
  runtime: string
  settings: Settings
  back: ReactNode
  finishing: boolean
  onFinish: () => void
}) {
  const { client } = useApp()
  const profiles = usePoll((signal) => client.profiles(signal), 0, 'onboarding-profiles')
  const links = usePoll((signal) => client.links(signal), 0, 'onboarding-links')
  const agents = usePoll((signal) => client.agents(signal), 0, 'onboarding-agents')
  const connected = (agents.data?.harnesses ?? []).filter((h) => h.found && (h.mcp?.state === 'installed' || h.skills?.state === 'installed'))
  return (
    <section className="card stack" aria-label="Done">
      <h2>You are ready</h2>
      <dl className="facts wide">
        <div>
          <dt>Runtime</dt>
          <dd>{runtime}</dd>
        </div>
        <div>
          <dt>Relay accounts</dt>
          <dd>
            {(profiles.data ?? []).length
              ? (profiles.data ?? []).map((p) => `${p.user.email} on ${relayHost(p.relay_url)}`).join(', ')
              : 'None: this machine only'}
          </dd>
        </div>
        <div>
          <dt>Shared with</dt>
          <dd>{(links.data ?? []).length ? (links.data ?? []).map((l) => l.team_name).join(', ') : 'None'}</dd>
        </div>
        <div>
          <dt>Relay host</dt>
          <dd>{settings.relay_host ? 'Hosting a relay' : 'Off'}</dd>
        </div>
        <div>
          <dt>AI agents</dt>
          <dd>{connected.length ? connected.map((h) => h.name).join(', ') : 'None'}</dd>
        </div>
      </dl>
      <p className="muted small">You can change all of this later on the node page, under Profiles and in Settings.</p>
      <div className="actions">
        {back}
        <button type="button" className="btn primary" disabled={finishing} onClick={onFinish}>
          {finishing ? 'Opening…' : 'Open Knoll'}
        </button>
      </div>
    </section>
  )
}
