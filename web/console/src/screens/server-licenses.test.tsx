import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { EpochContext, Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { SourceLicence, servedRow } from './Catalogue'
import { Licenses, removedEntry } from './Licenses'
import { ServerLicenses, serverLicensePath } from './ServerLists'

// Spec 0053 phase 5b-3: the server rows. A tenant's Licences list its own row and the server row of an
// entry side by side, mark the server's and offer no change of it; the server's Licences list them by
// package type, make one public and remove one with its "s<N>" ETag on the server's routes, the entry
// named as the server's routes name it (spec 0053 phase 5b-5: upstream:<name>, a removed one's
// upstream-id:<id>).

beforeAll(() => {
  // jsdom has no modal dialogs: open and close as the attribute
  const proto = HTMLDialogElement.prototype as { showModal?: () => void; close: () => void }
  proto.showModal ??= function (this: HTMLDialogElement) {
    this.setAttribute('open', '')
  }
  proto.close = function (this: HTMLDialogElement) {
    this.removeAttribute('open')
  }
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const licence = (entry: string, level: 'tenant' | 'server', upstream?: string) => ({ name: 'tresor', entry, id: 'lic-1', issuer: 'https://issuer.example',
  holder_id: 'org-1', plan: 'pro', issued_at: '2026-12-01T00:00:00Z', expires_at: '2027-12-01T00:00:00Z', grace_until: '2027-12-08T00:00:00Z',
  key: 'sha256:aa', source: level === 'server' ? 'upstream' : 'import', upstream, visibility: 'private', level, status: 'valid',
  etag: level === 'server' ? '"s3"' : '"v3"' })

type Call = { method: string; path: string; ifMatch: string | null }

function api(answers: Record<string, unknown>) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname + u.search, ifMatch: new Headers(init?.headers).get('If-Match') }
    calls.push(c)
    if (c.method !== 'GET') return json({})
    const a = answers[u.pathname.replace('/api/v1', '')]
    return a === undefined ? json({}, 404) : json(a)
  }))
  return calls
}

