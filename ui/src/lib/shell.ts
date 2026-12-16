// The desktop app opens the UI with `?shell=desktop&os=<goos>`. Keep it for the session.

export const SHELL_KEY = 'knoll.shell'

export interface ShellInfo {
  shell: 'desktop'
  os: string
}

interface UrlEnv {
  location: { hash: string; pathname: string; search: string }
  history: { readonly state: unknown; replaceState(data: unknown, unused: string, url?: string | URL | null): void }
  session: Storage
}

/** Moves `shell` and `os` from the query string into sessionStorage. */
export function bootstrapShell(env: UrlEnv = defaultEnv()): ShellInfo | null {
  const params = new URLSearchParams(env.location.search)
  if (!params.has('shell')) return readShell(env.session)
  const shell = params.get('shell')
  const os = (params.get('os') ?? '').toLowerCase()
  params.delete('shell')
  params.delete('os')
  const rest = params.toString()
  env.history.replaceState(env.history.state, '', env.location.pathname + (rest ? `?${rest}` : '') + env.location.hash)
  if (shell !== 'desktop') {
    env.session.removeItem(SHELL_KEY)
    return null
  }
  const info: ShellInfo = { shell: 'desktop', os }
  env.session.setItem(SHELL_KEY, JSON.stringify(info))
  return info
}

export function readShell(session: Storage = sessionStorage): ShellInfo | null {
  try {
    const v = JSON.parse(session.getItem(SHELL_KEY) ?? 'null') as ShellInfo | null
    return v?.shell === 'desktop' && typeof v.os === 'string' ? v : null
  } catch {
    return null
  }
}

/** The notch view exists only in the desktop app on macOS. */
export function isMacDesktopApp(session: Storage = sessionStorage): boolean {
  return readShell(session)?.os === 'darwin'
}

function defaultEnv(): UrlEnv {
  return { location: window.location, history: window.history, session: window.sessionStorage }
}

export function isDesktopApp(session: Storage = sessionStorage): boolean {
  return readShell(session) !== null
}
