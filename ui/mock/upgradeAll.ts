import type { NodeSummary, UpdateStatus, UpgradeAll, UpgradeAllTarget } from '../src/api/types.ts'
import { HttpError } from './engines.ts'
import type { MockNode } from './nodes.ts'
import type { MockRelay } from './relay.ts'
import { MOCK_VERSION, remoteProgress } from './updates.ts'

// /api/v1/updates/all... of the mock hub (internal/hub/upgradeall.go, short): a plan from the nodes, the relays
// of the profiles and this machine, and a run on the clock. Nodes three at a time, then relay hosts one at a time,
// then this machine (the update of mock/updates.ts). A node named gpu-box fails once, for the summary.

/** A relay of the profiles: the operator's session (or another one) and whether it is the operator. */
export interface AllRelay {
  url: string
  relay: MockRelay
  operator: boolean
  /** The profile of the operator, else the first one. */
  profile: string
  profiles: string[]
}

export interface AllSources {
  nodes: () => NodeSummary[]
  relays: () => AllRelay[]
  local: () => UpdateStatus
  localName: () => string
  applyLocal: () => void
  /** The mock nodes, to give a node its new version. */
  nodeMap: Map<string, MockNode>
}

/** How long one node or relay upgrades. A scenario sets a slow pace for screenshots. */
export const allPace = { nodeMs: 9000 }

const FAILS = 'gpu-box'

const vless = (v: string | undefined) => (v ?? '').replace(/^v/, '')
const newer = (a: string | undefined, b: string | undefined) => {
  const pa = vless(a).split(/[.-]/).map(Number)
  const pb = vless(b).split(/[.-]/).map(Number)
  for (let i = 0; i < 3; i++) if ((pa[i] || 0) !== (pb[i] || 0)) return (pa[i] || 0) > (pb[i] || 0)
  return false
}

interface Timed {
  start: number
  end: number
  fail?: string
}

/** A run of plan that ended a minute ago: every target that could run upgraded, gpu-box failed. */
export function endedRun(plan: UpgradeAllTarget[]): UpgradeAll {
  return {
    state: 'done',
    started_at: new Date(Date.now() - 6 * 60_000).toISOString(),
    ended_at: new Date(Date.now() - 60_000).toISOString(),
    targets: plan.map((t) =>
      t.state !== 'pending'
        ? t
        : t.name === FAILS
          ? { ...t, state: 'failed', reason: `Rolled back: the new version did not start, v${MOCK_VERSION} runs again` }
          : { ...t, state: 'done' },
    ),
  }
}

export class MockUpgradeAll {
  private run: UpgradeAll | null = null
  private times = new Map<string, Timed>()
  private localApplied = false
  private canceled = false

  constructor(private src: AllSources) {}

  /** A scenario: no run, or a run that ended some minutes ago. */
  reset(done?: UpgradeAll) {
    this.run = done ?? null
    this.times.clear()
    this.localApplied = false
  }

  plan(): UpgradeAllTarget[] {
    const relays = this.src.relays()
    const hosted = new Map<string, string>()
    const nodes: UpgradeAllTarget[] = []
    const hosts: UpgradeAllTarget[] = []
    const seen = new Set<string>()
    for (const n of this.src.nodes()) {
      if (n.via !== 'relay' || seen.has(n.id)) continue
      seen.add(n.id)
      const t: UpgradeAllTarget = { id: `node:${n.id}`, kind: 'node', name: n.name, ref: n.ref, from: n.version, state: 'skipped' }
      const u = n.update
      if (u?.relay_host) {
        const r = relays.find((x) => !!n.profile && x.profiles.includes(n.profile))
        if (r?.operator) {
          hosted.set(r.url, n.name)
          continue
        }
        hosts.push({ ...t, restarts_relay: true, reason: 'Also runs the relay: upgrading it restarts the relay, so it needs the relay operator role.' })
        continue
      }
      const next = u && newer(u.latest, n.version) ? vless(u.latest) : undefined
      if (!n.online) t.reason = 'Offline.'
      else if (!next) t.reason = `Already on v${vless(n.version)}, the newest version.`
      else if (n.allowed && !n.allowed.includes('upgrade'))
        t.reason = 'Not allowed: your role or the team rules do not give you "upgrade" on this node. Ask a team manager.'
      else if (u?.method === 'image') t.reason = 'Runs in a container: it upgrades with a new image on its machine.'
      else Object.assign(t, { state: 'pending', to: next, restarts_relay: !!u?.restarts_relay || undefined })
      ;(t.restarts_relay ? hosts : nodes).push(t)
    }
    for (const r of relays) {
      const u = r.relay.update
      const t: UpgradeAllTarget = {
        id: `relay:${r.url}`,
        kind: 'relay',
        name: new URL(r.url).host,
        profile: r.profile,
        node: hosted.get(r.url),
        from: r.relay.version,
        restarts_relay: true,
        state: 'skipped',
      }
      const next = u && newer(u.latest, r.relay.version) ? vless(u.latest) : undefined
      if (!r.operator) t.reason = 'Needs the relay operator role.'
      else if (!u) t.reason = 'The relay does not update itself.'
      else if (!next) t.reason = `Already on v${vless(r.relay.version)}, the newest version.`
      else if (u.method === 'none') t.reason = u.detail || 'The relay cannot install updates by itself.'
      else Object.assign(t, { state: 'pending', to: next })
      hosts.push(t)
    }
    const st = this.src.local()
    const local: UpgradeAllTarget = { id: 'local', kind: 'local', name: this.src.localName(), from: st.current, state: 'skipped' }
    if (!newer(st.latest, st.current)) local.reason = `Already on v${st.current}, the newest version.`
    else if (st.method === 'none') local.reason = st.detail || 'Knoll cannot install updates on this machine.'
    else Object.assign(local, { state: 'pending', to: st.latest })
    const byName = (a: UpgradeAllTarget, b: UpgradeAllTarget) => a.name.localeCompare(b.name)
    return [...nodes.sort(byName), ...hosts.sort(byName), local]
  }

