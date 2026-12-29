import { ACK, AUDIO, PROBLEMS, RATE, SILENT_MS, START_MS, Stretch, type Codec, type OutputDevice as Device } from './speaker'
// Not inlined: the page may load no script from a data: URL.
import workletUrl from './microphone.worklet.js?url&no-inline'

// The microphone of the user in a den: the capture, the encoder and the microphone WebSocket of a node
// (docs/ARCHITECTURE.md, Sound). It has no React: pages/den/MicrophoneControl.tsx shows it.
//
// A Microphone starts in its constructor and ends one time. It never connects again and never takes another device by
// itself, so only a click on a control that makes a new one turns the microphone on.

/** Why the microphone is off, when the user did not turn it off. */
export type MicrophoneEnd =
  /** The page has no HTTPS, so the browser gives no microphone. */
  | 'insecure'
  | 'unsupported'
  /** The user, the browser or the system refused. */
  | 'denied'
  | 'none'
  /** Another program uses it, or it does not open. */
  | 'busy'
  /** The selected device is not connected. */
  | 'gone'
  /** Only the name of the selected device is connected, with another id, or two devices have its id. */
  | 'unclear'
  /** The browser opened another device than the selected one. */
  | 'other'
  /** The browser does not say which device is the system default. */
  | 'unknown-default'
  /** The device went away while it was on. */
  | 'unplugged'
  /** The system has another default device now, or moved the microphone to another one. */
  | 'default-changed'
  /** Linux: a new device is there, and the system can move the microphone to it. */
  | 'new-device'
  /** The browser did not say in time which devices are there. */
  | 'slow'
  /** The user closed the window of the desktop app, or hid the app. Its page stays loaded. */
  | 'window-closed'
  /** The user has no action use on the den any more. */
  | 'no-use'
  /** The den is gone, or the user has no access to it any more. */
  | 'no-access'
  /** No sound came from the browser for some time. */
  | 'asleep'
  | 'failed'
  /** The node sent something that is not in the protocol. */
  | 'wrong-message'
  | 'no-server'
  | 'too-many'
  /** The node cannot reach the sound port of the den: an old den on some engines. */
  | 'no-port'
  /** Another program in the den has the sound port. */
  | 'port-busy'
  | 'den-stopped'
  | 'sound-ended'
  | 'lost'

export type MicrophoneState =
  | { kind: 'off'; why?: MicrophoneEnd }
  /** The browser can ask the user now. */
  | { kind: 'asking' }
  /** The device is open. Nothing goes to the den yet. */
  | { kind: 'connecting' }
  /** The den hears the device with the name label. */
  | { kind: 'on'; label: string }

/** Close codes of the node (internal/nodeapi/sound.go). */
const ENDS: Record<number, MicrophoneEnd> = { ...PROBLEMS, 4003: 'den-stopped', 4012: 'sound-ended' }

/** The desktop app sends this event to a page before its window hides (desktop/internal/launch/closed.go). */
export const WINDOW_CLOSED = 'knoll:window-closed'

const FRAME_MS = 20
/** Frames without an ack. The sound after them is dropped: 500 ms. */
const IN_FLIGHT = 25
/** The capture gives sound each 10 ms, and a timer runs before it. After a longer gap, the computer slept. */
const ASLEEP_MS = 3000
/** The time between two calls of onWatch. */
const WATCH_MS = 5000
/** At most this much sound waits (ms), for a slow answer. Older sound is of no use. */
const MOST_WAIT_MS = 1000
/** The microphone ends when no sound could leave the page in this time. */
const STUCK_MS = 3000
/** The time for the list of the devices in the start. */
const LIST_MS = 10_000

const has = (name: string) => navigator.userAgent.includes(name)
/** A desktop with Linux: the system can move the microphone, and the browser does not always tell it. */
export const systemMovesMicrophone = () => has('Linux') && !has('Android')
const webkit = () => has('AppleWebKit') && !has('Chrome')

