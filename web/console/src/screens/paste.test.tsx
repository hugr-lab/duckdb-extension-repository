import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Client } from '../lib/http'
import { clientElsewhere, covers, coveringRow, parseBlock, rowName } from '../lib/paste'
import type { Credential } from './Credentials'
import { Upstreams } from './Upstreams'

// Spec 0053 phase 5c-7 (P54; spec 0049's PR 3): the paste block a source prints, parsed by New
// upstream: its prefix and keys fill the form; with a token endpoint and a client, the block's row
// covering the prefix is named, or one Add makes a credential row, the upstream naming it and a check.

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

type Call = { method: string; path: string; body?: unknown }

function api(answer: (c: Call) => Response | Promise<Response>) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const c = { method: init?.method ?? 'GET', path: new URL(input).pathname, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined }
    calls.push(c)
    return answer(c)
  }))
  return calls
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const problem = (status: number, detail: string) =>
  new Response(JSON.stringify({ title: detail, detail }), { status, headers: { 'Content-Type': 'application/problem+json' } })

const fp = 'sha256:' + 'b'.repeat(64)
const fp2 = 'sha256:' + 'c'.repeat(64)
const block = { prefix: 'https://src.example/acme/prod', keys: [fp], token_url: 'https://src.example/oauth2/token', client_id: 'sa-1' }

const row = (name: string, prefix: string, more: object = {}): Credential => ({ name, origin: 'row', kind: 'client_credentials', token_url: block.token_url,
  client_id: block.client_id, prefix, allow_public: false, used_by: [], created_at: '', changed_at: '', etag: '"v1"', ...more })
const file = (name: string): Credential => ({ name, origin: 'file', kind: 'token_file', prefixes: ['https://other.example/'], allow_public: false })

