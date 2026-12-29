import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den } from '../../api/types'
import { AppContext } from '../../app-context'
import { reconnectDelay } from '../../lib/displayPrefs'
import { accept, stubMicrophone } from '../../test/microphone'
import { FakeSocket, lastSocket, stubSound } from '../../test/sound'
import { MicrophoneProvider } from './MicrophoneProvider'
import { VncViewer } from './VncViewer'

class FakeRFB extends EventTarget {
  static all: FakeRFB[] = []
  scaleViewport = false
  viewOnly = false
  background = ''
  pasted: string[] = []
  constructor() {
    super()
    FakeRFB.all.push(this)
  }
  sendCredentials() {}
  sendCtrlAltDel() {}
  disconnect() {}
  clipboardPasteFrom(text: string) {
    this.pasted.push(text)
  }
  emit(type: string, detail: unknown = {}) {
    this.dispatchEvent(new CustomEvent(type, { detail }))
  }
}

vi.mock('@novnc/novnc', () => ({ default: FakeRFB }))

const den: Den = {
  id: 'b1',
  name: 'dev',
  node_id: 'n1',
  kind: 'desktop',
  engine: 'docker',
  isolation: 'runc',
  image: 'knoll/desktop:7',
  state: 'running',
  resources: {},
  display: { width: 1280, height: 800 },
  created_at: '2026-10-30T10:00:00Z',
}

function renderViewer(b: Den = den, props: { popout?: boolean; forceViewOnly?: boolean; onSecrets?: () => void } = {}) {
  const client = new ApiClient({ getToken: () => 't' })
  const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  return render(
    <AppContext.Provider value={state}>
      <MicrophoneProvider nodeId="n1" den={b} popout={props.popout}>
        <VncViewer nodeId="n1" den={b} {...props} />
      </MicrophoneProvider>
    </AppContext.Provider>,
  )
}

const last = () => FakeRFB.all[FakeRFB.all.length - 1]
const connected = async () => {
  await waitFor(() => expect(FakeRFB.all.length).toBeGreaterThan(0))
  act(() => last().emit('connect'))
  await screen.findByText('Connected to dev')
}

