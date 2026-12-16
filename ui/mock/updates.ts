import { setTimeout as sleep } from 'node:timers/promises'
import type { LatestReleases, Progress, ProgressStep, UpdateChannel, UpdateMethod, UpdateMode, UpdateRun, UpdateStatus } from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import { iso } from './nodes.ts'

// Self-update mock. KNOLL_MOCK_UPDATE=<start state> (default available):
// idle|available|downloading|homebrew|homebrew-installing|deb|none|error|auth.
export type UpdateStart =
  | 'idle'
  | 'available'
  | 'downloading'
  | 'homebrew'
  | 'homebrew-installing'
  | 'deb'
  | 'none'
  | 'error'
  | 'auth'

/** The version of every current mock node, relay and hub. */
export const MOCK_VERSION = '0.3.0'
/** The newest stable release that the mock knows. */
export const MOCK_LATEST = '0.3.1'
const CURRENT = MOCK_VERSION
const LATEST = MOCK_LATEST
const BETA = '0.4.0-beta.1'
const SIZE = 48_200_000
/** Download time after "Update now"; the "downloading" start state downloads slowly, for screenshots. */
const APPLY_MS = 5_000
const SLOW_MS = 90_000
/** Homebrew or dpkg installs this long; the "homebrew-installing" start state installs slowly, for screenshots. */
const INSTALL_MS = 4_000
const SLOW_INSTALL_MS = 120_000
/** The server is down this long while it "restarts". */
const RESTART_MS = 3_000

const NOTES = `## What is new
- **Self-update**: Knoll checks for new versions and installs them.
- The header shows a small badge when an update waits for you.
- Run \`knoll update\` on the command line.

## Fixes
- Dens keep their tags after a restart.
- See the [full changelog](https://github.com/mburakdonmez/knoll/releases).`

const METHOD: Record<UpdateStart, UpdateMethod> = {
  idle: 'self',
  available: 'self',
  downloading: 'self',
  homebrew: 'homebrew',
  'homebrew-installing': 'homebrew',
  deb: 'deb',
  none: 'none',
  error: 'self',
  auth: 'self',
}

const LABEL: Record<UpdateMethod, string> = {
  self: 'Self',
  homebrew: 'Homebrew',
  deb: 'Debian package',
  service: 'Service',
  system: 'System',
  image: 'Container',
  none: 'Manual',
}

const DETAIL: Partial<Record<UpdateMethod, string>> = {
  homebrew: 'Installed with Homebrew',
  deb: 'Installed from a .deb package',
  none: 'The app folder is not writable',
}

/** progress.step while the package manager installs. */
const INSTALL_STEP: Partial<Record<UpdateMethod, string>> = {
  homebrew: 'Upgrading with Homebrew…',
  deb: 'Installing package…',
}

/** Screenshot scenarios of the updater process: an install that runs, one that worked, one that rolled back. */
export type RunScenario = 'running' | 'succeeded' | 'rolled-back'

const BREW_COMMAND = 'brew upgrade --cask mburakdonmez/knoll/knoll'

/** The steps of a Homebrew cask install by the updater (weights like internal/update/updater.go). */
const CASK_STEPS: [string, string, number][] = [
  ['wait', 'Wait for Knoll to quit', 5],
  ['backup', `Save a copy of v${CURRENT}`, 9],
  ['brew_update', 'Update Homebrew', 9],
  ['download', `Download v${LATEST}`, 29],
  ['install', `Install v${LATEST} with Homebrew`, 14],
  ['verify', `Check v${LATEST}`, 9],
  ['quarantine', 'Remove the quarantine', 5],
  ['start', `Start v${LATEST}`, 20],
]

