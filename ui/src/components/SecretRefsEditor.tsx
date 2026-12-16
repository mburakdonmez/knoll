import type { Secret } from '../api/types'
import { SECRET_MAX_REFS, defaultEnvName, newRow, type SecretRow } from '../lib/secrets'

interface Props {
  rows: SecretRow[]
  onChange: (rows: SecretRow[]) => void
  /** The secrets that the user may use (use in allowed). */
  secrets: Secret[]
  disabled?: boolean
}

/** The kept versions of a secret, newest first. */
function versionsOf(s: Secret | undefined): number[] {
  if (!s) return []
  const oldest = Math.max(1, s.version - Math.max(1, s.versions) + 1)
  const out: number[] = []
  for (let v = s.version; v >= oldest; v--) out.push(v)
  return out
}

/** Rows of (secret, version, variable or file) for a den. */
export function SecretRefsEditor({ rows, onChange, secrets, disabled }: Props) {
  const set = (i: number, patch: Partial<SecretRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)))

  const pickSecret = (i: number, name: string) => {
    const r = rows[i]
    const auto = r.target === 'env' ? r.name === '' || r.name === defaultEnvName(r.secret) : r.name === '' || r.name === r.secret
    const next = auto ? (r.target === 'env' ? defaultEnvName(name) : name) : r.name
    set(i, { secret: name, version: 0, name: next })
  }

  const add = () => {
    const used = new Set(rows.map((r) => r.secret))
    onChange([...rows, newRow(secrets.find((s) => !used.has(s.name))?.name ?? secrets[0]?.name ?? '')])
  }

  return (
    <div className="stack tight secret-refs">
      {rows.length === 0 && <p className="muted small">No secrets.</p>}
      {rows.map((r, i) => {
        const s = secrets.find((x) => x.name === r.secret)
        const n = i + 1
        return (
          <div key={i} className="secret-ref-row" role="group" aria-label={`Secret ${n}`}>
            <label className="field">
              <span className="label">Secret</span>
              <select value={r.secret} disabled={disabled} onChange={(e) => pickSecret(i, e.target.value)} aria-label={`Secret ${n}`}>
                <option value="">Select…</option>
                {secrets.map((x) => (
                  <option key={x.name} value={x.name}>
                    {x.name}
                  </option>
                ))}
                {r.secret && !s && <option value={r.secret}>{r.secret}</option>}
              </select>
            </label>
            <label className="field">
              <span className="label">Version</span>
              <select value={r.version} disabled={disabled} onChange={(e) => set(i, { version: Number(e.target.value) })} aria-label={`Version of secret ${n}`}>
                <option value={0}>Current</option>
                {versionsOf(s).map((v) => (
                  <option key={v} value={v}>
                    v{v} only
                  </option>
                ))}
                {r.version > 0 && !versionsOf(s).includes(r.version) && <option value={r.version}>v{r.version} only</option>}
              </select>
            </label>
            <label className="field">
              <span className="label">As</span>
              <select
                value={r.target}
                disabled={disabled}
                aria-label={`Target of secret ${n}`}
                onChange={(e) => {
                  const target = e.target.value as SecretRow['target']
                  set(i, { target, name: target === 'env' ? defaultEnvName(r.secret) : r.secret })
                }}
              >
                <option value="env">Variable</option>
                <option value="file">File</option>
              </select>
            </label>
            <label className="field grow">
              <span className="label">{r.target === 'env' ? 'Variable name' : 'File in /run/knoll/secrets'}</span>
              <input
                className="mono"
                value={r.name}
                disabled={disabled}
                onChange={(e) => set(i, { name: e.target.value.trim() })}
                placeholder={r.target === 'env' ? 'DB_PASSWORD' : 'db-password'}
                aria-label={`${r.target === 'env' ? 'Variable name' : 'File name'} of secret ${n}`}
                autoComplete="off"
                spellCheck={false}
              />
            </label>
            <button
              type="button"
              className="btn small ghost danger-text secret-ref-remove"
              disabled={disabled}
              aria-label={`Remove secret ${n}`}
              onClick={() => onChange(rows.filter((_, j) => j !== i))}
            >
              ×
            </button>
            {s?.kind === 'totp' && (
              <p className="help secret-ref-note">
                TOTP secret: the den gets the seed as an otpauth URI, not a code, because a code expires after{' '}
                {s.totp?.period ?? 30} s. A tool in the den can make codes from it.
              </p>
            )}
          </div>
        )
      })}
      <div className="actions start">
        <button type="button" className="btn small" disabled={disabled || rows.length >= SECRET_MAX_REFS || secrets.length === 0} onClick={add}>
          Add secret
        </button>
        {secrets.length === 0 && <span className="muted small">No secret of this team lets you use it.</span>}
      </div>
    </div>
  )
}