beforeEach(() => {
  FakeRFB.all = []
  localStorage.clear()
  sessionStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('VncViewer', () => {
  it('has a key button for secrets only when the page gives one', async () => {
    const onSecrets = vi.fn()
    const { unmount } = renderViewer(den, { onSecrets })
    fireEvent.click(await screen.findByRole('button', { name: 'Use a secret' }))
    expect(onSecrets).toHaveBeenCalledTimes(1)
    unmount()
    renderViewer()
    await screen.findByRole('toolbar', { name: 'Display controls' })
    expect(screen.queryByRole('button', { name: 'Use a secret' })).toBeNull()
  })

  it('shows the toggles as switches and remembers them', async () => {
    renderViewer()
    await connected()
    for (const [name, on] of [
      ['Scale to fit', true],
      ['View only', false],
      ['Sync clipboard', false],
      ['Auto-reconnect', true],
    ] as const) {
      expect((screen.getByRole('switch', { name }) as HTMLInputElement).checked).toBe(on)
    }
    expect(screen.queryByRole('button', { name: /full screen/i })).toBeNull()
    fireEvent.click(screen.getByRole('switch', { name: 'View only' }))
    expect(last().viewOnly).toBe(true)
    expect(JSON.parse(localStorage.getItem('knoll.display')!)).toMatchObject({ viewOnly: true, autoReconnect: true })
  })

  it('moves the toggles into the menu on a narrow toolbar', async () => {
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(private cb: ResizeObserverCallback) {}
        observe() {
          this.cb([{ contentRect: { width: 500 } } as ResizeObserverEntry], this as unknown as ResizeObserver)
        }
        disconnect() {}
      },
    )
    renderViewer()
    await connected()
    const toolbar = screen.getByRole('toolbar', { name: 'Display controls' })
    const sw = screen.getByRole('switch', { name: 'Sync clipboard', hidden: true })
    expect(sw.closest('.vnc-menu')).toBeTruthy()
    expect(toolbar.contains(sw)).toBe(true)
  })

  it('reconnects with a growing wait and stops on Cancel', async () => {
    renderViewer()
    await connected()
    vi.useFakeTimers()
    act(() => last().emit('disconnect', { clean: false }))
    expect(screen.getByText('Reconnecting… (attempt 1)')).toBeTruthy()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })
    expect(FakeRFB.all).toHaveLength(2)
    act(() => last().emit('disconnect', { clean: false }))
    expect(screen.getByText('Reconnecting… (attempt 2)')).toBeTruthy()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500)
    })
    expect(FakeRFB.all).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000)
    })
    expect(FakeRFB.all).toHaveLength(2)
    expect(screen.getByRole('button', { name: 'Reconnect' })).toBeTruthy()
  })

  it('does not reconnect after a refused password', async () => {
    renderViewer()
    await connected()
    vi.useFakeTimers()
    act(() => {
      last().emit('securityfailure', { reason: 'bad' })
      last().emit('disconnect', { clean: true })
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000)
    })
    expect(FakeRFB.all).toHaveLength(1)
    expect(screen.getByText('The display refused the password: bad')).toBeTruthy()
  })

  it('waits 1 s, then doubles up to 30 s', () => {
    expect([1, 2, 3, 4, 5, 6, 9].map(reconnectDelay)).toEqual([1000, 2000, 4000, 8000, 16000, 30000, 30000])
  })

  it('syncs the clipboard both ways, and not into the den in View only', async () => {
    const clip = { text: 'from mac', readText: vi.fn(async () => clip.text), writeText: vi.fn(async (t: string) => void (clip.text = t)) }
    vi.stubGlobal('navigator', { ...navigator, userAgent: navigator.userAgent, clipboard: clip })
    renderViewer()
    await connected()
    fireEvent.click(screen.getByRole('switch', { name: 'Sync clipboard' }))
    act(() => last().emit('clipboard', { text: 'from den' }))
    await waitFor(() => expect(clip.writeText).toHaveBeenCalledWith('from den'))

    clip.text = 'new on mac'
    act(() => void window.dispatchEvent(new Event('focus')))
    await waitFor(() => expect(last().pasted).toEqual(['new on mac']))
    act(() => void window.dispatchEvent(new Event('focus')))
    await waitFor(() => expect(clip.readText).toHaveBeenCalledTimes(2))
    expect(last().pasted).toEqual(['new on mac'])

    fireEvent.click(screen.getByRole('switch', { name: 'View only' }))
    clip.text = 'blocked'
    act(() => void window.dispatchEvent(new Event('focus')))
    act(() => last().emit('clipboard', { text: 'still out' }))
    await waitFor(() => expect(clip.writeText).toHaveBeenCalledWith('still out'))
    expect(last().pasted).toEqual(['new on mac'])
  })

  it('shows a hint when the browser blocks the clipboard', async () => {
    vi.stubGlobal('navigator', { ...navigator, userAgent: navigator.userAgent, clipboard: { readText: vi.fn(async () => Promise.reject(new Error('denied'))), writeText: vi.fn() } })
    renderViewer()
    await connected()
    fireEvent.click(screen.getByRole('switch', { name: 'Sync clipboard' }))
    act(() => void window.dispatchEvent(new Event('focus')))
    expect(await screen.findByText(/The browser blocks the clipboard/)).toBeTruthy()
  })

  it('shows a placeholder while the screen is popped out, and Bring back closes the window', async () => {
    const path = '/dens/n1/b1/screen'
    localStorage.setItem(`knoll.screen:${path}`, String(Date.now()))
    renderViewer()
    expect(await screen.findByText('Shown in a separate window.')).toBeTruthy()
    expect(FakeRFB.all).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Bring back' }))
    expect(localStorage.getItem(`knoll.screen-close:${path}`)).toBeTruthy()
    await waitFor(() => expect(FakeRFB.all).toHaveLength(1))
  })

  it('Pop out opens a pop-up window on the screen route', async () => {
    const open = vi.fn(() => ({}) as Window)
    vi.stubGlobal('open', open)
    renderViewer()
    await connected()
    fireEvent.click(screen.getByRole('button', { name: 'Pop out' }))
    await screen.findByText('Shown in a separate window.')
    expect(open).toHaveBeenCalledWith('/dens/n1/b1/screen', 'knoll-screen-b1', 'popup,width=1280,height=800')
  })

  it.each([false, true])('keeps the display when the sound fails (pop-out: %s)', async (popout) => {
    stubSound()
    renderViewer(den, { popout })
    await connected()
    fireEvent.click(await screen.findByRole('button', { name: 'Sound' }))
    await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
    act(() => lastSocket().end(4010))
    expect(screen.getByText('This den has no sound server.')).toBeTruthy()
    expect(screen.getByText('Connected to dev')).toBeTruthy()
    expect(FakeRFB.all).toHaveLength(1)
  })

  it.each<[string, boolean, () => void]>([
    ['View only', false, () => fireEvent.click(screen.getByRole('switch', { name: 'View only' }))],
    ['View only', true, () => fireEvent.click(screen.getByRole('switch', { name: 'View only' }))],
    ['Pop out', false, () => fireEvent.click(screen.getByRole('button', { name: 'Pop out' }))],
  ])('turns the microphone off at %s (in the pop-out window: %s)', async (_, popout, act_) => {
    const computer = stubMicrophone([{ id: 'a1', label: 'Built-in' }])
    vi.stubGlobal('open', () => ({}) as Window)
    renderViewer(den, { popout })
    await connected()
    const start = screen.getByRole<HTMLButtonElement>('button', { name: 'Turn on the microphone', hidden: true })
    await waitFor(() => expect(start.disabled).toBe(false))
    fireEvent.click(start)
    await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
    act(() => accept())
    await screen.findByText('Microphone on')
    act_()
    await waitFor(() => expect(screen.queryByText('Microphone on')).toBeNull())
    expect(computer.open()).toEqual([])
    expect(lastSocket().closed).toBe(true)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('has no Pop out in the pop-out window', async () => {
    renderViewer(den, { popout: true })
    await connected()
    expect(screen.queryByRole('button', { name: 'Pop out' })).toBeNull()
  })
})
