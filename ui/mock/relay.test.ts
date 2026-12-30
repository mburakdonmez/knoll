import { describe, expect, it } from 'vitest'
import type { MetricsCurrent } from '../src/api/types.ts'
import { metricsRoute } from './metrics.ts'
import { addDen, makeNode, type MockNode } from './nodes.ts'
import { MockRelay } from './relay.ts'

function setup() {
  const node = makeNode({ id: 'n1', name: 'linux-box', os: 'linux', arch: 'amd64', engine: 'Docker Engine 28.4', version: '0.3.3', backend: 'docker' }, true, false, ['runc'])
  const relay = new MockRelay(
    { name: 'relay.example.com', url: '', plans: false, billing: false, emailLogin: false, signup: 'open', ownerEmail: 'owner@example.com' },
    new Map<string, MockNode>([['n1', node]]),
  )
  const user = (name: string) => relay.addUser(`${name}@example.com`, 'mock-password', name, `u-${name}`)
  const owner = user('owner')
  const team = relay.addTeam('Team', owner, 't1')
  const member = user('member')
  relay.addMember(team, member, 'member')
  relay.addMember(team, user('viewer'), 'viewer')
  relay.linkNode(team, 'n1')
  relay.claim(addDen(node, { kind: 'shell', name: 'dev' }, 'running', 0, undefined, 'dev'), 't1', member.id)
  relay.claim(addDen(node, { kind: 'shell', name: 'hidden' }, 'running', 0, undefined, 'hidden'), 't1', owner.id, ['hidden'])
  team.rules.push({ id: 'r1', subject: 'everyone', resource: 'den-tag:hidden', actions: ['view'], effect: 'deny', created_by: owner.id, created_at: '2026-01-01T00:00:00Z' })
  /** The status of a call by a user. */
  const call = (name: string, path: string, method = 'GET') => {
    try {
      relay.checkNodeCall(team, `u-${name}`, node, method, path)
      return 200
    } catch (e) {
      return (e as { status: number }).status
    }
  }
  return { node, relay, team, call }
}

// The same actions as RouteFor in internal/authz/route.go.
describe('mock relay: the metrics of a node', () => {
  it('needs view, and use for the processes of a den', () => {
    const { call } = setup()
    for (const path of ['/metrics/current', '/metrics/node', '/metrics/dens/dev']) {
      expect([path, call('member', path), call('viewer', path)]).toEqual([path, 200, 200])
    }
    expect(call('member', '/metrics/dens/dev/processes')).toBe(200)
    expect(call('viewer', '/metrics/dens/dev/processes')).toBe(403)
    expect(call('viewer', '/metrics/dens/hidden')).toBe(404)
  })

  it('needs manage for each other call', () => {
    const { call } = setup()
    for (const [path, method] of [['/metrics/current', 'POST'], ['/metrics/other', 'GET'], ['/metrics/dens', 'GET'], ['/metrics/dens/dev/other', 'GET']]) {
      expect([path, call('member', path, method), call('owner', path, method)]).toEqual([path, 403, 200])
    }
  })

  it('gives only the dens that the caller can view', () => {
    const { node, relay, team } = setup()
    const dens = [...node.dens.values()].filter(relay.scope(team, 'u-viewer').visible)
    const current = metricsRoute(node, dens, 'GET', '/metrics/current', new URL('http://mock.test/')) as MetricsCurrent
    expect(current.dens?.map((d) => d.den_id)).toEqual(['dev'])
  })
})
