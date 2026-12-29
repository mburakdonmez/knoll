import { reconnectDelay } from './displayPrefs'

// The sound of a den: the speaker WebSocket of a node, the decoder and the playback (docs/ARCHITECTURE.md, Sound).
// It has no React: pages/den/SoundControl.tsx shows it.

/** The playback rate. PCM comes with half of it. */
export const RATE = 48_000

/** The buffer before the playback, in seconds: it starts small and grows after gaps. */
const TARGET_MIN = 0.06
const TARGET_MAX = 0.2
const TARGET_STEP = 0.04
/** The buffer after a gap. The frames that were late follow at once, and the slower speed fills the rest up to the target. */
const RESTART = 0.02
/** Sound above the target plus this is dropped, down to the target: the delay never grows. */
const SLACK = 0.1
/** The target shrinks by one step after this time without a gap. */
const CALM = 60

// The clock of a den can be wrong by more than 1 %, so the playback speed follows the level of the buffer. A level within
// LEVEL_OK of the target is jitter and changes nothing. LEVEL_SMOOTH and SPEED_LEARN are for each frame.
const SPEED_MAX = 0.02
const LEVEL_OK = 0.02
const LEVEL_SMOOTH = 0.04
const SPEED_LEVEL = 0.8
const SPEED_LEARN = 0.0032

type PlayerContext = Pick<BaseAudioContext, 'currentTime' | 'createBuffer' | 'createBufferSource'>

const clamp = (v: number, max: number) => Math.max(-max, Math.min(max, v))

const PHASES = 512

/**
 * Row p has the weights of taps samples for the position p / PHASES after the middle one: a sinc with a Hann window.
 * cut is the part of the frequencies that stays.
 */
function sinc(cut: number) {
  const taps = 2 * Math.ceil(8 / cut)
  const weights = new Float32Array((PHASES + 1) * taps)
  for (let p = 0; p <= PHASES; p++) {
    const row = weights.subarray(p * taps, (p + 1) * taps)
    for (let i = 0; i < taps; i++) {
      const d = p / PHASES - i + taps / 2 - 1
      const x = cut * d
      row[i] = cut * (Number.isInteger(x) ? Number(x === 0) : (Math.sin(Math.PI * x) / (Math.PI * x)) * (0.5 + 0.5 * Math.cos((2 * Math.PI * d) / taps)))
    }
  }
  return { taps, weights }
}

const ALL = sinc(1)

/**
 * Changes the speed of a stream of pieces, also across the joints, so a joint makes no click. Speed 1 changes no sample.
 * A speed of 2 also gives half of the sample rate: cut then removes the frequencies that the lower rate does not have.
 */
export class Stretch {
  private readonly taps: number
  private readonly weights: Float32Array
  /** The last taps - 1 samples of each channel. */
  private readonly tail: Float32Array<ArrayBuffer>[] = []
  /** The position of the next output sample in the piece, in samples. */
  private at = 0

  constructor(cut = 1) {
    const { taps, weights } = cut === 1 ? ALL : sinc(cut)
    this.taps = taps
    this.weights = weights
  }

  /** The number of samples that the next piece of n samples gives. */
  count(n: number, speed: number): number {
    return Math.ceil((n - this.at) / speed)
  }

  /** Writes channel ch of a piece to out, which has count() samples. */
  write(piece: Float32Array<ArrayBuffer>, ch: number, speed: number, out: Float32Array<ArrayBuffer>) {
    const { taps, weights } = this
    const n = piece.length
    const x = new Float32Array(n + taps - 1)
    if (this.tail[ch]) x.set(this.tail[ch])
    x.set(piece, taps - 1)
    for (let i = 0; i < out.length; i++) {
      const pos = this.at + i * speed
      const k = Math.min(Math.floor(pos), n - 1)
      const row = Math.round((pos - k) * PHASES) * taps
      let sum = 0
      for (let j = 0; j < taps; j++) sum += x[k + j] * weights[row + j]
      out[i] = sum
    }
    this.tail[ch] = x.subarray(n)
  }

  /** Goes to the next piece, after write for each channel. */
  next(n: number, count: number, speed: number) {
    this.at = Math.max(0, this.at + count * speed - n)
  }
}

