import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { Engine, Progress } from '../api/types'
import { AppContext } from '../app-context'
import { json, mockFetch, type Routes } from '../test/helpers'
import { EnginePicker } from './EnginePicker'

const MB = 1_000_000

const docker = (over: Partial<Engine> = {}): Engine => ({
  id: 'docker',
  name: 'Docker',
  description: 'The Docker engine of this machine.',
  status: 'not_found',
  detail: 'No Docker engine found (DOCKER_HOST, docker context, /var/run/docker.sock)',
  help: [
    { kind: 'action', label: 'Use Built-in', engine: 'builtin', action: 'set_default' },
    { kind: 'link', label: 'Docker Desktop', url: 'https://www.docker.com/products/docker-desktop/' },
    { kind: 'command', label: 'Start Docker', command: 'sudo systemctl enable --now docker' },
  ],
  default: false,
  isolations: [],
  actions: ['refresh'],
  ...over,
})

const silentDocker = () =>
  docker({
    default: true,
    detail: 'The Docker engine at unix:///run/docker.sock takes calls and does not answer them.',
    no_answer_since: '2026-12-01T10:00:00Z',
    help: undefined,
    endpoint: 'unix:///run/docker.sock',
  })

const builtin = (over: Partial<Engine> = {}): Engine => ({
  id: 'builtin',
  name: 'Built-in (gVisor)',
  description: 'Knoll installs its own runtime.',
  status: 'not_installed',
  default: false,
  isolations: [],
  actions: ['set_default', 'install'],
  requirements: [
    { kind: 'os', label: 'macOS 13+', met: true },
    { kind: 'memory', label: '4 GB memory', met: false },
    { kind: 'other', label: 'Virtualization', met: null },
  ],
  resources: { cpus: 4, memory_mb: 4096, disk_gb: 40 },
  host: { cpus: 10, memory_mb: 16384, disk_free_mb: 400_000 },
  ...over,
})

const installing: Progress = {
  step: 'Debian image, Docker',
  percent: 20,
  bytes_done: 412 * MB,
  bytes_total: 870 * MB,
  bytes_per_sec: 18 * MB,
  eta_sec: 25,
  steps: [
    { id: 'lima', label: 'Lima', state: 'done', weight: 10, bytes_done: 38 * MB, bytes_total: 38 * MB },
    { id: 'image', label: 'Debian image', state: 'active', weight: 40, bytes_done: 161 * MB, bytes_total: 322 * MB },
    { id: 'boot', label: 'Boot the VM', state: 'pending', weight: 50 },
  ],
}

const ENGINES = '/api/v1/nodes/n1/api/v1/engines'

function renderPicker(routes: Routes, props: { remote?: boolean } = {}) {
  const calls = mockFetch(routes)
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <EnginePicker nodeId="n1" {...props} />
    </AppContext.Provider>,
  )
  return calls
}

