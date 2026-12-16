import { useId, useMemo, useState, type FormEvent } from 'react'
import type { RelayApi } from '../../api/relay'
import type { Den, Group, Member, NodeSummary, Rule, RuleRequest } from '../../api/types'
import { ErrorNote } from '../../components/ErrorNote'
import { usePoll } from '../../hooks/usePoll'
import { relayHasFeature } from '../../lib/features'
import {
  ACTION_HELP,
  RESOURCE_KINDS,
  RESOURCE_LABELS,
  RULE_ROLES,
  SECRET_ACTION_HELP,
  SECRET_RESOURCE_KINDS,
  SUBJECT_KINDS,
  SUBJECT_LABELS,
  actionsFor,
  describeRule,
  offeredActions,
  emptyRuleForm,
  formFromRule,
  ruleRequest,
  targetOf,
  type ResourceKind,
  type RuleForm,
  type RuleNames,
  type SubjectKind,
} from '../../lib/rules'

const TARGET_PLURAL = { node: 'nodes', den: 'dens', secret: 'secrets' } as const

interface Props {
  relay: RelayApi
  teamId: string
  /** Edit this rule; create a new one without it. */
  rule?: Rule
  members: Member[]
  groups: Group[]
  nodes: NodeSummary[]
  names: RuleNames
  onSaved: () => void
  onCancel: () => void
  /** Offer the secret resource kinds (relays with the secrets feature). */
  secretKinds?: boolean
  /** Secret names for the name field. */
  secretNames?: string[]
  /** Only rules on this one secret: the "What" fields stay hidden. */
  secret?: string
  /** Saves the rule instead of the team rules API (for example the rules API of one secret). */
  save?: (req: RuleRequest) => Promise<void>
}

