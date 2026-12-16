import type { ApiClient } from '../api/client'
import { RelayApi } from '../api/relay'
import type { AdminUsage, Me, NodeSummary, Pairing, Profile, RelayInfo, Team, UpdateStatus } from '../api/types'
import { isManager } from './allowed'
import { inferFeatures, RELAY_FEATURE_SINCE, relayHasFeature } from './features'
import { relayHost } from './format'
import { upgradeBlocked } from './upgrade'

/** One signed-in account on a relay. */
export interface RelayAccount {
  profile?: string
  /** The API of this account. */
  api: RelayApi
  me?: Me
  error?: unknown
}

/** What the Relays page and the relay page know about one relay. */
export interface RelayView {
  url: string
  /** The API of the operator's account when there is one, else of the first account. */
  api: RelayApi
  info?: RelayInfo
  infoError?: unknown
  accounts: RelayAccount[]
  /** Operator only: the totals of the relay. */
  usage?: AdminUsage
  /** The relay host's update state (operator only). Absent when the relay does not update itself. */
  update?: UpdateStatus
}

/** One relay URL with the APIs of its accounts. */
export interface RelaySource {
  url: string
  apis: { api: RelayApi; profile?: string }[]
}

/** Local hub: one source per relay URL of the profiles. Relay context: this relay. */
export function relaySources(profiles: Profile[] | undefined, relay: RelayApi | null, client: ApiClient): RelaySource[] {
  if (relay) return [{ url: relay.relayUrl, apis: [{ api: relay }] }]
  const byUrl = new Map<string, RelaySource>()
  for (const p of profiles ?? []) {
    let s = byUrl.get(p.relay_url)
    if (!s) {
      s = { url: p.relay_url, apis: [] }
      byUrl.set(p.relay_url, s)
    }
    s.apis.push({ api: new RelayApi(client, p.relay_url, p.name), profile: p.name })
  }
  return [...byUrl.values()]
}

/** A poll key that changes when the URL or the accounts of a source change. */
export function sourceKey(s: RelaySource): string {
  return `${s.url}=${s.apis.map((a) => a.profile ?? '').join(',')}`
}

/** Loads the accounts and the relay info. Only an operator account makes admin calls. */
export async function loadRelay(src: RelaySource): Promise<RelayView> {
  const accounts = await Promise.all(
    src.apis.map(async ({ api, profile }): Promise<RelayAccount> => {
      try {
        return { profile, api, me: await api.me() }
      } catch (error) {
        return { profile, api, error }
      }
    }),
  )
  const opIndex = accounts.findIndex((a) => a.me?.operator)
  const api = src.apis[Math.max(opIndex, 0)].api
  const view: RelayView = { url: src.url, api, accounts }
  try {
    view.info = await api.info()
  } catch (err) {
    view.infoError = err
  }
  if (opIndex >= 0) {
    const [usage, update] = await Promise.all([api.adminUsage().catch(() => undefined), api.adminUpdate().catch(() => undefined)])
    view.usage = usage
    view.update = update
  }
  return view
}

/** The path segment of a relay page: its host, URL-encoded. */
export function relayRef(url: string): string {
  return encodeURIComponent(relayHost(url))
}

export function relayHref(url: string, tab?: string): string {
  return `/relays/${relayRef(url)}${tab ? `/${tab}` : ''}`
}

/** The hash that moves the relay settings to the passphrase field of a locked secret store. */
export const UNLOCK_HASH = '#unlock'
/** The id of the passphrase field of the Unlock form. */
export const UNLOCK_FIELD_ID = 'secrets-unlock-passphrase'

/** The relay settings, at the passphrase field of a locked secret store. */
export function unlockHref(url: string): string {
  return relayHref(url, 'settings') + UNLOCK_HASH
}

/** Scrolls to the passphrase field of the Unlock form and focuses it, when the page shows it. */
export function focusUnlock() {
  const field = document.getElementById(UNLOCK_FIELD_ID)
  field?.scrollIntoView?.({ block: 'center', behavior: 'smooth' })
  field?.focus()
}

