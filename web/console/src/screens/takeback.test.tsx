import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { CatalogueNamePage, type TakeBackRow } from './Catalogue'

// Spec 0053 phase 5b-1: a version of the tenant's own source taken back on its entry's page by the
// tenant's administrators; the taken-back mark with its reason for every source, from the build
// answers; the tenant's own take-backs' rows page by page; only a server administrator lifts.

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

type Call = { method: string; path: string; search: string; body?: unknown }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const build = (id: string, reason?: string) => ({ id, platform: 'linux_amd64', slot: 'v2.0.0', abi: 'CPP', body_hash: `${id}hash`,
  visibility: 'private', origin: 'publish', checked: true, created_at: '2026-12-01T00:00:00Z', placed: [],
  ...(reason === undefined ? { state: 'available' } : { state: 'withdrawn', withdrawn_at: '2026-12-09T00:00:00Z', withdrawn_reason: reason }) })

// who took a row back, as the API answers a tenant: its own principal's name, a server administrator's
// (or the CLI's) masked as "server"
const row = (id: string, version: string, platform: string, reason: string, by = 'acme/kc|tom'): TakeBackRow => ({ id, source: 'tenant:acme',
  name: 'maps', version, platform, body_hash: platform ? 'h' : '', by, reason, taken_at: '2026-12-09T00:00:00Z' })

// tenant:acme's maps: 1.2 available, 1.1 taken back by the tenant, 1.0 by the server; upstream:ci's
// maps 0.9 taken back. The tenant's own take-backs come in two pages.
function api(channels: { name: string; kind: string }[] = [], answers: Record<string, Response | Promise<Response>> = {}) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname.replace('/api/v1/tenants/acme', ''), search: u.search,
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined }
    calls.push(c)
    if (c.method !== 'GET') return json({})
    if (c.path in answers) return answers[c.path]
    if (c.path === '/catalogue/sources') {
      return json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true }, { source: 'upstream:ci', kind: 'upstream', name: 'ci' }] })
    }
    if (c.path === '/catalogue') {
      return json({ entries: [
        { source: 'tenant:acme', name: 'maps', versions: ['1.2', '1.1', '1.0'], rules: {}, withdrawn: ['1.1', '1.0'] },
        { source: 'upstream:ci', name: 'maps', versions: ['0.9'], rules: {}, withdrawn: ['0.9'] },
        { source: 'upstream-id:u1', name: 'maps', versions: ['0.8'], rules: {} },
      ] })
    }
    if (c.path === '/channels') return json({ channels })
    if (c.path === '/catalogue/tenant:acme/extensions/maps') {
      return json({ source: 'tenant:acme', name: 'maps', versions: [
        { version: '1.2', builds: [build('b12')] },
        { version: '1.1', builds: [build('b11', 'CVE-2026-0001')] },
        { version: '1.0', builds: [build('b10', 'a court order')] },
      ] })
    }
    if (c.path === '/catalogue/upstream:ci/extensions/maps') return json({ source: 'upstream:ci', name: 'maps', versions: [{ version: '0.9', builds: [build('b09', 'its key leaked')] }] })
    // spec 0053 phase 5c-1: a removed upstream's entry, named by its id, has a page
    if (c.path === '/catalogue/upstream-id:u1/extensions/maps') return json({ source: 'upstream-id:u1', name: 'maps', versions: [{ version: '0.8', builds: [build('b08')] }] })
    if (c.path === '/catalogue/take-backs') {
      return new URLSearchParams(c.search).get('cursor') === 'p2'
        ? json({ take_backs: [row('r3', '1.0', '', 'a court order', 'server'), row('r4', '1.0', 'linux_amd64', 'a court order', 'server')] })
        : json({ take_backs: [row('r1', '1.1', '', 'CVE-2026-0001'), row('r2', '1.1', 'linux_amd64', 'CVE-2026-0001')], next: 'p2' })
    }
    if (c.path === '/licenses') return json({ licenses: [] })
    return json({}, 404)
  }))
  return calls
}

