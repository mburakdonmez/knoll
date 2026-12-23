import { useEffect, type KeyboardEvent } from 'react'
import { Link, useLocation } from 'wouter'
import type { RelayApi } from '../../api/relay'
import type { Team, User } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { useTabFocus } from '../../hooks/useTabFocus'
import { isManager } from '../../lib/allowed'
import { relayHasFeature } from '../../lib/features'
import { plansOn } from '../../lib/seats'
import { tabForKey } from '../../lib/tabKeys'
import { BillingPanel } from './BillingPanel'
import { GroupsPanel } from './GroupsPanel'
import { InvitesPanel } from './InvitesPanel'
import { MembersPanel } from './MembersPanel'
import { RulesPanel } from './RulesPanel'
import { SecretsPanel } from './Secrets'
import { SettingsPanel } from './SettingsPanel'

type Tab = 'members' | 'invites' | 'groups' | 'rules' | 'secrets' | 'settings' | 'plan' | 'billing'

const LABELS: Record<Tab, string> = {
  members: 'Members',
  invites: 'Invites',
  groups: 'Groups',
  rules: 'Rules',
  secrets: 'Secrets',
  settings: 'Settings',
  plan: 'Plan',
  billing: 'Plan',
}

/** What every panel of the team page gets. */
export interface PanelProps {
  relay: RelayApi
  team: Team
  /** The signed-in user on this relay. */
  user: User
  reloadTeam: () => void
  /** Called after the user leaves or deletes the team. */
  onGone: () => void
  /** The relay has team secrets (0.2.4 and later). */
  secrets: boolean
  /** The user is the operator of this relay. */
  operator: boolean
}

interface Props {
  relay: RelayApi
  teamId: string
  tab?: string
  /** Path of this team page without the tab, for example "/teams/t1". */
  base: string
}

export function TeamPage({ relay, teamId, tab: rawTab, base }: Props) {
  const { me, switchTeam, reloadMe } = useApp()
  const [, navigate] = useLocation()
  const team = usePoll(() => relay.team(teamId), 0, `team:${relay.prefix}:${teamId}`)
  const who = usePoll(() => relay.me(), 0, `relay-me:${relay.prefix}`)
  const info = usePoll(() => relay.info(), 0, `relay-info:${relay.prefix}`)
  const secrets = relayHasFeature(info.data, 'secrets')
  const t = team.data
  const user = who.data?.user
  const manager = isManager(t?.role)
  // With plans off the team has no plan tab. "billing" is the path Stripe returns to; it shows the plan tab.
  const plans = plansOn(t)
  const shown: Tab[] = [
    ...(manager ? (['members', 'invites', 'groups', 'rules'] as Tab[]) : (['members', 'rules'] as Tab[])),
    ...(secrets ? (['secrets'] as Tab[]) : []),
    'settings',
  ]
  const tabs: Tab[] = plans ? [...shown, 'plan'] : shown
  const asked = (rawTab ?? 'members') as Tab
  const tab: Tab = asked === 'billing' && plans ? 'billing' : tabs.includes(asked) ? asked : 'members'
  const selected = tab === 'billing' ? 'plan' : tab

  // Relay context: the team in the URL becomes the current team (header, nodes).
  const relayCtx = me.context === 'relay'
  const known = me.teams?.some((x) => x.id === teamId)
  useEffect(() => {
    if (relayCtx && known && me.team?.id !== teamId) void switchTeam(teamId).catch(() => {})
  }, [relayCtx, known, me.team?.id, teamId, switchTeam])

  const onGone = () => {
    if (relayCtx) {
      void reloadMe().catch(() => {})
      navigate('/')
    } else navigate(`/profiles/${encodeURIComponent(relay.profile ?? '')}`)
  }

  const onKey = (e: KeyboardEvent) => {
    const next = tabForKey(e, tabs, selected)
    if (next && next !== selected) navigate(`${base}/${next}`)
  }

  const panel: PanelProps | null =
    t && user ? { relay, team: t, user, reloadTeam: team.reload, onGone, secrets, operator: !!who.data?.operator } : null
  const tabList = useTabFocus(selected, panel ? tabs.length : 0)

  return (
    <div className="page team-page">
      {relay.profile !== undefined && (
        <nav aria-label="Breadcrumb" className="crumbs">
          <Link href="/profiles">Profiles</Link> <span aria-hidden="true">/</span>{' '}
          <Link href={`/profiles/${encodeURIComponent(relay.profile)}`}>{relay.profile}</Link>{' '}
          <span aria-hidden="true">/</span> <span>{t?.name ?? teamId}</span>
        </nav>
      )}
      <div className="page-head">
        <div>
          <h1>
            {t?.name ?? 'Team'} {t && <span className="badge role-badge">{t.role}</span>}
          </h1>
          <p className="muted">
            {t ? `Members${plans ? ', permissions and plan' : ' and permissions'} of ${t.name}.` : ' '}
            {relay.profile !== undefined && ` On ${relay.profile}.`}
          </p>
        </div>
      </div>
      <ErrorNote error={team.error ?? who.error} onRetry={team.reload} />
      {team.loading && <p className="muted">Loading team…</p>}

      {panel && (
        <>
          <div ref={tabList} role="tablist" aria-label="Team" className="tabs" onKeyDown={onKey}>
            {tabs.map((x) => (
              <Link
                key={x}
                href={`${base}/${x}`}
                role="tab"
                aria-selected={selected === x}
                tabIndex={selected === x ? 0 : -1}
                className={selected === x ? 'tab active' : 'tab'}
                // The selected tab adds no history entry.
                onClick={selected === x ? (e) => e.preventDefault() : undefined}
              >
                {LABELS[x]}
              </Link>
            ))}
          </div>
          <section role="tabpanel" aria-label={LABELS[selected]} className="panel">
            {selected === 'members' && <MembersPanel {...panel} />}
            {selected === 'invites' && <InvitesPanel {...panel} />}
            {selected === 'groups' && <GroupsPanel {...panel} />}
            {selected === 'rules' && <RulesPanel {...panel} />}
            {selected === 'secrets' && <SecretsPanel {...panel} />}
            {selected === 'settings' && <SettingsPanel {...panel} />}
            {selected === 'plan' && <BillingPanel {...panel} />}
          </section>
        </>
      )}
    </div>
  )
}
