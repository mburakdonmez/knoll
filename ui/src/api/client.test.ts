import { describe, expect, it, vi } from 'vitest'
import { ApiClient, ApiError, codeForStatus, imageMissing } from './client'
import { RelayApi } from './relay'

type FetchArgs = [string, RequestInit]

function client(responder: (url: string, init: RequestInit) => Promise<Response> | Response, token: string | null = 'tok') {
  const calls: FetchArgs[] = []
  const onUnauthorized = vi.fn()
  const c = new ApiClient({
    baseUrl: 'http://hub.test/',
    getToken: () => token,
    onUnauthorized,
    fetch: (async (url: string, init: RequestInit) => {
      calls.push([url, init])
      return responder(url, init)
    }) as unknown as typeof fetch,
  })
  return { c, calls, onUnauthorized }
}

function json(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } })
}

async function caught(p: Promise<unknown>): Promise<ApiError> {
  try {
    await p
  } catch (err) {
    expect(err).toBeInstanceOf(ApiError)
    return err as ApiError
  }
  throw new Error('expected an error')
}

describe('ApiClient errors', () => {
  it('reads the error envelope: code, message and status', async () => {
    const { c } = client(() =>
      json(403, { error: { code: 'quota_exceeded', message: 'the account has 5 of 5 dens' } }),
    )
    const err = await caught(c.createDen('n1', { kind: 'shell' }))
    expect(err.status).toBe(403)
    expect(err.code).toBe('quota_exceeded')
    expect(err.message).toBe('the account has 5 of 5 dens')
  })

  it('maps an unknown error code to the code of the status', async () => {
    const { c } = client(() => json(409, { error: { code: 'weird', message: 'name taken' } }))
    const err = await caught(c.allDens())
    expect(err.code).toBe('conflict')
    expect(err.message).toBe('name taken')
  })

  it('uses a plain text body when the error is not JSON', async () => {
    const { c } = client(() => new Response('upstream node offline\n', { status: 502, statusText: 'Bad Gateway' }))
    const err = await caught(c.nodes())
    expect(err).toMatchObject({ status: 502, code: 'unavailable', message: 'upstream node offline' })
  })

  it('falls back to the status text for an empty error body', async () => {
    const { c } = client(() => new Response(null, { status: 500, statusText: 'Internal Server Error' }))
    const err = await caught(c.me())
    expect(err).toMatchObject({ status: 500, code: 'internal', message: 'Internal Server Error' })
  })

  it('turns a network failure into an unavailable error with status 0', async () => {
    const { c } = client(() => {
      throw new TypeError('Failed to fetch')
    })
    const err = await caught(c.nodes())
    expect(err.status).toBe(0)
    expect(err.code).toBe('unavailable')
  })

  it('reports a timeout as unavailable', async () => {
    const { c } = client(
      (_url, init) =>
        new Promise<Response>((_resolve, reject) => {
          init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    const err = await caught(c.request('GET', '/api/v1/me', { timeoutMs: 20 }))
    expect(err.code).toBe('unavailable')
    expect(err.message).toMatch(/did not answer/)
  })

  it('rethrows a caller abort as is', async () => {
    const ctl = new AbortController()
    const { c } = client(
      (_url, init) =>
        new Promise<Response>((_resolve, reject) => {
          init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    const p = c.nodes(ctl.signal)
    ctl.abort()
    await expect(p).rejects.toMatchObject({ name: 'AbortError' })
  })

  it('rejects a 2xx response that is not JSON', async () => {
    const { c } = client(() => new Response('<html>', { status: 200 }))
    const err = await caught(c.me())
    expect(err.code).toBe('internal')
  })

  it('calls onUnauthorized on 401 unless the call is quiet', async () => {
    const { c, onUnauthorized } = client(() => json(401, { error: { code: 'unauthorized', message: 'no' } }))
    await caught(c.nodes())
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
    await caught(c.me({ quiet401: true }))
    await caught(new RelayApi(c, 'http://hub.test').login({ email: 'a@b.c', password: 'x' }))
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('maps statuses to codes', () => {
    expect(codeForStatus(400)).toBe('bad_request')
    expect(codeForStatus(404)).toBe('not_found')
    expect(codeForStatus(418)).toBe('bad_request')
    expect(codeForStatus(503)).toBe('unavailable')
    expect(codeForStatus(500)).toBe('internal')
  })
})

describe('ApiClient requests', () => {
  it('waits longer for a lifecycle call than the node needs for the restart of a desktop den', async () => {
    const limits = vi.spyOn(AbortSignal, 'timeout')
    const { c } = client(() => json(200, { id: 'b1' }))
    await c.startDen('n1', 'b1')
    await c.restartDen('n1', 'b1')
    await c.stopDen('n1', 'b1')
    await c.deleteDen('n1', 'b1')
    // The node: 30 s for the secrets, restartStopLimit (90 s), restartStartLimit (60 s) and readyDesktop (180 s)
    // in internal/runner. Stop and delete wait for the same lock.
    expect(limits.mock.calls.map(([ms]) => ms > 360_000)).toEqual([true, true, true, true])
    limits.mockRestore()
  })

  it('sends the bearer token, JSON body and encoded node path', async () => {
    const { c, calls } = client(() => json(201, { id: 'abc' }))
    await c.createDen('node/1', { kind: 'desktop', name: 'x' })
    const [url, init] = calls[0]
    expect(url).toBe('http://hub.test/api/v1/nodes/node%2F1/api/v1/dens')
    expect(init.method).toBe('POST')
    const headers = new Headers(init.headers)
    expect(headers.get('Authorization')).toBe('Bearer tok')
    expect(headers.get('Content-Type')).toBe('application/json')
    expect(JSON.parse(init.body as string)).toEqual({ kind: 'desktop', name: 'x' })
  })

  it('sends no Authorization header without a token', async () => {
    const { c, calls } = client(() => json(200, { name: 'r' }), null)
    await new RelayApi(c, 'http://hub.test').info()
    expect(new Headers(calls[0][1].headers).has('Authorization')).toBe(false)
  })

  it('returns undefined for 204 and an empty list for a null list', async () => {
    const { c } = client((url) => (url.includes('/dens?') || url.endsWith('/nodes') ? json(200, null) : new Response(null, { status: 204 })))
    await expect(c.deleteDen('n', 'b')).resolves.toBeUndefined()
    await expect(c.nodes()).resolves.toEqual([])
    await expect(c.allDens('a:b')).resolves.toEqual({ dens: [], errors: [] })
  })

  it('forgets a den only on a node with den_forget: an older node would delete it', async () => {
    const node = (features: string[]) => (url: string) =>
      url.endsWith('/node') ? json(200, { id: 'n', name: 'studio', version: '0.3.1', api_features: features }) : new Response(null, { status: 204 })
    const old = client(node(['jobs']))
    await expect(old.c.forgetDen('n', 'b')).rejects.toThrow('needs Knoll v0.3.2')
    expect(old.calls.map(([url]) => url)).toEqual(['http://hub.test/api/v1/nodes/n/api/v1/node'])
    const now = client(node(['den_forget']))
    await now.c.forgetDen('n', 'b')
    expect(now.calls[1][0]).toBe('http://hub.test/api/v1/nodes/n/api/v1/dens/b?forget=true')
    expect(now.calls[1][1].method).toBe('DELETE')
  })

  it('gives the raw response, the full URL and the auth headers', async () => {
    const { c, calls } = client(() => new Response('abc', { status: 206, headers: { 'X-Knoll-Mtime': 'm1' } }))
    const res = await c.response('GET', '/api/v1/x', { headers: { Range: 'bytes=0-2' }, timeoutMs: 0 })
    expect(res.status).toBe(206)
    expect(res.headers.get('X-Knoll-Mtime')).toBe('m1')
    expect(await res.text()).toBe('abc')
    expect(new Headers(calls[0][1].headers).get('Range')).toBe('bytes=0-2')
    expect(c.url('/api/v1/x')).toBe('http://hub.test/api/v1/x')
    expect(c.authHeaders()).toEqual({ Authorization: 'Bearer tok' })
  })

  it('lists engines of a node and posts engine actions', async () => {
    const { c, calls } = client((url) =>
      url.endsWith('/engines') ? json(200, null) : json(200, { id: 'builtin', status: 'installing', actions: [] }),
    )
    await expect(c.engines('n 1')).resolves.toEqual([])
    const e = await c.engineAction('n 1', 'builtin', { action: 'install', resources: { cpus: 2 } })
    expect(e.status).toBe('installing')
    expect(calls[0][0]).toBe('http://hub.test/api/v1/nodes/n%201/api/v1/engines')
    expect(calls[1][0]).toBe('http://hub.test/api/v1/nodes/n%201/api/v1/engines/builtin')
    expect(calls[1][1].method).toBe('POST')
    expect(JSON.parse(calls[1][1].body as string)).toEqual({ action: 'install', resources: { cpus: 2 } })
  })

  it('lists images of an engine, posts image actions, queues a prepare and drives jobs', async () => {
    const job = { id: 'j 1', kind: 'image_build', title: 'Build Desktop image', state: 'queued', actions: ['cancel'] }
    const { c, calls } = client((url, init) => {
      if (url.endsWith('/images') || url.includes('/images?')) return json(200, null)
      if (url.includes('/images/')) return json(200, { kind: 'desktop', status: 'queued', actions: ['cancel'] })
      if (url.endsWith('/prepare')) return json(202, { jobs: [job] })
      if (url.endsWith('/jobs')) return json(200, null)
      return json(200, { ...job, state: init.method === 'DELETE' ? 'canceled' : 'queued' })
    })
    await expect(c.images('n1')).resolves.toEqual([])
    await c.images('n1', 'builtin')
    await c.imageAction('n1', 'desktop', { action: 'prepare', engine: 'builtin', source: 'build' })
    await expect(c.prepare('n1', { engine: { id: 'docker', make_default: true }, images: ['desktop'] })).resolves.toEqual([job])
    await expect(c.jobs('n1')).resolves.toEqual([])
    await expect(c.cancelJob('n1', 'j 1')).resolves.toMatchObject({ state: 'canceled' })
    await expect(c.retryJob('n1', 'j 1')).resolves.toMatchObject({ state: 'queued' })
    expect(calls.map(([url, init]) => `${init.method} ${url.replace('http://hub.test/api/v1/nodes/n1/api/v1', '')}`)).toEqual([
      'GET /images',
      'GET /images?engine=builtin',
      'POST /images/desktop',
      'POST /prepare',
      'GET /jobs',
      'DELETE /jobs/j%201',
      'POST /jobs/j%201/retry',
    ])
    expect(JSON.parse(calls[2][1].body as string)).toEqual({ action: 'prepare', engine: 'builtin', source: 'build' })
  })

  it('keeps the detail, kind and engine of an error', async () => {
    const { c } = client(() =>
      json(409, {
        error: { code: 'conflict', message: 'the desktop image is not prepared', detail: 'image_missing', kind: 'desktop', engine: 'docker' },
      }),
    )
    const err = await caught(c.createDen('n1', { kind: 'desktop' }))
    expect(err).toMatchObject({ code: 'conflict', detail: 'image_missing', kind: 'desktop', engine: 'docker' })
    expect(imageMissing(err)).toEqual({ kind: 'desktop', engine: 'docker' })
    expect(imageMissing(new ApiError(409, 'conflict', 'x'))).toBeNull()
  })

  it('reports "no runtime" 503 from den calls as unavailable with the server text', async () => {
    const { c } = client(() =>
      json(503, { error: { code: 'unavailable', message: 'No runtime on this node. Set one up in Runtimes.' } }),
    )
    const err = await caught(c.den('n1', 'b1'))
    expect(err).toMatchObject({ status: 503, code: 'unavailable', message: 'No runtime on this node. Set one up in Runtimes.' })
  })

  it('builds WebSocket URLs with the token in the query', () => {
    const c = new ApiClient({ baseUrl: 'https://relay.test', getToken: () => 'a&b' })
    const url = new URL(c.wsUrl('n1', 'b1', 'terminal', { cols: 80, rows: 24 }))
    expect(url.protocol).toBe('wss:')
    expect(url.pathname).toBe('/api/v1/nodes/n1/api/v1/dens/b1/terminal')
    expect(url.searchParams.get('cols')).toBe('80')
    expect(url.searchParams.get('token')).toBe('a&b')
    const local = new ApiClient({ baseUrl: 'http://127.0.0.1:7777', getToken: () => null })
    expect(local.wsUrl('n', 'b', 'vnc')).toBe('ws://127.0.0.1:7777/api/v1/nodes/n/api/v1/dens/b/vnc')
  })

  it('sends the current team as X-Knoll-Team and ?team= on WebSockets', async () => {
    const calls: [string, RequestInit][] = []
    const c = new ApiClient({
      baseUrl: 'https://relay.test',
      getToken: () => 's',
      getTeam: () => 't-acme',
      fetch: (async (url: string, init: RequestInit) => {
        calls.push([url, init])
        return json(200, [])
      }) as unknown as typeof fetch,
    })
    await c.nodes()
    expect(new Headers(calls[0][1].headers).get('X-Knoll-Team')).toBe('t-acme')
    expect(new URL(c.wsUrl('n1', 'b1', 'vnc')).searchParams.get('team')).toBe('t-acme')
  })
})

describe('RelayApi', () => {
  it('goes through the profile proxy of a local hub, with the team header on node calls', async () => {
    const { c, calls, onUnauthorized } = client(() => json(401, { error: { code: 'unauthorized', message: 'expired' } }))
    const relay = new RelayApi(c, 'https://relay.example.org', 'me@x@relay.example.org')
    await caught(relay.updateNode('t1', 'n 1', { tags: ['gpu'] }))
    const [url, init] = calls[0]
    expect(url).toBe('http://hub.test/api/v1/profiles/me%40x%40relay.example.org/relay/api/v1/nodes/n%201')
    expect(init.method).toBe('PATCH')
    expect(new Headers(init.headers).get('X-Knoll-Team')).toBe('t1')
    expect(JSON.parse(init.body as string)).toEqual({ tags: ['gpu'] })
    // A dead profile session must not reset the local UI.
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('calls the relay directly in the relay context', async () => {
    const { c, calls } = client(() => json(200, { url: 'https://checkout.stripe.test/x' }))
    const relay = new RelayApi(c, 'https://relay.test/')
    expect(relay.relayUrl).toBe('https://relay.test')
    await relay.checkout('t/1', 3)
    expect(calls[0][0]).toBe('http://hub.test/api/v1/teams/t%2F1/billing/checkout')
    expect(JSON.parse(calls[0][1].body as string)).toEqual({ seats: 3 })
  })
})
