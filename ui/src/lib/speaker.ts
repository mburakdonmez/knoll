import { reconnectDelay } from './displayPrefs'

// The sound of a den: the speaker WebSocket of a node, the decoder and the playback (docs/ARCHITECTURE.md, Sound).
// It has no React: components/SoundControl.tsx shows it.

/** The playback rate. PCM comes with half of it. */
export const RATE = 48_000

/** The buffer before the playback, in seconds: it starts small and grows after gaps. */
const TARGET_MIN = 0.06
const TARGET_MAX = 0.2
const TARGET_STEP = 0.04
/** Sound above the target plus this is dropped, down to the target: the delay never grows. */
const SLACK = 0.1
/** The target shrinks by one step after this time without a gap. */
const CALM = 60

type PlayerContext = Pick<BaseAudioContext, 'currentTime' | 'createBuffer' | 'createBufferSource'>

/** Plays decoded sound without gaps, a short time after it comes. The clock is the one of the audio device. */
export class Player {
  target = TARGET_MIN
  /** The end of the sound that is planned; 0 before the first. */
  private next = 0
  private lastGap = -Infinity
  private dropping = false
  private readonly ctx: PlayerContext
  private readonly out: AudioNode

  constructor(ctx: PlayerContext, out: AudioNode) {
    this.ctx = ctx
    this.out = out
  }

  /** Plans one piece of stereo sound. fresh: silence came before it, so an empty buffer is not a gap. */
  push(channels: Float32Array<ArrayBuffer>[], fresh: boolean) {
    const now = this.ctx.currentTime
    const ahead = this.next - now
    if (fresh || ahead <= 0) {
      if (this.next > 0 && !fresh) {
        this.target = Math.min(TARGET_MAX, this.target + TARGET_STEP)
        this.lastGap = now
      } else if (now - this.lastGap > CALM) {
        this.target = Math.max(TARGET_MIN, this.target - TARGET_STEP)
      }
      this.dropping = false
      this.next = Math.max(this.next, Math.ceil((now + this.target) * RATE) / RATE)
    } else if (ahead > this.target + SLACK) {
      this.dropping = true
    } else if (ahead <= this.target) {
      this.dropping = false
    }
    if (this.dropping) return
    const samples = channels[0].length
    const buffer = this.ctx.createBuffer(channels.length, samples, RATE)
    channels.forEach((c, i) => buffer.copyToChannel(c, i))
    const src = this.ctx.createBufferSource()
    src.buffer = buffer
    src.connect(this.out)
    src.start(this.next)
    this.next += samples / RATE
  }
}

type Codec = 'opus' | 'pcm'
type Sink = (channels: Float32Array<ArrayBuffer>[]) => void

interface Decoder {
  decode(payload: Uint8Array<ArrayBuffer>, ms: number): void
  close(): void
}

const OPUS: AudioDecoderConfig = { codec: 'opus', sampleRate: RATE, numberOfChannels: 2 }

/** WebCodecs decodes Opus only on a page with HTTPS or localhost, and not in old browsers. */
async function bestCodec(): Promise<Codec> {
  if (typeof AudioDecoder === 'undefined') return 'pcm'
  return AudioDecoder.isConfigSupported(OPUS).then(
    (s) => (s.supported ? 'opus' : 'pcm'),
    () => 'pcm',
  )
}

function opusDecoder(sink: Sink, failed: () => void): Decoder {
  const dec = new AudioDecoder({
    output: (data) => {
      const channels = [0, 1].map((i) => {
        const c = new Float32Array(data.numberOfFrames)
        data.copyTo(c, { planeIndex: Math.min(i, data.numberOfChannels - 1), format: 'f32-planar' })
        return c
      })
      data.close()
      sink(channels)
    },
    error: failed,
  })
  dec.configure(OPUS)
  return {
    decode: (data, ms) => dec.decode(new EncodedAudioChunk({ type: 'key', timestamp: ms * 1000, data })),
    close: () => {
      if (dec.state !== 'closed') dec.close()
    },
  }
}

