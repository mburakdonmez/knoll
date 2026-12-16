import { useEffect, useRef, useState } from 'react'
import type { ApiClient } from '../api/client'
import type { NotchItem } from './bridge'

export const PREVIEW_INTERVAL_MS = 3000

/** GET of a den screenshot that the caller can abort. */
export function fetchScreenshot(client: ApiClient, nodeRef: string, id: string, signal: AbortSignal): Promise<Blob> {
  const path = `/api/v1/nodes/${encodeURIComponent(nodeRef)}/api/v1/dens/${encodeURIComponent(id)}/screenshot`
  return client.request<Blob>('GET', path, { accept: 'blob', signal })
}

/**
 * Object URLs of the latest screenshots, by den id, and the ids whose last
 * fetch failed. Fetches only while `active`, for items with `preview`: at
 * once, then every 3 s.
 */
export function usePreviews(
  client: ApiClient,
  items: readonly NotchItem[],
  active: boolean,
): { urls: Record<string, string>; failed: ReadonlySet<string> } {
  const [urls, setUrls] = useState<Record<string, string>>({})
  const [failed, setFailed] = useState<ReadonlySet<string>>(new Set())
  const urlsRef = useRef<Record<string, string>>({})
  const targets = active ? items.filter((i) => i.preview).map((i) => `${i.node_ref}\n${i.id}`) : []
  const key = targets.join('\t')

  useEffect(() => {
    if (!key) return
    const list = key.split('\t').map((t) => {
      const [nodeRef, id] = t.split('\n')
      return { nodeRef, id }
    })
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    const tick = async () => {
      await Promise.all(
        list.map(async ({ nodeRef, id }) => {
          try {
            const blob = await fetchScreenshot(client, nodeRef, id, ctrl.signal)
            if (ctrl.signal.aborted) return
            const old = urlsRef.current[id]
            urlsRef.current = { ...urlsRef.current, [id]: URL.createObjectURL(blob) }
            if (old) URL.revokeObjectURL(old)
            setUrls(urlsRef.current)
            setFailed((f) => (f.has(id) ? without(f, id) : f))
          } catch {
            // Keep the last image; the next round tries again.
            if (!ctrl.signal.aborted) setFailed((f) => (f.has(id) ? f : new Set(f).add(id)))
          }
        }),
      )
      if (!ctrl.signal.aborted) timer = setTimeout(() => void tick(), PREVIEW_INTERVAL_MS)
    }
    void tick()
    return () => {
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [client, key])

  // Free all object URLs on unmount.
  useEffect(
    () => () => {
      for (const url of Object.values(urlsRef.current)) URL.revokeObjectURL(url)
      urlsRef.current = {}
    },
    [],
  )

  return { urls, failed }
}

function without(set: ReadonlySet<string>, id: string): ReadonlySet<string> {
  const next = new Set(set)
  next.delete(id)
  return next
}