/** Plays decoded sound without gaps, a short time after it comes. The clock is the one of the audio device. */
export class Player {
  target = TARGET_MIN
  speed = 1
  /** The smooth level of the buffer, in seconds. */
  private level = 0
  /** The error of the den clock, as a part of the speed. */
  private learned = 0
  private readonly stretch = new Stretch()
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
    // The den says what is silence, so a full buffer drops the sound also then.
    if (ahead <= 0 || (fresh && ahead < this.target)) {
      const gap = this.next > 0 && !fresh
      if (gap) {
        this.target = Math.min(TARGET_MAX, this.target + TARGET_STEP)
        this.lastGap = now
      } else if (now - this.lastGap > CALM) {
        this.target = Math.max(TARGET_MIN, this.target - TARGET_STEP)
      }
      this.dropping = false
      this.next = Math.ceil((now + (gap ? RESTART : this.target)) * RATE) / RATE
      this.level = this.target
    } else if (ahead > this.target + SLACK) {
      this.dropping = true
    } else if (ahead <= this.target) {
      this.dropping = false
    }
    if (this.dropping) return
    this.level += (this.next - now - this.level) * LEVEL_SMOOTH
    const off = this.level - this.target
    const wrong = off - clamp(off, LEVEL_OK)
    this.learned = clamp(this.learned + wrong * SPEED_LEARN, SPEED_MAX)
    this.speed = 1 + clamp(this.learned + wrong * SPEED_LEVEL, SPEED_MAX)

    const samples = this.stretch.count(channels[0].length, this.speed)
    const buffer = this.ctx.createBuffer(channels.length, samples, RATE)
    channels.forEach((c, i) => this.stretch.write(c, i, this.speed, buffer.getChannelData(i)))
    this.stretch.next(channels[0].length, samples, this.speed)
    const src = this.ctx.createBufferSource()
    src.buffer = buffer
    src.connect(this.out)
    src.start(this.next)
    this.next += samples / RATE
  }
}

export type Codec = 'opus' | 'pcm'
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
  /** The den or its engine does not answer. The next try comes after minutes. */
  | { kind: 'no-answer' }
  /** The den has no sound server. */
  | { kind: 'no-server' }
  /** The den has too many listeners. */
  | { kind: 'too-many' }
  /** The node cannot reach the sound port of the den: an old den on some engines. */
  | { kind: 'no-port' }
  /** Another program in the den has the sound port. */
  | { kind: 'port-busy' }

/** Close codes of the speaker WebSocket (internal/nodeapi/sound.go) that wait for the user. */
export const PROBLEMS = { 4010: 'no-server', 4011: 'too-many', 4013: 'no-port', 4014: 'port-busy' } as const

export const AUDIO = 1
export const ACK = 3
/** The helper in the den can need this long for its start. After it, a heartbeat comes each second. */
export const START_MS = 40_000
export const SILENT_MS = 5000
/** A connection that lived this long starts the waits before a reconnect again at 1 s. */
const STEADY_MS = 10_000
/** The wait after a start without an answer, which took longer than STEADY_MS. It doubles up to the maximum. Each start
 * is one more exec in the engine, and an engine that hangs collects them. */
const NO_ANSWER_MS = 60_000
const NO_ANSWER_MAX_MS = 300_000
/** The browser blocks the sound when its audio does not run for this long. */
const BLOCKED_MS = 1000
/** The same after a click or a key on the page: then the browser permits the sound, but Firefox needs up to 2 s to start. */
const SLOW_START_MS = 4000

/** A sound device of this computer. */
export interface OutputDevice {
  id: string
  label: string
}

// setSinkId of an AudioContext is not in the DOM types yet.
type SinkContext = AudioContext & { setSinkId?: (id: string) => Promise<void> }

/** Whether a click or a key came since the page load. Undefined: the browser does not tell. */
const clicked = () => (navigator.userActivation as UserActivation | undefined)?.hasBeenActive

/** False when this browser only follows the output of the system. */
export const canSelectOutput = () =>
  (typeof AudioContext !== 'undefined' && 'setSinkId' in AudioContext.prototype) ||
  (typeof HTMLMediaElement !== 'undefined' && 'setSinkId' in HTMLMediaElement.prototype)

/** The output devices with a name. named: the browser gives the names, so a device that is not in the list is not there. */
async function outputs(): Promise<{ list: OutputDevice[]; named: boolean }> {
  const all = (await navigator.mediaDevices?.enumerateDevices().catch(() => [])) ?? []
  const named = all.filter((d) => d.kind === 'audiooutput' && d.label !== '')
  // Chrome lists the system default also as "default" and "communications".
  const list = named.filter((d) => !['', 'default', 'communications'].includes(d.deviceId))
  return { list: list.map((d) => ({ id: d.deviceId, label: d.label })), named: named.length > 0 }
}