describe('the paste block', () => {
  it('is parsed, its values trimmed: prefix and keys, and a token endpoint with its client', () => {
    expect(parseBlock(JSON.stringify(block))).toEqual(block)
    expect(parseBlock(` {"prefix": " https://src.example/acme/prod ", "keys": [" ${fp} ", "${fp2}"], "token_url": " ${block.token_url}\\t", "client_id": " sa-1 "}\n`))
      .toEqual({ ...block, keys: [fp, fp2] })
    expect(parseBlock(JSON.stringify({ ...block, v: 1 }))).toEqual(block)
  })

  it('ignores a member it does not know, and a null one', () => {
    expect(parseBlock(JSON.stringify({ ...block, channel: 'prod', note: { any: 'thing' } }))).toEqual(block)
    expect(parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], token_url: null, client_id: null, v: null }))).toEqual({ prefix: block.prefix, keys: [fp] })
  })

  it('refuses a block of a later version (spec 0046)', () => {
    expect(() => parseBlock(JSON.stringify({ ...block, v: 2 }))).toThrow(/later version \(v 2\): upgrade this kista, or ask the source for a v1 block/)
    expect(() => parseBlock(JSON.stringify({ ...block, v: '1' }))).toThrow(/later version/)
  })

  it('is refused without a member it needs, with one of the pair alone, or with a value of another form', () => {
    expect(() => parseBlock('prefix: https://x')).toThrow(/not JSON/)
    expect(() => parseBlock('[1]')).toThrow(/a JSON object/)
    expect(() => parseBlock(JSON.stringify({ keys: [fp] }))).toThrow(/no prefix/)
    expect(() => parseBlock(JSON.stringify({ prefix: '', keys: [fp] }))).toThrow(/no prefix/)
    expect(() => parseBlock(JSON.stringify({ prefix: 'http://src.example/acme/prod', keys: [fp] }))).toThrow(/prefix is not an https address/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [] }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: fp }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp, 7] }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp, ' '] }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: ['sha256:c'] }))).toThrow(/64 lowercase hex digits/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp.toUpperCase()] }))).toThrow(/64 lowercase hex digits/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], token_url: block.token_url }))).toThrow(/alone/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], client_id: 'sa-1' }))).toThrow(/alone/)
    expect(() => parseBlock(JSON.stringify({ ...block, client_id: 7 }))).toThrow(/text/)
    expect(() => parseBlock(JSON.stringify({ ...block, token_url: 'http://127.0.0.1/token' }))).toThrow(/token_url is not an https address/)
  })

  it("finds the block's row whose prefix covers the upstream's, as the server covers", () => {
    expect(covers('https://src.example/acme', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme/', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme/prod', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://SRC.example/', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme', 'https://src.example/acmeco/prod')).toBe(false)
    expect(covers('https://src.example:8443/acme', 'https://src.example/acme/prod')).toBe(false)
    expect(covers('https://other.example/acme', 'https://src.example/acme/prod')).toBe(false)
    expect(covers('http://src.example/acme', 'http://src.example/acme/prod')).toBe(false)
    expect(covers('https://src.example/acme', 'http://src.example/acme/prod')).toBe(false)
    const creds = [row('wide', 'https://src.example/'), row('narrow', 'https://src.example/acme'), row('else', 'https://other.example/'), file('f'),
      row('narrower', 'https://src.example/acme/prod', { client_id: 'sa-2' })]
    expect(coveringRow(creds, block.prefix, block)?.name).toBe('narrow') // narrower is another client's
    expect(coveringRow(creds, 'https://third.example/x', block)).toBeUndefined()
    expect(coveringRow([row('b', 'https://src.example/acme'), row('a', 'https://src.example/acme')], block.prefix, block)?.name).toBe('a')
    expect(coveringRow(creds, block.prefix, { ...block, token_url: 'https://src.example/other' })).toBeUndefined()
  })

  it("finds a row of the block's client for another host", () => {
    expect(clientElsewhere([row('a', 'https://other.example/acme')], block.prefix, block)?.name).toBe('a')
    expect(clientElsewhere([row('a', 'https://src.example:8443/acme')], block.prefix, block)?.name).toBe('a')
    expect(clientElsewhere([row('a', 'https://src.example/other')], block.prefix, block)).toBeUndefined() // the same host
    expect(clientElsewhere([row('a', 'https://other.example/acme', { client_id: 'sa-2' })], block.prefix, block)).toBeUndefined()
  })

  it("names a new row by the upstream's name when it fits and is free", () => {
    expect(rowName('vendor', [])).toEqual({ name: 'vendor' })
    expect(rowName('1vendor', []).name).toBe('')
    expect(rowName('a'.repeat(33), []).why).toMatch(/not a credential’s/)
    expect(rowName('client-key', []).why).toMatch(/client-key is the route of the server’s client key/)
    expect(rowName('vendor', [row('vendor', 'https://x.example/')]).why).toMatch(/A credential row has the name vendor/)
    expect(rowName('vendor', [file('vendor')]).why).toMatch(/configuration file has the name vendor/)
  })
})

