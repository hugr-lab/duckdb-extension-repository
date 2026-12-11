import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Client } from '../lib/http'
import { type TakingChannel, type Upstream, UpstreamPage, channelSourcesPath, countsChannels, takingText } from './Upstreams'

// Spec 0053 phase 5c-8: an upstream's page lists the channels taking it (5c-2's read: following it,
// ruling its names, holding its releases), each opening the channel's Sources tab in the server's view
// of its tenant; the confirmations of its removal and of making it private or lazy count them.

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

type Call = { method: string; path: string; search: string; headers: Record<string, string> }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ETag: '"7"' } })

const upstream = (more: Partial<Upstream> = {}): Upstream => ({ id: 'u1', name: 'core', kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', visibility: 'public',
  state: 'active', run: 'idle', keys: [], platforms: ['linux_amd64'], extensions: [], created_at: '', created_by: 'root', etag: '"7"', ...more })

const prod: TakingChannel = { tenant: 'acme', channel: 'prod', follow: 'auto', rules: 3, releases: 12 }
const staging: TakingChannel = { tenant: 'acme', channel: 'staging', rules: 1, releases: 0 }
const stable: TakingChannel = { tenant: 'beta', channel: 'stable', follow: 'manual', rules: 0, releases: 4 }

/** The upstream's page's reads; channels answers the channels' reads by their query (the card's pages
 * of 50, a confirmation's count of 500 a page: the route's largest). */
function api(o: { u?: Upstream; channels?: (q: URLSearchParams) => Response | Promise<Response> } = {}) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname, search: u.search, headers: (init?.headers ?? {}) as Record<string, string> }
    calls.push(c)
    if (c.method !== 'GET') return json({})
    const p = c.path.replace('/api/v1/upstreams/core', '')
    if (p === '') return json(o.u ?? upstream())
    if (p === '/channels') {
      const q = new URLSearchParams(c.search)
      if (o.channels) return o.channels(q)
      return q.get('cursor') === 'c2' ? json({ channels: [stable] }) : json({ channels: [prod, staging], next: 'c2' })
    }
    if (p === '/cells') return json({ cells: [] })
    if (p === '/extensions') return json({ extensions: [] })
    if (c.path === '/api/v1/duckdb-versions') return json({ duckdb_versions: [] })
    return json({}, 404)
  }))
  return calls
}

function page() {
  return render(
    <MemoryRouter initialEntries={['/server/upstreams/core']}>
      <Routes>
        <Route path="/server/upstreams/:name" element={<UpstreamPage client={new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })} root="/server" />} />
        <Route path="/server/upstreams" element={<p>the list</p>} />
      </Routes>
    </MemoryRouter>)
}

const card = async () => (await screen.findByRole('heading', { name: 'Channels' })).closest('section') as HTMLElement
const actions = () => within(screen.getByRole('group', { name: 'upstream actions' }))
const counts = (calls: Call[]) => calls.filter((c) => c.path.endsWith('/channels') && new URLSearchParams(c.search).get('limit') === '500')
const counting = (q: URLSearchParams) => q.get('limit') === '500'
/** The dialog's one status line, its text. */
const said = () => within(screen.getByRole('dialog')).getByRole('status').textContent
// a count's answer, read through: the response, its body and the state it sets
const flush = () => act(async () => { await new Promise<void>((r) => setTimeout(r, 0)) })

