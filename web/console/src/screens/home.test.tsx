import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Perms, TenantContext } from '../lib/context'
import { HomeProvider, homeSources } from '../lib/home'
import { Client } from '../lib/http'
import { type ChannelReads, type Decision, type HomeReads, cellOf, decisionBody, queue } from '../lib/queue'
import type { CatalogueEntry } from './Catalogue'
import { Catalogue, CatalogueNamePage, readOnDemand, ruleChanges, sourceOptions, whatHappens } from './Catalogue'
import { Decisions } from './Decisions'
import { Events, kindParam, families } from './Events'
import { servingKinds } from './Channel'
import { whatItIs } from './Blocks'
import { tenantSections } from './TenantArea'

// The catalogue as the tenant's home and the decision queue (spec 0041): the matrix's cells and the
// queue's groups from fixtures, Skip and Dismiss as decisions, Place for a waiting version, the home
// by the caller's grants.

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

const now = Date.now()
const hours = (h: number) => new Date(now + h * 3600_000).toISOString()

const entry = (source: string, name: string, more: Partial<CatalogueEntry> = {}): CatalogueEntry =>
  ({ source, name, versions: ['1.0'], rules: {}, ...more })

const channel = (name: string, more: Partial<ChannelReads> = {}): ChannelReads => ({ name, hold: '0s', follows: [], sources: [], ...more })

const decision = (d: Partial<Decision>): Decision => ({ id: 'd1', kind: 'skip', source: 'upstream:ci', name: 'acl', decided_by: 'x', decided_at: '', etag: '"v1"', ...d })

// prod: acl manual with 0.4.0 waiting, geo auto waiting for prod's delay, h3 from another source;
// nightly follows ci; a failed placement of maps; the catalogue: acl, geo (taken by prod only), maps
// (taken nowhere), a removed upstream's entry and a deleted tenant's (spec 0053 phase 5c-1: named
// upstream-id:<id> and tenant:<name>, the sources list telling the latter removed)
function reads(decisions: Decision[] = []): HomeReads {
  return {
    entries: [
      entry('upstream:ci', 'acl', { rules: { prod: 'manual', nightly: 'follow' } }),
      entry('upstream:ci', 'geo', { rules: { prod: 'auto' } }),
      entry('tenant:acme', 'maps'),
      entry('upstream-id:u1', 'old'),
      entry('tenant:gone', 'older'),
    ],
    sources: [{ source: 'tenant:gone', kind: 'tenant', name: 'gone', removed: true }],
    channels: [
      channel('nightly', {
        follows: [{ source: 'upstream:ci', set_by: 'x', set_at: '' }],
        sources: [{ name: 'acl', source: 'upstream:ci', mode: 'follow', current: '0.3.0', available: {} }],
      }),
      channel('prod', {
        hold: '24h0m0s',
        sources: [
          { name: 'acl', source: 'upstream:ci', mode: 'manual', current: '0.3.0', waiting: '0.4.0', available: {} },
          { name: 'geo', source: 'upstream:ci', mode: 'auto', waits_until: hours(3), available: {} },
          { name: 'h3', source: 'upstream:community', mode: 'auto', available: {} },
          { name: 'maps', source: 'tenant:acme', mode: 'manual', outcome: '1.0 linux_amd64 v2.0.0: the body is blocked in this tenant', available: {} },
        ],
      }),
    ],
    decisions,
    order: [],
  }
}

describe('the matrix', () => {
  it("shows a channel's rule, what waits less a skip, another source's rule and nothing", () => {
    const r = reads()
    const [nightly, prod] = r.channels
    expect(cellOf(entry('upstream:ci', 'acl'), prod, [])).toEqual({ kind: 'rule', mode: 'manual', current: '0.3.0', waiting: '0.4.0', waitsUntil: undefined, outcome: undefined })
    expect(cellOf(entry('upstream:ci', 'acl'), prod, [decision({ channel: 'prod', version: '0.4.0' })])).toMatchObject({ kind: 'rule', waiting: undefined })
    expect(cellOf(entry('upstream:ci', 'h3'), prod, [])).toEqual({ kind: 'other', source: 'upstream:community' })
    expect(cellOf(entry('upstream:ci', 'hello'), nightly, [])).toEqual({ kind: 'none' }) // spec 0053 phase 4d: a follow's skip is an event
    expect(cellOf(entry('tenant:acme', 'zzz'), nightly, [])).toEqual({ kind: 'none' })
  })

  it('lists the changes a rule editor saves, one per changed channel', () => {
    const rules = { prod: { source: 'upstream:ci', mode: 'manual' }, nightly: undefined, dev: { source: 'tenant:acme', mode: 'manual' } }
    expect(ruleChanges(rules, { prod: { source: 'upstream:ci', mode: 'auto' }, nightly: { source: '', mode: '' }, dev: { source: 'tenant:acme', mode: 'manual' } }))
      .toEqual([{ channel: 'prod', body: { source: 'upstream:ci', mode: 'auto' }, from: 'upstream:ci manual', to: 'upstream:ci auto' }])
    expect(ruleChanges(rules, { nightly: { source: 'upstream:ci', mode: '' } }))
      .toEqual([{ channel: 'nightly', body: { source: 'upstream:ci' }, from: 'no rule', to: 'upstream:ci manual' }])
  })
})

