import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { ClientKeys } from './ClientKeys'
import type { ClientKey } from './types'

// Spec 0049: the tenant's client keys on the Upstreams screen. Its administrators and auditors read
// them and copy a public key; its administrators retire one with the key's etag; a server
// administrator sees the signer reference and the form that registers a key; a tenant without a key
// reads why; a caller who may not read them sees nothing.

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const pem = '-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkq\n-----END PUBLIC KEY-----\n'
const live: ClientKey = { id: 'k1', fingerprint: 'sha256:' + 'a'.repeat(64), retired: false, public_key: pem, credentials: [], created_at: '2026-12-03T10:00:00Z', etag: '"v1"' }
const retired: ClientKey = { ...live, id: 'k0', fingerprint: 'sha256:' + 'b'.repeat(64), retired: true, retired_at: '2026-12-03T11:00:00Z', etag: '"v2"' }
const admin = [{ id: 'g', principal: 'subject:corp|tom', verbs: ['admin'] }]

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function show(perms: Perms, list: () => Response) {
  const calls: { method: string; path: string; body?: unknown; ifMatch?: string | null }[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const method = init?.method ?? 'GET'
    calls.push({ method, path: u.pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined, ifMatch: new Headers(init?.headers).get('If-Match') })
    if (method === 'GET' && u.pathname.endsWith('/client-keys')) return list()
    if (method === 'POST' && u.pathname.endsWith('/client-keys')) return json({ ...live, id: 'k2' }, 201)
    if (method === 'POST' && u.pathname.endsWith('/retire')) return json({ ...live, retired: true })
    return json({}, 404)
  }))
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
  render(
    <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>
      <ClientKeys />
    </TenantContext.Provider>)
  return calls
}

describe('ClientKeys', () => {
  it("lists the keys for the tenant's administrator, shows a public key to copy, and retires with the etag", async () => {
    const writeText = vi.fn(async () => {})
    vi.stubGlobal('navigator', { clipboard: { writeText } })
    const calls = show(new Perms(false, admin as never), () => json({ client_keys: [retired, live] }))
    expect(await screen.findByText(live.fingerprint)).toBeTruthy()
    expect(screen.getByText('live')).toBeTruthy()
    expect(screen.getByText('retired')).toBeTruthy()
    // no reference, no form: registering is a server administrator's
    expect(screen.queryByText('Signer')).toBeNull()
    expect(screen.queryByText('Register key')).toBeNull()
    // a retired key is not retired again
    expect(screen.getAllByText('Retire…')).toHaveLength(1)

    fireEvent.click(screen.getAllByText('Public key')[1])
    expect(screen.getByLabelText('public key').textContent).toBe(pem)
    fireEvent.click(screen.getByText('Copy'))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(pem))
    expect(await screen.findByText('Copied')).toBeTruthy()

    fireEvent.click(screen.getByText('Retire…'))
    fireEvent.click(screen.getByText('Retire'))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')).toEqual({ method: 'POST', path: '/api/v1/tenants/acme/client-keys/k1/retire', body: undefined, ifMatch: '"v1"' })
    // the list is read again
    await waitFor(() => expect(calls.filter((c) => c.method === 'GET').length).toBeGreaterThan(1))
  })

  it('says so when the browser does not copy, and how to take the key by hand', async () => {
    for (const clipboard of [{ writeText: vi.fn(async () => { throw new Error('denied') }) }, undefined]) {
      vi.stubGlobal('navigator', { clipboard })
      show(new Perms(false, admin as never), () => json({ client_keys: [live] }))
      fireEvent.click(await screen.findByText('Public key'))
      fireEvent.click(screen.getByText('Copy'))
      expect((await screen.findByRole('alert')).textContent).toMatch(/did not copy it\. Select the whole block below/)
      expect(screen.queryByText('Copied')).toBeNull()
      expect(screen.getByLabelText('public key').textContent).toBe(pem) // still there to select
      // another key opened: the message goes
      fireEvent.click(screen.getByText('Hide public key'))
      expect(screen.queryByRole('alert')).toBeNull()
      cleanup()
    }
  })

  // The Upstreams section is the tenant administrators'; an auditor reads the keys through the API.
  // If it opens the screen by its address, the list is read-only.
  it('shows an auditor the list read-only', async () => {
    show(new Perms(false, [], true), () => json({ client_keys: [live] }))
    expect(await screen.findByText(live.fingerprint)).toBeTruthy()
    expect(screen.getByText('Public key')).toBeTruthy()
    expect(screen.queryByText('Retire…')).toBeNull()
    expect(screen.queryByText('Register key')).toBeNull()
  })

  it('tells a tenant without a key why nothing can sign for it', async () => {
    show(new Perms(false, admin as never), () => json({ client_keys: [] }))
    expect(await screen.findByText(/a server administrator does it/)).toBeTruthy()
    expect(screen.queryByText('Register key')).toBeNull()
  })

  it('gives a server administrator the reference, the protection and the form', async () => {
    const calls = show(new Perms(true), () => json({ client_keys: [{ ...live, signer_ref: 'vault:kista-client:v1', protection: 'software' }] }))
    expect(await screen.findByText('vault:kista-client:v1')).toBeTruthy()
    expect(screen.getByText('software')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Register a client key'), { target: { value: 'file:client.pem' } })
    fireEvent.click(screen.getByText('Register key'))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')).toEqual({ method: 'POST', path: '/api/v1/tenants/acme/client-keys', body: { signer_ref: 'file:client.pem' }, ifMatch: null })
  })

  it('shows a server administrator the form for a tenant without a key', async () => {
    show(new Perms(true), () => json({ client_keys: [] }))
    expect(await screen.findByText(/register it below/)).toBeTruthy()
    expect(screen.getByText('Register key')).toBeTruthy()
  })

  it('says a key changed meanwhile on 412', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
      const u = new URL(input)
      if ((init?.method ?? 'GET') === 'GET') return json({ client_keys: [live] })
      return u.pathname.endsWith('/retire') ? json({ type: 'urn:kista:problem:precondition', title: 'Precondition', status: 412, detail: 'it changed: read it again' }, 412) : json({}, 404)
    }))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(true), api: '/tenants/acme', base: '/t/acme' }}>
        <ClientKeys />
      </TenantContext.Provider>)
    fireEvent.click(await screen.findByText('Retire…'))
    fireEvent.click(screen.getByText('Retire'))
    expect(await screen.findByText('The key changed meanwhile: it was read again.')).toBeTruthy()
  })

  it('shows nothing to a caller who may not read the keys', async () => {
    const calls = show(new Perms(false), () => json({ type: 'urn:kista:problem:not-found', title: 'Not found', status: 404 }, 404))
    await waitFor(() => expect(calls.length).toBeGreaterThan(0))
    await waitFor(() => expect(screen.queryByText('Client keys')).toBeNull())
  })
})