/** The run of a scenario, with the same id as its app_update job. */
export function mockRun(kind: RunScenario, id: string): UpdateRun {
  const at = (i: number): ProgressStep['state'] => {
    if (kind === 'succeeded') return 'done'
    if (kind === 'running') return i < 3 ? 'done' : i === 3 ? 'active' : 'pending'
    return i < 7 ? 'done' : 'failed'
  }
  const steps: ProgressStep[] = CASK_STEPS.map(([sid, label, weight], i) => ({ id: sid, label, weight, state: at(i) }))
  const base = { id, from: CURRENT, to: LATEST, started_at: iso(kind === 'running' ? 1 : 6) }
  if (kind === 'running') {
    return {
      ...base,
      state: 'running',
      progress: { step: `Download v${LATEST} 42%`, percent: 5 + 9 + 9 + 29 * 0.42, steps },
      log: [
        '==> Fetching downloads for: knoll',
        `==> Downloading https://github.com/mburakdonmez/knoll/releases/download/v${LATEST}/Knoll-${LATEST}-arm64.zip`,
      ],
    }
  }
  if (kind === 'succeeded') {
    const result = `Updated to v${LATEST}`
    return { ...base, state: 'succeeded', progress: { step: result, percent: 100, steps }, result, finished_at: iso(3) }
  }
  const reason = `v${LATEST} did not start within 2 min`
  const result = `Update failed, back on v${CURRENT}: ${reason}`
  steps.push(
    { id: 'restore', label: `Restore v${CURRENT}`, state: 'done', weight: 0 },
    { id: 'start_old', label: `Start v${CURRENT}`, state: 'done', weight: 0 },
  )
  return {
    ...base,
    state: 'rolled_back',
    progress: { step: result, percent: 100, steps },
    result,
    error: `${reason}.\nGET http://127.0.0.1:7777/api/v1/me: connection refused\nThe app log: ~/Library/Logs/Knoll/knoll.log`,
    command: BREW_COMMAND,
    finished_at: iso(4),
  }
}

export class MockUpdates {
  private current = CURRENT
  private latest?: string
  private state: UpdateStatus['state'] = 'available'
  private method: UpdateMethod = 'self'
  private lastCheck?: string
  private error?: string
  private authRequired = false
  private tokenSet = false
  private download?: { start: number; ms: number }
  private installUntil = 0
  private restartAt = 0
  private run?: UpdateRun
  mode: UpdateMode = 'ask'
  channel: UpdateChannel = 'stable'

  constructor(private readonly start: UpdateStart) {
    this.reset()
  }

  /** Back to the start state of KNOLL_MOCK_UPDATE (or of the scenario); with a run scenario, Homebrew and that run of the updater. */
  reset(scenario?: { kind: RunScenario; id: string }, scenarioStart?: UpdateStart) {
    const start: UpdateStart = scenario ? 'homebrew' : (scenarioStart ?? this.start)
    this.method = METHOD[start] ?? 'self'
    this.current = CURRENT
    this.lastCheck = iso(3)
    this.latest = LATEST
    this.state = 'available'
    this.error = undefined
    this.authRequired = false
    this.download = undefined
    this.installUntil = 0
    this.restartAt = 0
    this.run = scenario && mockRun(scenario.kind, scenario.id)
    if (scenario?.kind === 'running') this.state = 'installing'
    if (scenario?.kind === 'succeeded') {
      this.current = LATEST
      this.state = 'idle'
    }
    if (start === 'idle') {
      this.latest = CURRENT
      this.state = 'idle'
    } else if (start === 'downloading') {
      this.state = 'downloading'
      this.download = { start: Date.now(), ms: SLOW_MS }
    } else if (start === 'homebrew-installing') {
      this.state = 'installing'
      this.installUntil = Date.now() + SLOW_INSTALL_MS
    } else if (start === 'error') {
      this.state = 'error'
      this.latest = undefined
      this.error = 'Could not reach github.com: connection timed out.'
    } else if (start === 'auth') {
      this.state = 'error'
      this.latest = undefined
      this.authRequired = true
      this.error = 'GitHub answered 404: the release source needs a token.'
    }
  }

  /** GET /api/v1/updates/releases: what the hub reads with its token. */
  releases(): LatestReleases {
    return { stable: LATEST, beta: BETA, checked_at: this.lastCheck }
  }

  /** The token changed in the settings. */
  setToken(set: boolean) {
    this.tokenSet = set
  }

  /** False while the mock server "restarts". */
  healthy(): boolean {
    this.advance()
    return !(this.restartAt && Date.now() < this.restartAt + RESTART_MS && Date.now() >= this.restartAt)
  }

