import { useEffect, useState, type ReactNode } from 'react'
import type { Settings } from '../api/types'
import { useApp } from '../app-context'
import { OnboardingPage } from '../pages/OnboardingPage'
import { Logo } from './Logo'

type Gate = { kind: 'checking' } | { kind: 'onboarding'; settings: Settings } | { kind: 'open' }

/** Local context: shows first-run setup until Settings.onboarded is true. */
export function OnboardingGate({ children }: { children: ReactNode }) {
  const { client, me } = useApp()
  const local = me.context === 'local'
  const [gate, setGate] = useState<Gate>({ kind: 'checking' })

  useEffect(() => {
    if (!local) return
    let cancelled = false
    client
      .settings()
      .then((s) => {
        if (!cancelled) setGate(s.onboarded ? { kind: 'open' } : { kind: 'onboarding', settings: s })
      })
      .catch(() => {
        // Settings are not essential to open the app; Settings shows the error itself.
        if (!cancelled) setGate({ kind: 'open' })
      })
    return () => {
      cancelled = true
    }
  }, [client, local])

  if (!local || gate.kind === 'open') return <>{children}</>
  if (gate.kind === 'checking') {
    return (
      <div className="center-page" aria-busy="true">
        <Logo size={48} />
        <p className="muted">Opening Knoll…</p>
      </div>
    )
  }
  return <OnboardingPage initial={gate.settings} onDone={() => setGate({ kind: 'open' })} />
}
