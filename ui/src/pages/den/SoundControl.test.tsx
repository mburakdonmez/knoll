import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, NodeSummary, RelayInfo } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch } from '../../test/helpers'
import { FakeAudio, FakeAudioContext, FakeSocket, lastContext, lastSocket, stubDevices, stubElementSound, stubSound } from '../../test/sound'
import { SoundControl } from './SoundControl'

const den = { id: 'b1', name: 'dev', node_id: 'n1', kind: 'desktop', state: 'running' } as Den
const node = { id: 'n1', name: 'studio', local: true, online: true, via: 'local', version: '0.3.3', api_features: ['audio'] } as unknown as NodeSummary

function renderControl({ n = node, relayInfo = null, narrow = false, state = 'running' }: { n?: Partial<NodeSummary>; relayInfo?: Partial<RelayInfo> | null; narrow?: boolean; state?: Den['state'] } = {}) {
  mockFetch({ 'GET /api/v1/nodes': () => json(200, [n]) })
  const client = new ApiClient({ getToken: () => 't' })
  const app = {
    client,
    me: { context: relayInfo ? ('relay' as const) : ('local' as const), version: 'test' },
    reloadMe: async () => {},
    signOut: async () => {},
    relay: null,
    relayInfo: relayInfo as RelayInfo | null,
    switchTeam: async () => {},
  }
  return render(
    <AppContext.Provider value={app}>
      <SoundControl nodeId="n1" den={{ ...den, state }} narrow={narrow} />
    </AppContext.Provider>,
  )
}

const button = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Sound' })
const turnOn = async () => {
  await waitFor(() => expect(button().disabled).toBe(false))
  fireEvent.click(button())
  await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
}

beforeEach(() => stubSound())
afterEach(() => vi.unstubAllGlobals())

