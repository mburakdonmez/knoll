import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeAudioContext, FakeSocket, lastContext, lastSocket, stubDevices, stubSound } from '../test/sound'
import { loadSoundPrefs, outputDevices, pcmDecoder, Player, Speaker, type OutputDevice, type SpeakerState } from './speaker'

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
  const breaks = () => ctx.planned.filter((x, i) => i > 0 && Math.abs(x.at - ctx.planned[i - 1].at - 0.02) > 1e-9).length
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
    const { ctx, p, ahead } = player()
    p.push(frame(), true)
    const seen: number[] = []
    for (let i = 0; i < 6; i++) {
      ctx.currentTime += 1
      p.push(frame(), false)
      seen.push(Math.round((ahead() - 0.02) * 1000))
    }
    expect(seen).toEqual([100, 140, 180, 200, 200, 200])
    ctx.currentTime += 30
    p.push(frame(), true) // silence is no gap
    expect(p.target).toBeCloseTo(0.2)
    ctx.currentTime += 61
    p.push(frame(), true)
    expect(p.target).toBeCloseTo(0.16)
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

  it.each([1.01, 0.99])('never collects a delay when the clock of the den runs at %s', (speed) => {
    const { ctx, p, ahead } = player()
    let most = 0
    for (let i = 0; i < 30_000; i++) {
      ctx.currentTime = (i * 0.02) / speed
      p.push(frame(), i === 0)
      most = Math.max(most, ahead())
    }
    expect(most).toBeLessThan(0.33)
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
  let missing: boolean[]
  let open: Speaker[]

  const listen = async (device: OutputDevice | null = null) => {
    const s = new Speaker({
      url: (codec) => `ws://node/speaker?codec=${codec}`,
      volume: 0.4,
      device,
      onState: (x) => states.push(x),
      onMissing: (x) => missing.push(x),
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
    missing = []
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
    expect(lastSocket().sent).toEqual([
      [3, 0, 0, 0, 3],
      [3, 0, 0, 0, 6],
      [3, 0, 0, 0, 7],
    ])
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
    expect(ctx.planned[2].at).toBeCloseTo(20.1, 4)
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

  it.each([
    [4010, 'no-server'],
    [4011, 'too-many'],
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
    expect(state()).toEqual({ kind: 'blocked' })
    expect(lastSocket().closed).toBe(true)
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
    expect(missing).toEqual([false])
    dev.outputs(['tv'])
    await settle()
    expect(ctx.sinks).toEqual(['headset', ''])
    expect(missing).toEqual([false, true])
    dev.outputs(['tv', 'headset'])
    await settle()
    expect(ctx.sinks).toEqual(['headset', '', 'headset'])
    expect(missing).toEqual([false, true, false])
  })

  it('uses the system default when the browser refuses the device', async () => {
    stubDevices([])
    FakeAudioContext.refuse = ['headset']
    const s = await listen(headset)
    expect(lastContext().sinks).toEqual(['headset'])
    expect(missing).toEqual([true])
    s.setDevice(null)
    await settle()
    expect(missing).toEqual([true, false])
  })

  it('finds the device by its name when the browser gave it a new id', async () => {
    stubDevices(['headset'])
    await listen({ id: 'old-id', label: 'The headset' })
    expect(lastContext().sinks).toEqual(['headset'])
    expect(missing).toEqual([false])
  })

  it('plays through an audio element where only that selects a device', async () => {
    stubSound(FakeAudioContext)
    stubDevices(['headset'])
    const el = { setSinkId: vi.fn(async () => {}), play: vi.fn(async () => {}), pause: vi.fn(), srcObject: null }
    vi.stubGlobal(
      'Audio',
      class {
        constructor() {
          return el
        }
      },
    )
    const s = await listen(headset)
    const gain = lastContext().gains[0]
    expect(el.setSinkId).toHaveBeenCalledWith('headset')
    expect(el.play).toHaveBeenCalled()
    expect(gain.to).toEqual({ stream: { fake: 'stream' } })
    s.setDevice(null)
    await settle()
    expect(el.pause).toHaveBeenCalled()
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
})
