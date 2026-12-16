import { useId, useRef, useState, type FormEvent } from 'react'
import type { RelayApi } from '../../api/relay'
import type { Secret, SecretCreateRequest, SecretEncoding, SecretKind, SecretUpdateRequest } from '../../api/types'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { relayHasFeature } from '../../lib/features'
import { SECRET_NAME_RE } from '../../lib/rules'
import { SECRET_MAX_VALUE, dateInput, dateToIso, fileToValue, generateSecret, parseTags, valueSize } from '../../lib/secrets'
import { decodeQrImage } from '../../lib/qr'
import { parseTOTP, type ParsedTOTP } from '../../lib/totp'

interface Props {
  open: boolean
  relay: RelayApi
  teamId: string
  /** Edit this secret; create a new one without it. */
  secret?: Secret
  onClose: () => void
  onSaved: (s: Secret) => void
}

export function SecretEditor({ open, relay, teamId, secret, onClose, onSaved }: Props) {
  return (
    <Dialog open={open} title={secret ? `Edit ${secret.name}` : 'New secret'} onClose={onClose}>
      {open && <EditorForm relay={relay} teamId={teamId} secret={secret} onClose={onClose} onSaved={onSaved} />}
    </Dialog>
  )
}

function EditorForm({ relay, teamId, secret, onClose, onSaved }: Omit<Props, 'open'>) {
  const id = useId()
  const fileRef = useRef<HTMLInputElement>(null)
  const qrRef = useRef<HTMLInputElement>(null)
  const info = usePoll(() => relay.info(), 0, `relay-info:${relay.prefix}`)
  const currentKind: SecretKind = secret?.kind ?? 'plain'
  const [name, setName] = useState(secret?.name ?? '')
  const [description, setDescription] = useState(secret?.description ?? '')
  const [tags, setTags] = useState((secret?.tags ?? []).join(', '))
  const [kind, setKind] = useState<SecretKind>(currentKind)
  const [value, setValue] = useState('')
  const [encoding, setEncoding] = useState<SecretEncoding>('text')
  const [show, setShow] = useState(false)
  const [note, setNote] = useState('')
  const [expiry, setExpiry] = useState(dateInput(secret?.expires_at))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const totp = kind === 'totp'
  // A relay without the feature cannot store a TOTP secret: no switch.
  const totpSwitch = relayHasFeature(info.data, 'totp') || currentKind === 'totp'

  const put = (v: string, enc: SecretEncoding, why: string) => {
    setValue(v)
    setEncoding(enc)
    setNote(why)
    setError(null)
  }

  const paste = async () => {
    try {
      put(await navigator.clipboard.readText(), 'text', 'Pasted from the clipboard.')
    } catch {
      setError(new Error('The clipboard cannot be read here. Show the field and paste with the keyboard.'))
    }
  }

  const upload = async (file: File | undefined) => {
    if (!file) return
    try {
      const v = await fileToValue(file)
      put(v.value, v.encoding, `${file.name}: ${v.size} bytes${v.encoding === 'base64' ? ', binary (sent as base64)' : ''}.`)
    } catch (err) {
      setError(err)
    } finally {
      if (fileRef.current) fileRef.current.value = ''
    }
  }

  const uploadQr = async (file: File | undefined) => {
    if (!file) return
    try {
      put(await decodeQrImage(file), 'text', `Read the QR code of ${file.name}.`)
    } catch (err) {
      setError(err)
    } finally {
      if (qrRef.current) qrRef.current.value = ''
    }
  }

  const switchKind = (next: SecretKind) => {
    setKind(next)
    put('', 'text', '')
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    let tagList: string[]
    try {
      if (!secret && !SECRET_NAME_RE.test(name)) throw new Error('A secret name has 1 to 64 characters: letters, digits, "_", "." and "-".')
      if (!secret && !value) throw new Error('Set a value.')
      if (secret && kind !== currentKind && !value) throw new Error(totp ? 'Set the TOTP value of the new version.' : 'Set the value of the new version.')
      if (value && valueSize(value, encoding) > SECRET_MAX_VALUE) throw new Error(`A secret has at most ${SECRET_MAX_VALUE / 1024} KB.`)
      if (totp && value) parseTOTP(value)
      if (expiry && Date.parse(dateToIso(expiry)) <= Date.now()) throw new Error('Set an expiry date in the future.')
      tagList = parseTags(tags)
    } catch (err) {
      setError(err)
      return
    }
    setBusy(true)
    try {
      let saved: Secret
      if (secret) {
        const req: SecretUpdateRequest = {}
        if (description.trim() !== secret.description) req.description = description.trim()
        if (tagList.join(',') !== (secret.tags ?? []).join(',')) req.tags = tagList
        if (value) {
          req.value = value
          req.encoding = encoding
          if (kind !== currentKind) req.kind = kind
        }
        if (expiry && expiry !== dateInput(secret.expires_at)) req.expires_at = dateToIso(expiry)
        if (!expiry && secret.expires_at) req.clear_expiry = true
        saved = await relay.updateSecret(teamId, secret.name, req)
      } else {
        const req: SecretCreateRequest = { name, value, encoding }
        if (totp) req.kind = 'totp'
        if (description.trim()) req.description = description.trim()
        if (tagList.length) req.tags = tagList
        if (expiry) req.expires_at = dateToIso(expiry)
        saved = await relay.createSecret(teamId, req)
      }
      setValue('')
      onSaved(saved)
      onClose()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const multiLine = encoding === 'base64' || value.includes('\n')
  const keepHelp = secret ? `Empty keeps version ${secret.version}. A value makes version ${secret.version + 1}.` : ''
  return (
    <form className="stack" onSubmit={(e) => void submit(e)} aria-label={secret ? 'Edit secret' : 'New secret'}>
      {!secret && (
        <label className="field">
          <span className="label">Name</span>
          <input
            className="mono"
            value={name}
            onChange={(e) => setName(e.target.value.trim())}
            maxLength={64}
            required
            placeholder="db-password"
            autoComplete="off"
            spellCheck={false}
            aria-describedby={`${id}-name-help`}
          />
          <span id={`${id}-name-help`} className="help">
            Letters, digits, "_", "." and "-". You cannot change it later.
          </span>
        </label>
      )}
      <label className="field">
        <span className="label">Description (optional)</span>
        <textarea value={description} onChange={(e) => setDescription(e.target.value)} maxLength={500} rows={2} />
      </label>
      <label className="field">
        <span className="label">Tags (optional)</span>
        <input value={tags} onChange={(e) => setTags(e.target.value)} placeholder="prod, db" spellCheck={false} aria-describedby={`${id}-tags-help`} />
        <span id={`${id}-tags-help`} className="help">
          Separate with commas. Rules can match secrets by tag.
        </span>
      </label>

      {totpSwitch && (
        <div className="field">
          <label className="inline-field">
            <input
              type="checkbox"
              role="switch"
              checked={totp}
              aria-checked={totp}
              aria-describedby={`${id}-totp-help`}
              onChange={(e) => switchKind(e.target.checked ? 'totp' : 'plain')}
            />
            <span>TOTP</span>
          </label>
          <span id={`${id}-totp-help`} className="help">
            {totp
              ? 'The relay keeps the seed and makes the 2FA codes. Dens get a code by default.'
              : 'Turn on for a 2FA seed. The relay then makes the codes.'}
            {secret && kind !== currentKind && ' The new version changes the kind.'}
          </span>
        </div>
      )}

      <div className="field">
        <label className="label" htmlFor={`${id}-value`}>
          {totp ? (secret ? 'New otpauth URI or seed (optional)' : 'otpauth URI or seed') : secret ? 'New value (optional)' : 'Value'}
        </label>
        {show ? (
          <textarea
            id={`${id}-value`}
            className="mono secret-input"
            value={value}
            onChange={(e) => put(e.target.value, encoding, '')}
            rows={4}
            autoComplete="off"
            spellCheck={false}
          />
        ) : multiLine && value ? (
          <p id={`${id}-value`} className="secret-hidden muted small">
            Value set: {valueSize(value, encoding)} bytes. Show it to see or change it.
          </p>
        ) : (
          <input
            id={`${id}-value`}
            type="password"
            className="mono"
            value={value}
            onChange={(e) => put(e.target.value, 'text', '')}
            autoComplete="new-password"
            spellCheck={false}
            placeholder={totp ? 'otpauth://totp/… or JBSWY3DPEHPK3PXP' : undefined}
          />
        )}
        <div className="actions start">
          <button type="button" className="btn small" aria-pressed={show} onClick={() => setShow(!show)}>
            {show ? 'Hide' : 'Show'}
          </button>
          <button type="button" className="btn small" onClick={() => void paste()}>
            Paste
          </button>
          {totp ? (
            <button type="button" className="btn small" onClick={() => qrRef.current?.click()}>
              Upload QR image
            </button>
          ) : (
            <>
              <button type="button" className="btn small" onClick={() => fileRef.current?.click()}>
                Upload file
              </button>
              <button type="button" className="btn small" onClick={() => put(generateSecret(), 'text', 'Generated 32 random bytes.')}>
                Generate
              </button>
            </>
          )}
          {value && (
            <button type="button" className="btn small ghost" onClick={() => put('', 'text', '')}>
              Clear
            </button>
          )}
          <input ref={fileRef} type="file" hidden aria-label="Value file" onChange={(e) => void upload(e.target.files?.[0])} />
          <input ref={qrRef} type="file" accept="image/*" hidden aria-label="QR image" onChange={(e) => void uploadQr(e.target.files?.[0])} />
        </div>
        {totp && value ? (
          <TOTPPreview value={value} />
        ) : (
          <span className="help" aria-live="polite">
            {note ||
              (totp
                ? keepHelp || 'Paste the otpauth URI or the base32 seed of the service, or upload its QR code.'
                : keepHelp || `At most ${SECRET_MAX_VALUE / 1024} KB.`)}
          </span>
        )}
      </div>

      <label className="field">
        <span className="label">Expires (optional)</span>
        <input type="date" value={expiry} onChange={(e) => setExpiry(e.target.value)} />
        <span className="help">The list warns 14 days before this date.</span>
      </label>

      <ErrorNote error={error} />
      <div className="actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? 'Saving…' : secret ? 'Save' : 'Create secret'}
        </button>
      </div>
    </form>
  )
}

/** What the relay will read from the value, or why it will refuse it. Never the seed. */
function TOTPPreview({ value }: { value: string }) {
  let parsed: ParsedTOTP
  try {
    parsed = parseTOTP(value)
  } catch (err) {
    return (
      <p className="help danger-text" role="status" aria-live="polite">
        Not a TOTP value: {err instanceof Error ? err.message : String(err)}.
      </p>
    )
  }
  return (
    <dl className="facts totp-preview" aria-label="TOTP value" aria-live="polite">
      <div>
        <dt>Issuer</dt>
        <dd>{parsed.issuer || '—'}</dd>
      </div>
      <div className="wide">
        <dt>Account</dt>
        <dd>{parsed.account || '—'}</dd>
      </div>
      <div>
        <dt>Algorithm</dt>
        <dd>{parsed.algorithm}</dd>
      </div>
      <div>
        <dt>Digits</dt>
        <dd>{parsed.digits}</dd>
      </div>
      <div>
        <dt>Period</dt>
        <dd>{parsed.period} s</dd>
      </div>
    </dl>
  )
}