describe('SoundControl', () => {
  it('is off at the first visit, and remembers on and the volume', async () => {
    const { unmount } = renderControl()
    await waitFor(() => expect(button().disabled).toBe(false))
    expect(button().getAttribute('aria-pressed')).toBe('false')
    expect(FakeAudioContext.all).toHaveLength(0)
    await turnOn()
    expect(lastSocket().url).toContain('/api/v1/nodes/n1/api/v1/dens/b1/audio/speaker?codec=pcm&token=t')
    act(() => lastSocket().header())
    expect(screen.getByText('The sound is on.')).toBeTruthy()
    fireEvent.change(screen.getByRole('slider', { name: 'Volume', hidden: true }), { target: { value: '30' } })
    expect(lastContext().gains[0].gain.value).toBe(0.3)
    unmount()
    expect(FakeSocket.all[0].closed).toBe(true)

    renderControl()
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
    expect(lastContext().gains[0].gain.value).toBe(0.3)
    fireEvent.click(button())
    expect(lastSocket().closed).toBe(true)
    expect(screen.getByText('The sound is off.')).toBeTruthy()
  })

  it('opens the way for a den without a sound server, and tries again', async () => {
    renderControl()
    await turnOn()
    act(() => lastSocket().end(4010))
    expect(screen.getByText('This den has no sound server.').closest('details')!.open).toBe(true)
    expect(screen.getByLabelText('Command').textContent).toContain('apt-get install -y --no-install-recommends pulseaudio')
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
    act(() => lastSocket().end(4011))
    expect(screen.getByText('Too many people listen to this den now.')).toBeTruthy()
    expect(screen.queryByLabelText('Command')).toBeNull()
  })

  it('shows the way to a clone for a den without a sound port', async () => {
    renderControl()
    await turnOn()
    act(() => lastSocket().end(4013))
    expect(screen.getByText('Knoll cannot reach the sound of this den.').closest('details')!.open).toBe(true)
    expect(screen.getByLabelText('Command').textContent).toBe('knoll den clone dev')
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
    act(() => lastSocket().end(4014))
    expect(screen.getByText(/Another program in the den uses the TCP port 14713/)).toBeTruthy()
    expect(screen.queryByLabelText('Command')).toBeNull()
  })

  it('opens the menu one time for each click on Sound, and not after each automatic try', async () => {
    vi.useFakeTimers()
    try {
      const after = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)))
      const { container } = renderControl()
      const menu = () => container.querySelector<HTMLDetailsElement>('.sound-menu')!.open
      FakeSocket.opens = true // the den never answers
      await after(0)
      fireEvent.click(button())
      await after(45_000)
      expect(screen.getByText(/The den gives no answer/)).toBeTruthy()
      expect(menu()).toBe(true)
      fireEvent.mouseDown(document.body)
      expect(menu()).toBe(false)
      const seen = new Set<boolean>()
      for (let i = 0; i < 40; i++) {
        await after(10_000)
        seen.add(menu())
      }
      expect(FakeSocket.all.length).toBeGreaterThan(2)
      expect([...seen]).toEqual([false])
      fireEvent.click(button()) // off
      fireEvent.click(button()) // on
      await after(45_000)
      expect(menu()).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps the menu closed when the sound works again after a problem', async () => {
    const { container } = renderControl()
    const menu = () => container.querySelector<HTMLDetailsElement>('.sound-menu')!.open
    await turnOn()
    act(() => lastSocket().end(4010))
    expect(menu()).toBe(true)
    fireEvent.mouseDown(document.body)
    fireEvent.click(button()) // off
    fireEvent.click(button()) // on
    expect(menu()).toBe(false)
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
    act(() => lastSocket().header())
    expect(screen.getByText('The sound is on.')).toBeTruthy()
    expect(menu()).toBe(false)
  })

  it('shows a lost connection and connects again', async () => {
    renderControl()
    await turnOn()
    act(() => lastSocket().end(4012))
    expect(screen.getByText('The sound connection was lost. Reconnecting…')).toBeTruthy()
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
  })

  it('stays on after the click that unblocks the browser', async () => {
    localStorage.setItem('knoll.sound', '{"on":true}')
    FakeAudioContext.start = 'suspended'
    FakeAudioContext.mayResume = false
    renderControl({ narrow: true })
    const click = await screen.findByRole('button', { name: 'Click to hear' })
    expect(click.textContent).toContain('Click to hear')
    fireEvent.pointerDown(click)
    act(() => lastContext().setState('running')) // before the click event
    await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
    fireEvent.click(click)
    expect(click.getAttribute('aria-pressed')).toBe('true')
    expect(lastSocket().closed).toBe(false)
  })

  it('shows that it connects while the audio of the browser starts slowly after a click, and stays on', async () => {
    localStorage.setItem('knoll.sound', '{"on":true}')
    FakeAudioContext.start = 'suspended'
    FakeAudioContext.mayResume = false
    renderControl()
    const click = await screen.findByRole('button', { name: 'Click to hear' }, { timeout: 2000 })
    fireEvent.pointerDown(click)
    await waitFor(() => expect(click.textContent).toContain('Sound…')) // the button is still down
    fireEvent.click(click)
    expect(click.getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByText('Connecting to the sound…')).toBeTruthy()
    act(() => lastContext().setState('running'))
    await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
  })

  it('names the version that an old node or an old relay needs, and does not connect', async () => {
    localStorage.setItem('knoll.sound', '{"on":true}')
    const { unmount } = renderControl({ n: { ...node, version: '0.3.2', api_features: ['fs'] } })
    expect(await screen.findByText('Needs Knoll v0.3.3')).toBeTruthy()
    expect(button().disabled).toBe(true)
    unmount()
    renderControl({ relayInfo: { version: '0.3.2', api_features: ['clone'] } })
    expect(await screen.findByText('Needs Knoll v0.3.3 on the relay')).toBeTruthy()
    expect(button().disabled).toBe(true)
    expect(FakeSocket.all).toHaveLength(0)
  })

  it('does not connect to a stopped den', async () => {
    localStorage.setItem('knoll.sound', '{"on":true}')
    renderControl({ state: 'stopped' })
    await screen.findByText('The sound is off.')
    expect(FakeAudioContext.all).toHaveLength(0)
  })
})