/**
 * How the sound waits in the page, because the system can move the microphone to another device. A piece of sound leaves
 * when it waited for `wait`, and when two looks at the devices, one after the other, found the device and began after it.
 * All times are in ms.
 */
interface Caution {
  /** The time between two looks. */
  look: number
  /** The looks may be this much older than the sound. Infinity: the sound needs no look. */
  lead: number
  wait: number
}

function caution(): Caution {
  // PipeWire moves the stream of Firefox when its device goes away. Firefox gives no list to a window without the focus, so
  // a look must hold nothing back. But it ends the track less than 300 ms later, and then the waiting sound goes away. The
  // other sound needs more than 50 ms to come to the page.
  if (has('Linux') && has('Firefox')) return { look: 500, lead: Infinity, wait: 250 }
  // Chromium and WebKitGTK: PulseAudio and PipeWire move the stream at once, and the end of the track can come seconds
  // later. The wait lets the sound flow evenly between the looks.
  if (has('Linux')) return { look: 50, lead: 0, wait: 140 }
  // Safari 17.4 to 26.3 moves the track when the default device goes away. The list is right 200 ms before the first sound of
  // the other device, so the sound does not have to wait for a newer look.
  if (webkit()) return { look: 50, lead: 150, wait: 0 }
  // The others open the device of the id, and end the track when it goes away.
  return { look: 500, lead: Infinity, wait: 0 }
}
/** The time of a look that did not take place. */
const NEVER = -Number.MAX_VALUE
// Chromium runs the capture on the clock of the output device. When that one wakes, or the browser stops for some time, the
// capture stands still. After BREAK_MS, sound is lost, and the source keeps the rest of it as a delay.
const BREAK_MS = 200
/** The sound flows after this time without a break. */
const STEADY_MS = 500
/** A browser with a break again and again starts after this time. */
const UNSTEADY_MS = 5000
/** The microphone ends when no sound comes in this time after the header. */
const NO_SOUND_MS = 10_000

// Date.now() goes back when somebody corrects the clock of the computer. performance.now() can stand still in a sleep.
/** Something that runs every ms is due. */
const due = (now: number, then: number, ms: number) => now < then || now - then >= ms
/** A limit of ms is over. A step back that is as long counts too, but not a small correction. */
const over = (now: number, then: number, ms: number) => Math.abs(now - then) > ms

const CLEAN = { echoCancellation: true, noiseSuppression: true, autoGainControl: true }

const listen = (id?: string) =>
  navigator.mediaDevices.getUserMedia({ audio: id === undefined ? CLEAN : { ...CLEAN, deviceId: { exact: id } } })
const stop = (stream: MediaStream) => stream.getTracks().forEach((t) => t.stop())

/** Chrome also lists the system default under these ids. */
const DEFAULTS = ['default', 'communications']

/**
 * The microphones with a name, and the one that is the system default. Empty before the browser may give the names. none:
 * this computer has no microphone.
 */
async function inputs(): Promise<{ list: Device[]; standard?: Device; none: boolean }> {
  const all = ((await navigator.mediaDevices?.enumerateDevices().catch(() => [])) ?? []).filter((d) => d.kind === 'audioinput')
  const named = all.filter((d) => d.label !== '')
  const none = all.length === 0
  const list = named.filter((d) => d.deviceId !== '' && !DEFAULTS.includes(d.deviceId)).map((d) => ({ id: d.deviceId, label: d.label }))
  // Chrome names the default "Default - <name of the device>", and only "Default" on Linux. Firefox and Safari list the
  // default first.
  const entry = named.find((d) => d.deviceId === 'default')
  if (!entry) return { list, standard: list[0], none }
  const same = named.filter((d) => !DEFAULTS.includes(d.deviceId) && entry.label.endsWith(d.label))
  const real = same.find((d) => d.groupId === entry.groupId) ?? same[0]
  return { list, standard: real && list.find((d) => d.id === real.deviceId), none }
}

/** The microphones of this computer. Empty without HTTPS, and before the browser may give the names. */
export const microphones = async () => (await inputs()).list