function card(name: string) {
  return screen.getByRole('article', { name })
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('EnginePicker', () => {
  it('shows Docker not found as a short line with details, help and no Use button', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]) })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByText('Not found')).toBeTruthy()
    expect(within(d).getByText('Not running')).toBeTruthy()
    expect(within(d).queryByText(/No Docker engine found/)).toBeNull()
    const toggle = within(d).getByRole('button', { name: 'Details' })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(toggle)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(within(d).getByText(/No Docker engine found/)).toBeTruthy()
    expect(within(d).getByRole('button', { name: 'Copy details' })).toBeTruthy()

    const link = within(d).getByRole('link', { name: 'Docker Desktop' })
    expect(link.getAttribute('target')).toBe('_blank')
    expect(link.getAttribute('rel')).toBe('noreferrer')
    expect(within(d).getByLabelText('Start Docker').textContent).toBe('sudo systemctl enable --now docker')
    expect(within(d).getByRole('button', { name: 'Copy: Start Docker' })).toBeTruthy()
    expect(within(d).getByRole('button', { name: 'Check again' })).toBeTruthy()
    expect(within(d).queryByRole('button', { name: 'Make default' })).toBeNull()
    expect(within(d).queryByText('Recommended')).toBeNull()
    expect(within(card('Built-in (gVisor)')).getByText('Recommended')).toBeTruthy()
  })

  it('shows why the built-in runtime is not supported, without a toggle', async () => {
    const off = builtin({ status: 'unsupported', detail: 'Built-in runtime: off (set by the node)', actions: [], recommended: false })
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker({ status: 'running' }), off]) })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect(within(b).getByText('Built-in runtime: off (set by the node)')).toBeTruthy()
    expect(within(b).queryByText('Not available on this machine')).toBeNull()
    expect(within(b).queryByRole('button', { name: 'Details' })).toBeNull()
  })

  it('shows a Docker engine that takes calls and does not answer them, and what to do', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [silentDocker(), builtin()]) })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByText('No answer')).toBeTruthy()
    expect(within(d).getByText(/takes calls and does not answer them\. No answer since .*2026/)).toBeTruthy()
    expect(within(d).queryByText('Not running')).toBeNull()
    expect(within(d).getByRole('button', { name: 'Check again' })).toBeTruthy()
  })

  it('shows an endpoint that Knoll cannot use on a Docker card that runs', async () => {
    const detail = 'Knoll cannot use the endpoint no host:2375 (DOCKER_HOST): unable to parse docker host'
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker({ status: 'running', detail, help: undefined }), builtin()]) })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByText('Running')).toBeTruthy()
    expect(within(d).getByText('Knoll cannot use one endpoint')).toBeTruthy()
    fireEvent.click(within(d).getByRole('button', { name: 'Details' }))
    expect(within(d).getByText(detail)).toBeTruthy()
  })

  it('shows the dens in another engine and connects to its last endpoint', async () => {
    const own = 'unix:///run/first/docker.sock'
    const running = docker({ status: 'running', detail: undefined, help: undefined, endpoint: 'unix:///var/run/docker.sock' })
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [{ ...running, other_engines: [{ dens: 2, endpoint: own }, { dens: 1 }] }, builtin()]),
      [`POST ${ENGINES}/docker`]: () => json(200, { ...running, endpoint: own }),
    })
    const note = await within(await screen.findByRole('article', { name: 'Docker' })).findByTestId('engine-others')
    expect(note.textContent).toContain('2 dens are in another engine. Its last endpoint was:' + own)
    expect(note.textContent).toContain('1 den is in another engine. Knoll does not know its endpoint.')
    fireEvent.click(within(note).getByRole('button', { name: 'Use this endpoint' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'refresh', endpoint: own }))
  })

  it('tells a user of another node to ask its operator', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker({ status: 'running', other_engines: [{ dens: 2 }] }), builtin()]) }, { remote: true })
    const note = await screen.findByTestId('engine-others')
    expect(note.textContent).toContain('2 dens are in another engine. Ask the operator of the node to select that engine.')
    expect(within(note).queryByRole('button')).toBeNull()
  })

  it('runs Use Built-in from the Docker card on the builtin engine', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin({ status: 'installing', default: true, actions: ['cancel', 'remove'], progress: installing })),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    fireEvent.click(within(d).getByRole('button', { name: 'Use Built-in' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    const post = calls.find((c) => c.method === 'POST')!
    expect(post.path).toBe(`${ENGINES}/builtin`)
    expect(post.body).toEqual({ action: 'set_default' })
    expect(await within(card('Built-in (gVisor)')).findByRole('progressbar')).toBeTruthy()
  })

  it('shows the error of a help action on the card that started it', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]),
      [`POST ${ENGINES}/builtin`]: () => json(409, { error: { code: 'conflict', message: 'not enough free disk' } }),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    fireEvent.click(within(d).getByRole('button', { name: 'Use Built-in' }))
    expect(await within(card('Docker')).findByText(/Not enough free disk/)).toBeTruthy()
    expect(within(card('Built-in (gVisor)')).queryByRole('alert')).toBeNull()
  })

  it('connects a custom Docker endpoint with the gear button', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]),
      [`POST ${ENGINES}/docker`]: () => json(409, { error: { code: 'conflict', message: 'no Docker engine answers at unix:///x.sock' } }),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    const gear = within(d).getByRole('button', { name: 'Custom endpoint' })
    fireEvent.click(gear)
    expect(gear.getAttribute('aria-expanded')).toBe('true')
    const connect = within(d).getByRole('button', { name: 'Connect' }) as HTMLButtonElement
    expect(connect.disabled).toBe(true)
    fireEvent.change(within(d).getByLabelText('Docker endpoint'), { target: { value: 'unix:///x.sock' } })
    fireEvent.click(connect)
    expect(await within(card('Docker')).findByText(/No Docker engine answers/)).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ action: 'refresh', endpoint: 'unix:///x.sock' })
  })

  it('shows Default and no Make default button on the default card, and no Recommended', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          docker({ status: 'running', default: true, detail: undefined, help: undefined, isolations: ['runc'], actions: ['set_default', 'refresh'] }),
          builtin({ recommended: true }),
        ]),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).getByText('Default')).toBeTruthy()
    expect(within(d).getByText('runc')).toBeTruthy()
    expect(within(d).queryByRole('button', { name: 'Make default' })).toBeNull()
    expect(within(card('Built-in (gVisor)')).getByRole('button', { name: 'Make default' })).toBeTruthy()
    expect(screen.queryByText('Recommended')).toBeNull()
  })

  it('shows Recommended only on a card that does not run, and only while no runtime is the default', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          docker({ status: 'running', recommended: true, detail: undefined, help: undefined, isolations: ['runc'], actions: ['set_default', 'refresh'] }),
          builtin({ recommended: true }),
        ]),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).queryByText('Recommended')).toBeNull()
    expect(within(card('Built-in (gVisor)')).getByText('Recommended')).toBeTruthy()
  })

  it('shows a queued runtime job with Cancel', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin({ job_id: 'j1', actions: ['cancel'] })]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin()),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const row = within(b).getByTestId('job-row')
    expect(row.getAttribute('data-state')).toBe('queued')
    expect(within(row).getByText('Waits for the jobs before it.')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'cancel' }))
  })

  it('makes a running runtime the default', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          docker({ status: 'running', detail: undefined, help: undefined, isolations: ['runc'], actions: ['set_default', 'refresh'] }),
          builtin({ status: 'running', default: true, isolations: ['runsc'], actions: ['stop', 'remove'] }),
        ]),
      [`POST ${ENGINES}/docker`]: () => json(200, docker({ status: 'running', default: true, actions: ['refresh'] })),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    fireEvent.click(within(d).getByRole('button', { name: 'Make default' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'set_default' }))
  })

  it('asks before Stop and warns about the dens that run on it', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          docker(),
          builtin({ status: 'running', default: true, isolations: ['runsc'], dens: { running: 2, total: 3 }, actions: ['stop', 'remove'] }),
        ]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin({ status: 'stopping', actions: [] })),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.click(within(b).getByRole('button', { name: 'Stop' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop Built-in (gVisor)' })
    expect(within(dialog).getByText(/2 dens run on it/)).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop runtime' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'stop' }))
  })

  it('shows requirement chips with their state', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]) })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const met = within(b).getByLabelText('macOS 13+: met')
    const unmet = within(b).getByLabelText('4 GB memory: not met')
    const unknown = within(b).getByLabelText('Virtualization: unknown')
    expect(met.className).toContain('req-met')
    expect(unmet.className).toContain('req-unmet')
    expect(unknown.className).toContain('req-unknown')
  })

  it('prefills the resources and installs with them', async () => {
    let state: Engine = builtin()
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), state]),
      [`POST ${ENGINES}/builtin`]: () => {
        state = builtin({ status: 'installing', actions: ['cancel', 'remove'], progress: installing })
        return json(200, state)
      },
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect((within(b).getByLabelText('CPUs') as HTMLInputElement).value).toBe('4')
    expect((within(b).getByLabelText('Memory (GB)') as HTMLInputElement).value).toBe('4')
    expect((within(b).getByLabelText('Disk (GB)') as HTMLInputElement).value).toBe('40')
    expect(b.textContent).not.toContain('Default')
    expect(b.querySelector('[placeholder="Default"]')).toBeNull()

    fireEvent.change(within(b).getByLabelText('Memory (GB)'), { target: { value: '2' } })
    fireEvent.click(within(b).getByRole('button', { name: 'Install' }))
    await within(card('Built-in (gVisor)')).findByRole('progressbar')
    expect(within(card('Built-in (gVisor)')).queryByRole('button', { name: 'Install' })).toBeNull()
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ action: 'install', resources: { cpus: 4, memory_mb: 2048, disk_gb: 40 } })
  })

  it('disables the actions with a reason when the resources are too big', async () => {
    renderPicker({ [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]) })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.change(within(b).getByLabelText('CPUs'), { target: { value: '11' } })
    expect(within(b).getByText('This machine has 10 CPUs.')).toBeTruthy()
    expect((within(b).getByRole('button', { name: 'Install' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(b).getByRole('button', { name: 'Make default' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('shows host chips and no inputs where the engine shares the host', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin({ resources: undefined, host: { cpus: 12, memory_mb: 15360, disk_free_mb: 894_000 } })]),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const chips = within(b).getByRole('list', { name: 'This machine' })
    expect(chips.textContent).toBe('12 CPUs15 GB873 GB free')
    expect(within(b).queryByRole('spinbutton')).toBeNull()
  })

  it('shows read-only resource chips while running', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [docker(), builtin({ status: 'running', default: true, isolations: ['runsc'], actions: ['stop', 'remove'] })]),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect(within(b).getByRole('list', { name: 'Resources' }).textContent).toBe('4 CPUs4 GB40 GB disk')
    expect(within(b).queryByRole('spinbutton')).toBeNull()
    expect(within(b).getByText('Default')).toBeTruthy()
  })

  it('draws one segment for each step and the numbers line', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [docker(), builtin({ status: 'installing', actions: ['cancel', 'remove'], progress: installing })]),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const bar = within(b).getByRole('progressbar', { name: 'Installing' })
    expect(bar.getAttribute('aria-valuenow')).toBe('20')
    expect(bar.getAttribute('aria-valuetext')).toBe('Debian image, Docker')
    const segs = [...bar.querySelectorAll<HTMLElement>('.seg')]
    expect(segs.map((s) => s.style.width)).toEqual(['10%', '40%', '50%'])
    expect(segs.map((s) => s.className)).toEqual(['seg seg-done seg-download', 'seg seg-active seg-download', 'seg seg-pending'])
    expect(segs[1].getAttribute('data-tip')).toBe('Debian image · 161 of 322 MB')
    expect((segs[1].querySelector('.seg-fill') as HTMLElement).style.width).toBe('50%')
    expect(within(b).getByTestId('engine-progress-numbers').textContent).toBe('412 of 870 MB · 18 MB/s · 0:25 left')
    expect(within(b).queryByRole('spinbutton')).toBeNull()
  })

  it('shows the failed step on error', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [
          docker(),
          builtin({
            status: 'error',
            detail: 'boot: no answer',
            actions: ['set_default', 'install', 'remove', 'refresh'],
            progress: {
              step: 'Boot the VM',
              percent: 55,
              steps: [
                { id: 'image', label: 'Debian image', state: 'done', weight: 50, bytes_done: 322 * MB, bytes_total: 322 * MB },
                { id: 'boot', label: 'Boot the VM', state: 'failed', weight: 50 },
              ],
              bytes_done: 322 * MB,
              bytes_total: 322 * MB,
            },
          }),
        ]),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    expect(b.querySelector('.seg-failed')).toBeTruthy()
    expect(within(b).getByTestId('engine-progress-numbers').textContent).toBe('55%')
    expect(within(b).getByText('The last action failed')).toBeTruthy()
    expect(within(b).getByRole('button', { name: 'Check again' })).toBeTruthy()
  })

  it('cancels an install after the inline confirm', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [docker(), builtin({ status: 'installing', actions: ['cancel', 'remove'], progress: installing })]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin({ status: 'stopping', actions: [] })),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.click(within(b).getByRole('button', { name: 'Cancel' }))
    expect(within(b).getByText('Stop install?')).toBeTruthy()
    fireEvent.click(within(b).getByRole('button', { name: 'No' }))
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
    fireEvent.click(within(b).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(within(b).getByRole('button', { name: 'Yes' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'cancel' }))
  })

  it('has no cancel button when the engine does not allow cancel', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin({ status: 'stopping', actions: [], progress: undefined })]),
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    const bar = within(b).getByRole('progressbar')
    expect(bar.className).toBe('meter indeterminate')
    expect(within(b).queryByRole('button', { name: 'Cancel' })).toBeNull()
    expect(within(b).queryAllByRole('button')).toHaveLength(0)
  })

  it('hides Use Built-in when the builtin engine does not allow set_default', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin({ status: 'installing', default: true, actions: ['cancel', 'remove'], progress: installing })]),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    expect(within(d).queryByRole('button', { name: 'Use Built-in' })).toBeNull()
    expect(within(d).getByRole('link', { name: 'Docker Desktop' })).toBeTruthy()
  })

  it('drops a card error when the engine status changes', async () => {
    let state = builtin({ status: 'installing', actions: ['cancel', 'remove'], progress: installing })
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), state]),
      [`POST ${ENGINES}/builtin`]: () => {
        state = builtin({ status: 'running', isolations: ['runsc'], actions: ['set_default', 'stop', 'remove'] })
        return json(409, { error: { code: 'conflict', message: 'cancel is not possible while Built-in is running' } })
      },
    })
    const b = await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.click(within(b).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(within(b).getByRole('button', { name: 'Yes' }))
    expect(await within(b).findByRole('alert')).toBeTruthy()
    await waitFor(() => expect(card('Built-in (gVisor)').getAttribute('data-status')).toBe('running'), { timeout: 3000 })
    expect(within(card('Built-in (gVisor)')).queryByRole('alert')).toBeNull()
  })

  it('shows an action error on the card', async () => {
    renderPicker({
      [`GET ${ENGINES}`]: () => json(200, [docker(), builtin()]),
      [`POST ${ENGINES}/docker`]: () => json(409, { error: { code: 'conflict', message: 'docker still not found' } }),
    })
    const d = await screen.findByRole('article', { name: 'Docker' })
    fireEvent.click(within(d).getByRole('button', { name: 'Check again' }))
    const alert = await within(card('Docker')).findByRole('alert')
    expect(alert.textContent).toContain('Docker still not found')
  })

  it('removes the builtin runtime only after the user types its id', async () => {
    const calls = renderPicker({
      [`GET ${ENGINES}`]: () =>
        json(200, [docker(), builtin({ status: 'running', default: true, isolations: ['runsc', 'runc'], actions: ['stop', 'remove'] })]),
      [`POST ${ENGINES}/builtin`]: () => json(200, builtin()),
    })
    await screen.findByRole('article', { name: 'Built-in (gVisor)' })
    fireEvent.click(within(card('Built-in (gVisor)')).getByRole('button', { name: 'Remove' }))
    const dialog = await screen.findByRole('dialog', { name: 'Remove Built-in (gVisor)' })
    const confirm = within(dialog).getByRole('button', { name: 'Remove runtime' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'docker' } })
    expect(confirm.disabled).toBe(true)
    fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: 'builtin' } })
    expect(confirm.disabled).toBe(false)
    fireEvent.click(confirm)
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.body?.action === 'remove')).toBe(true))
  })
})
