import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { nameFromFile, parseFooter } from '../lib/footer'
import { FrameProvider, sectionRuns, useSections } from '../lib/frame'
import { Shell } from './Shell'
import { AddBuildButton, addBuildPath, fromFile, wasmPlatform } from './AddBuild'
import { HoldForm } from './Holds'
import { Keys, firstActive } from './Keys'
import { PromoteButton, allLive, liveVersions, promoteBody, promoteTargets, readOrder, sourceOf } from './Promote'
import { Credentials } from './Credentials'
import { TenantArea, groupIds, sectionIds, tenantSections, useKeysListed } from './TenantArea'

// Console gaps (K4): the promotion dialog (spec 0053 phase 4d: a placement by hand), a channel's hold
// set in place, a build added to the catalogue, the server's credentials, a channel's first key
// active at once, and a tenant's navigation in sections.

beforeAll(() => {
  // jsdom has no modal dialogs: open and close as the attribute
  const proto = HTMLDialogElement.prototype as { showModal?: () => void; close: () => void }
  proto.showModal ??= function (this: HTMLDialogElement) {
    this.setAttribute('open', '')
  }
  proto.close = function (this: HTMLDialogElement) {
    this.removeAttribute('open')
  }
  // nor Blob.arrayBuffer: read it as browsers did before it
  Blob.prototype.arrayBuffer ??= function (this: Blob) {
    return new Promise<ArrayBuffer>((resolve, reject) => {
      const r = new FileReader()
      r.onload = () => resolve(r.result as ArrayBuffer)
      r.onerror = () => reject(r.error)
      r.readAsArrayBuffer(this)
    })
  }
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

type Call = { method: string; path: string; search: string; body?: unknown; headers: Record<string, string> }

function api(answer: (c: Call) => Response) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
    const c = { method: init?.method ?? 'GET', path: u.pathname, search: u.search, body, headers: (init?.headers ?? {}) as Record<string, string> }
    calls.push(c)
    return answer(c)
  }))
  return calls
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const g = (verbs: string[], more: object = {}) => ({ principal: 'p', verbs, ...more })

const tenantClient = () => new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })

function tenant(ui: React.ReactNode, perms = new Perms(true)) {
  return render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client: tenantClient(), tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>{ui}</TenantContext.Provider>
    </MemoryRouter>)
}

const server = () => new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })

