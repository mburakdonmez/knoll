import { createContext, useContext } from 'react'
import type { ApiClient } from './api/client'
import type { RelayApi } from './api/relay'
import type { Me, RelayInfo } from './api/types'

export interface AppState {
  client: ApiClient
  me: Me
  reloadMe: () => Promise<void>
  signOut: () => Promise<void>
  /** Relay context: the API of this relay. Null on a local hub. */
  relay: RelayApi | null
  /** Relay context: sign-up modes, plans and login forms. */
  relayInfo: RelayInfo | null
  /** Relay context: makes a team current (X-Knoll-Team) and reloads /me. */
  switchTeam: (teamId: string) => Promise<void>
}

export const AppContext = createContext<AppState | null>(null)

export function useApp(): AppState {
  const ctx = useContext(AppContext)
  if (!ctx) throw new Error('useApp outside AppContext')
  return ctx
}