/** One of the accounts is the operator of the relay. */
export function isRelayOperator(view: RelayView | undefined): boolean {
  return !!view?.accounts.some((a) => a.me?.operator)
}

/** A team of a relay with the account that is a member, for team calls and links. */
export interface AccountTeam {
  team: Team
  account: RelayAccount
}

/** Distinct teams of the accounts, each with the first account that is a member. */
export function accountTeams(accounts: RelayAccount[]): AccountTeam[] {
  const seen = new Map<string, AccountTeam>()
  for (const account of accounts) for (const team of account.me?.teams ?? []) if (!seen.has(team.id)) seen.set(team.id, { team, account })
  return [...seen.values()]
}

/** The relay has the admin endpoints that change users, teams, nodes and settings. */
export function relayCanManage(info: RelayInfo | undefined): boolean {
  return !!info && inferFeatures(info.version, info.api_features, RELAY_FEATURE_SINCE).includes('manage')
}

/** The relay host installs by itself: its update method is not "none". "none": a node on the same machine may do it (relayHostNode). */
export function relayInstalls(st: UpdateStatus): boolean {
  return st.method !== 'none'
}

/** The one node on the relay host machine whose upgrade restarts the relay service; null when that is not certain or not allowed. */
export function relayHostNode(st: UpdateStatus, nodes: readonly NodeSummary[]): NodeSummary | null {
  if (!st.relay_host || !st.machine || !st.unit || relayInstalls(st)) return null
  const unit = st.unit
  const matches = nodes.filter((n) => n.update?.machine === st.machine && !!n.update?.restarts?.includes(unit))
  // One node can show up more than once: through each profile and team that sees it.
  if (new Set(matches.map((n) => n.id)).size !== 1) return null
  return matches.find((n) => !upgradeBlocked(n)) ?? null
}

/** The team page of a team for the account that is a member. */
export function teamHref(account: RelayAccount, team: string): string {
  const t = encodeURIComponent(team)
  return account.profile === undefined ? `/teams/${t}` : `/profiles/${encodeURIComponent(account.profile)}/teams/${t}`
}

/** What every tab of the relay page gets. */
export interface RelayTabProps {
  view: RelayView
  /** The viewer is the operator and the relay has the manage feature. */
  manage: boolean
  /** Reloads the relay (info, accounts, totals). */
  onChanged: () => void
}

/** "a", "a and b", "a, b and c". */
export function joinNames(names: string[]): string {
  return names.length < 2 ? (names[0] ?? '') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}

/** A team that the viewer may add a node to, with the API that makes its pairing code. */
export interface NodeTeam {
  id: string
  name: string
  /** Makes a pairing code: the team route for a manager, the admin route for the operator. */
  pair: () => Promise<Pairing>
  /** The nodes of the team. */
  nodes: () => Promise<NodeSummary[]>
}

/** The teams where the viewer may add nodes: owner or manager; the operator: every team (relay feature install). */
export function nodeTeams(view: RelayView, adminTeams: { id: string; name: string }[] | undefined): NodeTeam[] {
  const out = new Map<string, NodeTeam>()
  for (const { team, account } of accountTeams(view.accounts)) {
    if (!isManager(team.role)) continue
    out.set(team.id, { id: team.id, name: team.name, pair: () => account.api.createPairing(team.id), nodes: () => account.api.nodes(team.id) })
  }
  if (isRelayOperator(view) && relayHasFeature(view.info, 'install')) {
    const api = view.api
    for (const t of adminTeams ?? []) {
      if (out.has(t.id)) continue
      out.set(t.id, { id: t.id, name: t.name, pair: () => api.adminCreatePairing(t.id), nodes: async () => (await api.adminNodes()).filter((n) => n.team_id === t.id) })
    }
  }
  return [...out.values()].sort((a, b) => a.name.localeCompare(b.name))
}
