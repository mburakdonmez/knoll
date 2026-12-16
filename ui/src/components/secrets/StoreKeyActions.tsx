import { useEffect, useState, type FormEvent } from 'react'
import { isApiError } from '../../api/client'
import type { RelayApi } from '../../api/relay'
import type { SecretsBackup, SecretsStoreStatus } from '../../api/types'
import { explainError } from '../../lib/errors'
import { count, dateTime, saveBlob } from '../../lib/format'
import { focusUnlock, UNLOCK_FIELD_ID, UNLOCK_HASH } from '../../lib/relays'
import { backupFileName, parseBackup, passphraseProblem } from '../../lib/secretsStore'
import { ConfirmDialog } from '../ConfirmDialog'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { PassphraseFields } from './PassphraseFields'

interface ActionProps {
  relay: RelayApi
  status: SecretsStoreStatus
  /** Relay host or name for the backup file name. */
  relayName: string
  onStatus: (s: SecretsStoreStatus) => void
}

/** The passphrase form of a locked file store. A 400 or 429 answer shows its text. */
export function UnlockForm({ relay, onStatus }: Pick<ActionProps, 'relay' | 'onStatus'>) {
  const [passphrase, setPassphrase] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  // The Unlock link of the locked-secrets banner opens the settings at this field.
  useEffect(() => {
    if (window.location.hash === UNLOCK_HASH) focusUnlock()
  }, [])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const s = await relay.adminSecretsUnlock(passphrase)
      setPassphrase('')
      onStatus(s)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const told = isApiError(error) && (error.status === 400 || error.status === 429)
  return (
    <form className="secrets-unlock stack tight" aria-label="Unlock secrets" onSubmit={(e) => void submit(e)}>
      <p className="callout warn small">The relay starts with secrets locked. Dens that use secrets do not start until you unlock.</p>
      <div className="secrets-unlock-row">
        <label className="field">
          <span className="label">Passphrase</span>
          <input
            id={UNLOCK_FIELD_ID}
            type="password"
            value={passphrase}
            onChange={(e) => setPassphrase(e.target.value)}
            autoComplete="current-password"
            spellCheck={false}
            required
          />
        </label>
        <button type="submit" className="btn primary" disabled={busy || !passphrase}>
          {busy ? 'Unlocking…' : 'Unlock'}
        </button>
      </div>
      {told ? (
        <div className="callout error" role="alert">
          {explainError(error).detail}
        </div>
      ) : (
        <ErrorNote error={error} />
      )}
    </form>
  )
}

type Open = 'rotate' | 'backup' | 'restore' | 'lock' | null

/** Rotate key, Back up key, Restore from backup and Lock now: each only when the health allows it. */
export function StoreKeyActions({ relay, status, relayName, onStatus }: ActionProps) {
  const [open, setOpen] = useState<Open>(null)
  const ok = status.health === 'ok'
  const canRestore = ok || status.health === 'missing_key'
  const canLock = ok && !!status.unlock
  if (!ok && !canRestore) return null
  const close = () => setOpen(null)

  return (
    <>
      <div className="actions start secrets-store-actions">
        {ok && (
          <button type="button" className="btn" onClick={() => setOpen('rotate')}>
            Rotate key
          </button>
        )}
        {ok && (
          <button type="button" className="btn" onClick={() => setOpen('backup')}>
            Back up key
          </button>
        )}
        {canRestore && (
          <button type="button" className={ok ? 'btn' : 'btn primary'} onClick={() => setOpen('restore')}>
            Restore from backup
          </button>
        )}
        {canLock && (
          <button type="button" className="btn" onClick={() => setOpen('lock')}>
            Lock now
          </button>
        )}
      </div>

      <ConfirmDialog
        open={open === 'rotate'}
        title="Rotate the master key"
        confirmLabel="Rotate key"
        onConfirm={async () => onStatus(await relay.adminSecretsRotate())}
        onClose={close}
      >
        <p>Make a new master key and encrypt every secret version again with it? Old backups stop working. Make a new backup after.</p>
      </ConfirmDialog>

      <ConfirmDialog
        open={open === 'lock'}
        title="Lock the secrets"
        confirmLabel="Lock now"
        danger
        onConfirm={async () => onStatus(await relay.adminSecretsLock())}
        onClose={close}
      >
        <p>Lock the secrets? Dens that use secrets do not start until someone unlocks.</p>
      </ConfirmDialog>

      <Dialog open={open === 'backup'} title="Back up the master key" onClose={close}>
        {open === 'backup' && <BackupForm relay={relay} relayName={relayName} onClose={close} />}
      </Dialog>

      <Dialog open={open === 'restore'} title="Restore from backup" onClose={close}>
        {open === 'restore' && <RestoreForm relay={relay} secrets={status.secrets} onStatus={onStatus} onClose={close} />}
      </Dialog>
    </>
  )
}