describe('promotion', () => {
  it("sends the version from the source channel's source, narrowed only when asked", () => {
    const p = { target: 'prod', version: 'v1.2.0', source: 'upstream:ci', narrow: false, notCurrent: false }
    expect(promoteBody(p)).toEqual({ source: 'upstream:ci', version: 'v1.2.0' })
    expect(promoteBody({ ...p, narrow: true, notCurrent: true })).toEqual({ source: 'upstream:ci', version: 'v1.2.0', visibility: 'private', current: false })
  })

  it("takes the source of the version's newest release here, else the newest release's", () => {
    const rs = [{ version: 'v1', source: 'upstream:old' }, { version: 'v2', source: 'upstream:ci' }, { version: 'v1', source: 'tenant:acme' }]
    expect(sourceOf(rs, 'v1')).toBe('tenant:acme')
    expect(sourceOf(rs, 'v3')).toBe('tenant:acme')
    expect(sourceOf([], 'v1')).toBe('')
  })

  it("prefers the source the channel's rule selects, then the newest", () => {
    const rs = [{ version: 'v1', source: 'upstream:ci', selected: true }, { version: 'v1', source: 'upstream:old', selected: false }]
    expect(sourceOf(rs, 'v1')).toBe('upstream:ci')
    expect(sourceOf(rs, 'v3')).toBe('upstream:ci')
    expect(sourceOf(rs.map((r) => ({ ...r, selected: false })), 'v1')).toBe('upstream:old')
  })

  const chans = [
    { name: 'staging', kind: 'signed' },
    { name: 'prod', kind: 'signed' },
    { name: 'core', kind: 'passthrough' },
    { name: 'drivers', kind: 'signed', package_type: 'adbc_driver' },
    { name: 'nightly', kind: 'signed' },
  ]
  const order = [{ channel: 'staging', next: 'prod' }]

  it('offers the other signed channels of the same type the caller may promote to, the order unread', () => {
    expect(promoteTargets(chans, 'staging', undefined, () => true, () => false, null)).toEqual(['prod', 'nightly'])
    expect(promoteTargets(chans, 'staging', undefined, (c) => c === 'prod', () => false, null)).toEqual(['prod'])
  })

  it("offers to a holder of promote alone only the channels whose previous one this is (spec 0053 phase 4d)", () => {
    expect(promoteTargets(chans, 'staging', undefined, () => true, () => false, order)).toEqual(['prod'])
    expect(promoteTargets(chans, 'prod', undefined, () => true, () => false, order)).toEqual([])
    // the channel's administrator places any version, with promote there
    expect(promoteTargets(chans, 'staging', undefined, () => true, (c) => c === 'nightly', order)).toEqual(['prod', 'nightly'])
    expect(promoteTargets(chans, 'staging', undefined, (c) => c === 'prod', (c) => c === 'nightly', order)).toEqual(['prod'])
  })

  it('lists the live versions newest first, once each', () => {
    expect(liveVersions([{ version: 'v1' }, { version: 'v1' }, { version: 'v2' }])).toEqual(['v2', 'v1'])
  })

  type Rel = { version: string; source?: string; selected?: boolean; created_at?: string; id?: string }

  // the channels, their order (null: refused), the channel's live releases by state, and the
  // placement's answer
  function promoting(releases: Rel[], status = 201, o: { order?: object[] | null; deprecated?: Rel[]; channels?: object[] } = {}) {
    return api((c) => (c.method === 'POST' ? (status === 404 ? json({ title: 'Not Found', status: 404, detail: 'release' }, 404) : json({ releases: [] }, status))
      : c.path.endsWith('/channels') ? json({ channels: o.channels ?? [{ name: 'staging', kind: 'signed' }, { name: 'prod', kind: 'signed' }] })
        : c.path.endsWith('/channel-order') ? (o.order === null ? json({ title: 'Not Found', status: 404 }, 404) : json({ order: o.order ?? [] }))
          : json({ releases: c.search.includes('state=deprecated') ? o.deprecated ?? [] : releases })))
  }

  it('places a version into the chosen channel, by the place route', async () => {
    const calls = promoting([{ version: 'v1.0.0', source: 'upstream:ci' }, { version: 'v2.0.0', source: 'upstream:ci' }], 201,
      { order: [{ channel: 'staging', next: 'prod' }] })
    tenant(<PromoteButton channel="staging" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    await screen.findByText('v2.0.0 promoted to prod')
    expect(calls.filter((c) => c.path.endsWith('/releases')).map((c) => c.search).sort())
      .toEqual(['?state=active&limit=500', '?state=deprecated&limit=500'])
    expect(calls.find((c) => c.path.endsWith('/channel-order'))?.search).toBe('')
    expect(calls.at(-1)).toMatchObject({ method: 'POST', path: '/api/v1/tenants/acme/channels/prod/extensions/geo/releases/place',
      body: { source: 'upstream:ci', version: 'v2.0.0' } })
  })

  // spec 0053 phase 4d: a removed source's releases (served under a rule that replaced it) are
  // promoted by no one: the control is disabled, saying why, and a removed source's version is not
  // offered (phase 5c-1: a removed upstream named upstream-id:<id>)
  it('is disabled when the releases served here are a removed source\'s', async () => {
    promoting([{ version: 'v1', source: 'upstream-id:u1', selected: true }])
    tenant(<PromoteButton channel="staging" ext="geo" />)
    const b = await screen.findByRole('button', { name: 'Promote…' })
    expect((b as HTMLButtonElement).disabled).toBe(true)
    expect(b.getAttribute('title')).toContain('removed source')
  })

  it('offers no version of a removed source', async () => {
    promoting([{ version: 'v1', source: 'tenant:acme' }, { version: 'v2', source: 'upstream-id:u1' }])
    tenant(<PromoteButton channel="staging" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    expect((screen.getByLabelText('Version') as HTMLInputElement).value).toBe('v1')
    const versions = [...document.querySelectorAll('#promote-versions-staging option')].map((o) => o.getAttribute('value'))
    expect(versions).toEqual(['v1'])
  })

  const offered = () => within(screen.getByRole('dialog')).getAllByRole('option').map((o) => o.textContent)

  it('offers a holder of promote alone the next channel in the order only', async () => {
    promoting([{ version: 'v1', source: 'tenant:acme' }], 201, {
      channels: [{ name: 'staging', kind: 'signed' }, { name: 'prod', kind: 'signed' }, { name: 'nightly', kind: 'signed' }],
      order: [{ channel: 'nightly', next: 'staging' }, { channel: 'staging', next: 'prod' }],
    })
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['promote'], { extension: 'geo' })], true))
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    expect(offered()).toEqual(['prod'])
  })

  it('offers every channel where the caller holds promote when the order is refused it, the API deciding', async () => {
    const calls = promoting([{ version: 'v1', source: 'tenant:acme' }], 201, {
      channels: [{ name: 'staging', kind: 'signed' }, { name: 'prod', kind: 'signed' }, { name: 'nightly', kind: 'signed' }], order: null,
    })
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['promote'], { extension: 'geo' })]))
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    expect(offered()).toEqual(['prod', 'nightly'])
    expect(calls.some((c) => c.path.endsWith('/channel-order'))).toBe(true)
  })

  it('reads the order of the channel\'s package type', async () => {
    const calls = promoting([{ version: 'v1', source: 'tenant:acme' }], 201, {
      channels: [{ name: 'drivers', kind: 'signed', package_type: 'adbc_driver' }, { name: 'drivers-prod', kind: 'signed', package_type: 'adbc_driver' }],
      order: [{ channel: 'drivers', next: 'drivers-prod' }],
    })
    tenant(<PromoteButton channel="drivers" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    expect(calls.find((c) => c.path.endsWith('/channel-order'))?.search).toBe('?type=adbc_driver')
    expect(offered()).toEqual(['drivers-prod'])
    expect(await readOrder(tenantClient(), '/tenants/acme')).toEqual([{ channel: 'drivers', next: 'drivers-prod' }])
  })

  it('offers a deprecated version too, newest first', async () => {
    const calls = promoting([{ version: 'v1', source: 'tenant:acme', created_at: '2026-01-01T00:00:00Z', id: 'a' }], 201, {
      deprecated: [{ version: 'v2', source: 'tenant:acme', created_at: '2026-02-01T00:00:00Z', id: 'b' }],
    })
    tenant(<PromoteButton channel="staging" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    const dialog = screen.getByRole('dialog')
    expect((within(dialog).getByLabelText('Version') as HTMLInputElement).value).toBe('v2')
    expect([...dialog.querySelectorAll('datalist option')].map((o) => o.getAttribute('value'))).toEqual(['v2', 'v1'])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Promote' }))
    await screen.findByText('v2 promoted to prod')
    expect(calls.at(-1)?.body).toEqual({ source: 'tenant:acme', version: 'v2' })
  })

  it("places the version from the source the channel's rule selects", async () => {
    const calls = promoting([
      { version: 'v1', source: 'upstream:ci', selected: true, created_at: '2026-01-01T00:00:00Z', id: 'a' },
      { version: 'v1', source: 'upstream:mirror', selected: false, created_at: '2026-02-01T00:00:00Z', id: 'b' },
    ])
    tenant(<PromoteButton channel="staging" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    await screen.findByText('v1 promoted to prod')
    expect(calls.at(-1)?.body).toEqual({ source: 'upstream:ci', version: 'v1' })
  })

  it('words the refusal of a placement the caller may not make', async () => {
    promoting([{ version: 'v1', source: 'tenant:acme' }], 404, { order: null })
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['promote'], { extension: 'geo' })]))
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('prod places only what its previous channel in the order serves: staging is not its previous channel, ' +
      'or does not serve geo v1 from tenant:acme; or you hold no promote on geo in prod.')
  })

  it('says so when the version is in the target already', async () => {
    promoting([{ version: 'v1.0.0' }], 200)
    tenant(<PromoteButton channel="staging" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    expect(await screen.findByText('v1.0.0 is in prod already')).toBeTruthy()
  })

  it('offers nothing without a live version', async () => {
    const calls = promoting([])
    tenant(<PromoteButton channel="staging" ext="geo" />)
    await waitFor(() => expect(calls.length).toBe(4))
    expect(screen.queryByRole('button', { name: 'Promote…' })).toBeNull()
  })

  it('offers nothing where no other channel takes the name', async () => {
    const calls = promoting([{ version: 'v1' }], 201, { channels: [{ name: 'staging', kind: 'signed' }] })
    tenant(<PromoteButton channel="staging" ext="geo" />)
    await waitFor(() => expect(calls.length).toBe(4))
    expect(screen.queryByRole('button', { name: 'Promote…' })).toBeNull()
  })

  it('shows why the channels could not be read', async () => {
    api((c) => (c.path.endsWith('/channels') ? json({ type: 'about:blank', title: 'boom', status: 500, detail: 'the store is down' }, 500) : json({ releases: [] })))
    tenant(<PromoteButton channel="staging" ext="geo" />)
    expect(await screen.findByText(/the store is down/)).toBeTruthy()
  })

  it('reads nothing unless the caller may promote somewhere', () => {
    const calls = api(() => json({}))
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['install'], { channel: 'staging' })]))
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['admin'], { channel: 'staging' })]))
    expect(calls).toEqual([])
    expect(screen.queryByRole('button', { name: 'Promote…' })).toBeNull()
  })

  it('needs promote somewhere only: nothing in the source channel is asked (spec 0053 phase 4d)', async () => {
    const calls = promoting([{ version: 'v1.0.0', source: 'tenant:acme' }], 201, { order: null })
    tenant(<PromoteButton channel="staging" ext="geo" />, new Perms(false, [g(['promote'], { channel: 'prod', extension: 'geo' })]))
    fireEvent.click(await screen.findByRole('button', { name: 'Promote…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    await screen.findByText('v1.0.0 promoted to prod')
    expect(calls.at(-1)).toMatchObject({ method: 'POST', path: '/api/v1/tenants/acme/channels/prod/extensions/geo/releases/place', body: { source: 'tenant:acme', version: 'v1.0.0' } })
  })

  it('follows the release pages to the end, of each live state', async () => {
    const calls = api((c) => (c.search.includes('state=deprecated') ? json({ releases: [] })
      : c.search.includes('cursor=c1') ? json({ releases: [{ version: 'v2' }] }) : json({ releases: [{ version: 'v1' }], next: 'c1' })))
    expect((await allLive(tenantClient(), '/tenants/acme', 'staging', 'geo')).map((r) => r.version)).toEqual(['v1', 'v2'])
    expect(calls.map((c) => c.search).sort()).toEqual(['?state=active&limit=500', '?state=active&limit=500&cursor=c1', '?state=deprecated&limit=500'])
  })

  it('reads no order where the caller is refused it', async () => {
    api(() => json({ title: 'Not Found', status: 404 }, 404))
    expect(await readOrder(tenantClient(), '/tenants/acme')).toBeNull()
  })
})

describe("a channel's hold", () => {
  it('sets it, days as hours, and reads it again', async () => {
    const calls = api(() => json({ hold: '48h0m0s' }))
    const changed = vi.fn()
    tenant(<HoldForm path="/tenants/acme/channels/prod/hold" label="channel hold" current="24h0m0s" onChanged={changed} />)
    expect(screen.getByText('24h')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('new hold'), { target: { value: '2d' } })
    fireEvent.click(screen.getByRole('button', { name: 'Set hold' }))
    await waitFor(() => expect(changed).toHaveBeenCalled())
    expect(calls).toMatchObject([{ method: 'PUT', path: '/api/v1/tenants/acme/channels/prod/hold', search: '', body: { hold: '48h' } }])
    expect(calls[0].headers['If-Match']).toBeUndefined()
  })
})

describe('adding a build to the catalogue', () => {
  // a footer: the metadata block (eight 32-byte fields, reversed), then a 256-byte signature
  function footer(fields: string[]) {
    const b = new Uint8Array(512)
    fields.forEach((f, i) => b.set(new TextEncoder().encode(f), (7 - i) * 32))
    return b
  }

  it('reads the platform, version and DuckDB version from a footer', () => {
    expect(parseFooter(footer(['4', 'linux_amd64', 'v2.0.0', 'v1.4.2', 'CPP']))).toEqual({ platform: 'linux_amd64', version: 'v1.4.2', duckdb: 'v2.0.0', abi: 'CPP' })
    expect(parseFooter(footer(['4', 'osx_arm64', 'v0.0.1', 'v3', 'C_STRUCT']))?.abi).toBe('C_STRUCT')
  })

  it('refuses what is not an extension footer', () => {
    expect(parseFooter(new Uint8Array(100))).toBeNull()
    expect(parseFooter(footer(['3', 'linux_amd64', 'v2.0.0', 'v1', 'CPP']))).toBeNull()
    expect(parseFooter(footer(['4', 'linux amd64', 'v2.0.0', 'v1', 'CPP']))).toBeNull()
  })

  it('takes the name from the file name', () => {
    expect(nameFromFile('geo_tools.duckdb_extension')).toBe('geo_tools')
    expect(nameFromFile('geo.duckdb_extension.gz')).toBeNull()
    const was = { name: 'x', version: '', platform: '', visibility: '' as const }
    expect(fromFile('geo.duckdb_extension', { platform: 'linux_amd64', version: 'v1', duckdb: 'v2.0.0', abi: 'CPP' }, was))
      .toEqual({ name: 'geo', version: 'v1', platform: 'linux_amd64', visibility: '' })
    // nothing is kept from an earlier file: what this one does not tell is empty
    expect(fromFile('a.bin', null, { ...was, version: 'v9', platform: 'osx_arm64', visibility: 'public' }))
      .toEqual({ name: '', version: '', platform: '', visibility: 'public' })
  })

  it('refuses DuckDB-Wasm platforms', () => {
    expect(wasmPlatform('wasm_eh')).toBe(true)
    expect(wasmPlatform('linux_amd64')).toBe(false)
  })

  it('uploads to the catalogue route, public only when asked', () => {
    const a = { name: 'geo', version: 'v1.0.0', platform: 'linux_amd64', visibility: '' as const }
    expect(addBuildPath('/tenants/acme', a)).toBe('/tenants/acme/catalogue/extensions/geo/builds?version=v1.0.0&platform=linux_amd64')
    expect(addBuildPath('/tenants/acme', { ...a, visibility: 'public' })).toBe('/tenants/acme/catalogue/extensions/geo/builds?version=v1.0.0&platform=linux_amd64&visibility=public')
  })

  it("is offered to the tenant's administrators only (spec 0053 phase 5b-1: CI publishes with keys)", () => {
    expect(new Perms(true).mayPublishCatalogue).toBe(true)
    expect(new Perms(false, [g(['admin'])]).mayPublishCatalogue).toBe(true)
    expect(new Perms(false, [g(['admin'], { extension: 'geo' })]).mayPublishCatalogue).toBe(false) // an extension's administrator
    expect(new Perms(false, [g(['admin'], { channel: 'prod' })]).mayPublishCatalogue).toBe(false)
    expect(new Perms(false, [g(['promote', 'install'])]).mayPublishCatalogue).toBe(false)
  })
  it('offers no upload to an extension administrator', () => {
    const calls = api(() => json({}))
    tenant(<AddBuildButton onAdded={() => {}} />, new Perms(false, [g(['admin'], { extension: 'geo' })]))
    expect(screen.queryByRole('button', { name: 'Add a build…' })).toBeNull()
    expect(calls).toEqual([]) // nor reads the tenant's answer for it
  })

  it("offers a tenant administrator the upload only while the server lets tenants publish by hand (publishers.tenant_keys)", async () => {
    const calls = api((c) => (c.path === '/api/v1/tenants/acme' ? json({ name: 'acme', state: 'active', tenant_keys: false }) : json({})))
    tenant(<AddBuildButton onAdded={() => {}} />, new Perms(false, [g(['admin'])]))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'GET', path: '/api/v1/tenants/acme' })
    await new Promise((r) => setTimeout(r, 10)) // the answer read and rendered
    expect(screen.queryByRole('button', { name: 'Add a build…' })).toBeNull()
    cleanup()
    api((c) => (c.path === '/api/v1/tenants/acme' ? json({ name: 'acme', state: 'active', tenant_keys: true }) : json({})))
    tenant(<AddBuildButton onAdded={() => {}} />, new Perms(false, [g(['admin'])]))
    expect(await screen.findByRole('button', { name: 'Add a build…' })).toBeTruthy()
  })

  it("shows the API's 403 forbidden for an upload the server refuses a tenant", async () => {
    api((c) => (c.method === 'GET' ? json({ name: 'acme', state: 'active', tenant_keys: true })
      : new Response(JSON.stringify({ type: 'urn:kista:problem:forbidden', title: 'Forbidden', status: 403, detail: 'an upload by hand is a server administrator\'s' }),
        { status: 403, headers: { 'Content-Type': 'application/problem+json' } })))
    tenant(<AddBuildButton onAdded={() => {}} />, new Perms(false, [g(['admin'])]))
    await choose(extension('geo.duckdb_extension', ['4', 'linux_amd64', 'v2.0.0', 'v1', 'CPP']))
    await waitFor(() => expect(value('Version')).toBe('v1'))
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect((await screen.findByRole('alert')).textContent).toContain("an upload by hand is a server administrator's")
  })

  function extension(name: string, fields: string[], head = new Uint8Array(64)) {
    return new File([head, footer(fields)], name)
  }

  async function choose(f: File) {
    fireEvent.click(await screen.findByRole('button', { name: 'Add a build…' }))
    fireEvent.change(screen.getByLabelText('Extension file'), { target: { files: [f] } })
  }

  const value = (label: string) => (screen.getByLabelText(label) as HTMLInputElement).value

  it('uploads the file itself, its fields from the footer', async () => {
    const calls = api(() => json({ name: 'geo' }, 201))
    const added = vi.fn()
    tenant(<AddBuildButton onAdded={added} />)
    const f = extension('geo.duckdb_extension', ['4', 'linux_amd64', 'v2.0.0', 'v1.4.2', 'CPP'])
    await choose(f)
    await waitFor(() => expect(value('Version')).toBe('v1.4.2'))
    expect(value('Name')).toBe('geo')
    expect(screen.getByLabelText('Extension file').getAttribute('accept')).toBe('.duckdb_extension')
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect(await screen.findByText('geo v1.4.2 (linux_amd64) added')).toBeTruthy()
    expect(added).toHaveBeenCalled()
    expect(calls).toHaveLength(1)
    expect(calls[0]).toMatchObject({ method: 'POST', path: '/api/v1/tenants/acme/catalogue/extensions/geo/builds', search: '?version=v1.4.2&platform=linux_amd64' })
    expect(calls[0].body).toBe(f)
    expect(calls[0].headers['Content-Type']).toBe('application/octet-stream')
  })

  it('says so when the build is in the catalogue already', async () => {
    api(() => json({ name: 'geo' }, 200))
    tenant(<AddBuildButton onAdded={() => {}} />)
    await choose(extension('geo.duckdb_extension', ['4', 'linux_amd64', 'v2.0.0', 'v1', 'CPP']))
    await waitFor(() => expect(value('Version')).toBe('v1'))
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect(await screen.findByText('geo v1 (linux_amd64) is in the catalogue already')).toBeTruthy()
  })

  it('asks for the uncompressed file', async () => {
    const calls = api(() => json({}))
    tenant(<AddBuildButton onAdded={() => {}} />)
    await choose(extension('geo.duckdb_extension', ['4', 'linux_amd64', 'v2.0.0', 'v1', 'CPP'], new Uint8Array([0x1f, 0x8b, 8, 0])))
    expect(await screen.findByText(/upload the uncompressed extension/)).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Add' }) as HTMLButtonElement).disabled).toBe(true)
    expect(calls).toEqual([])
  })

  it('clears what an earlier file filled', async () => {
    api(() => json({}))
    tenant(<AddBuildButton onAdded={() => {}} />)
    await choose(extension('geo.duckdb_extension', ['4', 'linux_amd64', 'v2.0.0', 'v1', 'CPP']))
    await waitFor(() => expect(value('Version')).toBe('v1'))
    fireEvent.change(screen.getByLabelText('Extension file'), { target: { files: [new File([new Uint8Array(600)], 'other.bin')] } })
    expect(await screen.findByText(/footer is not an extension's/)).toBeTruthy()
    for (const l of ['Name', 'Version', 'Platform']) expect(value(l)).toBe('')
  })

  it('warns on a DuckDB-Wasm build and does not send it', async () => {
    api(() => json({}))
    tenant(<AddBuildButton onAdded={() => {}} />)
    await choose(extension('geo.duckdb_extension', ['4', 'wasm_eh', 'v2.0.0', 'v1', 'CPP']))
    expect(await screen.findByText(/does not take DuckDB-Wasm builds/)).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Add' }) as HTMLButtonElement).disabled).toBe(true)
  })
})

describe("a channel's first key", () => {
  it('is active at once only when it is the first, and asked', () => {
    expect(firstActive(0, true)).toBe(true)
    expect(firstActive(0, false)).toBe(false)
    expect(firstActive(1, true)).toBe(false)
  })

  it('is sent active by default', async () => {
    const calls = api((c) => (c.method === 'POST' ? json({ id: 'k1' }, 201) : c.path.endsWith('/events') ? json({ events: [] }) : json({ keys: [] })))
    tenant(<Keys channel="prod" />)
    fireEvent.change(await screen.findByLabelText("Add the channel's first key"), { target: { value: 'file:/keys/prod.pem' } })
    expect((screen.getByRole('checkbox', { name: /active at once/ }) as HTMLInputElement).checked).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Add key' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/api/v1/tenants/acme/channels/prod/keys', body: { signer_ref: 'file:/keys/prod.pem', active: true } })
  })
})

