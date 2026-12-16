import type { DenKind, ImageSource, ImageState, ImageStatus, NodeEngine, UpdateMode } from '../api/types'

/** The knoll images a node can prepare, in display order. */
export const KINDS: readonly DenKind[] = ['desktop', 'shell']

export const KIND_LABEL: Record<DenKind, string> = { desktop: 'Desktop', shell: 'Shell' }

export const IMAGE_STATE_LABEL: Record<ImageState, string> = {
  missing: 'Not prepared',
  queued: 'Waiting',
  downloading: 'Downloading',
  loading: 'Loading',
  building: 'Building',
  ready: 'Ready',
  outdated: 'Outdated',
  error: 'Failed',
}

export const IMAGE_STATE_CLASS: Record<ImageState, string> = {
  missing: 'state-stopped',
  queued: 'state-stopped',
  downloading: 'state-creating',
  loading: 'state-creating',
  building: 'state-creating',
  ready: 'state-running',
  outdated: 'state-creating',
  error: 'state-error',
}

/** A job of the image waits or runs. */
export const IMAGE_BUSY: readonly ImageState[] = ['queued', 'downloading', 'loading', 'building']

/** Dens can start from the image: the current version, or an older one until the update. */
export const IMAGE_USABLE: readonly ImageState[] = ['ready', 'outdated']

/** Status text: an outdated image offers its update unless image updates are off. */
export function imageStateLabel(status: ImageState, mode: UpdateMode = 'ask'): string {
  if (status === 'outdated' && mode !== 'off') return 'Update available'
  return IMAGE_STATE_LABEL[status] ?? status
}

/** Bytes as "870 MB", or "1.4 GB" from 1 GB. */
export function sizeText(bytes: number): string {
  if (bytes >= 1e9) return `${(Math.round(bytes / 1e8) / 10).toFixed(1)} GB`
  return `${Math.max(1, Math.round(bytes / 1e6))} MB`
}

/** Engine text without its trailing note: "docker 29.9.2 (Knoll built-in)" → "docker 29.9.2". */
export function engineVersion(text: string): string {
  return text.replace(/\s*\([^()]*\)$/, '')
}

/** True when the source can prepare all the images now. An image list that did not load does not block. */
export function sourceAvailable(source: ImageSource, imgs: ImageStatus[]): boolean {
  return imgs.every((i) => (i.available_sources ?? []).includes(source))
}

/** Label of a prepare choice: "Download (276 MB)" or "Build locally (~4 min)"; no number when it is unknown. */
export function sourceText(source: ImageSource, imgs: ImageStatus[]): string {
  if (source === 'release') {
    const bytes = imgs.reduce((sum, i) => sum + (i.download_bytes ?? 0), 0)
    return bytes > 0 ? `Download (${sizeText(bytes)})` : 'Download'
  }
  const secs = imgs.reduce((sum, i) => sum + (i.build_secs ?? 0), 0)
  return secs > 0 ? `Build locally (~${Math.max(1, Math.round(secs / 60))} min)` : 'Build locally'
}

/** UI name of an engine id when the node does not list it. */
export function engineName(id: string, engines?: NodeEngine[] | null): string {
  const e = engines?.find((x) => x.id === id)
  if (e) return e.name
  if (id === 'builtin') return 'Built-in (gVisor)'
  if (id === 'docker') return 'Docker'
  return id
}
