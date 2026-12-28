import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ApiClient } from '../api/client'
import type { HostTeam, ImageStatus, NodeInfo, NodeLink, NodeSummary } from '../api/types'
import { AppContext } from '../app-context'
import { imageStatus, json, mockFetch, nodeEngine, type Routes } from '../test/helpers'
import { CreateDenDialog } from './CreateDenDialog'

const API = '/api/v1/nodes/n1/api/v1'
const DENS = `${API}/dens`

const docker = nodeEngine({
  isolations: ['runc'],
  capacity: { cpus: 12, memory_mb: 15872, disk_free_mb: 400_000 },
  default_resources: { desktop: { cpus: 2, memory_mb: 4096 }, shell: { cpus: 1, memory_mb: 2048 } },
})
const builtin = nodeEngine({
  id: 'builtin',
  name: 'Built-in (gVisor)',
  default: false,
  isolations: ['runsc', 'runc'],
  default_isolation: 'runsc',
  capacity: { cpus: 4, memory_mb: 4096, disk_free_mb: 40_000 },
  default_resources: { desktop: { cpus: 2, memory_mb: 3072 }, shell: { cpus: 1, memory_mb: 1024 } },
})

const node: NodeInfo = {
  id: 'n1',
  name: 'laptop',
  os: 'linux',
  arch: 'amd64',
  version: 'test',
  backend: 'docker',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [docker, builtin],
  ready: true,
  images: [],
}

const summary = (over: Partial<NodeSummary> = {}): NodeSummary => ({
  id: 'n1',
  ref: 'n1',
  name: 'laptop',
  os: 'linux',
  arch: 'amd64',
  online: true,
  local: true,
  via: 'local',
  dens: { running: 0, total: 0 },
  default_engine: 'docker',
  engines: [docker, builtin],
  ready: true,
  images: [],
  ...over,
})

const readyImages = (engine: string): ImageStatus[] => [
  imageStatus({ engine, kind: 'desktop', actions: ['remove'] }),
  imageStatus({ engine, kind: 'shell', ref: 'knoll/shell:7', download_bytes: 212_000_000, actions: ['remove'] }),
]