describe("a tenant's licences of a package type (spec 0053 phase 5c-9)", () => {
  it('reads the licences and the licence keys of the type chosen, and changes and imports by it', async () => {
    const calls = api({ '/tenants/acme/licenses': { licenses: [licence('upstream:enterest', 'tenant')] }, '/tenants/acme/license-keys': { names: [] } })
    const typed = { ...licence('tenant:acme', 'tenant'), name: 'pg', package_type: 'adbc_driver' }
    vi.stubGlobal('fetch', ((f: typeof fetch) => vi.fn(async (input: string, init?: RequestInit) => {
      const u = new URL(input)
      if (u.searchParams.get('type') === 'adbc_driver' && (init?.method ?? 'GET') === 'GET') {
        calls.push({ method: 'GET', path: u.pathname + u.search, ifMatch: null })
        return json(u.pathname.endsWith('/licenses') ? { licenses: [typed] } : { names: [] })
      }
      return f(input, init)
    }))(fetch))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <Licenses />
        </TenantContext.Provider>
      </MemoryRouter>)
    await screen.findByRole('button', { name: 'tresor' })
    expect(calls.map((c) => c.path)).toEqual(['/api/v1/tenants/acme/licenses', '/api/v1/tenants/acme/license-keys'])
    fireEvent.change(screen.getByLabelText('Package type'), { target: { value: ' adbc_driver ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    const pg = (await screen.findByRole('button', { name: 'pg' })).closest('tr')!
    expect(screen.queryByRole('button', { name: 'tresor' })).toBeNull()
    expect(calls.slice(2).map((c) => c.path)).toEqual(['/api/v1/tenants/acme/licenses?type=adbc_driver', '/api/v1/tenants/acme/license-keys?type=adbc_driver'])
    expect(screen.getByRole('heading', { name: 'Licences of adbc_driver' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Import a licence of adbc_driver' })).toBeTruthy()
    // its changes name the type
    fireEvent.click(within(pg).getByRole('button', { name: 'pg' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Make public' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Make public' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({
      path: '/api/v1/tenants/acme/licenses/pg/public?source=tenant%3Aacme&type=adbc_driver', ifMatch: '"v3"' }))
  })
})

describe("a tenant's licences of a package type, read by type (spec 0053 phase 5c-9, the coordinator's review)", () => {
  function page() {
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <Licenses />
        </TenantContext.Provider>
      </MemoryRouter>)
  }
  const show = (type: string) => {
    fireEvent.change(screen.getByLabelText('Package type'), { target: { value: type } })
    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
  }

  it("shows no other type's rows, keys or import while the type chosen is read", async () => {
    const pending: ((r: Response) => void)[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const u = new URL(input)
      if (u.searchParams.get('type') === 'adbc_driver') return new Promise<Response>((r) => { pending.push(r) })
      return json(u.pathname.endsWith('/licenses') ? { licenses: [licence('upstream:enterest', 'tenant')] } : { names: [] })
    }))
    page()
    await screen.findByRole('button', { name: 'tresor' })
    expect(screen.getByRole('heading', { name: 'Import a licence' })).toBeTruthy()
    show('adbc_driver')
    await waitFor(() => expect(pending).toHaveLength(2))
    expect(screen.queryByRole('button', { name: 'tresor' })).toBeNull()
    expect(screen.queryByRole('heading', { name: /^Import a licence/ })).toBeNull()
    expect(screen.getByText(/Loading/)).toBeTruthy()
    expect(screen.getByLabelText('Package type')).toBeTruthy() // the choice stays
    pending[0](json({ licenses: [] }))
    expect(await screen.findByText('No licences.')).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Import a licence of adbc_driver' })).toBeTruthy()
    // the keys of the type still read: the keys card waits, never the default type's
    expect(screen.queryByText('No live build declares a licence key.')).toBeNull()
    pending[1](json({ names: [] }))
    expect(await screen.findByText('No live build declares a licence key.')).toBeTruthy()
  })

  // the coordinator's post-PR review: a failure stays the read's, so a new sign-in reads it again; the
  // licence keys' failure is said by the keys' card and by the import's entries
  it('reads a failed list again after a new sign-in', async () => {
    let ok = false
    let reads = 0
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const u = new URL(input)
      if (u.pathname.endsWith('/licenses')) {
        reads++
        return ok ? json({ licenses: [licence('upstream:enterest', 'tenant')] }) : json({ status: 503, title: 'Service Unavailable', detail: 'away' }, 503)
      }
      return json({ names: [] })
    }))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    const at = (epoch: number) => (
      <EpochContext.Provider value={epoch}>
        <MemoryRouter>
          <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
            <Licenses />
          </TenantContext.Provider>
        </MemoryRouter>
      </EpochContext.Provider>)
    const { rerender } = render(at(0))
    expect(await screen.findByText('away')).toBeTruthy()
    ok = true
    rerender(at(1))
    expect(await screen.findByRole('button', { name: 'tresor' })).toBeTruthy()
    expect(reads).toBe(2)
  })

  it("says the licence keys' failure in the keys' card and in the import's entries", async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const u = new URL(input)
      return u.pathname.endsWith('/licenses') ? json({ licenses: [] }) : json({ status: 500, title: 'Internal Server Error', detail: 'the keys are away' }, 500)
    }))
    page()
    const keysCard = (await screen.findByRole('heading', { name: 'Licence keys' })).closest('section')!
    expect(await within(keysCard).findByText('the keys are away')).toBeTruthy()
    const b64 = (x: string) => btoa(x).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
    const token = `${b64('{"alg":"RS256","kid":"sha256:aa"}')}.${b64('{"ext":"tresor","plan":"pro"}')}.sig`
    const file = Object.assign(new File([token], 'tresor.lic'), { text: async () => token })
    fireEvent.change(screen.getByLabelText('licence file'), { target: { files: [file] } })
    const importCard = (await screen.findByRole('heading', { name: 'Import a licence' })).closest('section')!
    await within(importCard).findByText(/plan pro/)
    expect(within(importCard).getByText('the keys are away')).toBeTruthy()
  })

  it('keeps the type choice when the read of a type fails, and reads another', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const u = new URL(input)
      if (u.searchParams.get('type') === 'nope') return json({ status: 400, title: 'Invalid', detail: 'type is a package type this server knows (duckdb_extension)' }, 400)
      return json(u.pathname.endsWith('/licenses') ? { licenses: [licence('upstream:enterest', 'tenant')] } : { names: [] })
    }))
    page()
    await screen.findByRole('button', { name: 'tresor' })
    show('nope')
    expect(await screen.findByText('type is a package type this server knows (duckdb_extension)')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'tresor' })).toBeNull()
    show('')
    expect(await screen.findByRole('button', { name: 'tresor' })).toBeTruthy()
    expect(screen.queryByText(/a package type this server knows/)).toBeNull()
  })
})

