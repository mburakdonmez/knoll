import type { WebSocket } from 'ws'

/**
 * The sound of a mock den: a tone of 1 s, then 1 s of silence, as PCM. mode `none` is a den without a sound server,
 * `many` one with too many listeners, `port` one without a sound port (KNOLL_MOCK_SOUND).
 */
export function serveSpeaker(ws: WebSocket, mode?: string) {
  if (mode === 'none') return ws.close(4010, 'no sound server in the den')
  if (mode === 'many') return ws.close(4011, 'too many listeners')
  if (mode === 'port') return ws.close(4013, 'the node cannot reach the sound port of the den')
  ws.send(JSON.stringify({ codec: 'pcm', rate: 24000, channels: 2, frame_ms: 20 }))
  const start = Date.now()
  let frame = 0
  let seq = 0
  const timer = setInterval(() => {
    for (; frame * 20 < Date.now() - start; frame++) {
      if (frame % 50 === 0) ws.send(Buffer.from([2, 0, 0, 0, 0]))
      if (frame % 100 >= 50) continue
      const msg = Buffer.alloc(9 + 1920)
      msg.writeUInt8(1, 0)
      msg.writeUInt32BE(++seq, 1)
      msg.writeUInt32BE(frame * 20, 5)
      for (let i = 0; i < 480; i++) {
        const v = Math.round(3000 * Math.sin((2 * Math.PI * 440 * (frame * 480 + i)) / 24000))
        msg.writeInt16LE(v, 9 + 4 * i)
        msg.writeInt16LE(v, 11 + 4 * i)
      }
      ws.send(msg)
    }
  }, 20)
  ws.on('close', () => clearInterval(timer))
}

/** The microphone of a mock den: it takes each frame and keeps nothing. */
export function serveMicrophone(ws: WebSocket, codec: string | null, mode?: string) {
  if (mode === 'none') return ws.close(4010, 'no sound server in the den')
  if (mode === 'many') return ws.close(4011, 'too many microphones')
  if (mode === 'port') return ws.close(4013, 'the node cannot reach the sound port of the den')
  ws.send(JSON.stringify({ codec: codec ?? 'opus', rate: codec === 'pcm' ? 24000 : 48000, channels: 1, frame_ms: 20 }))
  ws.on('message', (msg: Buffer) => ws.send(Buffer.concat([Buffer.from([3]), msg.subarray(1, 5)])))
  const timer = setInterval(() => ws.send(Buffer.from([2, 0, 0, 0, 0])), 1000)
  ws.on('close', () => clearInterval(timer))
}
