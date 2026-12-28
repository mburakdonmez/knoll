import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { accept, acknowledge, FakeCapture, said, say, stubMicrophone, type FakeMic } from '../test/microphone'
import { FakeSocket, lastSocket } from '../test/sound'
import { loadMicrophone, Microphone, microphones, noMicrophone, pcmEncoder, saveMicrophone, type MicrophoneState } from './microphone'
import { Stretch, type OutputDevice } from './speaker'

const builtin: FakeMic = { id: 'a1', label: 'Built-in' }
const headset: FakeMic = { id: 'b2', label: 'The headset' }

const settle = () => vi.advanceTimersByTimeAsync(0)

describe('Microphone', () => {
  let states: MicrophoneState[]
  let levels: number[]
  let watched: number
  let made: Microphone[]

  const turnOn = async (device: OutputDevice | null = null) => {
    const m = new Microphone({
      url: (codec) => `ws://node/microphone?codec=${codec}`,
      device,
      onState: (x) => states.push(x),
      onLevel: (x) => levels.push(x),
      onWatch: () => void watched++,
    })
    made.push(m)
    await settle()
    return m
  }
  const on = async (device: OutputDevice | null = null) => {
    const m = await turnOn(device)
    accept()
    await settle()
    expect(state().kind).toBe('on')
    return m
  }
  const state = () => states[states.length - 1]

  beforeEach(() => {
    vi.useFakeTimers()
    states = []
    levels = []
    watched = 0
    made = []
  })
  afterEach(() => {
    made.forEach((m) => m.close())
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  /** Nothing runs any more, and nothing starts again. */
  const expectOff = async (computer: ReturnType<typeof stubMicrophone>, why?: string) => {
    expect(state()).toEqual({ kind: 'off', why })
    expect(computer.open()).toEqual([])
    expect(FakeSocket.all.every((s) => s.closed)).toBe(true)
    expect(FakeCapture.all.every((c) => c.state === 'closed')).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
    const before = [FakeSocket.all.length, computer.tracks.length, states.length]
    computer.change([builtin, headset])
    window.dispatchEvent(new Event('focus'))
    await vi.advanceTimersByTimeAsync(600_000)
    expect([FakeSocket.all.length, computer.tracks.length, states.length]).toEqual(before)
  }

  it('sends nothing before the node is ready, then 20 ms frames of 16 bit mono', async () => {
    const computer = stubMicrophone([builtin])
    FakeCapture.rate = 24_000 // the rate of the frames
    await turnOn()
    expect(states.map((s) => s.kind)).toEqual(['asking', 'connecting'])
    expect(lastSocket().url).toContain('codec=pcm')
    expect(FakeCapture.all).toHaveLength(0) // nothing listens yet
    accept()
    await settle()
    expect(state()).toEqual({ kind: 'on', label: 'Built-in' })
    say(60, 0.5)
    expect(said()).toEqual([
      [1, 0],
      [2, 20],
      [3, 40],
    ])
    expect(lastSocket().sent.map((m) => m.length)).toEqual([969, 969, 969])
    expect(lastSocket().sent[2].slice(-2)).toEqual([0x00, 0x40]) // 0.5, little-endian
    expect(computer.media.getUserMedia.mock.calls[0][0]).toEqual({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } })
    const [module] = FakeCapture.all[0].modules
    expect(module).toMatch(/microphone\.worklet/)
  })

  it('shows the level of the sound that the den got', async () => {
    stubMicrophone([builtin])
    FakeCapture.rate = 24_000
    await on()
    say(20, 0.1)
    say(20, -0.7)
    say(20, 0.2)
    expect(levels).toEqual([])
    acknowledge(2)
    expect(levels[0]).toBeCloseTo(0.7)
    acknowledge(3)
    expect(levels[1]).toBeCloseTo(0.2)
  })

  it('keeps at most 500 ms on the way, and sends the newest sound after an ack', async () => {
    stubMicrophone([builtin])
    await on()
    say(2000)
    expect(said()).toHaveLength(25)
    acknowledge(25)
    say(40)
    // The numbers and the times jump over the lost sound.
    expect(said().slice(25)).toEqual([
      [101, 2000],
      [102, 2020],
    ])
  })

  it.each([44_100, 16_000, 96_000])('gives whole frames when the computer records at %i Hz', async (rate) => {
    stubMicrophone([builtin])
    FakeCapture.rate = rate
    await on()
    for (let i = 0; i < 20; i++) {
      say(100)
      acknowledge(1000)
    }
    expect(said().length).toBeGreaterThanOrEqual(98)
    expect(said().length).toBeLessThanOrEqual(100)
    expect(new Set(lastSocket().sent.map((m) => m.length))).toEqual(new Set([969]))
  })

  it('uses Opus when the browser has it, and PCM after an error of its encoder', async () => {
    let fail = () => {}
    class FakeEncoder {
      static isConfigSupported = async () => ({ supported: true })
      state = 'configured'
      private readonly init: { output: (c: unknown) => void; error: () => void }
      constructor(init: { output: (c: unknown) => void; error: () => void }) {
        this.init = init
        fail = init.error
      }
      configure() {}
      encode(d: { numberOfFrames: number }) {
        expect(d.numberOfFrames).toBe(960)
        this.init.output({ byteLength: 3, copyTo: (b: Uint8Array) => b.set([7, 8, 9]) })
      }
      close() {}
    }
    const computer = stubMicrophone([builtin])
    vi.stubGlobal('AudioEncoder', FakeEncoder)
    vi.stubGlobal(
      'AudioData',
      class {
        constructor(init: object) {
          Object.assign(this, init)
        }
        close() {}
      },
    )
    await turnOn()
    expect(lastSocket().url).toContain('codec=opus')
    accept('opus')
    await settle()
    say(20)
    expect(lastSocket().sent).toEqual([[1, 0, 0, 0, 1, 0, 0, 0, 0, 7, 8, 9]])
    fail()
    await expectOff(computer, 'failed')
    await turnOn()
    expect(lastSocket().url).toContain('codec=pcm')
  })

  describe('goes off for good and frees the device', () => {
    it('when the user turns it off', async () => {
      const computer = stubMicrophone([builtin])
      const m = await on()
      m.close()
      await expectOff(computer)
    })

    it('when the page goes away', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      window.dispatchEvent(new Event('pagehide'))
      await expectOff(computer)
    })

    it('when the window of the app closes and its page stays', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      window.dispatchEvent(new Event('knoll:window-closed'))
      await expectOff(computer, 'window-closed')
    })

    it('when the only device goes away without an event of its track', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      computer.change([])
      await settle()
      await expectOff(computer, 'unplugged')
    })

    it.each(['{"codec":"pcm"}', 'x'])('at a second header (%s), with one audio context', async (header) => {
      const computer = stubMicrophone([builtin])
      await on()
      lastSocket().onmessage!({ data: header })
      expect(FakeCapture.all).toHaveLength(1)
      await expectOff(computer, 'failed')
    })

    it.each(['no json', 'null', '{}', '{"codec":"mp3"}'])('at the header %s', async (header) => {
      const computer = stubMicrophone([builtin])
      await turnOn()
      lastSocket().onmessage!({ data: header })
      await settle()
      expect(FakeCapture.all).toHaveLength(0)
      await expectOff(computer, 'failed')
    })

    it.each([
      [4003, 'den-stopped'],
      [4010, 'no-server'],
      [4011, 'too-many'],
      [4012, 'sound-ended'],
      [4013, 'no-port'],
      [4014, 'port-busy'],
      [1006, 'lost'],
      [1000, 'lost'],
    ])('at the close code %i', async (code, why) => {
      const computer = stubMicrophone([builtin])
      await on()
      lastSocket().end(code)
      await expectOff(computer, why)
    })

    it('at a message before the header, so a node cannot hold the start open', async () => {
      const computer = stubMicrophone([builtin])
      await turnOn()
      lastSocket().heartbeat()
      await expectOff(computer, 'failed')
    })

    it('when the header does not come in 40 s', async () => {
      const computer = stubMicrophone([builtin])
      await turnOn()
      await vi.advanceTimersByTimeAsync(39_000)
      expect(state().kind).toBe('connecting')
      await vi.advanceTimersByTimeAsync(3000)
      await expectOff(computer, 'lost')
    })

    // Date goes on, and no timer runs: Chrome slows them to one each minute.
    it('when the node says nothing for 5 s and the timers of a hidden page do not run', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      for (let i = 0; i < 7; i++) {
        vi.setSystemTime(Date.now() + 1000)
        say(20)
      }
      await expectOff(computer, 'lost')
    })

    it('when the capture gives nothing and the timers of a hidden page do not run', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      for (let i = 0; i < 5; i++) {
        vi.setSystemTime(Date.now() + 1000)
        lastSocket().heartbeat()
      }
      await expectOff(computer, 'asleep')
    })

    it('when the node says nothing for 5 s', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      for (let i = 0; i < 7; i++) {
        await vi.advanceTimersByTimeAsync(1000)
        say(20)
      }
      await expectOff(computer, 'lost')
    })

    // The timers and the capture stop while the computer sleeps, and Date goes on.
    it.each(['timer', 'sound', 'message'])('after a sleep of the computer, when a %s comes first', async (first) => {
      const computer = stubMicrophone([builtin])
      await on()
      say(20)
      const sent = lastSocket().sent.length
      vi.setSystemTime(Date.now() + 60_000)
      if (first === 'sound') say(20)
      if (first === 'message') {
        lastSocket().heartbeat()
        say(20)
      }
      await vi.advanceTimersByTimeAsync(1000)
      expect(lastSocket().sent).toHaveLength(sent)
      await expectOff(computer, 'asleep')
    })

    it('after a sleep while it starts', async () => {
      const computer = stubMicrophone([builtin])
      await turnOn()
      await vi.advanceTimersByTimeAsync(10_000) // the sound server of the den can start slowly
      expect(state().kind).toBe('connecting')
      vi.setSystemTime(Date.now() + 5000)
      await vi.advanceTimersByTimeAsync(1000)
      await expectOff(computer, 'asleep')
    })

    it('when the browser stops the audio', async () => {
      const computer = stubMicrophone([builtin])
      await on()
      FakeCapture.all[0].interrupt()
      await expectOff(computer, 'asleep')
    })

    it('when the device goes away', async () => {
      const computer = stubMicrophone([builtin, headset])
      await on(headset)
      computer.tracks[0].onended!()
      await expectOff(computer, 'unplugged')
    })

    it('when only the list of devices tells it', async () => {
      const computer = stubMicrophone([builtin, headset])
      await on(headset)
      computer.change([builtin])
      await settle()
      await expectOff(computer, 'unplugged')
    })

    it('when the device goes away while it opens', async () => {
      const computer = stubMicrophone([builtin, headset])
      computer.ask.mockImplementation(async () => computer.change([builtin]))
      await turnOn(headset)
      await expectOff(computer, 'unplugged')
    })

    it.each(['chrome', 'firefox', 'safari'] as const)('when the system changes its default in %s', async (browser) => {
      const computer = stubMicrophone([builtin, headset], browser)
      await on()
      expect(computer.open()).toEqual(['Built-in'])
      computer.change([headset, builtin])
      await settle()
      expect(computer.tracks.map((t) => t.label)).not.toContain('The headset')
      await expectOff(computer, 'default-changed')
    })
  })

  it('stays off when the answer to the browser comes after the user turned it off', async () => {
    const computer = stubMicrophone([builtin])
    let answer = () => {}
    computer.ask.mockImplementation(() => new Promise((r) => (answer = r)))
    const m = await turnOn()
    expect(state().kind).toBe('asking')
    m.close()
    answer()
    await settle()
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer)
  })

  it('opens the default of Chrome as a fixed device', async () => {
    const computer = stubMicrophone([builtin, headset], 'chrome')
    await on()
    expect(computer.tracks.map((t) => [t.id, t.stopped])).toEqual([
      ['default', 1],
      ['a1', 0],
    ])
  })

  it('opens the right one of two devices with the same name', async () => {
    const computer = stubMicrophone([{ id: 'x2', label: 'USB' }, builtin, { id: 'x1', label: 'USB' }], 'chrome')
    computer.media.enumerateDevices.mockResolvedValue([
      { kind: 'audioinput', deviceId: 'default', label: 'Default - USB', groupId: 'g2' },
      { kind: 'audioinput', deviceId: 'x1', label: 'USB', groupId: 'g1' },
      { kind: 'audioinput', deviceId: 'x2', label: 'USB', groupId: 'g2' },
    ])
    await on()
    expect(computer.tracks.map((t) => t.id)).toEqual(['default', 'x2'])
  })

  it('stays off when the browser does not say which device is the default', async () => {
    const computer = stubMicrophone([builtin, headset], 'linux')
    await turnOn()
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'unknown-default')
    await on(builtin)
    expect(computer.open()).toEqual(['Built-in'])
  })

  it('keeps the selected device when another one comes or the default changes', async () => {
    const computer = stubMicrophone([builtin, headset], 'chrome')
    await on(headset)
    computer.change([{ id: 'c3', label: 'New' }, builtin, headset])
    await settle()
    expect(state()).toEqual({ kind: 'on', label: 'The headset' })
    expect(computer.open()).toEqual(['The headset'])
  })

  it('opens no other microphone when the selected one is not connected', async () => {
    const computer = stubMicrophone([builtin])
    await turnOn(headset)
    expect(computer.tracks).toHaveLength(0)
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'gone')
  })

  it('finds the selected device after the permission, when the browser gives no names before it', async () => {
    const computer = stubMicrophone([builtin, headset], 'safari')
    await on(headset)
    expect(computer.open()).toEqual(['The headset'])
  })

  // The browser gives the names at the page load (chrome), or only after its permission (safari).
  it.each(['chrome', 'safari'] as const)('opens no other device with the name of the selected one in %s', async (browser) => {
    const computer = stubMicrophone([builtin, { id: 'x2', label: 'USB' }], browser)
    await microphones()
    await turnOn({ id: 'x1', label: 'USB' })
    expect(computer.tracks.map((t) => t.label)).not.toContain('USB')
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'unclear')
  })

  // The list of the devices waits, and the user turns the microphone off in that time.
  it.each([1, 2])('asks for no device after off, during list %i', async (n) => {
    const computer = stubMicrophone([builtin, headset], 'safari')
    const list = computer.media.enumerateDevices.getMockImplementation()!
    let go = () => {}
    let calls = 0
    computer.media.enumerateDevices.mockImplementation(async () => {
      if (++calls === n) await new Promise<void>((r) => (go = r))
      return list()
    })
    const m = await turnOn(headset)
    const asked = computer.media.getUserMedia.mock.calls.length
    m.close()
    go()
    await settle()
    expect(computer.media.getUserMedia).toHaveBeenCalledTimes(asked)
    await expectOff(computer)
  })

  it('stops the device that only gave the names, when the selected one is not connected', async () => {
    const computer = stubMicrophone([builtin], 'safari')
    await turnOn(headset)
    expect(computer.tracks).toHaveLength(1)
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'gone')
  })

  it('gives a clock for the questions about the rights that needs no timer', async () => {
    stubMicrophone([builtin])
    await on()
    for (let i = 0; i < 21; i++) {
      vi.setSystemTime(Date.now() + 1000)
      lastSocket().heartbeat()
      say(20)
    }
    expect(watched).toBe(4)
  })

  it('stops when the browser opens another device than the selected one', async () => {
    const computer = stubMicrophone([builtin, headset])
    computer.media.getUserMedia.mockImplementationOnce(async () => computer.media.getUserMedia({ audio: true }))
    await turnOn(headset)
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'other')
  })

  it.each([
    ['NotAllowedError', 'denied'],
    ['NotFoundError', 'none'],
    ['NotReadableError', 'busy'],
    ['TypeError', 'failed'],
  ])('says why after %s', async (name, why) => {
    const computer = stubMicrophone([builtin])
    computer.ask.mockRejectedValue(new DOMException('no', name))
    await turnOn()
    await expectOff(computer, why)
  })
})

