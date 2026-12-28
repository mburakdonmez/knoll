import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, NodeSummary, RelayInfo } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch } from '../../test/helpers'
import { FakeAudioContext, FakeSocket, lastContext, lastSocket, stubDevices, stubSound } from '../../test/sound'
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
    await waitFor(() => expect((lastContext() as unknown as { sinks: string[] }).sinks).toEqual(['headset']))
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

  it('uses the list of Firefox where it exists', async () => {
    const selectAudioOutput = vi.fn(async () => ({ deviceId: 'usb', label: 'USB' }))
    stubDevices([], { selectAudioOutput })
    renderControl()
    fireEvent.click(await screen.findByRole('button', { name: 'Select a device…', hidden: true }))
    await waitFor(() => expect(select().value).toBe('usb'))
    expect(screen.queryByText(/permission for the microphone/)).toBeNull()
  })
})
