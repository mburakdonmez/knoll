import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { Link } from 'wouter'
import { FEATURE_SINCE, hasFeature, RELAY_FEATURE_SINCE } from '../lib/features'
import type { ActivityMode, Den, DenKind, Capacity, CreateDenRequest, NodeEngine, NodeInfo, NodeLink, NodeSummary, Resources } from '../api/types'
import { ACTIVITY_DEFAULTS, activityDefaults } from '../api/activity'
import { imageMissing } from '../api/client'
import { DEN_ARCHIVE_EXT, importDen, type ImportUpload } from '../api/denArchive'
import { useApp } from '../app-context'
import { Dialog } from '../components/Dialog'
import { ErrorNote } from '../components/ErrorNote'
import { KindIcon } from '../components/Icons'
import { NeedsUpgrade } from '../components/fleet/Upgrade'
import { ImageNeeded } from '../components/prepare/ImageNeeded'
import { SecretRefsEditor } from '../components/SecretRefsEditor'
import { useImages } from '../hooks/useImages'
import { usePoll } from '../hooks/usePoll'
import { useSecretsGate } from '../hooks/useSecretsGate'
import { can } from '../lib/allowed'
import { nodePlace } from '../lib/dens'
import { isolationName, relayHost } from '../lib/format'
import { IMAGE_BUSY, IMAGE_USABLE, sizeText } from '../lib/images'
import { checkRows, refsFromRows, type SecretRow } from '../lib/secrets'
import { versionLabel } from '../lib/updates'
import { plansOn } from '../lib/seats'
import { DETAILED_WARNING, detailedLimitText } from './den/activity/format'

const DISPLAY_SIZES = ['1280x800', '1024x768', '1440x900', '1600x900', '1920x1080'] as const
const NAME_PATTERN = '[a-z0-9\\-]{1,40}'
/** Lowest memory the node accepts is 64 MB. The dialog asks for GB with one decimal. */
const MIN_MEMORY_GB = 0.1

/** GB with at most one decimal, rounded down, so the value never exceeds mb. */
function floorGb(mb: number): number {
  return Math.floor((mb / 1024) * 10) / 10
}

function cpuText(r: Resources | undefined): string {
  return r?.cpus ? String(r.cpus) : ''
}

function memoryText(r: Resources | undefined): string {
  return r?.memory_mb ? String(floorGb(r.memory_mb)) : ''
}

function kindsOf(e: NodeEngine | undefined): DenKind[] {
  return e?.kinds?.length ? e.kinds : ['desktop', 'shell']
}

/** Why the CPUs or memory cannot be used, or null. An empty field takes the kind default. */
function resourceProblem(cpus: string, memoryGb: string, capacity?: Capacity): string | null {
  if (cpus.trim()) {
    const n = Number(cpus)
    if (!Number.isFinite(n) || n < 0.01) return 'Set 0.01 CPUs or more.'
    if (capacity?.cpus && n > capacity.cpus) return `This node has ${capacity.cpus} CPUs.`
  }
  if (memoryGb.trim()) {
    const gb = Number(memoryGb)
    if (!/^\d+(\.\d)?$/.test(memoryGb.trim())) return 'Set the memory in GB with one decimal or less.'
    if (gb < MIN_MEMORY_GB) return `Set ${MIN_MEMORY_GB} GB of memory or more.`
    if (capacity?.memory_mb && gb > floorGb(capacity.memory_mb)) {
      return `This node has ${floorGb(capacity.memory_mb)} GB of memory.`
    }
  }
  return null
}

interface Props {
  open: boolean
  /** GET /api/v1/nodes; the runner choice offers those with "create". */
  nodes: NodeSummary[]
  /** Ref of the runner to select first, for example the node of the page. */
  initialRef?: string
  onClose: () => void
  onCreated: (b: Den, nodeRef: string) => void
}

type Source = 'new' | 'import'

