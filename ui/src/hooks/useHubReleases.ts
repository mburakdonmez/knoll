import { useEffect } from 'react'
import type { ApiClient } from '../api/client'
import type { LatestReleases } from '../api/types'
import { useApp } from '../app-context'
import { useUpdates } from '../lib/updates'
import { usePoll } from './usePoll'

const INTERVAL = 30 * 60_000

// One request for every chip and button of a client: { at, check } name the answer, check is the last local check.
const shared = new WeakMap<ApiClient, { at: number; check?: string; data: Promise<LatestReleases | null> }>()

function load(client: ApiClient, check: string | undefined): Promise<LatestReleases | null> {
  const hit = shared.get(client)
  if (hit && hit.check === check && Date.now() - hit.at < INTERVAL) return hit.data
  // No abort signal: other callers wait for the same answer.
  const data = client.latestReleases()
  shared.set(client, { at: Date.now(), check, data })
  data.catch(() => {
    if (shared.get(client)?.data === data) shared.delete(client)
  })
  return data
}

/**
 * The newest release of each channel that the local hub reads (GET /api/v1/updates/releases), every 30 minutes and
 * again after the Updates check of this machine. null in a relay or without a hub updater.
 */
export function useHubReleases(): LatestReleases | null | undefined {
  const { client, relay } = useApp()
  const local = relay === null
  const check = useUpdates()?.status?.last_check_at
  const poll = usePoll(() => (local ? load(client, check) : Promise.resolve(null)), local ? INTERVAL : 0, `fleet-releases:${local}`)
  const reload = poll.reload
  useEffect(() => {
    if (check) reload()
  }, [check, reload])
  return poll.data
}
