import { useMemo, useState } from 'react'
import type { Rule } from '../../api/types'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { isManager } from '../../lib/allowed'
import { describeRule, type RuleNames } from '../../lib/rules'
import { RuleEditor } from './RuleEditor'
import type { PanelProps } from './TeamPage'

/**
 * `only` keeps some rules, for example those of one node; the help text then stays out.
 * `secrets`: the relay has team secrets, so rules on secrets are possible.
 */
export function RulesPanel({ relay, team, only, secrets }: Pick<PanelProps, 'relay' | 'team'> & { only?: (r: Rule) => boolean; secrets?: boolean }) {
  const manager = isManager(team.role)
  const key = `${relay.prefix}:${team.id}`
  const rules = usePoll(() => relay.rules(team.id), 0, `rules:${key}`)
  const members = usePoll(() => relay.members(team.id), 0, `members:${key}`)
  const groups = usePoll(() => (manager ? relay.groups(team.id) : Promise.resolve([])), 0, `groups:${key}:${manager}`)
  const nodes = usePoll(() => relay.nodes(team.id), 0, `team-nodes:${key}`)
  const secretList = usePoll(
    () => (secrets && manager ? relay.secrets(team.id).catch(() => []) : Promise.resolve([])),
    0,
    `rule-secrets:${key}:${!!secrets && manager}`,
  )
  const [editing, setEditing] = useState<Rule | 'new' | null>(null)
  const [deleting, setDeleting] = useState<Rule | null>(null)

  const names: RuleNames = useMemo(
    () => ({
      users: Object.fromEntries((members.data ?? []).map((m) => [m.user.id, m.user.name || m.user.email])),
      groups: Object.fromEntries((groups.data ?? []).map((g) => [g.id, g.name])),
      nodes: Object.fromEntries((nodes.data ?? []).map((n) => [n.id, n.name])),
    }),
    [members.data, groups.data, nodes.data],
  )

  const s = team.settings
  const list = [...(rules.data ?? [])].filter((r) => !only || only(r)).sort((a, b) => (a.effect === b.effect ? 0 : a.effect === 'deny' ? -1 : 1))

  return (
    <div className="stack">
      {!only && <section className="callout" aria-label="How rules work">
        <div>
          <strong>How access works.</strong> Owners and managers may do everything. A matching <em>deny</em> rule wins over
          an <em>allow</em> rule. Without a matching rule: members get{' '}
          <strong>{s.member_node_actions.join(', ') || 'nothing'}</strong> on nodes,{' '}
          <strong>{s.member_den_actions.join(', ') || 'nothing'}</strong> on the dens of others, and full control of
          the dens they create. Viewers get <strong>view</strong>. A den action also needs view on its node.
          {secrets && (
            <>
              {' '}
              On secrets, members get <strong>{(s.member_secret_actions ?? ['list', 'use']).join(', ') || 'nothing'}</strong> and
              viewers get nothing.
            </>
          )}
        </div>
      </section>}

      <ErrorNote error={rules.error ?? members.error ?? nodes.error} onRetry={rules.reload} />
      {rules.loading && <p className="muted">Loading rules…</p>}
      {rules.data && list.length === 0 && <p className="muted">No rules. The team defaults apply.</p>}
      {list.length > 0 && (
        <ul className="rule-list card flush" aria-label="Rules">
          {list.map((r) => (
            <li key={r.id} className="rule-row">
              <span className={`badge effect-${r.effect}`}>{r.effect}</span>
              <div className="grow">
                <div className="rule-text">{readable(r, names)}</div>
                {r.note && <div className="muted small">{r.note}</div>}
              </div>
              {manager && (
                <div className="actions end nowrap">
                  <button type="button" className="btn small" onClick={() => setEditing(r)} aria-label={`Edit rule: ${readable(r, names)}`}>
                    Edit
                  </button>
                  <button
                    type="button"
                    className="btn small ghost danger-text"
                    aria-label={`Delete rule: ${readable(r, names)}`}
                    onClick={() => setDeleting(r)}
                  >
                    Delete
                  </button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}

      {manager && editing === null && (
        <div className="actions start">
          <button type="button" className="btn primary" onClick={() => setEditing('new')}>
            Add a rule
          </button>
        </div>
      )}
      {!manager && <p className="muted small">Only owners and managers change rules.</p>}

      {manager && editing !== null && (
        <RuleEditor
          key={editing === 'new' ? 'new' : editing.id}
          relay={relay}
          teamId={team.id}
          rule={editing === 'new' ? undefined : editing}
          members={members.data ?? []}
          groups={groups.data ?? []}
          nodes={nodes.data ?? []}
          names={names}
          secretKinds={secrets}
          secretNames={(secretList.data ?? []).map((x) => x.name)}
          onCancel={() => setEditing(null)}
          onSaved={() => {
            setEditing(null)
            rules.reload()
          }}
        />
      )}

      <ConfirmDialog
        open={deleting !== null}
        title="Delete rule"
        confirmLabel="Delete rule"
        danger
        onClose={() => setDeleting(null)}
        onConfirm={async () => {
          await relay.deleteRule(team.id, deleting!.id)
          rules.reload()
        }}
      >
        <p>Delete the rule "{deleting ? readable(deleting, names) : ''}"? It stops to apply at once.</p>
      </ConfirmDialog>
    </div>
  )
}

function readable(r: Rule, names: RuleNames): string {
  try {
    return describeRule(r, names)
  } catch {
    return `${r.subject}: ${r.effect} ${r.actions.join(', ')} on ${r.resource}`
  }
}