describe('the output device', () => {
  const select = () => screen.getByRole<HTMLSelectElement>('combobox', { name: 'Output', hidden: true })

  it('asks for the names, stops the microphone at once, and remembers the device', async () => {
    const stop = vi.fn()
    const dev = stubDevices([], { getUserMedia: vi.fn(async () => (dev.outputs(['tv', 'headset']), { getTracks: () => [{ stop }] })) })
    renderControl()
    await turnOn()
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    await waitFor(() => expect([...select().options].map((o) => o.text)).toEqual(['System default', 'The tv', 'The headset']))
    expect(stop).toHaveBeenCalledTimes(1)
    fireEvent.change(select(), { target: { value: 'headset' } })
    await waitFor(() => expect(lastContext().sinks).toEqual(['headset']))
    expect(JSON.parse(localStorage.getItem('knoll.sound')!)).toMatchObject({ device: { id: 'headset', label: 'The headset' } })

    act(() => dev.outputs(['tv']))
    expect(await screen.findByText('The headset is not connected. The sound uses the system default.')).toBeTruthy()
    expect(select().value).toBe('headset')
    act(() => dev.outputs(['tv', 'headset']))
    await waitFor(() => expect(screen.queryByText(/is not connected/)).toBeNull())
    expect(FakeSocket.all).toHaveLength(1) // a new device needs no new connection
  })

  it('says why there is no list', async () => {
    stubDevices([], { getUserMedia: async () => Promise.reject(new DOMException('no', 'NotAllowedError')) })
    const { unmount } = renderControl()
    fireEvent.click(await screen.findByRole('button', { name: 'Show the devices', hidden: true }))
    expect(await screen.findByText(/no permission for the microphone/)).toBeTruthy()
    vi.spyOn(navigator.mediaDevices, 'getUserMedia').mockResolvedValue({ getTracks: () => [] } as unknown as MediaStream)
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    expect(await screen.findByText('The browser gives no list of output devices.')).toBeTruthy() // WebKitGTK
    unmount()
    vi.unstubAllGlobals()

    stubSound() // a page without HTTPS has no mediaDevices
    const plain = renderControl()
    expect(screen.getByText(/This page has no HTTPS/)).toBeTruthy()
    plain.unmount()

    stubSound(FakeAudioContext) // jsdom has no setSinkId
    renderControl()
    expect(screen.getByText(/this browser cannot select a device/)).toBeTruthy()
  })

  const saved = (label = 'The headset') => localStorage.setItem('knoll.sound', JSON.stringify({ on: true, device: { id: 'headset', label } }))
  const outputNow = () => FakeAudio.all.filter((a) => a.playing).map((a) => a.sinkId)[0] ?? lastContext().sinks.at(-1)
  const useButton = () => screen.queryAllByRole('button', { name: 'Use The headset', hidden: true })[0]

  it('keeps one connection and never asks for a click when the device changes', async () => {
    saved()
    stubDevices(['tv', 'headset'])
    const { container } = renderControl()
    const labels = new Set<string>()
    const watch = new MutationObserver(() => labels.add(container.querySelector('button')!.textContent!.trim()))
    watch.observe(container, { subtree: true, childList: true, characterData: true })
    await waitFor(() => expect(lastContext()?.sinks).toEqual(['headset']))
    act(() => lastSocket().header())
    fireEvent.change(select(), { target: { value: 'tv' } })
    await waitFor(() => expect(lastContext().sinks).toEqual(['headset', 'tv']))
    await waitFor(() => expect(lastContext().state).toBe('running'))
    watch.disconnect()
    expect(FakeSocket.all).toHaveLength(1)
    expect([...labels]).not.toContain('Click to hear')
  })

  /** WebKit on a new page: it hides the devices until the page used the microphone, and setSinkId works only in the
   * handler of a click. The click ends before the first promise. */
  const webkit = (way: string) => {
    if (way === 'an audio element') stubElementSound()
    let clicking = false
    let granted = false
    FakeAudioContext.refuse = (id) => (!clicking ? 'NotAllowedError' : id === 'headset' && !granted ? 'NotFoundError' : null)
    const getUserMedia = vi.fn(async () => {
      granted = true
      dev.outputs(['tv', 'headset'])
      return { getTracks: () => [{ stop: () => {} }] }
    })
    const dev = stubDevices([], { getUserMedia })
    dev.media.enumerateDevices.mockImplementation(async () =>
      granted
        ? ['tv', 'headset'].map((id) => ({ kind: 'audiooutput', deviceId: id, label: `The ${id}` }))
        : [{ kind: 'audioinput', deviceId: '', label: '' }],
    )
    const click = (el: Element) => {
      clicking = true
      fireEvent.click(el)
      clicking = false
    }
    return { getUserMedia, click }
  }

  it.each(['an audio element', 'the audio context'])('offers the saved device after a page load in Safari with %s, and uses it after a click', async (way) => {
    saved()
    const { getUserMedia, click } = webkit(way)
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    expect(screen.queryByText(/is not connected/)).toBeNull()
    expect(screen.getByText(/uses the system default now.*opens the microphone for a moment and sends nothing/)).toBeTruthy()
    // A click on another place opens no microphone.
    click(document.body)
    await act(async () => {})
    expect(getUserMedia).not.toHaveBeenCalled()
    click(useButton())
    await waitFor(() => expect(screen.getByText(/uses The headset only after a click\./)).toBeTruthy())
    expect(getUserMedia).toHaveBeenCalledTimes(1)
    click(document.body) // now each click helps
    await waitFor(() => expect(useButton()).toBeUndefined())
    expect(outputNow()).toBe('headset')
    expect(getUserMedia).toHaveBeenCalledTimes(1)
    expect(FakeSocket.all).toHaveLength(1)
  })

  it('says why the microphone did not open', async () => {
    saved()
    webkit('an audio element').getUserMedia.mockRejectedValue(new DOMException('none', 'NotFoundError'))
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    fireEvent.click(useButton())
    expect(await screen.findByText(/This computer has no microphone/)).toBeTruthy()
  })

  it('uses the saved device by itself after Show the devices in Chrome', async () => {
    saved()
    let granted = false
    const dev = stubDevices(['tv', 'headset'], { getUserMedia: async () => ((granted = true), { getTracks: () => [] }) })
    dev.media.enumerateDevices.mockImplementation(async () =>
      ['tv', 'headset'].map((id) => ({ kind: 'audiooutput', deviceId: granted ? id : '', label: granted ? `The ${id}` : '' })),
    )
    FakeAudioContext.refuse = (id) => (id !== '' && !granted ? 'NotFoundError' : null)
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    expect(screen.queryByText(/is not connected/)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    await waitFor(() => expect(useButton()).toBeUndefined())
    expect(lastContext().sinks.at(-1)).toBe('headset')
    expect(select().value).toBe('headset')
  })

  it('uses the saved device at the first click in Firefox', async () => {
    saved()
    stubElementSound()
    let granted = false
    FakeAudioContext.refuse = () => (granted ? null : 'NotFoundError')
    const selectAudioOutput = vi.fn(async () => ((granted = true), { deviceId: 'headset', label: 'The headset' }))
    const dev = stubDevices([], { selectAudioOutput })
    dev.media.enumerateDevices.mockResolvedValue([])
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    fireEvent.click(document.body)
    await waitFor(() => expect(useButton()).toBeUndefined())
    expect(selectAudioOutput.mock.calls).toEqual([[{ deviceId: 'headset' }]])
    expect(outputNow()).toBe('headset')
  })

  it('uses the saved device at the first click in Firefox, also after a key that permits nothing', async () => {
    saved()
    stubElementSound()
    let active = false
    let granted = false
    FakeAudioContext.refuse = () => (granted ? null : 'NotFoundError')
    const selectAudioOutput = vi.fn(async () => {
      if (!active) throw new DOMException('no user activation', 'InvalidStateError')
      granted = true
      return { deviceId: 'headset', label: 'The headset' }
    })
    stubDevices([], { selectAudioOutput }).media.enumerateDevices.mockResolvedValue([])
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    fireEvent.keyDown(document.body, { key: 'Shift' })
    await act(async () => {})
    expect(selectAudioOutput).toHaveBeenCalledTimes(1)
    active = true
    fireEvent.click(document.body)
    await waitFor(() => expect(useButton()).toBeUndefined())
    expect(selectAudioOutput).toHaveBeenCalledTimes(2)
    expect(outputNow()).toBe('headset')
  })

  it('asks Firefox only one time by itself', async () => {
    saved()
    stubElementSound()
    FakeAudioContext.refuse = () => 'NotFoundError'
    const selectAudioOutput = vi.fn(async () => Promise.reject(new DOMException('no', 'NotAllowedError')))
    stubDevices([], { selectAudioOutput }).media.enumerateDevices.mockResolvedValue([])
    renderControl()
    await waitFor(() => expect(useButton()).toBeTruthy())
    for (let i = 0; i < 3; i++) {
      fireEvent.click(document.body)
      await act(async () => {})
    }
    expect(selectAudioOutput).toHaveBeenCalledTimes(1)
    fireEvent.click(useButton())
    await waitFor(() => expect(selectAudioOutput).toHaveBeenCalledTimes(2))
  })

  it('asks Firefox one time for the page, also when the user opens more dens', async () => {
    saved()
    stubElementSound()
    FakeAudioContext.refuse = () => 'NotFoundError'
    const selectAudioOutput = vi.fn(async () => Promise.reject(new DOMException('no', 'NotAllowedError')))
    stubDevices([], { selectAudioOutput }).media.enumerateDevices.mockResolvedValue([])
    for (let den = 0; den < 3; den++) {
      const { unmount } = renderControl()
      await waitFor(() => expect(useButton()).toBeTruthy())
      fireEvent.keyDown(document.body, { key: 'a' })
      await act(async () => {})
      unmount()
    }
    expect(selectAudioOutput).toHaveBeenCalledTimes(1)
  })

  it('does not overwrite the device that another window saved', async () => {
    stubDevices(['tv', 'headset'])
    renderControl()
    await waitFor(() => expect(button().disabled).toBe(false))
    saved()
    fireEvent.change(screen.getByRole('slider', { name: 'Volume', hidden: true }), { target: { value: '30' } })
    expect(JSON.parse(localStorage.getItem('knoll.sound')!)).toMatchObject({ volume: 0.3, device: { id: 'headset' } })
  })

  it('uses the list of Firefox where it exists', async () => {
    const selectAudioOutput = vi.fn(async () => ({ deviceId: 'usb', label: 'USB' }))
    stubDevices([], { selectAudioOutput })
    renderControl()
    fireEvent.click(await screen.findByRole('button', { name: 'Select a device…', hidden: true }))
    await waitFor(() => expect(select().value).toBe('usb'))
    expect(screen.queryByText(/permission for the microphone/)).toBeNull()
  })
})