/** The output devices with a name. Empty without HTTPS, and before the browser may give the names. */
export const outputDevices = async () => (await outputs()).list

/** Finds device in list. A browser can give a device a new id, for example after its site data is gone. */
export const findOutput = (list: OutputDevice[], device: OutputDevice) =>
  list.find((d) => d.id === device.id) ?? list.find((d) => d.label === device.label)

type OutputPicker = MediaDevices & { selectAudioOutput?: (o?: { deviceId: string }) => Promise<MediaDeviceInfo> }

/** Firefox has its own list of output devices, and it needs no microphone permission. */
export const hasOutputPicker = () => !!(navigator.mediaDevices as OutputPicker | undefined)?.selectAudioOutput

/**
 * Opens the list of Firefox. Null when the user selects nothing. Undefined when Firefox did not ask, because no click
 * came before: Shift, Escape and other keys do not count as one. Firefox shows no list for a device that the user
 * selected before on this address and that is connected.
 */
export async function pickOutput(device?: OutputDevice): Promise<OutputDevice | null | undefined> {
  return (navigator.mediaDevices as OutputPicker).selectAudioOutput!(device && { deviceId: device.id }).then(
    (d) => ({ id: d.deviceId, label: d.label }),
    (err: unknown) => (err instanceof DOMException && err.name === 'InvalidStateError' ? undefined : null),
  )
}

/** Asks for the microphone permission, which gives the names of the output devices. The microphone stops at once. */
export async function allowOutputNames(): Promise<void> {
  const stream = await navigator.mediaDevices.getUserMedia({ audio: true })
  stream.getTracks().forEach((t) => t.stop())
}

/** What happened to the selected output device. For all but 'ok', the sound uses the system default. */
export type OutputState =
  /** The sound uses it, or the user selected none. */
  | 'ok'
  /** It is not connected. */
  | 'gone'
  /** The browser does not use it before the page may use the microphone. */
  | 'hidden'
  /** The browser wants a click before it uses it. */
  | 'click'
  /** It does not open. */
  | 'failed'

/** The devices that Firefox gave to this page, and the ones that it was asked for by itself. Its permission also belongs
 * to the page, and not to one Speaker. */
const pages = new WeakMap<MediaDevices, { seen: Set<string>; asked: Set<string> }>()

function firefoxPage() {
  let page = pages.get(navigator.mediaDevices)
  if (!page) pages.set(navigator.mediaDevices, (page = { seen: new Set(), asked: new Set() }))
  return page
}

interface SpeakerOptions {
  url: (codec: Codec) => string
  volume: number
  device: OutputDevice | null
  onState: (state: SpeakerState) => void
  onOutput: (state: OutputState) => void
  /** The user selected another device in the list of Firefox. */
  onDevice: (device: OutputDevice) => void
}

/** Listens to one den from its construction to close(). It connects again after each end that is not final. */
export class Speaker {
  private readonly opts: SpeakerOptions
  private readonly ctx: SinkContext
  private readonly gain: GainNode
  private readonly bestCodec = bestCodec()
  private usePCM = false
  private device: OutputDevice | null
  private output: OutputState = 'ok'
  /** The id that the browser has now for the selected device. */
  private found = ''
  private routing: Promise<void> = Promise.resolve()
  /** The number of changes of the output device that run now. */
  private switching = 0
  /** use() runs. */
  private using = false
  /** The id of the device that plays now; empty: the system default; null: it failed. */
  private at: string | null = ''
  private stream?: { node: MediaStreamAudioDestinationNode; el: HTMLAudioElement }
  /** Ends the connection that is open or starts. */
  private hangUp: (() => void) | null = null
  private attempt = 0
  /** The number of starts without an answer, one after the other. */
  private unanswered = 0
  private retry?: number
  /** Nothing connects before the browser plays. */
  private blocked = true
  private blockedTimer?: number
  /** The last state was 'blocked'. */
  private told = false
  /** The last time that the program started the audio again. */
  private woke = -Infinity
  private closed = false

