import type { Entrance } from '../../../api/entrances'
import { CopyButton } from '../../../components/CopyButton'
import { Tip } from '../../../components/Tip'
import { bytes, count, dateTime } from '../../../lib/format'
import { ClockIcon, CopyIcon, EditIcon, KindIcon, PinIcon, ShieldIcon, WhoIcon } from './icons'
import { BY_LABEL, KIND_LABEL, WHO_LABEL, activeLimit, addressOf, isPublic, liveOf, started } from './model'
import { DEFAULT_BIND } from '../../../api/forwards'

const STATE_LABEL: Record<Entrance['state'], string> = {
  listening: 'Listening',
  waiting: 'Waiting',
  stopped: 'Stopped',
  disabled: 'Disabled on the node',
  error: 'Error',
}
const STATE_CLASS: Record<Entrance['state'], string> = {
  listening: 'badge state-running',
  waiting: 'badge state-creating',
  stopped: 'badge',
  disabled: 'badge',
  error: 'badge state-error',
}
const LIMIT_LABEL = { bandwidth: 'bandwidth', connections: 'connections', requests: 'requests' } as const

interface Props {
  e: Entrance
  /** The row is in "Ports into other dens": show the target, not this den's port. */
  into?: boolean
  controls: boolean
  busy: boolean
  now: number
  onStart: () => void
  onStop: () => void
  onEdit: () => void
  onRemove: () => void
  onOpen: (url: string) => void
}

