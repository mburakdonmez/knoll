import { useState } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import type { Secret, Team } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Dialog } from '../components/Dialog'
import { ErrorNote } from '../components/ErrorNote'
import { usePoll } from '../hooks/usePoll'
import { loadSecrets, storeProblem, useSecretSources, useSegmentRelay, type SecretSourceView } from '../hooks/useSecretSources'
import { relayHasFeature } from '../lib/features'
import { bytes, relativeTime, relayHost } from '../lib/format'
import { relayHref, unlockHref } from '../lib/relays'
import {
  canSecret,
  parseSecretFilters,
  RELAY_SEGMENT,
  secretFiltersQuery,
  secretHref,
  teamFilterKey,
  type SecretFilters,
} from '../lib/secrets'
import { ExpiryChip, TOTPChip } from './team/Secrets'
import { SecretCode } from './team/SecretCode'
import { SecretDetails } from './team/SecretDetails'
import { SecretEditor } from './team/SecretEditor'
import { SecretReveal } from './team/SecretReveal'

/** The actions of the "You can" column. */
const MAY = ['use', 'read', 'write', 'manage']

interface Row {
  source: SecretSourceView
  team: Team
  secret: Secret
}

interface TeamChoice {
  source: SecretSourceView
  team: Team
}

const relayLabel = (v: SecretSourceView) => relayHost(v.relayUrl) || v.info?.name || v.key

