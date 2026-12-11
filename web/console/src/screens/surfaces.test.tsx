import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { HomeProvider } from '../lib/home'
import { Client } from '../lib/http'
import { type ChannelReads, actsManual, followMode, queue } from '../lib/queue'
import { Channel } from './Channel'
import { Channels, channelBody, passthroughUnfit, passthroughUpstreams, unfitWords } from './Channels'
import { Sources, findSources, followBody, followWords, keptFollowWords } from './Sources'
import { MatrixVersions, UpstreamPage, Upstreams, UpstreamsAreaProvider, matrixChoices, matrixWords, relays, serverVersionsWords, upstreamBody,
  type Upstream, type UpstreamForm } from './Upstreams'

// Spec 0053 phase 4c: the console's surfaces for phases 4a and 4b: a follow's mode (set, changed,
// shown, and what the queue reads of it), a passthrough channel following an existing upstream (and
// following one again once its upstream is gone), an upstream's own DuckDB versions. Phase 4d: an
// upstream connected by a follow (the sources suggested to follow). Phase 5b-6 (P28): upstreams are
// the server's, in the server area, any tenant's channel follows one.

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

function tenant(ui: React.ReactNode, perms = new Perms(true)) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
  return render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>{ui}</TenantContext.Provider>
    </MemoryRouter>)
}

const serverClient = () => new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })

/** Renders an upstream's screen in the server area (spec 0053 phase 5b-6). */
function serverArea(ui: React.ReactNode) {
  return render(<MemoryRouter><UpstreamsAreaProvider value={{ client: serverClient(), base: '/server' }}>{ui}</UpstreamsAreaProvider></MemoryRouter>)
}

const channel = (name: string, more: Partial<ChannelReads> = {}): ChannelReads => ({ name, hold: '0s', follows: [], sources: [], ...more })

