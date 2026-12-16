// Permission rules: the string forms of subjects and resources (see
// internal/model/teams.go), the editor form, and a readable sentence.

import { DEN_ACTIONS, NODE_ACTIONS, SECRET_ACTIONS, type Action, type Effect, type Role, type Rule, type RuleRequest } from '../api/types.ts'

export type SubjectKind = 'user' | 'group' | 'role' | 'everyone'
export type ResourceKind = 'node' | 'den' | 'node-tag' | 'den-tag' | 'nodes' | 'dens' | 'secret' | 'secret-tag' | 'secrets'

export const SUBJECT_KINDS: readonly SubjectKind[] = ['user', 'group', 'role', 'everyone']
export const RESOURCE_KINDS: readonly ResourceKind[] = ['node', 'den', 'node-tag', 'den-tag', 'nodes', 'dens', 'secret', 'secret-tag', 'secrets']
/** The resource kinds of secrets: only on relays with the secrets feature. */
export const SECRET_RESOURCE_KINDS: readonly ResourceKind[] = ['secret', 'secret-tag', 'secrets']

export const RESOURCE_LABELS: Record<ResourceKind, string> = {
  node: 'One node',
  den: 'One den',
  'node-tag': 'Nodes with a tag',
  'den-tag': 'Dens with a tag',
  nodes: 'All nodes',
  dens: 'All dens',
  secret: 'One secret',
  'secret-tag': 'Secrets with a tag',
  secrets: 'All secrets',
}

export const SUBJECT_LABELS: Record<SubjectKind, string> = {
  user: 'A member',
  group: 'A group',
  role: 'A role',
  everyone: 'Everyone',
}

/** Rules apply only to these roles: owners and managers may do everything. */
export const RULE_ROLES: readonly Role[] = ['member', 'viewer']

export const TAG_RE = /^[a-z0-9-]{1,32}$/
/** internal/authz ValidSecretName. */
export const SECRET_NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/

export interface RuleForm {
  subjectKind: SubjectKind
  /** User id, group id or role. Empty for everyone. */
  subjectId: string
  resourceKind: ResourceKind
  node: string
  den: string
  tag: string
  /** Secret name of a "secret" resource. */
  secret: string
  actions: string[]
  effect: Effect
  note: string
}

export function emptyRuleForm(): RuleForm {
  return {
    subjectKind: 'group',
    subjectId: '',
    resourceKind: 'dens',
    node: '',
    den: '',
    tag: '',
    secret: '',
    actions: ['view'],
    effect: 'allow',
    note: '',
  }
}

export type Target = 'node' | 'den' | 'secret'

/** The kind of thing a resource names: node, den or secret actions apply. */
export function targetOf(kind: ResourceKind): Target {
  if (kind === 'node' || kind === 'node-tag' || kind === 'nodes') return 'node'
  if (kind === 'secret' || kind === 'secret-tag' || kind === 'secrets') return 'secret'
  return 'den'
}

export function actionsFor(kind: ResourceKind): readonly Action[] {
  const t = targetOf(kind)
  return t === 'node' ? NODE_ACTIONS : t === 'secret' ? SECRET_ACTIONS : DEN_ACTIONS
}

/** The fields of a resource in the editor form. */
export type ResourceFields = Pick<RuleForm, 'resourceKind' | 'node' | 'den' | 'tag' | 'secret'>

export function subjectString(kind: SubjectKind, id: string): string {
  return kind === 'everyone' ? 'everyone' : `${kind}:${id}`
}

export function parseSubject(s: string): { kind: SubjectKind; id: string } {
  if (s === 'everyone') return { kind: 'everyone', id: '' }
  const i = s.indexOf(':')
  const kind = s.slice(0, i) as SubjectKind
  if (i < 0 || !SUBJECT_KINDS.includes(kind)) throw new Error(`Unknown rule subject "${s}".`)
  return { kind, id: s.slice(i + 1) }
}