function renderDialog(routes: Routes = {}, mayManage = true, nodes?: NodeSummary[], initialRef?: string) {
  const calls = mockFetch({
    [`GET ${API}/node`]: () => json(200, node),
    [`GET ${API}/images`]: (_init, url) => json(200, readyImages(url.searchParams.get('engine') ?? 'docker')),
    [`POST ${DENS}`]: () => json(201, { id: 'b1', name: 'x', kind: 'desktop', resources: {} }),
    ...routes,
  })
  const client = new ApiClient({ getToken: () => 't' })
  const me = { context: 'local' as const, version: 'test' }
  const state = { client, me, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
  render(
    <AppContext.Provider value={state}>
      <CreateDenDialog
        open
        nodes={nodes ?? [summary(mayManage ? {} : { allowed: ['view', 'create'], via: 'relay', local: false, team_name: 'Acme' })]}
        initialRef={initialRef}
        onClose={() => {}}
        onCreated={() => {}}
      />
    </AppContext.Provider>,
  )
  return calls
}

/** GET /api/v1/links as the hub answers it: with ?host=true, also the team of the node on the relay in its process. */
const linksRoute = (links: Partial<NodeLink>[], host?: HostTeam): Routes => ({
  'GET /api/v1/links': (_init, url) => json(200, url.searchParams.get('host') === 'true' ? { links, host } : links),
})
const link = { id: 'l1', team_id: 't1', team_name: 'Acme', relay_url: 'https://relay.example.com', node_id: 'n1', connected: true }
/** This machine through its team Acme. */
const inTeam = (over: Partial<NodeSummary> = {}) =>
  summary({ ref: 'p:t1:n1', local: false, via: 'self', profile: 'p', team_id: 't1', team_name: 'Acme', allowed: ['view', 'create'], ...over })

const cpus = () => screen.getByLabelText(/^CPUs/) as HTMLInputElement
const memory = () => screen.getByLabelText(/^Memory \(GB\)/) as HTMLInputElement
const runtime = () => screen.getByLabelText('Runtime') as HTMLSelectElement
const isolation = () => screen.getByLabelText('Isolation') as HTMLSelectElement
const create = () => screen.getByRole('button', { name: 'Create den' }) as HTMLButtonElement
const createEnabled = () => waitFor(() => expect(create().disabled).toBe(false))

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('CreateDenDialog', () => {
  it('prefills the desktop defaults of the default runtime and shows its capacity', async () => {
    renderDialog()
    expect(runtime().value).toBe('docker')
    expect(cpus().value).toBe('2')
    expect(memory().value).toBe('4')
    expect(screen.getByText('of 12')).toBeTruthy()
    expect(screen.getByText('of 15.5 GB')).toBeTruthy()
    await createEnabled()
    expect(within(screen.getByTestId('create-image')).getByText('Ready')).toBeTruthy()
  })

  it('updates untouched fields when the kind changes', () => {
    renderDialog()
    fireEvent.click(screen.getByRole('radio', { name: /Shell/ }))
    expect(cpus().value).toBe('1')
    expect(memory().value).toBe('2')
    fireEvent.click(screen.getByRole('radio', { name: /Desktop/ }))
    expect(cpus().value).toBe('2')
    expect(memory().value).toBe('4')
  })

  it('keeps an edited field when the kind changes', () => {
    renderDialog()
    fireEvent.change(memory(), { target: { value: '6.5' } })
    fireEvent.click(screen.getByRole('radio', { name: /Shell/ }))
    expect(memory().value).toBe('6.5')
    expect(cpus().value).toBe('1')
  })

  it('disables Create with a reason over the capacity', async () => {
    renderDialog()
    await createEnabled()
    fireEvent.change(cpus(), { target: { value: '16' } })
    expect(screen.getByRole('status').textContent).toBe('This node has 12 CPUs.')
    expect(create().disabled).toBe(true)
    fireEvent.change(cpus(), { target: { value: '4' } })
    fireEvent.change(memory(), { target: { value: '16' } })
    expect(screen.getByRole('status').textContent).toBe('This node has 15.5 GB of memory.')
    expect(create().disabled).toBe(true)
    fireEvent.change(memory(), { target: { value: '15.5' } })
    expect(screen.queryByRole('status')).toBeNull()
    expect(create().disabled).toBe(false)
  })

  it('sends the runtime and the numbers of the fields', async () => {
    const calls = renderDialog()
    fireEvent.click(screen.getByRole('radio', { name: /Shell/ }))
    fireEvent.change(memory(), { target: { value: '1.5' } })
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    const post = calls.find((c) => c.method === 'POST')!
    expect(post.body).toEqual({ kind: 'shell', engine: 'docker', resources: { cpus: 1, memory_mb: 1536 } })
  })

  it('limits the isolation to the chosen runtime and takes its defaults and capacity', async () => {
    const calls = renderDialog()
    expect([...isolation().options].map((o) => o.value)).toEqual(['auto', 'runc'])
    fireEvent.change(runtime(), { target: { value: 'builtin' } })
    expect([...isolation().options].map((o) => o.value)).toEqual(['auto', 'runsc', 'runc'])
    expect(memory().value).toBe('3')
    expect(screen.getByText('of 4')).toBeTruthy()
    fireEvent.change(isolation(), { target: { value: 'runsc' } })
    await waitFor(() => expect(calls.some((c) => c.path === `${API}/images` && c.method === 'GET')).toBe(true))
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).toMatchObject({ kind: 'desktop', engine: 'builtin', isolation: 'runsc' })
  })

  it('labels auto with the default isolation of the runtime', () => {
    renderDialog()
    expect(isolation().options[0].text).toBe('auto (gVisor when available)')
    fireEvent.change(runtime(), { target: { value: 'builtin' } })
    expect(isolation().options[0].value).toBe('auto')
    expect(isolation().options[0].text).toBe('Default: gVisor (runsc)')
  })

  it('blocks Create until the image is ready, downloads it inline and shows the job progress', async () => {
    let desktop = imageStatus({ status: 'missing', size_bytes: undefined, build_secs: 252, actions: ['prepare'] })
    const downloading = imageStatus({
      status: 'downloading',
      job_id: 'j1',
      actions: ['cancel'],
      progress: { step: 'x', bytes_done: 87_000_000, bytes_total: 870_000_000, bytes_per_sec: 20_000_000, eta_sec: 40 },
    })
    let polls = 0
    const calls = renderDialog({
      [`GET ${API}/images`]: () => {
        // The first list after the prepare still downloads; the next one is ready.
        if (desktop === downloading && ++polls > 1) desktop = imageStatus({ status: 'ready', actions: ['remove'] })
        return json(200, [desktop, readyImages('docker')[1]])
      },
      [`POST ${API}/images/desktop`]: () => {
        desktop = downloading
        return json(200, downloading)
      },
    })
    const prepare = await screen.findByRole('button', { name: 'Download (870 MB)' })
    expect(screen.getByRole('button', { name: 'Build locally (~4 min)' })).toBeTruthy()
    expect(create().disabled).toBe(true)
    expect(screen.getByTestId('create-blocked').textContent).toBe('The Desktop image is not on Docker of laptop. Download or build it above.')
    expect(within(screen.getByTestId('create-image')).getByText('870 MB')).toBeTruthy()
    fireEvent.click(prepare)
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'prepare', engine: 'docker', source: 'release' }),
    )
    const row = await within(screen.getByTestId('create-image')).findByTestId('job-row')
    expect(within(row).getByTestId('engine-progress-numbers').textContent).toBe('87 of 870 MB · 20 MB/s · 0:40 left')
    expect(screen.getByTestId('create-blocked').textContent).toMatch(/not ready yet\. Create unlocks when it is\./)
    await waitFor(() => expect(create().disabled).toBe(false), { timeout: 3000 })
    expect(screen.queryByTestId('create-blocked')).toBeNull()
  })

  it('creates from an outdated image and offers its update', async () => {
    renderDialog({
      [`GET ${API}/images`]: () => json(200, [imageStatus({ status: 'outdated', old_versions: ['6'], actions: ['prepare'] }), readyImages('docker')[1]]),
    })
    const img = await screen.findByTestId('create-image')
    expect(await within(img).findByText('Update available')).toBeTruthy()
    expect(within(img).getByRole('button', { name: 'Update' })).toBeTruthy()
    await createEnabled()
  })

  it('offers a build when the release has no images', async () => {
    const calls = renderDialog({
      [`GET ${API}/images`]: () =>
        json(200, [
          imageStatus({
            status: 'missing',
            download_bytes: undefined,
            available_sources: ['build'],
            release_detail: 'This development build has no release images.',
            actions: ['prepare'],
          }),
        ]),
      [`POST ${API}/images/desktop`]: () => json(200, imageStatus({ status: 'building', actions: ['cancel'] })),
    })
    expect(await screen.findByText('This development build has no release images.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^Download/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Build locally' }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ action: 'prepare', engine: 'docker', source: 'build' }),
    )
  })

  it('has no prepare control without manage and says who can prepare', async () => {
    renderDialog({ [`GET ${API}/images`]: () => json(200, [imageStatus({ status: 'missing', actions: ['prepare'] })]) }, false)
    expect((await screen.findByTestId('no-manage')).textContent).toBe('You may not prepare images on laptop. Ask a team manager of Acme.')
    expect(screen.queryByRole('button', { name: /Download|Build/ })).toBeNull()
    expect(create().disabled).toBe(true)
    expect(screen.getByTestId('create-blocked').textContent).toMatch(/Ask a team manager to prepare it\.$/)
  })

  it('offers only runners with create, this machine first, offline ones disabled', async () => {
    const gpu = summary({
      id: 'g1', ref: 'p:t1:g1', name: 'gpu', local: false, via: 'relay', profile: 'p', team_id: 't1', team_name: 'Acme',
      allowed: ['view', 'create', 'manage'], engines: [nodeEngine({ id: 'builtin', name: 'Built-in (gVisor)' })], default_engine: 'builtin', ready: false,
    })
    const viewOnly = summary({ id: 'v1', ref: 'p:t1:v1', name: 'view-box', local: false, via: 'relay', profile: 'p', team_id: 't1', team_name: 'Acme', allowed: ['view'] })
    const off = summary({ id: 'o1', ref: 'p:t1:o1', name: 'old', local: false, online: false, via: 'relay', profile: 'p', team_id: 't1', team_name: 'Acme', allowed: ['view', 'create'] })
    const G = '/api/v1/nodes/p%3At1%3Ag1/api/v1'
    const calls = renderDialog(
      {
        [`GET ${G}/node`]: () => json(200, { ...node, id: 'g1', name: 'gpu', engines: gpu.engines, default_engine: 'builtin' }),
        [`GET ${G}/images`]: () => json(200, readyImages('builtin')),
        [`POST ${G}/dens`]: () => json(201, { id: 'b2', name: 'x', kind: 'desktop', resources: {} }),
      },
      true,
      [off, viewOnly, gpu, summary()],
    )
    const runner = screen.getByLabelText('Runner') as HTMLSelectElement
    expect(runner.value).toBe('n1')
    const groups = [...runner.querySelectorAll('optgroup')].map((g) => g.label)
    expect(groups).toEqual(['This machine', 'Acme · p'])
    expect([...runner.options].map((o) => [o.textContent, o.disabled])).toEqual([
      ['laptop · Docker, Built-in (gVisor) · ready', false],
      ['gpu · Built-in (gVisor) · not prepared', false],
      ['old · Docker, Built-in (gVisor) · offline', true],
    ])
    fireEvent.change(runner, { target: { value: 'p:t1:g1' } })
    expect(within(screen.getByTestId('runner-facts')).getByText('Not prepared')).toBeTruthy()
    expect(runtime().value).toBe('builtin')
    await waitFor(() => expect(calls.map((c) => c.path)).toContain(`${G}/images`))
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === `${G}/dens`)).toBe(true))
  })

  it('starts on the runner of the page', () => {
    const gpu = summary({ id: 'g1', ref: 'g1', name: 'gpu', local: false, via: 'relay', team_name: 'Acme', team_id: 't1', profile: 'p' })
    renderDialog({}, true, [summary(), gpu], 'g1')
    expect((screen.getByLabelText('Runner') as HTMLSelectElement).value).toBe('g1')
  })

  it('skips the image check for a custom image', async () => {
    const calls = renderDialog({ [`GET ${API}/images`]: () => json(200, [imageStatus({ status: 'missing', actions: ['prepare'] })]) })
    await screen.findByRole('button', { name: 'Download (870 MB)' })
    fireEvent.change(screen.getByLabelText(/^Custom image/), { target: { value: 'ubuntu:24.04' } })
    expect(screen.queryByTestId('create-image')).toBeNull()
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')?.body).toMatchObject({ image: 'ubuntu:24.04' }))
  })

  it('shows the inline prepare after an image_missing error', async () => {
    let listed = readyImages('docker')
    renderDialog({
      [`GET ${API}/images`]: () => json(200, listed),
      [`POST ${DENS}`]: () => {
        listed = [imageStatus({ status: 'missing', actions: ['prepare'] }), listed[1]]
        return json(409, {
          error: { code: 'conflict', message: 'the desktop image is not prepared', detail: 'image_missing', kind: 'desktop', engine: 'docker' },
        })
      },
    })
    await createEnabled()
    fireEvent.click(create())
    expect(await screen.findByRole('button', { name: 'Download (870 MB)' })).toBeTruthy()
    expect(create().disabled).toBe(true)
  })
})