describe('server licence rows', () => {
  it("a tenant's view lists its own row and the server's of an entry, and offers no change of the server's", async () => {
    api({ '/tenants/acme/licenses': { licenses: [licence('upstream:enterest', 'tenant'), licence('upstream:enterest', 'server', 'enterest')] },
      '/tenants/acme/license-keys': { names: [] } })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <Licenses />
        </TenantContext.Provider>
      </MemoryRouter>)
    const rows = (await screen.findAllByRole('button', { name: 'tresor' })).map((b) => b.closest('tr')!)
    expect(screen.getByText(/a licence imported here wins in its entry while it counts/)).toBeTruthy()
    expect(rows).toHaveLength(2)
    expect(within(rows[0]).queryByText('server')).toBeNull()
    expect(within(rows[1]).getByText('server')).toBeTruthy()
    fireEvent.click(within(rows[1]).getByRole('button', { name: 'tresor' }))
    expect(await screen.findByText(/A server row: every tenant whose channel serves tresor from this entry serves it, unless the tenant's own/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Remove…' })).toBeNull()
    expect(screen.queryByRole('button', { name: /^Make (public|private)$/ })).toBeNull()
    // its own row: changed by its administrators
    fireEvent.click(within(rows[0]).getByRole('button', { name: 'tresor' }))
    expect(await screen.findByRole('button', { name: 'Remove…' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Remove…' }))
    expect(within(screen.getByRole('dialog')).getByText(/which is then served where it counts/)).toBeTruthy()
  })

  it("the server's view lists them, makes one public and removes one on the server's routes", async () => {
    const entry = 'upstream:enterest'
    const calls = api({ '/licenses': { licenses: [licence(entry, 'server', 'enterest')] } })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })
    render(<MemoryRouter><ServerLicenses client={client} /></MemoryRouter>)
    expect(await screen.findByText(entry)).toBeTruthy()
    expect(screen.getByText(/A tenant's own licence of the entry wins there while it counts/)).toBeTruthy()
    expect(screen.getByText('upstream enterest')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Make public' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Make public' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST')).toHaveLength(1))
    const q = `?${new URLSearchParams({ source: entry })}`
    expect(calls.find((c) => c.method === 'POST')).toEqual({ method: 'POST', path: `/api/v1/licenses/tresor/public${q}`, ifMatch: '"s3"' })
    fireEvent.click(await screen.findByRole('button', { name: 'Remove…' }))
    expect(within(screen.getByRole('dialog')).getByText(new RegExp(`in ${entry}`))).toBeTruthy()
    expect(within(screen.getByRole('dialog')).getByText(/unless a licence of its own in the entry counts there/)).toBeTruthy()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1))
    expect(calls.find((c) => c.method === 'DELETE')).toEqual({ method: 'DELETE', path: `/api/v1/licenses/tresor${q}`, ifMatch: '"s3"' })
    // another package type's rows: the list by ?type=, a write naming it
    fireEvent.change(screen.getByLabelText('Package type'), { target: { value: 'adbc_driver' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'GET' && c.path === '/api/v1/licenses?type=adbc_driver')).toBe(true))
    expect(serverLicensePath({ name: 'odbc', entry, package_type: 'adbc_driver' }, 'private'))
      .toBe(`/licenses/odbc/private?${new URLSearchParams({ source: entry, type: 'adbc_driver' })}`)
  })

  it("a removed upstream's server row names it, unlinked", async () => {
    expect(removedEntry('upstream-id:0190')).toBe(true)
    expect(removedEntry('upstream:enterest')).toBe(false)
    api({ '/tenants/acme/licenses': { licenses: [licence('upstream-id:0190', 'server', 'enterest')] },
      '/tenants/acme/license-keys': { names: [] } })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <Licenses />
        </TenantContext.Provider>
      </MemoryRouter>)
    fireEvent.click(await screen.findByRole('button', { name: 'tresor' }))
    expect(await screen.findByText('(removed)', { exact: false })).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'enterest' })).toBeNull()
  })

  it("an entry's licence on its page: both rows, the server's marked, the one served", async () => {
    // the served one: the first valid or in grace whose key the entry's live keys hold
    const own = { status: 'valid', key: 'sha256:own' }
    const srv = { status: 'valid', key: 'sha256:aa' }
    expect(servedRow([own, srv], ['sha256:aa'])).toBe(srv)
    expect(servedRow([own, srv], ['sha256:own', 'sha256:aa'])).toBe(own)
    expect(servedRow([{ ...own, status: 'expired' }, srv], ['sha256:own', 'sha256:aa'])).toBe(srv)
    expect(servedRow([own, srv], undefined)).toBeUndefined()
    api({ '/tenants/acme/licenses': { licenses: [{ ...licence('upstream:enterest', 'tenant'), key: 'sha256:own', plan: 'own' },
      { ...licence('upstream:enterest', 'server', 'enterest'), plan: 'relayed' }] },
      '/tenants/acme/license-keys/tresor': { names: [{ name: 'tresor', keys: [{ kid: 'sha256:aa', sources: [{ builds: 1 }] }] }] } })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <SourceLicence source="upstream:enterest" name="tresor" />
        </TenantContext.Provider>
      </MemoryRouter>)
    const own2 = (await screen.findByText('own')).closest('li')!
    const relayed = screen.getByText('relayed').closest('li')!
    expect(within(own2).queryByText('server')).toBeNull()
    expect(within(own2).queryByText('served')).toBeNull()
    expect(within(relayed).getByText('server')).toBeTruthy()
    expect(await within(relayed).findByText('served')).toBeTruthy()
  })
})