  constructor(opts: SpeakerOptions) {
    this.opts = opts
    this.device = opts.device
    this.ctx = new AudioContext({ sampleRate: RATE, latencyHint: 'interactive' })
    this.gain = this.ctx.createGain()
    this.gain.gain.value = opts.volume
    this.gain.connect(this.ctx.destination)
    this.ctx.addEventListener('statechange', this.follow)
    this.ctx.addEventListener('error', this.failed)
    navigator.mediaDevices?.addEventListener?.('devicechange', this.route)
    opts.onState({ kind: 'connecting' })
    // The browser can wait for the first click or key anywhere on the page.
    document.addEventListener('pointerdown', this.resume, true)
    document.addEventListener('keydown', this.resume, true)
    document.addEventListener('click', this.gesture, true)
    document.addEventListener('keydown', this.gesture, true)
    this.follow()
    if (this.device) this.route()
  }

  close() {
    this.closed = true
    this.hangUp?.()
    window.clearTimeout(this.retry)
    window.clearTimeout(this.blockedTimer)
    document.removeEventListener('pointerdown', this.resume, true)
    document.removeEventListener('keydown', this.resume, true)
    document.removeEventListener('click', this.gesture, true)
    document.removeEventListener('keydown', this.gesture, true)
    this.ctx.removeEventListener('statechange', this.follow)
    this.ctx.removeEventListener('error', this.failed)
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
    if (this.hangUp || this.blocked || this.closed) return
    this.attempt = this.unanswered = 0
    this.start()
  }

  /**
   * Uses the selected device after the browser refused it. It runs in the handler of a click or a key. asked: the user
   * clicked a control that names the device and the microphone. Rejects without the permission for the microphone.
   */
  async use(asked: boolean): Promise<void> {
    const device = this.device
    if (!device || this.using || this.closed || this.output === 'ok' || this.output === 'gone') return
    const picker = hasOutputPicker()
    // Another click on the page opens no microphone, and it can open the list of Firefox only one time for each device.
    if (!asked && (this.output !== 'click' || (picker && firefoxPage().asked.has(device.id)))) return
    this.using = true
    try {
      if (picker) {
        firefoxPage().asked.add(device.id)
        const d = await pickOutput(device)
        if (d === undefined) {
          firefoxPage().asked.delete(device.id)
          return
        }
        if (d && this.device === device && !this.closed) {
          this.device = d
          if (d.id !== device.id) this.opts.onDevice(d)
        }
      } else if (this.output === 'hidden') {
        await allowOutputNames()
      } else {
        // WebKit looks for the click at the call of setSinkId, so nothing waits before it.
        await this.sendTo(this.found).catch(() => {})
      }
      this.route()
      await this.routing
    } finally {
      this.using = false
    }
  }

  private readonly gesture = () => void this.use(false).catch(() => {})

  /** The sound starts only when the browser permits it. A click permits it. */
  readonly resume = () => {
    this.wake()
    if (!this.told || clicked() === false) return
    // After the event: a click on the control must still find the state that the user saw.
    window.clearTimeout(this.blockedTimer)
    this.blockedTimer = window.setTimeout(() => {
      this.told = false
      this.opts.onState({ kind: 'connecting' })
      this.follow()
    })
  }

  private wake() {
    if (this.ctx.state !== 'running') void this.ctx.resume().catch(() => {})
  }

  /** Connects while the browser plays, and never without it. */
  private readonly follow = () => {
    if (this.closed) return
    window.clearTimeout(this.blockedTimer)
    if (this.ctx.state === 'running') {
      if (this.blocked) {
        this.blocked = false
        this.start()
      }
      return
    }
    // Chrome also suspends the audio while the output device changes, and after an error of the device. Then the program
    // may start it again, and the connection stays. One start each second: a device can fail again and again.
    const wake = !this.switching && Date.now() - this.woke >= BLOCKED_MS
    if (wake) {
      this.woke = Date.now()
      this.wake()
    }
    this.blockedTimer = window.setTimeout(() => {
      // Only a start that did not help says that the browser blocks the sound.
      if (this.switching || !wake) return this.follow()
      this.blocked = this.told = true
      this.hangUp?.()
      window.clearTimeout(this.retry)
      this.opts.onState({ kind: 'blocked' })
    }, wake && clicked() ? SLOW_START_MS : BLOCKED_MS)
  }

  private start() {
    window.clearTimeout(this.retry)
    this.told = false
    this.opts.onState({ kind: 'connecting' })
    this.connect()
  }