describe('CreateDenDialog: secrets', () => {
  const P = '/api/v1/profiles/me%40relay/relay/api/v1'
  const relayNode = (over: Partial<NodeSummary> = {}) =>
    summary({ via: 'relay', local: false, profile: 'me@relay', team_id: 't1', team_name: 'Acme', allowed: ['view', 'create'], ...over })
  const relayInfo = (features: string[]) => ({
    name: 'r',
    version: '0.2.4',
    signup: 'open',
    plans: {},
    email_login: false,
    device_login: true,
    api_features: features,
    secrets: { enabled: true },
  })
  const secret = (name: string, allowed: string[]) => ({
    id: name,
    name,
    description: '',
    tags: [],
    version: 3,
    versions: 3,
    size: 8,
    binary: false,
    created_at: '',
    updated_at: '',
    allowed,
    usable_by: 1,
  })
  const relayRoutes = (features = ['secrets']): Routes => ({
    [`GET ${API}/node`]: () => json(200, { ...node, api_features: ['secrets'] }),
    [`GET ${P}/relay/info`]: () => json(200, relayInfo(features)),
    [`GET ${P}/teams/t1/secrets`]: () => json(200, [secret('db-password', ['list', 'use']), secret('audit-only', ['list'])]),
  })
  const openAdvanced = () => fireEvent.click(screen.getByText('Advanced'))
  const addSecret = async () => {
    const add = (await screen.findByRole('button', { name: 'Add secret' })) as HTMLButtonElement
    await waitFor(() => expect(add.disabled).toBe(false))
    fireEvent.click(add)
  }

  it('sends the secret rows in the create request', async () => {
    const calls = renderDialog(relayRoutes(), true, [relayNode()])
    openAdvanced()
    await addSecret()
    const first = screen.getByRole('group', { name: 'Secret 1' })
    const picker = within(first).getByLabelText('Secret 1') as HTMLSelectElement
    // Only secrets with "use" are offered.
    expect([...picker.options].map((o) => o.value)).toEqual(['', 'db-password'])
    expect((within(first).getByLabelText('Variable name of secret 1') as HTMLInputElement).value).toBe('DB_PASSWORD')
    fireEvent.click(screen.getByRole('button', { name: 'Add secret' }))
    const second = screen.getByRole('group', { name: 'Secret 2' })
    fireEvent.change(within(second).getByLabelText('Version of secret 2'), { target: { value: '2' } })
    fireEvent.change(within(second).getByLabelText('Target of secret 2'), { target: { value: 'file' } })
    fireEvent.change(within(second).getByLabelText('File name of secret 2'), { target: { value: 'db.txt' } })
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === DENS)).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body?.secrets).toEqual([
      { secret: 'db-password', env: 'DB_PASSWORD' },
      { secret: 'db-password', version: 2, file: 'db.txt' },
    ])
  })

  it('refuses rows with the same variable twice and sends nothing', async () => {
    const calls = renderDialog(relayRoutes(), true, [relayNode()])
    openAdvanced()
    await addSecret()
    await addSecret()
    await createEnabled()
    fireEvent.click(create())
    expect(await screen.findByText(/The variable DB_PASSWORD is in two rows/)).toBeTruthy()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('hides secrets on a local node with the reason', async () => {
    renderDialog()
    openAdvanced()
    expect(screen.getByTestId('secrets-gate').textContent).toContain('Secrets need a team on a relay.')
    expect(screen.queryByRole('button', { name: 'Add secret' })).toBeNull()
  })

  it('shows the needed version when the relay lacks the feature', async () => {
    renderDialog(relayRoutes(['upgrade']), true, [relayNode()])
    openAdvanced()
    await waitFor(() => expect(screen.getByTestId('secrets-gate').textContent).toContain('Needs Knoll v0.2.4'))
  })
})

