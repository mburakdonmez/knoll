import { useRef, useState, type ReactNode } from 'react'
import { Link } from 'wouter'
import { isApiError } from '../api/client'
import type { UpdateStatus } from '../api/types'
import { useApp } from '../app-context'
import { AddProfileDialog } from '../components/AddProfileDialog'
import { CopyButton } from '../components/CopyButton'
import { Ellipsis } from '../components/Ellipsis'
import { ErrorNote } from '../components/ErrorNote'
import { BoxIcon, ServerIcon, TeamIcon, UserIcon } from '../components/Icons'
import { OnlineBadge } from '../components/StateBadge'
import { Tip } from '../components/Tip'
import { CopyGlyph, ExternalGlyph, InfoGlyph } from '../components/engine/icons'
import { VersionChip } from '../components/fleet/Upgrade'
import { usePoll } from '../hooks/usePoll'
import { useRelayUpgrade } from '../hooks/useUpgrade'
import { UpgradeButton } from '../components/fleet/Upgrade'
import { useRelaySources } from '../hooks/useRelaySources'
import { explainError } from '../lib/errors'
import { count, initials, relayHost } from '../lib/format'
import { openExternal } from '../lib/openExternal'
import { accountTeams, isRelayOperator, loadRelay, relayHref, sourceKey, type RelayAccount, type RelayView } from '../lib/relays'
import { relayPlansOn } from '../lib/seats'
import { secretsLocked } from '../lib/secrets'
import { useSqueeze } from '../lib/squeeze'

const SIGNUP: Record<string, string> = {
  open: 'Anyone may sign up.',
  invite: 'Only people with an invite may sign up.',
  closed: 'Nobody may sign up. The operator adds the users.',
}

const HEALTH: Record<string, string> = { ok: 'OK', locked: 'Locked', missing_key: 'No key', error: 'Error', off: 'Off' }

/** Squeeze levels of the relays table (lib/squeeze), in order: 1 signup, 2 current version chip, 3 Add account text, 4 team and den counts, 5 Details text. */
const SQUEEZE = { signup: 1, version: 2, addText: 3, counts: 4, detailsText: 5 } as const

