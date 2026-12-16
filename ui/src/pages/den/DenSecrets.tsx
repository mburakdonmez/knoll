import { useState } from 'react'
import type { Den, NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { SecretRefsEditor } from '../../components/SecretRefsEditor'
import { useSecretsGate } from '../../hooks/useSecretsGate'
import { notAllowed } from '../../lib/allowed'
import { checkRows, refsFromRows, refTarget, refVersion, rowsFromRefs, type SecretRow } from '../../lib/secrets'

interface Props {
  den: Den
  node: NodeSummary | undefined
  nodeRef: string
  mayManage: boolean
  onSaved: (b: Den) => void
}

/** The team secrets of a den, with an editor (PUT .../secrets). Changes apply on the next start. */
export function DenSecrets({ den, node, nodeRef, mayManage, onSaved }: Props) {
  const { client } = useApp()
  const { gate, usable, error: listError } = useSecretsGate(node)
  const [rows, setRows] = useState<SecretRow[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const refs = den.secrets ?? []

  // A local den, or a team without secrets: nothing to show.
  if (refs.length === 0 && gate && gate.needs === undefined) return null

  const save = async () => {
    if (!rows) return
    const problem = checkRows(rows)
    if (problem) {
      setError(new Error(problem))
      return
    }
    setBusy(true)
    setError(null)
    try {
      onSaved(await client.setDenSecrets(nodeRef, den.id, { secrets: refsFromRows(rows) }))
      setRows(null)
      setSaved(true)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="den-secrets stack tight" aria-label="Secrets of the den">
      <div className="tags">
        <span className="muted small">Secrets:</span>
        {rows === null && refs.length === 0 && <span className="muted small">none</span>}
        {rows === null &&
          refs.map((r) => (
            <span key={`${r.secret}:${r.env ?? r.file}`} className="chip" title={`${refVersion(r)} as ${refTarget(r)}`}>
              {r.secret} → {r.env ?? r.file}
            </span>
          ))}
        {rows === null && (
          <button
            type="button"
            className="btn small ghost"
            disabled={!mayManage || !!gate}
            title={!mayManage ? notAllowed('manage', 'den') : (gate?.reason ?? undefined)}
            onClick={() => {
              setRows(rowsFromRefs(refs))
              setError(null)
              setSaved(false)
            }}
          >
            Edit secrets
          </button>
        )}
        {saved && rows === null && (
          <span className="ok-text small" role="status">
            Saved. Applies on the next start.
          </span>
        )}
      </div>
      {rows !== null && (
        <div className="card stack">
          <SecretRefsEditor rows={rows} onChange={setRows} secrets={usable} disabled={busy} />
          <p className="muted small">Applies on the next start. Stop and start the den to use the change now.</p>
          <ErrorNote error={error ?? listError} />
          <div className="actions start">
            <button type="button" className="btn small primary" disabled={busy} onClick={() => void save()}>
              {busy ? 'Saving…' : 'Save secrets'}
            </button>
            <button type="button" className="btn small" disabled={busy} onClick={() => setRows(null)}>
              Cancel
            </button>
          </div>
        </div>
      )}
    </section>
  )
}