describe('CreateDenDialog activity log', () => {
  const withActivity = { [`GET ${API}/node`]: () => json(200, { ...node, api_features: ['images', 'activity'] }) }
  const openAdvanced = () => fireEvent.click(screen.getByText('Advanced'))

  it('sends detailed mode with the node defaults and shows the warning', async () => {
    const calls = renderDialog({
      ...withActivity,
      [`GET ${API}/activity/defaults`]: () =>
        json(200, { mode: 'basic', basic_retention_days: 30, basic_max_mb: 50, detailed_retention_days: 3, detailed_max_mb: 512 }),
    })
    openAdvanced()
    await waitFor(() => expect((screen.getByRole('radio', { name: 'Detailed' }) as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(screen.getByRole('radio', { name: 'Detailed' }))
    expect(screen.getByText(/Detailed mode stores typed text and uses more disk/)).toBeTruthy()
    expect(await screen.findByText(/Detailed entries stay 3 days, up to 512 MB/)).toBeTruthy()
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body?.activity).toEqual({
      mode: 'detailed',
      basic_retention_days: 30,
      basic_max_mb: 50,
      detailed_retention_days: 3,
      detailed_max_mb: 512,
    })
  })

  it('sends no activity for basic mode', async () => {
    const calls = renderDialog(withActivity)
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).not.toHaveProperty('activity')
  })

  it('shows the needed version on an older node', async () => {
    renderDialog()
    openAdvanced()
    expect(await screen.findByText('Needs Knoll v0.2.15')).toBeTruthy()
    expect((screen.getByRole('radio', { name: 'Detailed' }) as HTMLButtonElement).disabled).toBe(true)
  })
})

describe('CreateDenDialog delete when stopped', () => {
  const withFeature = { [`GET ${API}/node`]: () => json(200, { ...node, api_features: ['images', 'delete_on_stop'] }) }
  const box = () => screen.getByRole('checkbox', { name: 'Delete when stopped' }) as HTMLInputElement

  it('sends delete_on_stop when checked', async () => {
    const calls = renderDialog(withFeature)
    await waitFor(() => expect(box().disabled).toBe(false))
    expect(box().checked).toBe(false)
    fireEvent.click(box())
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body?.delete_on_stop).toBe(true)
  })

  it('sends no delete_on_stop when not checked', async () => {
    const calls = renderDialog(withFeature)
    await waitFor(() => expect(box().disabled).toBe(false))
    await createEnabled()
    fireEvent.click(create())
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')!.body).not.toHaveProperty('delete_on_stop')
  })

  it('cannot be checked on an older node, and names the version', async () => {
    renderDialog()
    expect(await screen.findByText('Needs Knoll v0.2.29')).toBeTruthy()
    expect(box().disabled).toBe(true)
  })
})

