import { useCallback, useState } from 'react'

export interface DisplayPrefs {
  scale: boolean
  viewOnly: boolean
  syncClipboard: boolean
  autoReconnect: boolean
}

export const DEFAULT_PREFS: DisplayPrefs = { scale: true, viewOnly: false, syncClipboard: false, autoReconnect: true }

const KEY = 'knoll.display'

export function loadPrefs(store: Storage = localStorage): DisplayPrefs {
  try {
    const v = JSON.parse(store.getItem(KEY) ?? '{}') as Partial<Record<keyof DisplayPrefs, unknown>>
    const out = { ...DEFAULT_PREFS }
    for (const k of Object.keys(DEFAULT_PREFS) as (keyof DisplayPrefs)[]) {
      if (typeof v[k] === 'boolean') out[k] = v[k]
    }
    return out
  } catch {
    return { ...DEFAULT_PREFS }
  }
}

/** The display toggles, kept in local storage for the next visit. */
export function useDisplayPrefs(): [DisplayPrefs, (key: keyof DisplayPrefs, on: boolean) => void] {
  const [prefs, setPrefs] = useState(loadPrefs)
  const set = useCallback((key: keyof DisplayPrefs, on: boolean) => {
    setPrefs((p) => {
      const next = { ...p, [key]: on }
      try {
        localStorage.setItem(KEY, JSON.stringify(next))
      } catch {
        // Storage full or blocked: the choice lasts for this page only.
      }
      return next
    })
  }, [])
  return [prefs, set]
}

/** Wait before reconnect attempt n (1, 2, …): 1 s, doubling, at most 30 s. */
export function reconnectDelay(attempt: number): number {
  return Math.min(1000 * 2 ** Math.max(0, attempt - 1), 30_000)
}
