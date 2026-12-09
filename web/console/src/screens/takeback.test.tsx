import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { CatalogueNamePage, type TakeBackRow } from './Catalogue'

// Spec 0053 phase 5b-1: a version of the tenant's own source taken back and lifted on its entry's
// page by the tenant's administrators, the taken-back mark with its reason; another source's
// take-back only shown.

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

const build = (id: string, state: 'available' | 'withdrawn') => ({ id, platform: 'linux_amd64', slot: 'v2.0.0', abi: 'CPP', body_hash: `${id}hash`,
  visibility: 'private', origin: 'publish', checked: true, created_at: '2026-12-01T00:00:00Z', state, placed: [],
  ...(state === 'withdrawn' ? { withdrawn_at: '2026-12-09T00:00:00Z' } : {}) })

const row = (version: string, platform: string, writtenBy: 'source' | 'server', reason: string): TakeBackRow => ({ id: `${version}/${platform}`,
  source: 'tenant:acme', name: 'maps', version, platform, body_hash: platform ? 'h' : '', by: 'acme/kc|tom', written_by: writtenBy, reason,
  taken_at: '2026-12-09T00:00:00Z' })

// tenant:acme's maps: 1.2 available, 1.1 taken back by the tenant, 1.0 by the server; upstream:ci's
// maps 0.9 taken back (its reason is not the tenant's to read)
function api() {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname.replace('/api/v1/tenants/acme', ''), search: u.search,
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined }
    calls.push(c)
    if (c.method !== 'GET') return json({})
    if (c.path === '/catalogue') {
      return json({ entries: [
        { source: 'tenant:acme', name: 'maps', versions: ['1.2', '1.1', '1.0'], rules: {}, withdrawn: ['1.1', '1.0'] },
        { source: 'upstream:ci', name: 'maps', versions: ['0.9'], rules: {}, withdrawn: ['0.9'] },
      ] })
    }
    if (c.path === '/channels') return json({ channels: [] })
    if (c.path === '/catalogue/tenant:acme/extensions/maps') {
      return json({ source: 'tenant:acme', name: 'maps', versions: [
        { version: '1.2', builds: [build('b12', 'available')] },
        { version: '1.1', builds: [build('b11', 'withdrawn')] },
        { version: '1.0', builds: [build('b10', 'withdrawn')] },
      ] })
    }
    if (c.path === '/catalogue/upstream:ci/extensions/maps') return json({ source: 'upstream:ci', name: 'maps', versions: [{ version: '0.9', builds: [build('b09', 'withdrawn')] }] })
    if (c.path === '/catalogue/take-backs') {
      return json({ take_backs: [row('1.1', 'linux_amd64', 'source', 'CVE-2026-0001'), row('1.1', '', 'source', 'CVE-2026-0001'),
        row('1.0', '', 'server', 'a court order'), row('1.0', 'linux_amd64', 'server', 'a court order')] })
    }
    if (c.path === '/licenses') return json({ licenses: [] })
    return json({}, 404)
  }))
  return calls
}

function page(perms: Perms) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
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
  it("shows the mark with the tenant's reason, offers Take back… and Lift… on its own source only", async () => {
    const calls = api()
    page(admin)
    expect(within(await group('tenant:acme 1.2 actions')).getByRole('button', { name: 'Take back…' })).toBeTruthy()
    const own = within(await group('tenant:acme 1.1 actions'))
    expect(own.getByRole('button', { name: 'Lift…' })).toBeTruthy()
    expect(own.queryByRole('button', { name: 'Take back…' })).toBeNull()
    expect(await screen.findAllByText(/CVE-2026-0001/)).toHaveLength(1) // the version's reason, once
    // the server's take-back: shown with its reason, lifted only by a server administrator
    expect(within(await group('tenant:acme 1.0 actions')).queryByRole('button')).toBeNull()
    expect(screen.getByText('a court order').closest('p')!.textContent).toContain('a server administrator lifts it')
    // another source's: the mark only, no action, its take-backs not read
    expect(within(await group('upstream:ci 0.9 actions')).queryByRole('button')).toBeNull()
    expect(screen.getByText('Taken back: served and placed nowhere.')).toBeTruthy()
    expect(screen.getAllByText('taken back').length).toBeGreaterThan(0)
    expect(screen.queryByText(/revoked|withdrawn/i)).toBeNull()
    const reads = calls.filter((c) => c.path === '/catalogue/take-backs')
    expect(reads.length).toBeGreaterThan(0)
    expect(reads.every((c) => new URLSearchParams(c.search).get('name') === 'maps')).toBe(true)
  })

  it("takes back a version with a reason, and lifts the tenant's own take-back, on the tenant's routes", async () => {
    const calls = api()
    page(admin)
    fireEvent.click(within(await group('tenant:acme 1.2 actions')).getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    const confirm = dialog.getByRole('button', { name: 'Take back' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true) // a reason is asked for
    fireEvent.change(dialog.getByLabelText(/Reason/), { target: { value: ' CVE-2026-0002 ' } })
    fireEvent.click(confirm)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/catalogue/extensions/maps/versions/1.2/take-back',
      search: '', body: { reason: 'CVE-2026-0002' } }))

    fireEvent.click(within(await group('tenant:acme 1.1 actions')).getByRole('button', { name: 'Lift…' }))
    const lift = within(screen.getByRole('dialog'))
    expect(lift.getByText('Lift the take-back of maps 1.1?')).toBeTruthy()
    fireEvent.click(lift.getByRole('button', { name: 'Lift' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/catalogue/take-backs', search: '?name=maps&version=1.1' }))
    expect(calls.some((c) => c.path.endsWith('/withdraw'))).toBe(false)
  })

  it("offers an extension's administrator neither", async () => {
    api()
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], extension: 'maps' }]))
    expect(within(await group('tenant:acme 1.2 actions')).queryByRole('button')).toBeNull()
    expect(within(await group('tenant:acme 1.1 actions')).queryByRole('button')).toBeNull()
  })
})
