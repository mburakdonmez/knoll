import { useEffect, useMemo, useState, useSyncExternalStore, type ReactNode } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import { isApiError } from '../api/client'
import type { UpdateStatus } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { useSecretsNav } from '../hooks/useSecretSources'
import { useJobsPanelOpen } from '../lib/jobs'
import { applyTheme, storedTheme, type ThemeChoice } from '../lib/theme'
import { showUpdateBadge, updateWaits, UpdatesContext, useUpdates, versionLabel, type UpdatesState } from '../lib/updates'
import { ArrowUpIcon, AutoThemeIcon, MenuIcon, MoonIcon, SunIcon } from './Icons'
import { JobsButton, JobsPanel } from './jobs/JobsPanel'
import { UpgradeDialogHost } from './fleet/UpgradeDialog'
import { Logo } from './Logo'
import { Menu } from './Menu'
import { ProfileSwitcher } from './ProfileSwitcher'
import { TeamSwitcher } from './TeamSwitcher'
import { Ellipsis } from './Ellipsis'
import { SecretsLockedBanner } from './SecretsLockedBanner'
import { UpdateRunToast } from './UpdateRunToast'

const NEXT_THEME: Record<ThemeChoice, ThemeChoice> = { system: 'light', light: 'dark', dark: 'system' }
const THEME_LABEL: Record<ThemeChoice, string> = { system: 'System theme', light: 'Light theme', dark: 'Dark theme' }
/** At this width and below, the main links go into a menu: the top bar then fits on one line. */
const NAV_MENU_QUERY = '(max-width: 900px)'

/** Whether NAV_MENU_QUERY matches now; follows window resizes. False without matchMedia (tests). */
function useNavMenu(): boolean {
  return useSyncExternalStore(
    (onChange) => {
      const m = window.matchMedia?.(NAV_MENU_QUERY)
      m?.addEventListener('change', onChange)
      return () => m?.removeEventListener('change', onChange)
    },
    () => window.matchMedia?.(NAV_MENU_QUERY).matches ?? false,
    () => false,
  )
}

export function Layout({ children }: { children: ReactNode }) {
  const { me } = useApp()
  const shell = <Shell>{children}</Shell>
  return me.context === 'local' ? <UpdatesProvider>{shell}</UpdatesProvider> : shell
}

/** Polls the self-update status: every 60 s, every 5 s while an update waits for a job, every second while a view asks for it. */
function UpdatesProvider({ children }: { children: ReactNode }) {
  const { client } = useApp()
  const [fast, setFast] = useState(false)
  const [missing, setMissing] = useState(false)
  const [waits, setWaits] = useState(false)
  const poll = usePoll(
    async (signal) => {
      try {
        const s = await client.updates(signal)
        setWaits(updateWaits(s))
        return s
      } catch (err) {
        // A server without self-update: stop asking.
        if (isApiError(err, 'not_found')) setMissing(true)
        throw err
      }
    },
    missing ? 0 : fast ? 1000 : waits ? 5000 : 60_000,
    'updates',
  )
  const { data, error, reload, mutate } = poll
  const value = useMemo<UpdatesState>(
    () => ({ status: data, error, reload, set: (s: UpdateStatus) => mutate(() => s), setFast }),
    [data, error, reload, mutate],
  )
  return (
    <UpdatesContext.Provider value={value}>
      {children}
      <UpdateRunToast />
    </UpdatesContext.Provider>
  )
}

function UpdateBadge() {
  const status = useUpdates()?.status
  if (!status || !showUpdateBadge(status)) return null
  const version = status.latest ? versionLabel(status.latest) : ''
  return (
    <Link
      href="/settings#updates"
      className="update-pill"
      title={`Update available${version ? `: ${version}` : ''}`}
      aria-label={`Update available${version ? `: ${version}` : ''}. Open update settings`}
      onClick={() => document.getElementById('updates')?.scrollIntoView?.({ block: 'start', behavior: 'smooth' })}
    >
      <ArrowUpIcon size={13} />
      <span>{version || 'Update'}</span>
    </Link>
  )
}

