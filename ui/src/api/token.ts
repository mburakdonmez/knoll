// Local token: from `#token=` into sessionStorage. Relay session token: localStorage.

export const LOCAL_TOKEN_KEY = 'knoll.token'
export const SESSION_TOKEN_KEY = 'knoll.session'

interface LocationLike {
  hash: string
  pathname: string
  search: string
}

interface HistoryLike {
  readonly state: unknown
  replaceState(data: unknown, unused: string, url?: string | URL | null): void
}

export interface BootstrapEnv {
  location: LocationLike
  history: HistoryLike
  session: Storage
}

/**
 * Moves `token` from the URL fragment into sessionStorage and removes it from
 * the fragment. Other fragment parameters stay. Returns the token from the
 * fragment, or null when the fragment has none.
 */
export function bootstrapToken(env: BootstrapEnv = defaultEnv()): string | null {
  const raw = env.location.hash.replace(/^#/, '')
  if (!raw) return null
  const params = new URLSearchParams(raw)
  if (!params.has('token')) return null
  const token = (params.get('token') ?? '').trim()
  // Not params.toString(): a section like #updates must keep its form.
  const rest = raw
    .split('&')
    .filter((p) => !p.startsWith('token='))
    .join('&')
  const url = env.location.pathname + env.location.search + (rest ? `#${rest}` : '')
  env.history.replaceState(env.history.state, '', url)
  if (!token) return null
  env.session.setItem(LOCAL_TOKEN_KEY, token)
  return token
}

/** The token for API calls: the local token first, then the relay session. */
export function currentToken(session: Storage = sessionStorage, local: Storage = localStorage): string | null {
  return session.getItem(LOCAL_TOKEN_KEY) || local.getItem(SESSION_TOKEN_KEY) || null
}

export function hasLocalToken(session: Storage = sessionStorage): boolean {
  return !!session.getItem(LOCAL_TOKEN_KEY)
}

export function saveSessionToken(token: string, local: Storage = localStorage): void {
  local.setItem(SESSION_TOKEN_KEY, token)
}

export function clearSessionToken(local: Storage = localStorage): void {
  local.removeItem(SESSION_TOKEN_KEY)
}

function defaultEnv(): BootstrapEnv {
  return { location: window.location, history: window.history, session: window.sessionStorage }
}

/** Relay context: the current team (id), sent as X-Knoll-Team. */
export const TEAM_KEY = 'knoll.team'

export function currentTeam(local: Storage = localStorage): string | null {
  return local.getItem(TEAM_KEY) || null
}

export function saveTeam(team: string | null, local: Storage = localStorage): void {
  if (team) local.setItem(TEAM_KEY, team)
  else local.removeItem(TEAM_KEY)
}
