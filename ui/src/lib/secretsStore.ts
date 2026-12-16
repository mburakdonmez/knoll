import type { SecretsBackup, SecretsStoreOption } from '../api/types'

/** The shortest passphrase that the relay takes for the file store and for backups. */
export const MIN_PASSPHRASE = 12

export type PassphraseStrength = 'too short' | 'weak' | 'fair' | 'strong'

/** A simple hint by length and character classes (lower, upper, digits, other). It is not a guarantee. */
export function passphraseStrength(p: string): PassphraseStrength {
  if (p.length < MIN_PASSPHRASE) return 'too short'
  const classes = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^A-Za-z0-9]/].filter((re) => re.test(p)).length
  if (p.length >= 20 || (p.length >= 16 && classes >= 3)) return 'strong'
  if (p.length >= 16 || classes >= 3) return 'fair'
  return 'weak'
}

/** Why a new passphrase typed twice cannot be used, or null when it can. */
export function passphraseProblem(p: string, repeat: string): string | null {
  if (p.length < MIN_PASSPHRASE) return `Use ${MIN_PASSPHRASE} or more characters.`
  if (p !== repeat) return 'The two passphrases are not the same.'
  return null
}

/** "knoll-secrets-relay.example.org-2026-11-01.backup". */
export function backupFileName(relay: string, at = new Date()): string {
  const name = relay.replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '') || 'relay'
  const pad = (n: number) => String(n).padStart(2, '0')
  return `knoll-secrets-${name}-${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}.backup`
}

/** Reads a backup file; throws an Error with a plain sentence when it is not a Knoll secrets backup. */
export function parseBackup(text: string): SecretsBackup {
  let v: unknown
  try {
    v = JSON.parse(text)
  } catch {
    throw new Error('The file is not a Knoll secrets backup: it is not JSON.')
  }
  const b = v as Partial<SecretsBackup> | null
  if (!b || typeof b !== 'object' || typeof b.format !== 'string' || !b.format.startsWith('knoll-secrets-backup-'))
    throw new Error('The file is not a Knoll secrets backup.')
  return b as SecretsBackup
}

/** "auto (picks file)" for auto, else the kind. */
export function storeLabel(o: SecretsStoreOption): string {
  return o.kind === 'auto' && o.picks ? `auto (picks ${o.picks})` : o.kind
}