/** Every secret of every team the user can see, in one table. */
export function SecretsPage() {
  const search = useSearch()
  const [, navigate] = useLocation()
  const filters = parseSecretFilters(search)
  const setFilters = (next: Partial<SecretFilters>) => {
    const q = secretFiltersQuery({ ...filters, ...next })
    navigate(q ? `/secrets?${q}` : '/secrets', { replace: true })
  }
  const src = useSecretSources()
  const key = src.sources.map((s) => s.key).join(',')
  const list = usePoll(() => loadSecrets(src.sources), 30_000, `secrets-page:${key}`)
  const [picking, setPicking] = useState(false)
  const [creating, setCreating] = useState<TeamChoice | null>(null)

  const views = list.data ?? []
  const many = views.length > 1
  const withSecrets = views.filter((v) => relayHasFeature(v.info, 'secrets'))
  const rows: Row[] = views.flatMap((v) => v.teams.flatMap((t) => t.secrets.map((secret) => ({ source: v, team: t.team, secret }))))
  const teams: TeamChoice[] = views.flatMap((v) => (storeProblem(v) ? [] : v.teams.filter((t) => !t.error).map((t) => ({ source: v, team: t.team }))))
  const teamLabel = (c: TeamChoice) => (many ? `${c.team.name} (${c.source.key})` : c.team.name)
  const tags = [...new Set(rows.flatMap((r) => r.secret.tags ?? []))].sort()
  const q = filters.q.trim().toLowerCase()
  const shown = rows.filter(
    (r) =>
      (!filters.team || teamFilterKey(r.source.key, r.team.id) === filters.team) &&
      (!filters.tag || (r.secret.tags ?? []).includes(filters.tag)) &&
      (!q || [r.secret.name, r.secret.description, r.team.name, ...(r.secret.tags ?? [])].some((x) => x.toLowerCase().includes(q))),
  )
  const filtered = !!(filters.q || filters.team || filters.tag)
  const loading = src.loading || list.loading

  const startCreate = () => {
    if (teams.length === 1) setCreating(teams[0])
    else setPicking(true)
  }

  return (
    <div className="page secrets-page">
      <div className="page-head">
        <div>
          <h1>Secrets</h1>
          <p className="muted">
            {rows.length} {rows.length === 1 ? 'secret' : 'secrets'} in {teams.length} {teams.length === 1 ? 'team' : 'teams'}
          </p>
        </div>
        <button
          type="button"
          className="btn primary"
          disabled={teams.length === 0}
          title={teams.length ? undefined : 'No team with a ready secret store.'}
          onClick={startCreate}
        >
          New secret
        </button>
      </div>

      <ErrorNote error={src.error} />
      {views.map((v) => (
        <SourceNotes key={v.key} v={v} label={relayLabel(v)} onRetry={list.reload} />
      ))}

      {rows.length > 0 && (
        <div className="toolbar table-filters" role="search" aria-label="Filter secrets">
          <input
            type="search"
            className="filter-search"
            aria-label="Search secrets"
            placeholder="Search name, description, team, tag"
            value={filters.q}
            onChange={(e) => setFilters({ q: e.target.value })}
          />
          {teams.length > 1 && (
            <label className="filter">
              <span className="sr-only">Team</span>
              <select aria-label="Team" value={filters.team} onChange={(e) => setFilters({ team: e.target.value })}>
                <option value="">All teams</option>
                {teams.map((c) => (
                  <option key={teamFilterKey(c.source.key, c.team.id)} value={teamFilterKey(c.source.key, c.team.id)}>
                    {teamLabel(c)}
                  </option>
                ))}
              </select>
            </label>
          )}
          {tags.length > 0 && (
            <label className="filter">
              <span className="sr-only">Tag</span>
              <select aria-label="Tag" value={filters.tag} onChange={(e) => setFilters({ tag: e.target.value })}>
                <option value="">Any tag</option>
                {tags.map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
      )}

      <ErrorNote error={list.error} onRetry={list.reload} />
      {loading && <p className="muted">Loading secrets…</p>}

      {!loading && list.data && withSecrets.length === 0 && (
        <div className="empty card">
          <h2>No relay with secrets</h2>
          <p className="muted">
            Team secrets come from a relay. {src.sources.length === 0 ? 'Sign in to a relay under Profiles.' : 'Ask the relay operator to update the relay.'}
          </p>
          {src.sources.length === 0 && (
            <Link href="/profiles" className="btn primary">
              Open Profiles
            </Link>
          )}
        </div>
      )}
      {!loading && withSecrets.length > 0 && rows.length === 0 && <EmptySecrets views={withSecrets} onCreate={teams.length ? startCreate : undefined} />}
      {rows.length > 0 && shown.length === 0 && (
        <p className="muted" role="status">
          No secret matches.{' '}
          {filtered && (
            <button type="button" className="btn link" onClick={() => setFilters({ q: '', team: '', tag: '' })}>
              Clear the filters
            </button>
          )}
        </p>
      )}
      {shown.length > 0 && <SecretTable rows={shown} many={many} />}

      <TeamPicker
        open={picking}
        teams={teams}
        label={teamLabel}
        onClose={() => setPicking(false)}
        onPick={(c) => {
          setPicking(false)
          setCreating(c)
        }}
      />
      {creating && (
        <SecretEditor
          open
          relay={creating.source.api}
          teamId={creating.team.id}
          onClose={() => setCreating(null)}
          onSaved={() => list.reload()}
        />
      )}
    </div>
  )
}

/** A store that is off or locked, and teams whose list failed. */
function SourceNotes({ v, label, onRetry }: { v: SecretSourceView; label: string; onRetry: () => void }) {
  const problem = storeProblem(v)
  if (v.error) return <ErrorNote error={v.error} onRetry={onRetry} />
  return (
    <>
      {problem && (
        <div className="callout warn" role="alert">
          <div>
            <strong>{problem === 'locked' ? `Secrets are locked on ${label}.` : `Secrets are off on ${label}.`}</strong>{' '}
            Dens cannot get secrets from this relay.{' '}
            {v.operator ? (
              problem === 'locked' ? (
                <Link href={unlockHref(v.relayUrl)}>Unlock them in the relay settings</Link>
              ) : (
                <Link href={relayHref(v.relayUrl, 'settings')}>Set up the secret store</Link>
              )
            ) : problem === 'locked' ? (
              'Ask the relay operator to unlock them.'
            ) : (
              'Ask the relay operator.'
            )}
          </div>
        </div>
      )}
      {!problem && v.teams.filter((t) => t.error).map((t) => <ErrorNote key={t.team.id} error={t.error} onRetry={onRetry} />)}
    </>
  )
}

function EmptySecrets({ views, onCreate }: { views: SecretSourceView[]; onCreate?: () => void }) {
  const op = views.find((v) => v.operator)
  return (
    <div className="empty card secrets-empty">
      <h2>No secrets yet</h2>
      <p className="muted">
        A secret is a value like a password or a key. The relay keeps it encrypted. The team rules decide who may use, read or
        change it.
      </p>
      <p className="muted">
        The secret store of the relay must be ready.
        {op && (
          <>
            {' '}
            <Link href={relayHref(op.relayUrl, 'settings')}>Check the secret store</Link>.
          </>
        )}
      </p>
      <p className="muted">
        Attach a secret to a den when you create it, or later on the den page. In a running den, the Secrets button puts
        a secret in the clipboard or in a file.
      </p>
      {onCreate && (
        <button type="button" className="btn primary" onClick={onCreate}>
          Create a secret
        </button>
      )}
    </div>
  )
}

function SecretTable({ rows, many }: { rows: Row[]; many: boolean }) {
  const [code, setCode] = useState<Row | null>(null)
  return (
    <div className="card flush table-wrap">
      <table className="table secret-table" aria-label="Secrets">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Team</th>
            <th scope="col">Tags</th>
            <th scope="col">Updated</th>
            <th scope="col">Expires</th>
            <th scope="col">You can</th>
            <th scope="col">
              <span className="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => {
            const { source, team, secret: s } = row
            return (
            <tr key={`${source.key}|${team.id}|${s.name}`}>
              <td>
                <Link href={secretHref(source.key, team.id, s.name)} className="mono strong">
                  {s.name}
                </Link>
                {s.description && <div className="muted small">{s.description}</div>}
                <TOTPChip s={s} />
              </td>
              <td className="small">
                {team.name}
                {many && <div className="muted small">{source.key === RELAY_SEGMENT ? relayLabel(source) : source.key}</div>}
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
              <td className="small">{relativeTime(s.updated_at)}</td>
              <td>
                <ExpiryChip at={s.expires_at} />
              </td>
              <td>
                <div className="chips" aria-label={`You can on ${s.name}`}>
                  {MAY.filter((a) => canSecret(s, a)).map((a) => (
                    <span key={a} className="chip">
                      {a}
                    </span>
                  ))}
                  {!MAY.some((a) => canSecret(s, a)) && <span className="muted small">list only</span>}
                </div>
              </td>
              <td>
                {s.kind === 'totp' && canSecret(s, 'use') && (
                  <button type="button" className="btn small" onClick={() => setCode(row)} aria-label={`Show code of ${s.name}`}>
                    Show code
                  </button>
                )}
              </td>
            </tr>
            )
          })}
        </tbody>
      </table>
      {code && <SecretCode relay={code.source.api} teamId={code.team.id} name={code.secret.name} onClose={() => setCode(null)} />}
    </div>
  )
}