describe('the worklet', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('gives all sound in pieces of about 10 ms, and silence without a channel', async () => {
    type Processor = { process(inputs: Float32Array[][]): boolean }
    const got: Float32Array[] = []
    let make = (): Processor => ({ process: () => false })
    vi.stubGlobal('sampleRate', 44_100)
    vi.stubGlobal(
      'AudioWorkletProcessor',
      class {
        // The page gets the memory, as in a browser.
        port = { postMessage: (x: Float32Array, transfer: ArrayBuffer[]) => got.push(structuredClone(x, { transfer })) }
      },
    )
    vi.stubGlobal('registerProcessor', (_: string, c: new () => Processor) => (make = () => new c()))
    // @ts-expect-error a plain script without types
    await import('./microphone.worklet.js')
    const p = make()
    for (let i = 0; i < 9; i++) expect(p.process(i === 4 ? [[]] : [[new Float32Array(128).fill(i + 1)]])).toBe(true)
    expect(got.map((x) => [x.length, x[0], x[128], x[383]])).toEqual([
      [384, 1, 2, 3],
      [384, 4, 0, 6],
      [384, 7, 8, 9],
    ])
  })
})

describe('the microphones', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('lists the real devices with a name', async () => {
    expect(noMicrophone()).not.toBeNull() // jsdom has no microphone
    expect(await microphones()).toEqual([])
    stubMicrophone([builtin, headset], 'chrome')
    expect(noMicrophone()).toBeNull()
    expect(await microphones()).toEqual([builtin, headset])
  })

  it('remembers only the device, and ignores values that make no sense', () => {
    expect(loadMicrophone()).toBeNull()
    saveMicrophone(headset)
    expect(loadMicrophone()).toEqual(headset)
    saveMicrophone(null)
    expect(localStorage.length).toBe(0)
    for (const v of ['x', 'true', '{"on":true}', '{"id":3,"label":"x"}', '{"id":"","label":""}']) {
      localStorage.setItem('knoll.microphone', v)
      expect(loadMicrophone()).toBeNull()
    }
  })
})

describe('the sound for the den', () => {
  it('does not wrap a loud sample', () => {
    const got: number[] = []
    pcmEncoder((b) => got.push(...new Int16Array(b.buffer))).encode(new Float32Array([1.5, -1.5, 0]), 0)
    expect(got).toEqual([32767, -32767, 0])
  })

  // A tone above the half of the lower rate would come back as another tone.
  it.each([
    [1000, 0.95, 1.05],
    [15_000, 0, 0.02],
  ])('halves the sample rate: a tone of %i Hz has a level from %f to %f', (hz, min, max) => {
    const s = new Stretch(0.46)
    const all: number[] = []
    for (let i = 0; i < 50; i++) {
      const piece = Float32Array.from({ length: 480 }, (_, j) => Math.sin((2 * Math.PI * hz * (i * 480 + j)) / 48_000))
      const out = new Float32Array(s.count(480, 2))
      s.write(piece, 0, 2, out)
      s.next(480, out.length, 2)
      all.push(...out)
    }
    const peak = Math.max(...all.slice(200).map(Math.abs))
    expect(all).toHaveLength(12_000)
    expect(peak).toBeGreaterThanOrEqual(min)
    expect(peak).toBeLessThanOrEqual(max)
  })
})
