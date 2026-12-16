import { useMemo, useState } from 'react'
import type { RelayApi } from '../../api/relay'
import type { Member, Rule, Secret, SecretVersion, Team } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { isManager } from '../../lib/allowed'
import { bytes, dateTime, relativeTime } from '../../lib/format'
import { describeRule, type RuleNames } from '../../lib/rules'
import { AUDIT_LABELS, auditDetailParts, canSecret } from '../../lib/secrets'
import { RuleEditor } from './RuleEditor'

type Tab = 'versions' | 'access' | 'audit'
const LABELS: Record<Tab, string> = { versions: 'Versions', access: 'Access', audit: 'Audit' }

interface Props {
  relay: RelayApi
  team: Team
  secret: Secret
  /** After a restore or a rule change. */
  onChanged: () => void
  /** Reveal one version (0: the current one). totp: the version holds a TOTP seed. */
  onReveal: (version: number, totp: boolean) => void
}

/** Versions, access and audit of one secret, in tabs. The secret page shows it. */
export function SecretDetails({ relay, team, secret, onChanged, onReveal }: Props) {
  const tabs: Tab[] = canSecret(secret, 'manage') ? ['versions', 'access', 'audit'] : ['versions', 'access']
  const [tab, setTab] = useState<Tab>('versions')
  return (
    <div className="stack">
      <div role="tablist" aria-label="Secret" className="tabs">
        {tabs.map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? 'tab active' : 'tab'}
            onClick={() => setTab(t)}
          >
            {LABELS[t]}
          </button>
        ))}
      </div>
      <div role="tabpanel" aria-label={LABELS[tab]}>
        {tab === 'versions' && <Versions relay={relay} team={team} secret={secret} onChanged={onChanged} onReveal={onReveal} />}
        {tab === 'access' && <Access relay={relay} team={team} secret={secret} />}
        {tab === 'audit' && <Audit relay={relay} team={team} secret={secret} />}
      </div>
    </div>
  )
}

interface TabProps {
  relay: RelayApi
  team: Team
  secret: Secret
}

