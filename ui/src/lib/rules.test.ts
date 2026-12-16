import { describe, expect, it } from 'vitest'
import { DEN_ACTIONS, NODE_ACTIONS, SECRET_ACTIONS } from '../api/types'
import {
  ACTION_HELP,
  SECRET_ACTION_HELP,
  offeredActions,
  describeRule,
  emptyRuleForm,
  formFromRule,
  parseResource,
  parseSubject,
  resourceString,
  ruleRequest,
  type RuleForm,
} from './rules'

const form = (over: Partial<RuleForm>): RuleForm => ({ ...emptyRuleForm(), ...over })

describe('rule serialization', () => {
  it('writes every subject and resource form of the contract', () => {
    expect(ruleRequest(form({ subjectKind: 'user', subjectId: 'u1', resourceKind: 'node', node: 'n1', actions: ['view'] }))).toEqual({
      subject: 'user:u1',
      resource: 'node:n1',
      actions: ['view'],
      effect: 'allow',
    })
    expect(
      ruleRequest(form({ subjectKind: 'group', subjectId: 'g1', resourceKind: 'den', node: 'n1', den: 'b1', actions: ['use'] })),
    ).toMatchObject({ subject: 'group:g1', resource: 'den:n1/b1' })
    expect(ruleRequest(form({ subjectKind: 'role', subjectId: 'viewer', resourceKind: 'node-tag', tag: 'gpu' }))).toMatchObject({
      subject: 'role:viewer',
      resource: 'node-tag:gpu',
    })
    expect(ruleRequest(form({ subjectKind: 'everyone', subjectId: 'ignored', resourceKind: 'den-tag', tag: 'prod' }))).toMatchObject({
      subject: 'everyone',
      resource: 'den-tag:prod',
    })
    expect(resourceString({ resourceKind: 'nodes', node: '', den: '', tag: '' })).toBe('nodes:*')
    expect(resourceString({ resourceKind: 'dens', node: '', den: '', tag: '' })).toBe('dens:*')
  })

  it('keeps only the actions of the resource kind, in canonical order', () => {
    const r = ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'dens', actions: ['manage', 'create', 'view', 'use'] }))
    expect(r.actions).toEqual(['view', 'use', 'manage'])
    const n = ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'nodes', actions: ['use', 'create', 'view'] }))
    expect(n.actions).toEqual(['view', 'create'])
  })

  it('trims the note and leaves it out when empty', () => {
    expect(ruleRequest(form({ subjectKind: 'everyone', note: '  why  ' })).note).toBe('why')
    expect('note' in ruleRequest(form({ subjectKind: 'everyone', note: '   ' }))).toBe(false)
  })

  it('refuses incomplete or invalid forms with a message', () => {
    expect(() => ruleRequest(form({ subjectKind: 'group', subjectId: '' }))).toThrow(/Select a group/)
    expect(() => ruleRequest(form({ subjectKind: 'role', subjectId: 'manager' }))).toThrow(/only to members and viewers/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'node', node: '' }))).toThrow(/Select a node/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'den', node: 'n1', den: '' }))).toThrow(
      /Select a den/,
    )
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'den-tag', tag: 'Prod!' }))).toThrow(/tag/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'node-tag', tag: 'x'.repeat(33) }))).toThrow(/tag/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'nodes', actions: ['use'] }))).toThrow(/at least one action/)
  })

  it('round-trips a stored rule through the editor form', () => {
    const stored = {
      subject: 'group:g-ops',
      resource: 'den:n-1/abc123',
      actions: ['use', 'delete'],
      effect: 'deny' as const,
      note: 'freeze',
    }
    const f = formFromRule(stored)
    expect(f).toMatchObject({ subjectKind: 'group', subjectId: 'g-ops', resourceKind: 'den', node: 'n-1', den: 'abc123' })
    expect(ruleRequest(f)).toEqual({ ...stored, actions: ['use', 'delete'] })
  })

  it('rejects unknown subject and resource strings', () => {
    expect(() => parseSubject('team:x')).toThrow()
    expect(() => parseSubject('nobody')).toThrow()
    expect(() => parseResource('disk:1')).toThrow()
    expect(() => parseResource('den:no-slash')).toThrow()
  })
})

describe('describeRule', () => {
  it('reads like a sentence with names', () => {
    const names = { groups: { 'g-ops': 'ops' }, users: { u1: 'bob@x.org' }, nodes: { n1: 'gpu-box' } }
    expect(describeRule({ subject: 'group:g-ops', resource: 'den-tag:prod', actions: ['use'], effect: 'deny' }, names)).toBe(
      'group ops: deny use on dens tagged prod',
    )
    expect(describeRule({ subject: 'user:u1', resource: 'node:n1', actions: ['view', 'create'], effect: 'allow' }, names)).toBe(
      'user bob@x.org: allow view, create on node gpu-box',
    )
    expect(describeRule({ subject: 'everyone', resource: 'nodes:*', actions: ['view'], effect: 'allow' })).toBe(
      'everyone: allow view on all nodes',
    )
    expect(describeRule({ subject: 'role:viewer', resource: 'den:n1/b9', actions: ['use'], effect: 'allow' }, names)).toBe(
      'role viewer: allow use on den gpu-box/b9',
    )
    expect(describeRule({ subject: 'everyone', resource: 'dens:*', actions: ['use', 'forward'], effect: 'deny' })).toBe(
      'everyone: deny use, forward ports on all dens',
    )
  })
})