describe('CreateDenDialog note on a local den', () => {
  const host: HostTeam = { relay_url: 'https://relay.example.com', team_id: 't1', team_name: 'Acme', node_id: 'n1' }
  const gpu = inTeam({ id: 'g1', ref: 'p:t1:g1', name: 'gpu', via: 'relay' })
  const pick = (ref: string) => fireEvent.change(screen.getByLabelText('Runner'), { target: { value: ref } })
  const linksAnswered = async (calls: { path: string }[]) => {
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/links')).toBe(true))
    await act(async () => {})
  }

  it('shows in the create form of a linked node, until the user picks the node in its team', async () => {
    renderDialog(linksRoute([link]), true, [summary(), inTeam()])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toBe(
      'This den is local: it is in no team, and team secrets cannot attach to it. To make it in a team, choose laptop under Acme · p in the Runner list.',
    )
    expect((screen.getByLabelText('Runner') as HTMLSelectElement).value).toBe('n1') // the default stays
    pick('p:t1:n1')
    expect(screen.queryByTestId('local-den')).toBeNull()
  })

  it('does not show for another runner', async () => {
    const calls = renderDialog(linksRoute([link], host), true, [summary(), gpu], 'p:t1:g1')
    expect(await screen.findByTestId('runner-facts')).toBeTruthy()
    expect(screen.queryByTestId('local-den')).toBeNull()
    expect(calls.some((c) => c.path === '/api/v1/links')).toBe(false)
    pick('n1')
    expect(await screen.findByTestId('local-den')).toBeTruthy()
  })

  it('does not show on a node in no team', async () => {
    await linksAnswered(renderDialog(linksRoute([])))
    expect(screen.queryByTestId('local-den')).toBeNull()
  })

  it('does not stop the form when the hub answers with an error', async () => {
    const calls = renderDialog({ 'GET /api/v1/links': () => json(500, { error: { code: 'internal', message: 'no links' } }) })
    await linksAnswered(calls)
    expect(screen.queryByTestId('local-den')).toBeNull()
    expect(screen.queryByText(/no links/)).toBeNull()
    await createEnabled()
  })

  it('shows with an older hub, which answers only the links', async () => {
    renderDialog({ 'GET /api/v1/links': () => json(200, [link]) })
    expect((await screen.findByTestId('local-den')).textContent).toContain('To make it in Acme on relay.example.com, sign in')
  })

  it('shows the scheme of a relay with plain http, which the sign-in form needs', async () => {
    renderDialog(linksRoute([], { ...host, relay_url: 'http://127.0.0.1:7780' }))
    expect((await screen.findByTestId('local-den')).textContent).toContain('To make it in Acme on http://127.0.0.1:7780, sign in')
  })

  it('names the group of the runner as the Runner list shows it', async () => {
    const other = { ...gpu, ref: 'q:t1:g1', profile: 'demo@other.example.com', team_name: 'Acme two' }
    renderDialog(linksRoute([link], host), true, [summary(), other])
    const note = await screen.findByTestId('local-den')
    const [, group] = screen.getByLabelText('Runner').querySelectorAll('optgroup')
    expect(group.label).toBe('Acme two · demo@other.example.com')
    expect(note.textContent).toContain(`choose gpu under ${group.label} in the Runner list.`)
  })

  describe.each(['Empty den', 'Import an archive'])('on a relay host, form %s', (form) => {
    const note = async (nodes: NodeSummary[], links: Partial<NodeLink>[] = []) => {
      renderDialog(linksRoute(links, host), true, nodes)
      fireEvent.click(screen.getByRole('radio', { name: form }))
      return screen.findByTestId('local-den')
    }

    it('names the team of the own relay and the sign-in', async () => {
      const n = await note([summary()])
      expect(n.textContent).toContain('This den is local: it is in no team')
      expect(n.textContent).toContain('To make it in Acme on relay.example.com, sign in to its relay in Profiles')
    })

    it('names the runner of that team', async () => {
      expect((await note([summary(), inTeam()])).textContent).toContain('choose laptop under Acme · p in the Runner list.')
      cleanup()
      expect((await note([summary(), gpu])).textContent).toContain('choose gpu under Acme · p in the Runner list.')
    })

    it('names that team one time when a link is to the same team', async () => {
      const n = await note([summary()], [link])
      expect(n.textContent).toBe(
        'This den is local: it is in no team, and team secrets cannot attach to it. To make it in Acme on relay.example.com, sign in to its relay in Profiles. If you are signed in, ask a team manager for the create permission.',
      )
    })

    it('never sends the user to the links for that team', async () => {
      for (const [nodes, links] of [
        [[summary(), inTeam({ online: false })], []],
        [[summary()], [{ ...link, connected: false }]],
      ] as const) {
        const n = await note([...nodes], [...links])
        expect(n.textContent).not.toContain('offline')
        expect(within(n).queryByRole('link', { name: 'Shared with' })).toBeNull()
        cleanup()
      }
    })

    it('tells a link without a connection apart from that team', async () => {
      const n = await note([summary()], [{ ...link, id: 'l2', team_id: 't3', team_name: 'Ops', relay_url: 'https://ops.example.com', connected: false }])
      expect(n.textContent).toContain('laptop is in Ops on ops.example.com, but it is offline there')
      expect(n.textContent).toContain('To make it in Acme on relay.example.com, sign in')
    })
  })
})

