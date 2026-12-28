import { lazy, Suspense, useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { Redirect, Route, Switch, useLocation, useSearch } from 'wouter'
import { ApiClient, isApiError } from './api/client'
import { RelayApi } from './api/relay'
import { clearSessionToken, currentTeam, currentToken, hasLocalToken, saveTeam } from './api/token'
import type { Me, RelayInfo } from './api/types'
import { AppContext, useApp, type AppState } from './app-context'
import { Layout } from './components/Layout'
import { Logo } from './components/Logo'
import { DensPage } from './pages/DensPage'
import { NodesPage } from './pages/NodesPage'
import { NodePage } from './pages/NodePage'
import { SettingsPage } from './pages/SettingsPage'
import { SignInPage } from './pages/auth/SignInPage'
import { InvitePage } from './pages/auth/InvitePage'
import { DevicePage } from './pages/auth/DevicePage'
import { RouteLoginPage } from './pages/auth/RouteLoginPage'
import { EmailLinkPage, VerifyEmailPage, UnverifiedPage } from './pages/auth/EmailPages'
import { NotFoundPage } from './pages/NotFoundPage'
import { AccountPage } from './pages/AccountPage'
import { TeamPage } from './pages/team/TeamPage'
import { ProfilesPage, ProfilePage } from './pages/ProfilesPage'
import { RelaysPage } from './pages/RelaysPage'
import { SecretPage, SecretsPage } from './pages/SecretsPage'
import { RelayPage } from './pages/RelayPage'
import { microphoneSign } from './pages/den/microphoneContext'
import { OnboardingGate } from './components/OnboardingGate'
import { JobsProvider } from './components/jobs/JobsProvider'
import { explainError } from './lib/errors'

const DenPage = lazy(() => import('./pages/DenPage'))
const ScreenPage = lazy(() => import('./pages/ScreenPage'))

type Boot =
  | { kind: 'loading' }
  | { kind: 'ready'; me: Me; info: RelayInfo | null }
  | { kind: 'relay-auth'; info: RelayInfo }
  | { kind: 'unverified'; info: RelayInfo | null }
  | { kind: 'no-access'; hadToken: boolean }
  | { kind: 'offline'; error: unknown }

async function bootstrap(client: ApiClient, relay: RelayApi): Promise<Boot> {
  for (let attempt = 0; attempt < 2; attempt++) {
    try {
      const me = await client.me({ quiet401: true })
      const info = me.context === 'relay' ? await relay.info().catch(() => null) : null
      return { kind: 'ready', me, info }
    } catch (err) {
      if (isApiError(err, 'email_unverified')) return { kind: 'unverified', info: await relay.info().catch(() => null) }
      // The stored team is gone or the user left it: fall back to the first team.
      if ((isApiError(err, 'forbidden') || isApiError(err, 'not_found')) && currentTeam() && attempt === 0) {
        saveTeam(null)
        continue
      }
      if (!isApiError(err, 'unauthorized')) return { kind: 'offline', error: err }
      break
    }
  }
  if (!hasLocalToken()) clearSessionToken()
  try {
    return { kind: 'relay-auth', info: await relay.info() }
  } catch {
    return { kind: 'no-access', hadToken: hasLocalToken() }
  }
}

/** Route params arrive URL-encoded (profile names contain "@", node refs ":"). */
function dec(v: string): string
function dec(v: string | undefined): string | undefined
function dec(v: string | undefined) {
  if (v === undefined) return v
  try {
    return decodeURIComponent(v)
  } catch {
    return v
  }
}

/** Relay pages that work without a session. */
const PUBLIC_PATHS = ['/invite', '/login/email', '/verify-email']
/** The pop-out window of a den screen: no app chrome. */
const SCREEN_PATH = /^\/dens\/([^/]+)\/([^/]+)\/screen$/

export function App({ baseUrl = '' }: { baseUrl?: string }) {
  const [boot, setBoot] = useState<Boot>({ kind: 'loading' })
  const [bootRun, setBootRun] = useState(0)
  /** The session ended while the page showed the sign of the microphone. */
  const [microphoneOff, setMicrophoneOff] = useState(false)
  const [location] = useLocation()
  const rerunBoot = useCallback(() => setBootRun((n) => n + 1), [])
  const [client] = useState(
    () =>
      new ApiClient({
        baseUrl,
        getToken: () => currentToken(),
        getTeam: () => (hasLocalToken() ? null : currentTeam()),
        onUnauthorized: () => {
          if (microphoneSign.shown) setMicrophoneOff(true)
          rerunBoot()
        },
      }),
  )
  const [relay] = useState(() => new RelayApi(client, baseUrl || window.location.origin))

  useEffect(() => {
    let cancelled = false
    void bootstrap(client, relay).then((next) => {
      if (cancelled) return
      if (next.kind === 'ready') setMicrophoneOff(false)
      setBoot(next)
    })
    return () => {
      cancelled = true
    }
  }, [client, relay, bootRun])

  const reloadMe = useCallback(async () => {
    const me = await client.me()
    setBoot((b) => ({ kind: 'ready', me, info: b.kind === 'ready' ? b.info : null }))
  }, [client])

  const signOut = useCallback(async () => {
    try {
      await relay.logout()
    } catch {
      // The session may be gone already; drop it locally anyway.
    }
    clearSessionToken()
    saveTeam(null)
    rerunBoot()
  }, [relay, rerunBoot])

  const switchTeam = useCallback(
    async (teamId: string) => {
      saveTeam(teamId)
      await reloadMe()
    },
    [reloadMe],
  )

  const state: AppState | null = useMemo(
    () =>
      boot.kind === 'ready'
        ? {
            client,
            me: boot.me,
            reloadMe,
            signOut,
            relay: boot.me.context === 'relay' ? relay : null,
            relayInfo: boot.info,
            switchTeam,
          }
        : null,
    [boot, client, relay, reloadMe, signOut, switchTeam],
  )

  const publicPage = PUBLIC_PATHS.some((p) => location === p || location.startsWith(`${p}/`))
  const relayInfo = boot.kind === 'relay-auth' ? boot.info : boot.kind === 'ready' || boot.kind === 'unverified' ? boot.info : null
  if (publicPage && relayInfo && (boot.kind !== 'ready' || boot.me.context === 'relay')) {
    const me = boot.kind === 'ready' ? boot.me : null
    return (
      <Switch>
        <Route path="/invite/:token?">
          {(p) => <InvitePage relay={relay} info={relayInfo} me={me} pathToken={dec(p.token)} onSignedIn={rerunBoot} />}
        </Route>
        <Route path="/login/email">
          <EmailLinkPage relay={relay} onSignedIn={rerunBoot} />
        </Route>
        <Route path="/verify-email">
          <VerifyEmailPage relay={relay} onDone={rerunBoot} />
        </Route>
      </Switch>
    )
  }

  const withReason = (page: ReactNode) => (
    <>
      {page}
      {microphoneOff && (
        <div className="mic-sign" role="alert">
          <div className="mic-text">
            <strong>Microphone off.</strong> Your session ended.
          </div>
          <button type="button" className="btn small" onClick={() => setMicrophoneOff(false)}>
            Close
          </button>
        </div>
      )}
    </>
  )
  switch (boot.kind) {
    case 'loading':
      return (
        <div className="center-page" aria-busy="true">
          <Logo size={48} />
          <p className="muted">Opening Knoll…</p>
        </div>
      )
    case 'relay-auth':
      return withReason(<SignInPage relay={relay} info={boot.info} onSignedIn={rerunBoot} />)
    case 'unverified':
      return withReason(<UnverifiedPage relay={relay} onSignOut={() => void signOut()} onRetry={rerunBoot} />)
    case 'no-access':
      return withReason(<NoAccessPage hadToken={boot.hadToken} />)
    case 'offline':
      return withReason(<OfflinePage error={boot.error} onRetry={rerunBoot} />)
    case 'ready': {
      const screen = SCREEN_PATH.exec(location)
      if (screen) {
        return (
          <AppContext.Provider value={state}>
            <Suspense fallback={null}>
              <ScreenPage nodeRef={dec(screen[1])} denId={dec(screen[2])} />
            </Suspense>
          </AppContext.Provider>
        )
      }
      return (
        <AppContext.Provider value={state}>
          <JobsProvider>
            <OnboardingGate>
              <Layout>{boot.me.context === 'relay' ? <RelayRoutes /> : <LocalRoutes />}</Layout>
            </OnboardingGate>
          </JobsProvider>
        </AppContext.Provider>
      )
    }
  }
}

/** / opens the Dens page and keeps the query (?jobs=1). */
function HomeRedirect() {
  const search = useSearch()
  return <Redirect to={search ? `/dens?${search}` : '/dens'} replace />
}

/** Den and node pages: the same in both contexts. `ref` routes through the hub. */
function sharedRoutes() {
  return [
    <Route key="home" path="/" component={HomeRedirect} />,
    <Route key="dens" path="/dens" component={DensPage} />,
    <Route key="den" path="/dens/:node/:id/:tab?">
      {(p) => (
        <Suspense fallback={<p className="muted">Loading…</p>}>
          {/* The key has no tab: another den is a new page, another tab is not. Decoded: a typed ":" and "%3A" are one den. */}
          <DenPage key={`${dec(p.node)}/${dec(p.id)}`} nodeRef={dec(p.node)} denId={dec(p.id)} tab={dec(p.tab)} />
        </Suspense>
      )}
    </Route>,
    <Route key="old-den" path="/nodes/:node/dens/:id">
      {(p) => <Redirect to={`/dens/${encodeURIComponent(dec(p.node))}/${encodeURIComponent(dec(p.id))}`} replace />}
    </Route>,
    <Route key="nodes" path="/nodes" component={NodesPage} />,
    <Route key="node" path="/nodes/:node/:tab?">
      {(p) => <NodePage key={dec(p.node)} nodeRef={dec(p.node)} tab={dec(p.tab)} />}
    </Route>,
    <Route key="secrets" path="/secrets" component={SecretsPage} />,
    <Route key="secret" path="/secrets/:relay/:team/:name">
      {(p) => <SecretPage key={p.relay + p.team + p.name} relaySeg={dec(p.relay)} teamId={dec(p.team)} name={dec(p.name)} />}
    </Route>,
  ]
}

function RelayRoutes() {
  const { relay } = useApp()
  return (
    <Switch>
      {sharedRoutes()}
      <Route path="/relays" component={RelaysPage} />
      <Route path="/relays/:ref/:tab?">{(p) => <RelayPage key={dec(p.ref)} relayRef={dec(p.ref)} tab={dec(p.tab)} />}</Route>
      <Route path="/teams/:team/:tab?">
        {(p) => <TeamPage relay={relay!} teamId={dec(p.team)} tab={dec(p.tab)} base={`/teams/${encodeURIComponent(dec(p.team))}`} />}
      </Route>
      <Route path="/account">
        <AccountPage relay={relay!} />
      </Route>
      <Route path="/device">
        <DevicePage relay={relay!} />
      </Route>
      <Route path="/route-login">
        <RouteLoginPage relay={relay!} />
      </Route>
      <Route component={NotFoundPage} />
    </Switch>
  )
}

function LocalRoutes() {
  return (
    <Switch>
      {sharedRoutes()}
      <Route path="/relays" component={RelaysPage} />
      <Route path="/settings" component={SettingsPage} />
      <Route path="/relays/:ref/:tab?">{(p) => <RelayPage key={dec(p.ref)} relayRef={dec(p.ref)} tab={dec(p.tab)} />}</Route>
      <Route path="/links">
        <Redirect to="/settings#shared-with" replace />
      </Route>
      <Route path="/profiles" component={ProfilesPage} />
      <Route path="/profiles/:name">{(p) => <ProfilePage name={dec(p.name)} />}</Route>
      <Route path="/profiles/:name/account">{(p) => <ProfileAccount name={dec(p.name)} />}</Route>
      <Route path="/profiles/:name/teams/:team/:tab?">
        {(p) => <ProfileTeam name={dec(p.name)} team={dec(p.team)} tab={dec(p.tab)} />}
      </Route>
      <Route component={NotFoundPage} />
    </Switch>
  )
}

function useProfileRelay(name: string, relayUrl = '') {
  const { client } = useApp()
  return useMemo(() => new RelayApi(client, relayUrl, name), [client, name, relayUrl])
}

function ProfileAccount({ name }: { name: string }) {
  const relay = useProfileRelay(name)
  return <AccountPage relay={relay} />
}

function ProfileTeam({ name, team, tab }: { name: string; team: string; tab?: string }) {
  const relay = useProfileRelay(name)
  return (
    <TeamPage
      relay={relay}
      teamId={team}
      tab={tab}
      base={`/profiles/${encodeURIComponent(name)}/teams/${encodeURIComponent(team)}`}
    />
  )
}

function NoAccessPage({ hadToken }: { hadToken: boolean }) {
  return (
    <main className="center-page">
      <Logo size={56} />
      <h1>Open Knoll from the desktop app</h1>
      <p className="muted narrow">
        {hadToken
          ? 'This link is no longer valid. The local token changed or the server restarted with a new home.'
          : 'This page needs the local access token.'}{' '}
        Open Knoll from the desktop app, or run this command on the node:
      </p>
      <pre className="code-line">knoll ui</pre>
    </main>
  )
}

function OfflinePage({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const { title, detail } = explainError(error)
  return (
    <main className="center-page">
      <Logo size={56} />
      <h1>{title}</h1>
      <p className="muted narrow">{detail}</p>
      <button type="button" className="btn primary" onClick={onRetry}>
        Try again
      </button>
    </main>
  )
}