/** 16 bit stereo at 24 kHz. The missing samples are the middle of their neighbors, also between two frames. */
export function pcmDecoder(sink: Sink): Decoder {
  const last = [0, 0]
  return {
    decode: (payload) => {
      const view = new DataView(payload.buffer, payload.byteOffset, payload.byteLength)
      const n = payload.byteLength >> 2
      sink(
        last.map((_, ch) => {
          const out = new Float32Array(2 * n)
          for (let i = 0; i < n; i++) {
            const v = view.getInt16(4 * i + 2 * ch, true) / 32768
            out[2 * i] = (last[ch] + v) / 2
            out[2 * i + 1] = v
            last[ch] = v
          }
          return out
        }),
      )
    },
    close: () => {},
  }
}

export type SpeakerState =
  | { kind: 'connecting' }
  | { kind: 'on' }
  /** The browser starts no sound before a click or a key. */
  | { kind: 'blocked' }
  | { kind: 'reconnecting'; attempt: number }
  /** The den has no sound server. */
  | { kind: 'no-server' }
  /** The den has too many listeners. */
  | { kind: 'too-many' }

/** Close codes of the speaker WebSocket (internal/nodeapi/sound.go). */
const NO_SERVER = 4010
const TOO_MANY = 4011

const AUDIO = 1
const ACK = 3
/** An ack for each 60 ms of sound, and one for each heartbeat. */
const ACK_EVERY = 3
/** The helper in the den can need this long for its start. After it, a heartbeat comes each second. */
const START_MS = 40_000
const SILENT_MS = 5000
/** A connection that lived this long starts the waits before a reconnect again at 1 s. */
const STEADY_MS = 10_000
const BLOCKED_MS = 1000

/** An output device of this computer. */
export interface OutputDevice {
  id: string
  label: string
}

// setSinkId of an AudioContext is not in the DOM types yet.
type SinkContext = AudioContext & { setSinkId?: (id: string) => Promise<void> }

/** How this browser selects the output device: null when it only follows the system. */
export function outputWay(): 'context' | 'element' | null {
  if (typeof AudioContext !== 'undefined' && 'setSinkId' in AudioContext.prototype) return 'context'
  if (typeof HTMLMediaElement !== 'undefined' && 'setSinkId' in HTMLMediaElement.prototype) return 'element'
  return null
}

/** The output devices with a name. Empty without HTTPS, and before the browser may give the names. */
export async function outputDevices(): Promise<OutputDevice[]> {
  const all = (await navigator.mediaDevices?.enumerateDevices().catch(() => [])) ?? []
  // Chrome lists the system default also as "default" and "communications".
  return all
    .filter((d) => d.kind === 'audiooutput' && d.label !== '' && !['', 'default', 'communications'].includes(d.deviceId))
    .map((d) => ({ id: d.deviceId, label: d.label }))
}

type OutputPicker = MediaDevices & { selectAudioOutput?: () => Promise<MediaDeviceInfo> }

/** Firefox has its own list of output devices, and it needs no microphone permission. */
export const hasOutputPicker = () => !!(navigator.mediaDevices as OutputPicker | undefined)?.selectAudioOutput

/** Opens the list of Firefox. Null when the user selects nothing. */
export async function pickOutput(): Promise<OutputDevice | null> {
  return (navigator.mediaDevices as OutputPicker).selectAudioOutput!().then(
    (d) => ({ id: d.deviceId, label: d.label }),
    () => null,
  )
}

/** Asks for the microphone permission, which gives the names of the output devices. The microphone stops at once. */
export async function allowOutputNames(): Promise<void> {
  const stream = await navigator.mediaDevices.getUserMedia({ audio: true })
  stream.getTracks().forEach((t) => t.stop())
}

interface SpeakerOptions {
  url: (codec: Codec) => string
  volume: number
  device: OutputDevice | null
  onState: (state: SpeakerState) => void
  /** The selected device is not there: the sound uses the system default. */
  onMissing: (missing: boolean) => void
}

