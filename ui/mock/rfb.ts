import { readFileSync } from 'node:fs'
import { crc32, deflateSync, inflateSync } from 'node:zlib'
import type { WebSocket } from 'ws'

// A minimal RFB 3.8 server for the dev mock: VNC auth (any answer passes),
// raw encoding only, a drawn fake desktop (or a still screenshot) that marks clicks.

interface Rect {
  x: number
  y: number
  w: number
  h: number
}

/** An RGBA picture. */
export interface Frame {
  width: number
  height: number
  rgba: Uint8Array
}

let xfce: Frame | undefined

/** The screenshot of a real Knoll desktop den (XFCE, Firefox, a terminal) in mock/assets/desktop.png. */
export function desktopFrame(): Frame {
  xfce ??= decodePng(readFileSync(new URL('./assets/desktop.png', import.meta.url)))
  return xfce
}

export class FakeDesktop {
  readonly width: number
  readonly height: number
  readonly rgba: Uint8Array
  private marks: { x: number; y: number }[] = []
  private tick = 0
  /** A still frame has no clock. */
  private readonly still: boolean
  readonly listeners = new Set<(r: Rect) => void>()

  /** With a frame: that picture, scaled to the display size. Without: the drawn desktop. */
  constructor(width: number, height: number, frame?: Frame) {
    this.width = width
    this.height = height
    this.rgba = new Uint8Array(width * height * 4)
    this.still = !!frame
    if (frame) this.copy(frame)
    else this.draw()
  }

  /** Nearest-neighbour copy of the frame onto the whole display. */
  private copy(f: Frame) {
    for (let y = 0; y < this.height; y++) {
      const sy = Math.floor((y * f.height) / this.height)
      for (let x = 0; x < this.width; x++) {
        const si = (sy * f.width + Math.floor((x * f.width) / this.width)) * 4
        this.rgba.set(f.rgba.subarray(si, si + 4), (y * this.width + x) * 4)
      }
    }
  }

  private fill(x: number, y: number, w: number, h: number, c: [number, number, number]) {
    const x0 = Math.max(0, Math.floor(x))
    const y0 = Math.max(0, Math.floor(y))
    const x1 = Math.min(this.width, Math.floor(x + w))
    const y1 = Math.min(this.height, Math.floor(y + h))
    for (let yy = y0; yy < y1; yy++) {
      let i = (yy * this.width + x0) * 4
      for (let xx = x0; xx < x1; xx++) {
        this.rgba[i] = c[0]
        this.rgba[i + 1] = c[1]
        this.rgba[i + 2] = c[2]
        this.rgba[i + 3] = 255
        i += 4
      }
    }
  }

  private disc(cx: number, cy: number, r: number, c: [number, number, number]) {
    for (let y = -r; y <= r; y++) {
      const half = Math.floor(Math.sqrt(r * r - y * y))
      this.fill(cx - half, cy + y, half * 2 + 1, 1, c)
    }
  }

