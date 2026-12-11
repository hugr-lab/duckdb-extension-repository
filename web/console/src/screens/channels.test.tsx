import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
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
 * of 50, a confirmation's count of 200 a page). */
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
  render(
    <MemoryRouter initialEntries={['/server/upstreams/core']}>
      <Routes>
        <Route path="/server/upstreams/:name" element={<UpstreamPage client={new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })} root="/server" />} />
        <Route path="/server/upstreams" element={<p>the list</p>} />
      </Routes>
    </MemoryRouter>)
}

const card = async () => (await screen.findByRole('heading', { name: 'Channels' })).closest('section') as HTMLElement
const actions = () => within(screen.getByRole('group', { name: 'upstream actions' }))
const counts = (calls: Call[]) => calls.filter((c) => c.path.endsWith('/channels') && new URLSearchParams(c.search).get('limit') === '200')

describe("an upstream's channels", () => {
  it("lists the channels taking it, page by page, each opening its Sources tab in its tenant", async () => {
    const calls = api()
    page()
    const ch = within(await card())
    await ch.findByRole('link', { name: 'prod' })
    expect(ch.getByRole('link', { name: 'prod' }).getAttribute('href')).toBe('/server/tenants/acme/channels/prod?tab=sources')
    const rows = ch.getAllByRole('row').slice(1)
    expect(rows.map((r) => [...r.querySelectorAll('th, td')].map((x) => x.textContent))).toEqual([
      ['acme', 'prod', 'auto', '3', '12'],
      ['acme', 'staging', 'none', '1', '0'],
    ])
    expect(calls.find((c) => c.path.endsWith('/channels'))?.search).toBe('?limit=50')
    fireEvent.click(ch.getByRole('button', { name: 'Next page' }))
    expect(await ch.findByRole('link', { name: 'stable' })).toBeTruthy()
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
        if (q.get('limit') !== '200') return json({ channels: [prod] })
        if (!q.get('cursor')) return new Promise((r) => { answer = r }) // the count's first page, answered below
        return json({ channels: [stable] })
      },
    })
    page()
    await within(await card()).findByRole('link', { name: 'prod' })
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('Counting the channels that take it…')).toBeTruthy()
    const remove = dialog.getByRole('button', { name: 'Remove' }) as HTMLButtonElement
    expect(remove.disabled).toBe(true)
    await waitFor(() => expect(counts(calls)).toHaveLength(1))
    answer(json({ channels: [prod, staging], next: 'p2' }))
    expect(await dialog.findByText('Taken by 3 channels of 2 tenants: 2 follow it, 2 have rules naming it, 2 hold its releases.')).toBeTruthy()
    expect(counts(calls).map((c) => c.search)).toEqual(['?limit=200', '?limit=200&cursor=p2'])
    expect(dialog.getByText(/Releases of its builds, and the rules naming it, stay in their channels/)).toBeTruthy()
    expect(remove.disabled).toBe(false)
    fireEvent.click(remove)
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/api/v1/upstreams/core', headers: { 'If-Match': '"7"' } }))
    expect(await screen.findByText('the list')).toBeTruthy()
  })

  it('counts them when making it private or lazy, and not for a change that does not touch them', async () => {
    const calls = api({ channels: (q) => json({ channels: q.get('limit') === '200' ? [staging] : [] }) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    expect(await within(screen.getByRole('dialog')).findByText('Taken by 1 channel of 1 tenant: 1 has rules naming it.')).toBeTruthy()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Make lazy' }))
    await waitFor(() => expect(counts(calls)).toHaveLength(2))
    expect(await within(screen.getByRole('dialog')).findByText(/Taken by 1 channel/)).toBeTruthy()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    for (const b of ['Pause', 'Sync now', 'Dry run']) {
      fireEvent.click(actions().getByRole('button', { name: b }))
      expect(within(screen.getByRole('dialog')).queryByText(/Taken by|Counting/)).toBeNull()
      expect((within(screen.getByRole('dialog')).getAllByRole('button').at(-1) as HTMLButtonElement).disabled).toBe(false)
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    }
    expect(counts(calls)).toHaveLength(2)
  })

  it('says a count that failed, and lets the change be confirmed', async () => {
    const calls = api({ channels: (q) => (q.get('limit') === '200' ? json({ title: 'down', detail: 'the store is down' }, 503) : json({ channels: [] })) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    const dialog = within(screen.getByRole('dialog'))
    expect((await dialog.findByRole('alert')).textContent).toBe('The channels that take it could not be counted (the store is down): the Channels card lists them.')
    fireEvent.click(dialog.getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({ path: '/api/v1/upstreams/core/private' }))
  })

  it('drops a count answered after its dialog closed', async () => {
    const answers: ((r: Response) => void)[] = []
    api({ channels: (q) => (q.get('limit') === '200' ? new Promise((r) => { answers.push(r) }) : json({ channels: [] })) })
    page()
    await card()
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Make private' }))
    await waitFor(() => expect(answers).toHaveLength(2))
    answers[0](json({ channels: [prod, staging, stable] })) // the removal's, closed
    await new Promise((r) => setTimeout(r, 20))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('Counting the channels that take it…')).toBeTruthy()
    answers[1](json({ channels: [stable] }))
    expect(await dialog.findByText('Taken by 1 channel of 1 tenant: 1 follows it, 1 holds its releases.')).toBeTruthy()
    // another confirmation counts again: the last count is not shown meanwhile
    fireEvent.click(dialog.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(actions().getByRole('button', { name: 'Remove…' }))
    expect(within(screen.getByRole('dialog')).getByText('Counting the channels that take it…')).toBeTruthy()
    expect((within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }) as HTMLButtonElement).disabled).toBe(true)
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