describe('secret rules', () => {
  it('writes and reads the secret resources', () => {
    expect(ruleRequest(form({ subjectKind: 'group', subjectId: 'g1', resourceKind: 'secret', secret: 'db-password', actions: ['use'] }))).toEqual({
      subject: 'group:g1',
      resource: 'secret:db-password',
      actions: ['use'],
      effect: 'allow',
    })
    expect(resourceString({ resourceKind: 'secrets', node: '', den: '', tag: '' })).toBe('secret:*')
    expect(resourceString({ resourceKind: 'secret-tag', node: '', den: '', tag: 'prod' })).toBe('secret-tag:prod')
    expect(parseResource('secret:*')).toMatchObject({ resourceKind: 'secrets' })
    expect(parseResource('secret:db.pw')).toMatchObject({ resourceKind: 'secret', secret: 'db.pw' })
    expect(parseResource('secret-tag:prod')).toMatchObject({ resourceKind: 'secret-tag', tag: 'prod' })
    expect(() => parseResource('secrets:*')).toThrow()
  })

  it('keeps only secret actions, in canonical order', () => {
    const r = ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'secrets', actions: ['manage', 'view', 'read', 'list'] }))
    expect(r.actions).toEqual(['list', 'read', 'manage'])
  })

  it('refuses a bad secret name or tag', () => {
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'secret', secret: '', actions: ['use'] }))).toThrow(/secret name/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'secret', secret: 'a/b', actions: ['use'] }))).toThrow(/secret name/)
    expect(() => ruleRequest(form({ subjectKind: 'everyone', resourceKind: 'secret-tag', tag: 'Prod', actions: ['use'] }))).toThrow(/tag/)
  })

  it('round-trips a stored secret rule through the editor form', () => {
    const stored = { subject: 'user:u1', resource: 'secret:*', actions: ['read'], effect: 'deny' as const, note: '' }
    const f = formFromRule(stored)
    expect(f.resourceKind).toBe('secrets')
    expect(ruleRequest(f)).toEqual({ subject: 'user:u1', resource: 'secret:*', actions: ['read'], effect: 'deny' })
  })

  it('reads secret rules as sentences', () => {
    const names = { groups: { 'g-ops': 'ops' }, users: { u1: 'bob@x.org' } }
    expect(describeRule({ subject: 'group:g-ops', resource: 'secret:db-password', actions: ['use'], effect: 'allow' }, names)).toBe(
      'group ops: allow use on secret db-password',
    )
    expect(describeRule({ subject: 'user:u1', resource: 'secret-tag:prod', actions: ['read', 'write'], effect: 'deny' }, names)).toBe(
      'user bob@x.org: deny read, write on secrets tagged prod',
    )
    expect(describeRule({ subject: 'everyone', resource: 'secret:*', actions: ['list'], effect: 'allow' })).toBe('everyone: allow list on all secrets')
  })
})

describe('action help', () => {
  it('has one sentence for each node, den and secret action', () => {
    for (const a of [...NODE_ACTIONS, ...DEN_ACTIONS]) expect(ACTION_HELP[a], a).toBeTruthy()
    for (const a of SECRET_ACTIONS) expect(SECRET_ACTION_HELP[a], a).toBeTruthy()
    expect(ACTION_HELP['expose.public']).toBe('share a port as a relay route with anyone (needs a rule, or a manager)')
    expect(ACTION_HELP.connect).toBe('open a connect entrance with knoll connect (who may view it has it, unless a rule denies it)')
  })

  it('offers an action of a relay feature only with the feature, or when it is chosen', () => {
    const none = () => false
    expect(offeredActions(DEN_ACTIONS, none)).toEqual(['view', 'use', 'forward', 'delete', 'manage'])
    expect(offeredActions(DEN_ACTIONS, (f) => f === 'routes')).toEqual(['view', 'use', 'forward', 'expose.team', 'expose.link', 'expose.public', 'delete', 'manage'])
    expect(offeredActions(DEN_ACTIONS, (f) => f === 'relay_ports' || f === 'connect')).toEqual(['view', 'use', 'forward', 'expose.port', 'connect', 'delete', 'manage'])
    expect(offeredActions(DEN_ACTIONS, none, ['expose.link'])).toEqual(['view', 'use', 'forward', 'expose.link', 'delete', 'manage'])
    expect(offeredActions(NODE_ACTIONS, none)).toEqual(NODE_ACTIONS)
  })
})
