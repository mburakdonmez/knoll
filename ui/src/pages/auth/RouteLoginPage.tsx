import { useEffect, useState } from 'react'
import { useSearch } from 'wouter'
import { isApiError } from '../../api/client'
import type { RelayApi } from '../../api/relay'
import type { RouteLoginResponse } from '../../api/types'
import { useApp } from '../../app-context'
import { ErrorNote } from '../../components/ErrorNote'
import { routeNavigation } from '../../lib/navigation'

type State = { kind: 'loading' } | { kind: 'ready'; login: RouteLoginResponse } | { kind: 'error'; error: unknown }

/**
 * /route-login?entrance=<id>&return=<path>: the routes host sends a visitor
 * of a route with Who team or users here. The signed-in user gets a one-time
 * code and continues to the app on the routes host.
 */
export function RouteLoginPage({ relay }: { relay: RelayApi }) {
  const { me } = useApp()
  const params = new URLSearchParams(useSearch())
  const entrance = params.get('entrance') ?? ''
  const ret = params.get('return') ?? ''
  const [result, setResult] = useState<{ key: string; state: State } | null>(null)
  const key = `${entrance}\n${ret}`
  const state: State = !entrance
    ? { kind: 'error', error: null }
    : result?.key === key
      ? result.state
      : { kind: 'loading' }

  useEffect(() => {
    if (!entrance) return
    let cancelled = false
    relay
      .routeLogin(entrance, ret)
      .then((login) => !cancelled && setResult({ key, state: { kind: 'ready', login } }))
      .catch((error: unknown) => !cancelled && setResult({ key, state: { kind: 'error', error } }))
    return () => {
      cancelled = true
    }
  }, [relay, entrance, ret, key])

  return (
    <div className="page narrow-page">
      <div className="page-head">
        <div>
          <h1>Open a shared app</h1>
          <p className="muted">A team member shared an app of a den with you through this relay.</p>
        </div>
      </div>

      {state.kind === 'loading' && <p className="muted">Checking the app…</p>}

      {state.kind === 'error' && (
        <div className="card stack">
          <div className="callout error" role="alert">
            {!entrance
              ? 'This link has no app. Open the app again from its address.'
              : isApiError(state.error, 'not_found')
                ? 'This app does not exist, or it is in a team that you are not a member of.'
                : isApiError(state.error, 'forbidden')
                  ? 'This app is shared with other people of the team only. Ask the person who shared it.'
                  : 'Cannot open this app.'}
          </div>
          {entrance && !isApiError(state.error, 'not_found') && !isApiError(state.error, 'forbidden') && (
            <ErrorNote error={state.error} />
          )}
        </div>
      )}

      {state.kind === 'ready' && (
        <section className="card stack" aria-label="Shared app">
          <dl className="facts wide">
            <div>
              <dt>App</dt>
              <dd>
                <strong>{state.login.name}</strong>
              </dd>
            </div>
            <div>
              <dt>Team</dt>
              <dd>{state.login.team_name}</dd>
            </div>
            <div>
              <dt>Target</dt>
              <dd className="mono">
                {state.login.den}:{state.login.port}
              </dd>
            </div>
          </dl>
          <div className="actions start">
            <button type="button" className="btn primary" onClick={() => routeNavigation.go(state.login.redirect)} autoFocus>
              Continue to {state.login.name} as {me.user?.email ?? 'you'}
            </button>
          </div>
        </section>
      )}
    </div>
  )
}
