// File endpoints of a den (see internal/model/fs.go). Every call goes
// through the hub: /api/v1/nodes/{node}/api/v1/dens/{id}/...

import { ApiError, denPath, isApiError, type ApiClient } from './client'
import type { LocalFileDownloadRequest, SavedFile } from './types'

export type FileType = 'file' | 'dir' | 'link' | 'other'

export interface FileEntry {
  name: string
  type: FileType
  size: number
  /** Octal permission bits with setuid, setgid and sticky, for example "0755". */
  mode: string
  uid: number
  gid: number
  /** Owner name from /etc/passwd; empty when unknown. */
  user?: string
  /** RFC 3339 time with nanoseconds. */
  mtime: string
  link_target?: string
  /** Type the link points to: file, dir or other. Empty for a broken link. */
  link_type?: Exclude<FileType, 'link'>
}

export interface FileList {
  path: string
  entries: FileEntry[] | null
}

export interface FileStat extends FileEntry {
  path: string
}

export interface MoveRequest {
  from: string
  to: string
  overwrite?: boolean
}

export interface DeleteRequest {
  paths: string[]
  recursive?: boolean
}

export interface ChmodRequest {
  path: string
  /** Octal, for example "644" or "0755". */
  mode: string
}

export interface DiskUsage {
  path: string
  bytes: number
  /** True when some subfolders could not be read. */
  partial?: boolean
}

export type ArchiveFormat = 'tar.gz' | 'zip'

/** Error details of the file endpoints. */
export type FsDetail = 'exists' | 'modified' | 'permission_denied' | 'not_empty'

/** The den to work in, and whether to run as root (needs manage). */
export interface FsTarget {
  nodeId: string
  denId: string
  asRoot: boolean
}

/** Largest part of a file that a preview or the editor reads. */
export const PREVIEW_BYTES = 1024 * 1024

/** The detail of a file endpoint error, for example "exists". */
export function fsDetail(err: unknown): FsDetail | undefined {
  if (!isApiError(err)) return undefined
  const d: string | undefined = err.detail
  return d === 'exists' || d === 'modified' || d === 'permission_denied' || d === 'not_empty' ? d : undefined
}

/** API path of a file endpoint with its query; adds as=root when the target asks for it. */
export function fsPath(t: FsTarget, endpoint: string, query: [string, string][] = []): string {
  const q = new URLSearchParams(query)
  if (t.asRoot) q.append('as', 'root')
  const s = q.toString()
  return `${denPath(t.nodeId, t.denId)}/${endpoint}${s ? `?${s}` : ''}`
}

export async function listDir(client: ApiClient, t: FsTarget, path: string, hidden: boolean, signal?: AbortSignal) {
  const query: [string, string][] = [['path', path]]
  if (hidden) query.push(['hidden', '1'])
  const list = await client.request<FileList>('GET', fsPath(t, 'fs/list', query), { signal })
  return { path: list.path, entries: list.entries ?? [] }
}

export function statPath(client: ApiClient, t: FsTarget, path: string) {
  return client.request<FileStat>('GET', fsPath(t, 'fs/stat', [['path', path]]))
}

export function makeDir(client: ApiClient, t: FsTarget, path: string) {
  return client.request<FileStat>('POST', fsPath(t, 'fs/mkdir'), { body: { path } })
}

export function movePath(client: ApiClient, t: FsTarget, req: MoveRequest) {
  return client.request<FileStat>('POST', fsPath(t, 'fs/move'), { body: req, timeoutMs: 0 })
}

export function copyPath(client: ApiClient, t: FsTarget, req: MoveRequest) {
  return client.request<FileStat>('POST', fsPath(t, 'fs/copy'), { body: req, timeoutMs: 0 })
}

export function deletePaths(client: ApiClient, t: FsTarget, req: DeleteRequest) {
  return client.request<void>('POST', fsPath(t, 'fs/delete'), { body: req, accept: 'none', timeoutMs: 0 })
}

export function chmodPath(client: ApiClient, t: FsTarget, req: ChmodRequest) {
  return client.request<FileStat>('POST', fsPath(t, 'fs/chmod'), { body: req })
}

