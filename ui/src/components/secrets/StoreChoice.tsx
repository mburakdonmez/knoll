import { useId, useState, type FormEvent } from 'react'
import type { RelayApi } from '../../api/relay'
import type { SecretsHostSteps, SecretsStoreOption, SecretsStoreRequest, SecretsStoreStatus } from '../../api/types'
import { usePoll } from '../../hooks/usePoll'
import { count } from '../../lib/format'
import { passphraseProblem, storeLabel } from '../../lib/secretsStore'
import { CopyButton } from '../CopyButton'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'
import { PassphraseFields } from './PassphraseFields'

interface Props {
  relay: RelayApi
  status: SecretsStoreStatus
  onStatus: (s: SecretsStoreStatus) => void
  /** Loads the status again (Check again). */
  onReloadStatus: () => void
}

/**
 * Key store: the stores of the relay host (GET admin/secrets/stores) as a radio list. "" is the --secrets-store
 * flag. The stored choice replaces the flag; a loaded master key moves to the new store.
 */
export function StoreChoice({ relay, status, onStatus, onReloadStatus }: Props) {
  const id = useId()
  const stores = usePoll(() => relay.adminSecretsStores(), 0, `admin-secrets-stores:${relay.relayUrl}:${relay.prefix}`)
  const current = status.setting_stored ? status.setting : ''
  const [picked, setPicked] = useState<string | null>(null)
  const [applying, setApplying] = useState(false)
  const selected = picked ?? current
  const options = stores.data?.stores ?? []
  const flag = status.setting_flag || 'auto'
  const option = options.find((o) => o.kind === (selected || flag))
  const available = selected === '' || !!option?.available
  const changed = selected !== current

  const checkAgain = () => {
    stores.reload()
    onReloadStatus()
  }

  const row = (value: string, label: string, o?: SecretsStoreOption) => {
    const inputId = `${id}-${value || 'flag'}`
    const more = o?.note || o?.reason ? `${inputId}-more` : undefined
    return (
      <div key={value || 'flag'} className={`store-option${selected === value ? ' selected' : ''}`}>
        <label className="store-option-head" htmlFor={inputId}>
          <input
            id={inputId}
            type="radio"
            name={`${id}-store`}
            value={value}
            checked={selected === value}
            onChange={() => setPicked(value)}
            aria-labelledby={`${inputId}-name`}
            aria-describedby={[`${inputId}-marks`, more].filter(Boolean).join(' ')}
          />
          <span id={`${inputId}-name`} className="store-option-name">
            {label}
          </span>
          <span id={`${inputId}-marks`} className="store-option-marks">
            {o && <span className={`badge ${o.available ? 'state-running' : 'state-error'}`}>{o.available ? 'Available' : 'Not available'}</span>}
            {o && o.kind === status.store && <span className="badge accent">In use</span>}
            {value === current && <span className="chip">Current setting</span>}
          </span>
        </label>
        {more && (
          <div id={more} className="store-option-more">
            {o?.note && <p className="muted small">{o.note}</p>}
            {o?.reason && <p className="small warn-text">{o.reason}</p>}
          </div>
        )}
        {o && !o.available && o.host_steps && <HostSteps steps={o.host_steps} onCheck={checkAgain} />}
      </div>
    )
  }

  return (
    <section className="secrets-store-choice stack tight" aria-labelledby={`${id}-title`}>
      <h3 id={`${id}-title`} className="label">
        Key store
      </h3>
      <p className="muted small">Where the relay keeps the master key. A choice here replaces the --secrets-store flag.</p>
      <ErrorNote error={stores.error} onRetry={stores.reload} />
      {stores.loading && <p className="muted small">Checking the stores…</p>}
      {stores.data && (
        <>
          <div className="store-options" role="radiogroup" aria-label="Key store">
            {row('', `Use the --secrets-store flag (${flag})`)}
            {options.map((o) => row(o.kind, storeLabel(o), o))}
          </div>
          <div className="actions start">
            <button
              type="button"
              className="btn primary"
              disabled={!changed || !available}
              title={changed && !available ? 'This store does not work on the relay host now.' : undefined}
              onClick={() => setApplying(true)}
            >
              Use this store
            </button>
          </div>
        </>
      )}
      <Dialog open={applying} title="Change the key store" onClose={() => setApplying(false)}>
        {applying && (
          <ApplyForm
            relay={relay}
            status={status}
            store={selected}
            flag={flag}
            option={option}
            onClose={() => setApplying(false)}
            onDone={(s) => {
              onStatus(s)
              stores.reload()
              setPicked(null)
              setApplying(false)
            }}
          />
        )}
      </Dialog>
    </section>
  )
}

