// `bun run screenshots [name...]`: the mock UI (?mock=readme) in headless Chrome → docs/images/*.png.
// See docs/development.md (Screenshots) for CHROME and pngquant.

import { mkdirSync, mkdtempSync, rmSync, statSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { README_DESKTOP } from '../mock/readmeScenario.ts'

const UI = fileURLToPath(new URL('..', import.meta.url))
const OUT = fileURLToPath(new URL('../../docs/images/', import.meta.url))
const WIDTH = 1280
const THEMES = ['light', 'dark'] as const
type Theme = (typeof THEMES)[number]

interface Shot {
  name: string
  path: string
  height: number
  /** A CSS selector that is on the page when it is ready. */
  ready: string
  /** Clicks through the UI after the page is ready. */
  act?: (page: Page) => Promise<void>
  /** Also a dark copy, <name>-dark.png, for a <picture> in the README. */
  dark?: boolean
  /** The whole page, not only the viewport. */
  fullPage?: boolean
}

const SHOTS: Shot[] = [
  { name: 'den-desktop', path: `/dens/n-studio/${README_DESKTOP}`, height: 1000, ready: 'canvas', fullPage: true, dark: true },
  { name: 'dens', path: '/dens', height: 640, ready: 'table tbody tr' },
  {
    name: 'create-den',
    path: '/dens',
    height: 860,
    ready: 'table tbody tr',
    act: (page) => page.clickText('button', 'New den'),
  },
  {
    name: 'import-den',
    path: '/dens',
    height: 720,
    ready: 'table tbody tr',
    act: async (page) => {
      await page.clickText('button', 'New den')
      await page.clickText('[role="radio"], button', 'Import an archive')
    },
  },
  { name: 'nodes', path: '/nodes', height: 492, ready: 'table tbody tr' },
  { name: 'secrets', path: '/secrets', height: 620, ready: 'table tbody tr' },
]

function findChrome(): string {
  const env = process.env.CHROME
  if (env) return env
  const paths = [
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge',
  ]
  for (const p of paths) if (Bun.file(p).size > 0) return p
  for (const name of ['google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser', 'microsoft-edge']) {
    const p = Bun.which(name)
    if (p) return p
  }
  throw new Error('no Chrome or Chromium found: set CHROME=<path of the browser binary>')
}

/** Reads lines of a stream until one matches, and returns the match. */
async function waitForLine(stream: ReadableStream<Uint8Array>, re: RegExp, what: string, ms = 30_000): Promise<RegExpMatchArray> {
  const reader = stream.getReader()
  const decoder = new TextDecoder()
  let text = ''
  const timer = setTimeout(() => reader.cancel(), ms)
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) throw new Error(`${what} did not start:\n${text}`)
      text += decoder.decode(value, { stream: true })
      const m = text.match(re)
      if (m) return m
    }
  } finally {
    clearTimeout(timer)
    reader.releaseLock()
  }
}

/** A minimal DevTools protocol client for one page. */
class Page {
  private id = 0
  private calls = new Map<number, { resolve: (v: unknown) => void; reject: (e: Error) => void }>()
  private session = ''

  private constructor(private readonly ws: WebSocket) {
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data)) as { id?: number; result?: unknown; error?: { message: string } }
      const call = msg.id === undefined ? undefined : this.calls.get(msg.id)
      if (!call) return
      this.calls.delete(msg.id!)
      if (msg.error) call.reject(new Error(msg.error.message))
      else call.resolve(msg.result)
    })
  }

  static async open(browserUrl: string): Promise<Page> {
    const ws = new WebSocket(browserUrl)
    const opened = Promise.withResolvers<void>()
    ws.addEventListener('open', () => opened.resolve(), { once: true })
    ws.addEventListener('error', () => opened.reject(new Error(`cannot connect to ${browserUrl}`)), { once: true })
    await opened.promise
    const page = new Page(ws)
    const { targetId } = await page.send<{ targetId: string }>('Target.createTarget', { url: 'about:blank' }, false)
    const { sessionId } = await page.send<{ sessionId: string }>('Target.attachToTarget', { targetId, flatten: true }, false)
    page.session = sessionId
    await page.send('Page.enable')
    return page
  }

  send<T = unknown>(method: string, params: object = {}, inPage = true): Promise<T> {
    const id = ++this.id
    const { promise, resolve, reject } = Promise.withResolvers<T>()
    this.calls.set(id, { resolve: resolve as (v: unknown) => void, reject })
    this.ws.send(JSON.stringify({ id, method, params, ...(inPage ? { sessionId: this.session } : {}) }))
    return promise
  }

  async eval<T>(expression: string): Promise<T> {
    const r = await this.send<{ result: { value: T }; exceptionDetails?: { text: string } }>('Runtime.evaluate', {
      expression,
      returnByValue: true,
      awaitPromise: true,
    })
    if (r.exceptionDetails) throw new Error(`${expression}: ${r.exceptionDetails.text}`)
    return r.result.value
  }

  async waitFor(selector: string, ms = 15_000) {
    const end = Date.now() + ms
    while (!(await this.eval<boolean>(`!!document.querySelector(${JSON.stringify(selector)})`))) {
      if (Date.now() > end) throw new Error(`${selector} is not on the page after ${ms} ms`)
      await Bun.sleep(100)
    }
  }

  /** Clicks the first element of the selector whose text is the text, as a user does. */
  async clickText(selector: string, text: string) {
    const end = Date.now() + 10_000
    const js = `(() => {
      const el = [...document.querySelectorAll(${JSON.stringify(selector)})].find((e) => e.textContent.trim() === ${JSON.stringify(text)})
      if (!el || el.disabled) return false
      el.click()
      return true
    })()`
    while (!(await this.eval<boolean>(js))) {
      if (Date.now() > end) throw new Error(`no ${selector} with the text "${text}"`)
      await Bun.sleep(100)
    }
    await Bun.sleep(400)
  }

  close() {
    this.ws.close()
  }
}

