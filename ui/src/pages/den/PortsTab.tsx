import { Fragment, useEffect, useRef, useState, type ReactNode } from 'react'
import { suggestedPort } from '../../api/client'
import {
  ENTRANCE_KINDS,
  createEntrance,
  listEntrances,
  removeEntrance,
  updateEntrance,
  type Entrance,
  type EntranceKind,
  type EntrancePatch,
} from '../../api/entrances'
import { listForwards, removeForward, updateForward, type ForwardPatch } from '../../api/forwards'
import {
  createPortURL,
  createRelayPortURL,
  listListening,
  listPorts,
  parseRelayRef,
  removePort,
  savePort,
  type Port,
  type RelayNodeRef,
} from '../../api/ports'
import type { Den, NodeSummary } from '../../api/types'
import { useApp } from '../../app-context'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { CopyButton } from '../../components/CopyButton'
import { ErrorNote } from '../../components/ErrorNote'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { PlugIcon } from '../../components/PortsBadge'
import { Tip } from '../../components/Tip'
import { usePoll, type Poll } from '../../hooks/usePoll'
import { can, notAllowed } from '../../lib/allowed'
import { hasFeature } from '../../lib/features'
import { count } from '../../lib/format'
import { openExternal } from '../../lib/openExternal'
import { VNC_PORT, portKey, protocolOf, suggestions } from '../../lib/ports'
import { AddEntranceDialog, type AddStart } from './ports/AddEntranceDialog'
import { EditEntranceDialog } from './ports/EditEntranceDialog'
import { EntranceRow } from './ports/EntranceRow'
import { CopyIcon } from './ports/icons'
import { KIND_LABEL, fromForward, kindGate, liveOf, whoGate } from './ports/model'
import { PROXY_HINT, ProxyCell, RELAY_ROUTE_HINT, type Via } from './ports/ProxyCell'
import { usePortsEnv, type PortsContext } from './ports/usePortsEnv'

const PORTS_POLL_MS = 3000
const ENTRANCES_POLL_MS = 2000
const COLS = 7

/** Polls every `intervalMs` while `active`. An inactive tab keeps its last data and sends no request. */
function useTabPoll<T>(load: (signal: AbortSignal) => Promise<T>, active: boolean, key: string, intervalMs = PORTS_POLL_MS): Poll<T> {
  const last = useRef<T | undefined>(undefined)
  const poll = usePoll(
    (signal) => (!active && last.current !== undefined ? Promise.resolve(last.current) : load(signal)),
    active ? intervalMs : 0,
    key,
  )
  useEffect(() => {
    last.current = poll.data
  })
  return poll
}

interface PortsTabProps {
  nodeId: string
  den: Den
  active: boolean
  mayUse: boolean
}

/** A node older than the ports API gets the upgrade chip, never the ports calls. */
export function PortsTab(props: PortsTabProps) {
  const ctx = usePortsEnv(props.nodeId, props.den)
  const { nodes, node } = ctx
  if (nodes.loading) return <p className="muted">Loading ports…</p>
  if (node && !hasFeature(node, 'ports')) {
    return (
      <div className="callout" role="note">
        <p>Port forwarding needs a newer Knoll on {node.name}.</p>
        <NeedsUpgrade node={node} feature="ports" onStarted={nodes.reload} />
      </div>
    )
  }
  return <PortsPanel {...props} ctx={ctx} />
}

interface PendingConfirm {
  title: string
  body: ReactNode
  run: () => Promise<void>
}

/** A target port of this den: its node port (if any) and its entrances. */
interface Group {
  key: string
  port: number
  protocol: 'tcp' | 'udp'
  node?: Port
  entrances: Entrance[]
}

