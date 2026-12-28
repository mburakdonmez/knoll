import type { ListeningPort, Port } from '../api/ports'
import type { DenKind } from '../api/types'

/** The ports of Knoll itself in a desktop den: the VNC server and the sound (internal/runner/sound.go). */
const OWN_PORTS = [5900, 14713]

/** Whether a listening port of a den is one of Knoll itself: it is of no use for a forward or an entrance. */
export function isOwnPort(l: ListeningPort, kind: DenKind): boolean {
  return kind === 'desktop' && OWN_PORTS.includes(l.port) && protocolOf(l) === 'tcp'
}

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
 * the remote ports), without the ports of Knoll itself. TCP and UDP of one number are apart.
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
    if (enabled.has(key) || seen.has(key) || isOwnPort(l, kind)) return false
    seen.add(key)
    return true
  })
}
