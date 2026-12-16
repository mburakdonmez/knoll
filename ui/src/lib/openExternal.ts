import type { ApiClient } from '../api/client'
import { readShell } from './shell'

/**
 * Opens an http(s) link in the default browser. The desktop app's webview
 * ignores window.open, so there the app opens it; in a browser a new tab opens.
 */
export async function openExternal(api: ApiClient, url: string): Promise<void> {
  if (readShell() === null) {
    window.open(url, '_blank', 'noopener')
    return
  }
  await api.request<void>('POST', '/api/v1/desktop/open-url', { body: { url }, accept: 'none' })
}