function TeamPicker({
  open,
  teams,
  label,
  onClose,
  onPick,
}: {
  open: boolean
  teams: TeamChoice[]
  label: (c: TeamChoice) => string
  onClose: () => void
  onPick: (c: TeamChoice) => void
}) {
  const [index, setIndex] = useState(0)
  return (
    <Dialog open={open} title="New secret" onClose={onClose}>
      <form
        className="stack"
        aria-label="Choose a team"
        onSubmit={(e) => {
          e.preventDefault()
          if (teams[index]) onPick(teams[index])
        }}
      >
        <label className="field">
          <span className="label">Team</span>
          <select value={index} onChange={(e) => setIndex(Number(e.target.value))}>
            {teams.map((c, i) => (
              <option key={teamFilterKey(c.source.key, c.team.id)} value={i}>
                {label(c)}
              </option>
            ))}
          </select>
          <span className="help">The team rules decide who may create secrets.</span>
        </label>
        <div className="actions">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={teams.length === 0}>
            Continue
          </button>
        </div>
      </form>
    </Dialog>
  )
}

/** One secret: its facts, Reveal, Edit and Delete, then versions, access and audit. */
export function SecretPage({ relaySeg, teamId, name }: { relaySeg: string; teamId: string; name: string }) {
  const { me } = useApp()
  const [, navigate] = useLocation()
  const relay = useSegmentRelay(relaySeg)
  const team = usePoll(() => relay.team(teamId), 0, `team:${relay.prefix}:${teamId}`)
  const secret = usePoll(() => relay.secret(teamId, name), 0, `secret:${relay.prefix}:${teamId}:${name}`)
  const [reveal, setReveal] = useState<{ version: number; totp: boolean } | null>(null)
  const [code, setCode] = useState(false)
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const s = secret.data
  const t = team.data
  const teamPath =
    me.context === 'local' ? `/profiles/${encodeURIComponent(relaySeg)}/teams/${encodeURIComponent(teamId)}/secrets` : `/teams/${encodeURIComponent(teamId)}/secrets`

  return (
    <div className="page secret-page">
      <nav aria-label="Breadcrumb" className="crumbs">
        <Link href="/secrets">Secrets</Link> <span aria-hidden="true">/</span> <span className="mono">{name}</span>
      </nav>
      <ErrorNote error={secret.error ?? team.error} onRetry={secret.reload} />
      {secret.loading && <p className="muted">Loading the secret…</p>}
      {s && (
        <>
          <div className="page-head">
            <div className="stack tight">
              <h1 className="mono">{s.name}</h1>
              <p className="muted small">
                Team <Link href={teamPath}>{t?.name ?? teamId}</Link>
                {me.context === 'local' && ` · ${relaySeg}`} · v{s.version} · {bytes(s.size)}
                {s.binary && ' · binary'} · updated {relativeTime(s.updated_at)}
                {s.updated_by && ` by ${s.updated_by.name || s.updated_by.email}`}
              </p>
              {s.description && <p>{s.description}</p>}
              <TOTPChip s={s} />
              <div className="tags">
                {(s.tags ?? []).map((x) => (
                  <span key={x} className="chip tag">
                    {x}
                  </span>
                ))}
                <ExpiryChip at={s.expires_at} />
              </div>
            </div>
            <div className="actions nowrap">
              {s.kind === 'totp' && canSecret(s, 'use') && (
                <button type="button" className="btn primary" onClick={() => setCode(true)}>
                  Show code
                </button>
              )}
              {canSecret(s, 'read') && (
                <button type="button" className="btn" onClick={() => setReveal({ version: 0, totp: s.kind === 'totp' })}>
                  {s.kind === 'totp' ? 'Reveal seed' : 'Reveal'}
                </button>
              )}
              {canSecret(s, 'write') && (
                <button type="button" className="btn" onClick={() => setEditing(true)}>
                  Edit
                </button>
              )}
              {canSecret(s, 'delete') && (
                <button type="button" className="btn ghost danger-text" onClick={() => setDeleting(true)}>
                  Delete
                </button>
              )}
            </div>
          </div>
          {t && (
            <SecretDetails
              key={s.name}
              relay={relay}
              team={t}
              secret={s}
              onChanged={secret.reload}
              onReveal={(version, totp) => setReveal({ version, totp })}
            />
          )}
          <SecretReveal
            relay={relay}
            teamId={teamId}
            name={reveal === null ? null : s.name}
            version={reveal?.version ?? 0}
            totp={reveal?.totp}
            onClose={() => setReveal(null)}
          />
          <SecretCode relay={relay} teamId={teamId} name={code ? s.name : null} onClose={() => setCode(false)} />
          <SecretEditor
            open={editing}
            relay={relay}
            teamId={teamId}
            secret={s}
            onClose={() => setEditing(false)}
            onSaved={(next) => secret.mutate(() => next)}
          />
          <ConfirmDialog
            open={deleting}
            title="Delete secret"
            confirmLabel="Delete secret"
            danger
            typedConfirm={s.name}
            onClose={() => setDeleting(false)}
            onConfirm={async () => {
              await relay.deleteSecret(teamId, s.name)
              navigate('/secrets')
            }}
          >
            <p>
              Delete <strong>{s.name}</strong> and all its versions? Dens with this secret fail at their next start. You
              cannot undo this.
            </p>
          </ConfirmDialog>
        </>
      )}
    </div>
  )
}
