import { describe, expect, it } from 'vitest'
import { decodeSeed, groupCode, parseTOTP, totpLabel } from './totp'

describe('parseTOTP', () => {
  it('reads an otpauth URI with its label, issuer and parameters', () => {
    const p = parseTOTP('otpauth://totp/GitHub:ops%40acme.dev?secret=JBSWY3DPEHPK3PXP&issuer=GitHub&algorithm=sha256&digits=8&period=60')
    expect(p).toEqual({ issuer: 'GitHub', account: 'ops@acme.dev', algorithm: 'SHA256', digits: 8, period: 60, seedBytes: 10, uri: true })
  })

  it('uses the defaults and a %3A label separator', () => {
    const p = parseTOTP(' OTPAUTH://TOTP/Acme%3Aann?secret=jbswy3dpehpk3pxp ')
    expect(p).toMatchObject({ issuer: 'Acme', account: 'ann', algorithm: 'SHA1', digits: 6, period: 30 })
  })

  it('reads a bare base32 seed with blanks, dashes, padding and lower case', () => {
    expect(parseTOTP('jbsw y3dp-ehpk 3pxp====')).toEqual({ algorithm: 'SHA1', digits: 6, period: 30, seedBytes: 10, uri: false })
  })

  it.each([
    ['', 'the value is empty'],
    ['JBSWY3DPEHPK3PX1', 'not valid base32'],
    ['JBSWY3DP', 'too short'],
    ['otpauth://hotp/x?secret=JBSWY3DPEHPK3PXP', 'HOTP'],
    ['otpauth://totp/x', 'no secret parameter'],
    ['otpauth://totp/x?secret=JBSWY3DPEHPK3PXP&digits=7', 'digits must be 6 or 8'],
    ['otpauth://totp/x?secret=JBSWY3DPEHPK3PXP&period=301', 'period must be 1 to 300'],
    ['otpauth://totp/x?secret=JBSWY3DPEHPK3PXP&algorithm=MD5', 'algorithm must be SHA1, SHA256 or SHA512'],
    ['otpauth://totp/a%zz?secret=JBSWY3DPEHPK3PXP', 'label'],
    ['otpauth://other/x?secret=JBSWY3DPEHPK3PXP', 'otpauth://totp/'],
  ])('refuses %j', (value, text) => {
    expect(() => parseTOTP(value)).toThrow(text)
  })
})

describe('decodeSeed', () => {
  it('decodes RFC 4648 base32', () => {
    expect(new TextDecoder().decode(decodeSeed('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ'))).toBe('12345678901234567890')
  })
  it('refuses a length that base32 cannot have', () => {
    expect(() => decodeSeed('GEZDGNBVGY3TQOJQG')).toThrow('not valid base32')
  })
})

describe('code helpers', () => {
  it('groups a code 3+3 or 4+4', () => {
    expect(groupCode('123456')).toBe('123 456')
    expect(groupCode('12345678')).toBe('1234 5678')
  })
  it('joins issuer and account', () => {
    expect(totpLabel({ issuer: 'GitHub', account: 'ann' })).toBe('GitHub · ann')
    expect(totpLabel({ account: 'ann' })).toBe('ann')
    expect(totpLabel(undefined)).toBe('')
  })
})