export function resourceString(f: Omit<ResourceFields, 'secret'> & { secret?: string }): string {
  switch (f.resourceKind) {
    case 'node':
      return `node:${f.node}`
    case 'den':
      return `den:${f.node}/${f.den}`
    case 'node-tag':
    case 'den-tag':
    case 'secret-tag':
      return `${f.resourceKind}:${f.tag}`
    case 'nodes':
    case 'dens':
      return `${f.resourceKind}:*`
    case 'secret':
      return `secret:${f.secret ?? ''}`
    case 'secrets':
      return 'secret:*'
  }
}

export function parseResource(s: string): ResourceFields {
  const i = s.indexOf(':')
  const kind = s.slice(0, i) as ResourceKind
  const rest = s.slice(i + 1)
  const empty = { node: '', den: '', tag: '', secret: '' }
  // "secret:*" is every secret; "secrets" is not a stored prefix.
  if (kind === 'secret') return rest === '*' ? { ...empty, resourceKind: 'secrets' } : { ...empty, resourceKind: 'secret', secret: rest }
  if (kind === 'secrets') throw new Error(`Unknown rule resource "${s}".`)
  if (i < 0 || !RESOURCE_KINDS.includes(kind)) throw new Error(`Unknown rule resource "${s}".`)
  switch (kind) {
    case 'node':
      return { ...empty, resourceKind: kind, node: rest }
    case 'den': {
      const slash = rest.indexOf('/')
      if (slash < 0) throw new Error(`Unknown rule resource "${s}".`)
      return { ...empty, resourceKind: kind, node: rest.slice(0, slash), den: rest.slice(slash + 1) }
    }
    case 'node-tag':
    case 'den-tag':
    case 'secret-tag':
      return { ...empty, resourceKind: kind, tag: rest }
    default:
      return { ...empty, resourceKind: kind }
  }
}

/** Checks the form and builds the request body. Throws an Error with a message for the user. */
export function ruleRequest(f: RuleForm): RuleRequest {
  if (f.subjectKind !== 'everyone' && !f.subjectId) throw new Error(`Select ${SUBJECT_LABELS[f.subjectKind].toLowerCase()}.`)
  if (f.subjectKind === 'role' && !RULE_ROLES.includes(f.subjectId as Role))
    throw new Error('Rules apply only to members and viewers. Owners and managers may do everything.')
  if ((f.resourceKind === 'node' || f.resourceKind === 'den') && !f.node) throw new Error('Select a node.')
  if (f.resourceKind === 'den' && !f.den) throw new Error('Select a den.')
  if (f.resourceKind === 'secret' && !SECRET_NAME_RE.test(f.secret))
    throw new Error('A secret name has 1 to 64 characters: letters, digits, "_", "." and "-".')
  if ((f.resourceKind === 'node-tag' || f.resourceKind === 'den-tag' || f.resourceKind === 'secret-tag') && !TAG_RE.test(f.tag))
    throw new Error('A tag has 1 to 32 characters: lowercase letters, digits and "-".')
  // Keep the canonical order and drop actions of the other kind.
  const actions = actionsFor(f.resourceKind).filter((a) => f.actions.includes(a))
  if (actions.length === 0) throw new Error('Select at least one action.')
  const req: RuleRequest = {
    subject: subjectString(f.subjectKind, f.subjectId),
    resource: resourceString(f),
    actions,
    effect: f.effect,
  }
  const note = f.note.trim()
  if (note) req.note = note
  return req
}

export function formFromRule(r: Pick<Rule, 'subject' | 'resource' | 'actions' | 'effect' | 'note'>): RuleForm {
  const s = parseSubject(r.subject)
  return {
    subjectKind: s.kind,
    subjectId: s.id,
    ...parseResource(r.resource),
    actions: [...r.actions],
    effect: r.effect,
    note: r.note ?? '',
  }
}

/** Display names for ids in rules. Unknown ids show as they are. */
export interface RuleNames {
  users?: Record<string, string>
  groups?: Record<string, string>
  nodes?: Record<string, string>
  /** Key: "<node id>/<den id>". */
  dens?: Record<string, string>
}

