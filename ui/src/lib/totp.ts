// TOTP secrets: the browser reads an otpauth://totp/ URI or a base32 seed
// with the same rules as the relay (internal/totp), for the preview of the
// editor. The relay checks the value again.

import type { TOTPInfo } from '../api/types.ts'

/** Seed limits in bytes (internal/totp MinSeed and MaxSeed). */
const MIN_SEED = 10
const MAX_SEED = 512
/** Characters of the issuer and of the account. */
const MAX_LABEL = 200
/** Seconds (model.TOTPMaxPeriod). */
export const TOTP_MAX_PERIOD = 300

const B32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

/** A parsed TOTP value: the public part and the number of seed bytes. Never the seed. */
export interface ParsedTOTP extends TOTPInfo {
  seedBytes: number
  /** The value is an otpauth URI, not a bare seed. */
  uri: boolean
}

/** Reads an otpauth://totp/ URI or a base32 seed. Throws an Error with the relay's text. */
export function parseTOTP(value: string): ParsedTOTP {
  value = value.trim()
  const k: ParsedTOTP = { algorithm: 'SHA1', digits: 6, period: 30, seedBytes: 0, uri: false }
  if (!value) throw new Error('the value is empty: give an otpauth://totp/ URI or a base32 seed')
  const sep = value.indexOf('://')
  if (sep < 0 || value.slice(0, sep).toLowerCase() !== 'otpauth') {
    k.seedBytes = decodeSeed(value).length
    return k
  }
  k.uri = true
  const rest = value.slice(sep + 3)
  const hostEnd = rest.search(/[/?#]/)
  const host = (hostEnd < 0 ? rest : rest.slice(0, hostEnd)).toLowerCase()
  if (host === 'hotp') throw new Error('HOTP (otpauth://hotp/) is not supported: give a TOTP URI (otpauth://totp/)')
  if (host !== 'totp') throw new Error('the URI must start with otpauth://totp/')
  const tail = (hostEnd < 0 ? '' : rest.slice(hostEnd)).replace(/#.*$/, '')
  const q = tail.indexOf('?')
  const path = q < 0 ? tail : tail.slice(0, q)
  const query = parseQuery(q < 0 ? '' : tail.slice(q + 1))
  const [issuer, account] = splitLabel(path)
  k.issuer = issuer
  k.account = account
  for (const s of [issuer, account]) {
    // eslint-disable-next-line no-control-regex
    if ([...s].length > MAX_LABEL || /[\u0000-\u001f\u007f-\u009f]/.test(s))
      throw new Error(`the issuer and the account have at most ${MAX_LABEL} characters, without control characters`)
  }
  const alg = query.get('algorithm')
  if (alg) {
    const a = alg.toUpperCase()
    if (a !== 'SHA1' && a !== 'SHA256' && a !== 'SHA512') throw new Error('algorithm must be SHA1, SHA256 or SHA512')
    k.algorithm = a
  }
  const digits = query.get('digits')
  if (digits) {
    k.digits = wholeNumber(digits)
    if (k.digits !== 6 && k.digits !== 8) throw new Error('digits must be 6 or 8')
  }
  const period = query.get('period')
  if (period) {
    k.period = wholeNumber(period)
    if (!(k.period >= 1 && k.period <= TOTP_MAX_PERIOD)) throw new Error(`period must be 1 to ${TOTP_MAX_PERIOD} seconds`)
  }
  const secret = query.get('secret')
  if (!secret?.trim()) throw new Error('the otpauth URI has no secret parameter')
  k.seedBytes = decodeSeed(secret).length
  return k
}

/** Like strconv.Atoi: an optional sign and digits, else NaN. */
function wholeNumber(s: string): number {
  return /^[+-]?\d+$/.test(s) ? Number(s) : NaN
}

/** The first value of each key, like url.ParseQuery and Get. */
function parseQuery(raw: string): Map<string, string> {
  const out = new Map<string, string>()
  for (const part of raw.split('&')) {
    if (!part) continue
    const eq = part.indexOf('=')
    const dec = (s: string) => {
      try {
        return decodeURIComponent(s.replace(/\+/g, ' '))
      } catch {
        throw new Error('the query of the otpauth URI does not parse')
      }
    }
    const key = dec(eq < 0 ? part : part.slice(0, eq))
    if (!out.has(key)) out.set(key, dec(eq < 0 ? '' : part.slice(eq + 1)))
  }
  return out
}

/** "issuer:account" or "account" of a raw path. The separator is a literal colon, else the first %3A. */
function splitLabel(raw: string): [string, string] {
  raw = raw.replace(/^\//, '')
  let issuer = ''
  let account = raw
  const colon = raw.indexOf(':')
  const escaped = raw.toUpperCase().indexOf('%3A')
  if (colon >= 0) [issuer, account] = [raw.slice(0, colon), raw.slice(colon + 1)]
  else if (escaped >= 0) [issuer, account] = [raw.slice(0, escaped), raw.slice(escaped + 3)]
  try {
    return [decodeURIComponent(issuer).trim(), decodeURIComponent(account).trim()]
  } catch {
    throw new Error('the label of the otpauth URI is not valid URL encoding')
  }
}

/** Base32 without padding. Lower case, blanks, dashes and padding are accepted. */
export function decodeSeed(s: string): Uint8Array {
  s = s.replace(/[ \-\t\n\r]/g, '').toUpperCase().replace(/=+$/, '')
  if (!s) throw new Error('the seed is empty')
  const bad = new Error('the seed is not valid base32 (the letters A-Z and the digits 2-7)')
  // A base32 group of 8 characters cannot end after 1, 3 or 6 of them.
  if ([1, 3, 6].includes(s.length % 8)) throw bad
  const out = new Uint8Array(Math.floor((s.length * 5) / 8))
  let bits = 0
  let acc = 0
  let n = 0
  for (const c of s) {
    const v = B32.indexOf(c)
    if (v < 0) throw bad
    acc = (acc << 5) | v
    bits += 5
    if (bits >= 8) {
      bits -= 8
      out[n++] = (acc >> bits) & 0xff
    }
  }
  if (out.length < MIN_SEED) throw new Error(`the seed is too short: a TOTP seed has at least ${MIN_SEED} bytes (16 base32 characters)`)
  if (out.length > MAX_SEED) throw new Error(`the seed is too long: at most ${MAX_SEED} bytes`)
  return out
}

/** "123456" → "123 456", "12345678" → "1234 5678". */
export function groupCode(code: string): string {
  const half = Math.ceil(code.length / 2)
  return code.length >= 6 ? `${code.slice(0, half)} ${code.slice(half)}` : code
}

/** "GitHub · ann@x.org", "GitHub", "ann@x.org" or "". */
export function totpLabel(t: Pick<TOTPInfo, 'issuer' | 'account'> | undefined): string {
  return [t?.issuer, t?.account].filter(Boolean).join(' · ')
}