describe("a follow's mode", () => {
  it('is shown after its source when manual, and sent only when chosen', () => {
    expect(followWords({ source: 'upstream:core', mode: 'auto' })).toBe('upstream:core')
    expect(followWords({ source: 'upstream:core' })).toBe('upstream:core')
    expect(followWords({ source: 'tenant:acme', mode: 'manual' })).toBe('tenant:acme (manual)')
    expect(followBody('manual')).toEqual({ body: { mode: 'manual' } })
    expect(followBody('')).toEqual({})
    expect(keptFollowWords('manual')).toBe('keep its mode (manual)')
    expect(keptFollowWords(undefined)).toBe('auto (a new follow)')
  })

  it("makes a follow's rules act as the follow: manual while its follow is, auto while it is auto", () => {
    const rule = { mode: 'follow', source: 'tenant:acme' }
    const auto = channel('nightly', { follows: [{ source: 'tenant:acme', mode: 'auto', set_by: 'x', set_at: '' }] })
    const manual = channel('nightly', { follows: [{ source: 'tenant:acme', mode: 'manual', set_by: 'x', set_at: '' }] })
    const older = channel('nightly', { follows: [{ source: 'tenant:acme', set_by: 'x', set_at: '' }] }) // no mode: auto
    const none = channel('nightly')
    expect([followMode(auto, 'tenant:acme'), followMode(manual, 'tenant:acme'), followMode(older, 'tenant:acme'), followMode(none, 'tenant:acme')])
      .toEqual(['auto', 'manual', 'auto', undefined])
    expect([actsManual(auto, rule), actsManual(manual, rule), actsManual(older, rule), actsManual(none, rule)]).toEqual([false, true, false, true])
    // what waits under a manual follow's rule is a decision to make
    const waiting = { name: 'geo', source: 'tenant:acme', mode: 'follow', current: '1.0', waiting: '1.1', available: {} }
    const items = (c: ChannelReads) => queue({ entries: [{ source: 'tenant:acme', name: 'geo', versions: ['1.1', '1.0'], rules: { nightly: 'follow' } }],
      channels: [{ ...c, sources: [waiting] }], decisions: [], order: [] })
    expect(items(manual).some((i) => i.group === 'manual')).toBe(true)
    expect(items(auto).some((i) => i.group === 'manual')).toBe(false)
  })

  // a signed channel's sources, its hold and its follows
  function sources(follows: object[], kind = 'signed') {
    const calls = api((c) => (c.method === 'PUT' ? json({ source: 'tenant:acme', mode: (c.body as { mode?: string })?.mode ?? 'auto', set_by: 'x', set_at: '' })
      : c.path.endsWith('/follows') ? json({ follows }) : c.path.endsWith('/hold') ? json({ hold: '0s' }) : json({ sources: [] })))
    tenant(<Sources channel="nightly" kind={kind} />)
    return calls
  }

  // spec 0053 phase 4d: a rule that replaced a removed source shows the source still served (phase
  // 5c-1: named by its id, upstream-id:<id>, the form that reaches it, where no sources list names it)
  it('shows the removed source a rule replaced, served until its source places', async () => {
    api((c) => (c.path.endsWith('/follows') ? json({ follows: [] }) : c.path.endsWith('/hold') ? json({ hold: '0s' })
      : json({ sources: [{ name: 'acl', source: 'upstream:b-repo', mode: 'follow', current: '1.0', serving: 'upstream-id:u1',
        available: { 'upstream-id:u1': 1 } }] })))
    tenant(<Sources channel="nightly" kind="signed" />)
    const row = await screen.findByRole('row', { name: /acl/ })
    expect(within(row).getByText(/serving/).textContent).toContain('upstream-id:u1')
    expect(within(row).getByText('1.0')).toBeTruthy()
  })

  it('is shown, and changed in its row', async () => {
    const calls = sources([{ source: 'tenant:acme', mode: 'manual', set_by: 'x', set_at: '' }])
    const card = (await screen.findByRole('heading', { name: 'Follows' })).closest('section')!
    const row = await within(card).findByRole('row', { name: /tenant:acme/ })
    expect(within(row).getByText('manual')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: 'Make auto…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Make auto' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/nightly/follows/tenant:acme', body: { mode: 'auto' } })
  })

  it('is kept when a source followed already is followed again without one', async () => {
    const calls = sources([{ source: 'tenant:acme', mode: 'manual', set_by: 'x', set_at: '' }])
    fireEvent.change(await screen.findByLabelText('Follow a source'), { target: { value: 'tenant:acme' } })
    const mode = screen.getByLabelText('Follow mode') as HTMLSelectElement
    expect(mode.value).toBe('')
    expect(mode.options[mode.selectedIndex].text).toBe('keep its mode (manual)')
    fireEvent.click(screen.getByRole('button', { name: 'Follow' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')?.body).toBeUndefined()
  })

  it('is chosen when a source is followed', async () => {
    const calls = sources([])
    fireEvent.change(await screen.findByLabelText('Follow a source'), { target: { value: 'tenant:acme' } })
    fireEvent.change(screen.getByLabelText('Follow mode'), { target: { value: 'manual' } })
    fireEvent.click(screen.getByRole('button', { name: 'Follow' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/nightly/follows/tenant:acme', body: { mode: 'manual' } })
  })

  it("of a passthrough channel's one follow is shown, never changed", async () => {
    const calls = sources([{ source: 'upstream:core', mode: 'auto', set_by: 'x', set_at: '' }], 'passthrough')
    const card = (await screen.findByRole('heading', { name: 'Follows' })).closest('section')!
    const row = await within(card).findByRole('row', { name: /upstream:core/ })
    expect(within(row).getByText('auto')).toBeTruthy()
    expect(within(card).queryByRole('button', { name: /Unfollow|Make/ })).toBeNull()
    expect(screen.queryByLabelText('Follow a source')).toBeNull()
    expect(within(card).getByText(/at most one follow/)).toBeTruthy()
    expect(calls.some((c) => c.path.endsWith('/hold'))).toBe(false)
  })

  it("is never offered to a passthrough channel while its follows are read, nor before its kind is known", async () => {
    let answer: (r: Response) => void = () => {}
    const pending = new Promise<Response>((resolve) => { answer = resolve })
    api((c) => (c.path.endsWith('/follows') ? pending as unknown as Response : json({ sources: [] })))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    const ui = (kind?: string) => (
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(true), api: '/tenants/acme', base: '/t/acme' }}>
          <Sources channel="autoload" kind={kind} />
        </TenantContext.Provider>
      </MemoryRouter>)
    const { rerender } = render(ui(undefined))
    await screen.findByText('No extensions in this channel yet.')
    rerender(ui('passthrough'))
    await screen.findByRole('heading', { name: 'Follows' })
    expect(screen.queryByLabelText('Follow a source')).toBeNull()
    answer(json({ follows: [{ source: 'upstream:core', mode: 'auto', set_by: 'x', set_at: '' }] }))
    await screen.findByRole('row', { name: /upstream:core/ })
    expect(screen.queryByLabelText('Follow a source')).toBeNull()
  })

  it('of a passthrough channel whose upstream is gone is offered again, without a mode', async () => {
    const calls = sources([], 'passthrough')
    fireEvent.change(await screen.findByLabelText('Follow a source'), { target: { value: 'upstream:core2' } })
    expect(screen.queryByLabelText('Follow mode')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Follow' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/nightly/follows/upstream:core2' })
    expect(calls.find((c) => c.method === 'PUT')?.body).toBeUndefined()
  })
})

describe('a passthrough channel', () => {
  const up = (name: string, more: object = {}) => ({ name, kind: 'duckdb-core', mode: 'mirror', fetch: 'eager' as const, visibility: 'public', ...more })

  it('follows a public DuckDB core upstream, eager or bundle mode; says why another does not fit', () => {
    expect(passthroughUnfit(up('core'))).toBe('')
    expect(unfitWords([up('shy', { visibility: 'private' }), up('lazy', { fetch: 'lazy' }), up('comm', { kind: 'duckdb-community' }), up('core')]))
      .toEqual(['lazy: a lazy mirror', 'shy: private'])
    expect(passthroughUpstreams([
      up('core'), up('air', { mode: 'bundle', fetch: undefined }), up('lazy', { fetch: 'lazy' }), up('shy', { visibility: 'private' }),
      up('comm', { kind: 'duckdb-community' }), up('pull', { mode: 'pull-through', fetch: undefined }),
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
    const form: UpstreamForm = { name: 'core', kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', visibility: 'private', prefix: '', keys: '',
      names: 'json', credential: '' }
    expect(upstreamBody(form, ['linux_amd64']).duckdb_versions).toBeUndefined()
    expect(upstreamBody({ ...form, duckdbVersions: [] }, ['linux_amd64']).duckdb_versions).toBeUndefined()
    expect(upstreamBody({ ...form, duckdbVersions: ['v2.1.0', 'v2.0.0'] }, ['linux_amd64']).duckdb_versions).toEqual(['v2.0.0', 'v2.1.0'])
  })
})

describe('a new passthrough channel', () => {
  // spec 0053 phase 5b-5: the upstreams read from the sources the tenant reads (GET …/catalogue/sources);
  // phase 5b-6: every live upstream, the server's, none the tenant's own
  function channels(upstreams: { name: string; kind: string; mode: string; fetch?: string; visibility: string }[], status = 201) {
    const sources = [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true },
      { source: 'upstream-id:0190', kind: 'upstream', name: 'gone', removed: true },
      ...upstreams.map(({ name, ...u }) => ({ source: `upstream:${name}`, kind: 'upstream', name, upstream: u }))]
    return api((c) => (c.method === 'POST' ? (status === 201 ? json({ name: 'autoload', kind: 'passthrough' }, 201)
      : json({ status, title: 'Bad Request', detail: 'a passthrough channel\'s releases are public' }, status))
      : c.path.endsWith('/catalogue/sources') ? json({ sources }) : json({ channels: [] })))
  }
  const up = (name: string, more: object = {}) => ({ name, kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', visibility: 'public', ...more })

  it('offers only the upstreams that fit, and says why none does', async () => {
    channels([up('shy', { visibility: 'private' }), up('comm', { kind: 'duckdb-community' })])
    tenant(<Channels />)
    fireEvent.click(await screen.findByRole('button', { name: 'New channel' }))
    fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'passthrough' } })
    expect(await screen.findByText(/No upstream can be its follow/)).toBeTruthy()
    expect(screen.getByText(/shy: private/)).toBeTruthy()
    expect(screen.queryByLabelText('Follows upstream')).toBeNull()
  })

  it('names the chosen upstream, and shows a refusal as kista words it', async () => {
    const calls = channels([up('core'), up('shy', { visibility: 'private' })], 400)
    tenant(<Channels />)
    fireEvent.click(await screen.findByRole('button', { name: 'New channel' }))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'autoload' } })
    fireEvent.change(screen.getByLabelText('Kind'), { target: { value: 'passthrough' } })
    const sel = await screen.findByLabelText('Follows upstream') as HTMLSelectElement
    expect([...sel.options].map((o) => o.value)).toEqual(['', 'core'])
    expect(screen.queryByText(/the tenant has none/)).toBeNull()
    fireEvent.change(sel, { target: { value: 'core' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    expect(await screen.findByText(/releases are public/)).toBeTruthy()
    expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ name: 'autoload', kind: 'passthrough', upstream: 'core' })
  })
})

describe("an upstream's DuckDB versions card", () => {
  const registered = [{ name: 'v2.0.0', kind: 'release' }, { name: 'v2.1.0', kind: 'release' }, { name: 'abc123', kind: 'dev' }]
  const u = { name: 'core', kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', duckdb_versions: ['v2.0.0'], etag: '"v3"' } as unknown as Upstream

  it('offers a development build to a repository only, and words the matrix by mode', () => {
    expect(matrixChoices(registered, 'duckdb-core')).toEqual(['v2.0.0', 'v2.1.0'])
    expect(matrixChoices(registered, 'repository')).toEqual(['v2.0.0', 'v2.1.0', 'abc123'])
    expect(serverVersionsWords('duckdb-community')).toBe('the server’s release versions')
    expect(serverVersionsWords('repository')).toBe('the server’s registered versions')
    expect(matrixWords({ mode: 'bundle' })).not.toMatch(/run fetches/)
    expect(matrixWords({ mode: 'mirror', fetch: 'lazy' })).toMatch(/first request/)
    expect(matrixWords({ mode: 'pull-through' })).toMatch(/request/)
    expect(matrixWords({ mode: 'mirror', fetch: 'eager' })).toMatch(/A run fetches/)
  })

  it("sends [] for the server's at the upstream's ETag, and keeps a refusal shown", async () => {
    const calls = api((c) => (c.method === 'POST' ? json({ status: 412, title: 'Precondition Failed' }, 412) : json({ duckdb_versions: registered })))
    let reloads = 0
    serverArea(<MatrixVersions u={u} path="/upstreams/core" etag='"v3"' onChanged={() => reloads++} />)
    expect(await screen.findByText('v2.1.0')).toBeTruthy()
    expect(screen.queryByText('abc123')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'The server’s' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    const post = calls.find((c) => c.method === 'POST')!
    expect(post.path).toBe('/api/v1/upstreams/core/duckdb-versions')
    expect(post.body).toEqual({ duckdb_versions: [] })
    expect(post.headers['If-Match']).toBe('"v3"')
    expect(await screen.findByText(/changed meanwhile/)).toBeTruthy()
    expect(reloads).toBeGreaterThan(0)
  })
})

describe('an upstream connected by a follow (spec 0053 phase 4d)', () => {
  const up = (name: string, more: Partial<Upstream> = {}) => ({ name, kind: 'duckdb-core', mode: 'mirror', fetch: 'eager' as const, visibility: 'public', ...more })
  const choices = () => [...document.querySelectorAll('#follow-choices option')].map((o) => o.getAttribute('value'))

  // a channel's Sources tab: its rules (one naming upstream:old), follows, hold; every source (spec 0053
  // phase 5b-5: the tenants and the upstreams, a removed one among them; phase 5b-6: every upstream is
  // the server's, none the tenant's own)
  const source = (u: ReturnType<typeof up>) => {
    const { name, ...rest } = u
    return { source: `upstream:${name}`, kind: 'upstream', name, upstream: rest }
  }
  function sources(kind: string, perms?: Perms) {
    const calls = api((c) => (c.path.endsWith('/follows') ? json({ follows: [] }) : c.path.endsWith('/hold') ? json({ hold: '0s' })
      : c.path.endsWith('/catalogue/sources') ? json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true },
        { source: 'tenant:beta', kind: 'tenant', name: 'beta' }, { source: 'upstream-id:0190', kind: 'upstream', name: 'gone', removed: true },
        source(up('core')), source(up('lazy', { fetch: 'lazy' })), source(up('comm', { kind: 'duckdb-community' })), source(up('edge'))] })
        : json({ sources: [{ name: 'geo', source: 'upstream:old', mode: 'manual', available: { 'upstream:old': 1 } }] })))
    tenant(<Sources channel="prod" kind={kind} />, perms)
    return calls
  }

  it('suggests the live tenants and every live upstream to follow, with the sources its rules name (spec 0053 phase 5b-6)', async () => {
    sources('signed')
    await screen.findByLabelText('Follow a source')
    await waitFor(() => expect(choices()).toEqual(['tenant:acme', 'tenant:beta', 'upstream:comm', 'upstream:core', 'upstream:edge', 'upstream:lazy',
      'upstream:old']))
  })

  it('suggests to a passthrough channel the upstreams it may follow only', async () => {
    sources('passthrough')
    await screen.findByLabelText('Follow a source')
    await waitFor(() => expect(choices()).toContain('upstream:core'))
    expect(choices()).toContain('upstream:edge')
    expect(choices()).not.toContain('upstream:lazy')
    expect(choices()).not.toContain('upstream:comm')
    expect(choices()).not.toContain('tenant:acme')
    expect(choices()).not.toContain('upstream-id:0190')
  })

  // spec 0053 phase 5c-3 (P34): the sources list is a channel's administrators' too, so its choices are
  // offered as the catalogue's + Rule… is: to a signed channel's administrators
  it("suggests a signed channel's administrator every live source, as a tenant administrator", async () => {
    const calls = sources('signed', new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }]))
    await screen.findByLabelText('Follow a source')
    await waitFor(() => expect(choices()).toEqual(['tenant:acme', 'tenant:beta', 'upstream:comm', 'upstream:core', 'upstream:edge', 'upstream:lazy',
      'upstream:old']))
    expect(calls.some((c) => c.path.endsWith('/catalogue/sources'))).toBe(true)
  })

  it("reads no list for another channel's administrator, nor a channel's extension administrator", async () => {
    for (const grant of [{ channel: 'staging' }, { channel: 'prod', extension: 'geo' }]) {
      const calls = sources('signed', new Perms(false, [{ principal: 'p', verbs: ['admin'], ...grant }]))
      await screen.findByLabelText('Follow a source')
      await waitFor(() => expect(choices()).toEqual(['upstream:old'])) // the rules' sources, read with the list
      expect(calls.some((c) => c.path.endsWith('/catalogue/sources'))).toBe(false)
      cleanup()
    }
  })

  // a passthrough channel's upstream is a tenant administrator's choice (the API refuses its channel's
  // administrators): its Follow form, and the list behind it, are offered to them only
  it("offers a passthrough channel's administrator no Follow form", async () => {
    const calls = sources('passthrough', new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }]))
    await screen.findByText('Follows no source.')
    await screen.findByText('geo') // the rules, read with the follows
    expect(screen.queryByLabelText('Follow a source')).toBeNull()
    expect(calls.some((c) => c.path.endsWith('/catalogue/sources'))).toBe(false)
  })
})

