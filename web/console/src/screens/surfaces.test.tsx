import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { type ChannelReads, actsAuto, actsManual, followMode, queue } from '../lib/queue'
import { channelBody, passthroughUpstreams } from './Channels'
import { PlaceButton, releaseSources } from './Promote'
import { Sources, followBody, followWords } from './Sources'
import { upstreamBody, type UpstreamForm } from './Upstreams'

// Spec 0053 phase 4c: the console's surfaces for phases 4a and 4b: a follow's mode (set, changed,
// shown, and what the queue reads of it), a passthrough channel following an existing upstream, an
// upstream's own DuckDB versions, a promote holder's placement on an extension's page.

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

function api(answer: (c: Call) => Response) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
    const c = { method: init?.method ?? 'GET', path: u.pathname, search: u.search, body }
    calls.push(c)
    return answer(c)
  }))
  return calls
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const g = (verbs: string[], more: object = {}) => ({ principal: 'p', verbs, ...more })

function tenant(ui: React.ReactNode, perms = new Perms(true)) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
  return render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>{ui}</TenantContext.Provider>
    </MemoryRouter>)
}

const channel = (name: string, more: Partial<ChannelReads> = {}): ChannelReads => ({ name, hold: '0s', follows: [], sources: [], ...more })

describe("a follow's mode", () => {
  it('is shown after its source when manual, and sent only when chosen', () => {
    expect(followWords({ source: 'upstream:core', mode: 'auto' })).toBe('upstream:core')
    expect(followWords({ source: 'upstream:core' })).toBe('upstream:core')
    expect(followWords({ source: 'publisher:ci', mode: 'manual' })).toBe('publisher:ci (manual)')
    expect(followBody('manual')).toEqual({ body: { mode: 'manual' } })
    expect(followBody('')).toEqual({})
  })

  it("makes a follow's rules act as the follow: manual while its follow is, auto while it is auto", () => {
    const rule = { mode: 'follow', source: 'publisher:ci' }
    const auto = channel('nightly', { follows: [{ source: 'publisher:ci', mode: 'auto', set_by: 'x', set_at: '', skips: {} }] })
    const manual = channel('nightly', { follows: [{ source: 'publisher:ci', mode: 'manual', set_by: 'x', set_at: '', skips: {} }] })
    const older = channel('nightly', { follows: [{ source: 'publisher:ci', set_by: 'x', set_at: '', skips: {} }] }) // no mode: auto
    const none = channel('nightly')
    expect([followMode(auto, 'publisher:ci'), followMode(manual, 'publisher:ci'), followMode(older, 'publisher:ci'), followMode(none, 'publisher:ci')])
      .toEqual(['auto', 'manual', 'auto', undefined])
    expect([actsAuto(auto, rule), actsAuto(manual, rule), actsAuto(older, rule), actsAuto(none, rule)]).toEqual([true, false, true, false])
    expect([actsManual(auto, rule), actsManual(manual, rule), actsManual(older, rule), actsManual(none, rule)]).toEqual([false, true, false, true])
    // what waits under a manual follow's rule is a decision to make
    const waiting = { name: 'geo', source: 'publisher:ci', mode: 'follow', current: '1.0', waiting: '1.1', available: {} }
    const items = (c: ChannelReads) => queue({ entries: [{ source: 'publisher:ci', name: 'geo', versions: ['1.1', '1.0'], rules: { nightly: 'follow' } }],
      channels: [{ ...c, sources: [waiting] }], decisions: [], order: [] })
    expect(items(manual).some((i) => i.group === 'manual')).toBe(true)
    expect(items(auto).some((i) => i.group === 'manual')).toBe(false)
  })

  // a signed channel's sources, its hold and its follows
  function sources(follows: object[], kind = 'signed') {
    const calls = api((c) => (c.method === 'PUT' ? json({ source: 'publisher:ci', mode: (c.body as { mode?: string })?.mode ?? 'auto', set_by: 'x', set_at: '', skips: {} })
      : c.path.endsWith('/follows') ? json({ follows }) : c.path.endsWith('/hold') ? json({ hold: '0s' }) : json({ sources: [] })))
    tenant(<Sources channel="nightly" kind={kind} />)
    return calls
  }

  it('is shown, and changed in its row', async () => {
    const calls = sources([{ source: 'publisher:ci', mode: 'manual', set_by: 'x', set_at: '', skips: {} }])
    const card = (await screen.findByRole('heading', { name: 'Follows' })).closest('section')!
    const row = await within(card).findByRole('row', { name: /publisher:ci/ })
    expect(within(row).getByText('manual')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: 'Make auto…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Make auto' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/nightly/follows/publisher:ci', body: { mode: 'auto' } })
  })

  it('is chosen when a source is followed', async () => {
    const calls = sources([])
    fireEvent.change(await screen.findByLabelText('Follow a source'), { target: { value: 'publisher:ci' } })
    fireEvent.change(screen.getByLabelText('Follow mode'), { target: { value: 'manual' } })
    fireEvent.click(screen.getByRole('button', { name: 'Follow' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/nightly/follows/publisher:ci', body: { mode: 'manual' } })
  })

  it("of a passthrough channel's one follow is shown, never changed", async () => {
    const calls = sources([{ source: 'upstream:core', mode: 'auto', set_by: 'x', set_at: '', skips: {} }], 'passthrough')
    const card = (await screen.findByRole('heading', { name: 'Follows' })).closest('section')!
    const row = await within(card).findByRole('row', { name: /upstream:core/ })
    expect(within(row).getByText('auto')).toBeTruthy()
    expect(within(card).queryByRole('button', { name: /Unfollow|Make/ })).toBeNull()
    expect(screen.queryByLabelText('Follow a source')).toBeNull()
    expect(calls.some((c) => c.path.endsWith('/hold'))).toBe(false)
  })
})

describe('a passthrough channel', () => {
  const up = (name: string, more: object = {}) => ({ name, kind: 'duckdb-core', mode: 'mirror', fetch: 'eager' as const, visibility: 'public', ...more })

  it('follows a public DuckDB core upstream, eager or bundle mode, without a hold', () => {
    expect(passthroughUpstreams([
      up('core'), up('air', { mode: 'bundle', fetch: undefined }), up('lazy', { fetch: 'lazy' }), up('shy', { visibility: 'private' }),
      up('held', { hold: '24h0m0s' }), up('comm', { kind: 'duckdb-community' }), up('pull', { mode: 'pull-through', fetch: undefined }),
    ])).toEqual(['air', 'core'])
  })

  it('names the upstream it follows when one is chosen', () => {
    expect(channelBody('autoload', 'passthrough', 'core')).toEqual({ name: 'autoload', kind: 'passthrough', upstream: 'core' })
    expect(channelBody('autoload', 'passthrough', '')).toEqual({ name: 'autoload', kind: 'passthrough' })
    expect(channelBody('beta', 'signed', 'core')).toEqual({ name: 'beta', kind: 'signed' })
  })
})

describe("an upstream's own DuckDB versions", () => {
  it('are sent when chosen, sorted; none chosen is the server’s', () => {
    const form: UpstreamForm = { name: 'core', kind: 'duckdb-core', channel: 'prod', mode: 'mirror', fetch: 'eager', visibility: 'private', prefix: '', keys: '',
      names: 'json', credential: '', revocations: false }
    expect(upstreamBody(form, ['linux_amd64']).duckdb_versions).toBeUndefined()
    expect(upstreamBody({ ...form, duckdbVersions: [] }, ['linux_amd64']).duckdb_versions).toBeUndefined()
    expect(upstreamBody({ ...form, duckdbVersions: ['v2.1.0', 'v2.0.0'] }, ['linux_amd64']).duckdb_versions).toEqual(['v2.0.0', 'v2.1.0'])
  })
})

describe("a promote holder's placement", () => {
  it("offers the channel's source of the name first, then the others, newest first", () => {
    expect(releaseSources([
      { source: 'tenant', selected: false }, { source: 'publisher:ci', selected: true }, { source: 'upstream:(removed)', selected: false },
      { source: 'publisher:old', selected: false },
    ])).toEqual(['publisher:ci', 'publisher:old', 'tenant'])
  })

  function placing(status = 201) {
    return api((c) => (c.method === 'POST' ? json({ releases: [] }, status)
      : c.path.endsWith('/channels') ? json({ channels: [{ name: 'staging', kind: 'signed' }, { name: 'prod', kind: 'signed' }, { name: 'auto', kind: 'passthrough' }] })
        : json({ releases: [{ version: '1.0', source: 'publisher:ci', selected: true }] })))
  }

  it('places a version from a source, the channel’s source of the name filled in', async () => {
    const calls = placing()
    tenant(<PlaceButton channel="prod" ext="geo" />, new Perms(false, [g(['promote'], { channel: 'prod' })]))
    fireEvent.click(await screen.findByRole('button', { name: 'Place…' }))
    const dialog = screen.getByRole('dialog')
    await waitFor(() => expect((within(dialog).getByLabelText('Source') as HTMLInputElement).value).toBe('publisher:ci'))
    expect(within(dialog).getByText(/previous channel of the order/)).toBeTruthy()
    fireEvent.change(within(dialog).getByLabelText('Version'), { target: { value: '1.1' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Place' }))
    expect(await screen.findByText('1.1 placed')).toBeTruthy()
    expect(calls.at(-1)).toMatchObject({ method: 'POST', path: '/api/v1/tenants/acme/channels/prod/extensions/geo/releases/place',
      body: { source: 'publisher:ci', version: '1.1' } })
  })

  it('says so when the version is placed already', async () => {
    placing(200)
    tenant(<PlaceButton channel="prod" ext="geo" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Place…' }))
    await waitFor(() => expect((screen.getByLabelText('Source') as HTMLInputElement).value).toBe('publisher:ci'))
    fireEvent.change(screen.getByLabelText('Version'), { target: { value: '1.0' } })
    fireEvent.click(screen.getByRole('button', { name: 'Place' }))
    expect(await screen.findByText('1.0 is placed already')).toBeTruthy()
  })

  it('reads nothing without promote on the name, and offers nothing in a passthrough channel', async () => {
    const calls = placing()
    tenant(<PlaceButton channel="prod" ext="geo" />, new Perms(false, [g(['admin'], { channel: 'prod' })]))
    expect(calls).toEqual([])
    expect(screen.queryByRole('button', { name: 'Place…' })).toBeNull()
    cleanup()
    tenant(<PlaceButton channel="auto" ext="geo" />)
    await waitFor(() => expect(calls.length).toBe(2))
    expect(screen.queryByRole('button', { name: 'Place…' })).toBeNull()
  })
})
