import { useState, type FormEvent } from 'react'
import { suggestedPort } from '../../../api/client'
import {
  ENTRANCE_KINDS,
  createEntrance,
  type Entrance,
  type EntranceAccess,
  type EntranceKind,
  type EntranceRequest,
  type RouteOptions,
} from '../../../api/entrances'
import { ALL_INTERFACES, DEFAULT_BIND, createForward, type ForwardMode } from '../../../api/forwards'
import type { ListeningPort } from '../../../api/ports'
import type { RelayApi } from '../../../api/relay'
import type { Den, DenEntry, NodeSummary } from '../../../api/types'
import { useApp } from '../../../app-context'
import { ConfirmDialog } from '../../../components/ConfirmDialog'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { Tip } from '../../../components/Tip'
import { usePoll } from '../../../hooks/usePoll'
import { portKey, protocolOf } from '../../../lib/ports'
import { AccessEditor } from './AccessEditor'
import { KindIcon } from './icons'
import { RELAY_ROUTE_HINT } from './ProxyCell'
import { KeepPathCheck, RouteOptionsEditor } from './RouteOptionsEditor'
import {
  KIND_HELP,
  KIND_LABEL,
  NAME_RE,
  defaultWho,
  fromForward,
  kindGate,
  kindProtocols,
  routeDiff,
  suggestName,
  type PortsEnv,
} from './model'

/** Where the dialog starts. */
export interface AddStart {
  kind?: EntranceKind
  port?: number
  protocol?: 'tcp' | 'udp'
  /** Den tab: a port of another den into this one. */
  into?: boolean
}

interface Props {
  open: boolean
  onClose: () => void
  env: PortsEnv
  den: Den
  /** Node ref (local hub) or node id (relay) of the den. */
  nodeId: string
  nodes: NodeSummary[]
  start: AddStart
  listening: ListeningPort[]
  relay: { relay: RelayApi; team: string } | null
  onCreated: (e: Entrance) => void
  /** The Relay link of a port is a quick route on the routes host: Proxy URL only makes it, with Keep the path. */
  relayLink: boolean
  /** Enables a TCP port with HTTP on the node, for proxy URLs only, and makes the relay link when relayLink. */
  onProxyOnly: (port: number, keepPath: boolean) => Promise<void>
}

/** A valid port number, or null. */
function portNumber(v: string): number | null {
  const n = Number(v)
  return v.trim() !== '' && Number.isInteger(n) && n >= 1 && n <= 65535 ? n : null
}

/** The Add dialog: one tab for each entrance kind. A tab that cannot work says why. */
export function AddEntranceDialog(props: Props) {
  return (
    <Dialog open={props.open} title={`Add an entrance to ${props.den.name}`} onClose={props.onClose} wide>
      {props.open && <AddForm {...props} />}
    </Dialog>
  )
}