// Spec 0053 phase 5c-9: a channel's Sources tab for a server of many tenants: the Follow form's choices
// searched; a channel's administrator's + Rule… (spec 0041, P34), a source's names from the catalogue's
// read (phase 5c-3).
describe("a channel's sources, for a server of many tenants (spec 0053 phase 5c-9)", () => {
  const listed = [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true }, { source: 'tenant:beta', kind: 'tenant', name: 'beta' },
    { source: 'tenant:bethel', kind: 'tenant', name: 'bethel' }, { source: 'upstream-id:0190', kind: 'upstream', name: 'gone', removed: true },
    { source: 'upstream:core', kind: 'upstream', name: 'core', upstream: { kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', visibility: 'public' } }]
  // prod's one rule, geo from upstream:old; beta's catalogue lens and geo; a PUT answered as stored
  function sources(perms?: Perms, kind = 'signed') {
    const calls = api((c) => {
      if (c.method === 'PUT') return json({ name: c.path.split('/').at(-1), source: (c.body as { source: string }).source, available: {} })
      if (c.path.endsWith('/follows')) return json({ follows: [] })
      if (c.path.endsWith('/hold')) return json({ hold: '0s' })
      if (c.path.endsWith('/catalogue/sources')) return json({ sources: listed })
      if (c.path.endsWith('/catalogue')) {
        const src = new URLSearchParams(c.search).get('source')
        return json({ entries: src === 'tenant:beta' ? [{ source: 'tenant:beta', name: 'lens', versions: ['1.0'], rules: {} },
          { source: 'tenant:beta', name: 'geo', versions: ['2.0'], rules: {} }] : [] })
      }
      // zip: a name with releases and no rule, which no rule replaces
      return json({ sources: [{ name: 'geo', source: 'upstream:old', mode: 'manual', available: { 'upstream:old': 1 } },
        { name: 'zip', source: '', available: { 'upstream:old': 1 } }] })
    })
    tenant(<Sources channel="prod" kind={kind} />, perms)
    return calls
  }
  const prodAdmin = new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }])

  it('finds the choices containing a search, whatever its case', () => {
    const all = ['tenant:acme', 'tenant:beta', 'tenant:bethel', 'upstream:Core']
    expect(findSources(all, '')).toEqual(all)
    expect(findSources(all, '  ')).toEqual(all)
    expect(findSources(all, 'BET')).toEqual(['tenant:beta', 'tenant:bethel'])
    expect(findSources(all, ' core ')).toEqual(['upstream:Core'])
    expect(findSources(all, 'upstream:')).toEqual(['upstream:Core'])
    expect(findSources(all, 'zz')).toEqual([])
  })

  it('searches the Follow choices; one found fills the form, the focus on it', async () => {
    const calls = sources(prodAdmin)
    const search = await screen.findByRole('searchbox', { name: 'Find a source to follow' })
    expect(screen.queryByRole('list', { name: 'sources found' })).toBeNull() // nothing searched yet
    fireEvent.change(search, { target: { value: 'BET' } })
    const found = await screen.findByRole('list', { name: 'sources found' })
    expect(within(found).getAllByRole('button').map((b) => b.textContent)).toEqual(['tenant:beta', 'tenant:bethel'])
    fireEvent.click(within(found).getByRole('button', { name: 'Follow tenant:beta: fill the form' }))
    const field = screen.getByLabelText('Follow a source') as HTMLInputElement
    expect(field.value).toBe('tenant:beta')
    expect(document.activeElement).toBe(field)
    fireEvent.click(screen.getByRole('button', { name: 'Follow' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/prod/follows/tenant:beta' }))
    // a search that finds none says how a source not listed is followed; a colon kept, other marks not
    fireEvent.change(search, { target: { value: 'zz<' } })
    expect((search as HTMLInputElement).value).toBe('zz')
    expect(await screen.findByText(/No source suggested contains “zz”/)).toBeTruthy()
    fireEvent.change(search, { target: { value: 'upstream:co' } })
    expect(within(await screen.findByRole('list', { name: 'sources found' })).getAllByRole('button').map((b) => b.textContent)).toEqual(['upstream:core'])
  })

  it("gives a channel's administrator + Rule…: a live source, one of its names, a mode", async () => {
    const calls = sources(prodAdmin)
    fireEvent.click(await screen.findByRole('button', { name: '+ Rule…' }))
    const dialog = within(screen.getByRole('dialog'))
    const set = dialog.getByRole('button', { name: 'Set rule' }) as HTMLButtonElement
    expect(set.disabled).toBe(true)
    const source = dialog.getByLabelText('Source') as HTMLSelectElement
    await waitFor(() => expect([...source.options].map((o) => o.value)).toEqual(['', 'tenant:acme', 'tenant:beta', 'tenant:bethel', 'upstream:core']))
    expect((dialog.getByLabelText('Extension') as HTMLInputElement).disabled).toBe(true)
    fireEvent.change(source, { target: { value: 'tenant:beta' } })
    await waitFor(() => expect([...document.querySelectorAll('#rule-names option')].map((o) => o.getAttribute('value'))).toEqual(['geo', 'lens']))
    const read = calls.filter((c) => c.path.endsWith('/catalogue'))
    expect(read.map((c) => new URLSearchParams(c.search).get('source'))).toEqual(['tenant:beta'])
    expect(new URLSearchParams(read[0].search).has('type')).toBe(false) // the default type: none named
    expect(dialog.getByText('2 in the catalogue from tenant:beta; another may be typed')).toBeTruthy()
    // a name the channel has a rule for: replaced, and said so
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'geo' } })
    expect(dialog.getByText(/names/).textContent).toBe('Its rule for geo names upstream:old now (manual): this replaces it.')
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'zip' } })
    expect(dialog.queryByText(/this replaces it/)).toBeNull() // a name without a rule
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: ' lens ' } })
    expect(dialog.queryByText(/this replaces it/)).toBeNull()
    expect((dialog.getByLabelText('Mode') as HTMLSelectElement).value).toBe('manual')
    fireEvent.change(dialog.getByLabelText('Mode'), { target: { value: 'auto' } })
    fireEvent.click(set)
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/api/v1/tenants/acme/channels/prod/sources/lens',
      body: { source: 'tenant:beta', mode: 'auto' } }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.filter((c) => c.method === 'GET' && c.path.endsWith('/channels/prod/sources'))).toHaveLength(2) // read again
    // another opening starts afresh
    fireEvent.click(screen.getByRole('button', { name: '+ Rule…' }))
    expect((within(screen.getByRole('dialog')).getByLabelText('Extension') as HTMLInputElement).value).toBe('')
  })

  it("shows a refused rule in the dialog, which stays", async () => {
    api((c) => (c.method === 'PUT' ? json({ status: 400, title: 'Invalid', detail: 'lens: no such source' }, 400)
      : c.path.endsWith('/catalogue/sources') ? json({ sources: listed }) : c.path.endsWith('/catalogue') ? json({ entries: [] })
        : c.path.endsWith('/follows') ? json({ follows: [] }) : c.path.endsWith('/hold') ? json({ hold: '0s' }) : json({ sources: [] })))
    tenant(<Sources channel="prod" kind="signed" />)
    fireEvent.click(await screen.findByRole('button', { name: '+ Rule…' }))
    const dialog = within(screen.getByRole('dialog'))
    await waitFor(() => expect((dialog.getByLabelText('Source') as HTMLSelectElement).options.length).toBe(5))
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: 'upstream:core' } })
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'lens' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Set rule' }))
    expect(await dialog.findByText('lens: no such source')).toBeTruthy()
    expect(screen.getByRole('dialog')).toBeTruthy()
  })

  // the coordinator's review: + Rule… once the rules are read (a rule is never replaced unsaid); the
  // names kept with their source; the channel's type; a change reads the home's reads again
  it('offers + Rule… only once the channel\'s rules are read', async () => {
    let answer: ((r: Response) => void) | undefined
    api((c) => (c.path.endsWith('/channels/prod/sources') ? new Promise<Response>((r) => { answer = r }) as unknown as Response
      : c.path.endsWith('/follows') ? json({ follows: [] }) : c.path.endsWith('/hold') ? json({ hold: '0s' }) : json({ sources: listed })))
    tenant(<Sources channel="prod" kind="signed" />)
    await waitFor(() => expect(answer).toBeDefined())
    expect(screen.queryByRole('button', { name: '+ Rule…' })).toBeNull()
    answer!(json({ sources: [{ name: 'geo', source: 'upstream:old', mode: 'manual', available: {} }] }))
    expect(await screen.findByRole('button', { name: '+ Rule…' })).toBeTruthy()
  })

  it("keeps a source's names with it, and reads them of the channel's type", async () => {
    const pending: ((r: Response) => void)[] = []
    const calls = api((c) => {
      if (c.path.endsWith('/catalogue')) {
        const src = new URLSearchParams(c.search).get('source')
        if (src === 'upstream:core') return new Promise<Response>((r) => { pending.push(r) }) as unknown as Response
        return json({ entries: [{ source: 'tenant:beta', name: 'lens', versions: ['1.0'], rules: {} }] })
      }
      return c.path.endsWith('/catalogue/sources') ? json({ sources: listed }) : c.path.endsWith('/follows') ? json({ follows: [] })
        : c.path.endsWith('/hold') ? json({ hold: '0s' }) : json({ sources: [] })
    })
    tenant(<Sources channel="prod" kind="signed" packageType="test_package" />)
    fireEvent.click(await screen.findByRole('button', { name: '+ Rule…' }))
    const dialog = within(screen.getByRole('dialog'))
    const source = dialog.getByLabelText('Source') as HTMLSelectElement
    await waitFor(() => expect(source.options.length).toBe(5))
    const names = () => [...document.querySelectorAll('#rule-names option')].map((o) => o.getAttribute('value'))
    fireEvent.change(source, { target: { value: 'tenant:beta' } })
    await waitFor(() => expect(names()).toEqual(['lens']))
    const read = calls.find((c) => c.path.endsWith('/catalogue'))!
    expect(Object.fromEntries(new URLSearchParams(read.search))).toEqual({ source: 'tenant:beta', type: 'test_package' })
    fireEvent.change(source, { target: { value: 'upstream:core' } })
    await waitFor(() => expect(pending).toHaveLength(1))
    expect(names()).toEqual([])
    expect(dialog.getByText('reading its names…')).toBeTruthy()
    pending[0](json({ status: 500, title: 'Internal Server Error', detail: 'core is away' }, 500))
    expect(await dialog.findByText('core is away')).toBeTruthy()
    fireEvent.change(source, { target: { value: 'tenant:beta' } })
    await waitFor(() => expect(dialog.queryByText('core is away')).toBeNull())
  })

  it("reads a source's names of the channel's own type from its page's Sources tab", async () => {
    const calls = api((c) => {
      if (c.path === '/api/v1/tenants/acme/channels/drivers') return json({ name: 'drivers', kind: 'signed', package_type: 'test_package', duckdb_versions: [] })
      if (c.path.endsWith('/catalogue/sources')) return json({ sources: listed })
      if (c.path.endsWith('/catalogue')) return json({ entries: [{ source: 'tenant:beta', name: 'pg', versions: ['1.0'], rules: {} }] })
      if (c.path.endsWith('/follows')) return json({ follows: [] })
      if (c.path.endsWith('/hold')) return json({ hold: '0s' })
      if (c.path.endsWith('/sources')) return json({ sources: [] })
      return json({}, 404)
    })
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/channels/drivers?tab=sources']}>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <Routes><Route path="/t/acme/channels/:c" element={<Channel />} /></Routes>
        </TenantContext.Provider>
      </MemoryRouter>)
    fireEvent.click(await screen.findByRole('button', { name: '+ Rule…' }))
    const dialog = within(screen.getByRole('dialog'))
    await waitFor(() => expect((dialog.getByLabelText('Source') as HTMLSelectElement).options.length).toBe(5))
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: 'tenant:beta' } })
    await waitFor(() => expect(calls.some((c) => c.path.endsWith('/catalogue'))).toBe(true))
    expect(Object.fromEntries(new URLSearchParams(calls.find((c) => c.path.endsWith('/catalogue'))!.search))).toEqual({ source: 'tenant:beta', type: 'test_package' })
  })

  it("reads the home's reads again after a rule is set, changed or cleared, and a version placed", async () => {
    const calls = api((c) => {
      if (c.method === 'PUT') return json({ name: c.path.split('/').at(-1), source: (c.body as { source: string }).source, available: {} })
      if (c.method === 'DELETE') return new Response(null, { status: 204 })
      if (c.path.endsWith('/catalogue/sources')) return json({ sources: listed })
      if (c.path.endsWith('/catalogue')) return json({ entries: [] })
      if (c.path.endsWith('/follows')) return json({ follows: [] })
      if (c.path.endsWith('/hold')) return json({ hold: '0s' })
      if (c.path.endsWith('/channels')) return json({ channels: [] })
      if (c.path.endsWith('/decisions')) return json({ decisions: [] })
      if (c.path.endsWith('/channel-order')) return json({ order: [] })
      return json({ sources: [{ name: 'geo', source: 'upstream:old', mode: 'manual', available: { 'upstream:old': 1 } }] })
    })
    tenant(<HomeProvider><Sources channel="prod" kind="signed" /></HomeProvider>)
    const homeReads = () => calls.filter((c) => c.method === 'GET' && c.path.endsWith('/channel-order')).length
    await waitFor(() => expect(homeReads()).toBe(1))
    // + Rule…
    fireEvent.click(await screen.findByRole('button', { name: '+ Rule…' }))
    let dialog = within(screen.getByRole('dialog'))
    await waitFor(() => expect((dialog.getByLabelText('Source') as HTMLSelectElement).options.length).toBe(5))
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: 'upstream:core' } })
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'httpfs' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Set rule' }))
    await waitFor(() => expect(homeReads()).toBe(2))
    // Change…
    fireEvent.click(within(screen.getByRole('group', { name: 'geo source actions' })).getByRole('button', { name: 'Change…' }))
    dialog = within(screen.getAllByRole('dialog').find((d) => d.textContent?.includes('The rule for geo'))!)
    fireEvent.click(dialog.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(homeReads()).toBe(3))
    // Place… (a server administrator holds promote)
    fireEvent.click(within(screen.getByRole('group', { name: 'geo source actions' })).getByRole('button', { name: 'Place…' }))
    dialog = within(screen.getAllByRole('dialog').find((d) => d.textContent?.includes('Place geo'))!)
    fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Place' }))
    await waitFor(() => expect(homeReads()).toBe(4))
    // Clear…
    fireEvent.click(within(screen.getByRole('group', { name: 'geo source actions' })).getByRole('button', { name: 'Clear…' }))
    dialog = within(screen.getAllByRole('dialog').find((d) => d.textContent?.includes('Clear the source of geo'))!)
    fireEvent.click(dialog.getByRole('button', { name: 'Clear' }))
    await waitFor(() => expect(homeReads()).toBe(5))
    expect(calls.filter((c) => c.method !== 'GET').map((c) => [c.method, c.path.split('/').slice(-2).join('/')]))
      .toEqual([['PUT', 'sources/httpfs'], ['PUT', 'sources/geo'], ['POST', 'releases/place'], ['DELETE', 'sources/geo']])
  })

  it("offers + Rule… to no one else: another channel's administrator, an extension's, a passthrough channel", async () => {
    for (const [perms, kind] of [[new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'staging' }]), 'signed'],
      [new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod', extension: 'geo' }]), 'signed'],
      [new Perms(true), 'passthrough']] as const) {
      sources(perms, kind)
      await screen.findByText('geo')
      expect(screen.queryByRole('button', { name: '+ Rule…' })).toBeNull()
      cleanup()
    }
  })
})

