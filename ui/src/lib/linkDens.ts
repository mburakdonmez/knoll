import type { ApiClient } from '../api/client'
import type { NodeLink } from '../api/types'

/**
 * The ids of the dens of each link on this machine, by link id. null: not known, for example because the runner is off.
 * The hub names its local node.
 */
export async function linkDens(client: ApiClient, links: NodeLink[], signal?: AbortSignal): Promise<Record<string, string[] | null>> {
  if (links.length === 0) return {}
  const local = (await client.nodes(signal).catch(() => [])).find((n) => n.via === 'local')
  const dens = local ? await client.nodeDens(local.ref, signal).catch(() => null) : null
  return Object.fromEntries(links.map((l) => [l.id, dens && dens.filter((d) => d.labels?.['knoll.link'] === l.id).map((d) => d.id)]))
}
