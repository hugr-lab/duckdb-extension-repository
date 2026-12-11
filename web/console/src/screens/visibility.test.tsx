import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { EpochContext, Perms, TenantContext } from '../lib/context'
import { Client } from '../lib/http'
import { CatalogueNamePage, DocumentsShown, documentsPath, showWords, shownWords } from './Catalogue'

// Spec 0053 phase 5c-9 (P43): on an entry's page, a source not the tenant's own says whether its
// documents are shown in this tenant (its row: GET …/documents/{source}/extensions/{ext}, 200 or 404),
// and a server administrator shows them (PUT) and hides them (DELETE); the tenant's own source's are
// always its own to see, and a caller who reads no row (a channel's administrator) is shown nothing.
// Show its documents asks first (the coordinator's review: what is read cannot be taken back).

beforeAll(() => {
  // jsdom has no modal dialogs: open and close as the attribute, the close giving the focus back to
  // what had it at the opening, as a browser does
  const proto = HTMLDialogElement.prototype as { showModal?: () => void; close: () => void }
  const opener = new WeakMap<HTMLDialogElement, Element | null>()
  proto.showModal = function (this: HTMLDialogElement) {
    opener.set(this, document.activeElement)
    this.setAttribute('open', '')
  }
  proto.close = function (this: HTMLDialogElement) {
    this.removeAttribute('open')
    const back = opener.get(this)
    if (back instanceof HTMLElement && back.isConnected) back.focus()
  }
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

type Call = { method: string; path: string; search: string }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const build = (id: string) => ({ id, platform: 'linux_amd64', slot: 'v2.0.0', abi: 'CPP', body_hash: `${id}hash`, visibility: 'private',
  origin: 'publish', checked: true, created_at: '2026-12-01T00:00:00Z', placed: [], state: 'available' })

const row = { source: 'tenant:beta', name: 'maps', set_by: 'role:ops|kista-admin', set_at: '2026-12-11T10:00:00Z' }

// maps from the tenant's own source, another tenant's (beta) and an upstream (ci); beta's row kept as
// the server keeps it, shown or not
function api(shown: { beta: boolean }, answers: Record<string, () => Response> = {}) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname.replace('/api/v1/tenants/acme', ''), search: u.search }
    calls.push(c)
    if (c.path in answers) return answers[c.path]()
    if (c.path === '/documents/tenant:beta/extensions/maps') {
      if (c.method === 'PUT') {
        shown.beta = true
        return json(row, 201)
      }
      if (c.method === 'DELETE') {
        shown.beta = false
        return new Response(null, { status: 204 })
      }
      return shown.beta ? json(row) : json({ status: 404, title: 'Not Found' }, 404)
    }
    if (c.path === '/catalogue/sources') {
      return json({ sources: [{ source: 'tenant:acme', kind: 'tenant', name: 'acme', own: true }, { source: 'tenant:beta', kind: 'tenant', name: 'beta' },
        { source: 'upstream:ci', kind: 'upstream', name: 'ci' }] })
    }
    if (c.path === '/catalogue') {
      return json({ entries: ['tenant:acme', 'tenant:beta', 'upstream:ci'].map((source) => ({ source, name: 'maps', versions: ['1.0'], rules: {} })) })
    }
    const entry = /^\/catalogue\/([^/]+)\/extensions\/maps$/.exec(c.path)
    if (entry) return json({ source: entry[1], name: 'maps', versions: [{ version: '1.0', builds: [build(entry[1])] }] })
    if (c.path === '/channels') return json({ channels: [] })
    if (c.path === '/licenses') return json({ licenses: [] })
    return json({ status: 404, title: 'Not Found' }, 404)
  }))
  return calls
}

function page(perms: Perms) {
  const client = new Client({ base: 'https://k.example/api/v1', prefix: perms.server ? '/' : '/tenants/', getToken: async () => 'tok' })
  render(
    <MemoryRouter initialEntries={['/t/acme/catalogue/maps']}>
      <TenantContext.Provider value={{ client, tenant: 'acme', perms, api: '/tenants/acme', base: '/t/acme' }}>
        <Routes><Route path="/t/acme/catalogue/:name" element={<CatalogueNamePage />} /></Routes>
      </TenantContext.Provider>
    </MemoryRouter>)
}

