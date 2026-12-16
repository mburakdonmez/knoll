import { useId, useState, type ReactNode } from 'react'
import { Link } from 'wouter'
import type { Den, NodeSummary, Secret, SecretUseAction, SecretUseRequest, SecretUseResult, SecretUseValue } from '../../api/types'
import { useApp } from '../../app-context'
import { CopyField } from '../../components/CopyButton'
import { Dialog } from '../../components/Dialog'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { useSecretsGate } from '../../hooks/useSecretsGate'
import { hasFeature, RELAY_FEATURE_SINCE, relayHasFeature } from '../../lib/features'
import { dateTime } from '../../lib/format'
import {
  checkUsePath,
  defaultUsePath,
  exportSnippet,
  LOCAL_DEN_SECRETS,
  SECRET_RUN_DIR,
} from '../../lib/secrets'
import { versionLabel } from '../../lib/updates'

/** UI defaults: clear the den clipboard after 30 s, delete a file after 10 minutes. */
const CLEAR_SEC = 30
const DELETE_MINUTES = 10
const MAX_MINUTES = 1440

const ACTION_LABEL: Record<SecretUseAction, string> = { clipboard: 'Clipboard', file: 'File', type: 'Type' }
const BUTTON_LABEL: Record<SecretUseAction, string> = {
  clipboard: 'Copy to den clipboard',
  file: 'Write to file',
  type: 'Type it',
}

/** auto: the node picks /run/knoll/secrets when the den has it, else /tmp. */
type Where = 'auto' | 'tmp' | 'custom'

interface Props {
  open: boolean
  den: Den
  node: NodeSummary | undefined
  nodeRef: string
  /** The action to show first. Default: clipboard on a desktop, file on a shell. */
  action?: SecretUseAction
  onClose: () => void
}

/** Puts a team secret into the running den: its clipboard, a file, or typed. The value never comes to this UI. */
export function SecretUseDialog({ open, den, onClose, ...rest }: Props) {
  return (
    <Dialog open={open} title={`Use a secret in ${den.name}`} wide onClose={onClose}>
      <Picker den={den} {...rest} />
    </Dialog>
  )
}