/** Why this page can never use a microphone; null when it can. */
export function noMicrophone(): 'insecure' | 'unsupported' | null {
  if (!navigator.mediaDevices?.getUserMedia) return window.isSecureContext ? 'unsupported' : 'insecure'
  return typeof AudioWorkletNode === 'undefined' ? 'unsupported' : null
}

/** An end with a reason, for the parts that throw. */
class Ended extends Error {
  readonly why: MicrophoneEnd
  constructor(why: MicrophoneEnd) {
    super(why)
    this.why = why
  }
}

/** Why the browser did not open a device. */
export function reason(err: unknown): MicrophoneEnd {
  if (err instanceof Ended) return err.why
  switch (err instanceof DOMException ? err.name : '') {
    case 'NotAllowedError':
    case 'SecurityError':
      return 'denied'
    case 'NotFoundError':
      return 'none'
    case 'OverconstrainedError':
      return 'gone'
    case 'NotReadableError':
    case 'AbortError':
      return 'busy'
  }
  return 'failed'
}

// OverconstrainedError is no DOMException in some browsers.
const missing = (err: unknown) => ['OverconstrainedError', 'NotFoundError'].includes((err as { name?: string } | null)?.name ?? '')

interface Encoder {
  encode(frame: Float32Array<ArrayBuffer>, ms: number): void
  close(): void
}
type Sink = (payload: Uint8Array) => void

const OPUS: AudioEncoderConfig = { codec: 'opus', sampleRate: RATE, numberOfChannels: 1, bitrate: 40_000, opus: { frameDuration: FRAME_MS * 1000 } }
/** The Opus encoder of this browser failed one time. */
let opusFailed = false

/** WebCodecs is not in old browsers. */
async function bestCodec(): Promise<Codec> {
  if (opusFailed || typeof AudioEncoder === 'undefined') return 'pcm'
  return AudioEncoder.isConfigSupported(OPUS).then(
    (s) => (s.supported ? 'opus' : 'pcm'),
    () => 'pcm',
  )
}

function opusEncoder(sink: Sink, failed: () => void): Encoder {
  const enc = new AudioEncoder({
    output: (chunk) => {
      const payload = new Uint8Array(chunk.byteLength)
      chunk.copyTo(payload)
      sink(payload)
    },
    error: () => {
      opusFailed = true
      failed()
    },
  })
  enc.configure(OPUS)
  return {
    encode: (frame, ms) => {
      const data = new AudioData({ format: 'f32-planar', sampleRate: RATE, numberOfFrames: frame.length, numberOfChannels: 1, timestamp: ms * 1000, data: frame })
      enc.encode(data)
      data.close()
    },
    close: () => {
      if (enc.state !== 'closed') enc.close()
    },
  }
}

/** 16 bit mono at 24 kHz. */
export function pcmEncoder(sink: Sink): Encoder {
  return {
    encode: (frame) => {
      const v = new DataView(new ArrayBuffer(2 * frame.length))
      frame.forEach((x, i) => v.setInt16(2 * i, Math.round(Math.max(-1, Math.min(1, x)) * 32767), true))
      sink(new Uint8Array(v.buffer))
    },
    close: () => {},
  }
}

/** The codec in the first message of the node. */
function readCodec(text: string): Codec {
  const { codec } = JSON.parse(text) as { codec?: unknown }
  if (codec !== 'opus' && codec !== 'pcm') throw new Error('unknown codec')
  return codec
}

interface MicrophoneOptions {
  url: (codec: Codec) => string
  /** null: the system default. */
  device: Device | null
  onState: (state: MicrophoneState) => void
  /** The loudest sample (0 to 1) of the sound that the den got. */
  onLevel: (peak: number) => void
  /** Runs every 5 s while the microphone records, also in a hidden page: the sound is its clock, and no timer. */
  onWatch: () => void
}