describe('credentials', () => {
  const problem = (status: number, detail: string) =>
    new Response(JSON.stringify({ title: detail, detail }), { status, headers: { 'Content-Type': 'application/problem+json' } })
  const pem = '-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----\n'

  it("lists the file's entries and the rows, without their settings", async () => {
    api((c) => (c.path.endsWith('/client-key') ? problem(404, 'no client key') : json({ credentials: [
      { origin: 'row', name: 'enterest', kind: 'client_credentials', token_url: 'https://idp.example/oauth2/token', client_id: 'client-1',
        prefix: 'https://enterest.example/acme', allow_public: false, used_by: [{ upstream: 'paid' }],
        created_at: '2026-12-09T10:00:00Z', changed_at: '2026-12-09T10:00:00Z', etag: '"v1"' },
      { origin: 'file', name: 'gh', kind: 'token_file', prefixes: ['https://ext.example/acme/prod'], allow_public: false },
    ] })))
    render(<Credentials client={server()} />)
    const row = (await screen.findByText('enterest')).closest('tr')!
    expect(within(row).getByText('a row')).toBeTruthy()
    expect(within(row).getByText('https://enterest.example/acme')).toBeTruthy()
    // spec 0053 phase 5b-6: the upstreams that name it are the server's, by name
    expect(within(row).getByText('paid')).toBeTruthy()
    const file = screen.getByText('gh').closest('tr')!
    expect(within(file).getByText('the file')).toBeTruthy()
    expect(within(file).getByText('https://ext.example/acme/prod')).toBeTruthy()
    expect(screen.queryByText('every tenant')).toBeNull()
    // the token endpoint and the client id are a row's settings: not listed
    expect(screen.queryByText(/idp\.example/)).toBeNull()
    expect(screen.queryByText('client-1')).toBeNull()
    // no client key: said, and how to set one
    expect(await screen.findByText(/upstreams\.client_key names one/)).toBeTruthy()
  })

  it("shows the server's client key's public key, to copy", async () => {
    const calls = api((c) => (c.path.endsWith('/client-key') ? json({ public_key: pem, fingerprint: 'sha256:' + 'a'.repeat(64), protection: 'file' })
      : json({ credentials: [] })))
    const writeText = vi.fn(async () => {})
    vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } })
    render(<Credentials client={server()} />)
    expect((await screen.findByRole('group', { name: 'public key' })).textContent).toBe(pem)
    expect(screen.getByText('sha256:' + 'a'.repeat(64))).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Copy' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(pem))
    expect(await screen.findByRole('status')).toBeTruthy()
    expect(calls.some((c) => c.path === '/api/v1/credentials/client-key')).toBe(true)
    expect(calls.every((c) => c.method === 'GET')).toBe(true)
  })
})

