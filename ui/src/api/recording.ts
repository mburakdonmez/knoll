// Screenshots and screen recordings (see internal/model/recording.go).
// Node endpoints go through the hub: /api/v1/nodes/{ref}/api/v1/...
// Local endpoints (/api/v1/local/..., /api/v1/desktop/save-dialog) exist only on a local hub.

import { denPath, isApiError, type ApiClient } from './client'
import type {
  FolderEntry,
  FolderList,
  LocalDownloadRequest,
  LocalRecordingRequest,
  LocalScreenshotRequest,
  RecordFolders,
  RecordFormat,
  Recording,
  RecordingRequest,
  SaveDialogRequest,
  SaveDialogResponse,
  SavedFile,
  ScreenshotSaveRequest,
} from './types'

const seg = encodeURIComponent

/** Stop answers when the file is complete. */
const STOP_TIMEOUT_MS = 60_000

function recordingsPath(nodeRef: string, denId: string) {
  return `${denPath(nodeRef, denId)}/recordings`
}

function withQuery(path: string, query: Record<string, string | number | undefined>): string {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) if (v !== undefined && v !== '') q.set(k, String(v))
  const s = q.toString()
  return s ? `${path}?${s}` : path
}

/** A list of the API with the null arrays as empty arrays. */
function folderList(list: FolderList): FolderList {
  return { ...list, roots: list.roots ?? [], folders: list.folders ?? [] }
}

function recording(r: Recording): Recording {
  return { ...r, parts: r.parts ?? [] }
}

// Node API

/** Writes a PNG of the display on the node host. */
export function saveNodeScreenshot(client: ApiClient, nodeRef: string, denId: string, req: ScreenshotSaveRequest) {
  return client.request<SavedFile>('POST', `${denPath(nodeRef, denId)}/screenshot`, { body: req, timeoutMs: 60_000 })
}

/** Node recordings of the den, newest first. */
export async function listRecordings(client: ApiClient, nodeRef: string, denId: string, signal?: AbortSignal) {
  const list = await client.request<Recording[] | null>('GET', recordingsPath(nodeRef, denId), { signal })
  return (list ?? []).map(recording)
}

export async function startRecording(client: ApiClient, nodeRef: string, denId: string, req: RecordingRequest) {
  return recording(await client.request<Recording>('POST', recordingsPath(nodeRef, denId), { body: req, timeoutMs: 60_000 }))
}

export async function getRecording(client: ApiClient, nodeRef: string, denId: string, id: string, signal?: AbortSignal) {
  return recording(await client.request<Recording>('GET', `${recordingsPath(nodeRef, denId)}/${seg(id)}`, { signal }))
}

export async function stopRecording(client: ApiClient, nodeRef: string, denId: string, id: string) {
  return recording(
    await client.request<Recording>('POST', `${recordingsPath(nodeRef, denId)}/${seg(id)}/stop`, { timeoutMs: STOP_TIMEOUT_MS }),
  )
}

/** Deletes the files of every part. 409 while it runs. */
export function deleteRecording(client: ApiClient, nodeRef: string, denId: string, id: string) {
  return client.request<void>('DELETE', `${recordingsPath(nodeRef, denId)}/${seg(id)}`, { accept: 'none', timeoutMs: 60_000 })
}

/** Starts the GET of one part (1-based); the body streams. */
export function recordingFileResponse(client: ApiClient, nodeRef: string, denId: string, id: string, part = 1, signal?: AbortSignal) {
  const path = withQuery(`${recordingsPath(nodeRef, denId)}/${seg(id)}/file`, { part })
  return client.response('GET', path, { accept: 'blob', signal, timeoutMs: 0 })
}

export interface StreamOptions {
  format?: RecordFormat
  fps?: number
  scale?: number
}

/** Starts the encoded video of the display; it streams until `signal` aborts or the den stops. */
export function recordStreamResponse(client: ApiClient, nodeRef: string, denId: string, opts: StreamOptions, signal?: AbortSignal) {
  const path = withQuery(`${denPath(nodeRef, denId)}/record/stream`, { format: opts.format, fps: opts.fps, scale: opts.scale })
  return client.response('GET', path, { accept: 'blob', signal, timeoutMs: 0 })
}

