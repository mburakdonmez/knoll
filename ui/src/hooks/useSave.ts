import { useState } from 'react'
import type { Settings } from '../api/types'

/** Busy, error and saved state around one settings call. */
export function useSave(onSaved: (s: Settings) => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const run = async (fn: () => Promise<Settings>) => {
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      onSaved(await fn())
      setSaved(true)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, saved, run }
}