function AddForm({ onClose, env, den, nodeId, nodes, start, listening, relay, onCreated, relayLink, onProxyOnly }: Props) {
  const { client, me } = useApp()
  const firstOk = ENTRANCE_KINDS.find((k) => kindGate(env, k).ok) ?? 'machine'
  const [kind, setKind] = useState<EntranceKind>(start.kind ?? firstOk)
  const [port, setPort] = useState(start.port ? String(start.port) : '')
  const [protocol, setProtocol] = useState<'tcp' | 'udp'>(start.protocol ?? 'tcp')
  const [local, setLocal] = useState('')
  const [bind, setBind] = useState(DEFAULT_BIND)
  const [mode, setMode] = useState<ForwardMode>('persistent')
  const [into, setInto] = useState(!!start.into)
  const [other, setOther] = useState('')
  const [otherPort, setOtherPort] = useState('')
  /** null: the name follows the port (suggestName) until the user types one. */
  const [typedName, setName] = useState<string | null>(null)
  const [access, setAccess] = useState<EntranceAccess>({ who: defaultWho(env, start.kind ?? firstOk) })
  const [route, setRoute] = useState<RouteOptions>({})
  const [keepPath, setKeepPath] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [publicReq, setPublicReq] = useState<EntranceRequest | null>(null)

  const gate = kindGate(env, kind)
  const protocols = kindProtocols(env, kind)
  const proto = protocols.includes(protocol) ? protocol : 'tcp'
  const relayKind = kind === 'route' || kind === 'relay_port' || kind === 'connect'

  const wantDens = kind === 'den' && gate.ok
  const dens = usePoll((signal) => (wantDens ? client.allDens(undefined, signal) : Promise.resolve(null)), 0, `add-dens:${wantDens}`)
  const wantPeople = (kind === 'route' || kind === 'connect') && access.who === 'users' && relay !== null
  const members = usePoll(() => (wantPeople ? relay!.relay.members(relay!.team) : Promise.resolve([])), 0, `add-members:${wantPeople}`)
  const groups = usePoll(() => (wantPeople ? relay!.relay.groups(relay!.team) : Promise.resolve([])), 0, `add-groups:${wantPeople}`)

  const choices = eligibleDens(dens.data?.dens ?? [], den, nodeId, env, nodes)
  /** The picked den; the first one until the user picks. */
  const chosen = choices.find((c) => keyOf(c) === other) ?? choices[0]

  const switchKind = (k: EntranceKind) => {
    setKind(k)
    setError(null)
    setAccess({ who: defaultWho(env, k) })
    if (k !== 'machine') setMode('persistent')
  }

  const remote = portNumber(port)
  const name = typedName ?? (kind !== 'relay_port' && remote !== null ? suggestName(den.name, remote) : '')
  const listenNode = (e: DenEntry) => (env.context === 'relay' ? e.node_id : e.node_ref)

  const build = (localPort?: number): EntranceRequest | string => {
    const base = { created_by: 'ui' as const, protocol: proto }
    if (kind === 'den' && into) {
      const op = portNumber(otherPort)
      if (!chosen) return 'Pick a den.'
      if (op === null) return 'The port of the other den must be a number from 1 to 65535.'
      const lp = localPort ?? (local.trim() === '' ? undefined : portNumber(local))
      if (lp === null) return 'The port in this den must be a number from 1 to 65535.'
      return { ...base, kind, node: listenNode(chosen), den: chosen.den.id, remote_port: op, listen_node: nodeId, listen_den: den.id, port: lp, bind, mode: 'persistent' }
    }
    if (remote === null) return 'The port must be a number from 1 to 65535.'
    const req: EntranceRequest = { ...base, kind, node: nodeId, den: den.id, remote_port: remote }
    if (kind === 'machine' || kind === 'den' || kind === 'relay_port') {
      const lp = localPort ?? (local.trim() === '' ? undefined : portNumber(local))
      if (lp === null) return 'The listen port must be a number from 1 to 65535, or empty.'
      if (lp !== undefined) req.port = lp
    }
    if (kind === 'machine') Object.assign(req, { bind, mode })
    if (kind === 'den') {
      if (!chosen) return 'Pick a den.'
      Object.assign(req, { bind, mode: 'persistent', listen_node: listenNode(chosen), listen_den: chosen.den.id })
    }
    if (relayKind) {
      req.mode = 'persistent'
      if (kind !== 'relay_port' || name) {
        if (!NAME_RE.test(name)) return 'The name must be 1 to 40 characters of a-z, 0-9 and -.'
        req.name = name
      }
      req.access = kind === 'relay_port' ? { ...access, who: 'public' } : access
      if (access.who === 'users' && !access.users?.length && !access.groups?.length) return 'Pick at least one member or group.'
    }
    if (kind === 'route') {
      req.protocol = 'tcp'
      const diff = routeDiff(route)
      if (diff) req.route = diff
    }
    return req
  }

  const send = async (req: EntranceRequest) => {
    setBusy(true)
    setError(null)
    try {
      // A hub without /api/v1/entrances makes machine entrances on /api/v1/local/forwards.
      const made =
        req.kind === 'machine' && !env.hubEntrances
          ? fromForward(
              await createForward(client, {
                node: req.node,
                den: req.den,
                remote_port: req.remote_port,
                protocol: req.protocol === 'udp' ? 'udp' : undefined,
                local_port: req.port,
                bind: req.bind,
                mode: req.mode,
                created_by: 'ui',
              }),
            )
          : await createEntrance(client, req)
      onCreated(made)
      onClose()
    } catch (err) {
      setError(err)
      throw err
    } finally {
      setBusy(false)
    }
  }

  const submit = (localPort?: number) => {
    const req = build(localPort)
    if (typeof req === 'string') {
      setError(new Error(req))
      return
    }
    if (req.kind === 'relay_port' || req.access?.who === 'public') {
      setPublicReq(req)
      return
    }
    void send(req).catch(() => {})
  }

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit()
  }

  const usePort = suggestedPort(error)
  const prefix = `/f/${me.team?.slug ?? '…'}/${name || 'name'}/`

  return (
    <form className="stack add-entrance" onSubmit={onSubmit} aria-label="Add an entrance">
      <div role="tablist" aria-label="Entrance kind" className="tabs kind-tabs">
        {ENTRANCE_KINDS.map((k) => {
          const g = kindGate(env, k)
          const tab = (
            <button
              key={k}
              type="button"
              role="tab"
              aria-selected={kind === k}
              aria-disabled={!g.ok || undefined}
              className={['tab', kind === k ? 'active' : '', g.ok ? '' : 'off'].filter(Boolean).join(' ')}
              onClick={() => switchKind(k)}
            >
              <KindIcon kind={k} /> {KIND_LABEL[k]}
            </button>
          )
          return g.ok ? tab : (
            <Tip key={k} text={g.reason ?? ''} focusable={false}>
              {tab}
            </Tip>
          )
        })}
      </div>
      <p className="muted small">{KIND_HELP[kind]}</p>

      {!gate.ok ? (
        <div className="callout" role="note">
          {gate.reason}.
        </div>
      ) : (
        <>
          {kind === 'den' && (
            <div className="segmented compact" role="radiogroup" aria-label="Direction">
              <button type="button" role="radio" aria-checked={!into} className={!into ? 'active' : undefined} onClick={() => setInto(false)}>
                A port of {den.name} into another den
              </button>
              <button type="button" role="radio" aria-checked={into} className={into ? 'active' : undefined} onClick={() => setInto(true)}>
                A port of another den into {den.name}
              </button>
            </div>
          )}

          <div className="add-row">
            {!(kind === 'den' && into) && (
              <label className="field">
                <span className="label">Target port</span>
                <input
                  type="number"
                  min={1}
                  max={65535}
                  required
                  inputMode="numeric"
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                />
              </label>
            )}
            {protocols.length > 1 && (
              <label className="field">
                <span className="label">Protocol</span>
                <select value={proto} onChange={(e) => setProtocol(e.target.value as 'tcp' | 'udp')}>
                  <option value="tcp">TCP</option>
                  <option value="udp">UDP</option>
                </select>
              </label>
            )}
            {kind === 'den' && (
              <label className="field grow">
                <span className="label">{into ? 'From den' : 'Into den'}</span>
                <select value={chosen ? keyOf(chosen) : ''} onChange={(e) => setOther(e.target.value)} disabled={choices.length === 0}>
                  {choices.length === 0 && <option value="">{dens.loading ? 'Loading…' : 'No other den'}</option>}
                  {choices.map((c) => (
                    <option key={keyOf(c)} value={keyOf(c)}>
                      {c.den.name} · {c.node_name}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {kind === 'den' && into && (
              <label className="field">
                <span className="label">Its port</span>
                <input type="number" min={1} max={65535} required value={otherPort} onChange={(e) => setOtherPort(e.target.value)} />
              </label>
            )}
            {(kind === 'machine' || kind === 'den') && (
              <>
                <label className="field">
                  <span className="label">{kind === 'machine' ? 'Local port' : into ? `Port in ${den.name}` : 'Port in that den'}</span>
                  <input type="number" min={1} max={65535} placeholder="Same, or free" value={local} onChange={(e) => setLocal(e.target.value)} />
                </label>
                <label className="field">
                  <span className="label">Bind</span>
                  <select value={bind} onChange={(e) => setBind(e.target.value)}>
                    <option value={DEFAULT_BIND}>Local only</option>
                    <option value={ALL_INTERFACES}>All interfaces</option>
                  </select>
                </label>
              </>
            )}
            {kind === 'machine' && (
              <label className="field">
                <span className="label">Mode</span>
                <select value={mode} onChange={(e) => setMode(e.target.value as ForwardMode)}>
                  <option value="persistent">Persistent</option>
                  <option value="ephemeral">Ephemeral</option>
                </select>
              </label>
            )}
            {kind === 'relay_port' && (
              <label className="field">
                <span className="label">Relay port</span>
                <input
                  type="number"
                  min={1}
                  max={65535}
                  placeholder="Any free"
                  value={local}
                  onChange={(e) => setLocal(e.target.value)}
                />
                <span className="muted small">Range {env.relayInfo?.entrances?.relay_ports}</span>
              </label>
            )}
            {relayKind && (
              <label className="field grow">
                <span className="label">Name{kind === 'relay_port' && ' (optional)'}</span>
                <input type="text" pattern="[a-z0-9-]{1,40}" placeholder={kind === 'relay_port' ? 'port-N' : 'app'} value={name} onChange={(e) => setName(e.target.value)} />
              </label>
            )}
          </div>

          {!(kind === 'den' && into) && listening.length > 0 && (
            <div className="port-suggestions" role="group" aria-label="Listening ports">
              <span className="muted small">Listening</span>
              {listening
                .filter((l) => protocols.includes(protocolOf(l)))
                .map((l) => (
                  <button
                    key={portKey(l.port, l.protocol)}
                    type="button"
                    className="port-suggest"
                    onClick={() => {
                      setPort(String(l.port))
                      setProtocol(protocolOf(l))
                    }}
                  >
                    {portKey(l.port, l.protocol)}
                    {l.process && ` · ${l.process}`}
                  </button>
                ))}
            </div>
          )}
          {(kind === 'machine' || kind === 'den') && bind === ALL_INTERFACES && (
            <p className="small warn-text">{kind === 'machine' ? 'Other devices on your network can connect.' : 'Other devices that reach that den can connect.'}</p>
          )}

          {relayKind && (
            <AccessEditor
              env={env}
              kind={kind}
              value={access}
              onChange={setAccess}
              members={members.data ?? []}
              groups={groups.data ?? []}
            />
          )}
          {kind === 'route' && <RouteOptionsEditor value={route} onChange={setRoute} prefix={prefix} />}
        </>
      )}

      {error !== null && !publicReq && (
        <div className="port-add-error">
          <ErrorNote error={error} />
          {usePort !== null && (
            <button type="button" className="btn small" disabled={busy} onClick={() => {
                setLocal(String(usePort))
                submit(usePort)
              }}>
              Use {usePort}
            </button>
          )}
        </div>
      )}

      <div className="actions end">
        {gate.ok && kind !== 'den' && kind !== 'route' && proto === 'tcp' && relayLink && (
          <KeepPathCheck compact keep={keepPath} onChange={setKeepPath} prefix="/f/<team>/<name>/" />
        )}
        {gate.ok && kind !== 'den' && proto === 'tcp' && (
          <Tip
            text={relayLink ? `Enable the port and make its Relay link. ${RELAY_ROUTE_HINT}` : 'Enable the port on the node with no entrance: proxy URLs (quick links) only'}
            focusable={false}
          >
            <button
              type="button"
              className="btn ghost"
              disabled={busy || remote === null}
              onClick={async () => {
                setBusy(true)
                setError(null)
                try {
                  // The Route tab has Keep the path in its route options.
                  await onProxyOnly(remote!, kind === 'route' ? route.strip_prefix === false : keepPath)
                  onClose()
                } catch (err) {
                  setError(err)
                } finally {
                  setBusy(false)
                }
              }}
            >
              Proxy URL only
            </button>
          </Tip>
        )}
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy || !gate.ok}>
          {busy ? 'Adding…' : 'Add and start'}
        </button>
      </div>

      <ConfirmDialog
        open={publicReq !== null}
        title="Make it public"
        confirmLabel="Make public"
        danger
        typedConfirm={den.name}
        onClose={() => setPublicReq(null)}
        onConfirm={async () => {
          await send({ ...publicReq!, confirm: den.name })
        }}
      >
        <p>
          Anyone on the internet can reach port {publicReq?.remote_port} of <strong>{den.name}</strong>
          {publicReq?.kind === 'relay_port' ? ' through a relay port' : ' through this route'}. No sign-in.
        </p>
      </ConfirmDialog>
    </form>
  )
}

const keyOf = (e: DenEntry) => `${e.node_ref}/${e.den.id}`

/**
 * The other dens that a den entrance can use: on this node, or (local hub) on a node of the
 * same relay profile and team. The node of the other den needs the feature entrances.
 */
function eligibleDens(list: DenEntry[], den: Den, nodeId: string, env: PortsEnv, nodes: NodeSummary[]): DenEntry[] {
  const node = env.node
  return list.filter((e) => {
    if (e.den.id === den.id) return false
    const n = nodes.find((x) => (x.ref || x.id) === e.node_ref || x.id === e.node_id)
    if (!n?.api_features?.includes('entrances')) return false
    if (env.context === 'relay') return true
    if (e.node_ref === nodeId) return true
    return !!node?.profile && e.profile === node.profile && e.team_id === node.team_id
  })
}