function Versions({ relay, team, secret, onChanged, onReveal }: TabProps & Pick<Props, 'onChanged' | 'onReveal'>) {
  const versions = usePoll(() => relay.secretVersions(team.id, secret.name), 0, `secret-versions:${relay.prefix}:${team.id}:${secret.name}`)
  const [restoring, setRestoring] = useState<SecretVersion | null>(null)
  const mayRead = canSecret(secret, 'read')
  const mayWrite = canSecret(secret, 'write')
  return (
    <div className="stack">
      <ErrorNote error={versions.error} onRetry={versions.reload} />
      {versions.loading && <p className="muted">Loading versions…</p>}
      {versions.data && (
        <div className="table-wrap">
          <table className="table" aria-label="Versions">
            <thead>
              <tr>
                <th scope="col">Version</th>
                <th scope="col">Size</th>
                <th scope="col">Created</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {versions.data.map((v) => (
                <tr key={v.version}>
                  <td>
                    v{v.version} {v.current && <span className="badge state-running">Current</span>}{' '}
                    {v.kind === 'totp' && <span className="chip totp-chip">TOTP</span>}
                  </td>
                  <td className="small">
                    {bytes(v.size)}
                    {v.binary && ' · binary'}
                  </td>
                  <td className="small">
                    {relativeTime(v.created_at)}
                    {v.created_by && <span className="muted"> by {v.created_by.name || v.created_by.email}</span>}
                  </td>
                  <td>
                    <div className="actions end nowrap">
                      {mayRead && (
                        <button
                          type="button"
                          className="btn small"
                          onClick={() => onReveal(v.current ? 0 : v.version, v.kind === 'totp')}
                          aria-label={`Reveal version ${v.version}`}
                        >
                          {v.kind === 'totp' ? 'Reveal seed' : 'Reveal'}
                        </button>
                      )}
                      {mayWrite && !v.current && (
                        <button type="button" className="btn small" onClick={() => setRestoring(v)} aria-label={`Restore version ${v.version}`}>
                          Restore
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmDialog
        open={restoring !== null}
        title="Restore version"
        confirmLabel="Restore"
        onClose={() => setRestoring(null)}
        onConfirm={async () => {
          await relay.restoreSecret(team.id, secret.name, restoring!.version)
          versions.reload()
          onChanged()
        }}
      >
        <p>
          Make the value of version {restoring?.version} the current value? This adds a new version. Dens get it at their
          next start.
        </p>
      </ConfirmDialog>
    </div>
  )
}

function Access({ relay, team, secret }: TabProps) {
  const key = `${relay.prefix}:${team.id}:${secret.name}`
  const access = usePoll(() => relay.secretAccess(team.id, secret.name), 0, `secret-access:${key}`)
  const manager = isManager(team.role)
  const mayManage = canSecret(secret, 'manage')
  const members = usePoll(() => (mayManage ? relay.members(team.id) : Promise.resolve([])), 0, `members:${relay.prefix}:${team.id}:${mayManage}`)
  const groups = usePoll(() => (manager ? relay.groups(team.id) : Promise.resolve([])), 0, `groups:${relay.prefix}:${team.id}:${manager}`)
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<Rule | null>(null)
  const own = `secret:${secret.name}`

  const a = access.data
  const names: RuleNames = useMemo(
    () => ({
      users: Object.fromEntries((a?.members ?? []).map((m) => [m.user.id, m.user.name || m.user.email])),
      groups: Object.fromEntries((groups.data ?? []).map((g) => [g.id, g.name])),
    }),
    [a, groups.data],
  )

  return (
    <div className="stack">
      <ErrorNote error={access.error} onRetry={access.reload} />
      {access.loading && <p className="muted">Loading access…</p>}
      {a && (
        <>
          <p className="muted small">
            Owners and managers may do everything. Without a rule, members get{' '}
            <strong>{(a.defaults ?? []).join(', ') || 'nothing'}</strong> and viewers get nothing. A deny rule wins.
          </p>
          <h3 className="h4">Rules</h3>
          {(a.rules ?? []).length === 0 ? (
            <p className="muted small">No rule matches this secret.</p>
          ) : (
            <ul className="rule-list card flush" aria-label="Rules of the secret">
              {(a.rules ?? []).map((r) => (
                <li key={r.id} className="rule-row">
                  <span className={`badge effect-${r.effect}`}>{r.effect}</span>
                  <div className="grow">
                    <div className="rule-text">{readable(r, names)}</div>
                    {r.note && <div className="muted small">{r.note}</div>}
                    {r.resource !== own && <div className="muted small">Change it in Team → Rules.</div>}
                  </div>
                  {mayManage && r.resource === own && (
                    <button type="button" className="btn small ghost danger-text" onClick={() => setRemoving(r)} aria-label={`Remove rule: ${readable(r, names)}`}>
                      Remove
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}
          {mayManage && !adding && (
            <div className="actions start">
              <button type="button" className="btn small" onClick={() => setAdding(true)}>
                Add a rule
              </button>
            </div>
          )}
          {mayManage && adding && (
            <RuleEditor
              relay={relay}
              teamId={team.id}
              members={members.data ?? []}
              groups={groups.data ?? []}
              nodes={[]}
              names={names}
              secret={secret.name}
              save={async (req) => {
                await relay.createSecretRule(team.id, secret.name, req)
              }}
              onCancel={() => setAdding(false)}
              onSaved={() => {
                setAdding(false)
                access.reload()
              }}
            />
          )}

          <h3 className="h4">Members</h3>
          <div className="table-wrap">
            <table className="table" aria-label="Access of members">
              <thead>
                <tr>
                  <th scope="col">Member</th>
                  <th scope="col">Role</th>
                  <th scope="col">Groups</th>
                  <th scope="col">May</th>
                </tr>
              </thead>
              <tbody>
                {(a.members ?? []).map((m) => (
                  <tr key={m.user.id}>
                    <td>{m.user.name || m.user.email}</td>
                    <td className="small">{m.role}</td>
                    <td className="small">{(m.groups ?? []).map((g) => names.groups?.[g] ?? g).join(', ') || '—'}</td>
                    <td>
                      <div className="chips">
                        {(m.actions ?? []).length === 0 && <span className="muted small">nothing</span>}
                        {(m.actions ?? []).map((x) => (
                          <span key={x} className="chip">
                            {x}
                          </span>
                        ))}
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
      <ConfirmDialog
        open={removing !== null}
        title="Remove rule"
        confirmLabel="Remove rule"
        danger
        onClose={() => setRemoving(null)}
        onConfirm={async () => {
          await relay.deleteSecretRule(team.id, secret.name, removing!.id)
          access.reload()
        }}
      >
        <p>Remove the rule "{removing ? readable(removing, names) : ''}"? It stops to apply at once.</p>
      </ConfirmDialog>
    </div>
  )
}

function Audit({ relay, team, secret }: TabProps) {
  const audit = usePoll(() => relay.secretAudit(team.id, secret.name), 0, `secret-audit:${relay.prefix}:${team.id}:${secret.name}`)
  const members = usePoll(() => relay.members(team.id), 0, `members:${relay.prefix}:${team.id}`)
  return (
    <div className="stack">
      <ErrorNote error={audit.error} onRetry={audit.reload} />
      {audit.loading && <p className="muted">Loading the audit log…</p>}
      {audit.data && audit.data.length === 0 && <p className="muted">No entries.</p>}
      {audit.data && audit.data.length > 0 && (
        <div className="table-wrap">
          <table className="table" aria-label="Audit log">
            <thead>
              <tr>
                <th scope="col">Time</th>
                <th scope="col">Who</th>
                <th scope="col">Action</th>
                <th scope="col">Den</th>
                <th scope="col">From</th>
              </tr>
            </thead>
            <tbody>
              {audit.data.map((e) => (
                <tr key={e.id}>
                  <td className="small nowrap" title={dateTime(e.at)}>
                    {relativeTime(e.at)}
                  </td>
                  <td className="small" title={e.user?.name || undefined}>
                    {e.user ? e.user.email : e.node_id ? 'node' : '—'}
                  </td>
                  <td className="small">
                    <span className={e.action === 'use_denied' ? 'badge state-error' : 'chip'} title={e.action}>
                      {AUDIT_LABELS[e.action] ?? e.action}
                    </span>
                    {e.version ? ` v${e.version}` : ''}
                    {e.detail && <AuditDetail detail={e.detail} members={members.data} />}
                  </td>
                  <td className="small mono">{[e.den_id, e.node_id].filter(Boolean).join(' on ') || '—'}</td>
                  <td className="small mono">{e.from || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/** An audit detail with each user id shown as the email (the name on hover). */
export function AuditDetail({ detail, members }: { detail: string; members?: Member[] }) {
  if (!members) return <div className="muted">{detail}</div>
  return (
    <div className="muted">
      {auditDetailParts(detail, members).map((p, i) =>
        typeof p === 'string' ? (
          p
        ) : p.deleted ? (
          <span key={i} title={`User ${p.id}`}>
            deleted user
          </span>
        ) : (
          <span key={i} title={p.name || undefined}>
            {p.email}
          </span>
        ),
      )}
    </div>
  )
}

function readable(r: Rule, names: RuleNames): string {
  try {
    return describeRule(r, names)
  } catch {
    return `${r.subject}: ${r.effect} ${r.actions.join(', ')} on ${r.resource}`
  }
}