describe("a tenant's navigation", () => {
  it('groups the organisation and the record under headings', () => {
    const tabs = tenantSections(new Perms(true), '/t/acme')
    const runs = sectionRuns(tabs)
    expect(runs.map((r) => r.section).filter((s) => s)).toEqual(['Organisation', 'Audit'])
    expect(runs.flatMap((r) => r.items)).toEqual(tabs)
    expect(tabs.find((t) => t.label === 'Channels')?.section).toBeUndefined()
    expect(tabs.find((t) => t.label === 'Access')?.section).toBe('Organisation')
    expect(tabs.find((t) => t.label === 'Events')?.section).toBe('Audit')
  })

  // spec 0047's table, as a literal (spec 0053 phase 5c-9, P44: twelve, the publisher keys their own):
  // an id renamed, or given to another section, fails here; a new one is added to the table
  const contract: [string, string | undefined][] = [['catalogue', undefined], ['decisions', undefined], ['channels', undefined],
    ['groups', 'organisation'], ['access', 'organisation'], ['identity', 'organisation'], ['publisher-keys', 'organisation'], ['blocks', 'organisation'],
    ['licenses', 'organisation'], ['limits', 'organisation'], ['events', 'audit'], ['stats', 'audit']]
  const ids = (p: Perms, keys = true) => tenantSections(p, '/t/acme', 0, keys).map((t) => t.id)

  it("offers a tenant administrator the twelve sections of spec 0047's table, in its order, each in its group", () => {
    expect(Object.values(sectionIds)).toEqual(contract.map(([id]) => id))
    expect(groupIds).toEqual({ Organisation: 'organisation', Audit: 'audit' })
    for (const p of [new Perms(true), new Perms(false, [{ principal: 'p', verbs: ['admin'] }])]) {
      const tabs = tenantSections(p, '/t/acme', 2, true)
      expect(tabs.map((t) => [t.id, t.sectionId])).toEqual(contract)
      // a group's id with its heading; the paths below the tenant's, the badge on the decisions only
      expect(tabs.every((t) => (t.sectionId ? t.section === { organisation: 'Organisation', audit: 'Audit' }[t.sectionId] : !t.section))).toBe(true)
      expect(tabs.map((t) => t.to)).toEqual(['catalogue', 'decisions', 'channels', 'groups', 'access', 'identity', 'publisher-keys', 'blocks', 'licenses',
        'limits', 'events', 'stats'].map((x) => `/t/acme/${x}`))
      expect(tabs.filter((t) => t.badge).map((t) => [t.id, t.badge])).toEqual([['decisions', 2]])
    }
  })

  it('lists each grant its sections, and the publisher keys only while they are listed', () => {
    const g = (more: object, verbs = ['admin']) => ({ principal: 'p', verbs, ...more })
    expect(ids(new Perms(false, [g({})]), false)).toEqual(contract.map(([id]) => id).filter((id) => id !== 'publisher-keys'))
    expect(ids(new Perms(false, [g({ channel: 'prod' })]))).toEqual(['channels', 'stats'])
    expect(ids(new Perms(false, [], true))).toEqual(['events', 'stats'])
    expect(ids(new Perms(false, [g({ extension_group: 'platform' })]))).toEqual(['channels', 'groups', 'stats'])
    expect(ids(new Perms(false, [g({ channel: 'prod' })], true))).toEqual(['channels', 'events', 'stats'])
    expect(ids(new Perms(false, [g({}, ['install'])]))).toEqual([])
    // a tenant-wide grant of one type administers no tenant-level section (spec 0034)
    expect(ids(new Perms(false, [g({ package_type: 'adbc_driver' })]))).toEqual(['channels', 'stats'])
  })

  // spec 0053 phase 5c-9 (P44, the owner's): the Publisher keys section is listed while
  // publishers.tenant_keys is on (the tenant's answer's tenant_keys) or the tenant holds a key, to its
  // administrators, in a server administrator's view by the same rule; not while that is read; a failed
  // read hides nothing
  function Listed() {
    return <span data-testid="listed">{String(useKeysListed())}</span>
  }
  function listed(perms: Perms, answers: { tenant?: Response | (() => Response); keys?: Response | (() => Response) }) {
    const calls = api((c) => {
      const a = c.path === '/api/v1/tenants/acme' ? answers.tenant : c.path === '/api/v1/tenants/acme/publisher-keys' ? answers.keys : undefined
      return (typeof a === 'function' ? a() : a) ?? json({}, 404)
    })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: perms.server ? '/' : '/tenants/', getToken: async () => 'tok' })
    render(<TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}><Listed /></TenantContext.Provider>)
    return calls
  }
  const admin = new Perms(false, [{ principal: 'p', verbs: ['admin'] }])
  const reads = (calls: Call[]) => calls.map((c) => c.path.replace('/api/v1/tenants/acme', '') || '/')

  it('lists the publisher keys while tenant_keys is on, reading no keys', async () => {
    const calls = listed(admin, { tenant: json({ name: 'acme', tenant_keys: true }) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    expect(reads(calls)).toEqual(['/'])
  })

  it('lists them with tenant_keys off only while the tenant holds a key', async () => {
    let keys: object[] = []
    const calls = listed(admin, { tenant: () => json({ name: 'acme', tenant_keys: false }), keys: () => json({ keys }) })
    await waitFor(() => expect(reads(calls)).toEqual(['/', '/publisher-keys']))
    expect(screen.getByTestId('listed').textContent).toBe('false')
    cleanup()
    keys = [{ id: 'k1', fingerprint: 'SHA256:x' }]
    listed(admin, { tenant: () => json({ name: 'acme', tenant_keys: false }), keys: () => json({ keys }) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
  })

  it("lists them when a read fails; not while they are read; by the rule in a server administrator's view; never to a channel's administrator", async () => {
    listed(admin, { tenant: json({ status: 500, title: 'Internal Server Error' }, 500), keys: json({ keys: [] }) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    cleanup()
    listed(admin, { tenant: json({ tenant_keys: false }), keys: json({ status: 500, title: 'Internal Server Error' }, 500) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    cleanup()
    let answer: ((r: Response) => void) | undefined
    listed(admin, { tenant: () => new Promise<Response>((r) => { answer = r }) as unknown as Response })
    await waitFor(() => expect(answer).toBeDefined())
    expect(screen.getByTestId('listed').textContent).toBe('false')
    answer!(json({ tenant_keys: true }))
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    cleanup()
    // a server administrator's view: the same rule, read with the server's token
    const server = listed(new Perms(true), { tenant: json({ tenant_keys: false }), keys: json({ keys: [] }) })
    await waitFor(() => expect(reads(server)).toEqual(['/', '/publisher-keys']))
    expect(screen.getByTestId('listed').textContent).toBe('false')
    cleanup()
    listed(new Perms(true), { tenant: json({ tenant_keys: false }), keys: json({ keys: [{ id: 'k1' }] }) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    cleanup()
    listed(new Perms(true), { tenant: json({ tenant_keys: true }) })
    await waitFor(() => expect(screen.getByTestId('listed').textContent).toBe('true'))
    cleanup()
    const chan = listed(new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }]), { tenant: json({ tenant_keys: true }) })
    await new Promise((r) => setTimeout(r, 0))
    expect(screen.getByTestId('listed').textContent).toBe('false')
    expect(chan).toHaveLength(0)
  })

  it("draws a tenant administrator's navigation without the publisher keys while tenant_keys is off and no key is held", async () => {
    const calls = api((c) => (c.path === '/api/v1/tenants/acme' ? json({ name: 'acme', tenant_keys: false })
      : c.path === '/api/v1/tenants/acme/publisher-keys' ? json({ keys: [] }) : json({}, 404)))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/limits']}>
        <FrameProvider embedded={false}>
          <Shell>
            <TenantContext.Provider value={{ client, tenant: 'acme', perms: admin, api: '/tenants/acme', base: '/t/acme' }}>
              <Routes><Route path="/t/acme/*" element={<TenantArea />} /></Routes>
            </TenantContext.Provider>
          </Shell>
        </FrameProvider>
      </MemoryRouter>)
    const org = await screen.findByRole('group', { name: 'Organisation' })
    await waitFor(() => expect(calls.some((c) => c.path === '/api/v1/tenants/acme/publisher-keys')).toBe(true))
    await waitFor(() => expect(within(org).getAllByRole('link').map((l) => l.textContent)).toEqual(['Groups', 'Access', 'Identity', 'Blocks', 'Licences', 'Limits']))
  })

  function Offer() {
    const items = tenantSections(new Perms(true), '/t/acme')
    useSections('tenant', { label: 'Tenant acme', items }, 'acme')
    return null
  }

  for (const embedded of [false, true]) {
    it(`gives each section a group its heading names (${embedded ? 'embedded' : 'standalone'})`, async () => {
      render(
        <MemoryRouter>
          <FrameProvider embedded={embedded}><Shell><Offer /></Shell></FrameProvider>
        </MemoryRouter>)
      const audit = await screen.findByRole('group', { name: 'Audit' })
      expect(within(audit).getByRole('link', { name: 'Events' })).toBeTruthy()
      expect(within(audit).queryByRole('link', { name: 'Access' })).toBeNull()
      expect(within(screen.getByRole('group', { name: 'Organisation' })).getByRole('link', { name: 'Access' })).toBeTruthy()
    })
  }
})
