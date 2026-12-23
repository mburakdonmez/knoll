import type { ApiClient } from '../api/client'
import type { NodeLink } from '../api/types'

/**
 * The ids of the dens of each link on this machine, by link id. null: not known, for example because the runner is off.
 * The hub sends a request to a relay only for a node ref <profile>:<team>:<node>. So the dens of a node id with ':' are
 * not known, and only the local node answers for each other id.
 */
export async function linkDens(client: ApiClient, links: NodeLink[], signal?: AbortSignal): Promise<Record<string, string[] | null>> {
  const nodes = [...new Set(links.map((l) => l.node_id))].filter((id) => !id.includes(':'))
  const dens = new Map(await Promise.all(nodes.map(async (id) => [id, await client.nodeDens(id, signal).catch(() => null)] as const)))
  return Object.fromEntries(
    links.map((l) => [l.id, dens.get(l.node_id)?.filter((d) => d.labels?.['knoll.link'] === l.id).map((d) => d.id) ?? null]),
  )
}
