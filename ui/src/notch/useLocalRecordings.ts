import { useEffect, useState } from 'react'
import type { ApiClient } from '../api/client'
import { listLocalRecordings } from '../api/recording'

const INTERVAL_MS = 3000

/** "<den id>" keys of the dens that the local hub records now. Fetches only while `active`: at once, then every 3 s. */
export function useLocalRecordings(client: ApiClient, active: boolean): ReadonlySet<string> {
  const [ids, setIds] = useState<ReadonlySet<string>>(() => new Set())
  useEffect(() => {
    if (!active) return
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    const tick = async () => {
      try {
        const list = await listLocalRecordings(client, ctrl.signal)
        if (ctrl.signal.aborted) return
        setIds(new Set(list.filter((r) => r.state === 'running').map((r) => r.den_id)))
      } catch {
        // Keep the last marks; the next round tries again.
      }
      if (!ctrl.signal.aborted) timer = setTimeout(() => void tick(), INTERVAL_MS)
    }
    void tick()
    return () => {
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [client, active])
  return ids
}
