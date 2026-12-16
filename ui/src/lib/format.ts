const OS_NAMES: Record<string, string> = { darwin: 'macOS', linux: 'Linux', windows: 'Windows', freebsd: 'FreeBSD' }

export function osName(os: string): string {
  return OS_NAMES[os] ?? os
}

export function platform(os: string, arch: string): string {
  return [os && osName(os), arch].filter(Boolean).join(' · ') || 'unknown platform'
}

export function relativeTime(iso: string | undefined, now = Date.now()): string {
  if (!iso) return 'never'
  const t = Date.parse(iso)
  if (Number.isNaN(t) || t <= 0) return 'never'
  const s = Math.round((now - t) / 1000)
  if (s < 0) return 'just now'
  if (s < 45) return 'just now'
  if (s < 90) return '1 min ago'
  const m = Math.round(s / 60)
  if (m < 60) return `${m} min ago`
  const h = Math.round(m / 60)
  if (h < 24) return `${h} h ago`
  const d = Math.round(h / 24)
  return `${d} d ago`
}

/** A short age for a table cell: "now", "5m", "3h", "2d". Empty for no or a bad time. */
export function shortAge(iso: string | undefined, now = Date.now()): string {
  const t = iso ? Date.parse(iso) : NaN
  if (Number.isNaN(t) || t <= 0) return ''
  const m = Math.floor((now - t) / 60_000)
  if (m < 1) return 'now'
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h`
  return `${Math.floor(h / 24)}d`
}

/** Memory for a narrow cell: "512M", "4G", "1.5G". */
export function shortMemory(mb: number): string {
  return mb < 1024 ? `${mb}M` : `${Math.round((mb / 1024) * 10) / 10}G`
}

/** Up to two letters for an avatar: "Ana Lee" → "AL", "ops@x.org" → "OP". */
export function initials(name: string | undefined, email: string): string {
  const words = (name ?? '').trim().split(/\s+/).filter(Boolean)
  if (words.length > 1) return (words[0][0] + words[words.length - 1][0]).toUpperCase()
  return (words[0] ?? email.split('@')[0] ?? '').slice(0, 2).toUpperCase() || '?'
}

/** Memory as "512 MB" under 1 GB, else GB with at most one decimal: "1.5 GB". */
export function memory(mb: number): string {
  return mb < 1024 ? `${mb} MB` : `${Math.round((mb / 1024) * 10) / 10} GB`
}

export function cpus(n: number): string {
  return n === 1 ? '1 CPU' : `${n} CPUs`
}

/** Limits of a den: "2 CPUs, 4 GB". Zero is no limit (dens from before the defaults). */
export function denResources(r: { cpus?: number; memory_mb?: number }): string {
  if (!r.cpus && !r.memory_mb) return 'No limit'
  return `${r.cpus ? cpus(r.cpus) : 'no CPU limit'}, ${r.memory_mb ? memory(r.memory_mb) : 'no memory limit'}`
}

/** Den runtimes are shown as "isolation"; "runtime" in the UI means an engine. */
export function isolationName(runtime: string): string {
  if (runtime === 'runsc') return 'gVisor (runsc)'
  if (runtime === 'auto') return 'auto (gVisor when available)'
  return runtime
}

export function limit(n: number | undefined): string {
  return !n ? 'no limit' : String(n)
}

export function basename(path: string): string {
  const parts = path.split('/').filter(Boolean)
  return parts[parts.length - 1] || 'download'
}

export function bytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

export function saveBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 10_000)
}

/** "relay.example.org" from "https://relay.example.org/". */
export function relayHost(url: string): string {
  try {
    return new URL(url).host || url
  } catch {
    return url
  }
}

/** "home.example.org" from the profile name "sam@example.org@home.example.org" (email@relay host). */
export function profileHost(profile: string | undefined): string {
  if (!profile) return ''
  const at = profile.lastIndexOf('@')
  return at >= 0 ? profile.slice(at + 1) : profile
}

export function dateTime(iso: string | undefined): string {
  if (!iso) return '—'
  const t = Date.parse(iso)
  return Number.isNaN(t) ? '—' : new Date(t).toLocaleString()
}

/** Normalizes "abcd efgh" or "ABCDEFGH" to "ABCD-EFGH". */
export function normalizeUserCode(raw: string): string {
  const s = raw.toUpperCase().replace(/[^A-Z0-9]/g, '')
  return s.length === 8 ? `${s.slice(0, 4)}-${s.slice(4)}` : raw.trim().toUpperCase()
}

/** "1 user", "3 users". */
export function count(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`
}
