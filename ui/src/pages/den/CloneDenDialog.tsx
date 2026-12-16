import { useEffect, useId, useState, type FormEvent, type ReactNode } from 'react'
import { Link } from 'wouter'
import type { Den, CloneProblem, CloneResponse, CloneRootFS, NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { ImageNeeded } from '../../components/prepare/ImageNeeded'
import { useImages } from '../../hooks/useImages'
import { useNodeRelay } from '../../hooks/useNodeRelay'
import { usePoll } from '../../hooks/usePoll'
import { can } from '../../lib/allowed'
import { CLONE_NOTE, cloneStepLabel, cloneTargets, LIVE_WARNING, linkScoped, planClone, sameNode, type PlannedClone } from '../../lib/clone'
import { FEATURE_SINCE, hasFeature, relayHasFeature, RELAY_FEATURE_SINCE } from '../../lib/features'
import { isolationName } from '../../lib/format'
import { sizeText } from '../../lib/images'
import { versionLabel } from '../../lib/updates'

const NAME_PATTERN = '[a-z0-9\\-]{1,40}'
/** The plan reloads this long after the last field change. */
export const PLAN_DEBOUNCE_MS = 300

interface Props {
  open: boolean
  den: Den
  /** The node of the den. */
  node: NodeSummary
  /** GET /api/v1/nodes: the other nodes of the team can take the clone. */
  nodes: NodeSummary[]
  onClose: () => void
  onCloned: (res: CloneResponse, targetRef: string) => void
}

export function CloneDenDialog({ open, den, node, nodes, onClose, onCloned }: Props) {
  return (
    <Dialog open={open} title={`Clone ${den.name}`} onClose={onClose} wide>
      {/* Mounted only while open, so every opening starts from a clean form. */}
      {open && <CloneForm den={den} node={node} nodes={nodes} onClose={onClose} onCloned={onCloned} />}
    </Dialog>
  )
}

const refOf = (n: NodeSummary) => n.ref || n.id

interface PlanState {
  key: string
  data?: PlannedClone
  error?: unknown
}

function CloneForm({ den: b, node: src, nodes, onClose, onCloned }: Omit<Props, 'open'>) {
  const { client } = useApp()
  const id = useId()
  const targets = cloneTargets(src, nodes, linkScoped(src))
  const [dstRef, setDstRef] = useState(refOf(src))
  const dst = targets.find((n) => refOf(n) === dstRef) ?? src
  const same = sameNode(src, dst)
  const [name, setName] = useState('')
  const [engineId, setEngineId] = useState('')
  const [isolation, setIsolation] = useState('auto')
  const [rootFS, setRootFS] = useState<CloneRootFS>('keep')
  const [live, setLive] = useState(false)
  // A stop deletes a den with Delete when stopped: Knoll always copies it while it runs.
  const temporary = !!b.delete_on_stop
  const running = b.state === 'running'
  const copyLive = running && (live || temporary)
  const withDeleteOnStop = hasFeature(dst, 'delete_on_stop')
  const [deleteOnStop, setDeleteOnStop] = useState(false)

  const nr = useNodeRelay(src)
  const relayInfo = usePoll(() => (nr && !same ? nr.relay.info() : Promise.resolve(null)), 0, `clone-relay:${nr?.relay.prefix ?? ''}:${same}`)
  const relayClone = same ? undefined : relayInfo.data ? relayHasFeature(relayInfo.data, 'clone') : undefined

  const req = {
    name: name.trim() || undefined,
    engine: engineId || undefined,
    isolation: isolation === 'auto' ? undefined : isolation,
    root_fs: rootFS === 'drop' ? rootFS : undefined,
    live: copyLive ? true : undefined,
    delete_on_stop: deleteOnStop && withDeleteOnStop ? true : undefined,
  }
  const [imagesKey, setImagesKey] = useState('')
  const key = JSON.stringify([refOf(dst), req, relayClone, imagesKey])
  const [state, setState] = useState<PlanState>({ key: '' })
  useEffect(() => {
    const ctl = new AbortController()
    const timer = window.setTimeout(() => {
      planClone(client, src, b, dst, req, relayClone, ctl.signal).then(
        (data) => !ctl.signal.aborted && setState({ key, data }),
        (error: unknown) => !ctl.signal.aborted && setState({ key, error }),
      )
    }, PLAN_DEBOUNCE_MS)
    return () => {
      window.clearTimeout(timer)
      ctl.abort()
    }
    // key holds every input of the plan.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])
  const fresh = state.key === key
  const pc = state.data
  const plan = pc?.plan
  const blockers = plan?.blockers ?? []
  const archBlocker = blockers.find((p) => p.code === 'arch_mismatch')

  const imageBlocker = blockers.find((p) => p.code === 'image_missing')
  const images = useImages(refOf(dst), imageBlocker?.engine ?? null)
  const img = images.list?.find((i) => i.kind === (imageBlocker?.kind ?? b.kind))
  const imgKey = img ? `${img.engine}:${img.status}` : ''
  if (imageBlocker && imgKey !== imagesKey) setImagesKey(imgKey)

  const engines = (dst.engines ?? []).filter((e) => e.ready)
  const engine = engines.find((e) => e.id === (engineId || plan?.engine))
  const isolations = ['auto', ...(engine?.isolations ?? []).filter((r) => r !== 'auto')]
  // The files outside /home/knoll run only on the CPU architecture of the source image, also after "Do not copy".
  const targetArch = engine?.arch || dst.arch
  const archText =
    archBlocker?.message ??
    (pc?.source?.arch && targetArch && pc.source.arch !== targetArch
      ? `The files outside /home/knoll are for ${pc.source.arch}. ${dst.name} runs ${targetArch}: only /home/knoll can go.`
      : undefined)

  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const ready = fresh && !!pc && blockers.length === 0
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!ready) return
    setBusy(true)
    setError(null)
    try {
      onCloned(await client.cloneDen(refOf(src), b.id, pc.request), refOf(dst))
      onClose()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const chooseTarget = (ref: string) => {
    setDstRef(ref)
    setEngineId('')
    setIsolation('auto')
    setError(null)
  }

  // Shown above: the downtime line, the live callout and the fixed note.
  const warnings = (plan?.warnings ?? []).filter(
    (w) => !['downtime', 'not_copied'].includes(w.code) && !(w.code === 'live' && copyLive) && !(w.code === 'temporary' && temporary),
  )
  return (
    <form className="stack clone-form" onSubmit={(e) => void submit(e)} aria-busy={!fresh}>
      <div className="row">
        <label className="field">
          <span className="label">Name</span>
          <input
            value={name}
            onChange={(e) => setName(e.target.value.toLowerCase())}
            pattern={NAME_PATTERN}
            maxLength={40}
            placeholder={plan?.name ?? `${b.name}-copy`}
            aria-describedby={`${id}-name-help`}
            autoComplete="off"
            spellCheck={false}
          />
          <span id={`${id}-name-help`} className="help">
            Empty: {plan?.name ?? `${b.name}-copy`}. Must be unique on the node.
          </span>
        </label>
        <label className="field">
          <span className="label">Node</span>
          <select value={refOf(dst)} disabled={targets.length < 2} onChange={(e) => chooseTarget(e.target.value)}>
            {targets.map((n) => (
              <option key={refOf(n)} value={refOf(n)}>
                {sameNode(n, src) ? `${n.name} (this den's node)` : n.name}
                {hasFeature(n, 'clone') ? '' : ' · needs an upgrade'}
              </option>
            ))}
          </select>
          {!linkScoped(src) && <span className="help">This den is local to {src.name}: it clones only on this node.</span>}
        </label>
      </div>
      <div className="row">
        <label className="field">
          <span className="label">Runtime</span>
          <select value={engine?.id ?? ''} disabled={engines.length < 2} onChange={(e) => setEngineId(e.target.value)}>
            {!engine && <option value="">{plan?.engine || 'Default'}</option>}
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
                {r === 'auto' ? `Default: ${isolationName(plan?.isolation || b.isolation)}` : isolationName(r)}
              </option>
            ))}
          </select>
        </label>
      </div>

      <fieldset className="field">
        <legend className="label">Files outside /home/knoll</legend>
        <div className="segmented compact" role="radiogroup" aria-label="Files outside /home/knoll">
          {(['keep', 'drop'] as const).map((v) => (
            <button
              key={v}
              type="button"
              role="radio"
              aria-checked={rootFS === v}
              className={rootFS === v ? 'active' : ''}
              disabled={v === 'keep' && !!archText}
              onClick={() => setRootFS(v)}
            >
              {v === 'keep' ? 'Copy' : 'Do not copy'}
            </button>
          ))}
        </div>
        <span className="help" data-testid="rootfs-help">
          {archText
            ? archText
            : rootFS === 'keep'
              ? 'Installed packages and changes in /etc, /opt and other folders go with the clone.'
              : 'The clone starts from the base image. Only /home/knoll is copied.'}
        </span>
      </fieldset>

      {running && (
        <label className="check-row">
          <input
            type="checkbox"
            checked={copyLive}
            disabled={temporary}
            aria-describedby={temporary ? `${id}-live-help` : undefined}
            onChange={(e) => setLive(e.target.checked)}
          />
          <span>Copy while it runs</span>
        </label>
      )}
      {running && temporary && (
        <span id={`${id}-live-help`} className="help" data-testid="temporary-help">
          {b.name} has Delete when stopped: a stop would delete it, so Knoll copies it while it runs.
        </span>
      )}
      {copyLive && (
        <div className="callout warn" role="note" data-testid="live-warning">
          {LIVE_WARNING}
        </div>
      )}
      <div className="field">
        <label className="check-row">
          <input
            type="checkbox"
            checked={deleteOnStop && withDeleteOnStop}
            disabled={!withDeleteOnStop}
            aria-describedby={`${id}-rm-help`}
            onChange={(e) => setDeleteOnStop(e.target.checked)}
          />
          <span>Delete when stopped</span>
        </label>
        <span id={`${id}-rm-help`} className="help">
          {withDeleteOnStop
            ? `The clone exists only while it runs: any stop deletes it with its files. Restart keeps it. The clone does not get this setting from ${b.name}.`
            : `Delete when stopped needs Knoll ${versionLabel(FEATURE_SINCE.delete_on_stop)} on ${dst.name}.`}
        </span>
      </div>

      <section className="clone-plan card" aria-label="Plan" aria-live="polite">
        {!fresh && <p className="muted small">Checking the plan…</p>}
        {fresh && <ErrorNote error={state.error} />}
        {fresh && plan && (
          <>
            {blockers.length === 0 && (
              <p>
                {plan.downtime_sec > 0 ? (
                  <strong>
                    {b.name} stops for about {plan.downtime_sec} s while Knoll copies it.
                  </strong>
                ) : (
                  <>{b.name} does not stop.</>
                )}{' '}
                {plan.transfer_bytes > 0 && <>About {sizeText(plan.transfer_bytes)} to copy, before compression.</>}
              </p>
            )}
            {blockers.length === 0 && (plan.steps ?? []).length > 0 && (
              <ol className="clone-steps small">
                {(plan.steps ?? []).map((s) => (
                  <li key={s}>{cloneStepLabel(s, b.name, plan, dst.name)}</li>
                ))}
              </ol>
            )}
            {blockers.map((p) => (
              <Blocker
                key={p.code + p.message}
                problem={p}
                src={src}
                dst={dst}
                onDrop={() => setRootFS('drop')}
                onStop={temporary ? undefined : () => setLive(false)}
                onClose={onClose}
                image={
                  p.code === 'image_missing' && img ? (
                    <ImageNeeded
                      img={img}
                      ctl={images}
                      manage={can(dst.allowed, 'manage')}
                      mode={dst.image_update_mode}
                      nodeName={dst.name}
                      teamName={dst.team_name}
                      nodeRef={refOf(dst)}
                    />
                  ) : null
                }
              />
            ))}
            {warnings.map((w) => (
              <p key={w.code + w.message} className="small muted" data-testid="clone-warning">
                {w.message}
              </p>
            ))}
          </>
        )}
        <p className="small clone-note" data-testid="clone-note">
          {CLONE_NOTE} Secrets are not copied: attach them on the clone.
        </p>
      </section>

      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || !ready}>
          {busy ? 'Starting…' : 'Clone'}
        </button>
      </div>
    </form>
  )
}

