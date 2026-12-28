import { describe, expect, it } from 'vitest'
import type { ListeningPort, Port } from '../api/ports'
import { suggestions } from './ports'

const listen = (port: number): ListeningPort => ({ port, protocol: 'tcp', address: '0.0.0.0' })
const fwd = (port: number, enabled: boolean): Port => ({ port, protocol: 'tcp', http: false, enabled, connections: 0, created_at: '' })

describe('suggestions', () => {
  it('drops enabled ports, duplicates and the ports of Knoll in a desktop den', () => {
    const listening = [listen(3000), listen(3000), listen(5900), listen(14713), listen(8080), listen(9000)]
    const ports = [fwd(8080, true), fwd(9000, false)]
    expect(suggestions(listening, ports, 'desktop').map((l) => l.port)).toEqual([3000, 9000])
    expect(suggestions(listening, ports, 'shell').map((l) => l.port)).toEqual([3000, 5900, 14713, 9000])
  })

  it('drops ports with a local forward', () => {
    expect(suggestions([listen(3000), listen(9000)], [], 'shell', ['9000']).map((l) => l.port)).toEqual([3000])
  })
})
