import { useEffect, useId, useRef, useState } from 'react'
import type { DenKind, Engine, ImageSource, ImageStatus, PrepareRequest } from '../../api/types'
import { useApp } from '../../app-context'
import { useImages } from '../../hooks/useImages'
import { usePoll } from '../../hooks/usePoll'
import { usePrepare } from '../../hooks/usePrepare'
import { IMAGE_USABLE, KINDS, sourceAvailable } from '../../lib/images'
import { ErrorNote } from '../ErrorNote'
import { HelpRow, ProblemLine } from '../engine/Help'
import { ResourceFields } from '../engine/ResourceFields'
import { resourceInput, resourceLimits, resourceProblem, toResources, type ResourceInput } from '../engine/format'
import { RefreshGlyph } from '../engine/icons'
import { BUSY, PROBLEM_TEXT, STATUS_CLASS, STATUS_LABEL } from '../engine/status'
import { ImageChecks } from './ImageChecks'
import { PrepareProgress } from './PrepareProgress'
import { SourceChoice } from './SourceChoice'

interface Props {
  nodeId: string
  /** The image_source setting of the node: the first choice. */
  source?: ImageSource
  /** Why preparing is not allowed (no "manage" on the node). */
  deniedReason?: string
  /** The jobs of a prepare ended. */
  onFinish?: () => void
}

/** The engine a node prepares when the user chose none: the default, else the recommended, else the first usable. */
function firstChoice(list: Engine[]): Engine | undefined {
  return (
    list.find((e) => e.default) ??
    list.find((e) => e.recommended && e.status !== 'unsupported') ??
    list.find((e) => e.status === 'running') ??
    list.find((e) => e.status !== 'unsupported')
  )
}