  status(): UpdateStatus {
    this.advance()
    const newer = !!this.latest && this.latest !== this.current
    const s: UpdateStatus = {
      current: this.current,
      latest: this.latest,
      channel: this.channel,
      mode: this.mode,
      state: this.state,
      method: this.method,
      method_label: LABEL[this.method],
      detail: DETAIL[this.method],
      last_check_at: this.lastCheck,
      error: this.error,
      auth_required: this.authRequired || undefined,
    }
    if (newer) {
      s.notes_md = NOTES
      s.published_at = iso(60 * 26)
      s.release_url = `https://github.com/mburakdonmez/knoll/releases/tag/v${this.latest}`
      if (this.method === 'homebrew') s.command = BREW_COMMAND
      if (this.method === 'deb') s.command = `sudo dpkg -i /home/demo/.knoll/updates/knoll_${this.latest}_amd64.deb`
    }
    if (this.download && this.state === 'downloading') {
      const elapsed = Date.now() - this.download.start
      const frac = Math.min(1, elapsed / this.download.ms)
      const rate = SIZE / (this.download.ms / 1000)
      s.progress = {
        step: 'Downloading',
        percent: frac * 100,
        bytes_done: Math.round(SIZE * frac),
        bytes_total: SIZE,
        bytes_per_sec: rate,
        eta_sec: (this.download.ms - elapsed) / 1000,
      }
    }
    const step = INSTALL_STEP[this.method]
    if (this.state === 'installing' && step && this.installUntil) s.progress = { step }
    if (this.run) {
      s.run = structuredClone(this.run)
      if (this.run.state === 'running') s.progress = structuredClone(this.run.progress)
    }
    return s
  }

  async check(): Promise<UpdateStatus> {
    if (this.state === 'downloading' || this.state === 'installing') return this.status()
    this.state = 'checking'
    await sleep(1200)
    this.lastCheck = new Date().toISOString()
    if (this.authRequired && !this.tokenSet) {
      this.state = 'error'
      this.error = 'GitHub answered 404: the release source needs a token.'
      return this.status()
    }
    this.authRequired = false
    this.error = undefined
    this.latest = this.channel === 'beta' ? BETA : LATEST
    this.state = this.latest === this.current ? 'idle' : 'available'
    return this.status()
  }

  apply(): UpdateStatus {
    this.advance()
    const st = this.state
    if (this.method === 'none') throw new HttpError(409, 'conflict', 'this installation updates by hand')
    if (st === 'ready' && this.method === 'self') {
      this.restart()
      return this.status()
    }
    if (st !== 'available') throw new HttpError(409, 'conflict', 'no update is available')
    this.state = 'downloading'
    this.download = { start: Date.now(), ms: APPLY_MS }
    return this.status()
  }

  /** The desktop app relaunches: installing now, the server goes down in a second. */
  private restart() {
    this.state = 'installing'
    this.restartAt = Date.now() + 1000
  }

  /**
   * Moves the time-based steps: download done → self restarts, the package managers install
   * (installing with a step) and then restart, service is ready; restart done → the new version.
   */
  private advance() {
    const now = Date.now()
    if (this.state === 'downloading' && this.download && now - this.download.start >= this.download.ms) {
      this.download = undefined
      if (this.method === 'self') this.restart()
      else if (INSTALL_STEP[this.method]) {
        this.state = 'installing'
        this.installUntil = now + INSTALL_MS
      } else this.state = 'ready'
    }
    if (this.state === 'installing' && this.installUntil && now >= this.installUntil) {
      this.installUntil = 0
      this.restartAt = now
    }
    if (this.state === 'installing' && this.restartAt && now >= this.restartAt + RESTART_MS) {
      this.restartAt = 0
      this.current = this.latest ?? this.current
      this.state = 'idle'
    }
  }
}

/** The steps of a remote upgrade (a node or the relay host) at share f (0 to 1) of its time. */
export function remoteProgress(f: number, to: string): Progress {
  const steps: [string, string][] = [
    ['download', `Download v${to}`],
    ['verify', 'Check the signature'],
    ['install', `Install v${to}`],
    ['start', `Start v${to}`],
  ]
  const at = Math.min(steps.length - 1, Math.floor(f * steps.length))
  return {
    step: steps[at][1],
    percent: Math.min(100, Math.round(f * 100)),
    steps: steps.map(([id, label], i) => ({ id, label, weight: 25, state: i < at || f >= 1 ? 'done' : i === at ? 'active' : 'pending' })),
  }
}

/** A remote upgrade that the mock runs for MS: the Progress at each moment, and done after it. */
export const REMOTE_UPGRADE_MS = 9000
