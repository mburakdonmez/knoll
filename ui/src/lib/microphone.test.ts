import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { accept, acknowledge, FakeCapture, heard, said, say, stall, stubMicrophone, type FakeMic } from '../test/microphone'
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
    expect(states.map((s) => s.kind)).toEqual(['connecting', 'asking', 'connecting'])
    expect(lastSocket().url).toContain('codec=pcm')
    say(100)
    expect(lastSocket().sent).toEqual([])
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
    expect(computer.media.getUserMedia.mock.calls[0][0]).toEqual({
      audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true, deviceId: { exact: 'a1' } },
    })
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
      await expectOff(computer, 'wrong-message')
    })

    it.each(['no json', 'null', '{}', '{"codec":"mp3"}'])('at the header %s', async (header) => {
      const computer = stubMicrophone([builtin])
      await turnOn()
      lastSocket().onmessage!({ data: header })
      await settle()
      await expectOff(computer, 'wrong-message')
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
      await expectOff(computer, 'wrong-message')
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

    // Chromium on Linux told it seconds later, or only after a question for the list. The system records another one then.
    it('within 1 s after the device went away, when the browser tells nothing', async () => {
      const computer = stubMicrophone([builtin, headset])
      await on(headset)
      computer.change([builtin], true)
      const gone = Date.now()
      while (state().kind === 'on' && Date.now() < gone + 5000) {
        vi.setSystemTime(Date.now() + 20)
        say(20)
        await settle()
      }
      expect(Date.now() - gone).toBeLessThanOrEqual(1000)
      await expectOff(computer, 'unplugged')
    })

    // The old device is still there, so it is not lost.
    it.each(['id', 'label'] as const)('when the track says that it records another device now (%s)', async (what) => {
      const computer = stubMicrophone([builtin, headset])
      await on(headset)
      computer.tracks[0][what] = builtin[what]
      vi.setSystemTime(Date.now() + 1000)
      say(20)
      await settle()
      await expectOff(computer, 'default-changed')
    })

    it('when a device with the same id comes', async () => {
      const computer = stubMicrophone([headset, builtin])
      await on(headset)
      computer.change([headset, builtin, headset])
      await settle()
      await expectOff(computer, 'unclear')
    })

    it('when the browser gives no steady sound for 10 s after the header', async () => {
      const computer = stubMicrophone([builtin])
      FakeCapture.flows = false
      await turnOn()
      accept()
      for (let i = 0; i < 9; i++) {
        await vi.advanceTimersByTimeAsync(1000)
        lastSocket().heartbeat()
      }
      expect(state().kind).toBe('connecting')
      for (let i = 0; i < 2 && state().kind !== 'off'; i++) {
        await vi.advanceTimersByTimeAsync(1000)
        lastSocket().heartbeat()
      }
      await expectOff(computer, 'asleep')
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

  // Firefox gives the list only to a window with the focus.
  it.each([[headset], [null]])('opens no device when the list does not come in 10 s in the start (selected: %o)', async (device) => {
    const computer = stubMicrophone([builtin, headset])
    computer.media.enumerateDevices.mockReturnValue(new Promise(() => {}))
    await turnOn(device)
    expect(computer.tracks).toHaveLength(0)
    await vi.advanceTimersByTimeAsync(9_900)
    expect(state().kind).not.toBe('off')
    await vi.advanceTimersByTimeAsync(200)
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'slow')
  })

  it('does not wait for a permission that the user gave already', async () => {
    const computer = stubMicrophone([builtin])
    computer.media.enumerateDevices.mockReturnValue(new Promise(() => {}))
    await turnOn(builtin)
    expect(state().kind).toBe('connecting')
  })

  // The user or the time service corrects the clock of the computer.
  it.each([60_000, 2000])('asks for the devices and the right after the clock went back %i ms, or ends', async (step) => {
    const computer = stubMicrophone([builtin])
    await on()
    vi.setSystemTime(Date.now() - step)
    computer.media.enumerateDevices.mockClear()
    for (let i = 0; i < 800 && state().kind === 'on'; i++) {
      await vi.advanceTimersByTimeAsync(10)
      say(10)
      if (i % 50 === 0) lastSocket().heartbeat()
    }
    if (step > 3000) await expectOff(computer, 'asleep')
    else expect([computer.media.enumerateDevices.mock.calls.length, watched]).toEqual([16, 2])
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

  // Chromium runs the capture on the clock of the output device. When that one slept, the sound stops for up to 2 s
  // after its first moment.
  it('is on only when the sound flows, so the first words arrive', async () => {
    stubMicrophone([builtin])
    FakeCapture.flows = false
    await turnOn()
    accept()
    say(390)
    expect(state().kind).toBe('connecting')
    stall(1500)
    say(490)
    expect(state().kind).toBe('connecting')
    expect(lastSocket().sent).toEqual([])
    say(20, 0)
    expect(state()).toEqual({ kind: 'on', label: 'Built-in' })
    say(20)
    expect(said()).toEqual([[1, 0]])
  })

  it('is on after 5 s in a browser that never gives steady sound', async () => {
    stubMicrophone([builtin])
    FakeCapture.flows = false
    await turnOn()
    accept()
    for (let i = 0; i < 12; i++) {
      say(100)
      stall(300)
    }
    expect(state().kind).toBe('connecting')
    for (let i = 0; i < 2; i++) {
      say(100)
      stall(300)
    }
    expect(state().kind).toBe('on')
  })

  // The source of the browser keeps the sound of a stop as a delay. A new one starts without it.
  it('takes a new source after the sound stood still, and never in normal use', async () => {
    stubMicrophone([builtin])
    await on()
    const { sources } = FakeCapture.all[0]
    for (let i = 0; i < 60; i++) {
      say(1000)
      stall(150)
    }
    expect(FakeCapture.all[0].sources).toBe(sources)
    stall(1000)
    say(490)
    expect(FakeCapture.all[0].sources).toBe(sources)
    say(60_000)
    expect(FakeCapture.all[0].sources).toBe(sources + 1)
  })

  it('asks for the devices two times a second, and never before the last answer', async () => {
    const computer = stubMicrophone([builtin])
    await on()
    const list = computer.media.enumerateDevices
    const speak = async (ms: number) => {
      list.mockClear()
      for (let i = 0; i < ms / 20; i++) {
        vi.setSystemTime(Date.now() + 20)
        say(20)
        await settle()
        if (i % 50 === 0) lastSocket().heartbeat()
      }
      return list.mock.calls.length
    }
    expect(await speak(10_000)).toBe(20)
    list.mockReturnValue(new Promise(() => {})) // Firefox answers only in a visible page
    expect(await speak(10_000)).toBe(1)
    expect(state().kind).toBe('on')
  })

  // On Linux, the system moves the stream of a browser to another microphone, and the page hears of it later.
  describe('where the system can move the stream', () => {
    const LINUX = ['linux', 'firefox-linux', 'webkitgtk'] as const
    /** These make a new stream when the device opens again. */
    const AGAIN = ['linux', 'webkitgtk'] as const
    /** Each question for the list gets its answer from the test. A question sees the devices of its own time. */
    const slowList = (computer: ReturnType<typeof stubMicrophone>) => {
      const real = computer.media.enumerateDevices.getMockImplementation()!
      const answers: (() => void)[] = []
      computer.media.enumerateDevices.mockImplementation(async () => {
        const list = await real()
        await new Promise<void>((r) => answers.push(r))
        return list
      })
      return async () => {
        await settle()
        expect(answers).toHaveLength(1)
        answers.pop()!()
        await settle()
      }
    }
    /** The person speaks. The value of the sound goes up by 0.0001 for each 10 ms. */
    let told = 0
    const speak = async (ms: number) => {
      for (let i = 0; i < ms / 10; i++) {
        await vi.advanceTimersByTimeAsync(10)
        say(10, ++told / 10_000)
        if (i % 50 === 0) lastSocket().heartbeat()
        acknowledge(1e6)
        await settle()
      }
    }
    /** How much of the newest sound is still in the page, in ms. */
    const delay = () => (told - newest()) * 10
    /** The number of the newest 10 ms that the den got. */
    const newest = () => Math.round(Math.max(0, ...heard()) * 10_000)
    beforeEach(() => (told = 0))

    const start = async (browser: Parameters<typeof stubMicrophone>[1] = 'linux', mics = [headset, builtin], device = headset) => {
      const computer = stubMicrophone(mics, browser)
      FakeCapture.rate = 24_000 // the rate of the frames
      await on(device)
      return computer
    }

    it('gives the den only sound that came before two looks at the devices', async () => {
      const answer = slowList(await start())
      await speak(300)
      expect(heard()).toEqual([])
      await answer() // it began in the first 50 ms
      expect(heard()).toEqual([])
      await speak(100)
      await answer()
      expect(newest()).toBeLessThanOrEqual(5)
      await speak(100)
      await answer()
      expect(newest()).toBeGreaterThan(20)
      expect(newest()).toBeLessThanOrEqual(31) // the second look began here
    })

    it.each(['the next look', 'a slow look after an old answer'])('gives the den no sound of another microphone, when %s says it', async (look) => {
      const computer = await start()
      await speak(1010)
      expect(heard().length).toBeGreaterThan(30)
      const change = told
      const list = computer.media.enumerateDevices
      const real = list.getMockImplementation()!
      const old = await real()
      computer.change([builtin], true)
      if (look !== 'the next look') {
        // Chromium can answer with a search that began before the change.
        let answer = () => {}
        list.mockResolvedValueOnce(old).mockImplementationOnce(async () => {
          await new Promise<void>((r) => (answer = r))
          return real()
        })
        await speak(400)
        answer()
      }
      await speak(100)
      expect(newest()).toBeLessThanOrEqual(change)
      await expectOff(computer, 'unplugged')
    })

    /** 300 ms after a change. Firefox waits 200 ms, and then sends the event. The others tell nothing in this time. */
    const tell = async (computer: ReturnType<typeof stubMicrophone>) => {
      await speak(200)
      if (navigator.userAgent.includes('Firefox')) computer.media.dispatchEvent(new Event('devicechange'))
      await speak(100)
    }

    // The system moves the stream at once, and a new device can become the default.
    it.each(LINUX)('ends without the sound of a new device in %s', async (browser) => {
      const computer = await start(browser)
      await speak(1010)
      expect(newest()).toBeGreaterThan(50)
      const change = told
      computer.change([headset, builtin, { id: 'c3', label: 'New' }], true)
      await tell(computer)
      expect(newest()).toBeLessThanOrEqual(change)
      await expectOff(computer, 'new-device')
    })

    it.each(LINUX)('stays on when another device goes away in %s, and ends when it comes back', async (browser) => {
      const computer = await start(browser)
      await speak(500)
      computer.change([headset])
      await speak(500)
      expect(state().kind).toBe('on')
      computer.change([headset, builtin])
      await speak(200)
      await expectOff(computer, 'new-device')
    })

    // The start of the recording can make the new device: WirePlumber 0.4 gives a Bluetooth headset its microphone then.
    describe('when a new device appears in the start', () => {
      const bluetooth: FakeMic = { id: 'c3', label: 'Bluetooth' }
      const openings = (computer: ReturnType<typeof stubMicrophone>) => computer.tracks.map((t) => [t.id, t.stopped])
      const starts = (computer: ReturnType<typeof stubMicrophone>) => {
        accept()
        expect(state().kind).toBe('connecting')
        expect(lastSocket().sent).toEqual([])
        return speak(600).then(() => expect(computer.open()).toEqual(['The headset']))
      }

      // The system can have moved the first stream before the first look, and no later look tells it.
      it.each(AGAIN)('opens the same device again when it came while the device opened, in %s', async (browser) => {
        const computer = stubMicrophone([headset, builtin], browser)
        computer.ask.mockImplementationOnce(async () => computer.change([bluetooth, headset, builtin], true))
        await turnOn(headset)
        await starts(computer)
        expect(openings(computer)).toEqual([
          ['b2', 1],
          ['b2', 0],
        ])
        await speak(1200)
        expect(state()).toEqual({ kind: 'on', label: 'The headset' })
        expect(lastSocket().sent.length).toBeGreaterThan(0)
        expect(FakeSocket.all).toHaveLength(1)
      })

      it('takes the list after the permission, and not after the last opening', async () => {
        const computer = stubMicrophone([headset, builtin], 'linux', false)
        computer.ask.mockImplementationOnce(async () => {}).mockImplementationOnce(async () => computer.change([bluetooth, headset, builtin], true))
        await turnOn(headset)
        await starts(computer)
        expect(openings(computer)).toEqual([
          ['default', 1],
          ['b2', 1],
          ['b2', 0],
        ])
      })

      // Firefox keeps the old stream when the same device opens again, and the system moved that one.
      it.each([
        ['while the device opens', headset],
        ['before the sign', headset],
        ['while the device opens', null],
        ['before the sign', null],
      ])('ends in Firefox when it comes %s (selected: %o)', async (when, device) => {
        const computer = stubMicrophone([headset, builtin], 'firefox-linux')
        const plug = () => computer.change([bluetooth, headset, builtin], true)
        if (when !== 'before the sign') computer.ask.mockImplementationOnce(async () => plug())
        await turnOn(device)
        if (when === 'before the sign') plug()
        await vi.advanceTimersByTimeAsync(60)
        say(10)
        await settle()
        expect(computer.tracks).toHaveLength(1)
        expect(lastSocket().sent).toEqual([])
        await expectOff(computer, 'new-device')
      })

      // The den can need many seconds for its answer. All that time counts for the old stream only.
      it('shows the sign only when the sound of the new stream flows, also after a slow start of the den', async () => {
        const computer = stubMicrophone([headset, builtin], 'linux')
        await turnOn(headset)
        const wait = async (ms: number) => {
          for (let i = 0; i < ms / 10; i++) {
            await vi.advanceTimersByTimeAsync(10)
            say(10)
          }
        }
        await wait(6000)
        computer.change([headset, builtin, bluetooth])
        await wait(510)
        expect(openings(computer)).toEqual([
          ['b2', 1],
          ['b2', 0],
        ])
        accept()
        await wait(400)
        expect(state().kind).toBe('connecting')
        await wait(200)
        expect(state().kind).toBe('on')
      })

      it.each(AGAIN)('opens the same device again when it comes before the sign, and then the default changes, in %s', async (browser) => {
        const computer = stubMicrophone([headset, builtin], browser)
        await turnOn(headset)
        computer.change([headset, builtin, bluetooth])
        await settle()
        accept()
        await speak(300)
        computer.change([bluetooth, headset, builtin])
        await speak(2000)
        expect(state()).toEqual({ kind: 'on', label: 'The headset' })
        expect(openings(computer)).toEqual([
          ['b2', 1],
          ['b2', 0],
        ])
      })

      it('shows no sign while the device opens again', async () => {
        const computer = stubMicrophone([headset, builtin], 'linux')
        await turnOn(headset)
        computer.ask.mockReturnValue(new Promise(() => {}))
        computer.change([headset, builtin, bluetooth])
        await settle()
        accept()
        await speak(3000)
        expect(state().kind).toBe('connecting')
        expect(lastSocket().sent).toEqual([])
      })

      it('ends when a second one appears', async () => {
        const computer = stubMicrophone([headset, builtin], 'linux')
        await turnOn(headset)
        computer.change([headset, builtin, bluetooth])
        await settle()
        accept()
        await speak(600)
        computer.change([headset, builtin, bluetooth, { id: 'd4', label: 'USB' }])
        await speak(100)
        expect(computer.tracks).toHaveLength(2)
        await expectOff(computer, 'new-device')
      })

      it('opens nothing after off', async () => {
        const computer = stubMicrophone([headset, builtin], 'linux')
        const m = await turnOn(headset)
        computer.change([headset, builtin, bluetooth])
        await settle()
        await vi.advanceTimersByTimeAsync(100)
        m.close()
        await vi.advanceTimersByTimeAsync(1000)
        expect(computer.tracks).toHaveLength(1)
        await expectOff(computer)
      })
    })

    // Firefox throws its old list away at once, but sends the event and ends the track 200 ms later or more.
    it('finds a lost device in Firefox before any event of the browser', async () => {
      const computer = await start('firefox-linux')
      await speak(1010)
      computer.change([builtin], true)
      await speak(100)
      await expectOff(computer, 'unplugged')
    })

    it('stays on in Firefox when a new output comes, which Firefox lists with its monitor', async () => {
      const computer = await start('firefox-linux')
      await speak(500)
      computer.change([headset, builtin, { id: 'm1', label: 'Monitor of The screen' }])
      await speak(500)
      expect(state().kind).toBe('on')
    })

    // PipeWire moves a stream from the old default to the new one, also when it asked for its device by name.
    it('ends without the sound of a new default in Firefox, when the selected device was the default', async () => {
      const computer = await start('firefox-linux')
      await speak(1010)
      const change = told
      computer.change([builtin, headset], true)
      await tell(computer)
      expect(newest()).toBeLessThanOrEqual(change)
      await expectOff(computer, 'default-changed')
    })

    // PipeWire lets a stream follow the default from the moment when its device is the default, and never takes this back.
    it('ends without the sound of a new default in Firefox, when the selected device became the default later', async () => {
      const computer = await start('firefox-linux', [builtin, headset])
      await speak(500)
      computer.change([headset, builtin])
      await speak(500)
      expect(state()).toEqual({ kind: 'on', label: 'The headset' })
      const change = told
      computer.change([builtin, headset], true)
      await tell(computer)
      expect(newest()).toBeLessThanOrEqual(change)
      await expectOff(computer, 'default-changed')
    })

    // A new output changes the order in WebKitGTK, and the default stays.
    it('stays on when WebKitGTK gives the list in another order', async () => {
      const computer = await start('webkitgtk')
      computer.change([builtin, headset])
      await speak(500)
      expect(state()).toEqual({ kind: 'on', label: 'The headset' })
    })

    it.each(['firefox-linux', 'webkitgtk'] as const)('stays on in %s when the default changes between other devices', async (browser) => {
      const third = { id: 'c3', label: 'Third' }
      const computer = await start(browser, [builtin, third, headset])
      await speak(500)
      computer.change([third, builtin, headset])
      await speak(500)
      expect(state()).toEqual({ kind: 'on', label: 'The headset' })
    })

    // Two devices can have the same name, and the id of the track stays the old one.
    it('ends at once when WebKit on Linux says that it changed the track', async () => {
      const computer = await start('webkitgtk')
      await speak(1000)
      const before = lastSocket().sent.length
      computer.tracks[computer.tracks.length - 1].dispatchEvent(new Event('configurationchange'))
      await settle()
      expect(lastSocket().sent).toHaveLength(before)
      await expectOff(computer, 'default-changed')
    })

    it.each([170, 300])('loses no sound when each answer takes %i ms', async (ms) => {
      const computer = await start()
      await speak(1000)
      const quick = computer.media.enumerateDevices.getMockImplementation()!
      computer.media.enumerateDevices.mockImplementation(async () => {
        const list = await quick()
        await new Promise((r) => setTimeout(r, ms))
        return list
      })
      const before = lastSocket().sent.length
      await speak(10_000)
      expect(lastSocket().sent.length - before).toBeGreaterThanOrEqual((10_000 - 3 * ms) / 20)
      expect(state().kind).toBe('on')
    })

    it.each(['linux', 'webkitgtk'] as const)('ends when no sound can leave for 3 s in %s, because the browser does not answer', async (browser) => {
      const computer = await start(browser)
      await speak(1000)
      computer.media.enumerateDevices.mockReturnValue(new Promise(() => {}))
      const before = lastSocket().sent.length
      await speak(2500)
      expect(state().kind).toBe('on')
      await speak(1000)
      expect(lastSocket().sent.length - before).toBeLessThan(15)
      await expectOff(computer, 'slow')
    })

    // Firefox gives the list only to a window with the focus. The person looks at another one while he speaks.
    describe.each(['firefox-linux', 'firefox-mac'] as const)('in %s without the focus', (browser) => {
      const blur = async () => {
        const computer = await start(browser)
        await speak(1000)
        computer.media.enumerateDevices.mockReturnValue(new Promise(() => {}))
        return computer
      }

      it('gives the den all sound, later', async () => {
        await blur()
        const before = lastSocket().sent.length
        await speak(10_000)
        expect(state().kind).toBe('on')
        expect(lastSocket().sent.length - before).toBeGreaterThanOrEqual(499)
        expect(delay()).toBeGreaterThanOrEqual(300)
        expect(delay()).toBeLessThanOrEqual(330)
      })

      it('gives the den no sound of another microphone, because Firefox ends the track in time', async () => {
        const computer = await blur()
        await speak(2000)
        const change = told
        computer.change([builtin], true)
        await speak(290)
        computer.tracks[computer.tracks.length - 1].onended!()
        await settle()
        expect(newest()).toBeLessThanOrEqual(change)
        await expectOff(computer, 'unplugged')
      })
    })

    it('throws the sound away that waits when the track ends', async () => {
      const computer = await start()
      await speak(1000)
      const before = lastSocket().sent.length
      computer.tracks[computer.tracks.length - 1].onended!()
      await settle()
      expect(lastSocket().sent).toHaveLength(before)
      await expectOff(computer, 'unplugged')
    })

    it('adds about 150 ms, and no more after a slow answer', async () => {
      const computer = await start()
      await speak(2000)
      expect(delay()).toBeGreaterThanOrEqual(130)
      expect(delay()).toBeLessThanOrEqual(170)
      const quick = computer.media.enumerateDevices.getMockImplementation()!
      const answer = slowList(computer)
      const before = lastSocket().sent.length
      await speak(2500)
      expect(lastSocket().sent.length - before).toBeLessThan(10)
      computer.media.enumerateDevices.mockImplementation(quick)
      await answer()
      await speak(200)
      expect(delay()).toBeLessThanOrEqual(170)
      // Of the sound in the slow time, at most the last second came late. The rest is gone.
      expect(lastSocket().sent.length - before).toBeLessThan(70)
      expect(state().kind).toBe('on')
    })

    // Safari from 17.4 on and the app on macOS. The list is right 200 ms before the first sound of the other device.
    it('throws the last 50 ms away in Chrome on macOS when the track ends', async () => {
      const computer = await start('chrome-mac')
      await speak(1000)
      expect(delay()).toBeGreaterThanOrEqual(50)
      expect(delay()).toBeLessThanOrEqual(80)
      const change = told
      await speak(40)
      computer.tracks[computer.tracks.length - 1].onended!()
      await settle()
      expect(newest()).toBeLessThanOrEqual(change)
      await expectOff(computer, 'unplugged')
    })

    describe('in Safari', () => {
      it.each([0, 10, 20, 30, 40, 50])('gives the den no sound of the next default device, which comes %i ms after a look', async (ms) => {
        const computer = await start('safari')
        await speak(1000 + ms)
        computer.change([builtin], true)
        await speak(200)
        const track = computer.tracks[computer.tracks.length - 1]
        track.id = builtin.id
        track.label = builtin.label
        const change = told
        await speak(600)
        expect(newest()).toBeLessThanOrEqual(change)
        await expectOff(computer, 'unplugged')
      })

      it('adds no delay', async () => {
        await start('safari')
        await speak(200) // the first two looks
        for (let i = 0; i < 50; i++) {
          await speak(70)
          expect(delay()).toBeLessThanOrEqual(20)
        }
      })

      it('looks again when WebKit changed the track, and stays on when it is the same device', async () => {
        const computer = await start('safari')
        await speak(1000)
        computer.media.enumerateDevices.mockClear()
        computer.tracks[computer.tracks.length - 1].dispatchEvent(new Event('configurationchange'))
        expect(computer.media.enumerateDevices).toHaveBeenCalledTimes(1)
        await speak(1000)
        expect(state().kind).toBe('on')
        expect(delay()).toBeLessThanOrEqual(20)
      })
    })
  })

  // Chromium and Firefox on Windows open the device of the id, and end the track when it goes away.
  it.each(['chrome', 'firefox'] as const)('gives the sound to the den at once in %s, where no stream moves', async (browser) => {
    const computer = stubMicrophone([builtin], browser)
    await on()
    computer.media.enumerateDevices.mockReturnValue(new Promise(() => {}))
    say(20)
    expect(said()).toHaveLength(1)
  })

  // Firefox gives two equal devices the same id, and opens one of them.
  it.each([[{ id: 'x', label: 'USB' }], [null]])('starts nothing when two devices have the same id (selected: %o)', async (device) => {
    const computer = stubMicrophone([
      { id: 'x', label: 'USB' },
      { id: 'x', label: 'USB' },
    ])
    await turnOn(device)
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'unclear')
  })

  // The first opening is only for the permission, which gives the names.
  it.each([
    [true, [['a1', 0]]],
    [
      false,
      [
        ['default', 1],
        ['a1', 0],
      ],
    ],
  ])('opens the default of Chrome as a fixed device (names before the permission: %s)', async (named, opened) => {
    const computer = stubMicrophone([builtin, headset], 'chrome', named)
    await on()
    expect(computer.tracks.map((t) => [t.id, t.stopped])).toEqual(opened)
  })

  it('opens the right one of two devices with the same name', async () => {
    const computer = stubMicrophone([{ id: 'x2', label: 'USB' }, builtin, { id: 'x1', label: 'USB' }], 'chrome')
    computer.media.enumerateDevices.mockResolvedValue([
      { kind: 'audioinput', deviceId: 'default', label: 'Default - USB', groupId: 'g2' },
      { kind: 'audioinput', deviceId: 'x1', label: 'USB', groupId: 'g1' },
      { kind: 'audioinput', deviceId: 'x2', label: 'USB', groupId: 'g2' },
    ])
    await on()
    expect(computer.tracks.map((t) => t.id)).toEqual(['x2'])
  })

  // Firefox gives a request without an id a device that it permitted in the last hour, and does not ask.
  describe.each(['firefox', 'firefox-mac', 'firefox-linux'] as const)('System default in %s', (browser) => {
    it.each([
      [true, [['a1', 0]]],
      [
        false,
        [
          ['b2', 1],
          ['a1', 0],
        ],
      ],
    ])('is the default, and not another device that is permitted (names before the permission: %s)', async (named, opened) => {
      const computer = stubMicrophone([builtin, headset], browser, named)
      computer.permit('b2')
      await on()
      expect(state()).toEqual({ kind: 'on', label: 'Built-in' })
      expect(computer.tracks.map((t) => [t.id, t.stopped])).toEqual(opened)
      computer.change([headset, builtin])
      await settle()
      await expectOff(computer, 'default-changed')
    })
  })

  it.each(['linux', 'webkitgtk'] as const)('stays off in %s, which does not say which device is the default', async (browser) => {
    const computer = stubMicrophone([builtin, headset], browser)
    await turnOn()
    expect(FakeSocket.all).toHaveLength(0)
    await expectOff(computer, 'unknown-default')
    await on(builtin)
    expect(computer.open()).toEqual(['Built-in'])
  })

  // On some Macs, the headset in the audio jack and the internal microphone are one device. Chrome changes only its name.
  it.each([true, false])('ends when the device has another name in the list (names before the permission: %s)', async (named) => {
    const computer = stubMicrophone([{ id: 'j1', label: 'External microphone' }, headset], 'chrome', named)
    await on()
    computer.change([{ id: 'j1', label: 'Internal microphone' }, headset])
    await settle()
    await expectOff(computer, 'unplugged')
  })

  it('stays on when another device gets a new name', async () => {
    const computer = stubMicrophone([builtin, headset], 'chrome')
    await on(headset)
    computer.change([{ ...builtin, label: 'External microphone' }, headset])
    await settle()
    expect(state()).toEqual({ kind: 'on', label: 'The headset' })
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

  // Chromium stops a silent output after 30 s, and then loses sound of the microphone.
  it('gives all sound in pieces of about 10 ms, and silence without a channel, and never plays silence', async () => {
    type Processor = { process(inputs: Float32Array[][], outputs: Float32Array[][]): boolean }
    const got: { piece: Float32Array; at: number }[] = []
    let make = (): Processor => ({ process: () => false })
    vi.stubGlobal('sampleRate', 44_100)
    vi.stubGlobal(
      'AudioWorkletProcessor',
      class {
        // The page gets the memory, as in a browser.
        port = { postMessage: (x: { piece: Float32Array; at: number }, transfer: ArrayBuffer[]) => got.push(structuredClone(x, { transfer })) }
      },
    )
    vi.stubGlobal('registerProcessor', (_: string, c: new () => Processor) => (make = () => new c()))
    // @ts-expect-error a plain script without types
    await import('./microphone.worklet.js')
    const p = make()
    for (let i = 0; i < 9; i++) {
      const played = new Float32Array(128)
      expect(p.process(i === 4 ? [[]] : [[new Float32Array(128).fill(i + 1)]], [[played]])).toBe(true)
      expect(Math.min(...played)).toBeGreaterThan(0)
      expect(Math.max(...played)).toBeLessThan(0.0001) // nobody hears it
    }
    expect(got.map(({ piece: x }) => [x.length, x[0], x[128], x[383]])).toEqual([
      [384, 1, 2, 3],
      [384, 4, 0, 6],
      [384, 7, 8, 9],
    ])
    expect(got.every((x) => Math.abs(x.at - Date.now()) < 5000)).toBe(true)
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