export function describeSubject(subject: string, names: RuleNames = {}): string {
  const s = parseSubject(subject)
  switch (s.kind) {
    case 'everyone':
      return 'everyone'
    case 'user':
      return `user ${names.users?.[s.id] ?? s.id}`
    case 'group':
      return `group ${names.groups?.[s.id] ?? s.id}`
    case 'role':
      return `role ${s.id}`
  }
}

export function describeResource(resource: string, names: RuleNames = {}): string {
  const r = parseResource(resource)
  switch (r.resourceKind) {
    case 'node':
      return `node ${names.nodes?.[r.node] ?? r.node}`
    case 'den':
      return `den ${names.nodes?.[r.node] ?? r.node}/${names.dens?.[`${r.node}/${r.den}`] ?? r.den}`
    case 'node-tag':
      return `nodes tagged ${r.tag}`
    case 'den-tag':
      return `dens tagged ${r.tag}`
    case 'nodes':
      return 'all nodes'
    case 'dens':
      return 'all dens'
    case 'secret':
      return `secret ${r.secret}`
    case 'secret-tag':
      return `secrets tagged ${r.tag}`
    case 'secrets':
      return 'all secrets'
  }
}

/** One line of help for each node and den action: the rule editor and the member defaults show it. */
export const ACTION_HELP: Record<string, string> = {
  view: 'see it, screenshots, logs, view-only display',
  use: 'display control, terminal, files, commands, start, stop',
  forward: 'forward ports (use gives it too, unless a rule denies forward)',
  'expose.team': 'share a port as a relay route with team members (the creator has it)',
  'expose.link': 'share a port as a relay route with a secret link (the creator has it)',
  'expose.public': 'share a port as a relay route with anyone (needs a rule, or a manager)',
  'expose.port': 'share a port as a public TCP or UDP port of the relay (needs a rule, or a manager)',
  connect: 'open a connect entrance with knoll connect (who may view it has it, unless a rule denies it)',
  create: 'create dens on the node',
  delete: 'delete the den',
  manage: 'tags, runtimes, rename, remove',
  upgrade: 'update the Knoll of the node',
}

/** One line of help for each secret action. */
export const SECRET_ACTION_HELP: Record<string, string> = {
  list: 'see the name and the details',
  use: 'attach it to dens',
  read: 'reveal the value',
  write: 'change the value and the details',
  delete: 'delete the secret',
  manage: 'rules and audit of the secret',
}

/** The relay feature that an action needs. Actions not in the list need none. */
export const ACTION_FEATURE: Partial<Record<Action, string>> = {
  'expose.team': 'routes',
  'expose.link': 'routes',
  'expose.public': 'routes',
  'expose.port': 'relay_ports',
  connect: 'connect',
}

/** The actions of the list that the relay knows. A chosen action stays, so that a stored value stays visible. */
export function offeredActions(all: readonly Action[], has: (feature: string) => boolean, chosen: readonly string[] = []): Action[] {
  return all.filter((a) => {
    const f = ACTION_FEATURE[a]
    return !f || has(f) || chosen.includes(a)
  })
}

/** The sentence words of an action, where the name alone does not read well. */
const ACTION_WORDS: Record<string, string> = {
  forward: 'forward ports',
  'expose.team': 'share ports with the team',
  'expose.link': 'share ports with a secret link',
  'expose.public': 'share ports with anyone',
  'expose.port': 'share ports as relay ports',
  connect: 'connect to ports',
}

/** For example "group ops: deny use on dens tagged prod" or "group ops: allow use on secret db-password". */
export function describeRule(r: Pick<Rule, 'subject' | 'resource' | 'actions' | 'effect'>, names: RuleNames = {}): string {
  const actions = r.actions.map((a) => ACTION_WORDS[a] ?? a).join(', ')
  return `${describeSubject(r.subject, names)}: ${r.effect} ${actions} on ${describeResource(r.resource, names)}`
}
