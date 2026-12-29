import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ApiClient } from '../../api/client'
import type { Den, NodeSummary, RelayInfo } from '../../api/types'
import { AppContext } from '../../app-context'
import { json, mockFetch } from '../../test/helpers'
import { accept, FakeCapture, say, stubMicrophone } from '../../test/microphone'
import { FakeSocket, lastSocket } from '../../test/sound'
import { MicrophoneControl } from './MicrophoneControl'
import { MicrophoneProvider } from './MicrophoneProvider'

const den = { id: 'b1', name: 'dev', node_id: 'n1', kind: 'desktop', state: 'running' } as Den
const node = { id: 'n1', name: 'studio', local: true, online: true, via: 'local', version: '0.3.4', api_features: ['audio', 'microphone'] } as unknown as NodeSummary
const mics = [
  { id: 'a1', label: 'Built-in' },
  { id: 'b2', label: 'The headset' },
]

interface View {
  n?: Partial<NodeSummary>
  relayInfo?: Partial<RelayInfo> | null
  viewOnly?: boolean
  mayUse?: boolean
  den?: Den
}

function renderControl(first: View = {}) {
  mockFetch({ 'GET /api/v1/nodes': () => json(200, [first.n ?? node]), 'GET /api/v1/nodes/n1/api/v1/dens/b1': () => json(200, den) })
  const relayInfo = first.relayInfo ?? null
  const app = {
    client: new ApiClient({ getToken: () => 't' }),
    me: { context: relayInfo ? ('relay' as const) : ('local' as const), version: 'test' },
    reloadMe: async () => {},
    signOut: async () => {},
    relay: null,
    relayInfo: relayInfo as RelayInfo | null,
    switchTeam: async () => {},
  }
  const ui = ({ viewOnly = false, mayUse = true, den: d = den }: View) => (
    <AppContext.Provider value={app}>
      <MicrophoneProvider key={d.id} nodeId="n1" den={{ ...d, allowed: mayUse ? ['view', 'use'] : ['view'] }}>
        <MicrophoneControl nodeId="n1" den={d} viewOnly={viewOnly} mayUse={mayUse} />
      </MicrophoneProvider>
    </AppContext.Provider>
  )
  const view = render(ui(first))
  return { ...view, show: (next: View) => view.rerender(ui({ ...first, ...next })) }
}

const start = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Turn on the microphone', hidden: true })
const ready = () => waitFor(() => expect(start().disabled).toBe(false))
const turnOn = async () => {
  await ready()
  fireEvent.click(start())
  await waitFor(() => expect(FakeSocket.all.length).toBeGreaterThan(0))
  act(() => accept())
  await screen.findByText('Microphone on')
}
const isOn = () => screen.queryByText('Microphone on') !== null

afterEach(() => vi.unstubAllGlobals())