async function freePort(): Promise<number> {
  const s = Bun.listen({ hostname: '127.0.0.1', port: 0, socket: { data() {} } })
  const port = s.port
  s.stop(true)
  return port
}

async function main() {
  const only = process.argv.slice(2)
  const shots = only.length ? SHOTS.filter((s) => only.includes(s.name)) : SHOTS
  if (!shots.length) throw new Error(`no shot named ${only.join(', ')}. Known: ${SHOTS.map((s) => s.name).join(', ')}`)
  mkdirSync(OUT, { recursive: true })

  const port = await freePort()
  const vite = Bun.spawn([process.execPath, '--bun', 'node_modules/vite/bin/vite.js', '--host', '127.0.0.1', '--port', String(port), '--strictPort'], {
    cwd: UI,
    env: { ...process.env, KNOLL_MOCK_ONBOARDED: '1', KNOLL_MOCK_UPDATE: 'idle' },
    stdout: 'pipe',
    stderr: 'inherit',
  })
  const profile = mkdtempSync(join(tmpdir(), 'knoll-shots-'))
  const chrome = Bun.spawn(
    [
      findChrome(),
      '--headless=new',
      '--remote-debugging-port=0',
      `--user-data-dir=${profile}`,
      '--no-first-run',
      '--no-default-browser-check',
      '--hide-scrollbars',
      '--force-color-profile=srgb',
      '--font-render-hinting=none',
      `--window-size=${WIDTH},800`,
    ],
    { stdout: 'ignore', stderr: 'pipe' },
  )
  const files: string[] = []
  try {
    await waitForLine(vite.stdout, /Knoll mock \(local\)/, 'vite')
    const [, browserUrl] = await waitForLine(chrome.stderr, /DevTools listening on (ws:\/\/\S+)/, 'Chrome')
    const page = await Page.open(browserUrl)
    for (const shot of shots) {
      for (const theme of THEMES) {
        if (theme === 'dark' && !shot.dark) continue
        files.push(await take(page, port, shot, theme))
      }
    }
    page.close()
  } finally {
    chrome.kill()
    vite.kill()
    await Promise.all([chrome.exited, vite.exited])
    rmSync(profile, { recursive: true, force: true })
  }

  const pngquant = Bun.which('pngquant')
  if (!pngquant) console.log('pngquant is not on the PATH: the PNG files are not made smaller')
  let total = 0
  for (const f of files) {
    if (pngquant) Bun.spawnSync([pngquant, '--quality=80-98', '--skip-if-larger', '--strip', '--force', '--output', f, f])
    const size = statSync(f).size
    total += size
    console.log(`${f.slice(OUT.length).padEnd(28)} ${(size / 1024).toFixed(0).padStart(5)} KB`)
  }
  console.log(`${'total'.padEnd(28)} ${(total / 1024).toFixed(0).padStart(5)} KB`)
}

async function take(page: Page, port: number, shot: Shot, theme: Theme): Promise<string> {
  await page.send('Emulation.setDeviceMetricsOverride', { width: WIDTH, height: shot.height, deviceScaleFactor: 1, mobile: false })
  await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: theme }] })
  await page.send('Emulation.setLocaleOverride', { locale: 'en-US' }).catch(() => {})
  await page.send('Emulation.setTimezoneOverride', { timezoneId: 'UTC' }).catch(() => {})
  // ?mock=readme resets the scenario on each load, ?theme= sets the theme, #token= signs in to the mock hub.
  await page.send('Page.navigate', { url: `http://127.0.0.1:${port}${shot.path}?mock=readme&theme=${theme}&jobs=0#token=dev` })
  await page.waitFor(shot.ready)
  await shot.act?.(page)
  // Polls, fonts and the desktop stream settle.
  await page.eval('document.fonts.ready.then(() => true)')
  await Bun.sleep(1500)
  let clip: object | undefined
  if (shot.fullPage) {
    const { cssContentSize } = await page.send<{ cssContentSize: { height: number } }>('Page.getLayoutMetrics')
    clip = { x: 0, y: 0, width: WIDTH, height: Math.ceil(cssContentSize.height), scale: 1 }
  }
  const { data } = await page.send<{ data: string }>('Page.captureScreenshot', { format: 'png', clip, captureBeyondViewport: !!clip })
  const file = join(OUT, `${shot.name}${theme === 'dark' ? '-dark' : ''}.png`)
  await Bun.write(file, Buffer.from(data, 'base64'))
  return file
}

await main()
