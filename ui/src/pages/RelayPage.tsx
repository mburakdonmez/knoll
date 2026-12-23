import type { KeyboardEvent } from 'react'
import { Link, useLocation } from 'wouter'
import type { UpdateStatus } from '../api/types'
import { Ellipsis } from '../components/Ellipsis'
import { ErrorNote } from '../components/ErrorNote'
import { OnlineBadge } from '../components/StateBadge'
import { UpgradeButton, VersionChip } from '../components/fleet/Upgrade'
import { NodesTab } from '../components/relay/NodesTab'
import { SettingsTab } from '../components/relay/SettingsTab'
import { TeamsTab } from '../components/relay/TeamsTab'
import { UsersTab } from '../components/relay/UsersTab'
import { usePoll } from '../hooks/usePoll'
import { useRelaySources } from '../hooks/useRelaySources'
import { useTabFocus } from '../hooks/useTabFocus'
import { useRelayUpgrade } from '../hooks/useUpgrade'
import { RELAY_FEATURE_SINCE } from '../lib/features'
import { relayHost } from '../lib/format'
import { isRelayOperator, loadRelay, relayCanManage, sourceKey, UNLOCK_HASH, type RelayTabProps, type RelayView } from '../lib/relays'
import { secretsLocked } from '../lib/secrets'
import { tabForKey } from '../lib/tabKeys'
import { versionLabel } from '../lib/updates'
import { AccountLines, RelayUrl } from './RelaysPage'

type Tab = 'users' | 'teams' | 'nodes' | 'settings'
const LABEL: Record<Tab, string> = { users: 'Users', teams: 'Teams', nodes: 'Nodes', settings: 'Settings' }

/** One relay: header and tabs. The operator gets Users and Settings. A member sees the teams and nodes of their teams. */
export function RelayPage({ relayRef, tab: rawTab }: { relayRef: string; tab?: string }) {
  const [, navigate] = useLocation()
  const { profiles, list } = useRelaySources()
  const src = list.find((s) => relayHost(s.url) === relayRef)
  const view = usePoll(() => loadRelay(src!), src ? 30_000 : 0, `relay:${src ? sourceKey(src) : ''}`)
  const v = view.data
  const operator = isRelayOperator(v)
  const manage = operator && relayCanManage(v?.info)
  const tabs: Tab[] = operator ? ['users', 'teams', 'nodes', 'settings'] : ['teams', 'nodes']
  const tab: Tab = tabs.includes(rawTab as Tab) ? (rawTab as Tab) : tabs[0]
  const base = `/relays/${encodeURIComponent(relayRef)}`
  const notFound = profiles.data !== undefined && !src
  const info = v?.info
  const name = info?.name || relayRef

  const tabList = useTabFocus(tab, v !== undefined)
  const onTabKey = (e: KeyboardEvent) => {
    const next = tabForKey(e, tabs, tab)
    if (next && next !== tab) navigate(`${base}/${next}`)
  }

  const props: RelayTabProps | null = v ? { view: v, manage, onChanged: view.reload } : null

  return (
    <div className="page relay-page">
      <nav aria-label="Breadcrumb" className="crumbs">
        <Link href="/relays">Relays</Link> <span aria-hidden="true">/</span> <span>{name}</span>
      </nav>
      <div className="page-head">
        <div className="relay-head">
          <h1 className="relay-title">
            <Ellipsis text={name} /> {v && <OnlineBadge online={!!info} />}
          </h1>
          {src && <RelayUrl url={src.url} />}
          {v && (
            <ul className="relay-meta" aria-label="Relay facts">
              {info && (
                <li>
                  <VersionChip version={info.version} update={v.update ?? (info.latest ? ({ latest: info.latest } as UpdateStatus) : undefined)} />
                </li>
              )}
              {v.accounts.some((a) => a.me) && <li>Your role: {operator ? 'Operator' : 'Member'}</li>}
              {info && <li title="Who may sign up">signup: {info.signup}</li>}
            </ul>
          )}
          {v && v.accounts.length > 0 && <AccountLines accounts={v.accounts} />}
        </div>
        {v && <RelayUpgradeButton view={v} onChanged={view.reload} />}
      </div>
      {notFound && (
        <div className="callout error" role="alert">
          This relay is not in your list. <Link href="/relays">Back to relays</Link>
        </div>
      )}
      <ErrorNote error={profiles.error ?? view.error ?? (v && !info ? v.infoError : undefined)} onRetry={view.reload} />
      {src && view.loading && <p className="muted">Loading the relay…</p>}
      {secretsLocked(info) && (!operator || tab !== 'settings') && (
        <div className="callout warn" role="status">
          <span>
            Secrets are locked on this relay. Dens that use secrets do not start.{' '}
            {operator ? <Link href={`${base}/settings${UNLOCK_HASH}`}>Unlock them in Settings</Link> : 'Ask the relay operator to unlock them.'}
          </span>
        </div>
      )}
      {operator && info && !manage && (
        <p className="muted small">Update the relay to Knoll {versionLabel(RELAY_FEATURE_SINCE.manage)} to manage users, teams and nodes.</p>
      )}

      {props && (
        <>
          <div ref={tabList} role="tablist" aria-label="Relay views" className="tabs" onKeyDown={onTabKey}>
            {tabs.map((t) => (
              <Link
                key={t}
                href={`${base}/${t}`}
                role="tab"
                id={`relay-tab-${t}`}
                aria-selected={tab === t}
                tabIndex={tab === t ? 0 : -1}
                className={tab === t ? 'tab active' : 'tab'}
                // The selected tab adds no history entry.
                onClick={tab === t ? (e) => e.preventDefault() : undefined}
              >
                {LABEL[t]}
              </Link>
            ))}
          </div>
          <div role="tabpanel" aria-labelledby={`relay-tab-${tab}`} className="stack">
            {tab === 'users' && <UsersTab {...props} />}
            {tab === 'teams' && <TeamsTab {...props} />}
            {tab === 'nodes' && <NodesTab {...props} />}
            {tab === 'settings' && <SettingsTab {...props} />}
          </div>
        </>
      )}
    </div>
  )
}

/** Upgrade relay in the page head: the operator's UpgradeButton of the relay host. */
function RelayUpgradeButton({ view, onChanged }: { view: RelayView; onChanged: () => void }) {
  const target = useRelayUpgrade(view, onChanged)
  if (!target) return null
  return (
    <div className="actions nowrap">
      <UpgradeButton target={target} label="Upgrade relay" />
    </div>
  )
}
