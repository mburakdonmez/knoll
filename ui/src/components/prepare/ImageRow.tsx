import type { ImageSource, ImageStatus, UpdateMode } from '../../api/types'
import type { ImagesControl } from '../../hooks/useImages'
import { IMAGE_BUSY, IMAGE_STATE_CLASS, IMAGE_STATE_LABEL, KIND_LABEL, imageStateLabel, sizeText, sourceAvailable, sourceText } from '../../lib/images'
import { useState } from 'react'
import { ConfirmDialog } from '../ConfirmDialog'
import { ErrorNote } from '../ErrorNote'
import { KindIcon } from '../Icons'
import { JobRow } from '../jobs/JobRow'
import { imageChain, useJobs } from '../../lib/jobs'
import { ImagePipeline } from './ImagePipeline'

interface Props {
  img: ImageStatus
  ctl: ImagesControl
  /** The caller may prepare and remove images ("manage" on the node). Without it the row has no controls. */
  manage: boolean
  /** The image_source setting of the node: the first choice. */
  source?: ImageSource
  /** The image_update_mode of the node: "off" shows "Outdated" instead of "Update available". */
  mode?: UpdateMode
  /** Hub ref of the node: its jobs show the steps of the image. */
  nodeRef?: string
  /** Name of the runtime, for the remove confirmation. */
  engineName?: string
}

/** One knoll image on one engine: status, size, its job, and the actions it allows now. */
export function ImageRow({ img, ctl, manage, source = 'release', mode = 'ask', nodeRef, engineName }: Props) {
  const [removing, setRemoving] = useState(false)
  const usedBy = img.used_by ?? []
  const all = useJobs()
  const chain = nodeRef ? imageChain(all?.forNode(nodeRef) ?? [], img.engine, img.kind) : null
  const actions = manage ? (img.actions ?? []) : []
  const busy = IMAGE_BUSY.includes(img.status)
  const blocked = ctl.pending !== null
  const canPrepare = actions.includes('prepare') && !busy
  const other: ImageSource = source === 'release' ? 'build' : 'release'
  const firstOk = sourceAvailable(source, [img])
  const error = ctl.actionError?.kind === img.kind ? ctl.actionError.error : null
  const size = img.status === 'ready' || img.status === 'outdated' ? img.size_bytes : undefined
  const starting = ctl.pending?.kind === img.kind && ctl.pending.action === 'prepare'
  const name = KIND_LABEL[img.kind] ?? img.kind

  const prepare = (s: ImageSource, label: string, primary: boolean) => (
    <button
      key={s}
      type="button"
      className={primary ? 'btn small primary' : 'btn small'}
      disabled={blocked}
      onClick={() => void ctl.act(img.kind, 'prepare', s)}
    >
      {starting ? 'Starting…' : label}
    </button>
  )

  return (
    <div className="image-row" data-testid={`image-${img.kind}`} data-status={img.status}>
      <div className="image-row-main">
        <span className="image-row-name with-icon">
          <KindIcon kind={img.kind} /> {name}
        </span>
        <span className={`badge ${IMAGE_STATE_CLASS[img.status] ?? ''}`}>
          <span className="badge-dot" aria-hidden="true" />
          {imageStateLabel(img.status, mode)}
        </span>
        {!!size && <span className="muted small mono">{sizeText(size)}</span>}
        <span className="spacer" />
        {canPrepare &&
          (img.status === 'outdated' && firstOk
            ? prepare(source, 'Update', true)
            : [
                firstOk && prepare(source, sourceText(source, [img]), true),
                sourceAvailable(other, [img]) && prepare(other, sourceText(other, [img]), !firstOk && img.status !== 'outdated'),
              ])}
        {actions.includes('remove') && (
          <button
            type="button"
            className="btn small ghost danger-text"
            disabled={blocked || usedBy.length > 0}
            title={usedBy.length > 0 ? `In use by ${usedBy.join(', ')}. Delete those dens first.` : undefined}
            aria-label={`Remove ${name} image`}
            onClick={() => setRemoving(true)}
          >
            Remove
          </button>
        )}
      </div>
      {chain && nodeRef && (
        <ImagePipeline
          nodeRef={nodeRef}
          kind={img.kind}
          chain={chain}
          manage={manage}
          onDismiss={actions.includes('dismiss') && !blocked ? () => void ctl.act(img.kind, 'dismiss') : undefined}
        />
      )}
      {busy && !chain && (
        <JobRow
          state={img.status === 'queued' ? 'queued' : 'running'}
          label={`${IMAGE_STATE_LABEL[img.status]} ${name} image`}
          progress={img.progress}
          cancelQuestion="Stop? Nothing it made stays."
          onCancel={actions.includes('cancel') ? () => void ctl.act(img.kind, 'cancel') : undefined}
          disabled={blocked}
        />
      )}
      {img.status === 'error' && img.error && !chain && <p className="small danger-text">{img.error}</p>}
      {canPrepare && !sourceAvailable('release', [img]) && img.release_detail && (
        <p className="muted small" data-testid="release-detail">
          {img.release_detail}
        </p>
      )}
      <ErrorNote error={error} />
      <ConfirmDialog
        open={removing}
        title={`Remove the ${name} image`}
        confirmLabel="Remove image"
        danger
        onClose={() => setRemoving(false)}
        onConfirm={() => ctl.act(img.kind, 'remove')}
      >
        <p>
          Remove the {name} image from <strong>{engineName ?? img.engine}</strong>? Dens that run keep running. New {name}{' '}
          dens on this runtime need the image again: download or build it.
        </p>
      </ConfirmDialog>
    </div>
  )
}
