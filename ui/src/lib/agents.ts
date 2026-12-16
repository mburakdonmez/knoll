import type { AgentHarness } from '../api/types'

/** True when an install would change something for h. */
export function agentNeedsInstall(h: AgentHarness) {
  return (!!h.skills && h.skills.state !== 'installed') || (!!h.mcp && h.mcp.state !== 'installed')
}

/** True when Knoll installed something for h that is from another version or command. */
export function agentOutdated(h: AgentHarness) {
  return (!!h.skills?.owned && h.skills.state !== 'installed') || (!!h.mcp?.owned && h.mcp.state === 'differs')
}

/** True when Knoll set up skills or an MCP entry for h that Remove can delete. */
export function agentHasKnoll(h: AgentHarness) {
  return (!!h.skills?.owned && !!h.skills.paths?.length) || (!!h.mcp && (h.mcp.owned || h.mcp.state === 'installed'))
}
