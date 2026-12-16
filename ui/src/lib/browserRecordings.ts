// Recordings that this browser tab writes: a relay browser without a local
// hub reads GET .../record/stream and saves the bytes itself. They live as
// long as the tab.

import { useSyncExternalStore } from 'react'
import type { ApiClient } from '../api/client'
import { recordStreamResponse } from '../api/recording'
import type { RecordOptions, Recording } from '../api/types'
import { saveBlob } from './format'

interface FileHandle {
  createWritable(): Promise<WritableStream<Uint8Array>>
}
type SavePicker = (opts: { suggestedName: string; types?: { description: string; accept: Record<string, string[]> }[] }) => Promise<FileHandle>

/** showSaveFilePicker of Chromium browsers, or undefined. */
export function savePicker(): SavePicker | undefined {
  return 'showSaveFilePicker' in window && typeof window.showSaveFilePicker === 'function'
    ? (window.showSaveFilePicker as SavePicker).bind(window)
    : undefined
}

interface Entry {
  rec: Recording
  stop: () => void
}

/** Ids of the recordings of this tab start with it; they never reach an API. */
export const BROWSER_ID_PREFIX = 'browser_'

let entries: Entry[] = []
let snapshot: Recording[] = []
const listeners = new Set<() => void>()

function publish() {
  snapshot = entries.map((e) => e.rec)
  for (const fn of listeners) fn()
}

function update(id: string, patch: Partial<Recording>) {
  entries = entries.map((e) => (e.rec.id === id ? { ...e, rec: { ...e.rec, ...patch } } : e))
  publish()
}

function subscribe(fn: () => void) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** The recordings of this tab, newest first. */
export function useBrowserRecordings(): Recording[] {
  return useSyncExternalStore(subscribe, () => snapshot)
}

export function stopBrowserRecording(id: string) {
  entries.find((e) => e.rec.id === id)?.stop()
}

/** Forgets an ended recording of this tab. */
export function forgetBrowserRecording(id: string) {
  entries = entries.filter((e) => e.rec.id !== id || e.rec.state === 'running')
  publish()
}

const warnOnLeave = (e: BeforeUnloadEvent) => {
  e.preventDefault()
}

function syncLeaveWarning() {
  if (entries.some((e) => e.rec.state === 'running')) window.addEventListener('beforeunload', warnOnLeave)
  else window.removeEventListener('beforeunload', warnOnLeave)
}

export interface BrowserRecordingTarget {
  nodeRef: string
  denId: string
  denName: string
}

/**
 * Starts a recording in this tab. Call it in the click handler: with
 * showSaveFilePicker the picker opens first and the video streams to that
 * file. Else the bytes stay in memory and download at Stop.
 * Null when the user closes the picker.
 */
export async function startBrowserRecording(
  client: ApiClient,
  t: BrowserRecordingTarget,
  opts: RecordOptions,
  fileName: string,
): Promise<Recording | null> {
  const format = opts.format ?? 'mp4'
  const type = format === 'webm' ? 'video/webm' : 'video/mp4'
  const picker = savePicker()
  let sink: WritableStreamDefaultWriter<Uint8Array> | null = null
  if (picker) {
    let handle: FileHandle
    try {
      handle = await picker({ suggestedName: fileName, types: [{ description: format.toUpperCase(), accept: { [type]: [`.${format}`] } }] })
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') return null
      throw err
    }
    sink = (await handle.createWritable()).getWriter()
  }

  const ctl = new AbortController()
  const res = await recordStreamResponse(client, t.nodeRef, t.denId, { format, fps: opts.fps, scale: opts.scale }, ctl.signal)
  const id = `${BROWSER_ID_PREFIX}${Math.random().toString(16).slice(2, 14)}`
  const rec: Recording = {
    id,
    where: 'local',
    node_ref: t.nodeRef,
    den_id: t.denId,
    den_name: t.denName,
    state: 'running',
    path: fileName,
    parts: [],
    audio: false,
    bytes: 0,
    duration_sec: 0,
    started_at: new Date().toISOString(),
    ...opts,
    format,
  }
  entries = [{ rec, stop: () => ctl.abort() }, ...entries]
  publish()
  syncLeaveWarning()
  void pump(id, res, ctl, sink, opts, type, fileName)
  return rec
}

/** Copies the stream into the sink (or memory) until Stop, a limit, or the end of the stream. */
async function pump(
  id: string,
  res: Response,
  ctl: AbortController,
  sink: WritableStreamDefaultWriter<Uint8Array> | null,
  opts: RecordOptions,
  type: string,
  fileName: string,
) {
  const started = Date.now()
  const chunks: Uint8Array[] = []
  let bytes = 0
  let reason: Recording['stop_reason'] = 'user'
  let error: string | undefined
  const reader = res.body?.getReader()
  try {
    while (reader && !ctl.signal.aborted) {
      const { done, value } = await reader.read()
      if (done) {
        reason = 'den_stopped'
        break
      }
      if (sink) await sink.write(value)
      else chunks.push(value)
      bytes += value.byteLength
      const sec = (Date.now() - started) / 1000
      update(id, { bytes, duration_sec: sec })
      if (opts.max_bytes && bytes >= opts.max_bytes) reason = 'max_size'
      else if (opts.max_duration_sec && sec >= opts.max_duration_sec) reason = 'max_duration'
      else continue
      ctl.abort()
    }
  } catch (err) {
    if (!ctl.signal.aborted) error = err instanceof Error ? err.message : String(err)
  }
  // The bytes so far are a playable file: keep them on every end.
  try {
    if (sink) await sink.close()
    else saveBlob(new Blob(chunks as BlobPart[], { type }), fileName)
  } catch (err) {
    error ??= err instanceof Error ? err.message : String(err)
  }
  if (!ctl.signal.aborted) ctl.abort()
  update(id, {
    state: error ? 'failed' : 'done',
    error,
    stop_reason: error ? undefined : reason,
    bytes,
    duration_sec: (Date.now() - started) / 1000,
    ended_at: new Date().toISOString(),
  })
  syncLeaveWarning()
}

/** For tests: forget every recording of this tab. */
export function resetBrowserRecordings() {
  for (const e of entries) e.stop()
  entries = []
  publish()
  syncLeaveWarning()
}