  private draw() {
    const { width: W, height: H } = this
    for (let y = 0; y < H; y++) {
      const t = y / H
      this.fill(0, y, W, 1, [Math.round(45 + 40 * t), Math.round(58 + 52 * t), Math.round(42 + 26 * t)])
    }
    this.fill(0, 0, W, 28, [31, 27, 23])
    const icons: [number, number, number][] = [[143, 179, 90], [217, 183, 126], [120, 160, 200], [200, 120, 110]]
    icons.forEach((c, i) => this.fill(10 + i * 30, 6, 18, 16, c))
    // File manager window.
    const wx = Math.round(W * 0.08)
    const wy = Math.round(H * 0.12)
    const ww = Math.round(W * 0.5)
    const wh = Math.round(H * 0.58)
    this.fill(wx + 6, wy + 6, ww, wh, [20, 18, 15])
    this.fill(wx, wy, ww, 30, [59, 52, 45])
    this.fill(wx, wy + 30, ww, wh - 30, [244, 239, 230])
    this.fill(wx, wy + 30, 150, wh - 30, [229, 221, 208])
    for (let i = 0; i < 9; i++) this.fill(wx + 170, wy + 50 + i * 30, ww * 0.5 - i * 12, 12, [190, 180, 166])
    for (let i = 0; i < 6; i++) this.fill(wx + 16, wy + 50 + i * 28, 100, 10, [170, 158, 140])
    ;[[230, 90, 80], [240, 190, 70], [110, 190, 100]].forEach((c, i) =>
      this.disc(wx + ww - 20 - i * 20, wy + 15, 6, c as [number, number, number]),
    )
    // Terminal window.
    const tx = Math.round(W * 0.52)
    const ty = Math.round(H * 0.45)
    const tw = Math.round(W * 0.42)
    const th = Math.round(H * 0.45)
    this.fill(tx + 6, ty + 6, tw, th, [10, 9, 8])
    this.fill(tx, ty, tw, 26, [45, 40, 35])
    this.fill(tx, ty + 26, tw, th - 26, [20, 17, 15])
    for (let i = 0; i < 8; i++) {
      this.fill(tx + 14, ty + 42 + i * 22, 70, 10, [143, 179, 90])
      this.fill(tx + 92, ty + 42 + i * 22, (tw - 140) * (((i * 37) % 10) / 10 + 0.1), 10, [200, 195, 185])
    }
    this.drawClock()
    for (const m of this.marks) this.disc(m.x, m.y, 7, [217, 183, 126])
  }

  private clockRect(): Rect {
    return { x: this.width - 70, y: 6, w: 60, h: 16 }
  }

  private drawClock() {
    const r = this.clockRect()
    this.fill(r.x, r.y, r.w, r.h, [59, 52, 45])
    const filled = Math.round((this.tick % 10) * (r.w / 10))
    this.fill(r.x, r.y, filled, r.h, [143, 179, 90])
  }

  step() {
    if (this.still) return
    this.tick++
    this.drawClock()
    for (const l of this.listeners) l(this.clockRect())
  }

  click(x: number, y: number) {
    this.marks.push({ x, y })
    if (this.marks.length > 40) this.marks.shift()
    this.disc(x, y, 7, [217, 183, 126])
    for (const l of this.listeners) l({ x: x - 8, y: y - 8, w: 17, h: 17 })
  }

  png(): Buffer {
    return encodePng(this.width, this.height, this.rgba)
  }
}

export function encodePng(width: number, height: number, rgba: Uint8Array): Buffer {
  const raw = Buffer.alloc((width * 4 + 1) * height)
  for (let y = 0; y < height; y++) {
    raw[y * (width * 4 + 1)] = 0
    Buffer.from(rgba.buffer, rgba.byteOffset + y * width * 4, width * 4).copy(raw, y * (width * 4 + 1) + 1)
  }
  const chunk = (type: string, data: Buffer) => {
    const len = Buffer.alloc(4)
    len.writeUInt32BE(data.length)
    const td = Buffer.concat([Buffer.from(type, 'ascii'), data])
    const crc = Buffer.alloc(4)
    crc.writeUInt32BE(crc32(td) >>> 0)
    return Buffer.concat([len, td, crc])
  }
  const ihdr = Buffer.alloc(13)
  ihdr.writeUInt32BE(width, 0)
  ihdr.writeUInt32BE(height, 4)
  ihdr[8] = 8
  ihdr[9] = 6
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', deflateSync(raw)),
    chunk('IEND', Buffer.alloc(0)),
  ])
}

