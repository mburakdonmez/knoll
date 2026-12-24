import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import type { Engine, EngineAction, EngineActionRequest, EngineStatus } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { isolationName } from '../lib/format'
import { useJobs } from '../lib/jobs'
import { ConfirmDialog } from './ConfirmDialog'
import { ErrorNote } from './ErrorNote'
import { FactChips, RequirementChips } from './engine/Chips'
import { GVisorSection } from './engine/GVisor'
import { EndpointForm, HelpRow, ProblemLine } from './engine/Help'
import { OtherEngines } from './engine/OtherEngines'
import { ResourceFields } from './engine/ResourceFields'
import { BuiltinVersions } from './engine/Versions'
import { JobRow } from './jobs/JobRow'
import {
  hostChips,
  resourceChips,
  resourceInput,
  resourceLimits,
  resourceProblem,
  toResources,
  type ResourceInput,
} from './engine/format'
import { GearGlyph, RefreshGlyph } from './engine/icons'
import { BUSY, PROBLEM_TEXT, STATUS_CLASS, STATUS_LABEL } from './engine/status'

const CANCEL_QUESTION: Partial<Record<EngineStatus, string>> = {
  installing: 'Stop install?',
  starting: 'Stop start?',
}

/** Button order. "cancel" belongs to the progress bar. */
const ACTION_ORDER: readonly EngineAction[] = ['set_default', 'install', 'start', 'refresh', 'stop', 'remove']

const ACTION_LABEL: Record<EngineAction, string> = {
  set_default: 'Make default',
  install: 'Install',
  start: 'Start',
  stop: 'Stop',
  remove: 'Remove',
  refresh: 'Check again',
  cancel: 'Cancel',
  set_isolation: 'Default isolation',
  add_gvisor: 'Add gVisor',
  update_gvisor: 'Update gVisor',
  remove_gvisor: 'Remove gVisor',
  set_auto_update: 'Automatic gVisor update',
}

/** Actions that take the VM size of the builtin engine. */
const SIZED: readonly EngineAction[] = ['set_default', 'install', 'start']

interface Pending {
  /** The card that started the action. */
  origin: string
  engine: string
  action: EngineAction
}

type Run = (origin: string, engine: string, req: EngineActionRequest) => Promise<boolean>

interface PickerProps {
  nodeId: string
  /** Called with every fresh engine list, for callers that react to readiness. */
  onEngines?: (engines: Engine[]) => void
  /** Why engine actions are not allowed (the caller lacks "manage" on the node). */
  deniedReason?: string
  /** Extra content inside each card, for example the images of the runtime. */
  extra?: (e: Engine) => ReactNode
  /** The node has the feature engine_gvisor: default isolation and the gVisor actions. */
  gvisor?: boolean
  /** The node is not this machine. */
  remote?: boolean
}

/** One card per engine ("runtime" in the UI) of a node, with its allowed actions. */
export function EnginePicker({ nodeId, onEngines, deniedReason, extra, gvisor = false, remote = false }: PickerProps) {
  const { client } = useApp()
  const jobs = useJobs()
  const [busy, setBusy] = useState(false)
  const [pending, setPending] = useState<Pending | null>(null)
  // Each error keeps the card status it came with: a new status hides the old error.
  const [errors, setErrors] = useState<Record<string, { error: unknown; status?: EngineStatus } | null>>({})
  const engines = usePoll(
    async (signal) => {
      const list = await client.engines(nodeId, signal)
      setBusy(list.some((e) => BUSY.includes(e.status) || !!e.job_id))
      return list
    },
    busy ? 1000 : 4000,
    `engines:${nodeId}`,
  )

  useEffect(() => {
    if (engines.data) onEngines?.(engines.data)
  }, [engines.data, onEngines])

  const list = engines.data ?? []
  // Recommended only helps the first choice: never once a runtime is the default.
  const hasDefault = list.some((e) => e.default)
  const dockerMissing = list.some((e) => e.id === 'docker' && e.status === 'not_found')

  const update = (next: Engine) => {
    engines.mutate((prev) => prev?.map((x) => (x.id === next.id ? next : x)))
    engines.reload()
  }

  // One action at a time: a card can act on another engine ("Use Built-in" on
  // the Docker card), and the error shows on the card that started the action.
  const run: Run = async (origin, engine, req) => {
    setPending({ origin, engine, action: req.action })
    setErrors((prev) => ({ ...prev, [origin]: null }))
    try {
      update(await client.engineAction(nodeId, engine, req))
      return true
    } catch (err) {
      const status = list.find((x) => x.id === origin)?.status
      setErrors((prev) => ({ ...prev, [origin]: { error: err, status } }))
      return false
    } finally {
      setPending(null)
      jobs?.reload()
    }
  }

  const allowed = (engine: string, action: EngineAction) => !!list.find((e) => e.id === engine)?.actions?.includes(action)

  return (
    <div className="stack">
      <ErrorNote error={engines.error} onRetry={engines.reload} />
      {engines.loading && <p className="muted">Checking runtimes…</p>}
      <div className="engine-grid">
        {list.map((e) => (
          <EngineCard
            key={e.id}
            nodeId={nodeId}
            engine={e}
            recommended={
              !hasDefault &&
              !e.default &&
              e.status !== 'running' &&
              (!!e.recommended || (e.id === 'builtin' && dockerMissing && e.status !== 'unsupported'))
            }
            deniedReason={deniedReason}
            pending={pending}
            error={errors[e.id]?.status === e.status ? errors[e.id]?.error : null}
            run={run}
            allowed={allowed}
            onUpdated={update}
            extra={extra?.(e)}
            gvisor={gvisor}
            remote={remote}
          />
        ))}
      </div>
    </div>
  )
}

