import { useEffect, useState } from 'react'
import { upgradeRefusal, type UpgradeRefusal } from '../../api/client'
import { onUpgradeOpen, type UpgradeOpen, type UpgradeTarget, type UpgradeView } from '../../lib/upgrade'
import { versionLabel } from '../../lib/updates'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { UpgradeProgress } from './UpgradeProgress'

/** The one upgrade dialog of the app, for openUpgrade and openUpgradeView. Layout mounts it once. */
export function UpgradeDialogHost() {
  const [open, setOpen] = useState<{ n: number; o: UpgradeOpen } | null>(null)
  useEffect(() => onUpgradeOpen((o) => setOpen((prev) => ({ n: (prev?.n ?? 0) + 1, o }))), [])
  if (!open) return null
  return <UpgradeDialog key={open.n} open={open.o} onClose={() => setOpen(null)} />
}

/**
 * The upgrade of one target in three steps: the confirm with what restarts; when the target refuses, why and
 * what removes the reason (root access in the app, a GitHub token on that machine), then Try again; then the
 * progress until the end.
 */
export function UpgradeDialog({ open, onClose }: { open: UpgradeOpen; onClose: () => void }) {
  const target = 'target' in open ? open.target : null
  const [view, setView] = useState<UpgradeView | null>('view' in open ? open.view : null)
  const [refusal, setRefusal] = useState<UpgradeRefusal | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const name = target?.name ?? view?.name ?? ''
  // A refusal with an action that removes it: that action is the main button, Try again the second one.
  const remedy = !!refusal && !!target && !!refusal.rootSetup && !!target.setupRoot

  /** Runs before (a remedy, or nothing), then starts the upgrade; a refusal shows its reason and remedies. */
  const run = async (before?: () => Promise<unknown>) => {
    if (!target) return
    setBusy(true)
    setError(null)
    try {
      if (before) await before()
      const { to, ...follow } = await target.start()
      setRefusal(null)
      // The target checks for the newest release first: it can install a newer version than the confirm named.
      setView({ name: target.name, from: target.from, to: to || target.to, follow })
      target.onStarted?.()
    } catch (err) {
      const r = upgradeRefusal(err)
      if (r) setRefusal(r)
      else setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open title={`Upgrade ${name}`} onClose={() => !busy && onClose()}>
      <div className="stack upgrade-dialog" data-testid="upgrade-dialog" data-step={view ? 'progress' : refusal ? 'refusal' : 'confirm'}>
        {view ? (
          <UpgradeProgress name={view.name} to={view.to} follow={view.follow} />
        ) : target && refusal ? (
          <Refusal target={target} refusal={refusal} busy={busy} onRemedy={run} />
        ) : (
          target && <Confirm target={target} />
        )}
        <ErrorNote error={error} />
        <div className="actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {view || refusal ? 'Close' : 'Cancel'}
          </button>
          {target && !view && (
            <button
              type="button"
              className={!refusal ? (target.danger ? 'btn danger' : 'btn primary') : remedy ? 'btn' : 'btn primary'}
              disabled={busy}
              onClick={() => void run()}
            >
              {busy ? 'Working…' : refusal ? 'Try again' : target.confirmLabel}
            </button>
          )}
        </div>
      </div>
    </Dialog>
  )
}

function Confirm({ target }: { target: UpgradeTarget }) {
  return (
    <div className="stack tight">
      <p>
        {versionLabel(target.from ?? '?')} → <strong>{target.to ? versionLabel(target.to) : 'newest'}</strong>.
      </p>
      {target.notes.map((n) => (
        <p key={n}>{n}</p>
      ))}
    </div>
  )
}

/** Why the target refuses, and what removes the reason, when there is something. */
function Refusal({
  target,
  refusal,
  busy,
  onRemedy,
}: {
  target: UpgradeTarget
  refusal: UpgradeRefusal
  busy: boolean
  onRemedy: (before: () => Promise<unknown>) => Promise<void>
}) {
  return (
    <div className="stack tight" data-testid="upgrade-refusal">
      <div className="callout warn small" role="alert">
        <span>
          <strong>{target.name} cannot upgrade now.</strong> {refusal.reason}
        </span>
      </div>
      {refusal.needsToken && (
        <p className="muted small" data-testid="token-hint">
          {tokenHint(target)}
        </p>
      )}
      {refusal.rootSetup && target.setupRoot && (
        <div className="actions start">
          <button type="button" className="btn primary" disabled={busy} onClick={() => void onRemedy(target.setupRoot!)}>
            Set up root access
          </button>
        </div>
      )}
    </div>
  )
}

/**
 * Where the target gets a GitHub token: only on its own machine. A token never goes from this machine to
 * another one; a target that cannot read the releases upgrades with the release files of this machine.
 */
function tokenHint(target: UpgradeTarget): string {
  switch (target.kind) {
    case 'local':
      return 'Set a GitHub token in Settings → Updates, then select Try again.'
    case 'relay':
      return 'Set a GitHub token on the relay host (Settings → Updates on that machine, or KNOLL_RELEASE_TOKEN), then select Try again.'
    default:
      return `Set a GitHub token in Settings → Updates on ${target.name}, then select Try again.`
  }
}