function BackupForm({ relay, relayName, onClose }: { relay: RelayApi; relayName: string; onClose: () => void }) {
  const [passphrase, setPassphrase] = useState('')
  const [repeat, setRepeat] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const problem = passphraseProblem(passphrase, repeat)
    if (problem) {
      setError(new Error(problem))
      return
    }
    setBusy(true)
    setError(null)
    try {
      const backup = await relay.adminSecretsExport(passphrase)
      saveBlob(new Blob([JSON.stringify(backup, null, 2)], { type: 'application/json' }), backupFileName(relayName))
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <form className="stack" aria-label="Back up the master key" onSubmit={(e) => void submit(e)}>
      <p className="small">
        The backup file holds the master key, sealed with a passphrase. With the file and the passphrase you can restore the secrets of this
        relay.
      </p>
      <PassphraseFields label="Backup passphrase" value={passphrase} repeat={repeat} onValue={setPassphrase} onRepeat={setRepeat} />
      <p className="callout warn small">Keep the file and its passphrase apart.</p>
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? 'Working…' : 'Save backup'}
        </button>
      </div>
    </form>
  )
}

function RestoreForm({
  relay,
  secrets,
  onStatus,
  onClose,
}: {
  relay: RelayApi
  secrets: number
  onStatus: (s: SecretsStoreStatus) => void
  onClose: () => void
}) {
  const [backup, setBackup] = useState<SecretsBackup | null>(null)
  const [passphrase, setPassphrase] = useState('')
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const typedOk = secrets === 0 || typed.trim() === 'restore'

  const pick = async (file: File | undefined) => {
    setBackup(null)
    setError(null)
    if (!file) return
    try {
      setBackup(parseBackup(await file.text()))
    } catch (err) {
      setError(err)
    }
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!backup) {
      setError(new Error('Choose a backup file.'))
      return
    }
    setBusy(true)
    setError(null)
    try {
      onStatus(await relay.adminSecretsImport(backup, passphrase))
      onClose()
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <form className="stack" aria-label="Restore from backup" onSubmit={(e) => void submit(e)}>
      <p className="small">
        The relay adds the keys of the backup to its key ring. First it checks that the keys open every secret.
      </p>
      <label className="field">
        <span className="label">Backup file</span>
        <input type="file" accept=".backup,.json,application/json" onChange={(e) => void pick(e.target.files?.[0])} />
        {backup && (
          <span className="help">
            Made {dateTime(backup.created_at)} · {count(backup.key_ids?.length ?? 0, 'key')}
          </span>
        )}
      </label>
      <label className="field">
        <span className="label">Backup passphrase</span>
        <input
          type="password"
          value={passphrase}
          onChange={(e) => setPassphrase(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          required
        />
      </label>
      {secrets > 0 && (
        <>
          <p className="callout warn small">The relay has {count(secrets, 'secret')}. Restore only a backup of this relay.</p>
          <label className="field">
            <span className="label">
              Type <code>restore</code> to confirm
            </span>
            <input className="mono" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
          </label>
        </>
      )}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || !backup || !passphrase || !typedOk}>
          {busy ? 'Working…' : 'Restore'}
        </button>
      </div>
    </form>
  )
}
