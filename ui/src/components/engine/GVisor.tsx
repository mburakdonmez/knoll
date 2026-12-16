import { useState } from 'react'
import type { Engine, EngineAction } from '../../api/types'
import { useApp } from '../../app-context'
import { isolationName } from '../../lib/format'
import { openExternal } from '../../lib/openExternal'
import { readShell } from '../../lib/shell'
import { ConfirmDialog } from '../ConfirmDialog'
import { ExternalGlyph } from './icons'

const GVISOR_DOCS = 'https://gvisor.dev/docs/user_guide/install/'

type GVisorAction = Extract<EngineAction, 'add_gvisor' | 'update_gvisor' | 'remove_gvisor'>
const GVISOR_ACTIONS: readonly GVisorAction[] = ['add_gvisor', 'update_gvisor', 'remove_gvisor']

const LABEL: Record<GVisorAction, string> = {
  add_gvisor: 'Add gVisor',
  update_gvisor: 'Update gVisor',
  remove_gvisor: 'Remove gVisor',
}

/** "2 running containers restart" for the restart confirm. */
function restartText(running: number): string {
  if (running === 0) return 'No containers run on it now.'
  return running === 1 ? '1 running container restarts.' : `${running} running containers restart.`
}

interface Props {
  engine: Engine
  disabled: boolean
  disabledReason?: string
  /** The action of this card that runs now. */
  pending: EngineAction | null
  onAction: (req: { action: EngineAction; isolation?: string }) => Promise<void>
}

/**
 * The gVisor part of a runtime card: the default isolation of new dens, and on a Docker engine the
 * Add, Update and Remove gVisor actions (node feature engine_gvisor).
 */
export function GVisorSection({ engine: e, disabled, disabledReason, pending, onAction }: Props) {
  const { client } = useApp()
  const [confirm, setConfirm] = useState<GVisorAction | null>(null)
  const g = e.gvisor
  const isolations = e.isolations ?? []
  const canSet = e.actions?.includes('set_isolation') && isolations.length > 1
  const actions = GVISOR_ACTIONS.filter((a) => e.actions?.includes(a))
  const hint = !g && e.id === 'docker' && e.status === 'running' && !isolations.includes('runsc')

  let text = ''
  if (g?.problem) text = g.problem
  else if (g?.present && !g.version) text = `${g.name} has gVisor already. Knoll did not add it, so Knoll does not change it.`
  else if (g?.version && g.version !== g.latest) text = `gVisor ${g.version}, added by Knoll. Version ${g.latest} is available.`
  else if (g?.version) text = `gVisor ${g.version}, added by Knoll.`
  else if (g) text = `Add gVisor to run dens on ${g.name} in gVisor isolation.`

  if (!canSet && !g && !hint) return null
  return (
    <div className="engine-gvisor stack-sm" data-testid="engine-gvisor">
      {canSet && (
        <label className="field engine-isolation">
          <span className="label">Default isolation</span>
          <select
            value={e.default_isolation ?? ''}
            disabled={disabled}
            title={disabledReason}
            onChange={(ev) => void onAction({ action: 'set_isolation', isolation: ev.target.value })}
          >
            {isolations.map((r) => (
              <option key={r} value={r}>
                {isolationName(r)}
              </option>
            ))}
          </select>
        </label>
      )}
      {hint && (
        <p className="muted small" data-testid="gvisor-hint">
          To use gVisor here, add the runsc runtime to the Docker daemon.{' '}
          <a
            href={GVISOR_DOCS}
            target="_blank"
            rel="noreferrer"
            onClick={(ev) => {
              if (readShell() === null) return
              ev.preventDefault()
              void openExternal(client, GVISOR_DOCS).catch(() => window.open(GVISOR_DOCS, '_blank', 'noopener'))
            }}
          >
            How to install gVisor
            <ExternalGlyph />
          </a>
        </p>
      )}
      {g && (
        <p className={g.problem ? 'small warn-text' : 'small muted'} data-testid="gvisor-state">
          {text}
        </p>
      )}
      {actions.length > 0 && (
        <div className="engine-actions">
          {actions.map((a) => (
            <button
              key={a}
              type="button"
              className={a === 'add_gvisor' ? 'btn primary' : a === 'remove_gvisor' ? 'btn ghost danger-text' : 'btn'}
              disabled={disabled}
              title={disabledReason}
              onClick={() => setConfirm(a)}
            >
              {pending === a ? 'Working…' : LABEL[a]}
            </button>
          ))}
        </div>
      )}
      {g && (
        <ConfirmDialog
          open={confirm !== null}
          title={confirm ? `${LABEL[confirm]} in ${g.name}` : ''}
          confirmLabel={confirm ? `${LABEL[confirm]} and restart Docker` : ''}
          danger={confirm === 'remove_gvisor' || g.running > 0}
          onClose={() => setConfirm(null)}
          onConfirm={async () => {
            if (confirm) await onAction({ action: confirm })
          }}
        >
          <p>
            Knoll changes <code>{g.config}</code> and restarts Docker. <strong>{restartText(g.running)}</strong>
          </p>
          {confirm === 'remove_gvisor' ? (
            <p>Dens with gVisor isolation on this runtime do not start until you add gVisor again.</p>
          ) : (
            <p>Knoll then starts a test container with gVisor. If the test fails, Knoll puts the old config back and restarts Docker again.</p>
          )}
        </ConfirmDialog>
      )}
    </div>
  )
}