/** One entrance on one line: kind, address, access, state, traffic, by, actions. */
export function EntranceRow({ e, into, controls, busy, now, onStart, onStop, onEdit, onRemove, onOpen }: Props) {
  const address = addressOf(e, into)
  const label = `${KIND_LABEL[e.kind].toLowerCase()} ${e.name || address}`
  const live = liveOf(e)
  const limit = activeLimit(e, now)
  const pub = isPublic(e)
  const lan = (e.kind === 'machine' || e.kind === 'den') && (e.bind ?? DEFAULT_BIND) !== DEFAULT_BIND
  const copyable = e.kind === 'route' || e.kind === 'relay_port' || e.kind === 'connect'
  const target = `${e.den_name || e.den}:${e.remote_port}${e.protocol === 'udp' ? '/udp' : ''}`

  return (
    <tr className={['item port-row', started(e) ? '' : 'off', e.kind === 'relay_port' ? 'relay-port' : ''].filter(Boolean).join(' ')}>
      <td className="c-kind">
        <Tip text={`${KIND_LABEL[e.kind]}${e.mode === 'persistent' ? ' · persistent' : ' · ephemeral'}`} className="kind-icon">
          <KindIcon kind={e.kind} />
          {e.mode === 'persistent' && <PinIcon size={10} />}
        </Tip>
      </td>
      <td className="c-name">
        <span className="name-line">
          <Tip text={into ? `Port ${address} in this den goes to ${target}` : addressTip(e)} className="row-name" focusable={false}>
            <code className={lan ? 'port-addr lan' : 'port-addr'}>{address}</code>
          </Tip>
          {into && <span className="muted small port-target">→ {target}</span>}
          {copyable && e.url && <CopyButton text={e.url} label={`Copy ${label}`} className="btn icon small ghost copy-on-hover" icon={<CopyIcon size={12} />} />}
          {e.kind === 'route' && e.url && started(e) && (
            <button type="button" className="btn small ghost" aria-label={`Open ${label}`} onClick={() => onOpen(e.url!)}>
              ↗
            </button>
          )}
        </span>
      </td>
      <td className="c-access">
        <span className="chips nowrap">
          {pub ? (
            <Tip text="Anyone on the internet can reach it" className="badge state-error public-badge">
              <WhoIcon who="public" size={12} /> Public
            </Tip>
          ) : e.access ? (
            <Tip text={whoTip(e)} className="chip">
              <WhoIcon who={e.access.who} size={12} /> {WHO_LABEL[e.access.who]}
            </Tip>
          ) : lan ? (
            <Tip text="Other devices on the network can connect" className="chip warn">
              All interfaces
            </Tip>
          ) : (
            <span className="muted small">Local only</span>
          )}
          {!!e.access?.allow_ips?.length && (
            <Tip text={`Only from ${e.access.allow_ips.join(', ')}`} className="kind-icon">
              <ShieldIcon size={13} />
            </Tip>
          )}
          {e.access?.expires_at && (
            <Tip text={`Stops at ${dateTime(e.access.expires_at)}`} className="kind-icon">
              <ClockIcon size={13} />
            </Tip>
          )}
        </span>
      </td>
      <td className="c-state">
        <span className="chips nowrap">
          <Tip text={e.message ?? ''} focusable={!!e.message}>
            <span className={STATE_CLASS[e.state]}>
              <span className="badge-dot" aria-hidden="true" />
              {STATE_LABEL[e.state]}
            </span>
          </Tip>
          {limit && (
            <Tip text={`A team limit stopped traffic ${count(limit.count, 'time')} in the last minute`} className="badge state-creating limit-badge">
              Limited: {LIMIT_LABEL[limit.kind]}
            </Tip>
          )}
        </span>
      </td>
      <td className="c-traffic">
        <Tip text={`${bytes(e.bytes_in)} in, ${bytes(e.bytes_out)} out`}>
          <span className={live > 0 ? 'port-conns live' : 'port-conns'}>
            <span className="badge-dot" aria-hidden="true" />
            {live}
            <span className="sr-only"> {e.protocol === 'udp' ? 'UDP flows' : 'open connections'}</span>
          </span>
          <span className="muted small"> {bytes(e.bytes_in + e.bytes_out)}</span>
        </Tip>
      </td>
      <td className="c-by">
        <Tip text={byTip(e)} className="chip">
          {BY_LABEL[e.created_by] ?? e.created_by}
        </Tip>
      </td>
      <td className="c-act">
        {controls && (
          <span className="actions nowrap">
            {e.state === 'error' ? (
              <button type="button" className="btn small" aria-label={`Retry ${label}`} disabled={busy} onClick={onStart}>
                Retry
              </button>
            ) : started(e) ? (
              <button type="button" className="btn small" aria-label={`Stop ${label}`} disabled={busy} onClick={onStop}>
                Stop
              </button>
            ) : (
              <button type="button" className="btn small primary" aria-label={`Start ${label}`} disabled={busy} onClick={onStart}>
                Start
              </button>
            )}
            <Tip text="Edit" focusable={false}>
              <button type="button" className="btn icon small ghost" aria-label={`Edit ${label}`} disabled={busy} onClick={onEdit}>
                <EditIcon size={13} />
              </button>
            </Tip>
            <Tip text="Remove" focusable={false}>
              <button type="button" className="btn icon small ghost" aria-label={`Remove ${label}`} disabled={busy} onClick={onRemove}>
                <span aria-hidden="true">×</span>
              </button>
            </Tip>
          </span>
        )}
      </td>
    </tr>
  )
}

function addressTip(e: Entrance): string {
  switch (e.kind) {
    case 'machine':
      return `Port ${e.port} of this machine`
    case 'den':
      return `Port ${e.port} inside ${e.listen_den_name || e.listen_den}, bind ${e.bind ?? DEFAULT_BIND}`
    case 'route':
      return `Route ${e.name}: HTTP and WebSocket`
    case 'relay_port':
      return `Relay port ${e.port}${e.name ? ` (${e.name})` : ''}`
    case 'connect':
      return `Run this command on any machine of a team member`
  }
}

function whoTip(e: Entrance): string {
  const a = e.access!
  if (a.who === 'users') return `Members: ${a.users?.length ?? 0}, groups: ${a.groups?.length ?? 0}`
  if (a.who === 'link') return 'Anyone with the secret link'
  return 'Team members after sign-in'
}

function byTip(e: Entrance): string {
  const who = e.owner ? ` by ${e.owner.name || e.owner.email}` : ''
  const pid = e.owner_pid ? `, process ${e.owner_pid}` : ''
  return `Created${who} with the ${BY_LABEL[e.created_by] ?? e.created_by}${pid}`
}