/** Listens to one den from its construction to close(). It connects again after each end that is not final. */
export class Speaker {
  private readonly opts: SpeakerOptions
  private readonly ctx: SinkContext
  private readonly gain: GainNode
  private readonly player: Player
  private readonly bestCodec = bestCodec()
  private usePCM = false
  private device: OutputDevice | null
  private routing: Promise<void> = Promise.resolve()
  /** The id of the device that plays now; empty: the system default. */
  private at = ''
  private stream?: { node: MediaStreamAudioDestinationNode; el: HTMLAudioElement }
  /** Ends the connection that is open or starts. */
  private hangUp: (() => void) | null = null
  private attempt = 0
  private retry?: number
  private readonly blockedTimer: number
  private closed = false

  constructor(opts: SpeakerOptions) {
    this.opts = opts
    this.device = opts.device
    this.ctx = new AudioContext({ sampleRate: RATE, latencyHint: 'interactive' })
    this.gain = this.ctx.createGain()
    this.gain.gain.value = opts.volume
    this.gain.connect(this.ctx.destination)
    this.player = new Player(this.ctx, this.gain)
    this.ctx.addEventListener('statechange', this.follow)
    navigator.mediaDevices?.addEventListener?.('devicechange', this.route)
    opts.onState({ kind: 'connecting' })
    // The browser can wait for the first click or key anywhere on the page.
    document.addEventListener('pointerdown', this.resume, true)
    document.addEventListener('keydown', this.resume, true)
    this.blockedTimer = window.setTimeout(() => {
      if (this.ctx.state !== 'running') this.follow()
    }, BLOCKED_MS)
    this.resume()
    if (this.ctx.state === 'running') this.follow()
    if (this.device) this.route()
  }

  close() {
    this.closed = true
    this.hangUp?.()
    window.clearTimeout(this.retry)
    window.clearTimeout(this.blockedTimer)
    document.removeEventListener('pointerdown', this.resume, true)
    document.removeEventListener('keydown', this.resume, true)
    this.ctx.removeEventListener('statechange', this.follow)
    navigator.mediaDevices?.removeEventListener?.('devicechange', this.route)
    this.stream?.el.pause()
    void this.ctx.close().catch(() => {})
  }

  setVolume(volume: number) {
    this.gain.gain.value = volume
  }

  setDevice(device: OutputDevice | null) {
    this.device = device
    this.route()
  }

  /** Connects again now, for example after the user installed the sound server. */
  again() {
    if (this.hangUp || this.closed) return
    this.attempt = 0
    this.follow()
  }

  /** The sound starts only when the browser permits it. A click permits it. */
  readonly resume = () => {
    if (this.ctx.state !== 'running') void this.ctx.resume().catch(() => {})
  }

  /** Connects while the browser plays, and never without it. */
  private readonly follow = () => {
    if (this.closed) return
    if (this.ctx.state !== 'running') {
      this.hangUp?.()
      window.clearTimeout(this.retry)
      this.opts.onState({ kind: 'blocked' })
    } else if (!this.hangUp) {
      window.clearTimeout(this.retry)
      this.opts.onState({ kind: 'connecting' })
      this.connect()
    }
  }

