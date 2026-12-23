import type { ApiClient } from '../api/client'
import type { NodeLink } from '../api/types'

/** The number of dens of each link on this machine, by link id. null: the number is not known. */
export async function linkDens(client: ApiClient, links: NodeLink[], signal?: AbortSignal): Promise<Record<string, number | null>> {
  const nodes = [...new Set(links.map((l) => l.node_id))]
  const lists = new Map(await Promise.all(nodes.map(async (id) => [id, await client.nodeDens(id, signal).catch(() => null)] as const)))
  return Object.fromEntries(links.map((l) => [l.id, lists.get(l.node_id)?.filter((d) => d.labels?.['knoll.link'] === l.id).length ?? null]))
}