function HostSteps({ steps, onCheck }: { steps: SecretsHostSteps; onCheck: () => void }) {
  return (
    <div className="store-host-steps stack tight">
      <p className="small">{steps.text}</p>
      <div className="store-host-commands">
        <pre className="code-line" aria-label="Commands for the relay host">
          {steps.commands}
        </pre>
        <CopyButton text={steps.commands} label="Copy commands" />
      </div>
      <div className="actions start">
        <button type="button" className="btn small" onClick={onCheck}>
          Check again
        </button>
      </div>
    </div>
  )
}

interface ApplyProps {
  relay: RelayApi
  status: SecretsStoreStatus
  /** The chosen store kind; "" uses the --secrets-store flag again. */
  store: string
  flag: string
  /** The option of the store that applies after the change. */
  option?: SecretsStoreOption
  onClose: () => void
  onDone: (s: SecretsStoreStatus) => void
}

/** One form with the parts that the change needs: a new passphrase, the file:plain confirm and the key move. */
function ApplyForm({ relay, status, store, flag, option, onClose, onDone }: ApplyProps) {
  const [passphrase, setPassphrase] = useState('')
  const [repeat, setRepeat] = useState('')
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const needsPassphrase = !!option?.passphrase
  const plain = store === 'file:plain'
  const moves = status.enabled
  const noKey = !status.enabled && status.secrets > 0
  const from = status.store || status.setting
  const to = option ? storeLabel(option) : store || flag
  const typedOk = !plain || typed.trim() === 'file:plain'

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const problem = needsPassphrase ? passphraseProblem(passphrase, repeat) : null
    if (problem) {
      setError(new Error(problem))
      return
    }
    const req: SecretsStoreRequest = { store }
    if (needsPassphrase) req.passphrase = passphrase
    if (plain) req.confirm_plain = typed.trim()
    if (moves || noKey) req.confirm = true
    setBusy(true)
    setError(null)
    try {
      const s = await relay.adminSecretsUseStore(req)
      setPassphrase('')
      setRepeat('')
      onDone(s)
    } catch (err) {
      setError(err)
      setBusy(false)
    }
  }

  return (
    <form className="stack" aria-label="Change the key store" onSubmit={(e) => void submit(e)}>
      {needsPassphrase && (
        <>
          <PassphraseFields value={passphrase} repeat={repeat} onValue={setPassphrase} onRepeat={setRepeat} />
          <p className="small">
            The relay keeps this passphrase only in memory. After each restart, secrets stay locked until an operator unlocks them here.
            For unattended starts, use --secrets-passphrase-file or another store.
          </p>
        </>
      )}
      {plain && (
        <>
          <p className="callout error small">
            The master key is stored without encryption. Anyone who can read the relay data folder can read every secret. Use it for tests
            only.
          </p>
          <label className="field">
            <span className="label">
              Type <code>file:plain</code> to confirm
            </span>
            <input className="mono" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
          </label>
        </>
      )}
      {moves && (
        <p className="small">
          The relay moves the master key from {from} to {to}. It saves the key in {to}, reads it back and compares it. Only then does it
          remove the key from {from}.
        </p>
      )}
      {noKey && (
        <p className="callout warn small">
          The relay has {count(status.secrets, 'secret')} but no loaded key. {to} starts without the key: restore a backup after this.
        </p>
      )}
      {!needsPassphrase && !plain && !moves && !noKey && <p className="small">The relay keeps the master key in {to}.</p>}
      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || !typedOk}>
          {busy ? 'Working…' : store ? `Use ${store}` : 'Use the flag'}
        </button>
      </div>
    </form>
  )
}