interface BlockerProps {
  problem: CloneProblem
  src: NodeSummary
  dst: NodeSummary
  /** The prepare UI of a missing image. */
  image: ReactNode
  onDrop: () => void
  /** Absent: the den cannot stop for the copy. */
  onStop?: () => void
  onClose: () => void
}

/** One blocker of the plan, with the action that removes it when there is one. */
function Blocker({ problem: p, src, dst, image, onDrop, onStop, onClose }: BlockerProps) {
  const old = !hasFeature(src, 'clone') ? src : !hasFeature(dst, 'clone') ? dst : undefined
  return (
    <div className="callout error stack clone-blocker" role="alert" data-code={p.code}>
      <span>{p.message}</span>
      {p.code === 'needs_upgrade' &&
        (old ? (
          <NeedsUpgrade node={old} feature="clone" />
        ) : (
          <span className="chip warn-chip">Needs Knoll {versionLabel(RELAY_FEATURE_SINCE.clone)} on the relay</span>
        ))}
      {p.code === 'arch_mismatch' && (
        <button type="button" className="btn small" onClick={onDrop}>
          Copy only /home/knoll
        </button>
      )}
      {p.code === 'live_unsupported' && onStop && (
        <button type="button" className="btn small" onClick={onStop}>
          Stop it for the copy
        </button>
      )}
      {p.code === 'engine_not_ready' && (
        <Link href={`/nodes/${encodeURIComponent(dst.ref || dst.id)}/runtimes`} onClick={onClose}>
          Set up the runtime
        </Link>
      )}
      {image}
    </div>
  )
}
