import { useState } from 'react'
import { isApiError } from '../api/client'
import type { Den } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from './ConfirmDialog'

interface Props {
  open: boolean
  /** Node ref of the den. */
  nodeId: string
  den: Pick<Den, 'id' | 'name' | 'engine_other'> | undefined
  /** Set where dens of several nodes show. */
  nodeName?: string
  onClose: () => void
  onDeleted: () => void
}

/**
 * Asks before a delete. Knoll cannot delete a den whose container is in another engine than the one in use: then the
 * dialog offers to remove the den from Knoll only. It also changes to that when the node refuses the delete.
 */
export function DeleteDenDialog({ open, nodeId, den, nodeName, onClose, onDeleted }: Props) {
  const { client } = useApp()
  const [refused, setRefused] = useState('')
  const forget = !!den && (!!den.engine_other || refused === den.id)
  return (
    <ConfirmDialog
      open={open}
      title={forget ? 'Remove den from Knoll' : 'Delete den'}
      confirmLabel={forget ? 'Remove from Knoll only' : 'Delete den'}
      danger
      onClose={() => {
        setRefused('')
        onClose()
      }}
      onConfirm={async () => {
        if (forget) {
          await client.forgetDen(nodeId, den.id)
        } else {
          try {
            await client.deleteDen(nodeId, den!.id)
          } catch (err) {
            if (isApiError(err) && err.detail === 'engine_other') setRefused(den!.id)
            throw err
          }
        }
        onDeleted()
      }}
    >
      {forget ? (
        <div className="stack">
          <p>
            Knoll cannot delete <strong>{den.name}</strong>
            {nodeName && ` on ${nodeName}`}: its container is not in the engine that Knoll uses now. Its files stay in its
            own engine.
          </p>
          <p>To use or delete the den, select its engine in Runtimes on the node page.</p>
          <p>
            If that engine was reset or removed, remove the den from Knoll only. This deletes no files, and secret values stay in
            the den. If its engine is used again, the den comes back as a den of this computer only, not in the team.
          </p>
        </div>
      ) : (
        <p>
          Delete <strong>{den?.name}</strong>
          {nodeName && ` on ${nodeName}`}? Its container and all files in it are removed. You cannot undo this.
        </p>
      )}
    </ConfirmDialog>
  )
}
