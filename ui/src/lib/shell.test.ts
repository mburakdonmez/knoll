import { describe, expect, it, vi } from 'vitest'
import { bootstrapShell, isMacDesktopApp, readShell, SHELL_KEY } from './shell'

function env(search: string, hash = '') {
  const replaceState = vi.fn()
  return {
    replaceState,
    env: { location: { hash, pathname: '/', search }, history: { state: null, replaceState }, session: sessionStorage },
  }
}

describe('bootstrapShell', () => {
  it('keeps the desktop shell and os, and removes them from the URL', () => {
    const { env: e, replaceState } = env('?shell=desktop&os=darwin&x=1', '#token=t')
    expect(bootstrapShell(e)).toEqual({ shell: 'desktop', os: 'darwin' })
    expect(replaceState).toHaveBeenCalledWith(null, '', '/?x=1#token=t')
    expect(isMacDesktopApp()).toBe(true)
  })

  it('remembers the shell after the URL is clean', () => {
    bootstrapShell(env('?shell=desktop&os=windows').env)
    const { env: e, replaceState } = env('')
    expect(bootstrapShell(e)).toEqual({ shell: 'desktop', os: 'windows' })
    expect(replaceState).not.toHaveBeenCalled()
    expect(isMacDesktopApp()).toBe(false)
  })

  it('treats a plain browser as no desktop app', () => {
    expect(bootstrapShell(env('').env)).toBeNull()
    expect(isMacDesktopApp()).toBe(false)
  })

  it('drops a stored shell for an unknown shell value', () => {
    bootstrapShell(env('?shell=desktop&os=darwin').env)
    expect(bootstrapShell(env('?shell=browser').env)).toBeNull()
    expect(readShell()).toBeNull()
  })

  it('ignores a corrupt stored value', () => {
    sessionStorage.setItem(SHELL_KEY, '{nope')
    expect(readShell()).toBeNull()
  })
})