export function CreateDenDialog({ open, nodes, initialRef, onClose, onCreated }: Props) {
  const [source, setSource] = useState<Source>('new')
  // An import that runs locks the choice: a switch would cancel it.
  const [importing, setImporting] = useState(false)
  const close = () => {
    setSource('new')
    onClose()
  }
  const form = { nodes, initialRef, onClose: close, onCreated }
  return (
    <Dialog open={open} title="New den" onClose={close}>
      {/* Mounted only while open, so every opening starts from a clean form. */}
      {open && (
        <>
          <div className="segmented compact den-source" role="radiogroup" aria-label="Den source">
            {(['new', 'import'] as const).map((s) => (
              <button
                key={s}
                type="button"
                role="radio"
                aria-checked={source === s}
                className={source === s ? 'active' : ''}
                disabled={importing}
                onClick={() => setSource(s)}
              >
                {s === 'new' ? 'Empty den' : 'Import an archive'}
              </button>
            ))}
          </div>
          {source === 'new' ? <CreateForm {...form} /> : <ImportForm {...form} onBusy={setImporting} />}
        </>
      )}
    </Dialog>
  )
}

const refOf = (n: NodeSummary) => n.ref || n.id
const readyEngines = (n: NodeSummary) => (n.engines ?? []).filter((e) => e.ready).sort((a, b) => Number(b.default) - Number(a.default))

/** The nodes a den may go to: "create" allowed, this machine first, online first, then by name. */
function runnerChoices(nodes: NodeSummary[]): NodeSummary[] {
  const rank = (n: NodeSummary) => (n.online || n.local ? 0 : 2) + (n.via === 'local' ? 0 : 1)
  return nodes.filter((n) => can(n.allowed, 'create')).sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name))
}

/** The group of a node in the runner select. */
function groupLabel(n: NodeSummary): string {
  const p = nodePlace(n)
  return p.detail ? `${p.label} · ${p.detail}` : p.label
}

/** Runner groups for the select: this machine, then one per team. */
function runnerGroups(runners: NodeSummary[]) {
  const groups = new Map<string, { label: string; nodes: NodeSummary[] }>()
  for (const n of runners) {
    const { key } = nodePlace(n)
    const g = groups.get(key) ?? { label: groupLabel(n), nodes: [] }
    g.nodes.push(n)
    groups.set(key, g)
  }
  return [...groups.values()]
}

function runnerText(n: NodeSummary): string {
  const engines = readyEngines(n).map((e) => e.name)
  const state = !n.online && !n.local ? 'offline' : engines.length === 0 ? 'no runtime' : n.ready ? 'ready' : 'not prepared'
  return [n.name, engines.join(', '), state].filter(Boolean).join(' · ')
}