/** Prepare a node in one action: pick a runtime, the den images and their source, then follow the jobs. */
export function PreparePanel({ nodeId, source = 'release', deniedReason, onFinish }: Props) {
  const { client } = useApp()
  const id = useId()
  const [engBusy, setEngBusy] = useState(false)
  const [choice, setChoice] = useState<string | null>(null)
  const [checked, setChecked] = useState<Record<DenKind, boolean>>({ desktop: true, shell: true })
  const [pick, setPick] = useState<ImageSource>(source)
  const [edits, setEdits] = useState<Partial<ResourceInput>>({})
  const [refreshing, setRefreshing] = useState(false)
  const [refreshError, setRefreshError] = useState<unknown>(null)

  // The engine and image polls need prep.running, so the reload after the jobs goes through a ref.
  const reloadAll = useRef(() => {})
  const prep = usePrepare(nodeId, () => reloadAll.current())
  const engines = usePoll(
    async (signal) => {
      const list = await client.engines(nodeId, signal)
      setEngBusy(list.some((e) => BUSY.includes(e.status) || !!e.job_id))
      return list
    },
    engBusy || prep.running ? 1000 : 4000,
    `engines:${nodeId}`,
  )

  const list = engines.data ?? []
  const running = prep.running
  const selected = list.find((e) => e.id === choice) ?? firstChoice(list)
  // Sizes come from the selected engine when it answers, else from any engine that answers.
  const sizeEngine = selected?.status === 'running' ? selected.id : (list.find((e) => e.status === 'running')?.id ?? null)
  const images = useImages(nodeId, sizeEngine)
  useEffect(() => {
    reloadAll.current = () => {
      engines.reload()
      images.reload()
      onFinish?.()
    }
  })
  const ofSelected = !!selected && sizeEngine === selected.id
  const image = (k: DenKind) => images.list?.find((i) => i.kind === k)
  const readyKinds = ofSelected ? KINDS.filter((k) => IMAGE_USABLE.includes(image(k)?.status ?? 'missing')) : []
  const want = KINDS.filter((k) => checked[k] && !readyKinds.includes(k))
  const wantImgs = want.map(image).filter((i): i is ImageStatus => i !== undefined)
  const engineReady = !!selected && selected.default && selected.status === 'running'
  const allReady = engineReady && readyKinds.length === KINDS.length

  const sized = !!selected?.resources && selected.status !== 'running' && !BUSY.includes(selected.status)
  const limits = resourceLimits(selected?.resources ?? {}, selected?.host)
  const resValue: ResourceInput = { ...resourceInput(selected?.resources ?? {}), ...edits }
  const resProblem = sized ? resourceProblem(resValue, limits) : null

  const unusable = !selected || selected.status === 'unsupported' || selected.status === 'not_found'
  const noSource = want.length > 0 && !sourceAvailable(pick, wantImgs)
  const blocked = unusable || running || prep.sending || !!deniedReason || resProblem !== null || allReady || noSource

  const start = () => {
    if (!selected) return
    const req: PrepareRequest = { engine: { id: selected.id, make_default: true }, images: want, source: pick }
    if (sized) req.engine!.resources = toResources(resValue)
    void prep.start(req).then((jobs) => {
      if (!jobs) return
      setEdits({})
      engines.reload()
      images.reload()
    })
  }

  const refresh = async (engine: string) => {
    setRefreshing(true)
    setRefreshError(null)
    try {
      await client.engineAction(nodeId, engine, { action: 'refresh' })
    } catch (err) {
      setRefreshError(err)
    } finally {
      setRefreshing(false)
      engines.reload()
    }
  }

  return (
    <div className="prepare-panel stack" data-testid="prepare-panel">
      <ErrorNote error={engines.error} onRetry={engines.reload} />
      {engines.loading && <p className="muted">Checking runtimes…</p>}

      {list.length > 0 && (
        <fieldset className="field" disabled={running}>
          <legend className="label">Runtime</legend>
          <div className="runtime-options" role="radiogroup" aria-label="Runtime">
            {list.map((e) => {
              const on = e.id === selected?.id
              return (
                <label
                  key={e.id}
                  className={`kind-option runtime-option${on ? ' selected' : ''}${e.status === 'unsupported' ? ' disabled' : ''}`}
                  data-engine={e.id}
                >
                  <input
                    type="radio"
                    name={`${id}-engine`}
                    value={e.id}
                    checked={on}
                    disabled={e.status === 'unsupported'}
                    onChange={() => {
                      setChoice(e.id)
                      setEdits({})
                    }}
                  />
                  <span className="runtime-option-body">
                    <span className="runtime-option-head">
                      <strong>{e.name}</strong>
                      {e.default && <span className="badge accent">Default</span>}
                      {e.recommended && !e.default && e.status !== 'running' && !list.some((x) => x.default) && (
                        <span className="badge accent">Recommended</span>
                      )}
                      <span className={`badge ${STATUS_CLASS[e.status] ?? ''}`}>
                        <span className="badge-dot" aria-hidden="true" />
                        {STATUS_LABEL[e.status] ?? e.status}
                      </span>
                    </span>
                    {e.description && <span className="muted small">{e.description}</span>}
                  </span>
                </label>
              )
            })}
          </div>
        </fieldset>
      )}

      {selected && !running && PROBLEM_TEXT[selected.status] && (
        <div className="stack tight">
          <div className="row space-between">
            <ProblemLine text={PROBLEM_TEXT[selected.status]!} detail={selected.detail} />
            {selected.actions?.includes('refresh') && (
              <button
                type="button"
                className="btn icon small"
                aria-label="Check again"
                title="Check again"
                disabled={refreshing}
                onClick={() => void refresh(selected.id)}
              >
                <span className={refreshing ? 'spin' : undefined}>
                  <RefreshGlyph />
                </span>
              </button>
            )}
          </div>
          {selected.help && selected.help.length > 0 && (
            <HelpRow
              items={selected.help}
              allowed={(engine) => engine !== selected.id && list.some((e) => e.id === engine && e.status !== 'unsupported')}
              disabled={false}
              onAction={(engine) => setChoice(engine)}
            />
          )}
          <ErrorNote error={refreshError} />
        </div>
      )}

      {sized && !running && (
        <ResourceFields
          value={resValue}
          limits={limits}
          onChange={(v) => setEdits(v)}
          problem={resProblem}
          problemId={`${id}-res-problem`}
          disabled={prep.sending}
        />
      )}

      <ImageChecks images={images.list} ready={readyKinds} checked={checked} onChange={setChecked} disabled={running} />
      {want.length > 0 && !running && <SourceChoice imgs={wantImgs} value={pick} onChange={setPick} />}

      <PrepareProgress nodeRef={nodeId} prep={prep} manage={!deniedReason} />
      <ErrorNote error={prep.error} />

      {allReady ? (
        <div className="callout ok" role="status">
          {selected?.name} and its images are ready.
        </div>
      ) : (
        !running && (
          <div className="actions start">
            <button
              type="button"
              className="btn primary"
              disabled={blocked}
              title={deniedReason ?? resProblem ?? undefined}
              onClick={start}
            >
              {prep.sending ? 'Starting…' : 'Prepare'}
            </button>
          </div>
        )
      )}
    </div>
  )
}