describe('MicrophoneControl', () => {
  it('does not blame the browser for a wrong message of the node', async () => {
    stubMicrophone(mics)
    renderControl()
    await turnOn()
    act(() => accept()) // a second header
    const sign = await screen.findByRole('alert')
    expect(sign.textContent).toContain('The node sent a message')
    expect(sign.textContent).not.toContain('browser')
  })

  it('starts only after a click, with any saved state', async () => {
    const computer = stubMicrophone(mics)
    const saved = JSON.stringify({ on: true, enabled: true, id: 'b2', label: 'The headset', device: { id: 'b2', label: 'The headset' } })
    for (const key of ['knoll.microphone', 'knoll.sound', 'knoll.display']) {
      localStorage.setItem(key, saved)
      sessionStorage.setItem(key, saved)
    }
    renderControl()
    await ready()
    fireEvent.click(document.body)
    fireEvent.click(screen.getByLabelText('Microphone')) // opens only the menu
    act(() => void window.dispatchEvent(new Event('focus')))
    await act(async () => {})
    expect(computer.media.getUserMedia).not.toHaveBeenCalled()
    expect(FakeSocket.all).toHaveLength(0)
    await turnOn()
    expect(lastSocket().url).toContain('/api/v1/nodes/n1/api/v1/dens/b1/audio/microphone?codec=pcm&token=t')
    expect(computer.open()).toEqual(['The headset'])
  })

  it('says who can record it before the button that starts it', async () => {
    stubMicrophone(mics)
    renderControl()
    await ready()
    const text = screen.getByText(/^While the microphone is on, every person who may use this den and every program in it can record it\./)
    expect(text.compareDocumentPosition(start()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  // No browser on Linux tells each change of the system. A headset in the audio jack can be one device with the internal
  // microphone on each system.
  it.each([
    ['linux', true],
    ['firefox-linux', true],
    ['webkitgtk', true],
    ['chrome', false],
    ['safari', false],
  ] as const)('warns before the click that the microphone can change (%s, by the system: %s)', async (browser, warns) => {
    stubMicrophone(mics, browser)
    renderControl()
    await ready()
    const text = screen.getByText(/Turn the microphone off before you/)
    if (warns) expect(text.textContent).toMatch(/^On Linux, the system can change to another microphone.* before you connect or unplug a headset, or change the sound settings\.$/)
    else expect(text.textContent).toBe('Turn the microphone off before you unplug a headset.')
    expect(text.compareDocumentPosition(start()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('shows a sign with a level, and one click turns it off', async () => {
    const computer = stubMicrophone(mics)
    FakeCapture.rate = 24_000 // the rate of the frames
    renderControl()
    await turnOn()
    const sign = screen.getByRole('status')
    expect(sign.textContent).toContain('Microphone on in dev · Built-in')
    expect(sign.parentElement).toBe(document.body) // not in the toolbar, which can hide
    act(() => {
      say(20, 0.5)
      lastSocket().onmessage!({ data: new Uint8Array([3, 0, 0, 0, 1]).buffer })
    })
    expect(sign.querySelector<HTMLElement>('.mic-level > span')!.style.transform).toMatch(/^scaleX\(0\.89/) // -6 dB of 60
    fireEvent.click(screen.getByRole('button', { name: 'Turn off' }))
    expect(isOn()).toBe(false)
    expect(screen.queryByRole('alert')).toBeNull() // the user did it
    expect(computer.open()).toEqual([])
    await turnOn()
    fireEvent.click(screen.getByRole('button', { name: 'Turn off the microphone' }))
    expect(computer.open()).toEqual([])
  })

  it.each<[string, View]>([
    ['View only turns on', { viewOnly: true }],
    ['the right use goes away', { mayUse: false }],
    ['the den stops', { den: { ...den, state: 'stopped' } }],
    ['another den shows', { den: { ...den, id: 'b9' } }],
  ])('turns off when %s, and stays off after that', async (_, next) => {
    const computer = stubMicrophone(mics)
    const { show } = renderControl()
    await turnOn()
    show(next)
    await waitFor(() => expect(computer.open()).toEqual([]))
    expect(isOn()).toBe(false)
    expect(FakeSocket.all.every((s) => s.closed)).toBe(true)
    show({})
    await ready()
    expect(isOn()).toBe(false)
    expect(FakeSocket.all).toHaveLength(1)
    expect(computer.tracks).toHaveLength(1)
  })

  it('turns off when the page of the den closes', async () => {
    const computer = stubMicrophone(mics)
    const { unmount } = renderControl()
    await turnOn()
    unmount()
    expect(computer.open()).toEqual([])
    expect(lastSocket().closed).toBe(true)
    expect(document.querySelector('.mic-sign')).toBeNull()
  })

  it('says why it is off after an end that the user did not make', async () => {
    const computer = stubMicrophone(mics)
    renderControl()
    await turnOn()
    act(() => computer.tracks[0].onended!())
    expect(screen.getByRole('alert').textContent).toContain('The default microphone is not available any more.')
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('alert')).toBeNull()
    await ready()
    fireEvent.click(start())
    await waitFor(() => expect(FakeSocket.all).toHaveLength(2))
    act(() => lastSocket().end(4010))
    expect(screen.getByRole('alert').textContent).toContain('This den has no sound server.')
    expect(screen.getByLabelText('Command').textContent).toContain('apt-get install -y --no-install-recommends pulseaudio')
  })

  it.each([
    [4013, 'Knoll cannot reach the sound of this den.', 'knoll den clone dev'],
    [4014, 'Another program in the den uses the TCP port 14713.', undefined],
  ])('says what to do when the node has no sound port (%i)', async (code, text, command) => {
    const computer = stubMicrophone(mics)
    renderControl()
    await ready()
    fireEvent.click(start())
    await waitFor(() => expect(FakeSocket.all).toHaveLength(1))
    act(() => lastSocket().end(code))
    expect(screen.getByRole('alert').textContent).toContain(text)
    expect(screen.queryByLabelText('Command')?.textContent).toBe(command)
    expect(computer.open()).toEqual([])
  })

  it('names the selected device that is not connected, and starts nothing', async () => {
    const computer = stubMicrophone([mics[0]])
    localStorage.setItem('knoll.microphone', JSON.stringify(mics[1]))
    renderControl()
    await ready()
    fireEvent.click(start())
    expect((await screen.findByRole('alert')).textContent).toContain('The headset is not connected.')
    expect(computer.tracks).toHaveLength(0)
    expect(FakeSocket.all).toHaveLength(0)
  })

  it('names the settings of the system after a refusal', async () => {
    const computer = stubMicrophone(mics)
    computer.ask.mockRejectedValue(new DOMException('Permission denied by system', 'NotAllowedError'))
    Object.defineProperty(navigator, 'userAgent', { value: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)' })
    renderControl()
    await ready()
    fireEvent.click(start())
    expect((await screen.findByRole('alert')).textContent).toMatch(/no permission.*System Settings → Privacy & Security → Microphone/)
  })

  it('says that another program uses the device, not that the permission is missing', async () => {
    const computer = stubMicrophone(mics, 'safari')
    computer.ask.mockRejectedValue(new DOMException('in use', 'NotReadableError'))
    renderControl()
    await ready()
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    expect(await screen.findByText('The microphone did not open. Another program can be using it.')).toBeTruthy()
  })

  it('names the device that ended, also when the user selects another one after that', async () => {
    const computer = stubMicrophone(mics)
    localStorage.setItem('knoll.microphone', JSON.stringify(mics[1]))
    renderControl()
    await turnOn()
    act(() => computer.tracks[0].onended!())
    fireEvent.change(screen.getByRole('combobox', { name: 'Input', hidden: true }), { target: { value: 'a1' } })
    expect(screen.getByRole('alert').textContent).toContain('The headset is not available any more.')
  })

  it('shows a selected device that is not connected, next to another one with its name', async () => {
    const computer = stubMicrophone([{ id: 'x2', label: 'USB' }])
    localStorage.setItem('knoll.microphone', '{"id":"x1","label":"USB"}')
    renderControl()
    await ready()
    const select = () => screen.getByRole<HTMLSelectElement>('combobox', { name: 'Input', hidden: true })
    const listed = () => waitFor(() => expect([...select().options].map((o) => o.text)).toEqual(['System default', 'USB', 'USB (not connected)']))
    await listed()
    expect(select().value).toBe('x1')
    fireEvent.click(start())
    expect((await screen.findByRole('alert')).textContent).toContain('Select the microphone again.')
    expect(computer.tracks).toHaveLength(0)
    await listed()
    fireEvent.change(select(), { target: { value: 'x2' } })
    await turnOn()
    expect(computer.open()).toEqual(['USB'])
  })

  // The page loads without the names. The user selects x1, and later only the other device with its name is connected.
  it('never opens another device with the name of the selected one', async () => {
    const [x1, x2] = ['x1', 'x2'].map((id) => ({ id, label: 'USB' }))
    const computer = stubMicrophone([x1, x2], 'safari')
    renderControl()
    await ready()
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    const select = () => screen.getByRole<HTMLSelectElement>('combobox', { name: 'Input', hidden: true })
    await waitFor(() => expect(select().options).toHaveLength(3))
    fireEvent.change(select(), { target: { value: 'x1' } })
    await turnOn()
    act(() => computer.change([x2]))
    await waitFor(() => expect(computer.open()).toEqual([]))
    const asked = computer.media.getUserMedia.mock.calls.length
    fireEvent.click(start())
    await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('Select the microphone again.'))
    expect(computer.media.getUserMedia).toHaveBeenCalledTimes(asked) // the list says that it is not there
    expect(JSON.parse(localStorage.getItem('knoll.microphone')!)).toEqual(x1)
    expect(select().value).toBe('x1')
  })

  // The browser makes all inert that is not in an open modal dialog.
  it('puts the sign into an open dialog, and back', async () => {
    const computer = stubMicrophone(mics)
    renderControl()
    await turnOn()
    const dialog = document.body.appendChild(document.createElement('dialog'))
    act(() => dialog.setAttribute('open', ''))
    const sign = () => document.querySelector('.mic-sign')!
    await waitFor(() => expect(sign().parentElement).toBe(dialog))
    act(() => dialog.removeAttribute('open'))
    await waitFor(() => expect(sign().parentElement).toBe(document.body))
    act(() => dialog.setAttribute('open', ''))
    await waitFor(() => expect(sign().parentElement).toBe(dialog))
    fireEvent.click(screen.getByRole('button', { name: 'Turn off' }))
    expect(computer.open()).toEqual([])
    dialog.remove()
  })

  it('remembers the selected device, with the system default first', async () => {
    const computer = stubMicrophone(mics, 'safari')
    renderControl()
    await ready()
    const select = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Input', hidden: true })
    expect([...select.options].map((o) => o.text)).toEqual(['System default'])
    fireEvent.click(screen.getByRole('button', { name: 'Show the devices', hidden: true }))
    await waitFor(() => expect([...select.options].map((o) => o.text)).toEqual(['System default', 'Built-in', 'The headset']))
    expect(computer.open()).toEqual([]) // only the names
    expect(FakeSocket.all).toHaveLength(0)
    fireEvent.change(select, { target: { value: 'b2' } })
    expect(JSON.parse(localStorage.getItem('knoll.microphone')!)).toEqual(mics[1])
    await turnOn()
    expect(computer.open()).toEqual(['The headset'])
  })

  it('is not allowed without the right use', async () => {
    const computer = stubMicrophone(mics)
    renderControl({ mayUse: false })
    const button = screen.getByRole<HTMLButtonElement>('button', { name: 'Microphone' })
    expect(button.disabled).toBe(true)
    expect(button.title).toContain('do not give you "use" on this den')
    fireEvent.click(button)
    expect(computer.media.getUserMedia).not.toHaveBeenCalled()
  })

  it('needs HTTPS, a newer node and a newer relay', async () => {
    stubMicrophone(mics)
    const first = renderControl({ n: { ...node, api_features: ['audio'] } })
    expect(await screen.findByText('Needs Knoll v0.3.4')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Turn on the microphone', hidden: true })).toBeNull()
    first.unmount()
    const second = renderControl({ relayInfo: { version: '0.3.3', api_features: ['audio'] } })
    expect(await screen.findByText('Needs Knoll v0.3.4 on the relay')).toBeTruthy()
    second.unmount()
    vi.unstubAllGlobals()
    vi.stubGlobal('isSecureContext', false)
    renderControl()
    expect(await screen.findByText(/This page has no HTTPS/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Turn on the microphone', hidden: true })).toBeNull()
  })
})
