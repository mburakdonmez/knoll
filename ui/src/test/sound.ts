import { vi } from 'vitest'

/** A piece of sound that a FakeAudioContext plans. */
export interface Planned {
  at: number
  samples: number
  first: number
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
  /** The devices that setSinkId refuses. */
  static refuse: string[] = []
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
  createBuffer(_channels: number, samples: number) {
    const b = {
      samples,
      first: 0,
      copyToChannel(data: Float32Array, ch: number) {
        if (ch === 0) b.first = data[0]
      },
    }
    return b
  }
  createBufferSource() {
    const src = {
      buffer: null as null | { samples: number; first: number },
      connect() {},
      start: (at: number) => this.planned.push({ at, samples: src.buffer!.samples, first: src.buffer!.first }),
    }
    return src
  }
  createMediaStreamDestination() {
    return { stream: { fake: 'stream' } }
  }
  async resume() {
    this.resumes++
  }
  async close() {
    this.setState('closed')
  }
  setState(s: AudioContextState) {
    this.state = s
    this.dispatchEvent(new Event('statechange'))
  }
}

/** A context of a browser that selects the output with AudioContext.setSinkId. */
export class SinkAudioContext extends FakeAudioContext {
  async setSinkId(id: string) {
    this.sinks.push(id)
    if (FakeAudioContext.refuse.includes(id)) throw new DOMException('no such device', 'NotFoundError')
  }
}

export class FakeSocket {
  static all: FakeSocket[] = []
  binaryType = ''
  sent: number[][] = []
  closed = false
  onmessage: ((e: { data: string | ArrayBuffer }) => void) | null = null
  onclose: ((e: { code: number }) => void) | null = null
  readonly url: string
  constructor(url: string) {
    this.url = url
    FakeSocket.all.push(this)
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
  FakeAudioContext.all = []
  FakeAudioContext.start = 'running'
  FakeAudioContext.refuse = []
  vi.stubGlobal('WebSocket', FakeSocket)
  vi.stubGlobal('AudioContext', ctx)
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