export function diskUsage(client: ApiClient, t: FsTarget, path: string) {
  return client.request<DiskUsage>('GET', fsPath(t, 'fs/du', [['path', path]]), { timeoutMs: 120_000 })
}

/** The first `limit` bytes of a file (all of it without a limit) and its mtime. */
export async function readFile(client: ApiClient, t: FsTarget, path: string, limit?: number, signal?: AbortSignal) {
  const headers: Record<string, string> = limit ? { Range: `bytes=0-${limit - 1}` } : {}
  const res = await client.response('GET', fsPath(t, 'files', [['path', path]]), { accept: 'blob', headers, signal, timeoutMs: 0 })
  const blob = await res.blob()
  return { blob, mtime: res.headers.get('X-Knoll-Mtime') ?? '' }
}

/** Writes a whole file. With ifMtime the server answers 412, detail "modified", when the file changed. */
export function writeFile(client: ApiClient, t: FsTarget, path: string, data: Blob, ifMtime?: string) {
  const query: [string, string][] = [['path', path]]
  if (ifMtime) query.push(['if_mtime', ifMtime])
  return client.request<void>('PUT', fsPath(t, 'files', query), { raw: data, accept: 'none', timeoutMs: 0 })
}

/** Starts the GET of a file; the body streams. */
export function fileResponse(client: ApiClient, t: FsTarget, path: string, signal?: AbortSignal) {
  return client.response('GET', fsPath(t, 'files', [['path', path]]), { accept: 'blob', signal, timeoutMs: 0 })
}

/** Starts the GET of an archive of paths that share one parent folder; the body streams. */
export function archiveResponse(client: ApiClient, t: FsTarget, paths: string[], format: ArchiveFormat, signal?: AbortSignal) {
  const query: [string, string][] = paths.map((p) => ['path', p])
  query.push(['format', format])
  return client.response('GET', fsPath(t, 'fs/archive', query), { accept: 'blob', signal, timeoutMs: 0 })
}

/**
 * Has the local hub copy a file (one path, no format) or an archive to `dest`
 * on this machine. The desktop app uses it: its webview cannot save a download.
 */
export function downloadFilesToLocal(client: ApiClient, t: FsTarget, paths: string[], dest: string, format?: ArchiveFormat) {
  const body: LocalFileDownloadRequest = { node: t.nodeId, den: t.denId, paths, path: dest }
  if (format) body.format = format
  if (t.asRoot) body.as_root = true
  return client.request<SavedFile>('POST', '/api/v1/local/file-downloads', { body, timeoutMs: 0 })
}

export interface Upload {
  /** Settles when the server stored the file. Rejects with an AbortError after abort(). */
  done: Promise<void>
  abort: () => void
}

/**
 * PUTs one file with XMLHttpRequest. The browser streams the File from disk,
 * so a large file does not go into memory. onProgress gets the bytes sent.
 */
export function uploadFile(
  client: ApiClient,
  t: FsTarget,
  path: string,
  file: Blob,
  onProgress: (loaded: number) => void,
): Upload {
  const xhr = new XMLHttpRequest()
  const done = new Promise<void>((resolve, reject) => {
    xhr.open('PUT', client.url(fsPath(t, 'files', [['path', path]])))
    for (const [k, v] of Object.entries(client.authHeaders())) xhr.setRequestHeader(k, v)
    xhr.setRequestHeader('Content-Type', 'application/octet-stream')
    xhr.upload.onprogress = (e) => onProgress(e.loaded)
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        onProgress(file.size)
        resolve()
        return
      }
      const res = new Response(xhr.responseText || null, { status: xhr.status, statusText: xhr.statusText })
      void client.errorOf(res).then(reject, reject)
    }
    xhr.onerror = () => reject(new ApiError(0, 'unavailable', 'Cannot reach the Knoll server. Check that it is running.'))
    xhr.onabort = () => reject(new DOMException('Upload canceled.', 'AbortError'))
    xhr.send(file)
  })
  return { done, abort: () => xhr.abort() }
}