export class Microphone {
  private readonly opts: MicrophoneOptions
  private closed = false
  private stream?: MediaStream
  private ctx?: AudioContext
  private source?: MediaStreamAudioSourceNode
  private ws?: WebSocket
  private encoder?: Encoder
  private stretch?: Stretch
  private watch?: number
  /** The device that runs, and whether it runs because it is the system default. */
  private running = ''
  private standard = false
  /** What the track says about its device. */
  private records = ''
  private looking = false
  private looked = 0
  /** The ids of the last list. */
  private known?: string[]
  private readonly caution = caution()
  /** The sound that waits for the looks, the oldest first, with the time when the page got it. */
  private waiting: { piece: Float32Array<ArrayBuffer>; at: number }[] = []
  /** The start of the last look that found the device, and of the look before it. */
  private seen = NEVER
  private sure = NEVER
  /** The last time when sound left. */
  private passed = 0
  /** Ends a start whose list does not come. */
  private limit?: number
  /** The last message of the node. */
  private heard = Date.now()
  /** The last sound of the capture, or the last run of the timer before the microphone is on. */
  private awake = 0
  private watched = 0
  /** The time of the header of the node. */
  private header = 0
  /** The sound goes to the den. */
  private live = false
  /** Times of the thread of the sound: the first sound, the first one after the last break, and the last one. */
  private began = 0
  private flows = 0
  private last = 0
  /** The source can have old sound. */
  private behind = false
  /** The frame that fills now. */
  private frame = new Float32Array(0)
  private filled = 0
  private seq = 0
  private ms = 0
  /** Frames in the encoder and on the way, the oldest first. */
  private encoding: { seq: number; ms: number; peak: number }[] = []
  private sent: { seq: number; peak: number }[] = []

  constructor(opts: MicrophoneOptions) {
    this.opts = opts
    window.addEventListener('pagehide', this.leave)
    window.addEventListener(WINDOW_CLOSED, this.windowClosed)
    opts.onState({ kind: 'asking' })
    this.start().catch((err: unknown) => this.end(reason(err)))
  }

  /** Turns the microphone off. Without why, the user did it. */
  close(why?: MicrophoneEnd) {
    this.end(why)
  }

  private readonly leave = () => this.end()
  private readonly windowClosed = () => this.end('window-closed')

  private end(why?: MicrophoneEnd) {
    if (this.closed) return
    this.closed = true
    this.waiting = []
    window.clearInterval(this.watch)
    window.clearTimeout(this.limit)
    window.removeEventListener('pagehide', this.leave)
    window.removeEventListener(WINDOW_CLOSED, this.windowClosed)
    navigator.mediaDevices?.removeEventListener?.('devicechange', this.devices)
    if (this.stream) stop(this.stream)
    if (this.ws) {
      this.ws.onmessage = this.ws.onclose = null
      this.ws.close()
    }
    this.encoder?.close()
    if (this.ctx) {
      this.ctx.onstatechange = null
      void this.ctx.close().catch(() => {})
    }
    this.opts.onState({ kind: 'off', why })
  }

  /** Opens a device, unless the microphone is off again: the user can answer the browser after that. */
  private async listen(id?: string): Promise<MediaStream> {
    if (this.closed) throw new Ended('failed') // nobody sees it: the microphone is off
    const stream = await listen(id)
    if (this.closed) {
      stop(stream)
      throw new Ended('failed')
    }
    this.stream = stream
    return stream
  }

  /** Stops the device that is open, before another one opens. */
  private release() {
    if (this.stream) stop(this.stream)
    this.stream = undefined
  }

  private async start() {
    const no = noMicrophone()
    if (no) throw new Ended(no)
    const label = this.opts.device ? await this.openDevice(this.opts.device) : await this.openDefault()
    if (this.closed) return
    this.opts.onState({ kind: 'connecting' })
    navigator.mediaDevices.addEventListener?.('devicechange', this.devices)
    const track = this.stream!.getAudioTracks()[0]
    track.onended = () => this.end('unplugged')
    track.addEventListener('configurationchange', this.moved)
    this.records = this.device()
    await this.inTime(this.devices()) // a change before the listener, or two devices with this id
    if (this.closed) return
    const codec = await bestCodec()
    if (this.closed) return
    // The sample rate of the system: Firefox connects a microphone to no other rate.
    this.ctx = new AudioContext({ latencyHint: 'interactive' })
    this.connect(codec)
    await this.capture(this.ctx, label)
  }

