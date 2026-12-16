import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { AgentHarness, AgentList } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch, type Routes } from '../test/helpers'
import { AgentsCard, AgentsPanel } from './AgentsCard'

const claude: AgentHarness = {
  id: 'claude-code',
  name: 'Claude Code',
  found: true,
  found_at: '/home/u/.local/bin/claude',
  skills: {
    dir: '/home/u/.claude/skills',
    state: 'installed',
    installed: 5,
    total: 5,
    version: '0.3.0',
    owned: true,
    paths: ['/home/u/.claude/skills/knoll', '/home/u/.claude/skills/knoll-dens'],
  },
  mcp: { file: '/home/u/.claude.json', format: 'json', key: 'mcpServers.knoll', state: 'installed', owned: true, command: '/usr/local/bin/knoll' },
}
const codex: AgentHarness = {
  id: 'codex',
  name: 'OpenAI Codex',
  found: true,
  skills: { dir: '/home/u/.agents/skills', state: 'none', installed: 0, total: 5, owned: false, shared_with: ['omp'] },
  mcp: { file: '/home/u/.codex/config.toml', format: 'toml', key: 'mcp_servers.knoll', state: 'none', owned: false },
}
const zed: AgentHarness = {
  id: 'zed',
  name: 'Zed',
  found: false,
  skills: { dir: '/home/u/.agents/skills', state: 'none', installed: 0, total: 5, owned: false },
  mcp: { file: '/home/u/.config/zed/settings.json', format: 'jsonc', key: 'context_servers.knoll', state: 'differs', owned: false, command: 'knoll' },
}

const list = (harnesses: AgentHarness[]): AgentList => ({
  version: '0.3.0',
  command: '/usr/local/bin/knoll',
  auto_update: true,
  skills: [{ name: 'knoll', description: 'Use Knoll.' }],
  harnesses,
})

function renderWith(routes: Routes, node = <AgentsPanel />) {
  const calls = mockFetch(routes)
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(<AppContext.Provider value={state}>{node}</AppContext.Provider>)
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('AgentsPanel', () => {
  it('shows each agent with its state and installs one', async () => {
    const installed = { ...codex, skills: { ...codex.skills!, state: 'installed' as const, installed: 5, version: '0.3.0', owned: true }, mcp: { ...codex.mcp!, state: 'installed' as const, owned: true } }
    const calls = renderWith({
      'GET /api/v1/agents': () => json(200, list([claude, codex, zed])),
      'POST /api/v1/agents/codex/install': () =>
        json(200, { changes: [{ harness: 'codex', action: 'set_mcp', path: '/home/u/.codex/config.toml' }], list: list([claude, installed, zed]) }),
    })
    const c = await screen.findByRole('listitem', { name: 'Claude Code' })
    expect(within(c).getByText('Found')).toBeTruthy()
    expect(within(c).getByText(/Skills 5\/5 · 0.3.0/)).toBeTruthy()
    expect(within(c).getByText('MCP installed')).toBeTruthy()
    expect(within(c).queryByRole('button', { name: 'Install' })).toBeNull()
    const z = screen.getByRole('listitem', { name: 'Zed' })
    expect(within(z).getByText('Not found')).toBeTruthy()
    expect(within(z).getByText('MCP set by you')).toBeTruthy()
    expect(within(z).queryByRole('button', { name: 'Remove' })).toBeNull()

    const x = screen.getByRole('listitem', { name: 'OpenAI Codex' })
    fireEvent.click(within(x).getByRole('button', { name: 'Install' }))
    await waitFor(() => expect(within(x).getByText('MCP installed')).toBeTruthy())
    expect(calls.some((k) => k.method === 'POST' && k.path === '/api/v1/agents/codex/install')).toBe(true)
    expect(screen.getByRole('status').textContent).toBe('1 change written.')
  })

  it('lists what Remove deletes and keeps before it removes', async () => {
    const omp: AgentHarness = { ...codex, id: 'omp', name: 'omp', skills: { ...codex.skills!, owned: true, paths: ['/home/u/.agents/skills/knoll'] } }
    const codexOwned: AgentHarness = { ...codex, skills: { ...codex.skills!, owned: true, state: 'installed', installed: 5, paths: ['/home/u/.agents/skills/knoll'] }, mcp: { ...codex.mcp!, state: 'installed', owned: true } }
    const calls = renderWith({
      'GET /api/v1/agents': () => json(200, list([claude, codexOwned, omp])),
      'DELETE /api/v1/agents/codex': () => json(200, { changes: [], list: list([claude, codex, omp]) }),
    })
    const x = await screen.findByRole('listitem', { name: 'OpenAI Codex' })
    fireEvent.click(within(x).getByRole('button', { name: 'Remove' }))
    const dialog = await screen.findByRole('dialog', { name: 'Remove Knoll from OpenAI Codex?' })
    expect(within(dialog).getByText('mcp_servers.knoll in /home/u/.codex/config.toml')).toBeTruthy()
    expect(within(dialog).getByText(/also set up for omp/)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(calls.some((k) => k.method === 'DELETE' && k.path === '/api/v1/agents/codex')).toBe(true))
  })

  it('installs for all found agents that need it', async () => {
    const calls = renderWith({
      'GET /api/v1/agents': () => json(200, list([claude, codex, zed])),
      'POST /api/v1/agents/codex/install': () => json(200, { changes: [], list: list([claude, codex, zed]) }),
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Install for all found' }))
    await waitFor(() => expect(calls.filter((k) => k.method === 'POST').map((k) => k.path)).toEqual(['/api/v1/agents/codex/install']))
  })

  it('has a settings switch for auto-update', async () => {
    const onAuto = vi.fn()
    renderWith({ 'GET /api/v1/agents': () => json(200, list([claude])) }, <AgentsCard autoUpdate saving={false} onAutoUpdate={onAuto} />)
    await screen.findByRole('listitem', { name: 'Claude Code' })
    fireEvent.click(screen.getByRole('switch'))
    expect(onAuto).toHaveBeenCalledWith(false)
    expect(screen.getByText('What gets installed')).toBeTruthy()
  })
})
