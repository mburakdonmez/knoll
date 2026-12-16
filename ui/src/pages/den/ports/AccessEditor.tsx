import { useId, useState } from 'react'
import type { EntranceAccess, EntranceKind } from '../../../api/entrances'
import type { Group, Member } from '../../../api/types'
import { Tip } from '../../../components/Tip'
import { WhoIcon } from './icons'
import { WHO_HELP, WHO_LABEL, fromLocalInput, parseIPs, toLocalInput, whoChoices, whoGate, type PortsEnv } from './model'

interface Props {
  env: PortsEnv
  kind: EntranceKind
  value: EntranceAccess
  onChange: (next: EntranceAccess) => void
  members: Member[]
  groups: Group[]
  /** Edit of an entrance that has a secret link now: offer a new one. */
  hasLink?: boolean
}

/** Who may use a relay entrance, the IP allow list and the expiry. */
export function AccessEditor({ env, kind, value, onChange, members, groups, hasLink }: Props) {
  const id = useId()
  const [ips, setIPs] = useState(() => (value.allow_ips ?? []).join('\n'))
  const choices = whoChoices(kind)
  const set = (patch: Partial<EntranceAccess>) => onChange({ ...value, ...patch })
  const toggle = (list: string[] | undefined, item: string) => {
    const cur = list ?? []
    return cur.includes(item) ? cur.filter((x) => x !== item) : [...cur, item]
  }

  return (
    <fieldset className="stack access-editor">
      <legend className="label">Who can use it</legend>
      {choices.length > 1 && (
        <div className="segmented compact" role="radiogroup" aria-label="Who can use it">
          {choices.map((w) => {
            const g = whoGate(env, kind, w)
            const button = (
              <button
                key={w}
                type="button"
                role="radio"
                aria-checked={value.who === w}
                aria-disabled={!g.ok || undefined}
                className={value.who === w ? 'active' : undefined}
                onClick={() => g.ok && set({ who: w, users: w === 'users' ? value.users : undefined, groups: w === 'users' ? value.groups : undefined })}
              >
                <WhoIcon who={w} size={13} /> {WHO_LABEL[w]}
              </button>
            )
            return g.ok ? button : (
              <Tip key={w} text={g.reason ?? ''} focusable={false}>
                {button}
              </Tip>
            )
          })}
        </div>
      )}
      <p className={value.who === 'public' ? 'small warn-text' : 'muted small'}>{WHO_HELP[value.who]}</p>

      {value.who === 'users' && (
        <div className="access-pickers">
          <div role="group" aria-label="Members">
            <span className="label small">Members</span>
            {members.length === 0 && <p className="muted small">No members to pick.</p>}
            {members.map((m) => (
              <label key={m.user.id} className="check">
                <input
                  type="checkbox"
                  checked={value.users?.includes(m.user.id) ?? false}
                  onChange={() => set({ users: toggle(value.users, m.user.id) })}
                />
                {m.user.name || m.user.email}
                {m.user.name && <span className="muted small"> {m.user.email}</span>}
              </label>
            ))}
          </div>
          <div role="group" aria-label="Groups">
            <span className="label small">Groups</span>
            {groups.length === 0 && <p className="muted small">The team has no groups.</p>}
            {groups.map((g) => (
              <label key={g.id} className="check">
                <input type="checkbox" checked={value.groups?.includes(g.id) ?? false} onChange={() => set({ groups: toggle(value.groups, g.id) })} />
                {g.name} <span className="muted small">({g.members.length})</span>
              </label>
            ))}
          </div>
        </div>
      )}

      {hasLink && value.who === 'link' && (
        <label className="check">
          <input type="checkbox" checked={!!value.new_link} onChange={(e) => set({ new_link: e.target.checked || undefined })} />
          New link: the old link stops working
        </label>
      )}

      {kind !== 'connect' && (
        <label className="field">
          <span className="label">IP allow list</span>
          <textarea
            rows={2}
            aria-describedby={`${id}-ips`}
            placeholder="203.0.113.0/24"
            value={ips}
            onChange={(e) => {
              setIPs(e.target.value)
              const list = parseIPs(e.target.value)
              set({ allow_ips: list.length ? list : undefined })
            }}
          />
          <span id={`${id}-ips`} className="muted small">
            One address or CIDR for each line. Empty: every address.
          </span>
        </label>
      )}

      <label className="field">
        <span className="label">Expires</span>
        <input
          type="datetime-local"
          aria-describedby={`${id}-exp`}
          value={toLocalInput(value.expires_at)}
          onChange={(e) => set({ expires_at: fromLocalInput(e.target.value) })}
        />
        <span id={`${id}-exp`} className="muted small">
          Empty: no expiry. At this time the entrance stops.
        </span>
      </label>
    </fieldset>
  )
}

