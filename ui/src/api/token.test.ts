import { describe, expect, it, vi } from 'vitest'
import {
  bootstrapToken,
  clearSessionToken,
  currentToken,
  LOCAL_TOKEN_KEY,
  saveSessionToken,
  SESSION_TOKEN_KEY,
} from './token'

function env(hash: string, pathname = '/nodes/n1', search = '?x=1') {
  const replaceState = vi.fn()
  return {
    replaceState,
    env: { location: { hash, pathname, search }, history: { state: { s: 1 }, replaceState }, session: sessionStorage },
  }
}

describe('bootstrapToken', () => {
  it('stores the fragment token and removes the fragment', () => {
    const { env: e, replaceState } = env('#token=abc123')
    expect(bootstrapToken(e)).toBe('abc123')
    expect(sessionStorage.getItem(LOCAL_TOKEN_KEY)).toBe('abc123')
    expect(replaceState).toHaveBeenCalledWith({ s: 1 }, '', '/nodes/n1?x=1')
  })

  it('keeps other fragment parameters', () => {
    const { env: e, replaceState } = env('#tab=files&token=t1')
    expect(bootstrapToken(e)).toBe('t1')
    expect(replaceState).toHaveBeenCalledWith({ s: 1 }, '', '/nodes/n1?x=1#tab=files')
  })

  it('keeps the section of the page', () => {
    const { env: e, replaceState } = env('#shared-with&token=t1', '/settings', '')
    expect(bootstrapToken(e)).toBe('t1')
    expect(replaceState).toHaveBeenCalledWith({ s: 1 }, '', '/settings#shared-with')
  })

  it('does nothing without a token in the fragment', () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'old')
    const { env: e, replaceState } = env('#section')
    expect(bootstrapToken(e)).toBeNull()
    expect(replaceState).not.toHaveBeenCalled()
    expect(sessionStorage.getItem(LOCAL_TOKEN_KEY)).toBe('old')
  })

  it('clears an empty token from the URL but keeps the stored one', () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'old')
    const { env: e, replaceState } = env('#token=')
    expect(bootstrapToken(e)).toBeNull()
    expect(replaceState).toHaveBeenCalledWith({ s: 1 }, '', '/nodes/n1?x=1')
    expect(sessionStorage.getItem(LOCAL_TOKEN_KEY)).toBe('old')
  })

  it('replaces an older stored token', () => {
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'old')
    bootstrapToken(env('#token=new').env)
    expect(sessionStorage.getItem(LOCAL_TOKEN_KEY)).toBe('new')
  })
})

describe('currentToken', () => {
  it('prefers the local token over the relay session', () => {
    saveSessionToken('session')
    expect(currentToken()).toBe('session')
    sessionStorage.setItem(LOCAL_TOKEN_KEY, 'local')
    expect(currentToken()).toBe('local')
  })

  it('returns null after the session is cleared', () => {
    saveSessionToken('session')
    clearSessionToken()
    expect(localStorage.getItem(SESSION_TOKEN_KEY)).toBeNull()
    expect(currentToken()).toBeNull()
  })
})
