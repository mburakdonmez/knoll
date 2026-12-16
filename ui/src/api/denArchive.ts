// Den archives (docs/cli.md, "Export and import a den"): GET dens/{id}/export and POST imports
// of a node, through the hub. Node feature den_archive.

import { ApiError, denPath, type ApiClient } from './client'
import type { Den, LocalDenExportRequest, SavedFile } from './types'

/** File name extension of a den archive (model.DenArchiveExt). */
export const DEN_ARCHIVE_EXT = '.den.tar.zst'

/** The file name that the node suggests for the archive of a den. */
export function denArchiveName(denName: string): string {
  return denName + DEN_ARCHIVE_EXT
}

/** Starts the GET of the archive of a den; the body streams. live copies a running den without a stop. */
export function exportDenResponse(client: ApiClient, nodeRef: string, denId: string, live: boolean, signal?: AbortSignal) {
  return client.response('GET', `${denPath(nodeRef, denId)}/export${live ? '?live=true' : ''}`, { accept: 'blob', signal, timeoutMs: 0 })
}

/** Local hub only: has the hub write the archive of a den to a file on this machine. */
export function exportDenToLocal(client: ApiClient, req: LocalDenExportRequest) {
  return client.request<SavedFile>('POST', '/api/v1/local/den-exports', { body: req, timeoutMs: 0 })
}

export interface ImportOptions {
  /** Empty: the name in the archive, or <name>-copy when it is taken. */
  name?: string
  /** Runtime id; empty: the default runtime of the node. */
  runtime?: string
}

export interface ImportUpload {
  /** Settles with the den when it runs. Rejects with an AbortError after abort(). */
  done: Promise<Den>
  abort: () => void
}

/**
 * POSTs a den archive to a node with XMLHttpRequest, as uploadFile does: the browser streams
 * the File from disk, and onProgress gets the bytes sent. The node answers when the den runs.
 */
export function importDen(client: ApiClient, nodeRef: string, file: Blob, opts: ImportOptions, onProgress: (loaded: number) => void): ImportUpload {
  const q = new URLSearchParams()
  if (opts.name) q.set('name', opts.name)
  if (opts.runtime) q.set('runtime', opts.runtime)
  const query = q.toString()
  const xhr = new XMLHttpRequest()
  const done = new Promise<Den>((resolve, reject) => {
    xhr.open('POST', client.url(`/api/v1/nodes/${encodeURIComponent(nodeRef)}/api/v1/imports${query ? `?${query}` : ''}`))
    for (const [k, v] of Object.entries(client.authHeaders())) xhr.setRequestHeader(k, v)
    xhr.setRequestHeader('X-Knoll-Client', 'ui')
    xhr.setRequestHeader('Content-Type', 'application/zstd')
    xhr.upload.onprogress = (e) => onProgress(e.loaded)
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          resolve(JSON.parse(xhr.responseText) as Den)
        } catch {
          reject(new ApiError(xhr.status, 'internal', 'The server sent a response that is not valid JSON.'))
        }
        return
      }
      const res = new Response(xhr.responseText || null, { status: xhr.status, statusText: xhr.statusText })
      void client.errorOf(res).then(reject, reject)
    }
    xhr.onerror = () => reject(new ApiError(0, 'unavailable', 'Cannot reach the Knoll server. Check that it is running.'))
    xhr.onabort = () => reject(new DOMException('Import canceled.', 'AbortError'))
    xhr.send(file)
  })
  return { done, abort: () => xhr.abort() }
}