function PortsPanel({ nodeId, den, active, mayUse, ctx }: PortsTabProps & { ctx: PortsContext }) {
  const { client, me } = useApp()
  const { env, node, relay, source } = ctx
  const localURLs = me.context === 'local'
  const relayRef: RelayNodeRef | null =
    me.context === 'relay' ? { team: me.team?.id ?? '', node: node?.id ?? nodeId } : node?.via === 'local' ? null : parseRelayRef(nodeId)
  const running = den.state === 'running'
  const watch = mayUse && running
  const nodeUDP = hasFeature(node, 'udp')

  const ports = useTabPoll((signal) => listPorts(client, nodeId, den.id, signal), active, `ports:${nodeId}:${den.id}`)
  const targets = useTabPoll(
    async (signal) => {
      if (source === 'entrances') return (await listEntrances(client, { node: nodeId, den: den.id }, signal)).entrances
      if (source === 'forwards') return (await listForwards(client, { node: nodeId, den: den.id }, signal)).map(fromForward)
      return []
    },
    active && source !== 'none',
    `entrances:${nodeId}:${den.id}:${source}`,
    ENTRANCES_POLL_MS,
  )
  const wantInto = source === 'entrances' && hasFeature(node, 'entrances')
  const into = useTabPoll(
    async (signal) => (wantInto ? (await listEntrances(client, { listen_den: den.id }, signal)).entrances.filter((e) => e.listen_den === den.id) : []),
    active && wantInto,
    `into:${den.id}:${wantInto}`,
    ENTRANCES_POLL_MS,
  )
  const listening = useTabPoll(
    (signal) => (watch ? listListening(client, nodeId, den.id, signal, nodeUDP) : Promise.resolve([])),
    active && watch,
    `listening:${nodeId}:${den.id}:${watch}:${nodeUDP}`,
  )

  const [busy, setBusy] = useState<ReadonlySet<string>>(() => new Set())
  const [rowErrors, setRowErrors] = useState<Readonly<Record<string, unknown>>>({})
  const [links, setLinks] = useState<Readonly<Record<number, Partial<Record<Via, string>>>>>({})
  const [keepPath, setKeepPath] = useState<Readonly<Record<number, boolean>>>({})
  const [confirm, setConfirm] = useState<PendingConfirm | null>(null)
  const [adding, setAdding] = useState<AddStart | null>(null)
  const [editing, setEditing] = useState<Entrance | null>(null)
  const [secret, setSecret] = useState<{ name: string; link: string } | null>(null)
  const [kindFilter, setKindFilter] = useState<EntranceKind | ''>('')
  const [protoFilter, setProtoFilter] = useState<'tcp' | 'udp' | ''>('')
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 5000)
    return () => window.clearInterval(t)
  }, [])

  const wantPeople = editing !== null && relay !== null && editing.access?.who === 'users'
  const members = usePoll(() => (wantPeople ? relay!.relay.members(relay!.team) : Promise.resolve([])), 0, `edit-members:${wantPeople}`)
  const groups = usePoll(() => (wantPeople ? relay!.relay.groups(relay!.team) : Promise.resolve([])), 0, `edit-groups:${wantPeople}`)

  const list = ports.data ?? []
  const entrances = targets.data ?? []
  const intoList = into.data ?? []
  const controls = mayUse && source !== 'none'
  // Target ports with an entrance, and the listeners of den entrances into this den.
  const used = new Set([...entrances.map((e) => portKey(e.remote_port, e.protocol)), ...intoList.map((e) => portKey(e.port ?? 0, e.protocol))])
  const suggested = watch ? suggestions(listening.data ?? [], list, den.kind, [...used]).filter((l) => nodeUDP || protocolOf(l) === 'tcp') : []
  const mayAdd = mayUse && ENTRANCE_KINDS.some((k) => kindGate(env, k).ok)
  /** Why the Relay link is the /p/ link on the relay address, not a quick route on the routes host; "" when it is a route. */
  const relayRouteWhy =
    [kindGate(env, 'route'), whoGate(env, 'route', 'link')].find((g) => !g.ok)?.reason ?? (can(den.allowed, 'forward') ? '' : 'You need the permission forward')
  const relayRoute = source === 'entrances' && relayRouteWhy === ''

  /** Runs one action of the row `key`; its error shows under the row. */
  const run = async (key: string, fn: () => Promise<void>): Promise<boolean> => {
    setBusy((s) => new Set(s).add(key))
    setRowErrors((e) => {
      const next = { ...e }
      delete next[key]
      return next
    })
    try {
      await fn()
      return true
    } catch (err) {
      setRowErrors((e) => ({ ...e, [key]: err }))
      return false
    } finally {
      setBusy((s) => {
        const next = new Set(s)
        next.delete(key)
        return next
      })
    }
  }

  const putEntrance = (e: Entrance) => {
    const put = (prev: Entrance[] | undefined) => (prev?.some((x) => x.ref === e.ref) ? prev.map((x) => (x.ref === e.ref ? e : x)) : [...(prev ?? []), e])
    if (e.node === nodeId && e.den === den.id) targets.mutate(put)
    if (e.listen_den === den.id) into.mutate(put)
  }
  const dropEntrance = (ref: string) => {
    targets.mutate((prev) => prev?.filter((x) => x.ref !== ref))
    into.mutate((prev) => prev?.filter((x) => x.ref !== ref))
  }
  const onCreated = (e: Entrance) => {
    putEntrance(e)
    if (e.access?.link) setSecret({ name: e.name || e.id, link: e.access.link })
    targets.reload()
    into.reload()
  }

  /** A hub without /api/v1/entrances takes machine changes on /api/v1/local/forwards. */
  const oldHub = source === 'forwards'
  const patchNow = async (e: Entrance, p: EntrancePatch) => {
    const next = oldHub
      ? fromForward(await updateForward(client, e.id, { running: p.running, local_port: p.port, bind: p.bind, mode: p.mode } satisfies ForwardPatch))
      : await updateEntrance(client, e.ref, p)
    // An ephemeral machine entrance goes away when it stops.
    if (p.running === false && next.kind === 'machine' && next.mode === 'ephemeral' && next.state === 'stopped') dropEntrance(e.ref)
    else putEntrance(next)
    if (next.access?.link) setSecret({ name: next.name || next.id, link: next.access.link })
  }
  const removeNow = async (e: Entrance) => {
    if (oldHub) await removeForward(client, e.id)
    else await removeEntrance(client, e.ref)
    dropEntrance(e.ref)
  }

  /** Asks first when the action closes open connections. */
  const withConfirm = (key: string, live: number, title: string, what: string, fn: () => Promise<void>) => {
    if (live === 0) {
      void run(key, fn)
      return
    }
    setConfirm({
      title,
      body: (
        <p>
          {what} has {count(live, 'open connection')}. They close.
        </p>
      ),
      run: fn,
    })
  }

  const savePortNow = async (port: number, enabled: boolean, http?: boolean, protocol?: string) => {
    const p = await savePort(client, nodeId, den.id, port, http === undefined ? { enabled } : { enabled, http }, protocol)
    ports.mutate((prev) => [...(prev ?? []).filter((x) => portKey(x.port, x.protocol) !== portKey(p.port, p.protocol)), p])
  }

  /** The one-click relay link: a quick route on the routes host (secret link, a day without use ends it). */
  const quickRoute = async (port: number, keep: boolean) => {
    const e = await createEntrance(client, { kind: 'route', node: nodeId, den: den.id, remote_port: port, quick: true, created_by: 'ui', route: { strip_prefix: !keep } })
    putEntrance(e)
    return e.access?.link ?? e.url ?? ''
  }

  /** Makes a proxy URL. The port must be enabled and HTTP on the node first. */
  const mint = (key: string, port: number, via: Via) =>
    run(key, async () => {
      const p = list.find((x) => x.port === port && protocolOf(x) === 'tcp')
      if (!p || !p.enabled || !p.http) await savePortNow(port, true, true)
      let url: string
      if (via === 'relay' && relayRoute) {
        url = await quickRoute(port, keepPath[port] ?? false)
      } else if (via === 'relay' && relayRef) {
        url = (await createRelayPortURL(client, relayRef, den.id, port)).url
      } else {
        const link = await createPortURL(client, { node: nodeId, den: den.id, port })
        url = link.browser_url || link.url
      }
      setLinks((l) => ({ ...l, [port]: { ...l[port], [via]: url } }))
    })

  // One group per target port: the node ports and the target ports of the entrances.
  const groupMap = new Map<string, Group>()
  const groupOf = (port: number, protocol: string | undefined) => {
    const key = portKey(port, protocol)
    let g = groupMap.get(key)
    if (!g) {
      g = { key, port, protocol: protocol === 'udp' ? 'udp' : 'tcp', entrances: [] }
      groupMap.set(key, g)
    }
    return g
  }
  for (const p of list) groupOf(p.port, p.protocol).node = p
  for (const e of entrances) groupOf(e.remote_port, e.protocol).entrances.push(e)
  const shown = (e: Entrance) => (!kindFilter || e.kind === kindFilter) && (!protoFilter || e.protocol === protoFilter)
  const groupList = [...groupMap.values()]
    .filter((g) => (!protoFilter || g.protocol === protoFilter) && (!kindFilter || g.entrances.some(shown)))
    .sort((a, b) => a.protocol.localeCompare(b.protocol) || a.port - b.port)
  const intoShown = intoList.filter(shown)
  const loading = ports.loading || (source !== 'none' && targets.loading)
  const kindsUsed = new Set([...entrances, ...intoList].map((e) => e.kind))

  const errorRow = (key: string, onUse?: (n: number) => void) => {
    const err = rowErrors[key]
    if (!err) return null
    const n = suggestedPort(err)
    return (
      <tr className="error-row">
        <td colSpan={COLS}>
          <div className="port-error">
            <ErrorNote error={err} />
            {n !== null && onUse && (
              <button type="button" className="btn small" onClick={() => onUse(n)}>
                Use {n}
              </button>
            )}
          </div>
        </td>
      </tr>
    )
  }

  const entranceRow = (e: Entrance, isInto = false) => {
    const key = `e:${e.ref}`
    const name = `${KIND_LABEL[e.kind]} ${e.name || e.port || ''}`.trim()
    return (
      <Fragment key={e.ref}>
        <EntranceRow
          e={e}
          into={isInto}
          controls={controls}
          busy={busy.has(key)}
          now={now}
          onStart={() => void run(key, () => patchNow(e, { running: true }))}
          onStop={() => withConfirm(key, liveOf(e), 'Stop entrance', name, () => patchNow(e, { running: false }))}
          onEdit={() => setEditing(e)}
          onRemove={() => withConfirm(key, liveOf(e), 'Remove entrance', name, () => removeNow(e))}
          onOpen={(url) => void openExternal(client, url)}
        />
        {errorRow(key, (n) => void run(key, () => patchNow(e, { port: n, running: true })))}
      </Fragment>
    )
  }

  const groupHead = (g: Group) => {
    const key = `p:${g.key}`
    const p = g.node
    const what = `${g.protocol === 'udp' ? 'UDP port' : 'port'} ${g.port}`
    const proxy = g.protocol === 'tcp' && (p?.enabled ?? true)
    return (
      <tr className="group-row">
        <th colSpan={COLS} scope="rowgroup">
          <div className="port-group">
            <span className="port-remote">
              <PlugIcon size={13} />
              <span className="port-num">{g.key.includes('/') ? g.key : `${g.port}/tcp`}</span>
              {p?.name && <span className="muted small">{p.name}</span>}
              {p && !p.enabled && <span className="badge">Disabled on the node</span>}
            </span>
            {proxy && (
              <ProxyCell
                port={g.port}
                urls={links[g.port]}
                local={mayUse && localURLs}
                relay={mayUse && relayRef !== null}
                relayRoute={relayRoute}
                keepPath={keepPath[g.port] ?? false}
                onKeepPath={(keep) => setKeepPath((k) => ({ ...k, [g.port]: keep }))}
                busy={busy.has(key)}
                onMint={(via) => void mint(key, g.port, via)}
                onOpen={(url) => void openExternal(client, url)}
              />
            )}
            {mayUse && (
              <span className="actions nowrap port-group-actions">
                {p && !p.enabled && (
                  <button
                    type="button"
                    className="btn small"
                    aria-label={`Enable ${what}`}
                    disabled={busy.has(key) || (g.protocol === 'udp' && !nodeUDP)}
                    onClick={() => void run(key, () => savePortNow(g.port, true, undefined, p.protocol))}
                  >
                    Enable
                  </button>
                )}
                {mayAdd && (
                  <button type="button" className="btn small" aria-label={`Add an entrance to ${what}`} onClick={() => setAdding({ port: g.port, protocol: g.protocol })}>
                    + Entrance
                  </button>
                )}
                {p && g.entrances.length === 0 && (
                  <Tip text="Remove the port from the node" focusable={false}>
                    <button
                      type="button"
                      className="btn icon small ghost"
                      aria-label={`Remove ${what}`}
                      disabled={busy.has(key) || (g.protocol === 'udp' && !nodeUDP)}
                      onClick={() =>
                        withConfirm(key, p.connections, 'Remove port', `Port ${g.port}`, async () => {
                          await removePort(client, nodeId, den.id, g.port, p.protocol)
                          ports.mutate((prev) => prev?.filter((x) => portKey(x.port, x.protocol) !== g.key))
                        })
                      }
                    >
                      <span aria-hidden="true">×</span>
                    </button>
                  </Tip>
                )}
              </span>
            )}
          </div>
        </th>
      </tr>
    )
  }

  const head = (
    <thead>
      <tr>
        <th scope="col" className="c-kind">
          <span className="sr-only">Kind</span>
        </th>
        <th scope="col">Address</th>
        <th scope="col">Access</th>
        <th scope="col">State</th>
        <th scope="col">Traffic</th>
        <th scope="col" className="c-by">
          By
        </th>
        <th scope="col" className="c-act">
          <span className="sr-only">Actions</span>
        </th>
      </tr>
    </thead>
  )

  return (
    <div className="stack ports-tab">
      {!running && (
        <div className="callout" role="note">
          Ports work while the den runs.
        </div>
      )}
      <ErrorNote error={ports.error ?? targets.error} />
      {secret && (
        <div className="callout ok one-time-link" role="status">
          <div className="stack tight">
            <strong>Secret link of {secret.name}. It shows only this time.</strong>
            <span className="name-line">
              <code className="port-url">{secret.link}</code>
              <CopyButton text={secret.link} label="Copy the secret link" className="btn small" icon={<CopyIcon />} />
            </span>
          </div>
          <button type="button" className="btn ghost icon small" aria-label="Close" onClick={() => setSecret(null)}>
            ×
          </button>
        </div>
      )}

      <section className="stack" aria-labelledby="ports-own">
        <div className="section-head">
          <h3 id="ports-own" className="h3">
            Ports of this den
          </h3>
          <div className="table-filters">
            {source === 'entrances' && (
              <select aria-label="Kind" value={kindFilter} onChange={(e) => setKindFilter(e.target.value as EntranceKind | '')}>
                <option value="">All kinds</option>
                {ENTRANCE_KINDS.filter((k) => kindsUsed.has(k) || k === kindFilter).map((k) => (
                  <option key={k} value={k}>
                    {KIND_LABEL[k]}
                  </option>
                ))}
              </select>
            )}
            {nodeUDP && (
              <select aria-label="Protocol" value={protoFilter} onChange={(e) => setProtoFilter(e.target.value as 'tcp' | 'udp' | '')}>
                <option value="">TCP and UDP</option>
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
              </select>
            )}
            {mayUse && (
              <Tip text={mayAdd ? '' : notAllowed('forward', 'den')} focusable={!mayAdd}>
                <button type="button" className="btn small primary" aria-label="Add an entrance" disabled={!mayAdd} onClick={() => setAdding({})}>
                  + Add
                </button>
              </Tip>
            )}
          </div>
        </div>

        {suggested.length > 0 && (
          <div className="port-suggestions" role="group" aria-label="Listening ports">
            <span className="muted small">Listening</span>
            {suggested.map((l) => (
              <button
                key={portKey(l.port, l.protocol)}
                type="button"
                className="port-suggest"
                title={`Add ${protocolOf(l) === 'udp' ? 'UDP ' : ''}port ${l.port}`}
                disabled={!mayAdd}
                onClick={() => setAdding({ port: l.port, protocol: protocolOf(l) })}
              >
                <span aria-hidden="true">+</span> {portKey(l.port, l.protocol)}
                {l.process && ` · ${l.process}`}
              </button>
            ))}
          </div>
        )}

        <div className="table-wrap card flush compact-wrap">
          {loading ? (
            <p className="port-empty muted">Loading ports…</p>
          ) : groupList.length === 0 ? (
            <p className="port-empty muted">
              <PlugIcon size={16} /> {kindFilter || protoFilter ? 'No port matches the filter.' : mayUse ? 'No ports yet. Add one, or click a listening port.' : 'No ports yet.'}
            </p>
          ) : (
            <table className="table compact-table port-table" aria-label="Ports of this den">
              {head}
              {groupList.map((g) => (
                <tbody key={g.key}>
                  {groupHead(g)}
                  {errorRow(`p:${g.key}`)}
                  {g.entrances.filter(shown).map((e) => entranceRow(e))}
                  {g.entrances.length === 0 && (
                    <tr className="item port-row off">
                      <td />
                      <td colSpan={COLS - 1} className="muted small">
                        No entrance. {g.protocol === 'tcp' ? 'Proxy URLs work while the port is enabled.' : 'Add an entrance to reach it.'}
                      </td>
                    </tr>
                  )}
                </tbody>
              ))}
            </table>
          )}
        </div>
      </section>

      {(wantInto || intoList.length > 0) && (
        <section className="stack" aria-labelledby="ports-into">
          <div className="section-head">
            <h3 id="ports-into" className="h3">
              Ports into other dens
            </h3>
            {mayUse && can(den.allowed, 'forward') && kindGate(env, 'den').ok && (
              <button type="button" className="btn small" aria-label="Add a port of another den" onClick={() => setAdding({ kind: 'den', into: true })}>
                + Add
              </button>
            )}
          </div>
          <p className="muted small">Ports of other dens that open inside {den.name}. Programs here connect to the address.</p>
          <div className="table-wrap card flush compact-wrap">
            {intoShown.length === 0 ? (
              <p className="port-empty muted">None.</p>
            ) : (
              <table className="table compact-table port-table" aria-label="Ports into other dens">
                {head}
                <tbody>{intoShown.map((e) => entranceRow(e, true))}</tbody>
              </table>
            )}
          </div>
        </section>
      )}

      {mayUse && (localURLs || relayRef) && (
        <p className="muted small port-hint">
          Proxy URLs: {PROXY_HINT} Quick links stay valid while the port is enabled.{relayRoute && ` Relay: ${RELAY_ROUTE_HINT}`}
        </p>
      )}
      {mayUse && relayRef && source === 'entrances' && !relayRoute && env.relayInfo && (
        <p className="muted small port-hint" role="note">
          {env.relayInfo.entrances?.routes
            ? `${relayRouteWhy}: Relay links use the relay address, where apps get no cookies and no absolute paths.`
            : `Relay links use the relay address, where apps get no cookies and no absolute paths. ${
                env.relayInfo.entrances?.routes_off
                  ? `Routes are off: ${env.relayInfo.entrances.routes_off}.`
                  : 'The relay operator can set a routes host for them.'
              }`}
        </p>
      )}
      {source === 'none' && me.context === 'local' && (
        <p className="muted small port-hint" role="note">
          Entrances need the Knoll app or <code>knoll serve</code> on this machine.
        </p>
      )}

      <AddEntranceDialog
        open={adding !== null}
        onClose={() => setAdding(null)}
        env={env}
        den={den}
        nodeId={nodeId}
        nodes={ctx.nodes.data ?? ([] as NodeSummary[])}
        start={adding ?? {}}
        listening={(listening.data ?? []).filter((l) => !(den.kind === 'desktop' && l.port === VNC_PORT && protocolOf(l) === 'tcp'))}
        relay={relay}
        onCreated={onCreated}
        relayLink={mayUse && relayRoute}
        onProxyOnly={async (port, keep) => {
          await savePortNow(port, true, true)
          if (!relayRoute) return
          setKeepPath((k) => ({ ...k, [port]: keep }))
          const url = await quickRoute(port, keep)
          setLinks((l) => ({ ...l, [port]: { ...l[port], relay: url } }))
        }}
      />
      <EditEntranceDialog
        entrance={editing}
        den={den}
        env={env}
        members={members.data ?? []}
        groups={groups.data ?? []}
        onClose={() => setEditing(null)}
        onSaved={(e) => {
          putEntrance(e)
          if (e.access?.link) setSecret({ name: e.name || e.id, link: e.access.link })
        }}
      />
      <ConfirmDialog
        open={confirm !== null}
        title={confirm?.title ?? ''}
        confirmLabel={confirm?.title ?? ''}
        danger
        onClose={() => setConfirm(null)}
        onConfirm={async () => {
          await confirm?.run()
        }}
      >
        {confirm?.body}
      </ConfirmDialog>
    </div>
  )
}
