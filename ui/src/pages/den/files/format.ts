import type { FileEntry } from '../../../api/fs'
import { relativeTime } from '../../../lib/format'

/** True for a folder and for a link to a folder: both open as a folder. */
export function isDirLike(e: Pick<FileEntry, 'type' | 'link_type'>): boolean {
  return e.type === 'dir' || (e.type === 'link' && e.link_type === 'dir')
}

/** File size in binary units: "512 B", "4.0 KB", "1.2 GB". */
export function fileSize(n: number): string {
  if (n < 1024) return `${n} B`
  const units = ['KB', 'MB', 'GB', 'TB', 'PB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`
}

/** "rwxr-xr-x" from an octal mode such as "0755"; setuid, setgid and sticky show as s, s and t. */
export function permString(mode: string): string {
  const m = parseInt(mode, 8)
  if (Number.isNaN(m)) return mode
  const triple = (bits: number, special: boolean, ch: string) =>
    `${bits & 4 ? 'r' : '-'}${bits & 2 ? 'w' : '-'}${special ? (bits & 1 ? ch : ch.toUpperCase()) : bits & 1 ? 'x' : '-'}`
  return (
    triple((m >> 6) & 7, (m & 0o4000) !== 0, 's') +
    triple((m >> 3) & 7, (m & 0o2000) !== 0, 's') +
    triple(m & 7, (m & 0o1000) !== 0, 't')
  )
}

/** Owner name, or the uid when /etc/passwd has no name. */
export function owner(e: Pick<FileEntry, 'user' | 'uid'>): string {
  return e.user || String(e.uid)
}

const WEEK_MS = 7 * 24 * 3600 * 1000

/** "3 h ago" inside a week, else a short date: "12 Mar 2025". */
export function shortTime(iso: string, now = Date.now()): string {
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return '—'
  if (now - t < WEEK_MS) return relativeTime(iso, now)
  return new Date(t).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' })
}

export function fullTime(iso: string): string {
  const t = Date.parse(iso)
  return Number.isNaN(t) ? '' : new Date(t).toLocaleString()
}

export type SortKey = 'name' | 'size' | 'mtime'
export interface Sort {
  key: SortKey
  desc: boolean
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })

/** Folders first, then by the key; the name breaks ties. */
export function sortEntries(entries: readonly FileEntry[], sort: Sort): FileEntry[] {
  const dir = sort.desc ? -1 : 1
  return [...entries].sort((a, b) => {
    const da = isDirLike(a)
    const db = isDirLike(b)
    if (da !== db) return da ? -1 : 1
    let c = 0
    if (sort.key === 'size') c = a.size - b.size
    else if (sort.key === 'mtime') c = Date.parse(a.mtime) - Date.parse(b.mtime)
    if (c === 0) c = collator.compare(a.name, b.name)
    return c * dir
  })
}

export type PreviewKind = 'text' | 'image' | 'pdf' | 'unknown'

const IMAGE_TYPES: Record<string, string> = {
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  gif: 'image/gif',
  webp: 'image/webp',
  avif: 'image/avif',
  bmp: 'image/bmp',
  ico: 'image/x-icon',
  svg: 'image/svg+xml',
}

const TEXT_EXT = new Set(
  (
    'txt md markdown rst log csv tsv json jsonl ndjson yaml yml toml ini cfg conf env properties xml html htm css scss ' +
    'js mjs cjs jsx ts tsx go rs py rb php java kt kts c h cc cpp hpp cs swift m sh bash zsh fish ps1 bat sql lua pl r ' +
    'dockerfile makefile mk gradle lock gitignore gitattributes editorconfig service desktop tf hcl proto graphql vue svelte'
  ).split(' '),
)

function extension(name: string): string {
  const dot = name.lastIndexOf('.')
  return dot >= 0 ? name.slice(dot + 1).toLowerCase() : name.toLowerCase()
}

/** How a preview shows a file, from its name. "unknown" files are read and shown as text when they look like text. */
export function previewKind(name: string): PreviewKind {
  const ext = extension(name)
  if (ext in IMAGE_TYPES) return 'image'
  if (ext === 'pdf') return 'pdf'
  if (TEXT_EXT.has(ext)) return 'text'
  return 'unknown'
}

/** MIME type for a blob URL: an image or a PDF only shows with the right type. */
export function mimeType(name: string): string {
  const ext = extension(name)
  if (ext === 'pdf') return 'application/pdf'
  return IMAGE_TYPES[ext] ?? 'application/octet-stream'
}

/** Text has no NUL byte in its first 8 KiB. */
export function looksLikeText(bytes: Uint8Array): boolean {
  const n = Math.min(bytes.length, 8192)
  for (let i = 0; i < n; i++) if (bytes[i] === 0) return false
  return true
}