function Shell({ children }: { children: ReactNode }) {
  const { me, signOut } = useApp()
  const [location, navigate] = useLocation()
  const search = useSearch()
  const [theme, setTheme] = useState<ThemeChoice>(storedTheme)
  const [jobsOpen, setJobsOpen] = useJobsPanelOpen()
  // ?jobs=1 on any page opens the jobs panel, then leaves the address. The
  // path comes from the address bar: a redirect in the same render (/ to
  // /dens) can change it after `location` was read.
  useEffect(() => {
    const q = new URLSearchParams(search)
    if (q.get('jobs') !== '1') return
    setJobsOpen(true)
    q.delete('jobs')
    const path = window.location.pathname
    navigate(q.size ? `${path}?${q}` : path, { replace: true })
  }, [search, navigate, setJobsOpen])

  const navClass = (active: boolean) => (active ? 'nav-link active' : 'nav-link')
  const navMenu = useNavMenu()
  /** Whether the page is `path` or a path below it. /relaysx is not below /relays. */
  const on = (path: string) => location === path || location.startsWith(`${path}/`)
  const local = me.context === 'local'
  const secrets = useSecretsNav()
  const shared = [
    { href: '/dens', label: 'Dens', active: location === '/' || on('/dens') },
    { href: '/nodes', label: 'Nodes', active: on('/nodes') },
    ...(secrets ? [{ href: '/secrets', label: 'Secrets', active: on('/secrets') }] : []),
    { href: '/relays', label: 'Relays', active: on('/relays') },
  ]
  const items: { href: string; label: string; active: boolean }[] = local
    ? [
        ...shared,
        { href: '/profiles', label: 'Profiles', active: on('/profiles') },
        { href: '/settings', label: 'Settings', active: on('/settings') },
      ]
    : [
        ...shared,
        ...(me.team
          ? [{ href: `/teams/${encodeURIComponent(me.team.id)}/members`, label: 'Team', active: on('/teams') }]
          : []),
        { href: '/account', label: 'Account', active: on('/account') },
      ]

  return (
    <div className="app">
      <a href="#main" className="skip-link">
        Skip to content
      </a>
      <header className="topbar">
        <Link href="/" className="brand" aria-label="Knoll home">
          <Logo />
          <span>Knoll</span>
        </Link>
        {navMenu ? (
          <nav aria-label="Main" className="nav-menu">
            <Menu
              className="nav-menu-button"
              ariaLabel={`Menu. Current page: ${items.find((it) => it.active)?.label ?? 'none'}`}
              label={
                <span className="menu-label">
                  <MenuIcon />
                  {items.find((it) => it.active)?.label ?? 'Menu'}
                </span>
              }
            >
              {(close) => (
                <ul className="menu-list">
                  {items.map((it) => (
                    <li key={it.href}>
                      <Link
                        href={it.href}
                        className={it.active ? 'menu-item active' : 'menu-item'}
                        aria-current={it.active ? 'page' : undefined}
                        onClick={close}
                      >
                        {it.label}
                      </Link>
                    </li>
                  ))}
                </ul>
              )}
            </Menu>
          </nav>
        ) : (
          <nav aria-label="Main" className="nav">
            {items.map((it) => (
              <Link key={it.href} href={it.href} className={navClass(it.active)} aria-current={it.active ? 'page' : undefined}>
                {it.label}
              </Link>
            ))}
          </nav>
        )}
        <div className="topbar-end">
          <JobsButton open={jobsOpen} onToggle={() => setJobsOpen(!jobsOpen)} />
          {local && <UpdateBadge />}
          {local ? <ProfileSwitcher /> : <TeamSwitcher />}
          {me.user && (
            <Link href="/account" className="muted small account" title="Your account">
              <Ellipsis text={me.user.name || me.user.email} />
            </Link>
          )}
          <button
            type="button"
            className="btn ghost icon"
            aria-label={`${THEME_LABEL[theme]}. Change theme`}
            title={THEME_LABEL[theme]}
            onClick={() => {
              const next = NEXT_THEME[theme]
              applyTheme(next)
              setTheme(next)
            }}
          >
            {theme === 'light' ? <SunIcon /> : theme === 'dark' ? <MoonIcon /> : <AutoThemeIcon />}
          </button>
          {me.context === 'relay' && (
            <button type="button" className="btn small" onClick={() => void signOut()}>
              Sign out
            </button>
          )}
        </div>
      </header>
      <div className={jobsOpen ? 'app-body with-jobs' : 'app-body'}>
        <main id="main" className="main">
          <SecretsLockedBanner />
          {children}
        </main>
        {jobsOpen && <JobsPanel onClose={() => setJobsOpen(false)} />}
        <UpgradeDialogHost />
      </div>
      <footer className="footer muted small">
        Knoll {me.version} · {local ? 'local' : 'relay'}
      </footer>
    </div>
  )
}