  /** Opens the selected device, and never another one. Only the id decides: two devices can have the same name. */
  private async openDevice(device: Device): Promise<string> {
    try {
      await this.listen(device.id)
    } catch (err) {
      if (!missing(err)) throw err
      let { list } = await this.inTime(inputs())
      if (list.length === 0) {
        await this.listen() // the permission gives the names
        this.release()
        list = (await this.inTime(inputs())).list
      }
      if (!list.some((d) => d.id === device.id)) throw new Ended(list.some((d) => d.label === device.label) ? 'unclear' : 'gone')
      await this.listen(device.id)
    }
    const track = this.stream!.getAudioTracks()[0]
    const id = track.getSettings().deviceId
    if (id ? id !== device.id : track.label !== device.label) throw new Ended('other')
    this.running = id ?? device.id
    return track.label
  }

  /** Opens the system default as a fixed device, so that a new default is no new microphone. */
  private async openDefault(): Promise<string> {
    await this.listen()
    const { standard } = await this.inTime(inputs())
    if (this.closed) return ''
    this.running = this.stream!.getAudioTracks()[0].getSettings().deviceId ?? ''
    // Chrome changes the device behind the id "default" by itself, and does not always tell.
    if (DEFAULTS.includes(this.running)) {
      if (!standard) throw new Ended('unknown-default')
      this.release()
      await this.listen(standard.id)
      this.running = standard.id
    }
    // In Firefox, the user can select another device in the question of the browser.
    this.standard = this.running === standard?.id
    return this.stream!.getAudioTracks()[0].label
  }

  /** Firefox gives the list only to a window with the focus, so an answer can take any time. */
  private async inTime<T>(answer: Promise<T>): Promise<T> {
    this.limit = window.setTimeout(() => this.end('slow'), LIST_MS)
    try {
      return await answer
    } finally {
      window.clearTimeout(this.limit)
    }
  }

  private device(): string {
    const track = this.stream!.getAudioTracks()[0]
    return JSON.stringify([track.getSettings().deviceId, track.label])
  }

  /** Ends the microphone when its device is not there any more, or another one can record. True when it is there. */
  private readonly devices = async (): Promise<boolean> => {
    const { list, standard, none } = await inputs()
    if (this.closed) return false
    const same = list.filter((d) => d.id === this.running).length
    const { known } = this
    if (none || (list.length > 0 && same === 0)) this.end('unplugged')
    // Firefox gives two equal devices the same id. So nobody can say which one runs.
    else if (same > 1) this.end('unclear')
    // Firefox lists the monitor of each output too. A new screen or speaker is no new microphone.
    else if (known && list.some((d) => !known.includes(d.id) && !d.label.startsWith('Monitor of '))) this.end('new-device')
    else if (this.device() !== this.records || (this.standard && standard && standard.id !== this.running)) this.end('default-changed')
    if (this.closed || same === 0) return false
    if (systemMovesMicrophone()) {
      // The system moves a stream from its old default to the new one, also when the user selected the device by its name.
      if (!known) this.standard = standard?.id === this.running
      this.known = list.map((d) => d.id)
    }
    return true
  }

  /**
   * WebKit changed something about the track. On Linux, it moved the microphone to the new default. On macOS it can also be
   * the echo cancellation, so only new looks can tell.
   */
  private readonly moved = () => {
    if (has('Linux') && webkit()) return this.end('default-changed')
    this.seen = this.sure = NEVER
    void this.devices()
  }

