import type { ApiClient } from '../api/client'
import { readShell } from './shell'

/** The browser refused the clipboard (no permission, no focus or no API). */
export class ClipboardBlocked extends Error {}

/** Text of the local clipboard. The desktop app reads the native clipboard: its webview blocks navigator.clipboard. */
export async function readLocalClipboard(api: ApiClient): Promise<string> {
  if (readShell() !== null) {
    const res = await api.request<{ text: string }>('GET', '/api/v1/desktop/clipboard')
    return res.text
  }
  if (!navigator.clipboard?.readText) throw new ClipboardBlocked('this browser has no clipboard API')
  try {
    return await navigator.clipboard.readText()
  } catch (err) {
    throw new ClipboardBlocked(String(err))
  }
}

export async function writeLocalClipboard(api: ApiClient, text: string): Promise<void> {
  if (readShell() !== null) {
    await api.request<void>('PUT', '/api/v1/desktop/clipboard', { body: { text }, accept: 'none' })
    return
  }
  if (!navigator.clipboard?.writeText) throw new ClipboardBlocked('this browser has no clipboard API')
  try {
    await navigator.clipboard.writeText(text)
  } catch (err) {
    throw new ClipboardBlocked(String(err))
  }
}
