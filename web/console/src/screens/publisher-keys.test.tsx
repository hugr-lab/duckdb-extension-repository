import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { PublisherKeys, keyBody, removePath, sinceOf } from './PublisherKeys'

// Spec 0053 phase 5a-3: the tenant's publisher keys (no publishers): listed, added, removed; phase
// 5b-1: with or without taking back every version the key published since a time (purge_held went).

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

const key = { id: 'k1', type: 'ssh-ed25519', fingerprint: 'SHA256:abc', title: 'ci', public_key: 'ssh-ed25519 AAAA', created_at: '2026-12-01T00:00:00Z',
  created_by: 'acme/kc|tom' }

function keysAPI(taken = { taken_back: [{ name: 'geo', version: '1.0' }, { name: 'tiles', version: '0.9' }] }) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname, search: u.search, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined }
    calls.push(c)
    const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
    if (c.method === 'POST') return json({ ...key, id: 'k2' }, 201)
    if (c.method === 'DELETE') return c.search.startsWith('?take_back_since=') ? json(taken) : new Response(null, { status: 204 })
    return json({ keys: [key] })
  }))
  return calls
}

function page() {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
  render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
        <PublisherKeys />
      </TenantContext.Provider>
    </MemoryRouter>)
}

describe('publisher keys', () => {
  it('sends a key with its expiry in whole days, or none', () => {
    const now = Date.parse('2026-12-08T10:00:00.123Z')
    expect(keyBody(' ssh-ed25519 AAAA ci \n', 0, now)).toEqual({ public_key: 'ssh-ed25519 AAAA ci' })
    expect(keyBody('ssh-ed25519 AAAA', 90, now)).toEqual({ public_key: 'ssh-ed25519 AAAA', expires_at: '2027-03-08T10:00:00Z' })
    expect(removePath('/tenants/acme', 'k1')).toBe('/tenants/acme/publisher-keys/k1')
    expect(removePath('/tenants/acme', 'k1', '2026-12-01T10:00:00Z')).toBe('/tenants/acme/publisher-keys/k1?take_back_since=2026-12-01T10%3A00%3A00Z')
    expect(sinceOf('')).toBe('')
    expect(sinceOf('not a time')).toBe('')
    expect(sinceOf('2026-12-01T10:00')).toBe(new Date('2026-12-01T10:00').toISOString().replace(/\.\d+Z$/, 'Z')) // the browser's local time, in UTC
  })

  it("lists the tenant's keys and names the source they publish into", async () => {
    const calls = keysAPI()
    page()
    expect(await screen.findByText('SHA256:abc')).toBeTruthy()
    expect(screen.getAllByText('tenant:acme').length).toBeGreaterThan(0)
    expect(calls[0]).toMatchObject({ method: 'GET', path: '/api/v1/tenants/acme/publisher-keys' })
    expect(calls.some((c) => c.path.includes('/publishers'))).toBe(false)
  })

  it('adds a key', async () => {
    const calls = keysAPI()
    page()
    await screen.findByText('SHA256:abc')
    fireEvent.click(screen.getByRole('button', { name: '+ Key' }))
    fireEvent.change(screen.getByLabelText(/Public key/), { target: { value: 'ssh-ed25519 AAAAnew ci' } })
    fireEvent.change(screen.getByRole('combobox'), { target: { value: '0' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/api/v1/tenants/acme/publisher-keys',
      body: { public_key: 'ssh-ed25519 AAAAnew ci' } }))
  })

  it('removes a key: at once, or taking back what it published since a time, saying which versions', async () => {
    const calls = keysAPI()
    page()
    await screen.findByText('SHA256:abc')
    fireEvent.click(screen.getByRole('button', { name: 'Remove…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/api/v1/tenants/acme/publisher-keys/k1', search: '' }))
    expect(screen.queryByText(/Took back/)).toBeNull()
    fireEvent.click(await screen.findByRole('button', { name: 'Remove…' }))
    fireEvent.change(screen.getByLabelText(/Take back what it published since/), { target: { value: '2026-12-01T10:00' } })
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }))
    const since = new URLSearchParams({ take_back_since: sinceOf('2026-12-01T10:00') })
    await waitFor(() => expect(calls.filter((c) => c.method === 'DELETE').at(-1)?.search).toBe(`?${since}`))
    expect(calls.some((c) => c.search.includes('purge_held'))).toBe(false)
    const status = await screen.findByRole('status')
    expect(status.textContent).toContain('Took back 2 versions the key published.')
    expect(within(status).getByText('tiles')).toBeTruthy()
    expect(within(status).getByText('0.9')).toBeTruthy()
  })
})
