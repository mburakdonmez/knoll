import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeAudio, FakeAudioContext, FakeSocket, lastContext, lastSocket, SinkAudioContext, stubActivation, stubDevices, stubElementSound, stubSound } from '../test/sound'
import { loadSoundPrefs, outputDevices, pcmDecoder, Player, saveSoundPrefs, Speaker, type OutputDevice, type OutputState, type SpeakerState } from './speaker'

const FRAME = 960
const frame = () => [new Float32Array(FRAME), new Float32Array(FRAME)]

function player() {
  const ctx = new FakeAudioContext()
  const p = new Player(ctx as unknown as AudioContext, {} as AudioNode)
  const end = () => {
    const l = ctx.planned[ctx.planned.length - 1]
    return l ? l.at + l.samples / 48000 : 0
  }
  /** The delay that a listener has now. */
  const ahead = () => end() - ctx.currentTime
  /** The planned pieces that do not follow the one before without a gap. */
  const breaks = () => ctx.planned.filter((x, i, l) => i > 0 && Math.abs(x.at - l[i - 1].at - l[i - 1].samples / 48000) > 1e-9).length
  return { ctx, p, ahead, breaks }
}

describe('Player', () => {
  it('plays frames with network jitter without a gap', () => {
    const { ctx, p, breaks } = player()
    const jitter = [0, 0.03, 0.01, 0.045, 0, 0.02]
    for (let i = 0; i < 300; i++) {
      ctx.currentTime = 1 + i * 0.02 + jitter[i % jitter.length]
      p.push(frame(), i === 0)
    }
    expect(ctx.planned[0].at).toBeCloseTo(1.06, 4)
    expect(ctx.planned).toHaveLength(300)
    expect(breaks()).toBe(0)
  })

  it('takes a larger buffer after each gap, at most 200 ms, and a smaller one after a calm minute', () => {
    const { ctx, p } = player()
    p.push(frame(), true)
    const seen: number[] = []
    for (let i = 0; i < 6; i++) {
      ctx.currentTime += 1
      p.push(frame(), false)
      seen.push(Math.round(p.target * 1000))
    }
    expect(seen).toEqual([100, 140, 180, 200, 200, 200])
    ctx.currentTime += 30
    p.push(frame(), true) // silence is no gap
    expect(p.target).toBeCloseTo(0.2)
    ctx.currentTime += 61
    p.push(frame(), true)
    expect(p.target).toBeCloseTo(0.16)
  })

  it.each([
    [1, 'and the next frames come at once', true],
    [1, 'and all later frames too', false],
    [113, 'and the next frames come at once', true],
  ])('makes a short hole when a frame comes %i ms too late %s', (late, _, burst) => {
    const { ctx, p, ahead, breaks } = player()
    const pause = 0.06 + late / 1000
    for (let i = 0; i < 1500; i++) {
      const at = 1 + i * 0.02
      const held = 1 + 500 * 0.02 + pause
      ctx.currentTime = i < 500 ? at : burst ? Math.max(at, held) : at + pause
      p.push(frame(), i === 0)
    }
    const l = ctx.planned
    const hole = Math.max(...l.map((x, i) => (i ? x.at - l[i - 1].at - l[i - 1].samples / 48000 : 0)))
    expect(hole).toBeLessThan((late + 21) / 1000)
    expect(breaks()).toBe(1)
    expect(l).toHaveLength(1500) // no sound is dropped
    // The larger buffer against the next pause is there again, and the delay did not grow more than that.
    expect(ahead() - 0.02).toBeGreaterThan(p.target - 0.025)
    expect(ahead() - 0.02).toBeLessThan(Math.max(p.target + 0.025, pause + 0.025))
    expect(Math.abs(p.speed - 1)).toBeLessThan(0.002)
  })

  it('drops the sound that comes late in one burst, then plays the new sound with a short delay', () => {
    const { ctx, p, ahead, breaks } = player()
    p.push(frame(), true)
    ctx.currentTime = 3
    for (let i = 0; i < 100; i++) p.push(frame(), false)
    expect(ahead()).toBeLessThan(p.target + 0.13)
    const before = ctx.planned.length
    for (let i = 1; i <= 50; i++) {
      ctx.currentTime = 3 + i * 0.02
      p.push(frame(), false)
    }
    expect(ahead()).toBeLessThan(p.target + 0.03)
    expect(ctx.planned.length).toBeGreaterThan(before + 30)
    expect(breaks()).toBe(1) // only the stall
  })

  /** Network jitter that is the same in each run. The sound never comes in another order. */
  const arrivals = (n: number, clock: number, jitter = 0.04) => {
    let seed = 1
    let last = 0
    return Array.from({ length: n }, (_, i) => {
      seed = (seed * 16807) % 2147483647
      return (last = Math.max(last, 1 + (i * 0.02) / clock + (seed / 2147483647) * jitter))
    })
  }

  it.each([1.015, 0.985])('plays 5 minutes without a hole or a cut when the clock of the den runs at %s', (clock) => {
    const { ctx, p, ahead, breaks } = player()
    const n = 15_000
    let most = 0
    let steady = [1, 1]
    arrivals(n, clock).forEach((at, i) => {
      ctx.currentTime = at
      p.push(frame(), i === 0)
      most = Math.max(most, ahead())
      const speed = ctx.planned[ctx.planned.length - 1].samples / FRAME
      expect(Math.abs(speed - 1)).toBeLessThan(0.022)
      if (i === n - 1500) steady = [speed, speed]
      if (i > n - 1500) steady = [Math.min(steady[0], speed), Math.max(steady[1], speed)]
    })
    expect(breaks()).toBe(0)
    expect(ctx.planned).toHaveLength(n)
    expect(most).toBeLessThan(0.16)
    // The speed is the one of the den clock, and it does not swing: 960 samples more or less a few.
    expect(steady[0]).toBeGreaterThan(1 / clock - 0.004)
    expect(steady[1]).toBeLessThan(1 / clock + 0.004)
  })

  it('changes no sample while the clock of the den is right', () => {
    const { ctx, p } = player()
    const ramp = (i: number) => Float32Array.from({ length: FRAME }, (_, j) => Math.sin(i * FRAME + j))
    const all: number[] = []
    arrivals(3000, 1, 0.02).forEach((at, i) => {
      ctx.currentTime = at
      p.push([ramp(i), ramp(i)], i === 0)
      if (i < 50) all.push(...ramp(i))
    })
    expect(new Set(ctx.planned.map((x) => x.samples))).toEqual(new Set([FRAME]))
    const got = ctx.planned.slice(0, 50).flatMap((x) => [...x.data])
    expect(got.slice(8)).toEqual(all.slice(0, -8)) // 8 samples later
  })

  it.each([1.015, 0.985])('makes no click between two pieces of a tone at speed %s', (clock) => {
    const { ctx, p } = player()
    const w = (2 * Math.PI * 440) / 48000
    arrivals(1500, clock).forEach((at, i) => {
      ctx.currentTime = at
      const tone = Float32Array.from({ length: FRAME }, (_, j) => Math.sin(w * (i * FRAME + j)))
      p.push([tone, tone], i === 0)
    })
    const x = ctx.planned.slice(1).flatMap((y) => [...y.data])
    let bend = 0
    for (let i = 2; i < x.length; i++) bend = Math.max(bend, Math.abs(x[i] - 2 * x[i - 1] + x[i - 2]))
    // A tone bends by at most w² for each sample. A click bends 10 times more.
    expect(bend).toBeLessThan(w * w * 1.1)
  })

  it('keeps the buffer small when the den says silence before each frame', () => {
    const { ctx, p, ahead } = player()
    ctx.currentTime = 1
    for (let i = 0; i < 5000; i++) p.push(frame(), true)
    expect(ctx.planned.length).toBeLessThan(12)
    expect(ahead()).toBeLessThan(0.2)
  })
})