function Picker({ den, node, nodeRef, action: first }: Omit<Props, 'open' | 'onClose'>) {
  const { client } = useApp()
  const id = useId()
  const desktop = den.kind === 'desktop'
  const actions: SecretUseAction[] = desktop ? ['clipboard', 'file', 'type'] : ['file']
  const [action, setAction] = useState<SecretUseAction>(first && actions.includes(first) ? first : actions[0])
  const src = useSecretsGate(node)
  const [q, setQ] = useState('')
  const [clear, setClear] = useState(true)
  const [where, setWhere] = useState<Where>('auto')
  const [custom, setCustom] = useState('')
  const [del, setDel] = useState(true)
  const [minutes, setMinutes] = useState(DELETE_MINUTES)
  const [busy, setBusy] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [result, setResult] = useState<SecretUseResult | null>(null)
  const [value, setValue] = useState<SecretUseValue>('otp')

  let blocked: ReactNode = null
  if (!node) blocked = 'Loading the node…'
  else if (!src.linked) blocked = LOCAL_DEN_SECRETS
  else if (den.state !== 'running') blocked = 'Start the den first.'
  else if (!hasFeature(node, 'secret_use'))
    blocked = (
      <>
        <NeedsUpgrade node={node} feature="secret_use" /> This node cannot put a secret in a running den.
      </>
    )
  else if (src.gate) blocked = src.gate.reason
  else if (src.relayInfo && !relayHasFeature(src.relayInfo, 'secret_use'))
    blocked = (
      <>
        <span className="chip warn-chip">Needs Knoll {versionLabel(RELAY_FEATURE_SINCE.secret_use)}</span> The relay cannot give
        secrets to a running den.
      </>
    )

  const minutesOk = Number.isInteger(minutes) && minutes >= 1 && minutes <= MAX_MINUTES
  const pathProblem = action === 'file' && where === 'custom' ? checkUsePath(custom) : null
  const optionsProblem = pathProblem ?? (action === 'file' && del && !minutesOk ? `Type 1 to ${MAX_MINUTES} minutes.` : null)
  const needle = q.trim().toLowerCase()
  const shown = src.usable.filter((s) => !needle || [s.name, s.description, ...(s.tags ?? [])].some((x) => x.toLowerCase().includes(needle)))
  const team = node?.team_name || node?.team_id || ''
  // Relays before the totp feature have no TOTP secrets and no value choice.
  const totpRelay = relayHasFeature(src.relayInfo, 'totp')
  const isTotp = (s: Secret) => totpRelay && s.kind === 'totp'
  const anyTotp = src.usable.some(isTotp)
  const anyPlain = src.usable.some((s) => !isTotp(s))
  // With codes, the node clears or deletes at the code expiry when that is sooner than the delay.
  const codes = anyTotp && value === 'otp'

  const use = async (s: Secret) => {
    const req: SecretUseRequest = { secret: s.name, action }
    if (isTotp(s)) req.value = value
    if (action === 'clipboard' && clear) req.clear_after_sec = CLEAR_SEC
    if (action === 'file') {
      if (where === 'tmp') req.path = defaultUsePath(s.name)
      if (where === 'custom') req.path = custom.trim()
      if (del) req.delete_after_sec = minutes * 60
    }
    setBusy(s.name)
    setError(null)
    setResult(null)
    try {
      setResult(await client.secretUse(nodeRef, den.id, req))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(null)
    }
  }

  return (
    <div className="stack secret-use">
      {blocked && (
        <div className="callout warn" role="note">
          <span>{blocked}</span>
        </div>
      )}
      {actions.length > 1 && (
        <div className="segmented compact" role="radiogroup" aria-label="Action">
          {actions.map((a) => (
            <button
              key={a}
              type="button"
              role="radio"
              aria-checked={action === a}
              className={action === a ? 'active' : undefined}
              onClick={() => {
                setAction(a)
                setResult(null)
              }}
            >
              {ACTION_LABEL[a]}
            </button>
          ))}
        </div>
      )}

      {anyTotp && (
        <div className="secret-use-options">
          <div className="segmented compact" role="radiogroup" aria-label="TOTP secrets give">
            {(['otp', 'secret'] as const).map((v) => (
              <button
                key={v}
                type="button"
                role="radio"
                aria-checked={value === v}
                className={value === v ? 'active' : undefined}
                onClick={() => {
                  setValue(v)
                  setResult(null)
                }}
              >
                {v === 'otp' ? 'Code' : 'Secret'}
              </button>
            ))}
          </div>
          <p className="help">
            {value === 'otp'
              ? 'A TOTP secret gives its current code. The relay makes it and logs the use.'
              : 'A TOTP secret gives its seed as an otpauth URI. A tool in the den can make codes from it.'}
          </p>
        </div>
      )}

      {action === 'clipboard' && (
        <div className="secret-use-options">
          <label className="inline-field">
            <input type="checkbox" checked={clear} onChange={(e) => setClear(e.target.checked)} />
            <span>{codes ? (anyPlain ? `Clear after ${CLEAR_SEC} s, a code when it expires` : 'Clear when the code expires') : `Clear after ${CLEAR_SEC} s`}</span>
          </label>
          <p className="help">The value goes to the den clipboard only, never to this computer.</p>
        </div>
      )}
      {action === 'file' && (
        <fieldset className="secret-use-options field">
          <legend className="label">File</legend>
          <label className="inline-field">
            <input type="radio" name={`${id}-where`} checked={where === 'auto'} onChange={() => setWhere('auto')} />
            <span>
              <span className="mono small">{SECRET_RUN_DIR}&lt;name&gt;</span>{' '}
              <span className="muted small">in memory, gone when the den stops. Without it: /tmp.</span>
            </span>
          </label>
          <label className="inline-field">
            <input type="radio" name={`${id}-where`} checked={where === 'tmp'} onChange={() => setWhere('tmp')} />
            <span className="mono small">{defaultUsePath('<name>')}</span>
          </label>
          <label className="inline-field">
            <input type="radio" name={`${id}-where`} checked={where === 'custom'} onChange={() => setWhere('custom')} />
            <span>Other path</span>
          </label>
          {where === 'custom' && (
            <input
              type="text"
              className="mono"
              aria-label="File path"
              placeholder="/home/knoll/.config/app/token"
              value={custom}
              onChange={(e) => setCustom(e.target.value)}
            />
          )}
          {codes && !anyPlain ? (
            <label className="inline-field">
              <input type="checkbox" checked={del} onChange={(e) => setDel(e.target.checked)} />
              <span>Delete when the code expires</span>
            </label>
          ) : (
            <label className="inline-field">
              <input type="checkbox" checked={del} onChange={(e) => setDel(e.target.checked)} />
              <span>Delete after</span>
              <input
                type="number"
                className="secret-use-minutes"
                aria-label="Minutes"
                min={1}
                max={MAX_MINUTES}
                disabled={!del}
                value={Number.isNaN(minutes) ? '' : minutes}
                onChange={(e) => setMinutes(e.target.valueAsNumber)}
              />
              <span>{codes ? 'minutes, a code when it expires' : 'minutes'}</span>
            </label>
          )}
          {optionsProblem && <p className="field-problem small">{optionsProblem}</p>}
        </fieldset>
      )}
      {action === 'type' && (
        <p className="help">Knoll types the value on the den display. Put the cursor in the right field first.</p>
      )}

      <div className="secret-use-head">
        <input type="search" aria-label="Search secrets" placeholder="Search secrets" value={q} onChange={(e) => setQ(e.target.value)} />
        {team && <span className="muted small">Team {team}</span>}
      </div>

      <ErrorNote error={error ?? src.error} />
      {result && <UseResult r={result} />}

      {src.loading && <p className="muted">Loading secrets…</p>}
      {!blocked && !src.loading && src.usable.length === 0 && (
        <p className="muted">
          You may not use a secret of this team. <Link href="/secrets">Open Secrets</Link>
        </p>
      )}
      {shown.length > 0 && (
        <ul className="secret-use-list" aria-label="Secrets you may use">
          {shown.map((s) => {
            const notText = s.binary && action !== 'file'
            return (
              <li key={s.name} className="secret-use-row">
                <div className="grow">
                  <span className="mono strong">{s.name}</span>
                  {isTotp(s) && (
                    <span className="chip totp-chip" title={value === 'otp' ? 'Gives the current code' : 'Gives the otpauth URI'}>
                      {value === 'otp' ? 'TOTP code' : 'TOTP secret'}
                    </span>
                  )}
                  {s.description && <div className="muted small">{s.description}</div>}
                </div>
                <button
                  type="button"
                  className={action === 'file' && !desktop ? 'btn small primary' : 'btn small'}
                  disabled={!!blocked || !!optionsProblem || notText || busy !== null}
                  title={notText ? 'Only a text secret can go to the clipboard or be typed.' : undefined}
                  aria-label={`${BUTTON_LABEL[action]}: ${s.name}`}
                  onClick={() => void use(s)}
                >
                  {busy === s.name ? 'Working…' : BUTTON_LABEL[action]}
                </button>
              </li>
            )
          })}
        </ul>
      )}
      {src.usable.length > 0 && shown.length === 0 && <p className="muted">No secret matches.</p>}
    </div>
  )
}

