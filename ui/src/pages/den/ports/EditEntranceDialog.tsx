import { useState, type FormEvent } from 'react'
import { suggestedPort } from '../../../api/client'
import { updateEntrance, type Entrance, type EntranceAccess, type EntrancePatch, type RouteOptions } from '../../../api/entrances'
import { ALL_INTERFACES, DEFAULT_BIND, type ForwardMode } from '../../../api/forwards'
import type { Den, Group, Member } from '../../../api/types'
import { useApp } from '../../../app-context'
import { ConfirmDialog } from '../../../components/ConfirmDialog'
import { Dialog } from '../../../components/Dialog'
import { ErrorNote } from '../../../components/ErrorNote'
import { AccessEditor } from './AccessEditor'
import { RouteOptionsEditor } from './RouteOptionsEditor'
import { KIND_LABEL, addressOf, routeDiff, started, type PortsEnv } from './model'

interface Props {
  entrance: Entrance | null
  den: Den
  env: PortsEnv
  members: Member[]
  groups: Group[]
  onClose: () => void
  onSaved: (e: Entrance) => void
}

/** Edits one entrance: port, bind and mode of a stopped machine or den entrance; access and route options of a relay entrance. */
export function EditEntranceDialog(props: Props) {
  const e = props.entrance
  return (
    <Dialog open={e !== null} title={e ? `Edit ${KIND_LABEL[e.kind].toLowerCase()} ${e.name || addressOf(e)}` : ''} onClose={props.onClose} wide>
      {e && <EditForm {...props} entrance={e} />}
    </Dialog>
  )
}

function EditForm({ entrance: e, den, env, members, groups, onClose, onSaved }: Props & { entrance: Entrance }) {
  const { client } = useApp()
  const relayKind = e.kind === 'route' || e.kind === 'relay_port' || e.kind === 'connect'
  const [port, setPort] = useState(String(e.port ?? ''))
  const [bind, setBind] = useState(e.bind ?? DEFAULT_BIND)
  const [mode, setMode] = useState<ForwardMode>(e.mode)
  const [idle, setIdle] = useState(String(e.idle_timeout_sec || ''))
  const [access, setAccess] = useState<EntranceAccess>(() => ({ ...(e.access ?? { who: 'team' }), link: undefined }))
  const [route, setRoute] = useState<RouteOptions>(e.route ?? {})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [pending, setPending] = useState<EntrancePatch | null>(null)
  const running = started(e)

  const build = (): EntrancePatch | string => {
    const p: EntrancePatch = {}
    if (e.kind === 'machine' || e.kind === 'den') {
      if (!running) {
        const n = Number(port)
        if (!Number.isInteger(n) || n < 1 || n > 65535) return 'The port must be a number from 1 to 65535.'
        if (n !== e.port) p.port = n
        if (bind !== e.bind) p.bind = bind
      }
      if (mode !== e.mode) p.mode = mode
      if (e.protocol === 'udp') {
        const s = idle.trim() === '' ? 0 : Number(idle)
        if (!Number.isInteger(s) || s < 0) return 'The idle timeout must be a whole number of seconds.'
        if (s !== e.idle_timeout_sec) p.idle_timeout_sec = s
      }
    }
    if (relayKind) {
      const before = JSON.stringify({ ...e.access, link: undefined })
      if (JSON.stringify(access) !== before) p.access = access
      if (e.kind === 'route') {
        const next = routeDiff(route) ?? {}
        if (JSON.stringify(next) !== JSON.stringify(routeDiff(e.route ?? {}) ?? {})) p.route = { ...route }
      }
    }
    return p
  }

  const send = async (p: EntrancePatch) => {
    setBusy(true)
    setError(null)
    try {
      onSaved(await updateEntrance(client, e.ref, p))
      onClose()
    } catch (err) {
      setError(err)
      throw err
    } finally {
      setBusy(false)
    }
  }

  const onSubmit = (ev: FormEvent) => {
    ev.preventDefault()
    const p = build()
    if (typeof p === 'string') {
      setError(new Error(p))
      return
    }
    if (Object.keys(p).length === 0) {
      onClose()
      return
    }
    if (p.access?.who === 'public' && e.access?.who !== 'public') {
      setPending(p)
      return
    }
    void send(p).catch(() => {})
  }

  const usePort = suggestedPort(error)

  return (
    <form className="stack" onSubmit={onSubmit} aria-label="Edit the entrance">
      {(e.kind === 'machine' || e.kind === 'den') && (
        <div className="add-row">
          <label className="field">
            <span className="label">Port</span>
            <input type="number" min={1} max={65535} value={port} disabled={running} onChange={(ev) => setPort(ev.target.value)} />
          </label>
          <label className="field">
            <span className="label">Bind</span>
            <select value={bind} disabled={running} onChange={(ev) => setBind(ev.target.value)}>
              <option value={DEFAULT_BIND}>Local only</option>
              <option value={ALL_INTERFACES}>All interfaces</option>
              {bind !== DEFAULT_BIND && bind !== ALL_INTERFACES && <option value={bind}>{bind}</option>}
            </select>
          </label>
          {e.kind === 'machine' && (
            <label className="field">
              <span className="label">Mode</span>
              <select value={mode} onChange={(ev) => setMode(ev.target.value as ForwardMode)}>
                <option value="persistent">Persistent</option>
                <option value="ephemeral">Ephemeral</option>
              </select>
            </label>
          )}
          {e.protocol === 'udp' && (
            <label className="field">
              <span className="label">Flow idle timeout (s)</span>
              <input type="number" min={0} placeholder="60" value={idle} onChange={(ev) => setIdle(ev.target.value)} />
            </label>
          )}
        </div>
      )}
      {(e.kind === 'machine' || e.kind === 'den') && running && <p className="muted small">Stop the entrance to change its port or bind.</p>}

      {relayKind && (
        <AccessEditor env={env} kind={e.kind} value={access} onChange={setAccess} members={members} groups={groups} hasLink={e.access?.who === 'link'} />
      )}
      {e.kind === 'route' && <RouteOptionsEditor value={route} onChange={setRoute} prefix={routePrefix(e.url)} />}

      {error !== null && (
        <div className="port-add-error">
          <ErrorNote error={error} />
          {usePort !== null && (
            <button type="button" className="btn small" onClick={() => setPort(String(usePort))}>
              Use {usePort}
            </button>
          )}
        </div>
      )}
      <div className="actions end">
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>

      <ConfirmDialog
        open={pending !== null}
        title="Make it public"
        confirmLabel="Make public"
        danger
        typedConfirm={den.name}
        onClose={() => setPending(null)}
        onConfirm={async () => {
          await send({ ...pending!, confirm: den.name })
        }}
      >
        <p>
          Anyone on the internet can reach port {e.remote_port} of <strong>{den.name}</strong> through {e.name}. No sign-in.
        </p>
      </ConfirmDialog>
    </form>
  )
}

/** "/f/acme/app/" from a route URL. */
function routePrefix(url: string | undefined): string {
  try {
    return new URL(url ?? '').pathname || '/'
  } catch {
    return '/'
  }
}