/** Node folders inside the default and allowed folders; "" lists the roots. */
export async function listRecordFolders(client: ApiClient, nodeRef: string, denId: string, path: string, signal?: AbortSignal) {
  const list = await client.request<FolderList>('GET', withQuery(`${denPath(nodeRef, denId)}/record/folders`, { path }), { signal })
  return folderList(list)
}

/** Makes a folder on the node, inside the allowed folders. */
export function makeRecordFolder(client: ApiClient, nodeRef: string, denId: string, path: string) {
  return client.request<FolderEntry>('POST', `${denPath(nodeRef, denId)}/record/folders`, { body: { path } })
}

/** The default folder and the allowed folders of the node. */
export async function getRecordFolders(client: ApiClient, nodeRef: string, signal?: AbortSignal) {
  const f = await client.request<RecordFolders>('GET', `/api/v1/nodes/${seg(nodeRef)}/api/v1/record/folders`, { signal })
  return { ...f, allowed: f.allowed ?? [] }
}

/** Needs manage on the node. 400 for a folder that is not absolute or does not exist. */
export async function saveRecordFolders(client: ApiClient, nodeRef: string, allowed: string[]) {
  const f = await client.request<RecordFolders>('PUT', `/api/v1/nodes/${seg(nodeRef)}/api/v1/record/folders`, { body: { allowed } })
  return { ...f, allowed: f.allowed ?? [] }
}

// Local hub only

/** Recordings of this machine, newest first. */
export async function listLocalRecordings(client: ApiClient, signal?: AbortSignal) {
  const list = await client.request<Recording[] | null>('GET', '/api/v1/local/recordings', { signal })
  return (list ?? []).map(recording)
}

export async function startLocalRecording(client: ApiClient, req: LocalRecordingRequest) {
  return recording(await client.request<Recording>('POST', '/api/v1/local/recordings', { body: req, timeoutMs: 60_000 }))
}

export async function stopLocalRecording(client: ApiClient, id: string) {
  return recording(await client.request<Recording>('POST', `/api/v1/local/recordings/${seg(id)}/stop`, { timeoutMs: STOP_TIMEOUT_MS }))
}

/** Deletes the file. 409 while it runs. */
export function deleteLocalRecording(client: ApiClient, id: string) {
  return client.request<void>('DELETE', `/api/v1/local/recordings/${seg(id)}`, { accept: 'none' })
}

/** Shows the file in the file manager of this machine. */
export function revealLocalRecording(client: ApiClient, id: string) {
  return client.request<void>('POST', `/api/v1/local/recordings/${seg(id)}/reveal`, { accept: 'none' })
}

/** Folders of this machine; "" lists the roots (the home folder). */
export async function listLocalFolders(client: ApiClient, path: string, signal?: AbortSignal) {
  return folderList(await client.request<FolderList>('GET', withQuery('/api/v1/local/folders', { path }), { signal }))
}

/** Writes a PNG of the display on this machine. */
export function saveLocalScreenshot(client: ApiClient, req: LocalScreenshotRequest) {
  return client.request<SavedFile>('POST', '/api/v1/local/screenshot', { body: req, timeoutMs: 60_000 })
}

/** Copies a part of a node recording to this machine. */
export function downloadToLocal(client: ApiClient, req: LocalDownloadRequest) {
  return client.request<SavedFile>('POST', '/api/v1/local/downloads', { body: req, timeoutMs: 0 })
}

/**
 * Opens the native save (or folder) dialog of the desktop app and waits for the user.
 * Null when the server has no desktop app (404).
 */
export async function saveDialog(client: ApiClient, req: SaveDialogRequest): Promise<SaveDialogResponse | null> {
  try {
    return await client.request<SaveDialogResponse>('POST', '/api/v1/desktop/save-dialog', { body: req, timeoutMs: 0 })
  } catch (err) {
    if (isApiError(err, 'not_found')) return null
    throw err
  }
}
