import { useState } from 'react'
import type { ImageSource, NodeEngine, NodeInfo, UpdateMode } from '../../api/types'
import { useApp } from '../../app-context'
import { useImages } from '../../hooks/useImages'
import { usePrepare } from '../../hooks/usePrepare'
import { useSave } from '../../hooks/useSave'
import { engineVersion, KINDS } from '../../lib/images'
import { ErrorNote } from '../ErrorNote'
import { ImageRow } from './ImageRow'
import { PreparePanel } from './PreparePanel'
import { PrepareProgress } from './PrepareProgress'

interface Props {
  nodeId: string
  node: NodeInfo
  /** The node of this Knoll process: its image source is a setting here. */
  local?: boolean
  /** Why preparing is not allowed (no "manage" on the node). Hides the controls. */
  deniedReason?: string
  /** The node changed: reload it. */
  onChanged: () => void
}

/** "Preparation" of the node page: the runtimes and the den images on each of them, with their actions. */
export function PreparationSection({ nodeId, node, local, deniedReason, onChanged }: Props) {
  const def = node.engines?.find((e) => e.default)
  return (
    <section className="card stack prep-section" aria-label="Preparation">
      {def?.ready ? (
        <Prepared nodeId={nodeId} node={node} local={local} deniedReason={deniedReason} onChanged={onChanged} />
      ) : (
        <>
          <h2 className="h3">Prepare this node</h2>
          {deniedReason ? (
            <p className="muted small">No runtime is ready. {deniedReason}</p>
          ) : (
            <PreparePanel nodeId={nodeId} source={node.image_source} onFinish={onChanged} />
          )}
        </>
      )}
    </section>
  )
}

function Prepared({ nodeId, node, local, deniedReason, onChanged }: Props) {
  const engines = node.engines ?? []
  const def = engines.find((e) => e.default)!
  const manage = !deniedReason
  const mode: UpdateMode = node.image_update_mode ?? 'ask'
  const source: ImageSource = node.image_source ?? 'release'
  // Each prepare reloads the image rows: their status turns to "Waiting".
  const [round, setRound] = useState(0)
  const prep = usePrepare(nodeId, onChanged)
  const images = node.images ?? []
  const missing = images.length
    ? images.filter((i) => i.status === 'missing' || i.status === 'error').map((i) => i.kind)
    : [...KINDS]
  const outdated = images.filter((i) => i.status === 'outdated').map((i) => i.kind)
  const start = (kinds: typeof missing) =>
    void prep.start({ engine: { id: def.id }, images: kinds }).then(() => setRound((n) => n + 1))

  return (
    <>
      <div className="row space-between">
        <h2 className="h3">Preparation</h2>
        <div className="actions nowrap">
          {local && <SourceSetting value={source} disabled={!manage} onSaved={onChanged} />}
          {manage && missing.length > 0 && !prep.running && (
            <button type="button" className="btn small primary" disabled={prep.sending} onClick={() => start(missing)}>
              {prep.sending ? 'Starting…' : 'Prepare all'}
            </button>
          )}
        </div>
      </div>

      {mode === 'ask' && outdated.length > 0 && (
        <div className="callout warn prep-update" role="status" data-testid="image-update-banner">
          <span>Den images have an update. Dens start from the old images until you update them.</span>
          {manage && !prep.running && (
            <button type="button" className="btn small primary" disabled={prep.sending} onClick={() => start(outdated)}>
              Update all
            </button>
          )}
        </div>
      )}
      <PrepareProgress nodeRef={nodeId} prep={prep} manage={manage} />
      <ErrorNote error={prep.error} />

      <ul className="prep-runtimes" aria-label="Runtimes">
        {engines.map((e) => (
          <li key={e.id} className="prep-runtime" data-engine={e.id}>
            <strong>{e.name}</strong>
            {e.default && <span className="badge accent">Default</span>}
            <span className={`badge ${e.ready ? 'state-running' : 'state-stopped'}`}>
              <span className="badge-dot" aria-hidden="true" />
              {e.ready ? 'Ready' : 'Not running'}
            </span>
            {e.engine && <span className="muted small mono prep-version">{engineVersion(e.engine)}</span>}
          </li>
        ))}
      </ul>

      {engines
        .filter((e) => e.ready)
        .map((e) => (
          <EngineImages
            key={`${e.id}:${round}`}
            nodeId={nodeId}
            engine={e}
            named={engines.filter((x) => x.ready).length > 1}
            manage={manage}
            source={source}
            mode={mode}
            onIdle={onChanged}
          />
        ))}
    </>
  )
}

/** The image rows of one ready runtime. */
export function EngineImages(props: {
  nodeId: string
  engine: NodeEngine
  named: boolean
  manage: boolean
  source: ImageSource
  mode: UpdateMode
  onIdle: () => void
}) {
  const { nodeId, engine, named, manage, source, mode, onIdle } = props
  const images = useImages(nodeId, engine.id, onIdle)
  return (
    <div className="prep-images stack tight" role="group" aria-label={`Images on ${engine.name}`} data-engine={engine.id}>
      {named && <h3 className="h4 muted">{engine.name}</h3>}
      <ErrorNote error={images.loadError} onRetry={images.reload} />
      {(images.list ?? []).map((img) => (
        <ImageRow key={img.kind} img={img} ctl={images} manage={manage} source={source} mode={mode} nodeRef={nodeId} engineName={engine.name} />
      ))}
    </div>
  )
}

/** Image source of this node: a setting of the local process. */
function SourceSetting({ value, disabled, onSaved }: { value: ImageSource; disabled: boolean; onSaved: () => void }) {
  const { client } = useApp()
  const save = useSave(onSaved)
  return (
    <label className="inline-field small">
      <span className="muted">Image source</span>
      <select
        value={value}
        disabled={disabled || save.busy}
        onChange={(e) => {
          const image_source = e.target.value as ImageSource
          void save.run(async () => client.saveSettings({ ...(await client.settings()), image_source }))
        }}
      >
        <option value="release">Download</option>
        <option value="build">Build locally</option>
      </select>
      <ErrorNote error={save.error} />
    </label>
  )
}