function UseResult({ r }: { r: SecretUseResult }) {
  const code = r.value === 'otp'
  // A code lives for seconds: the time with seconds, not the date.
  const expiry = code && r.expires_at ? ` The code expires at ${new Date(r.expires_at).toLocaleTimeString()}.` : ''
  if (r.action === 'clipboard') {
    return (
      <div className="callout ok" role="status">
        <span>
          {code ? 'The code is in the den clipboard.' : 'In the den clipboard.'} Press Ctrl+V in the den.
          {expiry}
          {r.clear_at && ` Knoll clears it at ${dateTime(r.clear_at)}.`}
        </span>
      </div>
    )
  }
  if (r.action === 'type') {
    return (
      <div className="callout ok" role="status">
        <span>
          Typed {code ? `the code of ${r.secret}` : r.secret} in the den.{expiry}
        </span>
      </div>
    )
  }
  const path = r.path ?? defaultUsePath(r.secret)
  return (
    <div className="callout ok stack tight" role="status">
      <span>
        {code ? 'Wrote the code to the file' : 'Written to the file'}
        {r.mode || r.owner ? ` (mode ${r.mode ?? '0600'}, owner ${r.owner ?? 'knoll'})` : ''}.{expiry}{' '}
        {r.delete_at ? `Knoll deletes it at ${dateTime(r.delete_at)}.` : 'The file stays until you delete it.'}
      </span>
      <CopyField value={path} label="Path" />
      <CopyField value={exportSnippet(r.secret, path)} label="Command" />
    </div>
  )
}