describe('the queue', () => {
  const keys = (r: HomeReads) => queue(r, now).map((i) => `${i.group} ${'channel' in i ? i.channel ?? '' : ''} ${i.name}`.replace(/ +/g, ' '))

  it('gathers what waits: manual rules, holds ending within a day, names in no channel, failures', () => {
    // nightly follows ci: its acl rule acts as auto; acl is taken by every channel; the removed
    // sources' entries are left out
    expect(keys(reads())).toEqual([
      'manual prod acl',
      'holds prod geo', // the rule's waits_until (prod's delay), within a day
      'failed prod maps',
      'nochannel geo', // taken by prod only
      'nochannel maps',
    ])
  })

  it("a follow's rule acts as manual once the channel no longer follows the source", () => {
    const r = reads()
    r.channels[0].follows = []
    r.channels[0].sources[0].waiting = '0.4.0'
    expect(keys(r)).toContain('manual nightly acl')
  })

  it('a skip hides a version until a newer one waits', () => {
    const skip = decision({ channel: 'prod', version: '0.4.0' })
    expect(keys(reads([skip]))).not.toContain('manual prod acl')
    const newer = reads([skip])
    newer.channels[1].sources[0].waiting = '0.4.1'
    expect(keys(newer)).toContain('manual prod acl')
    // another channel's skip, or the tenant's, hides nothing
    expect(keys(reads([decision({ channel: 'nightly', version: '0.4.0' })]))).toContain('manual prod acl')
  })

  it('a dismissal hides an item until its situation changes', () => {
    const tenant = decision({ kind: 'dismiss', name: 'geo', situation: ['prod'] })
    expect(keys(reads([tenant]))).not.toContain('nochannel geo')
    const taken = reads([tenant])
    taken.entries[1].rules = { prod: 'auto', nightly: 'auto' }
    expect(keys(taken)).not.toContain('nochannel geo') // taken by every channel now
    taken.entries[1].rules = {}
    expect(keys(taken)).toContain('nochannel geo') // taken by none: another situation
  })

  it("writes Skip as the waiting version, Dismiss as the situation", () => {
    const items = queue(reads(), now)
    expect(decisionBody(items.find((i) => i.group === 'manual')!)).toEqual({ kind: 'skip', channel: 'prod', source: 'upstream:ci', name: 'acl', version: '0.4.0' })
    expect(decisionBody(items.find((i) => i.group === 'nochannel' && i.name === 'geo')!)).toEqual({ kind: 'dismiss', source: 'upstream:ci', name: 'geo', situation: ['prod'] })
    expect(decisionBody(items.find((i) => i.group === 'failed')!)).toBeNull()
  })

  it("says what a rule does next: nothing by itself under manual, the newest version once the channel's hold passed", () => {
    const e = { versions: ['1.2', '1.1'] }
    expect(whatHappens('manual', e, '1.1', '0s')).toBe('nothing is placed by itself: 1.2 waits for a placement by hand.')
    expect(whatHappens('auto', e, '1.2', '0s')).toMatch(/^nothing newer than 1.2 yet/)
    expect(whatHappens('auto', { versions: ['1.2'] }, undefined, '0s')).toBe("1.2 is placed at the placement pass's next look (within a minute).")
    // spec 0053: the one delay, the channel's
    expect(whatHappens('auto', e, '1.1', '24h0m0s')).toBe("1.2 is placed at the placement pass's look once the channel's hold, 24h after each build's arrival, has passed.")
    expect(whatHappens('auto', e, '1.1', '0s')).toBe("1.2 is placed at the placement pass's next look (within a minute).")
    expect(whatHappens('auto', e, '1.1', '24h0m0s', '2026-11-06T10:00:00Z')).toMatch(/^1.2 is placed at the placement pass's first look after /)
  })

  it("a rule's hold names its version (waits_for); without one, nothing is guessed", () => {
    const r = reads()
    r.channels[1].sources[1].waits_for = '2.0'
    const hold = queue(r, now).find((i) => i.group === 'holds' && 'channel' in i && i.channel === 'prod')
    expect(hold).toMatchObject({ name: 'geo', version: '2.0' })
    const unnamed = queue(reads(), now).find((i) => i.group === 'holds' && 'channel' in i && i.channel === 'prod')
    expect(unnamed && 'version' in unnamed ? unnamed.version : 'none').toBeUndefined()
  })
})

describe('the home', () => {
  const g = (verbs: string[], more: object = {}) => ({ principal: 'p', verbs, ...more })
  it("is the catalogue, with the decisions that wait, for a tenant administrator; a channel administrator's is Channels", () => {
    const admin = tenantSections(new Perms(false, [g(['admin'])]), '/t/acme', 3)
    expect(admin.slice(0, 3).map((t) => t.label)).toEqual(['Catalogue', 'Needs a decision', 'Channels'])
    expect(admin[1].badge).toBe(3)
    const chan = tenantSections(new Perms(false, [g(['admin'], { channel: 'prod' })]), '/t/acme')
    expect(chan[0].label).toBe('Channels')
    expect(chan.some((t) => t.label === 'Needs a decision' || t.label === 'Catalogue')).toBe(false)
  })

  it("names the events' families, and what a blocked body is", () => {
    expect(families(['release.add', 'release.yank', 'install', 'decision.set'])).toEqual(['decision.*', 'release.*'])
    expect(kindParam(['release.*'], 'release.yank')).toBe('release.*')
    expect(kindParam(['release.*'], 'block.add')).toBe('release.*,block.add')
    expect(kindParam([], '')).toBe('')
    expect(whatItIs([{ source: 'upstream:ci', name: 'tresor', version: '1.3.0', platform: 'linux_amd64', slot: 'v2.0.0' },
      { source: 'tenant:acme', name: 'tresor', version: '1.3.0', platform: 'linux_amd64', slot: 'v2.0.0' }])).toBe('tresor 1.3.0, linux_amd64, upstream:ci (+1)')
    expect(whatItIs([])).toBe('')
  })
})

type Call = { method: string; path: string; search: string; body?: unknown; headers: Record<string, string> }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

// the API of reads() and its decisions, kept as the server keeps them
function api(r: HomeReads, deleted = 204) {
  const calls: Call[] = []
  let ds = [...r.decisions]
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
    const c = { method: init?.method ?? 'GET', path: u.pathname.replace('/api/v1/tenants/acme', ''), search: u.search, body,
      headers: (init?.headers ?? {}) as Record<string, string> }
    calls.push(c)
    if (c.method === 'PUT' && c.path === '/decisions') {
      const d = { ...(body as object), id: `d${ds.length + 1}`, decided_by: 'tom', decided_at: '', etag: '"v1"' } as Decision
      ds = [...ds, d]
      return json(d, 201)
    }
    if (c.method === 'DELETE' && c.path.startsWith('/decisions/')) {
      if (deleted !== 204) return json({ status: deleted, title: 'Precondition Failed' }, deleted)
      ds = ds.filter((d) => `/decisions/${d.id}` !== c.path)
      return new Response(null, { status: 204 })
    }
    // spec 0053 phase 5b-5: the sources the tenant reads, its own marked (the home reads the catalogue
    // by its own and those its channels rule or follow); phase 5b-6: an upstream is the server's
    if (c.path === '/catalogue/sources') {
      return json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true },
        { source: 'upstream:ci', kind: 'upstream', name: 'ci' }, { source: 'upstream:community', kind: 'upstream', name: 'community' },
        { source: 'upstream-id:u1', kind: 'upstream', name: 'mirror', removed: true }, { source: 'tenant:gone', kind: 'tenant', name: 'gone', removed: true },
        { source: 'tenant:beta', kind: 'tenant', name: 'beta' }] })
    }
    if (c.method === 'PUT' && /^\/channels\/[^/]+\/sources\/[^/]+$/.test(c.path)) return json({ ...(body as object), name: c.path.split('/').at(-1) })
    // spec 0053 phase 5c-9 (P46): beta's own source, which no channel of acme's rules or follows, read on demand
    if (c.path === '/catalogue' && new URLSearchParams(c.search).getAll('source').join() === 'tenant:beta') {
      return json({ entries: [entry('tenant:beta', 'lens'), entry('tenant:beta', 'acl')] })
    }
    if (c.path === '/catalogue') return json({ entries: r.entries })
    if (c.path === '/licenses') return json({ licenses: [] })
    if (c.path === '/channels') return json({ channels: r.channels.map((x) => ({ name: x.name, kind: 'signed' })) })
    if (c.path === '/decisions') return json({ decisions: ds })
    if (c.path === '/channel-order') return json({ order: r.order })
    const m = /^\/channels\/([^/]+)\/(sources|follows|hold)$/.exec(c.path)
    const ch = r.channels.find((x) => x.name === m?.[1])
    if (m && ch) return json(m[2] === 'sources' ? { sources: ch.sources } : m[2] === 'follows' ? { follows: ch.follows } : { hold: ch.hold })
    return json({}, 404)
  }))
  return calls
}