const documents = (source: string) => screen.findByRole('group', { name: `${source}'s documents` })
const reads = (calls: Call[], source: string) => calls.filter((c) => c.method === 'GET' && c.path === `/documents/${source}/extensions/maps`)

describe("an entry's documents, shown in a tenant", () => {
  it('words the state', () => {
    expect(shownWords('acme', undefined)).toBe('Reading whether its documents are shown here…')
    expect(shownWords('acme', null)).toBe("Its documents are not shown in acme: a tenant sees another source's documents once a server administrator shows them to it.")
    expect(shownWords('acme', row)).toMatch(/^Its documents are shown in acme: set by role:ops\|kista-admin, .+\.$/)
    expect(documentsPath('/tenants/acme', 'upstream-id:u1', 'a b')).toBe('/tenants/acme/documents/upstream-id:u1/extensions/a%20b')
    expect(showWords('acme', 'tenant:beta', 'maps')).toBe("acme's members then read tenant:beta's documents of maps: the server's, and those the source "
      + 'shows to readers. Hiding them later cannot take back what was read meanwhile.')
  })

  it("lets a server administrator show another source's documents and hide them, the focus on what it did", async () => {
    const calls = api({ beta: false })
    page(new Perms(true))
    const beta = await documents('tenant:beta')
    const status = within(beta).getByRole('status')
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', null)))
    expect(within(await documents('upstream:ci')).getByRole('status').textContent).toBeTruthy()
    // the tenant's own source: none, nothing read
    await screen.findByRole('group', { name: 'tenant:acme 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:acme's documents" })).toBeNull()
    expect(reads(calls, 'tenant:acme')).toHaveLength(0)

    // Show asks first, naming the tenant and the source; Cancel sends nothing
    const reports = () => calls.filter((c) => c.method === 'GET' && c.path === '/extensions/maps/attachments').length
    await waitFor(() => expect(reports()).toBe(1))
    fireEvent.click(within(beta).getByRole('button', { name: 'Show its documents' }))
    let dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByRole('heading').textContent).toBe("Show tenant:beta's documents of maps in acme?")
    expect(dialog.getByText(showWords('acme', 'tenant:beta', 'maps'))).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls.some((c) => c.method === 'PUT')).toBe(false)
    const show = within(beta).getByRole('button', { name: 'Show its documents' })
    show.focus() // as a click gives it: the dialog's close gives it back
    fireEvent.click(show)
    dialog = within(screen.getByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: 'Show' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/documents/tenant:beta/extensions/maps', search: '' }))
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', row)))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.activeElement).toBe(status)
    await waitFor(() => expect(reports()).toBe(2)) // the page's Reports read again
    expect(within(beta).queryByRole('button', { name: 'Show its documents' })).toBeNull()
    // the other source's state is its own
    expect(within(await documents('upstream:ci')).getByRole('button', { name: 'Show its documents' })).toBeTruthy()

    // Hide at once
    fireEvent.click(within(beta).getByRole('button', { name: 'Hide its documents' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/documents/tenant:beta/extensions/maps' }))
    await waitFor(() => expect(status.textContent).toBe(shownWords('acme', null)))
    expect(document.activeElement).toBe(status)
    expect(reads(calls, 'tenant:beta').length).toBe(3) // read at first, and after each change
    await waitFor(() => expect(reports()).toBe(3))
  })

  it("tells a tenant's administrator the state, with no switch", async () => {
    const calls = api({ beta: true })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'] }]))
    const beta = await documents('tenant:beta')
    await waitFor(() => expect(within(beta).getByRole('status').textContent).toBe(shownWords('acme', row)))
    expect(within(beta).queryByRole('button')).toBeNull()
    expect(reads(calls, 'tenant:beta')[0].path).toBe('/documents/tenant:beta/extensions/maps')
    expect(calls.some((c) => c.method !== 'GET')).toBe(false)
  })

  it('shows a read that failed, with no switch', async () => {
    api({ beta: false }, {
      '/documents/upstream:ci/extensions/maps': () => json({ status: 500, title: 'Internal Server Error', detail: 'the store is away' }, 500),
    })
    page(new Perms(true))
    const ci = await documents('upstream:ci')
    await waitFor(() => expect(within(ci).getByRole('status').textContent).toBe('Whether its documents are shown here could not be read: the store is away'))
    expect(within(ci).queryByRole('button')).toBeNull() // nothing to switch while the state is unknown
  })

  // the coordinator's post-PR review: a refusal is shown where it was asked and forgotten with it
  describe('a refusal', () => {
    // DocumentsShown alone, a server administrator's; the API's answers as given
    function alone(answer: (method: string, path: string) => Response | Promise<Response>, name = 'maps', epoch = 0) {
      vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => answer(init?.method ?? 'GET', new URL(input).pathname.replace('/api/v1/tenants/acme', ''))))
      const client = new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })
      const at = (n: string, e: number) => (
        <EpochContext.Provider value={e}>
          <MemoryRouter>
            <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(true), api: '/tenants/acme', base: '/t/acme' }}>
              <DocumentsShown source="tenant:beta" name={n} />
            </TenantContext.Provider>
          </MemoryRouter>
        </EpochContext.Provider>)
      const r = render(at(name, epoch))
      return (n: string, e = epoch) => r.rerender(at(n, e))
    }
    const notFound = () => json({ status: 404, title: 'Not Found' }, 404)
    const busy = (detail: string) => json({ status: 503, title: 'Service Unavailable', detail }, 503)

    it('of a Show is in its dialog only, and forgotten when it is cancelled', async () => {
      alone((m) => (m === 'PUT' ? busy('the store is busy') : notFound()))
      fireEvent.click(await screen.findByRole('button', { name: 'Show its documents' }))
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Show' }))
      expect(await within(screen.getByRole('dialog')).findByText('the store is busy')).toBeTruthy()
      expect(screen.getAllByText('the store is busy')).toHaveLength(1) // not in the group beside it
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(screen.queryByText('the store is busy')).toBeNull()
      // opened again: it starts without it
      fireEvent.click(screen.getByRole('button', { name: 'Show its documents' }))
      expect(within(screen.getByRole('dialog')).queryByText('the store is busy')).toBeNull()
    })

    it('of a Show whose read again says shown closes the dialog, the focus on the state', async () => {
      let shown = false
      alone((m, path) => (m === 'PUT' ? (shown = true, busy('the store is busy')) : path.endsWith('/maps') && shown ? json(row) : notFound()))
      const show = await screen.findByRole('button', { name: 'Show its documents' })
      show.focus()
      fireEvent.click(show)
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Show' }))
      await waitFor(() => expect(screen.getByRole('status').textContent).toBe(shownWords('acme', row)))
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
      expect(screen.queryByText('the store is busy')).toBeNull()
      expect(document.activeElement).toBe(screen.getByRole('status'))
      expect(screen.getByRole('button', { name: 'Hide its documents' })).toBeTruthy()
    })

    it('a Show that went through closes its dialog, though the read again fails', async () => {
      let put = false
      alone((m) => (m === 'PUT' ? (put = true, json(row, 201)) : put ? busy('the store is away') : notFound()))
      fireEvent.click(await screen.findByRole('button', { name: 'Show its documents' }))
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Show' }))
      await waitFor(() => expect(screen.getByRole('status').textContent).toMatch(/could not be read: the store is away/))
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(document.activeElement).toBe(screen.getByRole('status'))
    })

    it('holds the dialog while its call runs: Cancel and Escape do nothing', async () => {
      let answer: ((r: Response) => void) | undefined
      alone((m) => (m === 'PUT' ? new Promise<Response>((r) => { answer = r }) : notFound()))
      fireEvent.click(await screen.findByRole('button', { name: 'Show its documents' }))
      const dialog = screen.getByRole('dialog')
      fireEvent.click(within(dialog).getByRole('button', { name: 'Show' }))
      await waitFor(() => expect(answer).toBeDefined())
      expect((within(dialog).getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(true)
      const escape = new Event('cancel', { cancelable: true })
      dialog.dispatchEvent(escape)
      expect(escape.defaultPrevented).toBe(true)
      expect(screen.getByRole('dialog')).toBeTruthy()
      answer!(busy('the store is busy'))
      expect(await within(dialog).findByText('the store is busy')).toBeTruthy()
      expect((within(dialog).getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(false)
    })

    it('of a Hide is in the group, the focus left; a Show after it starts without it', async () => {
      let hidden = false
      alone((m) => (m === 'DELETE' ? (hidden = true, busy('the store is still busy')) : hidden ? notFound() : json(row)))
      const hide = await screen.findByRole('button', { name: 'Hide its documents' })
      hide.focus()
      fireEvent.click(hide)
      expect(await screen.findByText('the store is still busy')).toBeTruthy()
      // read again: hidden meanwhile (another's), so Show is offered
      const show = await screen.findByRole('button', { name: 'Show its documents' })
      expect(document.activeElement).not.toBe(screen.getByRole('status'))
      fireEvent.click(show)
      expect(within(screen.getByRole('dialog')).queryByText('the store is still busy')).toBeNull()
      expect(screen.queryByText('the store is still busy')).toBeNull()
    })

    it("is forgotten when the entry changes", async () => {
      const at = alone((m, path) => (m === 'DELETE' ? busy('the store is busy') : path.endsWith('/maps') ? json(row) : notFound()))
      fireEvent.click(await screen.findByRole('button', { name: 'Hide its documents' }))
      expect(await screen.findByText('the store is busy')).toBeTruthy()
      at('geo')
      expect(await screen.findByRole('button', { name: 'Show its documents' })).toBeTruthy()
      expect(screen.queryByText('the store is busy')).toBeNull()
    })

    // the coordinator's post-PR review: a read that failed is read again after a new sign-in
    it('a failed read is read again after a new sign-in', async () => {
      let ok = false
      let reads = 0
      const at = alone(() => (reads++, ok ? json(row) : busy('the store is away')))
      await waitFor(() => expect(screen.getByRole('status').textContent).toMatch(/could not be read: the store is away/))
      const before = reads
      ok = true
      at('maps', 1)
      await waitFor(() => expect(screen.getByRole('status').textContent).toBe(shownWords('acme', row)))
      expect(reads).toBe(before + 1)
    })
  })

  // the read kept with its path: another entry's state is never acted on while this one's is read
  it("offers no switch from another entry's state while this one's is read", async () => {
    let answer: ((r: Response) => void) | undefined
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const path = new URL(input).pathname
      if (path.endsWith('/extensions/maps')) return json(row)
      return new Promise<Response>((r) => { answer = r })
    }))
    const client = new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })
    const at = (name: string) => (
      <MemoryRouter>
        <TenantContext.Provider value={{ client, tenant: 'acme', perms: new Perms(true), api: '/tenants/acme', base: '/t/acme' }}>
          <DocumentsShown source="tenant:beta" name={name} />
        </TenantContext.Provider>
      </MemoryRouter>)
    const { rerender } = render(at('maps'))
    await screen.findByRole('button', { name: 'Hide its documents' })
    rerender(at('geo'))
    await waitFor(() => expect(answer).toBeDefined())
    expect(screen.getByRole('status').textContent).toBe(shownWords('acme', undefined))
    expect(screen.queryByRole('button')).toBeNull()
    answer!(json({ status: 404, title: 'Not Found' }, 404))
    expect(await screen.findByRole('button', { name: 'Show its documents' })).toBeTruthy()
    expect(screen.getByRole('status').textContent).toBe(shownWords('acme', null))
  })

  it("reads no row for a channel's administrator, who reads none", async () => {
    const calls = api({ beta: true })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }]))
    await screen.findByRole('group', { name: 'tenant:beta 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:beta's documents" })).toBeNull()
    expect(calls.some((c) => c.path.startsWith('/documents/'))).toBe(false)
  })

  it("tells an auditor who administers a channel the state, the tenant's own source left out", async () => {
    const calls = api({ beta: false })
    page(new Perms(false, [{ principal: 'p', verbs: ['admin'], channel: 'prod' }], true))
    await documents('tenant:beta')
    await screen.findByRole('group', { name: 'tenant:acme 1.0 actions' })
    expect(screen.queryByRole('group', { name: "tenant:acme's documents" })).toBeNull()
    expect(calls.some((c) => c.path === '/documents/tenant:acme/extensions/maps')).toBe(false)
  })
})
