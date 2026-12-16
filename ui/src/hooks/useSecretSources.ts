import { useMemo } from 'react'
import { isApiError } from '../api/client'
import { RelayApi } from '../api/relay'
import type { Profile, RelayInfo, Secret, Team } from '../api/types'
import { useApp } from '../app-context'
import { relayHasFeature } from '../lib/features'
import { RELAY_SEGMENT, secretsLocked } from '../lib/secrets'
import { usePoll } from './usePoll'

/** One relay account of the Secrets page: a signed-in profile (local hub) or this relay. */
export interface SecretSource {
  /** The <relay> segment of a secret page: the profile name, or "relay". */
  key: string
  api: RelayApi
  relayUrl: string
}

export interface TeamSecrets {
  team: Team
  secrets: Secret[]
  error?: unknown
}

/** What the Secrets page knows about one source. */
export interface SecretSourceView extends SecretSource {
  info?: RelayInfo
  error?: unknown
  /** The account is the operator of the relay. */
  operator: boolean
  teams: TeamSecrets[]
}

/** The relay accounts to read secrets from. */
export function useSecretSources(): { sources: SecretSource[]; loading: boolean; error?: unknown } {
  const { client, relay } = useApp()
  const local = relay === null
  const profiles = usePoll((signal) => (local ? client.profiles(signal) : Promise.resolve([])), local ? 30_000 : 0, `secret-profiles:${local}`)
  const data = profiles.data
  const sources = useMemo<SecretSource[]>(
    () =>
      relay
        ? [{ key: RELAY_SEGMENT, api: relay, relayUrl: relay.relayUrl }]
        : (data ?? []).filter((p) => p.valid).map((p) => ({ key: p.name, api: new RelayApi(client, p.relay_url, p.name), relayUrl: p.relay_url })),
    [client, relay, data],
  )
  return { sources, loading: local && profiles.loading, error: profiles.error }
}

/** The API of one <relay> segment: the profile on a local hub, this relay in the relay web UI. */
export function useSegmentRelay(segment: string): RelayApi {
  const { client, relay } = useApp()
  return useMemo(() => relay ?? new RelayApi(client, '', segment), [client, relay, segment])
}

/** Relay info, account and the secrets of every team of each source. A failed team list stays on its team. */
export function loadSecrets(sources: SecretSource[]): Promise<SecretSourceView[]> {
  return Promise.all(
    sources.map(async (s) => {
      const view: SecretSourceView = { ...s, operator: false, teams: [] }
      try {
        const [info, me] = await Promise.all([s.api.info(), s.api.me()])
        view.info = info
        view.operator = !!me.operator
        if (!relayHasFeature(info, 'secrets') || info.secrets?.enabled === false) return view
        view.teams = await Promise.all(
          (me.teams ?? []).map(async (team): Promise<TeamSecrets> => {
            try {
              return { team, secrets: await s.api.secrets(team.id) }
            } catch (error) {
              return { team, secrets: [], error }
            }
          }),
        )
      } catch (error) {
        view.error = error
      }
      return view
    }),
  )
}

/** Why the secrets of a source cannot be used, or null: locked, or off (also a 503 list). A locked store also has enabled false. */
export function storeProblem(v: SecretSourceView): 'off' | 'locked' | null {
  if (!relayHasFeature(v.info, 'secrets')) return null
  if (secretsLocked(v.info)) return 'locked'
  if (v.info?.secrets?.enabled === false) return 'off'
  if (v.teams.length > 0 && v.teams.every((t) => isApiError(t.error, 'unavailable'))) return 'off'
  return null
}

/** The main navigation shows Secrets: a relay of a profile (local hub) or this relay has the secrets feature. */
export function useSecretsNav(): boolean {
  const { client, me, relayInfo } = useApp()
  const local = me.context === 'local'
  const found = usePoll(
    async (signal) => {
      if (!local) return false
      const byUrl = new Map<string, Profile>()
      for (const p of await client.profiles(signal)) if (p.valid && !byUrl.has(p.relay_url)) byUrl.set(p.relay_url, p)
      const infos = await Promise.all([...byUrl.values()].map((p) => new RelayApi(client, p.relay_url, p.name).info().catch(() => null)))
      return infos.some((i) => relayHasFeature(i, 'secrets'))
    },
    local ? 60_000 : 0,
    `secrets-nav:${local}`,
  )
  return local ? !!found.data : relayHasFeature(relayInfo, 'secrets')
}