describe('pcmDecoder', () => {
  it('doubles the rate without a step between two frames', () => {
    const got: number[][] = []
    const d = pcmDecoder((ch) => got.push([...ch[0]], [...ch[1]]))
    const bytes = (...v: number[]) => new Uint8Array(new Int16Array(v).buffer)
    d.decode(bytes(8192, -8192, 16384, -16384), 0)
    d.decode(bytes(0, 0), 20)
    expect(got).toEqual([
      [0.125, 0.25, 0.375, 0.5],
      [-0.125, -0.25, -0.375, -0.5],
      [0.25, 0],
      [-0.25, 0],
    ])
  })
})

const settle = () => vi.advanceTimersByTimeAsync(0)

describe('Speaker', () => {
  let states: SpeakerState[]
  let outputs: OutputState[]
  let picked: OutputDevice[]
  let open: Speaker[]

  const listen = async (device: OutputDevice | null = null) => {
    const s = new Speaker({
      url: (codec) => `ws://node/speaker?codec=${codec}`,
      volume: 0.4,
      device,
      onState: (x) => states.push(x),
      onOutput: (x) => outputs.push(x),
      onDevice: (x) => picked.push(x),
    })
    open.push(s)
    await settle()
    return s
  }
  const state = () => states[states.length - 1]

  beforeEach(() => {
    vi.useFakeTimers()
    stubSound()
    states = []
    outputs = []
    picked = []
    open = []
  })
  afterEach(() => {
    open.forEach((s) => s.close())
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('plays, and answers with acks', async () => {
    await listen()
    expect(lastSocket().url).toContain('codec=pcm')
    lastSocket().header()
    expect(state()).toEqual({ kind: 'on' })
    for (let i = 1; i <= 7; i++) {
      lastContext().currentTime = i * 0.02
      lastSocket().audio(i, i * 20)
    }
    lastSocket().heartbeat()
    expect(lastSocket().sent).toEqual([1, 2, 3, 4, 5, 6, 7, 7].map((seq) => [3, 0, 0, 0, seq]))
    expect(lastContext().planned.map((x) => x.samples)).toEqual(Array(7).fill(960))
    expect(lastContext().gains[0].gain.value).toBe(0.4)
  })

  it('takes silence of the den as no gap, and lost sound as a gap', async () => {
    await listen()
    const s = lastSocket()
    const ctx = lastContext()
    s.header()
    s.audio(1, 0)
    ctx.currentTime = 10
    s.audio(2, 9000) // the time jumps, the number does not
    expect(ctx.planned[1].at).toBeCloseTo(10.06, 4)
    ctx.currentTime = 20
    s.audio(40, 19000) // both jump: the node dropped sound
    expect(ctx.planned[2].at).toBeCloseTo(20.02, 4)
  })

  it('connects again after 5 s without a message, for example after a suspend', async () => {
    await listen()
    lastSocket().header()
    for (let i = 0; i < 8; i++) {
      await vi.advanceTimersByTimeAsync(1000)
      lastSocket().heartbeat()
    }
    expect(FakeSocket.all).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(7000)
    expect(FakeSocket.all[0].closed).toBe(true)
    await vi.advanceTimersByTimeAsync(1000)
    expect(FakeSocket.all).toHaveLength(2)
  })

  it('waits longer before each reconnect, and starts at 1 s after a steady connection', async () => {
    await listen()
    for (const [attempt, wait] of [
      [1, 1000],
      [2, 2000],
      [3, 4000],
    ]) {
      lastSocket().header()
      lastSocket().end(4012)
      expect(state()).toEqual({ kind: 'reconnecting', attempt })
      const n = FakeSocket.all.length
      await vi.advanceTimersByTimeAsync(wait - 1)
      expect(FakeSocket.all).toHaveLength(n)
      await vi.advanceTimersByTimeAsync(1)
      expect(FakeSocket.all).toHaveLength(n + 1)
    }
    lastSocket().header()
    for (let i = 0; i < 11; i++) {
      await vi.advanceTimersByTimeAsync(1000)
      lastSocket().heartbeat()
    }
    lastSocket().end(4003)
    expect(state()).toEqual({ kind: 'reconnecting', attempt: 1 })
  })

  it('waits at most as long as the display while the line is down', async () => {
    await listen()
    lastSocket().header()
    lastSocket().end(1006)
    for (let attempt = 2; attempt <= 9; attempt++) {
      const n = FakeSocket.all.length
      await vi.advanceTimersByTimeAsync(Math.min(1000 * 2 ** (attempt - 2), 30_000))
      expect(FakeSocket.all).toHaveLength(n + 1)
      await vi.advanceTimersByTimeAsync(21_000) // the time limit of TCP
      lastSocket().end(1006)
      expect(state()).toEqual({ kind: 'reconnecting', attempt })
    }
  })

  it('waits for minutes after a start without an answer, so an engine that hangs collects no helpers', async () => {
    FakeSocket.opens = true
    const s = await listen()
    await vi.advanceTimersByTimeAsync(310_000)
    expect(state()).toEqual({ kind: 'no-answer' })
    expect(FakeSocket.all).toHaveLength(3) // at 0, about 100 and about 260 s
    await vi.advanceTimersByTimeAsync(55 * 60_000)
    expect(FakeSocket.all.length).toBeLessThan(14)
    s.again()
    await settle()
    const n = FakeSocket.all.length
    lastSocket().header()
    lastSocket().end(4012) // it answered: the short waits are back
    await vi.advanceTimersByTimeAsync(1000)
    expect(FakeSocket.all).toHaveLength(n + 1)
  })

  it('starts each connection with an empty buffer', async () => {
    await listen()
    const ctx = lastContext()
    ctx.currentTime = 1
    lastSocket().header()
    for (let i = 1; i <= 30; i++) lastSocket().audio(i, i * 40)
    lastSocket().end(4012)
    await vi.advanceTimersByTimeAsync(1000)
    lastSocket().header()
    const old = ctx.planned.length
    lastSocket().audio(1, 0)
    expect(ctx.planned[old].at).toBeCloseTo(1.06, 4)
    expect(ctx.gains[1].to).toBeNull() // nothing of the old connection plays
  })

  it.each([
    [4010, 'no-server'],
    [4011, 'too-many'],
    [4013, 'no-port'],
    [4014, 'port-busy'],
  ])('does not connect again after close code %i, only when the user asks', async (code, kind) => {
    const s = await listen()
    lastSocket().end(code)
    expect(state()).toEqual({ kind })
    await vi.advanceTimersByTimeAsync(60_000)
    expect(FakeSocket.all).toHaveLength(1)
    s.again()
    await settle()
    expect(FakeSocket.all).toHaveLength(2)
  })

  it('does not connect while the browser blocks the sound', async () => {
    FakeAudioContext.start = 'suspended'
    FakeAudioContext.mayResume = false
    await listen()
    await vi.advanceTimersByTimeAsync(1000)
    expect(state()).toEqual({ kind: 'blocked' })
    expect(FakeSocket.all).toHaveLength(0)
    const before = lastContext().resumes
    document.dispatchEvent(new Event('pointerdown'))
    expect(lastContext().resumes).toBe(before + 1)
    lastContext().setState('running')
    await settle()
    expect(FakeSocket.all).toHaveLength(1)
    lastSocket().header()
    // Safari takes the sound away, for example during a call.
    lastContext().setState('suspended')
    await vi.advanceTimersByTimeAsync(1000)
    expect(state()).toEqual({ kind: 'blocked' })
    expect(lastSocket().closed).toBe(true)
  })

  it('says "blocked" only when the audio does not start 4 s after a click', async () => {
    FakeAudioContext.start = 'suspended'
    FakeAudioContext.mayResume = false
    stubActivation(true) // the click that turned the sound on
    await listen()
    await vi.advanceTimersByTimeAsync(2000)
    lastContext().setState('running') // Firefox needs this long
    await settle()
    lastSocket().header()
    expect(states.map((x) => x.kind)).not.toContain('blocked')

    lastContext().setState('suspended')
    await vi.advanceTimersByTimeAsync(3999)
    expect(state()).toEqual({ kind: 'on' })
    await vi.advanceTimersByTimeAsync(1)
    expect(state()).toEqual({ kind: 'blocked' })
  })

  it('says "connecting" after the first click on the page, while the audio starts', async () => {
    FakeAudioContext.start = 'suspended'
    FakeAudioContext.mayResume = false
    stubActivation(false)
    await listen()
    await vi.advanceTimersByTimeAsync(1000)
    expect(state()).toEqual({ kind: 'blocked' })
    document.dispatchEvent(new Event('keydown')) // for example Escape, which permits nothing
    await vi.advanceTimersByTimeAsync(10)
    expect(state()).toEqual({ kind: 'blocked' })
    stubActivation(true)
    document.dispatchEvent(new Event('pointerdown'))
    expect(state()).toEqual({ kind: 'blocked' }) // the click still finds what the user saw
    await vi.advanceTimersByTimeAsync(1)
    expect(state()).toEqual({ kind: 'connecting' })
    await vi.advanceTimersByTimeAsync(2000)
    lastContext().setState('running')
    await settle()
    lastSocket().header()
    expect(states.map((x) => x.kind)).toEqual(['connecting', 'blocked', 'connecting', 'connecting', 'on'])
  })

  it('leaves nothing open after close', async () => {
    const s = await listen()
    lastSocket().header()
    s.close()
    expect(lastSocket().closed).toBe(true)
    expect(lastContext().state).toBe('closed')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(FakeSocket.all).toHaveLength(1)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('uses PCM after an error of the Opus decoder', async () => {
    let fail = () => {}
    class FakeDecoder {
      static isConfigSupported = async () => ({ supported: true })
      state = 'configured'
      constructor(init: { error: () => void }) {
        fail = init.error
      }
      configure() {}
      decode() {}
      close() {}
    }
    vi.stubGlobal('AudioDecoder', FakeDecoder)
    await listen()
    expect(lastSocket().url).toContain('codec=opus')
    lastSocket().header('opus')
    fail()
    await vi.advanceTimersByTimeAsync(1000)
    expect(FakeSocket.all).toHaveLength(2)
    expect(lastSocket().url).toContain('codec=pcm')
  })

  const headset = { id: 'headset', label: 'The headset' }

  it('goes to the system default when the device is unplugged, and back when it returns', async () => {
    const dev = stubDevices(['tv', 'headset'])
    await listen(headset)
    const ctx = lastContext()
    expect(ctx.sinks).toEqual(['headset'])
    expect(outputs).toEqual(['ok'])
    dev.outputs(['tv'])
    await settle()
    expect(ctx.sinks).toEqual(['headset', ''])
    expect(outputs).toEqual(['ok', 'gone'])
    dev.outputs(['tv', 'headset'])
    await settle()
    expect(ctx.sinks).toEqual(['headset', '', 'headset'])
    expect(outputs).toEqual(['ok', 'gone', 'ok'])
  })

  // An unplug in Chrome: the audio stops with an error, and the list changes before or after it.
  it.each(['before', 'after'])('plays on after an error of the device, with the new list %s it', async (order) => {
    const dev = stubDevices(['tv', 'headset'])
    await listen(headset)
    lastSocket().header()
    const ctx = lastContext() as SinkAudioContext
    if (order === 'before') dev.outputs(['tv'])
    ctx.fail()
    if (order === 'after') {
      await settle()
      expect(ctx.state).toBe('running')
      expect(outputs[outputs.length - 1]).toBe('failed') // the list still has it
      dev.outputs(['tv'])
    }
    await vi.advanceTimersByTimeAsync(3000)
    lastSocket().heartbeat()
    expect(ctx.state).toBe('running')
    expect(ctx.sinks[ctx.sinks.length - 1]).toBe('')
    expect(outputs[outputs.length - 1]).toBe('gone')
    dev.outputs(['tv', 'headset'])
    await settle()
    expect(ctx.sinks[ctx.sinks.length - 1]).toBe('headset')
    expect(outputs[outputs.length - 1]).toBe('ok')
    expect(FakeSocket.all).toHaveLength(1)
    expect(states.map((x) => x.kind)).not.toContain('blocked')
  })

  it('keeps the connection while a device opens slowly', async () => {
    stubDevices(['headset'])
    let opened = () => {}
    SinkAudioContext.wait = new Promise((r) => (opened = r))
    await listen(headset)
    lastSocket().header()
    for (let i = 0; i < 4; i++) {
      await vi.advanceTimersByTimeAsync(1000)
      lastSocket().heartbeat()
    }
    expect(lastContext().state).toBe('suspended')
    opened()
    await settle()
    expect(lastContext().state).toBe('running')
    expect(FakeSocket.all).toHaveLength(1)
    expect(states.map((x) => x.kind)).not.toContain('blocked')
  })

  it('does not start a device again and again when each start fails', async () => {
    await listen()
    const ctx = lastContext()
    const n = ctx.resumes
    for (let i = 0; i < 20; i++) {
      ctx.setState('suspended')
      await settle()
    }
    expect(ctx.resumes).toBeLessThanOrEqual(n + 1)
    FakeAudioContext.mayResume = false
    await vi.advanceTimersByTimeAsync(2000)
    expect(ctx.resumes).toBeLessThanOrEqual(n + 2)
    expect(state()).toEqual({ kind: 'blocked' })
  })

  it('starts the audio again after two stops in one second', async () => {
    await listen()
    lastSocket().header()
    const ctx = lastContext()
    ctx.setState('suspended')
    await settle()
    expect(ctx.state).toBe('running')
    await vi.advanceTimersByTimeAsync(400)
    ctx.setState('suspended')
    await vi.advanceTimersByTimeAsync(1000)
    expect(ctx.state).toBe('running')
    expect(lastSocket().closed).toBe(false)
    expect(states.map((x) => x.kind)).not.toContain('blocked')
  })

  it('uses the system default when the browser refuses the device, and plays on', async () => {
    stubDevices(['headset'])
    FakeAudioContext.refuse = (id) => (id === 'headset' ? 'NotFoundError' : null)
    const s = await listen(headset)
    expect(lastContext().sinks).toEqual(['headset'])
    expect(lastContext().state).toBe('running')
    expect(outputs).toEqual(['failed'])
    document.body.click() // a click helps only in WebKit and Firefox
    await settle()
    expect(lastContext().sinks).toEqual(['headset'])
    s.setDevice(null)
    await settle()
    expect(outputs).toEqual(['failed', 'ok'])
    expect(FakeSocket.all).toHaveLength(1)
  })

  it('finds the device by its name when the browser gave it a new id', async () => {
    stubDevices(['headset'])
    await listen({ id: 'old-id', label: 'The headset' })
    expect(lastContext().sinks).toEqual(['headset'])
    expect(outputs).toEqual(['ok'])
  })

  it('plays through an audio element where only that selects a device, and needs no click when the device comes back', async () => {
    stubElementSound()
    const dev = stubDevices(['tv', 'headset'])
    const s = await listen(headset)
    const gain = lastContext().gains[0]
    const [el] = FakeAudio.all
    expect(el.sinkId).toBe('headset')
    expect(el.playing).toBe(true)
    expect(gain.to).toEqual({ stream: { fake: 'stream' } })
    FakeAudioContext.refuse = () => 'NotAllowedError' // no click
    dev.outputs(['tv'])
    await settle()
    expect(el.playing).toBe(false)
    expect(gain.to).toBe(lastContext().destination)
    dev.outputs(['tv', 'headset'])
    await settle()
    expect(gain.to).toEqual({ stream: { fake: 'stream' } })
    expect(outputs).toEqual(['ok', 'gone', 'ok'])
    s.setDevice(null)
    await settle()
    expect(el.playing).toBe(false)
    expect(gain.to).toBe(lastContext().destination)
  })
})

describe('outputDevices', () => {
  afterEach(() => vi.unstubAllGlobals())
  it('lists only real outputs with a name, and nothing without HTTPS', async () => {
    expect(await outputDevices()).toEqual([])
    stubDevices(['tv'])
    expect(await outputDevices()).toEqual([{ id: 'tv', label: 'The tv' }])
  })
})

describe('loadSoundPrefs', () => {
  it('is off at the first visit, and ignores values that make no sense', () => {
    const off = { on: false, volume: 1, device: null }
    expect(loadSoundPrefs()).toEqual(off)
    for (const v of ['x', 'null', '{"on":1,"volume":7,"device":{"id":3}}']) {
      localStorage.setItem('knoll.sound', v)
      expect(loadSoundPrefs()).toEqual(off)
    }
  })

  it('keeps the choices that another window saved', () => {
    const device = { id: 'headset', label: 'The headset' }
    saveSoundPrefs({ device })
    saveSoundPrefs({ volume: 0.3 })
    expect(loadSoundPrefs()).toEqual({ on: false, volume: 0.3, device })
  })
})
