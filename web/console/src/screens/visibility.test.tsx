import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { CatalogueNamePage, documentsPath, shownWords } from './Catalogue'

// Spec 0053 phase 5c-9 (P43): on an entry's page, a source not the tenant's own says whether its
// documents are shown in this tenant (its row: GET …/documents/{source}/extensions/{ext}, 200 or 404),
// and a server administrator shows them (PUT) and hides them (DELETE); the tenant's own source's are
// always its own to see, and a caller who reads no row (a channel's administrator) is shown nothing.

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

type Call = { method: string; path: string; search: string }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const build = (id: string) => ({ id, platform: 'linux_amd64', slot: 'v2.0.0', abi: 'CPP', body_hash: `${id}hash`, visibility: 'private',
  origin: 'publish', checked: true, created_at: '2026-12-01T00:00:00Z', placed: [], state: 'available' })

const row = { source: 'tenant:beta', name: 'maps', set_by: 'role:ops|kista-admin', set_at: '2026-12-11T10:00:00Z' }

// maps from the tenant's own source, another tenant's (beta) and an upstream (ci); beta's row kept as
// the server keeps it, shown or not
function api(shown: { beta: boolean }, answers: Record<string, () => Response> = {}) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname.replace('/api/v1/tenants/acme', ''), search: u.search }
    calls.push(c)
    if (c.path in answers) return answers[c.path]()
    if (c.path === '/documents/tenant:beta/extensions/maps') {
      if (c.method === 'PUT') {
        shown.beta = true
        return json(row, 201)
      }
      if (c.method === 'DELETE') {
        shown.beta = false
        return new Response(null, { status: 204 })
      }
      return shown.beta ? json(row) : json({ status: 404, title: 'Not Found' }, 404)
    }
    if (c.path === '/catalogue/sources') {
      return json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true }, { source: 'tenant:beta', kind: 'tenant', name: 'beta' },
        { source: 'upstream:ci', kind: 'upstream', name: 'ci' }] })
    }
    if (c.path === '/catalogue') {
      return json({ entries: ['tenant:acme', 'tenant:beta', 'upstream:ci'].map((source) => ({ source, name: 'maps', versions: ['1.0'], rules: {} })) })
    }
    const entry = /^\/catalogue\/([^/]+)\/extensions\/maps$/.exec(c.path)
    if (entry) return json({ source: entry[1], name: 'maps', versions: [{ version: '1.0', builds: [build(entry[1])] }] })
    if (c.path === '/channels') return json({ channels: [] })
    if (c.path === '/licenses') return json({ licenses: [] })
    return json({ status: 404, title: 'Not Found' }, 404)
  }))
  return calls
}

function page(perms: Perms) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: perms.server ? '/' : '/tenants/', getToken: async () => 'tok' })
  render(
    <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>
        <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
      </TenantContext.Provider>
    </MemoryRouter>)
}

const documents = (source: string) => screen.findByRole('group', { name: `${source}'s documents` })
const reads = (calls: Call[], source: string) => calls.filter((c) => c.method === 'GET' && c.path === `/documents/${source}/extensions/maps`)

describe("an entry's documents, shown in a tenant", () => {
  it('words the state', () => {
    expect(shownWords('acme', undefined)).toBe('Reading whether its documents are shown here…')
    expect(shownWords('acme', null)).toBe("Its documents are not shown in acme: a tenant sees another source's documents once a server administrator shows them to it.")
    expect(shownWords('acme', row)).toMatch(/^Its documents are shown in acme: set by role:ops\|kista-admin, .+\.$/)
    expect(documentsPath('/tenants/acme', 'upstream-id:u1', 'a b')).toBe('/tenants/acme/documents/upstream-id:u1/extensions/a%20b')
  })

  it("lets a server administrator show another source's documents and hide them, the focus on what it did", async () => {
    const calls = api({ beta: false })
    page(new Perms(true))
    const beta = await documents('tenant:beta')
    const status = within(beta).getByRole('status')
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', null)))
    expect(within(await documents('upstream:ci')).getByRole('status').textContent).toBeTruthy()
    // the tenant's own source: none, nothing read
    await screen.findByRole('group', { name: 'tenant:acme 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:acme's documents" })).toBeNull()
    expect(reads(calls, 'tenant:acme')).toHaveLength(0)

    fireEvent.click(within(beta).getByRole('button', { name: 'Show its documents' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/documents/tenant:beta/extensions/maps', search: '' }))
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', row)))
    expect(document.activeElement).toBe(status)
    expect(within(beta).queryByRole('button', { name: 'Show its documents' })).toBeNull()
    // the other source's state is its own
    expect(within(await documents('upstream:ci')).getByRole('button', { name: 'Show its documents' })).toBeTruthy()

    fireEvent.click(within(beta).getByRole('button', { name: 'Hide its documents' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/documents/tenant:beta/extensions/maps' }))
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', null)))
    expect(document.activeElement).toBe(status)
    expect(reads(calls, 'tenant:beta').length).toBe(3) // read at first, and after each change
  })

  it("tells a tenant's administrator the state, with no switch", async () => {
    const calls = api({ beta: true })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'] }]))
    const beta = await documents('tenant:beta')
    await waitFor(() => expect(within(beta).getByRole('status').textContent).toBe(shownWords('acme', row)))
    expect(within(beta).queryByRole('button')).toBeNull()
    expect(reads(calls, 'tenant:beta')[0].path).toBe('/documents/tenant:beta/extensions/maps')
    expect(calls.some((c) => c.method !== 'GET')).toBe(false)
  })

  it("shows a read that failed, and a refused change without moving the focus", async () => {
    const calls = api({ beta: false }, {
      '/documents/upstream:ci/extensions/maps': () => json({ status: 500, title: 'Internal Server Error', detail: 'the store is away' }, 500),
    })
    page(new Perms(true))
    const ci = await documents('upstream:ci')
    await waitFor(() => expect(within(ci).getByRole('status').textContent).toBe('Whether its documents are shown here could not be read: the store is away'))
    expect(within(ci).queryByRole('button')).toBeNull() // nothing to switch while the state is unknown
    // a change the server refuses: said in the group, the state as it was, the focus left
    const beta = await documents('tenant:beta')
    const show = await within(beta).findByRole('button', { name: 'Show its documents' })
    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
      calls.push({ method: init?.method ?? 'GET', path: new URL(input).pathname, search: '' })
      return init?.method === 'PUT' ? json({ status: 404, title: 'Not Found', detail: 'no such tenant' }, 404)
        : json({ status: 404, title: 'Not Found' }, 404)
    }))
    show.focus()
    fireEvent.click(show)
    expect(await within(beta).findByText('no such tenant')).toBeTruthy()
    expect(within(beta).getByRole('status').textContent).toBe(shownWords('acme', null))
    expect(document.activeElement).not.toBe(within(beta).getByRole('status'))
  })

  it("reads no row for a channel's administrator, who reads none", async () => {
    const calls = api({ beta: true })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }]))
    await screen.findByRole('group', { name: 'tenant:beta 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:beta's documents" })).toBeNull()
    expect(calls.some((c) => c.path.startsWith('/documents/'))).toBe(false)
  })

  it("tells an auditor who administers a channel the state, the tenant's own source left out", async () => {
    const calls = api({ beta: false })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }], true))
    await documents('tenant:beta')
    await screen.findByRole('group', { name: 'tenant:acme 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:acme's documents" })).toBeNull()
    expect(calls.some((c) => c.path === '/documents/tenant:acme/extensions/maps')).toBe(false)
  })
})