describe('New upstream with a pasted block', () => {
  const server = () => new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })

  /** The upstreams' list, the registered versions, the credentials and the three calls' answers. */
  function serve(o: { creds?: Credential[]; credential?: () => Response; upstream?: () => Response; check?: () => Response | Promise<Response> } = {}) {
    return api((c) => {
      if (c.method === 'GET') {
        if (c.path === '/api/v1/credentials') return json({ credentials: o.creds ?? [] })
        if (c.path === '/api/v1/duckdb-versions') return json({ duckdb_versions: [] })
        return json({ upstreams: [] })
      }
      if (c.path === '/api/v1/credentials') return o.credential?.() ?? json({}, 201)
      if (c.path === '/api/v1/upstreams') return o.upstream?.() ?? json({}, 201)
      return o.check?.() ?? json({ outcome: 'client', status: 401, error: 'invalid_client', checked_at: '2026-12-11T10:00:00Z' })
    })
  }

  async function paste(b: object) {
    fireEvent.change(screen.getByLabelText('Paste block'), { target: { value: JSON.stringify(b) } })
    fireEvent.click(screen.getByRole('button', { name: 'Fill' }))
    await waitFor(() => expect((screen.getByLabelText('Repository prefix') as HTMLInputElement).value).toBe((b as typeof block).prefix))
  }

  async function open(b: object, name: string) {
    render(<MemoryRouter><Upstreams client={server()} root="/server" /></MemoryRouter>)
    fireEvent.click(await screen.findByRole('button', { name: 'New upstream' }))
    await paste(b)
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: name } })
  }

  const writes = (calls: Call[]) => calls.filter((c) => c.method === 'POST')
  const add = () => screen.getByRole('button', { name: 'Add' }) as HTMLButtonElement
  const nameField = () => screen.getByLabelText('Credential name') as HTMLInputElement

  it('fills the prefix and keys; without a token endpoint, Add makes the upstream alone', async () => {
    const calls = serve()
    await open({ prefix: block.prefix, keys: [fp, fp2], channel: 'prod' }, 'vendor')
    expect((screen.getByLabelText('Pinned keys') as HTMLInputElement).value).toBe(`${fp}, ${fp2}`)
    expect(screen.getByLabelText('Credential')).toBeTruthy() // the free credential field stays
    expect((screen.getByLabelText('Paste block') as HTMLTextAreaElement).maxLength).toBe(64 * 1024)
    fireEvent.click(add())
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0]).toMatchObject({ path: '/api/v1/upstreams', body: { name: 'vendor', kind: 'repository', prefix: block.prefix, keys: [fp, fp2] } })
    expect(writes(calls)[0].body).not.toHaveProperty('credential')
    expect(calls.some((c) => c.path === '/api/v1/credentials')).toBe(false)
  })

  it('refuses a block without its keys, saying so, and fills nothing', async () => {
    serve()
    render(<MemoryRouter><Upstreams client={server()} root="/server" /></MemoryRouter>)
    fireEvent.click(await screen.findByRole('button', { name: 'New upstream' }))
    fireEvent.change(screen.getByLabelText('Paste block'), { target: { value: JSON.stringify({ prefix: block.prefix }) } })
    fireEvent.click(screen.getByRole('button', { name: 'Fill' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/no keys/)
    expect(screen.queryByLabelText('Repository prefix')).toBeNull() // still DuckDB core
  })

  it('makes the row by the upstream’s name, the upstream naming it, and a check, and shows each, no Add while it checks', async () => {
    let answer: (r: Response) => void = () => {}
    const calls = serve({ check: () => new Promise<Response>((r) => { answer = r }) })
    await open({ ...block, extra: true }, 'vendor')
    expect(nameField().value).toBe('vendor')
    expect(screen.getByText(/a letter, then lowercase letters, digits and -, at most 32/)).toBeTruthy()
    fireEvent.click(add())
    // the card at once, the check pending inside it: no Add to press again
    expect((await screen.findByRole('status')).textContent).toBe('Checking the row…')
    expect(screen.queryByRole('button', { name: 'Add' })).toBeNull()
    const link = screen.getByRole('link', { name: 'vendor' })
    expect(link.getAttribute('href')).toBe('/server/upstreams/vendor')
    expect(document.activeElement).toBe(link)
    // the upstreams' list read again
    expect(calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/upstreams')).toHaveLength(2)
    answer(json({ outcome: 'client', status: 401, error: 'invalid_client', checked_at: '2026-12-11T10:00:00Z' }))
    expect(await screen.findByText(/refuses the client \(it answered 401 invalid_client\)/)).toBeTruthy()
    expect(screen.getByText(/made, for/)).toBeTruthy()
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
    expect(writes(calls)[0].body).toEqual({ name: 'vendor', prefix: block.prefix, token_url: block.token_url, client_id: 'sa-1', scope: '', audience: '',
      allow_public: false })
    expect(writes(calls)[1].body).toMatchObject({ name: 'vendor', kind: 'repository', prefix: block.prefix, keys: [fp], credential: 'vendor' })
    // the credentials were read first
    expect(calls.findIndex((c) => c.method === 'GET' && c.path === '/api/v1/credentials'))
      .toBeLessThan(calls.findIndex((c) => c.method === 'POST'))
  })

  it('makes a public upstream’s row allow public releases only when asked', async () => {
    const calls = serve()
    await open(block, 'vendor')
    fireEvent.change(screen.getByLabelText('New releases are'), { target: { value: 'public' } })
    expect(screen.getByText(/check Allow public releases, or make the releases private/)).toBeTruthy()
    expect(add().disabled).toBe(true)
    fireEvent.click(screen.getByRole('checkbox', { name: /Allow public releases/ }))
    expect(add().disabled).toBe(false)
    fireEvent.click(add())
    await screen.findByText(/made, for/)
    expect(writes(calls)[0].body).toMatchObject({ allow_public: true })
    expect(writes(calls)[1].body).toMatchObject({ visibility: 'public', credential: 'vendor' })
  })

  for (const [what, name, creds, why] of [
    ['does not fit a credential’s', 'vendor-' + 'x'.repeat(30), [], /not a credential’s/],
    ['is the client key’s route', 'client-key', [], /route of the server’s client key/],
    ['is a row’s', 'vendor', [row('vendor', 'https://other.example/', { client_id: 'sa-2' })], /A credential row has the name vendor/],
    ['is a file entry’s', 'vendor', [file('vendor')], /configuration file has the name vendor/],
  ] as [string, string, Credential[], RegExp][]) {
    it(`asks for a name when the upstream’s ${what}`, async () => {
      const calls = serve({ creds })
      await open(block, name)
      expect(nameField().value).toBe('')
      expect(screen.getByText(why)).toBeTruthy()
      expect(add().disabled).toBe(true)
      fireEvent.change(nameField(), { target: { value: 'src-acme' } })
      fireEvent.click(add())
      await screen.findByText(/made, for/)
      expect(writes(calls)[0].body).toMatchObject({ name: 'src-acme' })
      expect(writes(calls)[1].body).toMatchObject({ name, credential: 'src-acme' })
    })
  }

  it("names the block's row that covers the prefix, makes none, and checks it", async () => {
    const calls = serve({ creds: [row('acme', 'https://src.example/acme'), row('other', 'https://other.example/', { client_id: 'sa-2' })] })
    await open(block, 'vendor')
    expect(screen.getByText(/has the block’s token endpoint and client and covers the prefix/)).toBeTruthy()
    expect(screen.queryByLabelText('Credential name')).toBeNull()
    fireEvent.click(add())
    await screen.findByText(/covers the prefix: named, none made/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/upstreams', '/api/v1/credentials/acme/check'])
    expect(writes(calls)[0].body).toMatchObject({ name: 'vendor', credential: 'acme' })
  })

  it('warns when the covering row does not allow public releases and the upstream is public', async () => {
    serve({ creds: [row('acme', 'https://src.example/acme')] })
    await open(block, 'vendor')
    expect(screen.queryByText(/does not allow public releases/)).toBeNull()
    fireEvent.change(screen.getByLabelText('New releases are'), { target: { value: 'public' } })
    expect(screen.getByText(/does not allow public releases/)).toBeTruthy()
  })

  it('makes a new row when the covering one is another client’s', async () => {
    const calls = serve({ creds: [row('acme', 'https://src.example/acme', { client_id: 'sa-old' })] })
    await open(block, 'vendor')
    expect(screen.queryByText(/covers the prefix/)).toBeNull()
    fireEvent.click(add())
    await screen.findByText(/made, for/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
  })

  it("makes no row from the paste when the block's client has a row for another host", async () => {
    const calls = serve({ creds: [row('enterest', 'https://repo.example/acme')] })
    await open(block, 'vendor')
    expect(screen.getByRole('alert').textContent).toMatch(/would send that client’s tokens to this prefix’s host too/)
    expect(screen.queryByLabelText('Credential name')).toBeNull()
    expect(add().disabled).toBe(true)
    fireEvent.submit(add().closest('form')!)
    await new Promise((r) => setTimeout(r, 0))
    expect(writes(calls)).toHaveLength(0)
  })

  it('shows a 409 of the row (upstreams naming the name already), asks for another name, and makes nothing else', async () => {
    const calls = serve({ credential: () => problem(409, 'the upstreams old name vendor already: clear their credential first') })
    await open(block, 'vendor')
    fireEvent.click(add())
    expect((await screen.findByRole('alert')).textContent).toContain('the upstreams old name vendor already')
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials'])
    expect(nameField().value).toBe('')
    expect(add().disabled).toBe(true)
  })

  it('keeps the name after another refusal of the row', async () => {
    const calls = serve({ credential: () => problem(400, 'token_url must be https') })
    await open(block, 'vendor')
    fireEvent.click(add())
    expect((await screen.findByRole('alert')).textContent).toContain('token_url must be https')
    expect(writes(calls)).toHaveLength(1)
    expect(nameField().value).toBe('vendor')
  })

  it('keeps the row when the upstream’s call fails, locks what it was made for, and names it at the next Add', async () => {
    let fail = true
    const calls = serve({ upstream: () => (fail ? problem(400, 'an extension name is invalid') : json({}, 201)) })
    await open(block, 'vendor')
    fireEvent.click(add())
    expect((await screen.findByRole('alert')).textContent).toContain('an extension name is invalid')
    expect(screen.getByText(/was made and stays; the upstream was not added/)).toBeTruthy()
    expect(screen.getByText(/no public releases\) and stays: Add names it/)).toBeTruthy()
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams'])
    // the prefix and the visibility the row was made for stay, and so does its name
    expect((screen.getByLabelText('Repository prefix') as HTMLInputElement).readOnly).toBe(true)
    expect((screen.getByLabelText('New releases are') as HTMLSelectElement).disabled).toBe(true)
    expect((screen.getByRole('checkbox', { name: /Allow public releases/ }) as HTMLInputElement).disabled).toBe(true)
    expect(nameField().readOnly).toBe(true)
    // the name of the upstream changes; the row's does not
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'vendor2' } })
    expect(nameField().value).toBe('vendor')
    fail = false
    fireEvent.click(add())
    await screen.findByText(/made, for/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
    expect(writes(calls)[2].body).toMatchObject({ name: 'vendor2', credential: 'vendor' })
  })

  it('starts over at another Fill, saying once that the made row stays', async () => {
    const calls = serve({ upstream: () => problem(400, 'no') })
    await open(block, 'vendor')
    fireEvent.click(add())
    await screen.findByText(/was made and stays/)
    await paste({ ...block, prefix: 'https://src.example/acme/dev' })
    expect(screen.getByText(/this form made stays: no upstream names it yet/)).toBeTruthy()
    expect((screen.getByLabelText('Repository prefix') as HTMLInputElement).readOnly).toBe(false)
    expect(nameField().readOnly).toBe(false)
    expect(nameField().value).toBe('vendor')
    expect(calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/credentials')).toHaveLength(2)
  })

  it('starts over at another mode, the made row then the covering one', async () => {
    const calls = serve({ upstream: () => (calls.filter((c) => c.path === '/api/v1/upstreams' && c.method === 'POST').length === 1 ? problem(400, 'no')
      : json({}, 201)) })
    await open(block, 'vendor')
    fireEvent.click(add())
    await screen.findByText(/was made and stays/)
    fireEvent.change(screen.getByLabelText('Mode'), { target: { value: 'pull-through' } })
    expect(screen.getByText(/this form made stays/)).toBeTruthy()
    expect(screen.getByText(/has the block’s token endpoint and client and covers the prefix/)).toBeTruthy()
    fireEvent.click(add())
    await screen.findByText(/covers the prefix: named, none made/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
  })

  it('takes the upstream’s name again after another Fill', async () => {
    serve()
    await open(block, 'vendor')
    fireEvent.change(nameField(), { target: { value: 'typed' } })
    await paste(block)
    expect(nameField().value).toBe('vendor')
  })

  it('shows a check that failed as such, the row and the upstream made', async () => {
    serve({ check: () => problem(500, 'the credential could not be read') })
    await open(block, 'vendor')
    fireEvent.click(add())
    await screen.findByText(/made, for/)
    expect((await screen.findByRole('alert')).textContent).toContain('the credential could not be read')
  })

  it('leaves a bundle-mode upstream without a credential', async () => {
    const calls = serve()
    await open(block, 'vendor')
    fireEvent.change(screen.getByLabelText('Mode'), { target: { value: 'bundle' } })
    expect(screen.queryByLabelText('Credential name')).toBeNull()
    fireEvent.click(add())
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0].body).not.toHaveProperty('credential')
    expect(within(document.body).queryByText(/Checking the row/)).toBeNull()
  })
})