/** Decodes an 8-bit, non-interlaced RGB or RGBA PNG (the mock assets). */
export function decodePng(png: Buffer): Frame {
  let width = 0
  let height = 0
  let channels = 0
  const idat: Buffer[] = []
  for (let o = 8; o < png.length; ) {
    const len = png.readUInt32BE(o)
    const type = png.toString('ascii', o + 4, o + 8)
    const data = png.subarray(o + 8, o + 8 + len)
    if (type === 'IHDR') {
      width = data.readUInt32BE(0)
      height = data.readUInt32BE(4)
      channels = data[9] === 6 ? 4 : data[9] === 2 ? 3 : 0
      if (data[8] !== 8 || !channels || data[12] !== 0) throw new Error('decodePng: only 8-bit, non-interlaced RGB or RGBA')
    } else if (type === 'IDAT') idat.push(data)
    o += 12 + len
  }
  const raw = inflateSync(Buffer.concat(idat))
  const stride = width * channels
  const cur = new Uint8Array(stride)
  const prev = new Uint8Array(stride)
  const rgba = new Uint8Array(width * height * 4)
  for (let y = 0; y < height; y++) {
    const filter = raw[y * (stride + 1)]
    const line = raw.subarray(y * (stride + 1) + 1, (y + 1) * (stride + 1))
    for (let i = 0; i < stride; i++) {
      const a = i >= channels ? cur[i - channels] : 0
      const b = prev[i]
      const c = i >= channels ? prev[i - channels] : 0
      let pred = 0
      if (filter === 1) pred = a
      else if (filter === 2) pred = b
      else if (filter === 3) pred = (a + b) >> 1
      else if (filter === 4) {
        const p = a + b - c
        const pa = Math.abs(p - a)
        const pb = Math.abs(p - b)
        const pc = Math.abs(p - c)
        pred = pa <= pb && pa <= pc ? a : pb <= pc ? b : c
      }
      cur[i] = (line[i] + pred) & 0xff
    }
    for (let x = 0; x < width; x++) {
      const o = (y * width + x) * 4
      rgba[o] = cur[x * channels]
      rgba[o + 1] = cur[x * channels + 1]
      rgba[o + 2] = cur[x * channels + 2]
      rgba[o + 3] = channels === 4 ? cur[x * channels + 3] : 255
    }
    prev.set(cur)
  }
  return { width, height, rgba }
}

interface PixelFormat {
  bigEndian: boolean
  rShift: number
  gShift: number
  bShift: number
}

type Phase = 'version' | 'security' | 'auth' | 'init' | 'normal'