function home(ui: React.ReactNode) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
  return render(
    <MemoryRouter>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
        <HomeProvider>{ui}</HomeProvider>
      </TenantContext.Provider>
    </MemoryRouter>)
}

describe('the pages', () => {
  // spec 0053 phase 5b-5 (the coordinator's review): the home reads the catalogue of the tenant's own
  // sources and those its channels rule or follow, not of every source, nor (phase 5c-1) a removed one
  // a rule still names: by its form, or by the sources list
  it('reads the catalogue by the sources the tenant has to do with', async () => {
    expect(homeSources(['tenant:acme', 'upstream:ci'], [
      { sources: [{ name: 'a', source: 'tenant:beta', mode: 'manual', available: {} }, { name: 'b', source: 'upstream-id:u1', mode: 'manual', available: {} },
        { name: 'c', available: {} }, { name: 'e', source: 'tenant:gone', mode: 'manual', available: {} }],
      follows: [{ source: 'tenant:gamma', set_by: 'x', set_at: '' }] },
      { sources: [{ name: 'd', source: 'upstream:ci', mode: 'auto', available: {} }], follows: [] },
    ] as Pick<ChannelReads, 'sources' | 'follows'>[], [{ source: 'tenant:gone', kind: 'tenant', name: 'gone', removed: true }]))
      .toEqual(['tenant:acme', 'tenant:beta', 'tenant:gamma', 'upstream:ci'])
    const calls = api(reads())
    home(<Catalogue />)
    await screen.findByRole('link', { name: 'acl' })
    const read = calls.find((c) => c.method === 'GET' && c.path === '/catalogue')!
    expect(new URLSearchParams(read.search).getAll('source')).toEqual(['tenant:acme', 'upstream:ci', 'upstream:community'])
  })

  // spec 0053 phase 5c-9 (P46): the home reads the sources the tenant has to do with (its queue covers
  // those); the source choice offers every source the tenant reads, one the home did not read read on
  // demand, its rows offering + Rule…
  it('offers every source the tenant reads, and reads one the home did not read on demand, its rows offering a rule', async () => {
    const calls = api(reads())
    home(<Catalogue />)
    await screen.findByRole('link', { name: 'acl' })
    const choice = screen.getByLabelText('source') as HTMLSelectElement
    expect([...choice.options].map((o) => o.value)).toEqual(['', 'tenant:acme', 'tenant:beta', 'tenant:gone', 'upstream-id:u1', 'upstream:ci', 'upstream:community'])
    expect(choice.options[0].text).toBe('The sources the tenant has to do with')
    const catalogue = () => calls.filter((c) => c.method === 'GET' && c.path === '/catalogue')
    expect(catalogue()).toHaveLength(1) // the home's read
    expect(screen.getByText(/as the tenant reads it/)).toBeTruthy()

    fireEvent.change(choice, { target: { value: 'tenant:beta' } })
    const lens = (await screen.findByRole('link', { name: 'lens' })).closest('tr')!
    expect(catalogue()).toHaveLength(2)
    expect(new URLSearchParams(catalogue()[1].search).getAll('source')).toEqual(['tenant:beta'])
    expect(within(lens).getByText('tenant:beta')).toBeTruthy()
    expect(within(lens).getAllByRole('button', { name: /^Add a rule for lens in / }).map((b) => b.getAttribute('aria-label')))
      .toEqual(['Add a rule for lens in nightly', 'Add a rule for lens in prod'])
    // beta's acl: prod and nightly serve acl from upstream:ci, each cell saying so
    const acl = screen.getByRole('link', { name: 'acl' }).closest('tr')!
    expect(within(acl).getAllByText('upstream:ci')).toHaveLength(2)
    // the home's queue is the home's sources': nothing of beta's waits
    expect(screen.getByText(/new versions under manual rules 1, holds ending within a day 1/)).toBeTruthy()

    // a rule set from it, then both reads again
    fireEvent.click(within(lens).getByRole('button', { name: 'Add a rule for lens in prod' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Set rule' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/channels/prod/sources/lens',
      body: { source: 'tenant:beta', mode: 'manual' } }))
    await waitFor(() => expect(catalogue()).toHaveLength(4))
    expect(catalogue().slice(2).map((c) => new URLSearchParams(c.search).getAll('source').join())).toContain('tenant:beta')

    // a source the home read: its entries filtered from the home's, nothing read
    fireEvent.change(choice, { target: { value: 'upstream:ci' } })
    await screen.findByRole('link', { name: 'geo' })
    expect(screen.queryByRole('link', { name: 'lens' })).toBeNull()
    expect(screen.queryByRole('link', { name: 'maps' })).toBeNull()
    expect(catalogue()).toHaveLength(4)
  })

  it("reads a source on demand only when the home did not read it, and says a failed read", async () => {
    const r = { ...reads(), own: ['tenant:acme'] }
    expect([readOnDemand('', r), readOnDemand('tenant:acme', r), readOnDemand('upstream:ci', r), readOnDemand('upstream:community', r),
      readOnDemand('tenant:beta', r), readOnDemand('tenant:gone', r), readOnDemand('upstream-id:u1', r), readOnDemand('tenant:beta', undefined)])
      .toEqual([false, false, false, false, true, true, true, false])
    expect(sourceOptions({ entries: [entry('upstream:x', 'a')], sources: [{ source: 'tenant:b', kind: 'tenant', name: 'b' }] })).toEqual(['tenant:b', 'upstream:x'])
    api(reads())
    vi.stubGlobal('fetch', ((f: typeof fetch) => vi.fn(async (input: string, init?: RequestInit) => (new URL(input).search.includes('tenant%3Abeta')
      ? json({ status: 500, title: 'Internal Server Error', detail: 'beta is away' }, 500) : f(input, init))))(fetch))
    home(<Catalogue />)
    await screen.findByRole('link', { name: 'acl' })
    fireEvent.change(screen.getByLabelText('source'), { target: { value: 'tenant:beta' } })
    expect(await screen.findByText('beta is away')).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'acl' })).toBeNull()
  })

  it("shows no other source's read, nor its failure, while the source chosen is read", async () => {
    api(reads())
    const pending: ((r: Response) => void)[] = []
    let betas = 0
    vi.stubGlobal('fetch', ((f: typeof fetch) => vi.fn(async (input: string, init?: RequestInit) => {
      const q = new URL(input).search
      if (q.includes('tenant%3Abeta') && ++betas > 1) return new Promise<Response>((r) => { pending.push(r) })
      if (q.includes('tenant%3Agone')) return new Promise<Response>((r) => { pending.push(r) })
      if (q.includes('upstream-id%3Au1')) return json({ status: 500, title: 'Internal Server Error', detail: 'u1 is away' }, 500)
      return f(input, init)
    }))(fetch))
    home(<Catalogue />)
    await screen.findByRole('link', { name: 'acl' })
    const choice = screen.getByLabelText('source')
    fireEvent.change(choice, { target: { value: 'tenant:beta' } })
    await screen.findByRole('link', { name: 'lens' })
    fireEvent.change(choice, { target: { value: 'tenant:gone' } })
    await waitFor(() => expect(pending).toHaveLength(1))
    expect(screen.queryByRole('link', { name: 'lens' })).toBeNull()
    expect(screen.queryByText('Nothing matches.')).toBeNull()
    expect(screen.getByText(/Loading/)).toBeTruthy()
    pending[0](json({ entries: [entry('tenant:gone', 'older')] }))
    const older = (await screen.findByRole('link', { name: 'older' })).closest('tr')!
    expect(within(older).getByText('gone (removed)')).toBeTruthy()
    expect(within(older).queryByRole('button', { name: /rule/i })).toBeNull() // a removed source takes no rule
    // a failure, then another source: the failure is its source's, Loading while the next is read
    fireEvent.change(choice, { target: { value: 'upstream-id:u1' } })
    expect(await screen.findByText('u1 is away')).toBeTruthy()
    fireEvent.change(choice, { target: { value: 'tenant:beta' } })
    await waitFor(() => expect(pending).toHaveLength(2))
    expect(screen.queryByText('u1 is away')).toBeNull()
    expect(screen.getByText(/Loading/)).toBeTruthy()
    pending[1](json({ entries: [entry('tenant:beta', 'lens')] }))
    expect(await screen.findByRole('link', { name: 'lens' })).toBeTruthy()
  })

  it('reads the home and the source chosen again on Refresh', async () => {
    const calls = api(reads())
    home(<Catalogue />)
    await screen.findByRole('link', { name: 'acl' })
    fireEvent.change(screen.getByLabelText('source'), { target: { value: 'tenant:beta' } })
    await screen.findByRole('link', { name: 'lens' })
    const catalogue = () => calls.filter((c) => c.method === 'GET' && c.path === '/catalogue').map((c) => new URLSearchParams(c.search).getAll('source').join())
    expect(catalogue()).toEqual(['tenant:acme,upstream:ci,upstream:community', 'tenant:beta'])
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(catalogue()).toHaveLength(4))
    expect(catalogue().slice(2).sort()).toEqual(['tenant:acme,upstream:ci,upstream:community', 'tenant:beta'])
  })

  // spec 0053 phase 5c-1: a removed source's entry has a page; its source is shown by its name, said
  // removed, and offers no rule
  it("names a removed source's entry by its name, with a page", async () => {
    api(reads())
    home(<Catalogue />)
    for (const [name, shown] of [['old', 'mirror (removed)'], ['older', 'gone (removed)']]) {
      const row = (await screen.findByRole('link', { name })).closest('tr')!
      expect(within(row).getByText(shown)).toBeTruthy()
      expect(within(row).queryByRole('button', { name: /rule/i })).toBeNull()
    }
    expect(within((await screen.findByRole('link', { name: 'maps' })).closest('tr')!).getAllByRole('button', { name: /rule/i }).length).toBeGreaterThan(0)
    expect(screen.queryByText(/listed without a page/)).toBeNull()
    expect(screen.getByRole('option', { name: 'gone (removed)' }).getAttribute('value')).toBe('tenant:gone')
  })

  it("draws the matrix: a column per signed channel, its follows and hold, each entry's cells", async () => {
    api(reads())
    home(<Catalogue />)
    const row = (await screen.findByRole('link', { name: 'acl' })).closest('tr')!
    expect(within(row).getByText('→ waits')).toBeTruthy()
    expect(within(row).getByText('0.4.0')).toBeTruthy()
    expect(screen.getByText(/follows upstream:ci · hold none/)).toBeTruthy()
    expect(screen.getByRole('link', { name: /decisions wait/ })).toBeTruthy()
    const maps = screen.getByRole('link', { name: 'maps' }).closest('tr')!
    expect(within(maps).getAllByRole('button', { name: /^Add a rule for maps in / }).map((b) => b.getAttribute('aria-label')))
      .toEqual(['Add a rule for maps in nightly']) // prod has a rule: Set rule there
    expect(within(maps).getByRole('button', { name: 'Set the rule for maps in prod' })).toBeTruthy()
    expect(screen.getByText(/follows nothing · hold 24h/)).toBeTruthy() // prod's day-long hold
    // the banner counts each group
    expect(screen.getByText(/new versions under manual rules 1, holds ending within a day 1/)).toBeTruthy()
  })

  // spec 0053 phase 4c (review): nightly follows upstream:ci manually, and 0.4.0 waits under acl's follow rule there
  const manualFollow = () => {
    const r = reads()
    const nightly = r.channels[0]
    nightly.follows = [{ ...nightly.follows[0], mode: 'manual' }]
    nightly.sources = [{ ...nightly.sources[0], waiting: '0.4.0' }]
    return r
  }

  it("marks a manual follow in the matrix: its header and its rules' cells", async () => {
    api(manualFollow())
    home(<Catalogue />)
    const row = (await screen.findByRole('link', { name: 'acl' })).closest('tr')!
    expect(screen.getByText(/follows upstream:ci \(manual\) · hold none/)).toBeTruthy()
    expect(within(row).getByText('follow (manual)')).toBeTruthy()
  })

  it("names a manual follow in the queue, says what Make auto does, and links to the channel's follows", async () => {
    const calls = api(manualFollow())
    home(<Decisions />)
    const acl = await screen.findByRole('group', { name: 'acl nightly actions' })
    expect((acl.closest('tr') as HTMLElement).textContent).toContain("0.4.0 waits in nightly (it serves 0.3.0) under upstream:ci's manual follow")
    expect(within(acl).getByRole('link', { name: 'The follows of nightly' }).getAttribute('href')).toBe('/t/acme/channels/nightly?tab=sources')
    fireEvent.click(within(acl).getByRole('button', { name: 'Make acl auto in nightly' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT' && c.path === '/channels/nightly/sources/acl')).toBe(true))
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ source: 'upstream:ci', mode: 'auto' })
  })

  it('skips a waiting version as a decision, and undoes it with its ETag', async () => {
    const calls = api(reads())
    home(<Decisions />)
    const acl = await screen.findByRole('group', { name: 'acl prod actions' })
    expect(within(acl).queryByRole('button', { name: /Promote|Place/ })).toBeNull() // no promote: never offered
    fireEvent.click(within(acl).getByRole('button', { name: 'Skip' }))
    await waitFor(() => expect(screen.queryByRole('group', { name: 'acl prod actions' })).toBeNull())
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/decisions', body: { kind: 'skip', channel: 'prod', source: 'upstream:ci', name: 'acl', version: '0.4.0' } })
    fireEvent.click(screen.getByRole('button', { name: 'Undo (1)' }))
    await screen.findByRole('group', { name: 'acl prod actions' })
    const del = calls.find((c) => c.method === 'DELETE')!
    expect(del.path).toBe('/decisions/d1')
    expect(del.headers['If-Match']).toBe('"v1"')
  })

  it('an Undo another administrator overtook (412) is dropped and said so', async () => {
    const calls = api(reads(), 412)
    home(<Decisions />)
    fireEvent.click(within(await screen.findByRole('group', { name: 'acl prod actions' })).getByRole('button', { name: 'Skip' }))
    await waitFor(() => expect(screen.queryByRole('group', { name: 'acl prod actions' })).toBeNull())
    fireEvent.click(screen.getByRole('button', { name: 'Undo (1)' }))
    expect(await screen.findByText(/Another administrator changed skip acl since/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^Undo/ })).toBeNull()
    expect(calls.filter((c) => c.method === 'DELETE').length).toBe(1)
  })

  it("offers no Place nor Purge for a hold whose version is not known; the drawer's toggle says it is open", async () => {
    api(reads())
    home(<Decisions />)
    const geo = await screen.findByRole('group', { name: 'geo prod actions' })
    expect(within(geo).queryByRole('button', { name: /Place|Purge/ })).toBeNull()
    const toggle = within(geo).getByRole('button', { name: 'Report & licence' })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(toggle)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
  })

  it("offers a channel's administrator no serving-plane kind, and reads its channel's subject", async () => {
    const asked: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const u = new URL(input)
      asked.push(u.pathname + u.search)
      if (u.pathname.endsWith('/event-kinds')) return json({ kinds: [{ kind: 'install' }, { kind: 'extension.use' }, { kind: 'release.add' }] })
      return json({ events: [] })
    }))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(<Events client={client} path="/tenants/acme/events" title="Events" subject="channel:prod" hidden={servingKinds} />)
    await screen.findByRole('option', { name: 'release.add' })
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['any kind', 'release.add', 'any outcome', 'ok', 'refused', 'failed'])
    expect(within(screen.getByRole('group', { name: 'event families' })).getAllByRole('button').map((b) => b.textContent)).toEqual(['release.*'])
    expect(asked.some((q) => q.includes('subject=channel%3Aprod'))).toBe(true)
  })

  it("says so on the entry's page when its downloads or licence keys cannot be read", async () => {
    api(reads()) // neither stats/downloads nor license-keys is answered: 404
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/catalogue/acl']}>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <HomeProvider>
            <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
          </HomeProvider>
        </TenantContext.Provider>
      </MemoryRouter>)
    expect(await screen.findByText(/^The downloads could not be read/)).toBeTruthy()
    expect(await screen.findByText(/^The licence keys could not be read/)).toBeTruthy()
  })

  // spec 0053 phase 5b-5 (the coordinator's review): the own sources come with the home's reads; while
  // they are not known (read, or failed) the actions they gate are not offered, and a failure is shown
  // (phase 5b-6: they gate Edit and Purge only; any source is placed and licensed)
  it("offers no Edit while the tenant's own sources are unknown, and shows why", async () => {
    const r = reads()
    r.entries = [entry('tenant:acme', 'maps')]
    api(r)
    const inner = globalThis.fetch
    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => (new URL(input).pathname.endsWith('/catalogue/sources')
      ? json({ status: 500, title: 'Internal Server Error', detail: 'the sources could not be read' }, 500) : inner(input, init))))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <HomeProvider>
            <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
          </HomeProvider>
        </TenantContext.Provider>
      </MemoryRouter>)
    expect(await screen.findByText(/the sources could not be read/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Edit…' })).toBeNull()
  })

  // spec 0053 phase 5c-1 (the coordinator's review): an entry page's actions a removed source does not
  // take wait for the sources list: while it is unknown (here, its read failed) no Place… and no
  // licence panel; once read, the tenant's own source's are offered, and a tenant administrator's
  // purge goes to the tenant's route
  function entryPage(failSources: boolean, verbs: string[], source = 'tenant:acme', server = false) {
    const r = reads()
    r.entries = [entry(source, 'maps')]
    api(r)
    const inner = globalThis.fetch
    const deletes: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
      const path = new URL(input).pathname
      if (init?.method === 'DELETE') {
        deletes.push(path)
        return new Response(null, { status: 204 })
      }
      if (failSources && path.endsWith('/catalogue/sources')) return json({ status: 500, title: 'Internal Server Error', detail: 'the sources could not be read' }, 500)
      if (path.endsWith(`/catalogue/${source}/extensions/maps`)) {
        return json({ versions: [{ version: '1.0', builds: [{ id: 'b1', platform: 'linux_amd64', slot: 'v2.0.0', abi: 'CPP', body_hash: 'h',
          visibility: 'public', origin: 'publish', checked: true, created_at: '2026-12-01T00:00:00Z', placed: [], state: 'available' }] }] })
      }
      return inner(input, init)
    }))
    // the server's view of a tenant reads with the server scope's client (prefix /)
    const client = new Client({ base: 'https://k.example/api/v1', prefix: server ? '/' : '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(server, [{ principal: 'p', verbs }]), api: '/tenants/acme', base: '/t/acme' }}>
          <HomeProvider>
            <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
          </HomeProvider>
        </TenantContext.Provider>
      </MemoryRouter>)
    return deletes
  }

  it('offers no Place… and no licence panel while the sources list is unknown', async () => {
    entryPage(true, ['admin', 'promote'])
    expect(await screen.findByText(/the sources could not be read/)).toBeTruthy()
    await screen.findByRole('group', { name: '1.0 actions' })
    expect(screen.queryByRole('button', { name: 'Place…' })).toBeNull()
    expect(screen.queryByText(/No licence in this entry|Licence keys its builds declare|declare no licence key/)).toBeNull()
  })

  it("offers Place… and the licence panel once the sources list is read; a tenant administrator's purge goes to the tenant's route", async () => {
    const deletes = entryPage(false, ['admin', 'promote'])
    expect(await within(await screen.findByRole('group', { name: '1.0 actions' })).findByRole('button', { name: 'Place…' })).toBeTruthy()
    expect(await screen.findByText('No licence in this entry.')).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: 'Purge…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Purge' }))
    await waitFor(() => expect(deletes).toEqual(['/api/v1/tenants/acme/catalogue/builds/b1']))
  })

  // the coordinator's post-PR review: a deleted tenant's build (tenant:<name>, removed by the sources
  // list) purged by a server administrator on the server's route; placed nowhere
  it("lets a server administrator purge a deleted tenant's build on the server's route", async () => {
    const deletes = entryPage(false, ['admin', 'promote'], 'tenant:gone', true)
    expect(await screen.findByRole('heading', { name: 'gone (removed)' })).toBeTruthy()
    const group = await screen.findByRole('group', { name: '1.0 actions' })
    expect(within(group).queryByRole('button', { name: 'Place…' })).toBeNull()
    fireEvent.click(await screen.findByRole('button', { name: 'Purge…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText(/kista admin catalogue take-back tenant:gone maps 1\.0/)).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: 'Purge' }))
    await waitFor(() => expect(deletes).toEqual(['/api/v1/catalogue/builds/b1']))
  })

  it("shows an entry's links and licence text; Edit starts from the metadata and the bounds the API answers then (spec 0050)", async () => {
    const r = reads()
    // the page's copy: read when the page opened
    r.entries = [entry('tenant:acme', 'maps', { docs: 'https://docs.example/maps', repository: 'https://github.com/acme/maps', license: 'Apache-2.0' })]
    api(r)
    const inner = globalThis.fetch
    let metaReads = 0
    const puts: unknown[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
      if (!new URL(input).pathname.endsWith('/catalogue/tenant:acme/extensions/maps/meta')) return inner(input, init)
      if (init?.method === 'PUT') {
        puts.push(JSON.parse(init.body as string))
        // the first write meets an icon someone replaced meanwhile; the second goes through
        return puts.length === 1 ? json({ type: 'urn:kista:problem:conflict', status: 409, detail: 'the icon changed; read the metadata again' }, 409) : json({})
      }
      metaReads++
      // someone else set the homepage since the page was read; the server's settings are not the defaults
      return json({ source: 'tenant:acme', name: 'maps', summary: null, icon: { sha256: (metaReads === 1 ? 'aa' : 'bb').repeat(32), width: 64, height: 64 },
        docs: 'https://docs.example/maps', homepage: 'https://maps.example', repository: 'https://github.com/acme/maps', license: 'Apache-2.0',
        limits: { summary_max: 300, license_max: 50, url_max: 200, icon_max_size: 1 << 20, icon_min_side: 32, icon_max_side: 1024 } })
    }))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/tenants/', getToken: async () => 'tok' })
    render(
      <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(false, [{ principal: 'p', verbs: ['admin'] }]), api: '/tenants/acme', base: '/t/acme' }}>
          <HomeProvider>
            <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
          </HomeProvider>
        </TenantContext.Provider>
      </MemoryRouter>)
    const docs = await screen.findByRole('link', { name: 'Docs of maps from tenant:acme (opens in a new tab)' })
    expect([docs.textContent, docs.getAttribute('href'), docs.getAttribute('rel'), docs.getAttribute('target')])
      .toEqual(['Docs', 'https://docs.example/maps', 'noopener noreferrer', '_blank'])
    expect(screen.getByText('docs.example')).toBeTruthy() // the host, beside the link
    expect(screen.getByRole('link', { name: /^Repository of maps/ }).getAttribute('href')).toBe('https://github.com/acme/maps')
    expect(screen.queryByRole('link', { name: /^Homepage/ })).toBeNull()
    expect(screen.getByText('Apache-2.0')).toBeTruthy()
    expect(metaReads).toBe(0) // the metadata is read when the dialog opens
    fireEvent.click(screen.getByRole('button', { name: 'Edit…' }))
    expect(await screen.findByText(/32 to 1024 pixels a side, at most 1 MiB/)).toBeTruthy()
    expect(metaReads).toBe(1)
    // the dialog holds what the API answered now: the other writer's homepage, which the page does not show
    expect((screen.getByLabelText('Homepage') as HTMLInputElement).value).toBe('https://maps.example')
    expect((screen.getByLabelText('Licence text') as HTMLInputElement).value).toBe('Apache-2.0')
    const dialog = within(screen.getByLabelText('Summary').closest('dialog')!)
    // 200 characters pass under this server's 300
    fireEvent.change(screen.getByLabelText('Summary'), { target: { value: 'x'.repeat(301) } })
    expect(screen.getByText('At most 300 characters.')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Summary'), { target: { value: 'x'.repeat(200) } })
    expect((dialog.getByText('Save') as HTMLButtonElement).disabled).toBe(false)
    // a 409: the dialog stays with what was typed, the metadata is read again, and the same Save goes through
    fireEvent.click(dialog.getByText('Save'))
    expect((await dialog.findByRole('alert', { hidden: true })).textContent).toContain('changed meanwhile')
    await waitFor(() => expect(metaReads).toBe(2))
    expect((screen.getByLabelText('Summary') as HTMLInputElement).value).toBe('x'.repeat(200))
    expect(puts[0]).toMatchObject({ homepage: 'https://maps.example', icon: { sha256: 'aa'.repeat(32) } })
    await waitFor(() => expect((dialog.getByText('Save') as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(dialog.getByText('Save'))
    await waitFor(() => expect(puts.length).toBe(2))
    expect(puts[1]).toEqual({ summary: 'x'.repeat(200), icon: { sha256: 'bb'.repeat(32) }, docs: 'https://docs.example/maps', homepage: 'https://maps.example',
      repository: 'https://github.com/acme/maps', license: 'Apache-2.0' })
  })
})
