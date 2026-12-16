import { describe, expect, it } from 'vitest'
import type { Entrance } from '../../../api/entrances'
import type { NodeSummary, RelayInfo } from '../../../api/types'
import { activeLimit, addressOf, defaultWho, isPublic, kindGate, routeDiff, suggestName, whoGate, type PortsEnv } from './model'

const info = (over: Partial<RelayInfo> = {}) =>
  ({
    api_features: ['routes', 'relay_ports', 'connect', 'entrance_dial'],
    entrances: { modes: ['team', 'link', 'public', 'port', 'connect'], routes: true, relay_ports: '27000-27009' },
    ...over,
  }) as RelayInfo

const env = (over: Partial<PortsEnv> = {}): PortsEnv => ({
  context: 'local',
  hubForwards: true,
  hubEntrances: true,
  hubUDP: true,
  node: { id: 'n1', name: 'wsl', api_features: ['ports', 'udp', 'entrances'] } as NodeSummary,
  relay: true,
  relayInfo: info(),
  ...over,
})

describe('kindGate', () => {
  it('opens every kind on a new hub, node and relay', () => {
    for (const k of ['machine', 'den', 'route', 'relay_port', 'connect'] as const) expect(kindGate(env(), k)).toEqual({ ok: true })
  })

  it('names the missing piece', () => {
    expect(kindGate(env({ context: 'relay' }), 'machine').reason).toBe('Needs the Knoll app or knoll serve on this machine')
    expect(kindGate(env({ hubEntrances: false }), 'route').reason).toBe('Needs Knoll v0.2.21 on this machine')
    expect(kindGate(env({ relay: false }), 'connect').reason).toBe('Needs a node of a relay team')
    expect(kindGate(env({ relayInfo: info({ api_features: [] }) }), 'route').reason).toBe('Needs Knoll v0.2.21 on the relay')
    expect(kindGate(env({ relayInfo: info({ entrances: { modes: ['team'], routes: false } }) }), 'route').reason).toBe(
      'The relay has no routes host: ask the operator to set one',
    )
    expect(kindGate(env({ relayInfo: info({ entrances: { modes: ['team'], routes: true } }) }), 'relay_port').reason).toBe(
      'The relay has no relay port range: ask the operator to set one',
    )
    expect(kindGate(env({ allowed: ['view', 'use', 'forward', 'expose.team'] }), 'relay_port').reason).toBe('You need the permission expose.port')
    expect(kindGate(env({ allowed: ['view'] }), 'den').reason).toBe('You need the permission forward')
  })

  it('opens a route when one Who works', () => {
    const e = env({ allowed: ['forward', 'expose.link'] })
    expect(kindGate(e, 'route').ok).toBe(true)
    expect(defaultWho(e, 'route')).toBe('link')
    expect(whoGate(e, 'route', 'public').reason).toBe('You need the permission expose.public')
  })
})

describe('helpers', () => {
  const e = (over: Partial<Entrance>) => ({ kind: 'machine', bind: '127.0.0.1', port: 80, ...over }) as Entrance

  it('addressOf fits the kind and the section', () => {
    expect(addressOf(e({}))).toBe('127.0.0.1:80')
    expect(addressOf(e({ kind: 'den', listen_den_name: 'app', port: 9 }))).toBe('app:9')
    expect(addressOf(e({ kind: 'den', listen_den_name: 'app', port: 9 }), true)).toBe('127.0.0.1:9')
    expect(addressOf(e({ kind: 'connect', url: 'knoll connect t/x' }))).toBe('knoll connect t/x')
  })

  it('isPublic: a public Who or any relay port', () => {
    expect(isPublic(e({ kind: 'relay_port' }))).toBe(true)
    expect(isPublic(e({ kind: 'route', access: { who: 'public' } }))).toBe(true)
    expect(isPublic(e({ kind: 'route', access: { who: 'link' } }))).toBe(false)
  })

  it('activeLimit shows for 60 s', () => {
    const at = '2026-11-17T10:00:00Z'
    const limit = { kind: 'requests' as const, at, count: 3 }
    expect(activeLimit({ limit }, Date.parse(at) + 59_000)).toBe(limit)
    expect(activeLimit({ limit }, Date.parse(at) + 61_000)).toBeNull()
  })

  it('routeDiff keeps only what differs from the defaults', () => {
    expect(routeDiff({ strip_prefix: true, origin_scheme: 'http', connect_timeout_sec: 30 })).toBeUndefined()
    expect(routeDiff({ strip_prefix: false, idle_timeout_sec: 60, request_headers: [{ op: 'set', name: 'X', value: '1' }] })).toEqual({
      strip_prefix: false,
      idle_timeout_sec: 60,
      request_headers: [{ op: 'set', name: 'X', value: '1' }],
    })
  })

  it('suggestName fits the name rule', () => {
    expect(suggestName('My App_01', 8000)).toBe('my-app-01-8000')
    expect(suggestName('x'.repeat(60), 65535)).toMatch(/^[a-z0-9-]{1,40}$/)
  })
})
