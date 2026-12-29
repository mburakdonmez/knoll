import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { Den } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch } from '../test/helpers'
import { accept, say, stubMicrophone } from '../test/microphone'
import { FakeSocket, lastSocket } from '../test/sound'
import DenPage from './DenPage'
import ScreenPage from './ScreenPage'

class FakeRFB extends EventTarget {
  disconnect() {}
}
vi.mock('@novnc/novnc', () => ({ default: FakeRFB }))

const DEN = '/api/v1/nodes/n1/api/v1/dens/b1'
const den = (over: Partial<Den> = {}) =>
  ({ id: 'b1', name: 'dev', node_id: 'n1', kind: 'desktop', engine: 'docker', isolation: 'runc', image: 'x', state: 'running', resources: {}, created_at: '2026-10-30T10:00:00Z', ...over }) as Den

/** The answer of the node for the den. */
let answer: () => Response
let asked = 0

/** The microphone is on, in the page of the den or in the pop-out window. */
async function speak(Page: typeof DenPage) {
  const computer = stubMicrophone([{ id: 'a1', label: 'Built-in' }])
  mockFetch({
    [`GET ${DEN}`]: () => (asked++, answer()),
    [`POST ${DEN}/stop`]: () => json(200, den({ state: 'stopped' })),
    'GET /api/v1/nodes': () => json(200, [{ id: 'n1', ref: 'n1', name: 'studio', local: true, online: true, via: 'local', api_features: ['audio', 'microphone'] }]),
  })
  const app = { client: new ApiClient({ getToken: () => 't' }), me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  const { unmount } = render(
    <AppContext.Provider value={app}>
      <Page nodeRef="n1" denId="b1" />
    </AppContext.Provider>,
  )
  const start = await screen.findByRole<HTMLButtonElement>('button', { name: 'Turn on the microphone', hidden: true })
  await waitFor(() => expect(start.disabled).toBe(false))
  fireEvent.click(start)
  await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
  act(() => accept())
  await screen.findByText('Microphone on')
  return { computer, unmount }
}

/** Some seconds of a person who speaks. */
const time = async (seconds: number) => {
  for (let i = 0; i < seconds; i++) {
    act(() => {
      if (!lastSocket().closed) {
        say(20)
        lastSocket().heartbeat()
      }
    })
    await act(() => vi.advanceTimersByTimeAsync(1000))
  }
}
const why = () => document.querySelector('.mic-sign[role="alert"]')?.textContent

describe.each([
  ['the page of the den', DenPage],
  ['the pop-out window', ScreenPage as typeof DenPage],
])('the microphone in %s', (_, Page) => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    answer = () => json(200, den())
  })
  afterEach(() => {
    delete (document as { hidden?: boolean }).hidden
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const refuse = (status: number) => () => json(status, { error: { code: 'forbidden', message: 'no' } })
  it.each<[string, () => Response, RegExp]>([
    ['the user loses use', () => json(200, den({ allowed: ['view'] })), /permission "use" on this den any more/],
    ['the session ends', refuse(401), /no access to it any more/],
    ['the user loses the den', refuse(403), /no access to it any more/],
    ['the den is gone', refuse(404), /no access to it any more/],
    ['the den stops', () => json(200, den({ state: 'stopped' })), /The den stopped/],
  ])('ends and says why when %s, also while the page is hidden', async (_, next, text) => {
    for (const hidden of [false, true]) {
      answer = () => json(200, den())
      const { computer, unmount } = await speak(Page)
      Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })
      answer = next
      await time(7)
      expect(computer.open()).toEqual([])
      expect(lastSocket().closed).toBe(true)
      expect(why()).toMatch(text)
      // The message stays when the page sees the change too.
      Object.defineProperty(document, 'hidden', { configurable: true, get: () => false })
      act(() => void document.dispatchEvent(new Event('visibilitychange')))
      await time(6)
      expect(why()).toMatch(text)
      unmount()
    }
  })

  it('ends when the user loses use in a hidden page whose timers do not run', async () => {
    const { computer } = await speak(Page)
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
    answer = () => json(200, den({ allowed: ['view'] }))
    for (let i = 0; i < 7; i++) {
      vi.setSystemTime(Date.now() + 1000) // no timer runs
      act(() => {
        if (lastSocket().closed) return
        lastSocket().heartbeat()
        say(20)
      })
    }
    await waitFor(() => expect(computer.open()).toEqual([]))
    expect(why()).toMatch(/permission "use" on this den any more/)
  })

  it('goes on after an error that says nothing about the rights, and asks for nothing after its end', async () => {
    const { computer } = await speak(Page)
    answer = refuse(503)
    await time(12)
    expect(computer.open()).toEqual(['Built-in'])
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
    fireEvent.click(screen.getByRole('button', { name: 'Turn off' }))
    asked = 0
    await time(12)
    expect(asked).toBe(0)
  })
})

describe('a stop on the page of the den', () => {
  afterEach(() => vi.unstubAllGlobals())
  it('ends the microphone and says why, although the display goes away', async () => {
    answer = () => json(200, den())
    const { computer } = await speak(DenPage)
    answer = () => json(200, den({ state: 'stopped' }))
    fireEvent.click(within(document.querySelector<HTMLElement>('.den-actions')!).getByRole('button', { name: 'Stop' }))
    await waitFor(() => expect(computer.open()).toEqual([]))
    await screen.findByText('Start the den to use the display view.')
    expect(why()).toContain('The den stopped.')
  })
})