export function serveRfb(ws: WebSocket, desktop: FakeDesktop, name: string, onClipboard: (text: string) => void) {
  let buf = Buffer.alloc(0)
  let phase: Phase = 'version'
  let pf: PixelFormat = { bigEndian: false, rShift: 16, gShift: 8, bShift: 0 }
  let pending = false
  let dirty: Rect | null = null
  let buttons = 0

  const send = (b: Buffer) => {
    if (ws.readyState === ws.OPEN) ws.send(b)
  }

  const sendRect = (r: Rect) => {
    const x = Math.max(0, r.x)
    const y = Math.max(0, r.y)
    const w = Math.min(desktop.width - x, r.w)
    const h = Math.min(desktop.height - y, r.h)
    if (w <= 0 || h <= 0) return
    const head = Buffer.alloc(16)
    head[0] = 0
    head.writeUInt16BE(1, 2)
    head.writeUInt16BE(x, 4)
    head.writeUInt16BE(y, 6)
    head.writeUInt16BE(w, 8)
    head.writeUInt16BE(h, 10)
    head.writeInt32BE(0, 12)
    const px = Buffer.alloc(w * h * 4)
    let o = 0
    for (let yy = y; yy < y + h; yy++) {
      let i = (yy * desktop.width + x) * 4
      for (let xx = 0; xx < w; xx++) {
        const v = ((desktop.rgba[i] << pf.rShift) | (desktop.rgba[i + 1] << pf.gShift) | (desktop.rgba[i + 2] << pf.bShift)) >>> 0
        if (pf.bigEndian) px.writeUInt32BE(v, o)
        else px.writeUInt32LE(v, o)
        o += 4
        i += 4
      }
    }
    send(Buffer.concat([head, px]))
  }

  const flush = () => {
    if (pending && dirty) {
      pending = false
      const r = dirty
      dirty = null
      sendRect(r)
    }
  }

  const onDirty = (r: Rect) => {
    dirty = dirty
      ? {
          x: Math.min(dirty.x, r.x),
          y: Math.min(dirty.y, r.y),
          w: Math.max(dirty.x + dirty.w, r.x + r.w) - Math.min(dirty.x, r.x),
          h: Math.max(dirty.y + dirty.h, r.y + r.h) - Math.min(dirty.y, r.y),
        }
      : r
    flush()
  }
  desktop.listeners.add(onDirty)
  const clock = setInterval(() => desktop.step(), 1000)
  ws.on('close', () => {
    clearInterval(clock)
    desktop.listeners.delete(onDirty)
  })

  send(Buffer.from('RFB 003.008\n', 'ascii'))

  const take = (n: number): Buffer | null => {
    if (buf.length < n) return null
    const out = buf.subarray(0, n)
    buf = buf.subarray(n)
    return out
  }

  const step = (): boolean => {
    switch (phase) {
      case 'version':
        if (!take(12)) return false
        send(Buffer.from([1, 2]))
        phase = 'security'
        return true
      case 'security':
        if (!take(1)) return false
        send(Buffer.alloc(16, 7))
        phase = 'auth'
        return true
      case 'auth':
        if (!take(16)) return false
        send(Buffer.alloc(4))
        phase = 'init'
        return true
      case 'init': {
        if (!take(1)) return false
        const nameBuf = Buffer.from(name, 'utf8')
        const init = Buffer.alloc(24)
        init.writeUInt16BE(desktop.width, 0)
        init.writeUInt16BE(desktop.height, 2)
        init[4] = 32
        init[5] = 24
        init[6] = 0
        init[7] = 1
        init.writeUInt16BE(255, 8)
        init.writeUInt16BE(255, 10)
        init.writeUInt16BE(255, 12)
        init[14] = 16
        init[15] = 8
        init[16] = 0
        init.writeUInt32BE(nameBuf.length, 20)
        send(Buffer.concat([init, nameBuf]))
        phase = 'normal'
        return true
      }
      case 'normal': {
        if (buf.length < 1) return false
        switch (buf[0]) {
          case 0: {
            const m = take(20)
            if (!m) return false
            pf = { bigEndian: m[6] !== 0, rShift: m[14], gShift: m[15], bShift: m[16] }
            return true
          }
          case 2: {
            if (buf.length < 4) return false
            const n = buf.readUInt16BE(2)
            return take(4 + n * 4) !== null
          }
          case 3: {
            const m = take(10)
            if (!m) return false
            if (m[1] === 0) {
              sendRect({ x: m.readUInt16BE(2), y: m.readUInt16BE(4), w: m.readUInt16BE(6), h: m.readUInt16BE(8) })
            } else {
              pending = true
              flush()
            }
            return true
          }
          case 4:
            return take(8) !== null
          case 5: {
            const m = take(6)
            if (!m) return false
            const mask = m[1]
            if ((mask & 1) && !(buttons & 1)) desktop.click(m.readUInt16BE(2), m.readUInt16BE(4))
            buttons = mask
            return true
          }
          case 6: {
            if (buf.length < 8) return false
            const len = Math.abs(buf.readInt32BE(4))
            const m = take(8 + len)
            if (!m) return false
            if (m.readInt32BE(4) >= 0) {
              const text = m.subarray(8).toString('latin1')
              onClipboard(text)
              const out = Buffer.alloc(8 + text.length)
              out[0] = 3
              out.writeUInt32BE(text.length, 4)
              out.write(text, 8, 'latin1')
              send(out)
            }
            return true
          }
          default:
            ws.close(1002, `unsupported RFB message ${buf[0]}`)
            return false
        }
      }
    }
  }

  ws.on('message', (data: Buffer) => {
    buf = Buffer.concat([buf, data])
    while (step()) {
      // Parse every complete message in the buffer.
    }
  })
}
