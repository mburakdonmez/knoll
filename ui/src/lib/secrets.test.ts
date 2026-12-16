import { describe, expect, it } from 'vitest'
import type { NodeSummary, RelayInfo } from '../api/types'
import {
  bytesToValue,
  checkRows,
  checkUsePath,
  defaultEnvName,
  expiryState,
  exportSnippet,
  fileToValue,
  generateSecret,
  newRow,
  parseTags,
  refsFromRows,
  rowsFromRefs,
  secretsGate,
  secretVarName,
  valueSize,
  type SecretRow,
} from './secrets'

const row = (over: Partial<SecretRow>): SecretRow => ({ secret: 'db', version: 0, target: 'env', name: 'DB', ...over })

describe('secret values', () => {
  it('generates 32 random bytes as URL-safe base64 without padding', () => {
    const a = generateSecret()
    const b = generateSecret()
    expect(a).toMatch(/^[A-Za-z0-9_-]{43}$/)
    expect(a).not.toBe(b)
  })

  it('keeps UTF-8 text as text and sends other bytes as base64', () => {
    expect(bytesToValue(new TextEncoder().encode('héllo\n'))).toEqual({ value: 'héllo\n', encoding: 'text' })
    expect(bytesToValue(new Uint8Array([0x61, 0, 0x62]))).toEqual({ value: 'YQBi', encoding: 'base64' })
    expect(bytesToValue(new Uint8Array([0xff, 0xfe]))).toEqual({ value: '//4=', encoding: 'base64' })
  })

  it('reads a file and refuses one over 64 KB', async () => {
    expect(await fileToValue(new Blob(['key\n']))).toEqual({ value: 'key\n', encoding: 'text', size: 4 })
    await expect(fileToValue(new Blob([new Uint8Array(65 * 1024)]))).rejects.toThrow(/at most 64 KB/)
  })

  it('counts the bytes of text and base64 values', () => {
    expect(valueSize('é', 'text')).toBe(2)
    expect(valueSize('//4=', 'base64')).toBe(2)
    expect(valueSize('YQBi', 'base64')).toBe(3)
  })

  it('parses tags and refuses bad ones', () => {
    expect(parseTags(' prod, db  db ')).toEqual(['prod', 'db'])
    expect(() => parseTags('Prod!')).toThrow(/not a valid tag/)
  })
})

describe('expiry', () => {
  const now = Date.parse('2026-10-31T12:00:00Z')
  it('warns within 14 days and marks a past date', () => {
    expect(expiryState(undefined, now)).toBe('none')
    expect(expiryState('2026-12-31T00:00:00Z', now)).toBe('ok')
    expect(expiryState('2026-11-10T00:00:00Z', now)).toBe('soon')
    expect(expiryState('2026-10-30T00:00:00Z', now)).toBe('past')
  })
})

describe('den secret rows', () => {
  it('names the variable after the secret', () => {
    expect(defaultEnvName('db-password')).toBe('DB_PASSWORD')
    expect(defaultEnvName('1key')).toBe('S_1KEY')
    expect(defaultEnvName('knoll_token')).toBe('S_KNOLL_TOKEN')
    expect(newRow('api.key')).toEqual({ secret: 'api.key', version: 0, target: 'env', name: 'API_KEY' })
  })

  it('turns rows into refs and back', () => {
    const rows = [row({ secret: 'db', name: ' DB_PASSWORD ' }), row({ secret: 'tls', version: 3, target: 'file', name: 'tls.key' })]
    const refs = refsFromRows(rows)
    expect(refs).toEqual([
      { secret: 'db', env: 'DB_PASSWORD' },
      { secret: 'tls', version: 3, file: 'tls.key' },
    ])
    expect(rowsFromRefs(refs)).toEqual([row({ secret: 'db', name: 'DB_PASSWORD' }), row({ secret: 'tls', version: 3, target: 'file', name: 'tls.key' })])
  })

  it('checks the rows like the relay', () => {
    expect(checkRows([row({}), row({ secret: 'x', target: 'file', name: 'x.pem' })])).toBeNull()
    expect(checkRows([row({ secret: '' })])).toMatch(/Select a secret/)
    expect(checkRows([row({ name: '1A' })])).toMatch(/not a valid variable/)
    expect(checkRows([row({ name: 'KNOLL_X' })])).toMatch(/KNOLL_/)
    expect(checkRows([row({}), row({ secret: 'other' })])).toMatch(/two rows/)
    expect(checkRows([row({ target: 'file', name: 'a/b' })])).toMatch(/not a valid file/)
    expect(checkRows(Array.from({ length: 65 }, (_, i) => row({ name: `V${i}` })))).toMatch(/at most 64/)
  })
})

describe('secrets gate', () => {
  const node = (over: Partial<NodeSummary> = {}) => ({ via: 'relay' as const, team_id: 't1', version: '0.2.4', api_features: ['secrets'], ...over })
  const info = (over: Partial<RelayInfo> = {}) => ({ version: '0.2.4', api_features: ['secrets'], secrets: { enabled: true }, ...over })

  it('opens for a team node on a relay with secrets', () => {
    expect(secretsGate(node(), true, info())).toBeNull()
  })

  it('names why a den cannot get secrets', () => {
    expect(secretsGate(node({ via: 'local' }), true, info())?.reason).toBe('Secrets need a team on a relay.')
    expect(secretsGate(node(), false, info())?.reason).toBe('Secrets need a team on a relay.')
    expect(secretsGate(node({ version: '0.2.3', api_features: ['ports'] }), true, info())).toMatchObject({ needs: 'node' })
    expect(secretsGate(node(), true, info({ version: '0.2.3', api_features: ['upgrade'] }))).toMatchObject({ needs: 'relay' })
    expect(secretsGate(node(), true, info({ secrets: { enabled: false } }))?.reason).toMatch(/off on this relay/)
    expect(secretsGate(node(), true, info({ secrets: { enabled: false, locked: true } }))?.reason).toMatch(/locked on this relay/)
    expect(secretsGate(node(), true, info({ secrets: { enabled: false, health: 'locked' } }))?.reason).toMatch(/locked on this relay/)
  })

  it('infers the feature from the version of an older relay without a list', () => {
    expect(secretsGate(node(), true, { version: '0.2.2', api_features: undefined })).toMatchObject({ needs: 'relay' })
  })
})

describe('secret use helpers', () => {
  it('names the variable of the export snippet', () => {
    expect(secretVarName('db-password')).toBe('DB_PASSWORD')
    expect(secretVarName('1key.v2')).toBe('_1KEY_V2')
    expect(exportSnippet('db-password', '/tmp/knoll-secret-db-password')).toBe('export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)"')
  })

  it('accepts paths in /tmp, /home/knoll and /run/knoll/secrets only', () => {
    expect(checkUsePath('/tmp/x')).toBeNull()
    expect(checkUsePath('/home/knoll/.pgpass')).toBeNull()
    expect(checkUsePath('/run/knoll/secrets/db.key')).toBeNull()
    expect(checkUsePath('/run/knoll/secrets/a/b')).toMatch(/file name/)
    expect(checkUsePath('/etc/passwd')).toMatch(/Use a path in/)
    expect(checkUsePath('/tmp/../etc/passwd')).toMatch(/"\.\."/)
    expect(checkUsePath('tmp/x')).toMatch(/absolute/)
  })
})