  start(): UpgradeAll {
    if (this.run?.state === 'running') throw new HttpError(409, 'conflict', 'An upgrade of all runs already')
    this.run = { targets: this.plan(), state: 'running', started_at: new Date().toISOString() }
    this.times.clear()
    this.localApplied = false
    this.canceled = false
    this.schedule(Date.now())
    return this.current()
  }

  /** Gives each pending target its time slot, from now: nodes three at a time, then relays, then this machine. */
  private schedule(now: number) {
    if (!this.run) return
    const ms = allPace.nodeMs
    const pending = this.run.targets.filter((t) => t.state === 'pending' && !this.times.has(t.id))
    const nodes = pending.filter((t) => t.kind === 'node' && !t.restarts_relay)
    const hosts = pending.filter((t) => t.kind === 'relay' || t.restarts_relay)
    let at = now
    nodes.forEach((t, i) => {
      const start = now + Math.floor(i / 3) * ms + (i % 3) * 700
      this.times.set(t.id, { start, end: start + ms * (1 + (i % 3) * 0.15), fail: t.name === FAILS ? `Rolled back: the new version did not start, v${MOCK_VERSION} runs again` : undefined })
      at = Math.max(at, start + ms * (1 + (i % 3) * 0.15))
    })
    for (const t of hosts) {
      this.times.set(t.id, { start: at, end: at + ms })
      at += ms
    }
    const local = pending.find((t) => t.kind === 'local')
    if (local) this.times.set(local.id, { start: at, end: Number.POSITIVE_INFINITY })
  }

  current(): UpgradeAll {
    if (!this.run) throw new HttpError(404, 'not_found', 'no upgrade of all ran since Knoll started')
    if (this.run.state === 'running') this.advance(Date.now())
    return structuredClone(this.run)
  }

  private advance(now: number) {
    const run = this.run!
    for (const t of run.targets) {
      const tm = this.times.get(t.id)
      if (!tm || (t.state !== 'pending' && t.state !== 'running') || now < tm.start) continue
      if (t.kind === 'local') {
        if (!this.localApplied) {
          this.localApplied = true
          this.src.applyLocal()
        }
        t.state = 'running'
        const st = this.src.local()
        if (st.current === t.to) Object.assign(t, { state: 'done', progress: undefined })
        else if (st.state === 'error') Object.assign(t, { state: 'failed', reason: st.error, progress: undefined })
        else t.progress = st.progress ?? st.run?.progress
        continue
      }
      const f = Math.min(1, (now - tm.start) / (tm.end - tm.start))
      if (f < 1) {
        Object.assign(t, { state: 'running', job: `jall${t.id.length}`, progress: remoteProgress(f, t.to ?? '') })
        continue
      }
      if (tm.fail) {
        Object.assign(t, { state: 'failed', reason: tm.fail, progress: undefined })
        continue
      }
      Object.assign(t, { state: 'done', progress: undefined })
      const id = t.id.slice('node:'.length)
      const n = t.kind === 'node' ? this.src.nodeMap.get(id) : undefined
      if (n?.info.update) Object.assign(n.info, { version: t.to, update: { ...n.info.update, current: t.to, latest: t.to, state: 'idle' } })
    }
    if (run.targets.every((t) => t.state !== 'pending' && t.state !== 'running')) {
      run.state = this.canceled ? 'canceled' : 'done'
      run.ended_at = new Date(now).toISOString()
    }
  }

  cancel(): UpgradeAll {
    if (this.run?.state === 'running') {
      this.canceled = true
      for (const t of this.run.targets) if (t.state === 'pending') Object.assign(t, { state: 'canceled', reason: 'Canceled before it started.' })
    }
    return this.current()
  }

  retry(id: string): UpgradeAll {
    const run = this.run
    if (!run) throw new HttpError(404, 'not_found', 'no upgrade of all ran')
    if (run.state === 'running') throw new HttpError(409, 'conflict', 'The upgrade of all runs: try again when it ends')
    const t = run.targets.find((x) => x.id === id)
    if (!t || (t.state !== 'failed' && t.state !== 'canceled')) throw new HttpError(409, 'conflict', 'only a failed or canceled target runs again')
    Object.assign(t, { state: 'pending', reason: undefined, progress: undefined })
    this.times.delete(id)
    run.state = 'running'
    run.ended_at = undefined
    this.canceled = false
    this.schedule(Date.now())
    const tm = this.times.get(id)
    if (tm) tm.fail = undefined
    return this.current()
  }
}