describe("an upstream's channels", () => {
  it("lists the channels taking it, page by page, each opening its Sources tab in its tenant", async () => {
    const calls = api()
    page()
    const ch = within(await card())
    await ch.findByRole('link', { name: 'acme/prod' })
    expect(ch.getByRole('link', { name: 'acme/prod' }).getAttribute('href')).toBe('/server/tenants/acme/channels/prod?tab=sources')
    // tenant/channel heads its row: a channel's name alone is not unique on the server
    expect(ch.getAllByRole('rowheader').map((h) => h.textContent)).toEqual(['acme/prod', 'acme/staging'])
    const rows = ch.getAllByRole('row').slice(1)
    expect(rows.map((r) => [...r.querySelectorAll('th, td')].map((x) => x.textContent))).toEqual([
      ['acme/prod', 'auto', '3', '12'],
      ['acme/staging', 'none', '1', '0'],
    ])
    expect(calls.find((c) => c.path.endsWith('/channels'))?.search).toBe('?limit=50')
    fireEvent.click(ch.getByRole('button', { name: 'Next page' }))
    expect((await ch.findByRole('link', { name: 'beta/stable' })).getAttribute('href')).toBe('/server/tenants/beta/channels/stable?tab=sources')
    expect(ch.getByText('manual')).toBeTruthy()
    expect(calls.filter((c) => c.path.endsWith('/channels')).at(-1)?.search).toBe('?limit=50&cursor=c2')
    expect(counts(calls)).toHaveLength(0) // nothing is counted until a confirmation asks
  })

  it('says when no channel takes it', async () => {
    api({ channels: () => json({ channels: [] }) })
    page()
    expect(await within(await card()).findByText(/No channel takes it: a channel of any tenant follows it on its Sources tab/)).toBeTruthy()
  })

  it("counts every page of them in the removal's confirmation, Remove waiting for the count", async () => {
    let answer: (r: Response) => void = () => {}
    const calls = api({
      channels: (q) => {
        if (!counting(q)) return json({ channels: [prod] })
        if (!q.get('cursor')) return new Promise((r) => { answer = r }) // the count's first page, answered below
        return json({ channels: [stable] })
      },
    })
    page()
    await within(await card()).findByRole('link', { name: 'acme/prod' })
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    const dialog = within(screen.getByRole('dialog'))
    const status = dialog.getByRole('status')
    expect(status.textContent).toBe('Counting the channels that take it…')
    const remove = dialog.getByRole('button', { name: 'Remove' }) as HTMLButtonElement
    expect(remove.disabled).toBe(true)
    await waitFor(() => expect(counts(calls)).toHaveLength(1))
    answer(json({ channels: [prod, staging], next: 'p2' }))
    await waitFor(() => expect(status.textContent).toBe('Taken by 3 channels of 2 tenants: 2 follow it, 2 have rules naming it, 2 hold its releases.'))
    expect(dialog.getByRole('status')).toBe(status) // one line, from the count to its result
    expect(counts(calls).map((c) => c.search)).toEqual(['?limit=500', '?limit=500&cursor=p2'])
    expect(dialog.getByText(/Releases of its builds, and the rules naming it, stay in their channels \(the rules counting as none\)/)).toBeTruthy()
    expect(remove.disabled).toBe(false)
    fireEvent.click(remove)
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/api/v1/upstreams/core', headers: { 'If-Match': '"7"' } }))
    expect(await screen.findByText('the list')).toBeTruthy()
  })

  it('counts them when making it private or lazy, and not for a change that does not touch them', async () => {
    const calls = api({ channels: (q) => json({ channels: counting(q) ? [staging] : [] }) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(said()).toBe('Taken by 1 channel of 1 tenant: 1 has rules naming it.'))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Make lazy' }))
    await waitFor(() => expect(counts(calls)).toHaveLength(2))
    await waitFor(() => expect(said()).toMatch(/^Taken by 1 channel/))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    for (const b of ['Pause', 'Sync now', 'Dry run']) {
      fireEvent.click(actions().getByRole('button', { name: b }))
      expect(said()).toBe('')
      expect((within(screen.getByRole('dialog')).getAllByRole('button').at(-1) as HTMLButtonElement).disabled).toBe(false)
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    }
    expect(counts(calls)).toHaveLength(2)
  })

  it('says a count that failed, and lets the change be confirmed', async () => {
    const calls = api({ channels: (q) => (counting(q) ? json({ title: 'down', detail: 'the store is down' }, 503) : json({ channels: [] })) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    const dialog = within(screen.getByRole('dialog'))
    await waitFor(() => expect(said()).toBe('The channels that take it could not be counted (the store is down): the Channels card lists them.'))
    expect(dialog.getByRole('status').className).toContain('text-danger')
    // the count only informs: the server allows the change (the coordinator's review)
    fireEvent.click(dialog.getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/api/v1/upstreams/core/private' }))
  })

  it.each([
    ['its result', () => json({ channels: [prod, staging, stable] })],
    ['its failure', () => json({ title: 'down', detail: 'the store is down' }, 503)],
  ])('drops a count answered after another confirmation opened: %s', async (_, late) => {
    const answers: ((r: Response) => void)[] = []
    api({ channels: (q) => (counting(q) ? new Promise((r) => { answers.push(r) }) : json({ channels: [] })) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(answers).toHaveLength(2))
    expect(said()).toBe('Counting the channels that take it…')
    answers[1](json({ channels: [stable] }))
    await waitFor(() => expect(said()).toBe('Taken by 1 channel of 1 tenant: 1 follows it, 1 holds its releases.'))
    answers[0](late()) // the removal's, closed
    await flush()
    expect(said()).toBe('Taken by 1 channel of 1 tenant: 1 follows it, 1 holds its releases.')
    // another confirmation counts again: the last count is not shown meanwhile
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    expect(said()).toBe('Counting the channels that take it…')
    expect((within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it.each([
    ['its dialog closes', () => fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))],
    ['the page goes', (u: () => void) => u()],
  ])('stops a count when %s: its next page is not read', async (_, end) => {
    const answers: ((r: Response) => void)[] = []
    const calls = api({ channels: (q) => (counting(q) && !q.get('cursor') ? new Promise((r) => { answers.push(r) }) : json({ channels: [] })) })
    const { unmount } = page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    await waitFor(() => expect(answers).toHaveLength(1))
    end(unmount)
    answers[0](json({ channels: [prod], next: 'p2' }))
    await flush()
    expect(counts(calls).map((c) => c.search)).toEqual(['?limit=500'])
  })

  it('stops a count another opening replaced, and a count at a cursor it was given already', async () => {
    const answers: ((r: Response) => void)[] = []
    const calls = api({
      channels: (q) => {
        if (!counting(q)) return json({ channels: [] })
        if (q.get('cursor') === 'again') return json({ channels: [staging], next: 'again' }) // a cursor that repeats itself
        return new Promise((r) => { answers.push(r) })
      },
    })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(answers).toHaveLength(2))
    answers[0](json({ channels: [prod], next: 'p2' })) // the removal's first page: its next is not read
    await flush()
    expect(counts(calls).some((c) => new URLSearchParams(c.search).get('cursor') === 'p2')).toBe(false)
    answers[1](json({ channels: [stable], next: 'again' }))
    await waitFor(() => expect(said()).toBe('Taken by 2 channels of 2 tenants: 1 follows it, 1 has rules naming it, 1 holds its releases.'))
    expect(counts(calls).filter((c) => new URLSearchParams(c.search).get('cursor') === 'again')).toHaveLength(1)
  })
})

describe('the channels taking an upstream, read', () => {
  it('counts them in a line', () => {
    expect(takingText([])).toBe('No channel takes it: none follows it, has a rule naming it or holds its releases.')
    expect(takingText([prod])).toBe('Taken by 1 channel of 1 tenant: 1 follows it, 1 has rules naming it, 1 holds its releases.')
    expect(takingText([prod, staging, stable])).toBe('Taken by 3 channels of 2 tenants: 2 follow it, 2 have rules naming it, 2 hold its releases.')
    expect(takingText([{ tenant: 'constructor', channel: 'x', rules: 0, releases: 0 }])).toBe('Taken by 1 channel of 1 tenant.') // listed with nothing counted, as an answer may have it
  })

  it('counts them for a removal, a change to private and to lazy only', () => {
    expect((['remove', 'private', 'lazy'] as const).every(countsChannels)).toBe(true)
    expect((['sync', 'dry', 'pause', 'resume', 'public', 'eager'] as const).some(countsChannels)).toBe(false)
  })

  it("opens a channel's Sources tab in its tenant, its names escaped", () => {
    expect(channelSourcesPath('', { tenant: 'acme', channel: 'prod' })).toBe('/tenants/acme/channels/prod?tab=sources')
    expect(channelSourcesPath('/server', { tenant: 'a b', channel: 'c/d' })).toBe('/server/tenants/a%20b/channels/c%2Fd?tab=sources')
  })
})
