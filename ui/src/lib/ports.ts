import type { ListeningPort, Port } from '../api/ports'
import type { DenKind } from '../api/types'

/** The VNC server of desktop dens. The display tab uses it already. */
export const VNC_PORT = 5900

/** tcp or udp: a port without a protocol (an old node) is tcp. */
export function protocolOf(p: { protocol?: string }): 'tcp' | 'udp' {
  return p.protocol === 'udp' ? 'udp' : 'tcp'
}

/** The key of a port and its protocol: "8000" for TCP, "53/udp" for UDP. */
export function portKey(port: number, protocol?: string): string {
  return protocol === 'udp' ? `${port}/udp` : String(port)
}

/**
 * Listening ports without an enabled node port and without a local forward (`forwarded`: portKey of
 * the remote ports), without the VNC port of a desktop den. TCP and UDP of one number are apart.
 */
export function suggestions(
  listening: readonly ListeningPort[],
  ports: readonly Port[],
  kind: DenKind,
  forwarded: readonly string[] = [],
): ListeningPort[] {
  const enabled = new Set([...ports.filter((p) => p.enabled).map((p) => portKey(p.port, p.protocol)), ...forwarded])
  const seen = new Set<string>()
  return listening.filter((l) => {
    const key = portKey(l.port, l.protocol)
    if (enabled.has(key) || seen.has(key) || (kind === 'desktop' && l.port === VNC_PORT && protocolOf(l) === 'tcp')) return false
    seen.add(key)
    return true
  })
}
