import { useEffect, useState } from 'react'
import type { ApiClient } from '../api/client'
import type { Den } from '../api/types'
import { readShell } from './shell'

// A pop-out window writes a heartbeat into local storage. Local storage
// reaches every window of the origin: browser pop-ups and the windows of the
// desktop app.
const BEAT_MS = 1000
const STALE_MS = 4000

export const screenPath = (nodeRef: string, denId: string) =>
  `/dens/${encodeURIComponent(nodeRef)}/${encodeURIComponent(denId)}/screen`

/** Tells the views in this window that a pop-out opened or closed. */
const CHANGED = 'knoll-screen-changed'

const beatKey = (path: string) => `knoll.screen:${path}`
const closeKey = (path: string) => `knoll.screen-close:${path}`

function alive(path: string, store: Storage, now: number): boolean {
  const t = Number(store.getItem(beatKey(path)))
  return t > 0 && now - t < STALE_MS
}

/** Opens the screen of a den in its own window. */
export async function openScreenWindow(api: ApiClient, nodeRef: string, den: Den): Promise<void> {
  const path = screenPath(nodeRef, den.id)
  const width = den.display?.width ?? 1280
  const height = den.display?.height ?? 800
  localStorage.removeItem(closeKey(path))
  if (readShell() !== null) {
    await api.request<void>('POST', '/api/v1/desktop/screen-window', { body: { path, title: den.name, width, height }, accept: 'none' })
  } else {
    const w = window.open(path, `knoll-screen-${den.id}`, `popup,width=${width},height=${height}`)
    if (!w) throw new Error('The browser blocked the pop-up window. Allow pop-ups for this site, then try again.')
  }
  localStorage.setItem(beatKey(path), String(Date.now()))
  window.dispatchEvent(new Event(CHANGED))
}

/** Asks the pop-out window of path to close. */
export async function closeScreenWindow(api: ApiClient, path: string): Promise<void> {
  localStorage.setItem(closeKey(path), String(Date.now()))
  localStorage.removeItem(beatKey(path))
  window.dispatchEvent(new Event(CHANGED))
  if (readShell() !== null) {
    await api.request<void>('POST', '/api/v1/desktop/screen-window/close', { body: { path }, accept: 'none' }).catch(() => {})
  }
}

/** True while a pop-out window of path is open. */
export function useScreenPoppedOut(path: string, store: Storage = localStorage): boolean {
  const [out, setOut] = useState(() => alive(path, store, Date.now()))
  useEffect(() => {
    const check = () => setOut(alive(path, store, Date.now()))
    check()
    const t = window.setInterval(check, BEAT_MS)
    window.addEventListener('storage', check)
    window.addEventListener(CHANGED, check)
    return () => {
      window.clearInterval(t)
      window.removeEventListener('storage', check)
      window.removeEventListener(CHANGED, check)
    }
  }, [path, store])
  return out
}

/** In the pop-out window: keeps the heartbeat and closes the window on request. */
export function useScreenHeartbeat(path: string, onClose: () => void, store: Storage = localStorage) {
  useEffect(() => {
    const opened = Date.now()
    const beat = () => store.setItem(beatKey(path), String(Date.now()))
    const checkClose = () => {
      if (Number(store.getItem(closeKey(path))) >= opened) onClose()
    }
    beat()
    const t = window.setInterval(() => {
      beat()
      checkClose()
    }, BEAT_MS)
    const gone = () => store.removeItem(beatKey(path))
    window.addEventListener('storage', checkClose)
    window.addEventListener('pagehide', gone)
    return () => {
      window.clearInterval(t)
      window.removeEventListener('storage', checkClose)
      window.removeEventListener('pagehide', gone)
      gone()
    }
  }, [path, onClose, store])
}
