import { vi } from 'vitest'
import { FakeSocket, lastSocket, stubSound } from './sound'

/** The microphones of the fake computer. The first is the system default. */
export interface FakeMic {
  id: string
  label: string
}

export class FakeTrack extends EventTarget {
  stopped = 0
  onended: (() => void) | null = null
  id: string
  label: string
  constructor(id: string, label: string) {
    super()
    this.id = id
    this.label = label
  }
  stop() {
    this.stopped++
  }
  getSettings() {
    return { deviceId: this.id }
  }
}

/** The capture side of an AudioContext. */
export class FakeCapture {
  static all: FakeCapture[] = []
  static rate = 48_000
  /** The sound flows at once. If not, the test gives it with say. */
  static flows = true
  /** How many sources it made for the stream. */
  sources = 0
  state = 'suspended'
  sampleRate = FakeCapture.rate
  destination = {}
  onstatechange: (() => void) | null = null
  modules: string[] = []
  audioWorklet = {
    addModule: async (url: string) => {
      this.modules.push(url)
    },
  }
  constructor() {
    FakeCapture.all.push(this)
  }
  createMediaStreamSource() {
    this.sources++
    return { connect: () => {}, disconnect: () => {} }
  }
  async resume() {
    this.state = 'running'
    if (FakeCapture.flows) say(510, 0)
  }
  async close() {
    this.state = 'closed'
  }
  /** The browser stops the audio, for example during a call. */
  interrupt() {
    this.state = 'suspended'
    this.onstatechange?.()
  }
}

class FakeWorklet {
  static last: FakeWorklet | undefined
  port: { onmessage: ((e: { data: { piece: Float32Array; at: number } }) => void) | null } = { onmessage: null }
  constructor() {
    FakeWorklet.last = this
  }
  connect() {}
}

const AGENTS = {
  chrome: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/161.0.0.0 Safari/537.36',
  'chrome-mac': 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/161.0.0.0 Safari/537.36',
  linux: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/161.0.0.0 Safari/537.36',
  firefox: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:162.0) Gecko/20100101 Firefox/162.0',
  'firefox-linux': 'Mozilla/5.0 (X11; Linux x86_64; rv:162.0) Gecko/20100101 Firefox/162.0',
  'firefox-mac': 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:162.0) Gecko/20100101 Firefox/162.0',
  /** The engine of the desktop app on Linux. */
  webkitgtk: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15',
  safari: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.0 Safari/605.1.15',
}

/**
 * A computer with microphones and a browser that works as `browser`:
 * - chrome lists the default also as "default", and opens it with this id. linux is Chrome on Linux, which does not name it.
 * - the others list the default first, webkitgtk only sometimes. safari gives new ids and no names before the
 *   permission.
 * named: the browser gives the names already before the permission.
 */
export function stubMicrophone(first: FakeMic[], browser: keyof typeof AGENTS = 'firefox', named = browser !== 'safari') {
  stubSound()
  FakeCapture.all = []
  FakeCapture.rate = 48_000
  FakeCapture.flows = true
  FakeWorklet.last = undefined
  const chrome = ['chrome', 'chrome-mac', 'linux'].includes(browser)
  let mics = first
  let permitted: string | undefined
  const tracks: FakeTrack[] = []
  /** Runs in place of the next questions; it can refuse. */
  const ask = vi.fn(async () => {})
  const media = Object.assign(new EventTarget(), {
    enumerateDevices: vi.fn(async () => {
      const list = mics.map((m) => ({ kind: 'audioinput', deviceId: named ? m.id : '', label: named ? m.label : '', groupId: `group ${m.id}` }))
      if (chrome && mics.length > 0) {
        const linux = browser === 'linux'
        list.unshift({ kind: 'audioinput', deviceId: 'default', label: linux ? 'Default' : `Standard - ${mics[0].label}`, groupId: linux ? '' : list[0].groupId })
      }
      return [...list, { kind: 'audiooutput', deviceId: 'tv', label: 'The tv', groupId: '' }]
    }),
    getUserMedia: vi.fn(async ({ audio }: { audio: true | { deviceId?: { exact: string } } }) => {
      const id = audio === true ? undefined : audio.deviceId?.exact
      const mic = id === undefined ? (mics.find((m) => m.id === permitted) ?? mics[0]) : named ? mics.find((m) => m.id === id) : undefined
      if (!mic) throw Object.assign(new Error('no such device'), { name: id === undefined ? 'NotFoundError' : 'OverconstrainedError' })
      await ask()
      named = true
      const track = new FakeTrack(chrome && id === undefined ? 'default' : mic.id, mic.label)
      tracks.push(track)
      return { getTracks: () => [track], getAudioTracks: () => [track] }
    }),
  })
  const own = (value: unknown) => ({ value, configurable: true })
  vi.stubGlobal('navigator', Object.create(navigator, { mediaDevices: own(media), userAgent: own(AGENTS[browser]) }))
  vi.stubGlobal('AudioContext', FakeCapture)
  vi.stubGlobal('AudioWorkletNode', FakeWorklet)
  return {
    media,
    ask,
    tracks,
    /** Firefox permitted this device in the last hour, and gives it to a request without an id. */
    permit: (id: string) => void (permitted = id),
    /** The microphones that are open now. */
    open: () => tracks.filter((t) => t.stopped === 0).map((t) => t.label),
    /** Another list: a plug, an unplug or a new default. quiet: the browser tells nothing. */
    change(next: FakeMic[], quiet = false) {
      mics = next
      if (!quiet) media.dispatchEvent(new Event('devicechange'))
    },
  }
}

/** The clock of the thread of the sound. */
let clock = 0

/** The capture gives ms of sound. */
export function say(ms: number, value = 0.5) {
  const samples = FakeCapture.rate / 100
  for (let i = 0; i < ms / 10; i++) FakeWorklet.last?.port.onmessage?.({ data: { piece: new Float32Array(samples).fill(value), at: (clock += 10) } })
}

/** The browser gives no sound for ms, for example because its output device wakes. */
export const stall = (ms: number) => void (clock += ms)

/** The node takes the microphone. The next sound turns it on. */
export function accept(codec: 'opus' | 'pcm' = 'pcm') {
  lastSocket().onmessage?.({ data: JSON.stringify({ codec, rate: codec === 'pcm' ? 24_000 : 48_000, channels: 1, frame_ms: 20 }) })
  if (FakeCapture.flows) say(10, 0)
}

export function acknowledge(seq: number, ws: FakeSocket = lastSocket()) {
  const v = new DataView(new ArrayBuffer(5))
  v.setUint8(0, 3)
  v.setUint32(1, seq)
  ws.onmessage?.({ data: v.buffer })
}

/** The first sample of each frame that went to the node as PCM, as say gave it. */
export const heard = (ws: FakeSocket = lastSocket()) => ws.sent.map((m) => new DataView(new Uint8Array(m).buffer).getInt16(9, true) / 32767)

/** The numbers and times of the sound that went to the node. */
export const said = (ws: FakeSocket = lastSocket()) =>
  ws.sent.map((m) => {
    const v = new DataView(new Uint8Array(m).buffer)
    return [v.getUint32(1), v.getUint32(5)]
  })