function CreateForm({ nodes, initialRef, onClose, onCreated }: Omit<Props, 'open'>) {
  const { client, reloadMe } = useApp()
  const runners = runnerChoices(nodes)
  const usable = (n: NodeSummary) => (n.online || n.local) && readyEngines(n).length > 0
  const [chosenRef, setChosenRef] = useState(() =>
    initialRef && runners.some((n) => refOf(n) === initialRef) ? initialRef : '',
  )
  // Until the user picks, follow the first usable runner (the node list may load after the dialog opens).
  const runner = runners.find((n) => refOf(n) === chosenRef) ?? runners.find(usable) ?? runners[0]
  const nodeRef = runner ? refOf(runner) : ''
  const info = usePoll(
    async (signal): Promise<NodeInfo | undefined> => (nodeRef ? client.node(nodeRef, signal) : undefined),
    0,
    `create-node:${nodeRef}`,
  )
  const offline = !!runner && !runner.online && !runner.local
  const engines = (info.data?.engines ?? runner?.engines ?? []).filter((e) => e.ready)
  const [engineId, setEngineId] = useState('')
  const engine = engines.find((e) => e.id === engineId) ?? engines.find((e) => e.default) ?? engines[0]
  const kinds = kindsOf(engine)
  const [kind, setKind] = useState<DenKind>(kinds.includes('desktop') ? 'desktop' : kinds[0])
  const [name, setName] = useState('')
  const [isolation, setIsolation] = useState('auto')
  const [image, setImage] = useState('')
  const defaults = engine?.default_resources
  const capacity = engine?.capacity
  const [cpus, setCpus] = useState(() => cpuText(defaults?.[kind]))
  const [memoryGb, setMemoryGb] = useState(() => memoryText(defaults?.[kind]))
  // A field the user changed keeps its value when the kind or the runtime changes.
  const [edited, setEdited] = useState({ cpus: false, memory: false })
  const [display, setDisplay] = useState<string>(DISPLAY_SIZES[0])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const id = useId()
  const mayManage = can(runner?.allowed, 'manage')
  const [secretRows, setSecretRows] = useState<SecretRow[]>([])
  const secrets = useSecretsGate(runner, info.data)
  const withActivity = hasFeature(info.data ?? runner, 'activity')
  const [activityMode, setActivityMode] = useState<ActivityMode>('basic')
  const withDeleteOnStop = hasFeature(info.data ?? runner, 'delete_on_stop')
  const [deleteOnStop, setDeleteOnStop] = useState(false)
  const detailed = withActivity && activityMode === 'detailed'
  const activityDefs = usePoll(
    async (signal) => (detailed ? activityDefaults(client, nodeRef, signal) : undefined),
    0,
    `create-activity:${nodeRef}:${detailed}`,
  )
  // The node defaults, or the documented defaults when the node does not answer.
  const activitySettings = activityDefs.data ?? ACTIVITY_DEFAULTS

  const custom = image.trim() !== ''
  // The knoll image of the kind must be ready on the runtime. A custom image skips the check.
  const withImages = hasFeature(info.data ?? runner, 'images')
  const images = useImages(nodeRef, custom || !engine || offline || !withImages ? null : engine.id)
  const img = images.list?.find((i) => i.kind === kind)
  // When the image list does not load, the node decides at create. An outdated image starts the den until its update.
  const imageReady =
    custom || !withImages || IMAGE_USABLE.includes(img?.status ?? 'missing') || (images.list === undefined && !!images.loadError)

  const isolations = ['auto', ...(engine?.isolations ?? []).filter((r) => r !== 'auto')]
  const problem = resourceProblem(cpus, memoryGb, capacity)

  const refill = (e: NodeEngine | undefined, k: DenKind) => {
    if (!edited.cpus) setCpus(cpuText(e?.default_resources?.[k]))
    if (!edited.memory) setMemoryGb(memoryText(e?.default_resources?.[k]))
  }
  const chooseKind = (k: DenKind) => {
    setKind(k)
    refill(engine, k)
  }
  const chooseEngine = (e: NodeEngine | undefined) => {
    const k = kindsOf(e).includes(kind) ? kind : kindsOf(e)[0]
    setEngineId(e?.id ?? '')
    setKind(k)
    if (!(e?.isolations ?? []).includes(isolation)) setIsolation('auto')
    refill(e, k)
    setError(null)
  }
  const chooseRunner = (ref: string) => {
    const n = runners.find((x) => refOf(x) === ref)
    setChosenRef(ref)
    setSecretRows([])
    chooseEngine(n ? readyEngines(n)[0] : undefined)
  }

  const kindLabel = kind === 'desktop' ? 'Desktop' : 'Shell'
  const blockedReason = !runner
    ? 'No node lets you create dens. Ask a team manager for the create permission.'
    : offline
      ? `${runner.name} is offline.`
      : !engine
        ? `${runner.name} has no runtime.`
        : problem
          ? problem
          : !imageReady
            ? img && IMAGE_BUSY.includes(img.status)
              ? `The ${kindLabel} image is not ready yet. Create unlocks when it is.`
              : `The ${kindLabel} image is not on ${engine.name} of ${runner.name}.${mayManage ? ' Download or build it above.' : ' Ask a team manager to prepare it.'}`
            : undefined

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!runner) return
    const sendSecrets = !secrets.gate && secretRows.length > 0
    const rowsProblem = sendSecrets ? checkRows(secretRows) : null
    if (rowsProblem) {
      setError(new Error(rowsProblem))
      return
    }
    setBusy(true)
    setError(null)
    const req: CreateDenRequest = { kind }
    if (sendSecrets) req.secrets = refsFromRows(secretRows)
    if (engine) req.engine = engine.id
    if (name.trim()) req.name = name.trim()
    if (isolation !== 'auto') req.isolation = isolation
    if (custom) req.image = image.trim()
    if (detailed) req.activity = { ...activitySettings, mode: 'detailed' }
    if (deleteOnStop && withDeleteOnStop) req.delete_on_stop = true
    const resources: Resources = {}
    const def = defaults?.[kind]
    if (cpus.trim()) resources.cpus = Number(cpus)
    // An untouched field sends the exact default, not the rounded GB of the field.
    if (!edited.memory && def?.memory_mb) resources.memory_mb = def.memory_mb
    else if (memoryGb.trim()) resources.memory_mb = Math.round(Number(memoryGb) * 1024)
    if (resources.cpus || resources.memory_mb) req.resources = resources
    if (kind === 'desktop') {
      const [w, h] = display.split('x').map(Number)
      req.display = { width: w, height: h }
    }
    try {
      const b = await client.createDen(nodeRef, req)
      onCreated(b, nodeRef)
      void reloadMe().catch(() => {})
      onClose()
    } catch (err) {
      setError(err)
      // The image is gone since the list loaded: the fresh list shows the options.
      if (imageMissing(err)) images.reload()
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={(e) => void submit(e)}>
      <PlanLimit />
      <RunnerField
        runners={runners}
        runner={runner}
        noRuntime={!!runner && !offline && engines.length === 0}
        onChoose={chooseRunner}
        onClose={onClose}
      />
      {runner?.via === 'local' && <LocalDenNote runner={runner} runners={runners} />}

      <fieldset className="field">
        <legend className="label">Kind</legend>
        <div className="kind-options">
          {kinds.map((k) => (
            <label key={k} className={kind === k ? 'kind-option selected' : 'kind-option'}>
              <input type="radio" name={`${id}-kind`} value={k} checked={kind === k} onChange={() => chooseKind(k)} />
              <KindIcon kind={k} size={22} />
              <span>
                <strong>{k === 'desktop' ? 'Desktop' : 'Shell'}</strong>
                <span className="muted small">
                  {k === 'desktop' ? 'XFCE desktop in the browser, with a terminal' : 'Terminal only, no display'}
                </span>
              </span>
            </label>
          ))}
        </div>
      </fieldset>

      {!custom && engine && !offline && runner && (
        img ? (
          <ImageNeeded
            img={img}
            ctl={images}
            manage={mayManage}
            source={info.data?.image_source}
            mode={info.data?.image_update_mode ?? runner.image_update_mode}
            nodeName={runner.name}
            teamName={runner.team_name}
            nodeRef={nodeRef}
          />
        ) : (
          !images.loadError && (
            <p className="muted small" data-testid="create-image-loading">
              Checking the image…
            </p>
          )
        )
      )}

      <label className="field">
        <span className="label">Name</span>
        <input
          value={name}
          onChange={(e) => setName(e.target.value.toLowerCase())}
          pattern={NAME_PATTERN}
          maxLength={40}
          placeholder="Generated when empty"
          aria-describedby={`${id}-name-help`}
          autoComplete="off"
          spellCheck={false}
        />
        <span id={`${id}-name-help`} className="help">
          Lowercase letters, digits and dashes. Must be unique on the node.
        </span>
      </label>

      <div className="row">
        <label className="field">
          <span className="label">Runtime</span>
          <select
            value={engine?.id ?? ''}
            disabled={engines.length < 2}
            onChange={(e) => chooseEngine(engines.find((x) => x.id === e.target.value))}
          >
            {engines.map((e) => (
              <option key={e.id} value={e.id}>
                {e.name}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span className="label">Isolation</span>
          <select value={isolation} onChange={(e) => setIsolation(e.target.value)}>
            {isolations.map((r) => (
              <option key={r} value={r}>
                {r === 'auto' && engine?.default_isolation ? `Default: ${isolationName(engine.default_isolation)}` : isolationName(r)}
              </option>
            ))}
          </select>
        </label>
        {kind === 'desktop' && (
          <label className="field">
            <span className="label">Display size</span>
            <select value={display} onChange={(e) => setDisplay(e.target.value)}>
              {DISPLAY_SIZES.map((d) => (
                <option key={d} value={d}>
                  {d.replace('x', ' × ')}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>

      <div className="row">
        <label className="field">
          <span className="label">CPUs</span>
          <span className="unit-field-box">
            <input
              type="number"
              min={0.01}
              max={capacity?.cpus || undefined}
              step="any"
              inputMode="decimal"
              value={cpus}
              placeholder={cpuText(defaults?.[kind])}
              aria-invalid={problem ? true : undefined}
              aria-describedby={problem ? `${id}-problem` : undefined}
              onChange={(e) => {
                setCpus(e.target.value)
                setEdited((s) => ({ ...s, cpus: true }))
              }}
            />
            {!!capacity?.cpus && <span className="unit">of {capacity.cpus}</span>}
          </span>
        </label>
        <label className="field">
          <span className="label">Memory (GB)</span>
          <span className="unit-field-box">
            <input
              type="number"
              min={MIN_MEMORY_GB}
              max={capacity?.memory_mb ? floorGb(capacity.memory_mb) : undefined}
              step={0.1}
              inputMode="decimal"
              value={memoryGb}
              placeholder={memoryText(defaults?.[kind])}
              aria-invalid={problem ? true : undefined}
              aria-describedby={problem ? `${id}-problem` : undefined}
              onChange={(e) => {
                setMemoryGb(e.target.value)
                setEdited((s) => ({ ...s, memory: true }))
              }}
            />
            {!!capacity?.memory_mb && <span className="unit">of {floorGb(capacity.memory_mb)} GB</span>}
          </span>
        </label>
      </div>
      {problem && (
        <p id={`${id}-problem`} className="field-problem small" role="status">
          {problem}
        </p>
      )}

      <div className="field">
        <label className="inline-field">
          <input
            type="checkbox"
            checked={deleteOnStop && withDeleteOnStop}
            disabled={!withDeleteOnStop}
            aria-describedby={`${id}-rm-help`}
            onChange={(e) => setDeleteOnStop(e.target.checked)}
          />
          <span>Delete when stopped</span>
        </label>
        {withDeleteOnStop ? (
          <span id={`${id}-rm-help`} className="help">
            The den exists only while it runs. Any stop deletes it with its files: Stop, the end of its main
            program, or a stop of the runtime or the computer. Restart keeps it.
          </span>
        ) : (
          <p id={`${id}-rm-help`} className="muted small">
            Delete when stopped needs a newer Knoll on this node.{' '}
            <NeedsUpgrade
              node={runner && { ...runner, version: info.data?.version ?? runner.version, api_features: info.data?.api_features ?? runner.api_features }}
              feature="delete_on_stop"
            />
          </p>
        )}
      </div>

      <details className="advanced">
        <summary className="small">Advanced</summary>
        <label className="field">
          <span className="label">Custom image</span>
          <input
            value={image}
            onChange={(e) => setImage(e.target.value)}
            placeholder={`knoll/${kind}`}
            aria-describedby={`${id}-image-help`}
            autoComplete="off"
            spellCheck={false}
          />
          <span id={`${id}-image-help`} className="help">
            The node pulls it at create. Empty: the prepared Knoll image.
          </span>
        </label>
        <fieldset className="field secrets-fieldset">
          <legend className="label">Secrets</legend>
          {secrets.gate ? (
            <p className="muted small" data-testid="secrets-gate">
              {secrets.gate.reason}{' '}
              {secrets.gate.needs === 'node' && (
                <NeedsUpgrade
                  node={runner && { ...runner, version: info.data?.version ?? runner.version, api_features: info.data?.api_features ?? runner.api_features }}
                  feature="secrets"
                />
              )}
              {secrets.gate.needs === 'relay' && <span className="chip warn-chip">Needs Knoll {versionLabel(RELAY_FEATURE_SINCE.secrets)}</span>}
            </p>
          ) : (
            <>
              <SecretRefsEditor rows={secretRows} onChange={setSecretRows} secrets={secrets.usable} disabled={busy} />
              <span className="help">The node gets the values at each start. Files go to /run/knoll/secrets.</span>
              <ErrorNote error={secrets.error} />
            </>
          )}
        </fieldset>
        <fieldset className="field">
          <legend className="label">Activity log</legend>
          <div className="segmented compact activity-create-mode" role="radiogroup" aria-label="Activity log">
            {(['basic', 'detailed'] as const).map((m) => (
              <button
                key={m}
                type="button"
                role="radio"
                aria-checked={activityMode === m}
                className={activityMode === m ? 'active' : ''}
                disabled={!withActivity}
                onClick={() => setActivityMode(m)}
              >
                {m === 'basic' ? 'Basic' : 'Detailed'}
              </button>
            ))}
          </div>
          {!withActivity ? (
            <p className="muted small">
              The activity log needs a newer Knoll.{' '}
              <NeedsUpgrade
                node={runner && { ...runner, version: info.data?.version ?? runner.version, api_features: info.data?.api_features ?? runner.api_features }}
                feature="activity"
              />
            </p>
          ) : detailed ? (
            <div className="callout warn stack" role="note">
              <strong>{DETAILED_WARNING}</strong>
              <span className="small">{detailedLimitText(activitySettings)}</span>
            </div>
          ) : (
            <span className="help">Basic logs actions: starts, commands, files, ports, display connections.</span>
          )}
        </fieldset>
      </details>

      <ErrorNote error={error} />

      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button
          type="submit"
          className="btn primary"
          disabled={busy || !!blockedReason}
          title={blockedReason}
          aria-describedby={blockedReason ? `${id}-blocked` : undefined}
        >
          {busy ? 'Creating…' : 'Create den'}
        </button>
      </div>
      {blockedReason && blockedReason !== problem && (
        <p id={`${id}-blocked`} className="create-blocked small" data-testid="create-blocked">
          {blockedReason}
        </p>
      )}
    </form>
  )
}

/** The plan of the current team limits relay-context creates and imports only, and only with plans on. */
function PlanLimit() {
  const { me } = useApp()
  const plan = me.context === 'relay' && plansOn(me.team) ? me.team?.plan : undefined
  const usage = me.team?.usage
  if (!plan?.max_dens || !usage || usage.dens < plan.max_dens) return null
  return (
    <div className="callout warn" role="note">
      The plan of this team allows {plan.max_dens} dens and the team has {usage.dens}. Delete a den first, or the relay
      refuses the new one.
    </div>
  )
}

interface RunnerFieldProps {
  runners: NodeSummary[]
  runner: NodeSummary | undefined
  /** The runner is online and has no runtime: link to its runtimes. */
  noRuntime: boolean
  onChoose: (ref: string) => void
  onClose: () => void
}

function RunnerField({ runners, runner, noRuntime, onChoose, onClose }: RunnerFieldProps) {
  const id = useId()
  const nodeRef = runner ? refOf(runner) : ''
  return (
    <div className="field">
      <label className="label" htmlFor={`${id}-runner`}>
        Runner
      </label>
      <select id={`${id}-runner`} value={nodeRef} disabled={runners.length === 0} onChange={(e) => onChoose(e.target.value)}>
        {runners.length === 0 && <option value="">No node</option>}
        {runnerGroups(runners).map((g) => (
          <optgroup key={g.label} label={g.label}>
            {g.nodes.map((n) => (
              <option key={refOf(n)} value={refOf(n)} disabled={!n.online && !n.local}>
                {runnerText(n)}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
      {runner && <RunnerFacts node={runner} />}
      {runner && noRuntime && (
        <p className="small">
          No runtime runs on {runner.name}.{' '}
          <Link href={`/nodes/${encodeURIComponent(nodeRef)}/runtimes`} onClick={onClose}>
            Set one up
          </Link>
        </p>
      )}
    </div>
  )
}

type ImportPhase = 'idle' | 'upload' | 'create'

/** A team that this machine is in: through a link, or on the relay in the process of its hub. */
type LinkedTeam = Pick<NodeLink, 'relay_url' | 'team_id' | 'team_name' | 'connected'>

/** A relay in the note. Plain http shows its scheme: the sign-in form needs it. */
const relayName = (url: string) => (/^http:/i.test(url) ? `http://${relayHost(url)}` : relayHost(url))

/** For a new den on this machine when it is in a team: the den is local. Says how to get it into a team. */
function LocalDenNote({ runner, runners }: { runner: NodeSummary; runners: NodeSummary[] }) {
  const { client } = useApp()
  const list = usePoll((signal) => client.linkList(signal), 0, 'local-den-links').data
  const host = list?.host
  const links: LinkedTeam[] = [
    // This machine is always connected to the relay in the process of its hub.
    ...(host ? [{ ...host, connected: true }] : []),
    // A link from an old config can have no team until its relay answers.
    ...(list?.links ?? []).filter((l) => l.team_id && l.team_id !== host?.team_id),
  ]
  if (links.length === 0) return null
  const teamRunners = runners.filter((n) => links.some((l) => l.team_id === n.team_id))
  const selves = teamRunners.filter((n) => n.via === 'self')
  const inTeam = selves.find((n) => n.online) ?? teamRunners.find((n) => n.online)
  const isOffline = (l: LinkedTeam) => l.team_id !== host?.team_id && (!l.connected || selves.some((n) => n.team_id === l.team_id))
  const names = (list: LinkedTeam[], word: string) =>
    list.map((l) => `${l.team_name || l.team_id} on ${relayName(l.relay_url)}`).join(word)
  const offline = names(links.filter(isOffline), ' and ')
  const online = names(links.filter((l) => !isOffline(l)), ' or ')
  return (
    <div className="callout small" role="note" data-testid="local-den">
      <span>
        This den is local: it is in no team, and team secrets cannot attach to it.{' '}
        {inTeam ? (
          <>
            To make it in a team, choose {inTeam.name} under {groupLabel(inTeam)} in the Runner list.
          </>
        ) : (
          <>
            {offline && (
              <>
                {runner.name} is in {offline}, but it is offline there. To make the den in the team, first look at the connection in{' '}
                <Link href="/settings#shared-with">Shared with</Link>.{' '}
              </>
            )}
            {online && (
              <>
                To make it in {online}, sign in to its relay in <Link href="/profiles?add=1">Profiles</Link>. If you are signed in,
                ask a team manager for the create permission.
              </>
            )}
          </>
        )}
      </span>
    </div>
  )
}

/** Creates a den from a den archive (knoll den export, or Export on a den page). */
function ImportForm({ nodes, initialRef, onClose, onCreated, onBusy }: Omit<Props, 'open'> & { onBusy: (busy: boolean) => void }) {
  const { client, reloadMe } = useApp()
  const id = useId()
  const runners = runnerChoices(nodes)
  const usable = (n: NodeSummary) => (n.online || n.local) && readyEngines(n).length > 0 && hasFeature(n, 'den_archive')
  const [chosenRef, setChosenRef] = useState(() =>
    initialRef && runners.some((n) => refOf(n) === initialRef) ? initialRef : '',
  )
  const runner = runners.find((n) => refOf(n) === chosenRef) ?? runners.find(usable) ?? runners[0]
  const nodeRef = runner ? refOf(runner) : ''
  const offline = !!runner && !runner.online && !runner.local
  const engines = runner ? readyEngines(runner) : []
  const [engineId, setEngineId] = useState('')
  const [name, setName] = useState('')
  const [file, setFile] = useState<File | null>(null)
  const [phase, setPhase] = useState<ImportPhase>('idle')
  const [sent, setSent] = useState(0)
  const [error, setError] = useState<unknown>(null)
  const upload = useRef<ImportUpload | null>(null)
  // A close of the dialog cancels the upload; the node then removes what it got.
  useEffect(() => () => upload.current?.abort(), [])
  const busy = phase !== 'idle'

  const blockedReason = !runner
    ? 'No node lets you create dens. Ask a team manager for the create permission.'
    : offline
      ? `${runner.name} is offline.`
      : !hasFeature(runner, 'den_archive')
        ? `Import needs Knoll ${versionLabel(FEATURE_SINCE.den_archive)} on ${runner.name}.`
        : engines.length === 0
          ? `${runner.name} has no runtime.`
          : !file
            ? 'Choose an archive file.'
            : undefined

  const chooseRunner = (ref: string) => {
    setChosenRef(ref)
    setEngineId('')
    setError(null)
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!file || blockedReason) return
    setError(null)
    setSent(0)
    setPhase('upload')
    onBusy(true)
    const up = importDen(client, nodeRef, file, { name: name.trim() || undefined, runtime: engineId || undefined }, (n) => {
      setSent(n)
      // All bytes are out: the node checks the archive, loads it and starts the den.
      if (n >= file.size) setPhase('create')
    })
    upload.current = up
    try {
      const b = await up.done
      onCreated(b, nodeRef)
      void reloadMe().catch(() => {})
      onClose()
    } catch (err) {
      if (!(err instanceof DOMException && err.name === 'AbortError')) setError(err)
    } finally {
      upload.current = null
      setPhase('idle')
      onBusy(false)
    }
  }

  const pct = file && file.size > 0 ? Math.min(100, (sent / file.size) * 100) : 0
  const defaultEngine = engines.find((x) => x.default) ?? engines[0]
  return (
    <form className="stack" onSubmit={(e) => void submit(e)}>
      <PlanLimit />
      <RunnerField runners={runners} runner={runner} noRuntime={!!runner && !offline && engines.length === 0} onChoose={chooseRunner} onClose={onClose} />
      {runner && !offline && !hasFeature(runner, 'den_archive') && (
        <p className="muted small">
          Import needs a newer Knoll on this node. <NeedsUpgrade node={runner} feature="den_archive" />
        </p>
      )}
      {/* A link in the note leaves the page, which stops an import that runs. */}
      {runner?.via === 'local' && !busy && <LocalDenNote runner={runner} runners={runners} />}

      <label className="field">
        <span className="label">Archive</span>
        <input
          type="file"
          accept=".zst"
          disabled={busy}
          aria-describedby={`${id}-file-help`}
          onChange={(e) => {
            setFile(e.target.files?.[0] ?? null)
            setError(null)
          }}
        />
        <span id={`${id}-file-help`} className="help">
          A {DEN_ARCHIVE_EXT} file from Export on a den page or from <code>knoll den export</code>.
          {file && ` Size: ${sizeText(file.size)}.`}
        </span>
      </label>

      <div className="row">
        <label className="field">
          <span className="label">Name</span>
          <input
            value={name}
            disabled={busy}
            onChange={(e) => setName(e.target.value.toLowerCase())}
            pattern={NAME_PATTERN}
            maxLength={40}
            placeholder="From the archive"
            aria-describedby={`${id}-name-help`}
            autoComplete="off"
            spellCheck={false}
          />
          <span id={`${id}-name-help`} className="help">
            Empty: the name in the archive, or that name with -copy when a den has it.
          </span>
        </label>
        <label className="field">
          <span className="label">Runtime</span>
          <select value={engineId} disabled={busy || engines.length < 2} onChange={(e) => setEngineId(e.target.value)}>
            <option value="">{defaultEngine ? `Default: ${defaultEngine.name}` : 'Default'}</option>
            {engines.map((x) => (
              <option key={x.id} value={x.id}>
                {x.name}
              </option>
            ))}
          </select>
        </label>
      </div>

      <p className="small muted" data-testid="import-note">
        The den gets the files inside and outside /home/knoll, the kind, resources, display, environment, labels and port
        settings of the archive. An archive has no attached secrets, forwards, entrances or routes: add them again on the new
        den. An archive is not signed, and the new den runs its programs: import only archives from people that you trust.
      </p>

      {busy && file && (
        <div className="meter-wrap" data-testid="import-progress" aria-live="polite">
          <div className="meter-label">
            <span>{phase === 'upload' ? 'Uploading the archive' : 'Creating the den'}</span>
            {phase === 'upload' && (
              <span className="muted">
                {sizeText(sent)} of {sizeText(file.size)}
              </span>
            )}
          </div>
          <div
            className={phase === 'upload' ? 'meter' : 'meter indeterminate'}
            role="progressbar"
            aria-label="Import"
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={phase === 'upload' ? Math.round(pct) : undefined}
          >
            <span style={phase === 'upload' ? { width: `${pct}%` } : undefined} />
          </div>
          {phase === 'create' && (
            <span className="help">The node checks the SHA-256 of each part, loads the files and starts the den.</span>
          )}
        </div>
      )}

      <ErrorNote error={error} />

      <div className="actions">
        {busy ? (
          <button type="button" className="btn" onClick={() => upload.current?.abort()}>
            Cancel import
          </button>
        ) : (
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
        )}
        <button
          type="submit"
          className="btn primary"
          disabled={busy || !!blockedReason}
          title={blockedReason}
          aria-describedby={blockedReason ? `${id}-blocked` : undefined}
        >
          {busy ? 'Importing…' : 'Import den'}
        </button>
      </div>
      {blockedReason && (
        <p id={`${id}-blocked`} className="create-blocked small" data-testid="import-blocked">
          {blockedReason}
        </p>
      )}
    </form>
  )
}

/** The chosen runner at a glance: its runtimes, the default first, and whether it can create now. */
function RunnerFacts({ node }: { node: NodeSummary }) {
  const engines = readyEngines(node)
  const offline = !node.online && !node.local
  const [cls, label] = offline
    ? ['state-stopped', 'Offline']
    : engines.length === 0
      ? ['state-error', 'No runtime']
      : node.ready
        ? ['state-running', 'Ready']
        : ['state-creating', 'Not prepared']
  const place = nodePlace(node)
  return (
    <div className="runner-facts" data-testid="runner-facts">
      <span className={`badge ${cls}`}>
        <span className="badge-dot" aria-hidden="true" />
        {label}
      </span>
      {engines.map((e) => (
        <span key={e.id} className={e.default ? 'chip runtime-chip default' : 'chip runtime-chip'}>
          {e.default && (
            <span className="runtime-chip-mark" aria-hidden="true">
              ★
            </span>
          )}
          {e.name}
        </span>
      ))}
      <span className="muted small">{place.detail ? `${place.label} · ${place.detail}` : place.label}</span>
    </div>
  )
}