export function RelaysPage() {
  const { local, profiles, list } = useRelaySources()
  const key = list.map(sourceKey).join(';')
  const views = usePoll(() => Promise.all(list.map(loadRelay)), list.length ? 30_000 : 0, `relays:${key}`)
  /** Open dialog: '' adds a relay, a URL adds an account on that relay. */
  const [adding, setAdding] = useState<string | null>(null)
  const rows = views.data ?? []
  const secrets = rows.some((v) => (isRelayOperator(v) && v.info?.secrets?.health) || secretsLocked(v.info))
  const wrap = useRef<HTMLDivElement>(null)
  const table = useRef<HTMLTableElement>(null)
  // The text in the rows: when it changes, the squeeze starts again at level 0.
  const content = [
    secrets,
    ...rows.map((v) => [v.url, v.info?.name, v.info?.version, v.update?.latest, v.info?.signup, v.accounts.length, v.usage?.users, v.usage?.nodes].join()),
  ].join('|')
  const squeeze = useSqueeze(wrap, table, content)
  const level = squeeze.level

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Relays</h1>
          <p className="muted">{local ? 'The relays of your profiles.' : 'The relay you are signed in to.'}</p>
        </div>
        {local && (
          <button type="button" className="btn primary" onClick={() => setAdding('')}>
            Add a relay
          </button>
        )}
      </div>
      <ErrorNote error={profiles.error ?? views.error} onRetry={views.reload} />
      {(profiles.loading || (list.length > 0 && views.loading)) && <p className="muted">Loading relays…</p>}
      {local && profiles.data && list.length === 0 && (
        <div className="empty card">
          <h2>No relays yet</h2>
          <p className="muted">Add a relay to reach the nodes of your teams from here.</p>
        </div>
      )}
      {rows.length > 0 && (
        <div ref={wrap} className="table-wrap card flush compact-wrap" data-scroll={squeeze.scroll || undefined}>
          <table ref={table} className="table compact-table relays-table" data-squeeze={level}>
            <caption className="sr-only">Relays</caption>
            <thead>
              <tr>
                <th scope="col" className="c-name">
                  Name
                </th>
                <th scope="col" className="c-state">
                  State
                </th>
                <th scope="col" className="c-role">
                  Role
                </th>
                <th scope="col" className="c-version">
                  Version
                </th>
                {level < SQUEEZE.signup && (
                  <th scope="col" className="c-signup">
                    Signup
                  </th>
                )}
                <th scope="col" className="c-counts">
                  Totals
                </th>
                <th scope="col" className="c-accounts">
                  Accounts
                </th>
                {secrets && (
                  <th scope="col" className="c-secrets">
                    Secrets
                  </th>
                )}
                <th scope="col" className="c-act">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {rows.map((v) => (
                <RelayRow
                  key={v.url}
                  view={v}
                  local={local}
                  secrets={secrets}
                  level={level}
                  onChanged={views.reload}
                  onSignIn={() => setAdding(v.url)}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {local && (
        <AddProfileDialog
          key={adding ?? ''}
          open={adding !== null}
          relayUrl={adding || undefined}
          onClose={() => setAdding(null)}
          onAdded={() => {
            setAdding(null)
            profiles.reload()
          }}
        />
      )}
    </div>
  )
}

/** A count with its icon; the tooltip names it. */
function Count({ icon, text, tip }: { icon: ReactNode; text: string | number; tip: string }) {
  return (
    <Tip text={tip} className="count">
      {icon}
      <span>{text}</span>
    </Tip>
  )
}

/**
 * One line per relay: name and host, state, role, version, signup, totals, accounts and actions; the
 * upgrade note or progress in a full-width row under it. The operator sees the totals of the relay, a
 * member the totals of their teams. level: the squeeze level of the table.
 */
function RelayRow({
  view,
  local,
  secrets,
  level,
  onChanged,
  onSignIn,
}: {
  view: RelayView
  local: boolean
  secrets: boolean
  level: number
  onChanged: () => void
  onSignIn: () => void
}) {
  const { client } = useApp()
  const { info, accounts } = view
  const operator = isRelayOperator(view)
  const signedIn = accounts.some((a) => a.me)
  const teams = accountTeams(accounts).map((t) => t.team)
  const expired = accounts.filter((a) => isApiError(a.error, 'unauthorized'))
  const host = relayHost(view.url)
  const name = info?.name || host
  const u = view.usage
  const teamNames = teams.map((t) => `${t.name} (${t.role})`).join(', ')
  const sum = (k: 'nodes' | 'dens') => teams.reduce((n, t) => n + t.usage[k], 0)
  // A member sees only the lock (relays from 0.2.17); the operator sees every health.
  const health = operator ? info?.secrets?.health : secretsLocked(info) ? 'locked' : undefined
  const upgrade = useRelayUpgrade(view, onChanged)

  return (
    <>
    <tr className={info ? 'item' : 'item offline'} data-testid="relay-row" aria-label={host}>
      <td className="c-name">
        <span className="name-line">
          <Ellipsis text={[name, view.url, info && `Signup: ${info.signup}`].filter(Boolean).join('\n')} className="strong row-name">
            {name}
          </Ellipsis>
          <CopyButton text={view.url} label="Copy relay URL" className="btn ghost icon small copy-on-hover" icon={<CopyGlyph />} />
        </span>
      </td>
      <td className="c-state">
        {info ? (
          <OnlineBadge online />
        ) : (
          <Tip text={view.infoError ? explainError(view.infoError).detail : 'The relay does not answer.'}>
            <OnlineBadge online={false} />
          </Tip>
        )}
      </td>
      <td className="c-role">
        {signedIn ? <span className={operator ? 'badge accent' : 'badge'}>{operator ? 'Operator' : 'Member'}</span> : <span className="muted">—</span>}
      </td>
      <td className="c-version">
        {info && (
          <VersionChip
            version={info.version}
            update={view.update ?? (info.latest ? ({ latest: info.latest } as UpdateStatus) : undefined)}
            compact={level >= SQUEEZE.version}
          />
        )}
      </td>
      {level < SQUEEZE.signup && (
        <td className="c-signup">
          {info && (
            <Tip text={SIGNUP[info.signup] ?? 'Who may sign up'} className="chip">
              {info.signup}
            </Tip>
          )}
        </td>
      )}
      <td className="c-counts">
        <span className="name-line small">
          {u ? (
            <>
              <Count
                icon={<UserIcon size={14} />}
                text={u.users}
                tip={[count(u.users, 'user'), relayPlansOn(info) && u.paid_teams > 0 ? count(u.paid_seats, 'paid seat') : ''].filter(Boolean).join(' · ')}
              />
              {level < SQUEEZE.counts && (
                <Count icon={<TeamIcon size={14} />} text={u.teams} tip={[count(u.teams, 'team'), teamNames && `Yours: ${teamNames}`].filter(Boolean).join(' · ')} />
              )}
              <Count icon={<ServerIcon size={14} />} text={`${u.online_nodes}/${u.nodes}`} tip={`${u.online_nodes}/${u.nodes} nodes online`} />
              {level < SQUEEZE.counts && <Count icon={<BoxIcon size={14} />} text={u.dens} tip={count(u.dens, 'den')} />}
            </>
          ) : signedIn ? (
            <>
              <Count icon={<TeamIcon size={14} />} text={teams.length} tip={[count(teams.length, 'team'), teamNames].filter(Boolean).join(': ')} />
              <Count icon={<ServerIcon size={14} />} text={sum('nodes')} tip={`${count(sum('nodes'), 'node')} in your teams`} />
              {level < SQUEEZE.counts && (
                <Count icon={<BoxIcon size={14} />} text={sum('dens')} tip={`${count(sum('dens'), 'den')} in your teams`} />
              )}
            </>
          ) : (
            <span className="muted">—</span>
          )}
        </span>
      </td>
      <td className="c-accounts">
        <AccountAvatars accounts={accounts} />
      </td>
      {secrets && (
        <td className="c-secrets">
          {health && (
            <Tip
              text={
                operator
                  ? [`Secrets store ${info?.secrets?.store ?? ''}`.trim(), info?.secrets?.detail].filter(Boolean).join(': ')
                  : 'Secrets are locked. Ask the relay operator to unlock them.'
              }
              className={health === 'ok' ? 'chip' : 'chip warn-chip'}
            >
              {HEALTH[health] ?? health}
            </Tip>
          )}
        </td>
      )}
      <td className="c-act">
        <div className="actions end nowrap">
          {local && (expired.length > 0 || accounts.length === 0) && (
            <button type="button" className="btn small primary" onClick={onSignIn}>
              Sign in
            </button>
          )}
          {level < SQUEEZE.detailsText ? (
            <Link href={relayHref(view.url)} className="btn small">
              Details
            </Link>
          ) : (
            <Link href={relayHref(view.url)} className="btn small icon" aria-label="Details" title="Details">
              <InfoGlyph />
            </Link>
          )}
          <button
            type="button"
            className="btn small icon"
            aria-label="Open in browser"
            title="Open in browser"
            onClick={() => void openExternal(client, view.url)}
          >
            <ExternalGlyph />
          </button>
          {local &&
            expired.length === 0 &&
            (level < SQUEEZE.addText ? (
              <button type="button" className="btn small ghost" onClick={onSignIn}>
                Add account
              </button>
            ) : (
              <button type="button" className="btn small ghost icon" aria-label="Add account" title="Add account" onClick={onSignIn}>
                <UserIcon size={14} />
              </button>
            ))}
          <UpgradeButton target={upgrade} small label="Upgrade" ariaLabel="Upgrade relay" />
        </div>
      </td>
    </tr>
    </>
  )
}

/** One circle per account with the initials; the email in the tooltip. A signed-out account is marked. */
function AccountAvatars({ accounts }: { accounts: RelayAccount[] }) {
  if (accounts.length === 0) return <span className="muted">—</span>
  return (
    <span className="name-line avatars" aria-label="Accounts">
      {accounts.map((a, i) => {
        const user = a.me?.user
        const email = user?.email ?? a.profile ?? '?'
        const out = !!a.error
        const tip = out ? `${email} · signed out` : email
        return (
          <Tip key={a.profile ?? i} text={tip}>
            <span className={out ? 'avatar expired' : 'avatar'}>{initials(user?.name, email)}</span>
          </Tip>
        )
      })}
    </span>
  )
}

/** The relay URL on one line, cut with "…", with a copy button. */
export function RelayUrl({ url }: { url: string }) {
  return (
    <div className="relay-url">
      <Ellipsis text={url} className="mono small muted" />
      <CopyButton text={url} label="Copy relay URL" className="btn ghost icon small" icon={<CopyGlyph />} />
    </div>
  )
}

/** One line per account: the email, and "signed out" when the session ended. */
export function AccountLines({ accounts }: { accounts: RelayAccount[] }) {
  return (
    <ul className="relay-lines" aria-label="Accounts">
      {accounts.map((a, i) => (
        <li key={a.profile ?? i} className="relay-line">
          <span className="relay-line-label">Account</span>
          <Ellipsis text={a.me?.user?.email ?? a.profile ?? '?'} />
          {a.error ? <span className="relay-line-marker">· signed out</span> : null}
        </li>
      ))}
    </ul>
  )
}