class FakeXHR {
  static all: FakeXHR[] = []
  method = ''
  url = ''
  headers: Record<string, string> = {}
  body: unknown
  status = 0
  statusText = ''
  responseText = ''
  upload: { onprogress: ((e: { loaded: number }) => void) | null } = { onprogress: null }
  onload: (() => void) | null = null
  onerror: (() => void) | null = null
  onabort: (() => void) | null = null
  constructor() {
    FakeXHR.all.push(this)
  }
  open(method: string, url: string) {
    this.method = method
    this.url = url
  }
  setRequestHeader(k: string, v: string) {
    this.headers[k] = v
  }
  send(body: unknown) {
    this.body = body
  }
  abort() {
    this.onabort?.()
  }
  respond(status: number, body: unknown) {
    this.status = status
    this.responseText = JSON.stringify(body)
    this.onload?.()
  }
}

describe('CreateDenDialog import', () => {
  const archive = new File([new Uint8Array(1000)], 'dev.den.tar.zst')

  function renderImport(nodes: NodeSummary[] = [summary()], links?: Partial<NodeLink>[]) {
    FakeXHR.all = []
    vi.stubGlobal('XMLHttpRequest', FakeXHR)
    const calls = mockFetch({
      [`GET ${API}/node`]: () => json(200, node),
      ...(links && linksRoute(links)),
    })
    const onCreated = vi.fn()
    const onClose = vi.fn()
    const client = new ApiClient({ getToken: () => 't' })
    const state = { client, me: { context: 'local' as const, version: 'test' }, reloadMe: async () => {}, signOut: async () => {}, relay: null, relayInfo: null, switchTeam: async () => {} }
    render(
      <AppContext.Provider value={state}>
        <CreateDenDialog open nodes={nodes} onClose={onClose} onCreated={onCreated} />
      </AppContext.Provider>,
    )
    fireEvent.click(screen.getByRole('radio', { name: 'Import an archive' }))
    return { calls, onCreated, onClose }
  }
  const importButton = () => screen.getByRole('button', { name: /^Import den|^Importing/ }) as HTMLButtonElement
  const chooseFile = () => fireEvent.change(screen.getByLabelText(/^Archive/), { target: { files: [archive] } })

  it('uploads the archive with its name and runtime, shows the progress and gives the den', async () => {
    const { onCreated, onClose } = renderImport()
    expect(importButton().disabled).toBe(true)
    expect(screen.getByTestId('import-blocked').textContent).toBe('Choose an archive file.')
    chooseFile()
    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: 'Dev-2' } })
    fireEvent.change(screen.getByLabelText('Runtime'), { target: { value: 'builtin' } })
    fireEvent.click(importButton())

    await waitFor(() => expect(FakeXHR.all).toHaveLength(1))
    const x = FakeXHR.all[0]
    const target = new URL(x.url, 'http://ui.test')
    expect(x.method).toBe('POST')
    expect(target.pathname).toBe(`${API}/imports`)
    expect(Object.fromEntries(target.searchParams)).toEqual({ name: 'dev-2', runtime: 'builtin' })
    expect(x.headers.Authorization).toBe('Bearer t')
    expect(x.headers['Content-Type']).toBe('application/zstd')
    expect(x.body).toBe(archive)
    // A second import cannot start, and the source switch is locked while this one runs.
    expect(importButton().disabled).toBe(true)
    expect((screen.getByRole('radio', { name: 'Empty den' }) as HTMLButtonElement).disabled).toBe(true)

    act(() => x.upload.onprogress?.({ loaded: 250 }))
    const bar = within(screen.getByTestId('import-progress')).getByRole('progressbar')
    expect(bar.getAttribute('aria-valuenow')).toBe('25')
    expect(screen.getByTestId('import-progress').textContent).toContain('Uploading the archive')
    act(() => x.upload.onprogress?.({ loaded: 1000 }))
    expect(screen.getByTestId('import-progress').textContent).toContain('Creating the den')

    act(() => x.respond(201, { id: 'b9', name: 'dev-2', kind: 'shell', state: 'running', resources: {} }))
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(expect.objectContaining({ id: 'b9', name: 'dev-2' }), 'n1'))
    expect(onClose).toHaveBeenCalled()
  })

  it('shows the error of the node and lets the user try again', async () => {
    const { onCreated } = renderImport()
    chooseFile()
    fireEvent.click(importButton())
    await waitFor(() => expect(FakeXHR.all).toHaveLength(1))
    act(() => FakeXHR.all[0].respond(400, { error: { code: 'bad_request', message: 'the archive has format version 2; this Knoll reads version 1' } }))
    expect(await screen.findByText(/format version 2/)).toBeTruthy()
    expect(screen.queryByTestId('import-progress')).toBeNull()
    expect(importButton().disabled).toBe(false)
    expect((screen.getByRole('radio', { name: 'Empty den' }) as HTMLButtonElement).disabled).toBe(false)
    expect(onCreated).not.toHaveBeenCalled()
  })

  it('cancels the upload without an error', async () => {
    const { onCreated, onClose } = renderImport()
    chooseFile()
    fireEvent.click(importButton())
    await waitFor(() => expect(FakeXHR.all).toHaveLength(1))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel import' }))
    await waitFor(() => expect(screen.queryByTestId('import-progress')).toBeNull())
    expect(screen.queryByRole('alert')).toBeNull()
    expect(importButton().disabled).toBe(false)
    expect(onCreated).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('says on a linked node that the den is local, until the user picks the node in its team', async () => {
    renderImport([summary(), inTeam()], [link])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('This den is local')
    expect(note.textContent).toContain('team secrets cannot attach')
    expect(note.textContent).toContain('choose laptop under Acme · p')
    expect((screen.getByLabelText('Runner') as HTMLSelectElement).value).toBe('n1') // the default stays
    fireEvent.change(screen.getByLabelText('Runner'), { target: { value: 'p:t1:n1' } })
    expect(screen.queryByTestId('local-den')).toBeNull()
  })

  it('sends the user to the sign-in when no team of the linked node is in the list', async () => {
    const gpu = inTeam({ id: 'g1', ref: 'p:t2:g1', name: 'gpu', via: 'relay', team_id: 't2', team_name: 'Beta' })
    renderImport([summary(), gpu], [link])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('To make it in Acme on relay.example.com, sign in to its relay in Profiles')
    expect(within(note).getByRole('link', { name: 'Profiles' }).getAttribute('href')).toBe('/profiles?add=1')
    expect(note.childNodes).toHaveLength(1) // a callout is a flex box: each child is a column
  })

  const down = { ...link, id: 'l2', team_id: 't3', team_name: 'Ops', relay_url: 'https://ops.example.com', connected: false }

  it('says that the node is offline when the link has no connection, also with no team node in the list', async () => {
    renderImport([summary()], [down])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('laptop is in Ops on ops.example.com, but it is offline there')
    expect(note.textContent).not.toContain('sign in')
    expect(note.textContent).not.toContain('permission')
    expect(within(note).getByRole('link', { name: 'Shared with' }).getAttribute('href')).toBe('/settings#shared-with')
    expect(note.childNodes).toHaveLength(1)
  })

  it('names another node of the linked team when this machine cannot be used there', async () => {
    const gpu = inTeam({ id: 'g1', ref: 'p:t1:g1', name: 'gpu', via: 'relay' })
    for (const [nodes, l] of [
      [[summary(), gpu], link],
      [[summary(), gpu], { ...link, connected: false }],
      [[summary(), inTeam({ online: false }), gpu], link],
    ] as const) {
      renderImport([...nodes], [l])
      const note = await screen.findByTestId('local-den')
      expect(note.textContent).toContain('To make it in a team, choose gpu under Acme · p in the Runner list.')
      expect(note.textContent).not.toContain('sign in')
      expect(note.textContent).not.toContain('offline')
      cleanup()
    }
  })

  it('names the runner one time when two links are to its team', async () => {
    const old = { ...link, id: 'l5', relay_url: 'https://old.example.com', connected: false }
    for (const links of [[link, old], [old, link], [link, { ...old, connected: true }]]) {
      renderImport([summary(), inTeam()], links)
      const note = await screen.findByTestId('local-den')
      expect(note.textContent).toContain('choose laptop under Acme · p in the Runner list.')
      cleanup()
    }
  })

  it('hides the local note while an import runs', async () => {
    renderImport([summary()], [link])
    await screen.findByTestId('local-den')
    chooseFile()
    fireEvent.click(importButton())
    await waitFor(() => expect(FakeXHR.all).toHaveLength(1))
    expect(screen.queryByTestId('local-den')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel import' }))
    expect(await screen.findByTestId('local-den')).toBeTruthy()
  })

  it('names only the connected teams for the sign-in', async () => {
    renderImport([summary()], [link, down])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('laptop is in Ops on ops.example.com, but it is offline there')
    expect(note.textContent).toContain('To make it in Acme on relay.example.com, sign in')
  })

  it('tells two teams of one name apart by their relay', async () => {
    renderImport([summary()], [link, { ...link, id: 'l4', team_id: 't4', relay_url: 'https://two.example.com' }])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('Acme on relay.example.com or Acme on two.example.com')
  })

  it('ignores a link that has no team yet', async () => {
    const old = { ...link, id: 'l3', team_id: '', team_name: '' }
    renderImport([summary()], [old, link])
    expect((await screen.findByTestId('local-den')).textContent).toContain('To make it in Acme on relay.example.com, sign in')
    cleanup()
    const { calls } = renderImport([summary()], [old])
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/links')).toBe(true))
    await act(async () => {})
    expect(screen.queryByTestId('local-den')).toBeNull()
  })

  it('says that this node is offline in its team, not that the user must sign in', async () => {
    renderImport([summary(), inTeam({ online: false })], [link])
    const note = await screen.findByTestId('local-den')
    expect(note.textContent).toContain('laptop is in Acme on relay.example.com, but it is offline there')
    expect(note.textContent).not.toContain('sign in')
    expect(note.textContent).not.toContain('permission')
    expect(within(note).getByRole('link', { name: 'Shared with' }).getAttribute('href')).toBe('/settings#shared-with')
  })

  it('has no local note on a node without links', async () => {
    const { calls } = renderImport([summary(), inTeam()], [])
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/links')).toBe(true))
    await act(async () => {})
    expect(screen.queryByTestId('local-den')).toBeNull()
  })

  it('names the version on a node without den archives', async () => {
    renderImport([summary({ version: '0.2.30', api_features: ['images', 'clone'] })])
    chooseFile()
    expect(screen.getByTestId('import-blocked').textContent).toBe('Import needs Knoll v0.3.0 on laptop.')
    expect(importButton().disabled).toBe(true)
  })
})