  private connect() {
    let ws: WebSocket | undefined
    let decoder: Decoder | undefined
    let watch: number | undefined
    let started = 0
    let ended = false
    const end = () => {
      ended = true
      this.hangUp = null
      window.clearInterval(watch)
      decoder?.close()
      if (ws) {
        ws.onmessage = ws.onclose = null
        ws.close()
      }
    }
    const lost = (code = 0) => {
      if (ended) return
      end()
      if (code === NO_SERVER || code === TOO_MANY) {
        this.opts.onState({ kind: code === NO_SERVER ? 'no-server' : 'too-many' })
        return
      }
      if (started && Date.now() - started > STEADY_MS) this.attempt = 0
      this.attempt++
      this.opts.onState({ kind: 'reconnecting', attempt: this.attempt })
      this.retry = window.setTimeout(() => this.connect(), reconnectDelay(this.attempt))
    }
    this.hangUp = end

    void this.bestCodec.then((best) => {
      if (ended) return
      ws = new WebSocket(this.opts.url(this.usePCM ? 'pcm' : best))
      ws.binaryType = 'arraybuffer'
      const sock = ws
      let heard = Date.now()
      let seq = 0
      let ms = 0
      let unacked = 0
      let fresh = true
      const sink: Sink = (channels) => {
        this.player.push(channels, fresh)
        fresh = false
      }
      const ack = () => {
        const msg = new DataView(new ArrayBuffer(5))
        msg.setUint8(0, ACK)
        msg.setUint32(1, seq)
        sock.send(msg.buffer)
        unacked = 0
      }
      watch = window.setInterval(() => {
        // A suspended computer or a dead line: no close comes for minutes.
        if (Date.now() - heard > (started ? SILENT_MS : START_MS)) lost()
      }, 1000)
      ws.onclose = (e) => lost(e.code)
      ws.onmessage = (e: MessageEvent<string | ArrayBuffer>) => {
        heard = Date.now()
        if (typeof e.data === 'string') {
          const { codec } = JSON.parse(e.data) as { codec: string }
          decoder =
            codec === 'opus'
              ? opusDecoder(sink, () => {
                  this.usePCM = true
                  lost()
                })
              : pcmDecoder(sink)
          started = heard
          this.opts.onState({ kind: 'on' })
          return
        }
        const view = new DataView(e.data)
        if (view.getUint8(0) !== AUDIO) {
          ack()
          return
        }
        const gotSeq = view.getUint32(1)
        const gotMs = view.getUint32(5)
        // The den sends no silence: the time jumps and the number does not. A jump of both is lost sound.
        if (gotSeq === seq + 1 && gotMs !== (ms + 20) >>> 0) fresh = true
        seq = gotSeq
        ms = gotMs
        if (++unacked >= ACK_EVERY) ack()
        decoder?.decode(new Uint8Array(e.data, 9), gotMs)
      }
    })
  }

  /** Sends the sound to the selected device, else to the system default. One change after the other. */
  private readonly route = () => {
    this.routing = this.routing.then(async () => {
      if (this.closed) return
      const device = this.device
      let want = device?.id ?? ''
      let missing = false
      if (device) {
        const list = await outputDevices()
        // A browser can give a device a new id, for example after its site data is gone.
        const found = list.find((d) => d.id === device.id) ?? list.find((d) => d.label === device.label)
        want = found?.id ?? want
        missing = list.length > 0 && !found
      }
      try {
        await this.sendTo(missing ? '' : want)
      } catch {
        missing = true
        await this.sendTo('').catch(() => {})
      }
      if (!this.closed) this.opts.onMissing(missing)
    })
  }

  private async sendTo(id: string) {
    if (id === this.at) return
    if (this.ctx.setSinkId) await this.ctx.setSinkId(id)
    else await this.sendToElement(id)
    this.at = id
  }

  private async sendToElement(id: string) {
    if (id === '') {
      this.stream?.el.pause()
      this.gain.disconnect()
      this.gain.connect(this.ctx.destination)
      return
    }
    const s = (this.stream ??= { node: this.ctx.createMediaStreamDestination(), el: new Audio() })
    s.el.srcObject = s.node.stream
    await s.el.setSinkId(id)
    await s.el.play()
    if (this.closed) {
      s.el.pause()
      return
    }
    this.gain.disconnect()
    this.gain.connect(s.node)
  }
}

export interface SoundPrefs {
  on: boolean
  /** 0 to 1. */
  volume: number
  device: OutputDevice | null
}

const KEY = 'knoll.sound'

/** The sound choices of this computer. The sound is off at the first visit. */
export function loadSoundPrefs(store: Storage = localStorage): SoundPrefs {
  let v: Partial<Record<keyof SoundPrefs, unknown>> = {}
  try {
    v = (JSON.parse(store.getItem(KEY) ?? '{}') as typeof v | null) ?? {}
  } catch {
    // Not JSON: the defaults.
  }
  const d = v.device as Partial<OutputDevice> | null | undefined
  return {
    on: v.on === true,
    volume: typeof v.volume === 'number' && v.volume >= 0 && v.volume <= 1 ? v.volume : 1,
    device: d && typeof d.id === 'string' && d.id !== '' && typeof d.label === 'string' ? { id: d.id, label: d.label } : null,
  }
}

export function saveSoundPrefs(p: SoundPrefs, store: Storage = localStorage) {
  try {
    store.setItem(KEY, JSON.stringify(p))
  } catch {
    // Storage full or blocked: the choice lasts for this page only.
  }
}
