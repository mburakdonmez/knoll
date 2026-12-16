import type { ImageSource, ImageStatus, UpdateMode } from '../../api/types'
import type { ImagesControl } from '../../hooks/useImages'
import {
  IMAGE_BUSY,
  IMAGE_STATE_CLASS,
  IMAGE_STATE_LABEL,
  IMAGE_USABLE,
  KIND_LABEL,
  imageStateLabel,
  sizeText,
  sourceAvailable,
  sourceText,
} from '../../lib/images'
import { ErrorNote } from '../ErrorNote'
import { KindIcon } from '../Icons'
import { JobRow } from '../jobs/JobRow'
import { imageChain, useJobs } from '../../lib/jobs'
import { ImagePipeline } from './ImagePipeline'

interface Props {
  img: ImageStatus
  ctl: ImagesControl
  /** "manage" on the node: may download or build the image. */
  manage: boolean
  /** The image_source setting of the node: the first option. */
  source?: ImageSource
  mode?: UpdateMode
  nodeName: string
  teamName?: string
  /** Hub ref of the node: its jobs show the steps of the image. */
  nodeRef: string
}

/**
 * The image a new den needs on the chosen node and runtime: a chip with its
 * status and size, and, while it is not ready, the ways the node can prepare it.
 */
export function ImageNeeded({ img, ctl, manage, source = 'release', mode = 'ask', nodeName, teamName, nodeRef }: Props) {
  const all = useJobs()
  const chain = imageChain(all?.forNode(nodeRef) ?? [], img.engine, img.kind)
  const name = KIND_LABEL[img.kind] ?? img.kind
  const busy = IMAGE_BUSY.includes(img.status)
  const usable = IMAGE_USABLE.includes(img.status)
  const actions = img.actions ?? []
  const canPrepare = manage && actions.includes('prepare') && !busy
  const size = usable ? img.size_bytes : img.download_bytes
  const blocked = ctl.pending !== null
  const starting = ctl.pending?.kind === img.kind && ctl.pending.action === 'prepare'
  const error = ctl.actionError?.kind === img.kind ? ctl.actionError.error : null
  const order: ImageSource[] = source === 'build' ? ['build', 'release'] : ['release', 'build']
  const options = order.filter((s) => sourceAvailable(s, [img]))

  return (
    <div className={usable ? 'create-image' : 'create-image needed'} data-testid="create-image" data-status={img.status}>
      <div className="image-chip-row">
        <span className="image-chip" data-testid={`image-${img.kind}`}>
          <KindIcon kind={img.kind} /> {name} image
        </span>
        <span className={`badge ${IMAGE_STATE_CLASS[img.status] ?? ''}`}>
          <span className="badge-dot" aria-hidden="true" />
          {imageStateLabel(img.status, mode)}
        </span>
        {!!size && <span className="muted small mono">{sizeText(size)}</span>}
        <span className="spacer" />
        {usable && img.status === 'outdated' && canPrepare && sourceAvailable(source, [img]) && (
          <button type="button" className="btn small" disabled={blocked} onClick={() => void ctl.act(img.kind, 'prepare', source)}>
            Update
          </button>
        )}
      </div>
      {chain && (
        <ImagePipeline
          nodeRef={nodeRef}
          kind={img.kind}
          chain={chain}
          manage={manage}
          onDismiss={manage && actions.includes('dismiss') && !blocked ? () => void ctl.act(img.kind, 'dismiss') : undefined}
        />
      )}
      {busy && !chain && (
        <JobRow
          state={img.status === 'queued' ? 'queued' : 'running'}
          label={`${IMAGE_STATE_LABEL[img.status]} ${name} image`}
          progress={img.progress}
          cancelQuestion="Stop? Nothing it made stays."
          onCancel={manage && actions.includes('cancel') ? () => void ctl.act(img.kind, 'cancel') : undefined}
          disabled={blocked}
        />
      )}
      {!usable && !busy && canPrepare && (
        <div className="image-options" role="group" aria-label={`Prepare the ${name} image`}>
          {options.map((s, i) => (
            <button
              key={s}
              type="button"
              className={i === 0 ? 'btn small primary' : 'btn small'}
              disabled={blocked}
              onClick={() => void ctl.act(img.kind, 'prepare', s)}
            >
              {starting ? 'Starting…' : sourceText(s, [img])}
            </button>
          ))}
          <span className="muted small">Runs on {nodeName}. Progress shows in Jobs.</span>
        </div>
      )}
      {!usable && !busy && canPrepare && !sourceAvailable('release', [img]) && img.release_detail && (
        <p className="muted small" data-testid="release-detail">
          {img.release_detail}
        </p>
      )}
      {!usable && !busy && !manage && (
        <p className="small" data-testid="no-manage">
          You may not prepare images on {nodeName}. Ask a team manager{teamName ? ` of ${teamName}` : ''}.
        </p>
      )}
      {img.status === 'error' && img.error && !chain && <p className="small danger-text">{img.error}</p>}
      <ErrorNote error={error} />
    </div>
  )
}