  private connect() {
    let ws: WebSocket | undefined
    let decoder: Decoder | undefined
    let watch: number | undefined
    /** The time when the node took the connection. Only then it starts a helper in the den. */
    let opened = 0
    let started = 0
    let ended = false
    // Its own output and buffer: nothing of this connection plays after its end, and the next one starts new.
    const out = this.ctx.createGain()
    out.connect(this.gain)
    const player = new Player(this.ctx, out)
    const end = () => {
      ended = true
      this.hangUp = null
      window.clearInterval(watch)
      out.disconnect()
      decoder?.close()
      if (ws) {
        ws.onopen = ws.onmessage = ws.onclose = null
        ws.close()
      }
    }
    const lost = (code = 0) => {
      if (ended) return
      end()
      if (code in PROBLEMS) {
        this.opts.onState({ kind: PROBLEMS[code as keyof typeof PROBLEMS] })
        return
      }
      if (started) this.unanswered = 0
      else if (opened && Date.now() - opened > STEADY_MS) {
        this.opts.onState({ kind: 'no-answer' })
        this.retry = window.setTimeout(() => this.start(), Math.min(NO_ANSWER_MS * 2 ** this.unanswered++, NO_ANSWER_MAX_MS))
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
      let fresh = true
      const sink: Sink = (channels) => {
        player.push(channels, fresh)
        fresh = false
      }
      const ack = () => {
        const msg = new DataView(new ArrayBuffer(5))
        msg.setUint8(0, ACK)
        msg.setUint32(1, seq)
        sock.send(msg.buffer)
      }
      watch = window.setInterval(() => {
        // A suspended computer or a dead line: no close comes for minutes.
        if (Date.now() - heard > (started ? SILENT_MS : START_MS)) lost()
      }, 1000)
      ws.onopen = () => (opened = Date.now())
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
        ack()
        decoder?.decode(new Uint8Array(e.data, 9), gotMs)
      }
    })
  }

  /** Sends the sound to the selected device, else to the system default. One change after the other. */
  readonly route = () => {
    this.routing = this.routing.then(() => this.settle(false))
  }

  /** The output device failed, for example because it is unplugged. The browser follows the system default by itself. */
  private readonly failed = () => {
    if (this.at === '') return
    this.at = null
    this.routing = this.routing.then(() => this.settle(true))
  }

  private async settle(failed: boolean) {
    if (this.closed) return
    const device = this.device
    let output: OutputState = 'ok'
    if (device) {
      const { list, named } = await outputs()
      const found = findOutput(list, device)
      this.found = found?.id ?? device.id
      const picker = hasOutputPicker()
      if (found && picker) firefoxPage().seen.add(device.id)
      // Firefox gives only the devices that the user selected on this page.
      const known = picker ? firefoxPage().seen.has(device.id) : named
      if (known && !found) output = 'gone'
      else if (failed) output = 'failed'
      else {
        await this.sendTo(this.found).catch((err: unknown) => {
          const click = picker || (err instanceof DOMException && err.name === 'NotAllowedError')
          output = !known && !picker ? 'hidden' : click ? 'click' : 'failed'
        })
      }
    }
    if (!device || output !== 'ok') await this.sendTo('').catch(() => {})
    if (this.closed) return
    // Chrome does not start the audio again after a device that failed or that it refused.
    if (!this.blocked) this.wake()
    this.output = output
    this.opts.onOutput(output)
  }

  private async sendTo(id: string) {
    if (id === this.at) return
    this.switching++
    try {
      if (this.ctx.setSinkId) await this.ctx.setSinkId(id)
      else await this.sendToElement(id)
      this.at = id
    } finally {
      this.switching--
    }
  }

  private async sendToElement(id: string) {
    if (id === '') {
      this.stream?.el.pause()
      this.gain.disconnect()
      this.gain.connect(this.ctx.destination)
      return
    }
    let s = this.stream
    if (!s) {
      s = this.stream = { node: this.ctx.createMediaStreamDestination(), el: new Audio() }
      s.el.srcObject = s.node.stream
    }
    // WebKit looks for the click at both calls. A device that comes back needs no new click: the element still has it.
    const sent = s.el.sinkId === id ? undefined : s.el.setSinkId(id)
    await Promise.all([sent, s.el.play()])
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

/** Saves only the choices of change: another window can have saved the others. */
export function saveSoundPrefs(change: Partial<SoundPrefs>, store: Storage = localStorage) {
  try {
    store.setItem(KEY, JSON.stringify({ ...loadSoundPrefs(store), ...change }))
  } catch {
    // Storage full or blocked: the choice lasts for this page only.
  }
}