function page(perms: Perms) {
  // the server's view of a tenant reads with the server scope's client (spec 0015: its prefix /)
  const client = new Client({ base: 'https://k.example/api/v1', prefix: perms.server ? '/' : '/tenants/', getToken: async () => 'tok' })
  render(
    <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>
        <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
      </TenantContext.Provider>
    </MemoryRouter>)
}

const admin = new Perms(false, [{ principal: 'p', verbs: ['admin'] }])
const group = (name: string) => screen.findByRole('group', { name })

describe("a tenant's take-backs", () => {
  it('shows every source\'s mark with its reason, offers Take back… on its own source only, and no Lift…', async () => {
    const calls = api()
    page(admin)
    expect(within(await group('tenant:acme 1.2 actions')).getByRole('button', { name: 'Take back…' })).toBeTruthy()
    expect(within(await group('tenant:acme 1.1 actions')).queryByRole('button')).toBeNull()
    expect(within(await group('tenant:acme 1.0 actions')).queryByRole('button')).toBeNull()
    expect(within(await group('upstream:ci 0.9 actions')).queryByRole('button')).toBeNull()
    expect(screen.queryByRole('button', { name: /Lift/ })).toBeNull()
    // the reason with the mark, for the tenant's own source and for another's (from the build answers)
    for (const reason of ['CVE-2026-0001', 'a court order', 'its key leaked']) {
      const mark = (await screen.findAllByText(reason)).map((e) => e.closest('p')).find((p) => p?.textContent?.startsWith('Taken back'))
      expect(mark?.textContent).toContain('a server administrator lifts it')
    }
    expect(screen.getAllByText('taken back').length).toBeGreaterThan(0)
    expect(screen.queryByText(/revoked|withdrawn/i)).toBeNull()
    // the tenant's own take-backs, read once, for its own source and the name only, who took them back shown
    const rows = (await screen.findByRole('heading', { name: 'Take-backs' })).closest('section')!
    expect(within(rows).getAllByText('acme/kc|tom')).toHaveLength(2)
    const reads = calls.filter((c) => c.path === '/catalogue/take-backs')
    expect(reads).toHaveLength(1)
    expect(Object.fromEntries(new URLSearchParams(reads[0].search))).toEqual({ name: 'maps', limit: '50' })
    expect(calls.some((c) => c.method !== 'GET')).toBe(false)
  })

  it("pages the tenant's own take-backs by the API's cursor", async () => {
    const calls = api()
    page(admin)
    const rows = () => within((screen.getByRole('heading', { name: 'Take-backs' })).closest('section')!)
    await screen.findByRole('heading', { name: 'Take-backs' })
    expect(rows().getByText('the version: no build of it arrives')).toBeTruthy()
    expect(rows().getAllByText('1.1')).toHaveLength(2)
    fireEvent.click(rows().getByRole('button', { name: 'Next page' }))
    await waitFor(() => expect(calls.filter((c) => c.path === '/catalogue/take-backs').at(-1)?.search).toBe('?name=maps&limit=50&cursor=p2'))
    await waitFor(() => expect(rows().getAllByText('1.0')).toHaveLength(2))
    expect(rows().queryByText('1.1')).toBeNull()
    // the server's rows show who took them back as the API masks it
    expect(rows().getAllByText('server')).toHaveLength(2)
    expect(rows().queryByText('acme/kc|tom')).toBeNull()
    expect((rows().getByRole('button', { name: 'Next page' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(rows().getByRole('button', { name: 'Previous page' }))
    await waitFor(() => expect(calls.filter((c) => c.path === '/catalogue/take-backs').at(-1)?.search).toBe('?name=maps&limit=50'))
  })

  it("takes back a version with a reason on the tenant's route, and says a server administrator lifts it", async () => {
    const calls = api()
    page(admin)
    fireEvent.click(within(await group('tenant:acme 1.2 actions')).getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('Only a server administrator lifts a take-back.')).toBeTruthy()
    const confirm = dialog.getByRole('button', { name: 'Take back' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true) // a reason is asked for
    fireEvent.change(dialog.getByLabelText(/Reason/), { target: { value: ' CVE-2026-0002 ' } })
    fireEvent.click(confirm)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/catalogue/extensions/maps/versions/1.2/take-back',
      search: '', body: { reason: 'CVE-2026-0002' } }))
    expect(calls.some((c) => c.method === 'DELETE' || c.path.endsWith('/withdraw'))).toBe(false)
  })

  // spec 0053 phase 5c-1 (the coordinator's review): a server administrator purges a removed source's
  // build (a deleted tenant's, a removed upstream's) on the server's route, from the server's view of a
  // tenant; a live source's build of another is not offered; a removed source's versions are placed
  // nowhere, a live one's are
  it("lets a server administrator purge a removed source's build, on the server's route", async () => {
    const calls = api([{ name: 'prod', kind: 'signed' }])
    page(new Perms(true, []))
    expect(within(await group('tenant:acme 1.2 actions')).getByRole('button', { name: 'Place…' })).toBeTruthy()
    const removed = (await group('upstream-id:u1 0.8 actions')).closest('section') as HTMLElement
    expect(within(removed).queryByRole('button', { name: 'Place…' })).toBeNull()
    const live = (await group('upstream:ci 0.9 actions')).closest('section') as HTMLElement
    expect(within(live).queryByRole('button', { name: 'Purge…' })).toBeNull()
    fireEvent.click(within(removed).getByRole('button', { name: 'Purge…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText(/kista admin catalogue purge b08 -drop-releases/)).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: 'Purge' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/api/v1/catalogue/builds/b08' }))
  })

  // spec 0053 phase 5c-3 (the coordinator's review): a channel's administrator reads the catalogue
  // without the home's reads; the page reads the sources list itself, so a source the list says removed
  // (a deleted tenant's, which no form tells) offers no Place…, and nothing is offered while it is read
  it('reads the sources list for a channel\'s administrator, and offers no Place… on a source it says removed', async () => {
    let answer: (r: Response) => void = () => {}
    const listed = new Promise<Response>((r) => { answer = r })
    const calls = api([{ name: 'prod', kind: 'signed' }], {
      '/catalogue': json({ entries: [{ source: 'tenant:acme', name: 'maps', versions: ['1.2'], rules: { prod: 'manual' } },
        { source: 'tenant:gone', name: 'maps', versions: ['0.7'], rules: {} }] }),
      '/catalogue/tenant:gone/extensions/maps': json({ source: 'tenant:gone', name: 'maps', versions: [{ version: '0.7', builds: [build('b07')] }] }),
      '/catalogue/sources': listed,
    })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin', 'promote'], channel: 'prod' }]))
    const own = await group('tenant:acme 1.2 actions')
    const gone = await group('tenant:gone 0.7 actions')
    expect(within(own).queryByRole('button', { name: 'Place…' })).toBeNull() // the list unknown yet
    answer(json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true }, { source: 'tenant:gone', kind: 'tenant', name: 'gone', removed: true }] }))
    await waitFor(() => expect(within(own).getByRole('button', { name: 'Place…' })).toBeTruthy())
    expect(within(gone).queryByRole('button', { name: 'Place…' })).toBeNull()
    expect(await screen.findByText('gone (removed)')).toBeTruthy()
    expect(calls.filter((c) => c.path === '/catalogue/sources')).toHaveLength(1)
    expect(screen.queryByRole('button', { name: /Purge|Take back|Edit/ })).toBeNull()
  })

  it("offers an extension's administrator nothing, and reads no take-backs for it", async () => {
    const calls = api()
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], extension: 'maps' }]))
    expect(within(await group('tenant:acme 1.2 actions')).queryByRole('button')).toBeNull()
    expect(within(await group('tenant:acme 1.1 actions')).queryByRole('button')).toBeNull()
    expect((await screen.findAllByText('CVE-2026-0001')).length).toBe(1) // the mark's reason still shows
    expect(screen.queryByRole('heading', { name: 'Take-backs' })).toBeNull()
    expect(calls.some((c) => c.path === '/catalogue/take-backs')).toBe(false)
  })
})