  /** Asks for the devices. Chromium can tell a removal seconds later, or only after this question. */
  private look(now: number) {
    if (this.looking || !due(now, this.looked, this.caution.look)) return
    this.looked = now
    this.looking = true
    const began = performance.now()
    void this.devices()
      .then((there) => {
        if (!there) return
        // Chromium can answer with a search that runs already, for example for another page. So one answer can be older than
        // its question. The search of the next look started after the end of that one.
        this.sure = this.seen
        this.seen = began
        this.pass()
      })
      .finally(() => (this.looking = false))
  }

  /** Takes a piece of sound for the den. */
  private hear(piece: Float32Array<ArrayBuffer>) {
    const at = performance.now()
    this.passed ||= at
    this.waiting.push({ piece, at })
    while (this.waiting.length * piece.length > (MOST_WAIT_MS / 1000) * this.ctx!.sampleRate) this.waiting.shift()
    this.pass()
    if (this.caution.lead < Infinity && at - this.passed > STUCK_MS) this.end('slow')
  }

  /** Gives the sound to the encoder that does not have to wait any more. */
  private pass() {
    const { lead, wait } = this.caution
    const now = performance.now()
    for (let next; (next = this.waiting[0]) && now - next.at >= wait && next.at < this.sure + lead; ) {
      this.waiting.shift()
      this.passed = now
      this.add(next.piece)
    }
  }

  /** Ends after a sleep or without a message of the node. A browser slows the timers of a hidden page, so the sound and the messages call it too. */
  private check(now: number) {
    if (over(now, this.awake, ASLEEP_MS)) this.end('asleep')
    else if (over(now, this.heard, this.header ? SILENT_MS : START_MS)) this.end('lost')
  }

  private connect(codec: Codec) {
    const ws = new WebSocket(this.opts.url(codec))
    this.ws = ws
    ws.binaryType = 'arraybuffer'
    this.heard = this.awake = Date.now()
    this.watch = window.setInterval(() => {
      const now = Date.now()
      this.check(now)
      if (this.live) return
      this.awake = now
      if (this.header && over(now, this.header, NO_SOUND_MS)) this.end('asleep')
    }, 1000)
    ws.onclose = (e) => this.end(ENDS[e.code] ?? 'lost')
    ws.onmessage = (e: MessageEvent<string | ArrayBuffer>) => {
      this.heard = Date.now()
      if (typeof e.data === 'string') {
        // The node is not trusted: it sends one header.
        if (this.header) return this.end('wrong-message')
        this.header = this.heard
        let used: Codec
        try {
          used = readCodec(e.data)
        } catch {
          return this.end('wrong-message')
        }
        this.encode(used)
        return
      }
      // The header is the first message. Another one must not move the time limit of the start.
      if (!this.header) return this.end('wrong-message')
      if (this.live) this.check(this.heard)
      if (this.closed) return
      const v = new DataView(e.data)
      if (v.getUint8(0) === ACK) this.acked(v.getUint32(1))
    }
  }

  private encode(codec: Codec) {
    const rate = codec === 'opus' ? RATE : RATE / 2
    const speed = this.ctx!.sampleRate / rate
    this.stretch = speed === 1 ? undefined : new Stretch(speed > 1 ? 0.92 / speed : 1)
    this.frame = new Float32Array((rate * FRAME_MS) / 1000)
    this.encoder = codec === 'opus' ? opusEncoder(this.send, () => this.end('failed')) : pcmEncoder(this.send)
  }

