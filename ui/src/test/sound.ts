import { vi } from 'vitest'

/** A piece of sound that a FakeAudioContext plans. */
export interface Planned {
  at: number
  samples: number
  /** The left channel. */
  data: Float32Array
}

export class FakeAudioContext extends EventTarget {
  static all: FakeAudioContext[] = []
  /** The state of a new context: 'suspended' is a browser that blocks the sound. */
  static start: AudioContextState = 'running'
  state = FakeAudioContext.start
  currentTime = 0
  destination = { name: 'speaker' }
  planned: Planned[] = []
  gains: { gain: { value: number }; to: unknown }[] = []
  sinks: string[] = []
  /** The name of the error of setSinkId; null: it works. Browsers look for the click at the call. */
  static refuse: (id: string) => string | null = () => null
  /** The browser lets the program start the sound without a click. */
  static mayResume = true
  resumes = 0

  constructor() {
    super()
    FakeAudioContext.all.push(this)
  }
  createGain() {
    const g = {
      gain: { value: 1 },
      to: null as unknown,
      connect(to: unknown) {
        g.to = to
      },
      disconnect() {
        g.to = null
      },
    }
    this.gains.push(g)
    return g
  }
  createBuffer(channels: number, samples: number) {
    const data = Array.from({ length: channels }, () => new Float32Array(samples))
    return { getChannelData: (ch: number) => data[ch] }
  }
  createBufferSource() {
    const src = {
      buffer: null as null | { getChannelData: (ch: number) => Float32Array },
      connect() {},
      start: (at: number) => {
        const data = src.buffer!.getChannelData(0)
        this.planned.push({ at, samples: data.length, data })
      },
    }
    return src
  }
  createMediaStreamDestination() {
    return { stream: { fake: 'stream' } }
  }
  async resume() {
    this.resumes++
    await Promise.resolve()
    if (FakeAudioContext.mayResume && this.state === 'suspended') this.setState('running')
  }
  async close() {
    this.setState('closed')
  }
  setState(s: AudioContextState) {
    this.state = s
    this.dispatchEvent(new Event('statechange'))
  }
}

/**
 * A context of a browser that selects the output with AudioContext.setSinkId. It changes its state as Blink does: the
 * audio stops during the change, and it stays stopped after a refused device and after an error of the device.
 */
export class SinkAudioContext extends FakeAudioContext {
  /** Holds the end of setSinkId back, for a device that opens slowly. */
  static wait: Promise<void> | undefined
  async setSinkId(id: string) {
    this.sinks.push(id)
    const error = FakeAudioContext.refuse(id)
    if (error === 'NotAllowedError') throw new DOMException('no click', error)
    const ran = this.state === 'running'
    if (ran) this.setState('suspended')
    await SinkAudioContext.wait
    if (error) throw new DOMException('no such device', error)
    if (ran) this.setState('running')
  }
  /** The output device fails, for example at an unplug. */
  fail() {
    this.dispatchEvent(new Event('error'))
    this.setState('suspended')
  }
}

/** The audio element of a browser that selects the output only there. */
export class FakeAudio {
  static all: FakeAudio[] = []
  sinkId = ''
  playing = false
  srcObject: unknown = null
  constructor() {
    FakeAudio.all.push(this)
  }
  async setSinkId(id: string) {
    const error = FakeAudioContext.refuse(id)
    if (error) throw new DOMException('refused', error)
    this.sinkId = id
  }
  async play() {
    this.playing = true
  }
  pause() {
    this.playing = false
  }
}

/** Tells whether a click or a key came since the page load. jsdom has no userActivation. */
export function stubActivation(hasBeenActive: boolean) {
  vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as object, { userActivation: { hasBeenActive } }))
}

export class FakeSocket {
  static all: FakeSocket[] = []
  /** The node takes each new connection. False: the line is down, or the test opens it. */
  static opens = false
  binaryType = ''
  sent: number[][] = []
  closed = false
  onopen: (() => void) | null = null
  onmessage: ((e: { data: string | ArrayBuffer }) => void) | null = null
  onclose: ((e: { code: number }) => void) | null = null
  readonly url: string
  constructor(url: string) {
    this.url = url
    FakeSocket.all.push(this)
    if (FakeSocket.opens) void Promise.resolve().then(() => this.onopen?.())
  }
  send(data: ArrayBuffer) {
    this.sent.push([...new Uint8Array(data)])
  }
  close() {
    this.closed = true
  }
  header(codec = 'pcm') {
    this.onmessage?.({ data: JSON.stringify({ codec, rate: codec === 'opus' ? 48000 : 24000, channels: 2, frame_ms: 20 }) })
  }
  audio(seq: number, ms: number, value = 0.5) {
    const v = new DataView(new ArrayBuffer(9 + 1920))
    v.setUint8(0, 1)
    v.setUint32(1, seq)
    v.setUint32(5, ms)
    for (let i = 9; i < v.byteLength; i += 2) v.setInt16(i, value * 32768, true)
    this.onmessage?.({ data: v.buffer })
  }
  heartbeat() {
    this.onmessage?.({ data: new Uint8Array([2, 0, 0, 0, 0]).buffer })
  }
  end(code: number) {
    this.onclose?.({ code })
  }
}

export const lastSocket = () => FakeSocket.all[FakeSocket.all.length - 1]
export const lastContext = () => FakeAudioContext.all[FakeAudioContext.all.length - 1]

/** Replaces WebSocket and AudioContext. jsdom has no AudioDecoder, so the codec is pcm. */
export function stubSound(ctx: typeof FakeAudioContext = SinkAudioContext) {
  FakeSocket.all = []
  FakeSocket.opens = false
  FakeAudioContext.all = []
  FakeAudioContext.start = 'running'
  FakeAudioContext.refuse = () => null
  FakeAudioContext.mayResume = true
  SinkAudioContext.wait = undefined
  FakeAudio.all = []
  vi.stubGlobal('WebSocket', FakeSocket)
  vi.stubGlobal('AudioContext', ctx)
}

/** A browser that selects the output only with an audio element: Firefox and WebKit. */
export function stubElementSound() {
  stubSound(FakeAudioContext)
  vi.stubGlobal('Audio', FakeAudio)
  vi.stubGlobal('HTMLMediaElement', FakeAudio)
}

/** Replaces navigator.mediaDevices. outputs changes the list, as a plug or unplug does. */
export function stubDevices(first: string[], extra: Record<string, unknown> = {}) {
  let list = first
  const media = Object.assign(new EventTarget(), {
    enumerateDevices: vi.fn(async () => [
      { kind: 'audioinput', deviceId: 'mic', label: 'Mic' },
      { kind: 'audiooutput', deviceId: 'default', label: 'Default' },
      ...list.map((id) => ({ kind: 'audiooutput', deviceId: id, label: `The ${id}` })),
    ]),
    ...extra,
  })
  vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as object, { mediaDevices: media }))
  return {
    media,
    outputs(next: string[]) {
      list = next
      media.dispatchEvent(new Event('devicechange'))
    },
  }
}