interface CardProps {
  nodeId: string
  engine: Engine
  recommended: boolean
  deniedReason?: string
  pending: Pending | null
  error: unknown
  run: Run
  allowed: (engine: string, action: EngineAction) => boolean
  onUpdated: (e: Engine) => void
  extra?: ReactNode
  gvisor: boolean
  remote: boolean
}

function EngineCard({ nodeId, engine: e, recommended, deniedReason, pending, error, run, allowed, onUpdated, extra, gvisor, remote }: CardProps) {
  const { client } = useApp()
  const id = useId()
  const errorRef = useRef<HTMLDivElement>(null)
  const [confirmRemove, setConfirmRemove] = useState(false)
  const [confirmStop, setConfirmStop] = useState(false)
  const [endpointOpen, setEndpointOpen] = useState(false)
  // Only the fields the user changed. The rest show the server numbers.
  const [edits, setEdits] = useState<Partial<ResourceInput>>({})

  const actions = ACTION_ORDER.filter((a) => e.actions?.includes(a) && !(a === 'set_default' && e.default))
  const working = BUSY.includes(e.status)
  const busyHere = pending !== null
  const editable = !!e.resources && !working && e.status !== 'running' && actions.some((a) => SIZED.includes(a))
  const limits = resourceLimits(e.resources ?? {}, e.host)
  const resValue: ResourceInput = { ...resourceInput(e.resources ?? {}), ...edits }
  const resProblem = editable ? resourceProblem(resValue, limits) : null
  const problemText = PROBLEM_TEXT[e.status]
  const isDocker = e.id === 'docker'

  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' })
  }, [error])

  const act = async (action: EngineAction) => {
    const body: EngineActionRequest = { action }
    if (editable && SIZED.includes(action)) body.resources = toResources(resValue)
    if (await run(e.id, e.id, body)) setEdits({})
  }

  const titleId = `${id}-title`
  const problemId = `${id}-res-problem`
  const pendingHere = pending?.origin === e.id ? pending.action : null
  return (
    <article
      className={e.default ? 'card engine-card active' : 'card engine-card'}
      aria-labelledby={titleId}
      data-engine={e.id}
      data-status={e.status}
      data-testid={`engine-card-${e.id}`}
    >
      <header className="engine-head">
        <h3 id={titleId}>{e.name}</h3>
        {e.default && <span className="badge accent">Default</span>}
        {recommended && <span className="badge accent">Recommended</span>}
        <span className={`badge ${STATUS_CLASS[e.status] ?? ''}`}>
          <span className="badge-dot" aria-hidden="true" />
          {STATUS_LABEL[e.status] ?? e.status}
        </span>
      </header>
      {e.description && (
        <p className="engine-sub muted small" title={e.description}>
          {e.description}
        </p>
      )}

      {/* An unsupported runtime says why in a sentence for people (for example "Built-in runtime: off
          (set by the node)"): show it, not a generic line with the reason behind a toggle. */}
      {problemText &&
        (e.status === 'unsupported' && e.detail ? <ProblemLine text={e.detail} /> : <ProblemLine text={problemText} detail={e.detail} />)}

      {e.requirements && e.requirements.length > 0 && e.status !== 'running' && !working && (
        <RequirementChips items={e.requirements} />
      )}

      {((e.isolations?.length ?? 0) > 0 || e.endpoint) && (
        <div className="engine-facts small">
          {(e.isolations?.length ?? 0) > 0 && (
            <ul className="chips" aria-label="Isolation">
              {(e.isolations ?? []).map((r) => (
                <li key={r} className="chip">
                  {isolationName(r)}
                </li>
              ))}
            </ul>
          )}
          {e.endpoint && (
            <code className="engine-endpoint-value" title="Endpoint">
              {e.endpoint}
            </code>
          )}
        </div>
      )}

      <OtherEngines
        engine={e}
        remote={remote}
        disabled={busyHere || !!deniedReason}
        disabledReason={deniedReason}
        onConnect={(endpoint) => void run(e.id, e.id, { action: 'refresh', endpoint })}
      />

      {e.job_id && !working && !e.progress ? (
        <JobRow
          state="queued"
          onCancel={e.actions?.includes('cancel') ? () => void run(e.id, e.id, { action: 'cancel' }) : undefined}
          disabled={busyHere || !!deniedReason}
        />
      ) : (
        (working || e.progress) && (
          <JobRow
            state="running"
            label={STATUS_LABEL[e.status]}
            progress={e.progress}
            cancelQuestion={CANCEL_QUESTION[e.status]}
            onCancel={e.actions?.includes('cancel') ? () => void run(e.id, e.id, { action: 'cancel' }) : undefined}
            disabled={busyHere || !!deniedReason}
          />
        )
      )}

      {editable ? (
        <ResourceFields
          value={resValue}
          limits={limits}
          onChange={(v) => setEdits(v)}
          problem={resProblem}
          problemId={problemId}
          disabled={busyHere}
        />
      ) : e.resources && !working ? (
        <FactChips label="Resources" items={resourceChips(e.resources)} testId="engine-resource-chips" />
      ) : !e.resources && e.host && !working ? (
        <FactChips label="This machine" items={hostChips(e.host)} testId="engine-host-chips" />
      ) : null}

      {e.help && e.help.length > 0 && (
        <HelpRow
          items={e.help}
          allowed={allowed}
          disabled={busyHere || !!deniedReason}
          disabledReason={deniedReason}
          onAction={(engine, action) => void run(e.id, engine, { action })}
        />
      )}

      {isDocker && endpointOpen && (
        <EndpointForm
          disabled={busyHere || !!deniedReason}
          disabledReason={deniedReason}
          onConnect={(endpoint) => void run(e.id, e.id, { action: 'refresh', endpoint })}
        />
      )}

      {gvisor && (
        <GVisorSection
          engine={e}
          disabled={busyHere || !!deniedReason || !!e.job_id}
          disabledReason={deniedReason}
          pending={pendingHere}
          onAction={async (req) => void (await run(e.id, e.id, req))}
        />
      )}

      <BuiltinVersions
        engine={e}
        disabled={busyHere || !!deniedReason || !!e.job_id}
        disabledReason={deniedReason}
        pending={pendingHere}
        onAction={async (req) => void (await run(e.id, e.id, req))}
      />

      {extra}

      <div ref={errorRef} className="engine-error">
        <ErrorNote error={error} />
      </div>

      {(actions.length > 0 || isDocker) && (
        <div className="engine-actions">
          {actions.map((a) => {
            const blocked = busyHere || !!deniedReason || (resProblem !== null && SIZED.includes(a))
            const title = deniedReason ?? (resProblem !== null && SIZED.includes(a) ? resProblem : undefined)
            if (a === 'refresh') {
              return (
                <button
                  key={a}
                  type="button"
                  className="btn icon small"
                  aria-label={ACTION_LABEL[a]}
                  title={title ?? ACTION_LABEL[a]}
                  disabled={blocked}
                  onClick={() => void act(a)}
                >
                  <span className={pendingHere === a ? 'spin' : undefined}>
                    <RefreshGlyph />
                  </span>
                </button>
              )
            }
            return (
              <button
                key={a}
                type="button"
                className={
                  a === 'set_default' || a === 'install' ? 'btn primary' : a === 'remove' ? 'btn ghost danger-text' : 'btn'
                }
                disabled={blocked}
                title={title}
                aria-describedby={resProblem !== null && SIZED.includes(a) ? problemId : undefined}
                onClick={() => (a === 'remove' ? setConfirmRemove(true) : a === 'stop' ? setConfirmStop(true) : void act(a))}
              >
                {pendingHere === a ? 'Working…' : ACTION_LABEL[a]}
              </button>
            )
          })}
          {isDocker && (
            <button
              type="button"
              className="btn ghost icon small engine-gear"
              aria-label="Custom endpoint"
              title="Custom endpoint"
              aria-expanded={endpointOpen}
              onClick={() => setEndpointOpen(!endpointOpen)}
            >
              <GearGlyph />
            </button>
          )}
        </div>
      )}

      <ConfirmDialog
        open={confirmStop}
        title={`Stop ${e.name}`}
        confirmLabel="Stop runtime"
        danger={!!e.dens?.running}
        onClose={() => setConfirmStop(false)}
        onConfirm={async () => {
          onUpdated(await client.engineAction(nodeId, e.id, { action: 'stop' }))
        }}
      >
        {e.dens?.running ? (
          <p>
            <strong>
              {e.dens.running === 1 ? '1 den runs' : `${e.dens.running} dens run`} on it.
            </strong>{' '}
            They stop too. Their files stay.
          </p>
        ) : (
          <p>No dens run on it.</p>
        )}
      </ConfirmDialog>

      <ConfirmDialog
        open={confirmRemove}
        title={`Remove ${e.name}`}
        confirmLabel="Remove runtime"
        danger
        typedConfirm={e.id}
        onClose={() => setConfirmRemove(false)}
        onConfirm={async () => {
          onUpdated(await client.engineAction(nodeId, e.id, { action: 'remove' }))
        }}
      >
        <p>
          This deletes the runtime and all its data. <strong>All dens on it are lost.</strong> You cannot undo this.
        </p>
      </ConfirmDialog>
    </article>
  )
}