  /** Runs while the den starts its helper, so that both wait at the same time. The sound goes nowhere before the sign. */
  private async capture(ctx: AudioContext, label: string) {
    await ctx.audioWorklet.addModule(workletUrl)
    if (this.closed) return
    const node = new AudioWorkletNode(ctx, 'knoll-microphone', { channelCount: 1, channelCountMode: 'explicit' })
    this.watched = this.looked = Date.now()
    node.port.onmessage = ({ data: { piece, at } }: MessageEvent<{ piece: Float32Array<ArrayBuffer>; at: number }>) => {
      if (this.closed) return
      const now = Date.now()
      this.check(now)
      if (this.closed) return
      this.awake = now
      if (due(now, this.watched, WATCH_MS)) {
        this.watched = now
        this.opts.onWatch()
      }
      this.look(now)
      this.flow(at, ctx, node)
      if (this.live) return this.hear(piece)
      if (!this.encoder || (this.behind && at - this.began < UNSTEADY_MS)) return
      this.live = true
      this.opts.onState({ kind: 'on', label })
    }
    node.onprocessorerror = () => this.end('failed')
    this.listenWith(ctx, node)
    node.connect(ctx.destination) // it plays nothing, but only a connected node runs in each browser
    await ctx.resume()
    if (this.closed) return
    ctx.onstatechange = () => {
      if (ctx.state !== 'running') this.end('asleep')
    }
  }

  private listenWith(ctx: AudioContext, node: AudioNode) {
    this.source?.disconnect()
    this.source = ctx.createMediaStreamSource(this.stream!)
    this.source.connect(node)
  }

  /** Looks for a break before the sound of the time at. When the sound flows again, a new source starts without old sound. */
  private flow(at: number, ctx: AudioContext, node: AudioNode) {
    this.began ||= at
    if (over(at, this.last, BREAK_MS)) {
      this.flows = at
      this.behind = true
    }
    this.last = at
    if (!this.behind || at - this.flows < STEADY_MS) return
    this.behind = false
    this.listenWith(ctx, node)
  }

  private add(sound: Float32Array<ArrayBuffer>) {
    let piece = sound
    if (this.stretch) {
      const speed = this.ctx!.sampleRate / (this.frame.length * (1000 / FRAME_MS))
      piece = new Float32Array(this.stretch.count(sound.length, speed))
      this.stretch.write(sound, 0, speed, piece)
      this.stretch.next(sound.length, piece.length, speed)
    }
    for (let from = 0; from < piece.length; ) {
      const part = piece.subarray(from, from + this.frame.length - this.filled)
      this.frame.set(part, this.filled)
      from += part.length
      this.filled += part.length
      if (this.filled < this.frame.length) return
      this.filled = 0
      this.full()
    }
  }

  private full() {
    const { frame, ms } = this
    const seq = ++this.seq
    this.ms += FRAME_MS
    // The den or the line is too slow. Old sound is of no use, so nothing collects here.
    if (this.encoding.length + this.sent.length >= IN_FLIGHT) return
    this.encoding.push({ seq, ms, peak: frame.reduce((m, x) => Math.max(m, Math.abs(x)), 0) })
    this.encoder!.encode(frame, ms)
  }

  private readonly send = (payload: Uint8Array) => {
    const frame = this.encoding.shift()
    if (!frame || this.closed) return
    const msg = new Uint8Array(9 + payload.length)
    const v = new DataView(msg.buffer)
    v.setUint8(0, AUDIO)
    v.setUint32(1, frame.seq)
    v.setUint32(5, frame.ms)
    msg.set(payload, 9)
    this.sent.push(frame)
    this.ws!.send(msg)
  }

  private acked(seq: number) {
    let peak = -1
    while (this.sent.length > 0 && this.sent[0].seq <= seq) peak = Math.max(peak, this.sent.shift()!.peak)
    if (peak >= 0) this.opts.onLevel(peak)
  }
}

const KEY = 'knoll.microphone'

/** The microphone that the user selected on this computer; null: the system default. Nothing else is saved. */
export function loadMicrophone(store: Storage = localStorage): Device | null {
  try {
    const d = JSON.parse(store.getItem(KEY) ?? 'null') as Partial<Device> | null
    return d && typeof d.id === 'string' && d.id !== '' && typeof d.label === 'string' ? { id: d.id, label: d.label } : null
  } catch {
    return null
  }
}

export function saveMicrophone(device: Device | null, store: Storage = localStorage) {
  try {
    if (device) store.setItem(KEY, JSON.stringify(device))
    else store.removeItem(KEY)
  } catch {
    // Storage full or blocked: the choice lasts for this page only.
  }
}
