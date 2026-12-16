import { useState } from 'react'
import { Link } from 'wouter'
import type { Secret } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { SecretsStoreCard } from '../../components/SecretsStoreCard'
import { usePoll } from '../../hooks/usePoll'
import { isManager } from '../../lib/allowed'
import { bytes, relativeTime } from '../../lib/format'
import { canSecret, expiryState, RELAY_SEGMENT, secretHref } from '../../lib/secrets'
import { totpLabel } from '../../lib/totp'
import { SecretCode } from './SecretCode'
import { SecretEditor } from './SecretEditor'
import { SecretReveal } from './SecretReveal'
import type { PanelProps } from './TeamPage'

/** Team → Secrets: the secrets of the team that the user may see, and what the user may do with each. */
export function SecretsPanel({ relay, team, operator }: PanelProps) {
  const key = `${relay.prefix}:${team.id}`
  const list = usePoll(() => relay.secrets(team.id), 0, `secrets:${key}`)
  const [editing, setEditing] = useState<Secret | 'new' | null>(null)
  const [reveal, setReveal] = useState<{ name: string; version: number; totp: boolean } | null>(null)
  const [code, setCode] = useState<string | null>(null)
  const [deleting, setDeleting] = useState<Secret | null>(null)
  const secrets = list.data ?? []
  const href = (s: Secret) => secretHref(relay.profile ?? RELAY_SEGMENT, team.id, s.name)

  return (
    <div className="stack">
      {operator && (
        <div className="card">
          <SecretsStoreCard relay={relay} />
        </div>
      )}
      <section className="callout" aria-label="How secrets work">
        <div>
          <strong>Secrets</strong> are values like passwords and keys. The relay keeps them encrypted. Attach a secret to a
          den as a variable or a file: the node gets the value at each start and keeps it only in memory.
        </div>
      </section>

      <div className="actions start">
        <button type="button" className="btn primary" onClick={() => setEditing('new')}>
          New secret
        </button>
        {!isManager(team.role) && <span className="muted small">The team rules decide who may create secrets.</span>}
      </div>

      <ErrorNote error={list.error} onRetry={list.reload} />
      {list.loading && <p className="muted">Loading secrets…</p>}
      {list.data && secrets.length === 0 && <p className="muted">No secrets that you can see.</p>}
      {secrets.length > 0 && (
        <div className="card flush table-wrap">
          <table className="table secret-table" aria-label="Secrets">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Tags</th>
                <th scope="col">Updated</th>
                <th scope="col">Expires</th>
                <th scope="col">Who can use</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {secrets.map((s) => (
                <SecretRow
                  key={s.id || s.name}
                  s={s}
                  href={href(s)}
                  onReveal={() => setReveal({ name: s.name, version: 0, totp: s.kind === 'totp' })}
                  onCode={() => setCode(s.name)}
                  onEdit={() => setEditing(s)}
                  onDelete={() => setDeleting(s)}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}

      <SecretEditor
        open={editing !== null}
        relay={relay}
        teamId={team.id}
        secret={editing === 'new' || editing === null ? undefined : editing}
        onClose={() => setEditing(null)}
        onSaved={() => list.reload()}
      />
      <SecretReveal
        relay={relay}
        teamId={team.id}
        name={reveal?.name ?? null}
        version={reveal?.version}
        totp={reveal?.totp}
        onClose={() => setReveal(null)}
      />
      <SecretCode relay={relay} teamId={team.id} name={code} onClose={() => setCode(null)} />
      <ConfirmDialog
        open={deleting !== null}
        title="Delete secret"
        confirmLabel="Delete secret"
        danger
        typedConfirm={deleting?.name}
        onClose={() => setDeleting(null)}
        onConfirm={async () => {
          await relay.deleteSecret(team.id, deleting!.name)
          list.reload()
        }}
      >
        <p>
          Delete <strong>{deleting?.name}</strong> and all its versions? Dens with this secret fail at their next start.
          You cannot undo this.
        </p>
      </ConfirmDialog>
    </div>
  )
}

interface RowProps {
  s: Secret
  /** The page of the secret: versions, access and audit. */
  href: string
  onReveal: () => void
  /** Show the current code of a TOTP secret. */
  onCode: () => void
  onEdit: () => void
  onDelete: () => void
}

function SecretRow({ s, href, onReveal, onCode, onEdit, onDelete }: RowProps) {
  const totp = s.kind === 'totp'
  const by = s.updated_by ? ` by ${s.updated_by.name || s.updated_by.email}` : ''
  return (
    <tr>
      <td>
        <Link href={href} className="mono strong" aria-label={`Details of ${s.name}`}>
          {s.name}
        </Link>
        {s.description && <div className="muted small">{s.description}</div>}
        <TOTPChip s={s} />
        <div className="muted small">
          v{s.version} · {bytes(s.size)}
          {s.binary && ' · binary'}
        </div>
      </td>
      <td>
        <div className="tags">
          {(s.tags ?? []).map((t) => (
            <span key={t} className="chip tag">
              {t}
            </span>
          ))}
        </div>
      </td>
      <td className="small">
        {relativeTime(s.updated_at)}
        <span className="muted">{by}</span>
      </td>
      <td>
        <ExpiryChip at={s.expires_at} />
      </td>
      <td className="small">{s.usable_by === 1 ? '1 member' : `${s.usable_by} members`}</td>
      <td>
        <div className="actions end nowrap">
          {totp && canSecret(s, 'use') && (
            <button type="button" className="btn small" onClick={onCode} aria-label={`Show code of ${s.name}`}>
              Show code
            </button>
          )}
          {canSecret(s, 'read') && (
            <button type="button" className="btn small" onClick={onReveal} aria-label={`Reveal ${s.name}`}>
              {totp ? 'Reveal seed' : 'Reveal'}
            </button>
          )}
          {canSecret(s, 'write') && (
            <button type="button" className="btn small" onClick={onEdit} aria-label={`Edit ${s.name}`}>
              Edit
            </button>
          )}
          <Link href={href} className="btn small ghost" aria-label={`Versions and access of ${s.name}`}>
            Details
          </Link>
          {canSecret(s, 'delete') && (
            <button type="button" className="btn small ghost danger-text" onClick={onDelete} aria-label={`Delete ${s.name}`}>
              Delete
            </button>
          )}
        </div>
      </td>
    </tr>
  )
}

/** The expiry date: a warning chip within 14 days, red when past. */
export function ExpiryChip({ at }: { at?: string }) {
  const state = expiryState(at)
  if (state === 'none') return <span className="muted small">Never</span>
  const date = new Date(at!).toLocaleDateString()
  if (state === 'past') return <span className="chip danger-chip">Expired {date}</span>
  if (state === 'soon') return <span className="chip warn-chip">Expires {date}</span>
  return <span className="small">{date}</span>
}

/** "TOTP" with the issuer and the account of a TOTP secret. Nothing for a plain secret. */
export function TOTPChip({ s }: { s: Pick<Secret, 'kind' | 'totp'> }) {
  if (s.kind !== 'totp') return null
  const label = totpLabel(s.totp)
  return (
    <div className="totp-badge small">
      <span className="chip totp-chip">TOTP</span>
      {label && <span className="muted">{label}</span>}
    </div>
  )
}