export function RuleEditor(props: Props) {
  const { relay, teamId, rule, members, groups, nodes, names, onSaved, onCancel, secretKinds, secretNames = [], secret, save } = props
  const id = useId()
  const [form, setForm] = useState<RuleForm>(() =>
    rule ? formFromRule(rule) : secret ? { ...emptyRuleForm(), resourceKind: 'secret', secret, actions: ['use'] } : emptyRuleForm(),
  )
  const kinds = RESOURCE_KINDS.filter((k) => secretKinds || form.resourceKind === k || !SECRET_RESOURCE_KINDS.includes(k))
  const help = targetOf(form.resourceKind) === 'secret' ? SECRET_ACTION_HELP : ACTION_HELP
  // Den actions of relay features show only on relays with the feature. An action of the stored rule stays.
  const info = usePoll(() => relay.info(), 0, `rule-relay-info:${relay.prefix}`)
  const offered = offeredActions(actionsFor(form.resourceKind), (f) => relayHasFeature(info.data, f), rule?.actions)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const set = (patch: Partial<RuleForm>) => setForm((f) => ({ ...f, ...patch }))

  const denNode = form.resourceKind === 'den' ? form.node : ''
  const dens = usePoll<Den[]>(
    (signal) => {
      void signal
      return denNode ? relay.dens(teamId, denNode) : Promise.resolve([])
    },
    0,
    `rule-dens:${relay.prefix}:${teamId}:${denNode}`,
  )

  const tags = useMemo(() => {
    const set = new Set<string>()
    for (const n of nodes) for (const t of n.tags ?? []) set.add(t)
    for (const b of dens.data ?? []) for (const t of b.tags ?? []) set.add(t)
    return [...set].sort()
  }, [nodes, dens.data])

  const preview = useMemo(() => {
    try {
      return { text: describeRule(ruleRequest(form), names), ok: true }
    } catch (err) {
      return { text: err instanceof Error ? err.message : String(err), ok: false }
    }
  }, [form, names])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError(null)
    let req
    try {
      req = ruleRequest(form)
    } catch (err) {
      setError(err)
      return
    }
    setBusy(true)
    try {
      if (save) await save(req)
      else if (rule) await relay.updateRule(teamId, rule.id, req)
      else await relay.createRule(teamId, req)
      onSaved()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  const subjectOptions: { value: string; label: string }[] =
    form.subjectKind === 'user'
      ? members
          .filter((m) => m.role === 'member' || m.role === 'viewer')
          .map((m) => ({ value: m.user.id, label: `${m.user.name || m.user.email} (${m.role})` }))
      : form.subjectKind === 'group'
        ? groups.map((g) => ({ value: g.id, label: g.name }))
        : form.subjectKind === 'role'
          ? RULE_ROLES.map((r) => ({ value: r, label: r }))
          : []

  return (
    <form className="card stack rule-editor" onSubmit={(e) => void submit(e)} aria-label={rule ? 'Edit rule' : 'New rule'}>
      <h3 className="h3">{rule ? 'Edit rule' : 'New rule'}</h3>

      <div className="row">
        <label className="field">
          <span className="label">Who</span>
          <select
            value={form.subjectKind}
            onChange={(e) => set({ subjectKind: e.target.value as SubjectKind, subjectId: '' })}
          >
            {SUBJECT_KINDS.map((k) => (
              <option key={k} value={k}>
                {SUBJECT_LABELS[k]}
              </option>
            ))}
          </select>
        </label>
        {form.subjectKind !== 'everyone' && (
          <label className="field grow">
            <span className="label">{SUBJECT_LABELS[form.subjectKind]}</span>
            <select value={form.subjectId} onChange={(e) => set({ subjectId: e.target.value })} required>
              <option value="">Select…</option>
              {subjectOptions.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>
      {form.subjectKind === 'user' && subjectOptions.length === 0 && (
        <p className="muted small">Rules apply only to members and viewers. This team has none yet.</p>
      )}

      {!secret && <div className="row">
        <label className="field">
          <span className="label">What</span>
          <select
            value={form.resourceKind}
            onChange={(e) => {
              const kind = e.target.value as ResourceKind
              const valid = actionsFor(kind)
              const actions = form.actions.filter((a) => (valid as readonly string[]).includes(a))
              set({ resourceKind: kind, actions: actions.length ? actions : [valid[0]] })
            }}
          >
            {kinds.map((k) => (
              <option key={k} value={k}>
                {RESOURCE_LABELS[k]}
              </option>
            ))}
          </select>
        </label>
        {(form.resourceKind === 'node' || form.resourceKind === 'den') && (
          <label className="field grow">
            <span className="label">Node</span>
            <select value={form.node} onChange={(e) => set({ node: e.target.value, den: '' })} required>
              <option value="">Select…</option>
              {nodes.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.name}
                </option>
              ))}
              {form.node && !nodes.some((n) => n.id === form.node) && <option value={form.node}>{form.node}</option>}
            </select>
          </label>
        )}
        {form.resourceKind === 'den' && (
          <label className="field grow">
            <span className="label">Den</span>
            {dens.error || !form.node ? (
              <input
                className="mono"
                value={form.den}
                onChange={(e) => set({ den: e.target.value.trim() })}
                placeholder="den id"
                disabled={!form.node}
                required
              />
            ) : (
              <select value={form.den} onChange={(e) => set({ den: e.target.value })} required>
                <option value="">{dens.loading ? 'Loading…' : 'Select…'}</option>
                {(dens.data ?? []).map((b) => (
                  <option key={b.id} value={b.id}>
                    {b.name}
                  </option>
                ))}
                {form.den && !(dens.data ?? []).some((b) => b.id === form.den) && (
                  <option value={form.den}>{form.den}</option>
                )}
              </select>
            )}
          </label>
        )}
        {form.resourceKind === 'secret' && (
          <label className="field grow">
            <span className="label">Secret</span>
            <input
              className="mono"
              value={form.secret}
              onChange={(e) => set({ secret: e.target.value.trim() })}
              list={`${id}-secrets`}
              placeholder="db-password"
              maxLength={64}
              required
              spellCheck={false}
            />
            <datalist id={`${id}-secrets`}>
              {secretNames.map((n) => (
                <option key={n} value={n} />
              ))}
            </datalist>
          </label>
        )}
        {(form.resourceKind === 'node-tag' || form.resourceKind === 'den-tag' || form.resourceKind === 'secret-tag') && (
          <label className="field grow">
            <span className="label">Tag</span>
            <input
              value={form.tag}
              onChange={(e) => set({ tag: e.target.value.trim().toLowerCase() })}
              list={`${id}-tags`}
              placeholder="prod"
              maxLength={32}
              required
              spellCheck={false}
            />
            <datalist id={`${id}-tags`}>
              {tags.map((t) => (
                <option key={t} value={t} />
              ))}
            </datalist>
          </label>
        )}
      </div>}

      <fieldset className="field">
        <legend className="label">Actions on {TARGET_PLURAL[targetOf(form.resourceKind)]}</legend>
        <div className="check-row">
          {offered.map((a) => (
            <label key={a} className="inline-field" title={help[a]}>
              <input
                type="checkbox"
                checked={form.actions.includes(a)}
                onChange={(e) => set({ actions: e.target.checked ? [...form.actions, a] : form.actions.filter((x) => x !== a) })}
              />
              <span>
                {a} <span className="muted small">({help[a]})</span>
              </span>
            </label>
          ))}
        </div>
      </fieldset>

      <fieldset className="field">
        <legend className="label">Effect</legend>
        <div className="check-row">
          <label className="inline-field">
            <input type="radio" name={`${id}-effect`} checked={form.effect === 'allow'} onChange={() => set({ effect: 'allow' })} />
            <span>Allow</span>
          </label>
          <label className="inline-field">
            <input type="radio" name={`${id}-effect`} checked={form.effect === 'deny'} onChange={() => set({ effect: 'deny' })} />
            <span>Deny (wins over allow)</span>
          </label>
        </div>
      </fieldset>

      <label className="field">
        <span className="label">Note (optional)</span>
        <input value={form.note} onChange={(e) => set({ note: e.target.value })} maxLength={200} placeholder="Why this rule exists" />
      </label>

      <p className={preview.ok ? 'rule-preview' : 'rule-preview muted'} aria-live="polite">
        {preview.ok ? <strong>{preview.text}</strong> : preview.text}
      </p>
      <ErrorNote error={error} />
      <div className="actions start">
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? 'Saving…' : rule ? 'Save rule' : 'Add rule'}
        </button>
        <button type="button" className="btn" onClick={onCancel} disabled={busy}>
          Cancel
        </button>
      </div>
    </form>
  )
}