describe("the server's upstreams (spec 0053 phase 5b-6, P28)", () => {
  const upstream = (name: string, more: Partial<Upstream> = {}): Upstream => ({
    name, kind: 'repository', prefix: 'https://ext.example/acme/prod', mode: 'mirror', fetch: 'eager', visibility: 'private', state: 'active',
    run: 'idle', keys: ['sha256:' + 'a'.repeat(64)], platforms: ['linux_amd64'], extensions: [], created_at: '', created_by: 'server', etag: '"v1"', ...more,
  })

  it('lists them from the server\'s route, each linked in the server area', async () => {
    const calls = api(() => json({ upstreams: [upstream('paid')] }))
    render(<MemoryRouter><Upstreams client={serverClient()} root="/server" /></MemoryRouter>)
    const link = await screen.findByRole('link', { name: 'paid' })
    expect(link.getAttribute('href')).toBe('/server/upstreams/paid')
    expect(calls.every((c) => c.path === '/api/v1/upstreams')).toBe(true)
  })

  function page(u: Upstream, relay?: unknown) {
    const calls = api((c) => (c.path === '/api/v1/upstreams/' + u.name ? json(u)
      : c.path.endsWith('/licenses/sync') ? json({ last_run_at: '2026-12-10T10:00:00Z', result: null }, 202)
        : c.path.endsWith('/licenses') ? json(relay ?? { result: null })
          : c.path.endsWith('/duckdb-versions') ? json({ duckdb_versions: [] }) : c.path.endsWith('/extensions') ? json({ extensions: [] })
            : json({ cells: [] })))
    render(
      <MemoryRouter initialEntries={[`/server/upstreams/${u.name}`]}>
        <Routes><Route path="/server/upstreams/:name" element={<UpstreamPage client={serverClient()} root="/server" />} /></Routes>
      </MemoryRouter>)
    return calls
  }

  it("shows a credentialed repository's licence relay and syncs it, on the server's routes; no followers are read", async () => {
    const calls = page(upstream('paid', { credential: 'enterest' }), { last_run_at: '2026-12-10T09:00:00Z',
      result: { counts: { received: 2, stored: 1 }, refused: [{ name: 'geo', id: 'l1', rule: 'not_supplied', reason: 'no build' }] } })
    expect(await screen.findByText('Licence relay')).toBeTruthy()
    expect(await screen.findByText(/received 2 · stored 1/)).toBeTruthy()
    expect(screen.getByText('not_supplied')).toBeTruthy()
    expect(screen.queryByText('Followed by')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Sync licences' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')?.path).toBe('/api/v1/upstreams/paid/licenses/sync')
    expect(calls.every((c) => !c.path.includes('/tenants/'))).toBe(true)
  })

  it('relays only from a repository with a credential, outside bundle mode', async () => {
    expect(relays(upstream('paid', { credential: 'enterest' }))).toBe(true)
    expect(relays(upstream('open'))).toBe(false)
    expect(relays(upstream('air', { mode: 'bundle', credential: 'enterest' }))).toBe(false)
    expect(relays({ kind: 'duckdb-core', mode: 'mirror', credential: 'x' })).toBe(false)
    page(upstream('open'))
    expect(await screen.findByText('Cells')).toBeTruthy()
    expect(screen.queryByText('Licence relay')).toBeNull()
  })
})
