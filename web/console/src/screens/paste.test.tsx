import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Client } from '../lib/http'
import { covers, coveringRow, parseBlock, rowName } from '../lib/paste'
import type { Credential } from './Credentials'
import { Upstreams } from './Upstreams'

// Spec 0053 phase 5c-7 (P54; spec 0049's PR 3): the paste block a source prints, parsed by New
// upstream: its prefix and keys fill the form; with a token endpoint and a client, one Add makes a
// credential row, the upstream naming it and a check, unless a row covers the prefix.

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

type Call = { method: string; path: string; body?: unknown }

function api(answer: (c: Call) => Response) {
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
const block = { prefix: 'https://src.example/acme/prod', keys: [fp], token_url: 'https://src.example/oauth2/token', client_id: 'sa-1' }

const row = (name: string, prefix: string, more: object = {}): Credential => ({ name, origin: 'row', kind: 'client_credentials', token_url: block.token_url,
  client_id: block.client_id, prefix, allow_public: false, used_by: [], created_at: '', changed_at: '', etag: '"v1"', ...more })
const file = (name: string): Credential => ({ name, origin: 'file', kind: 'token_file', prefixes: ['https://other.example/'], allow_public: false })

describe('the paste block', () => {
  it('is parsed: prefix and keys, and a token endpoint with its client', () => {
    expect(parseBlock(JSON.stringify(block))).toEqual(block)
    expect(parseBlock(` {"prefix": " https://src.example/acme/prod ", "keys": ["${fp}", "sha256:c"]}\n`))
      .toEqual({ prefix: 'https://src.example/acme/prod', keys: [fp, 'sha256:c'] })
  })

  it('ignores a member it does not know, and a null one', () => {
    expect(parseBlock(JSON.stringify({ ...block, v: 2, channel: 'prod', note: { any: 'thing' } }))).toEqual(block)
    expect(parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], token_url: null, client_id: null }))).toEqual({ prefix: block.prefix, keys: [fp] })
  })

  it('is refused without a member it needs, or with one of the pair alone', () => {
    expect(() => parseBlock('prefix: https://x')).toThrow(/not JSON/)
    expect(() => parseBlock('[1]')).toThrow(/a JSON object/)
    expect(() => parseBlock(JSON.stringify({ keys: [fp] }))).toThrow(/no prefix/)
    expect(() => parseBlock(JSON.stringify({ prefix: '', keys: [fp] }))).toThrow(/no prefix/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [] }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: fp }))).toThrow(/no keys/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], token_url: block.token_url }))).toThrow(/alone/)
    expect(() => parseBlock(JSON.stringify({ prefix: block.prefix, keys: [fp], client_id: 'sa-1' }))).toThrow(/alone/)
    expect(() => parseBlock(JSON.stringify({ ...block, client_id: 7 }))).toThrow(/text/)
  })

  it("finds the row whose prefix covers the upstream's, as the server does", () => {
    expect(covers('https://src.example/acme', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme/', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme/prod', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://SRC.example/', 'https://src.example/acme/prod')).toBe(true)
    expect(covers('https://src.example/acme', 'https://src.example/acmeco/prod')).toBe(false)
    expect(covers('https://src.example:8443/acme', 'https://src.example/acme/prod')).toBe(false)
    expect(covers('https://other.example/acme', 'https://src.example/acme/prod')).toBe(false)
    expect(covers('http://src.example/acme', 'http://src.example/acme/prod')).toBe(false)
    const creds = [row('wide', 'https://src.example/'), row('narrow', 'https://src.example/acme'), row('else', 'https://other.example/'), file('f')]
    expect(coveringRow(creds, block.prefix)?.name).toBe('narrow')
    expect(coveringRow(creds, 'https://third.example/x')).toBeUndefined()
  })

  it("names a new row by the upstream's name when it fits and is free", () => {
    expect(rowName('vendor', [])).toEqual({ name: 'vendor' })
    expect(rowName('1vendor', []).name).toBe('')
    expect(rowName('a'.repeat(33), []).why).toMatch(/not a credential’s/)
    expect(rowName('vendor', [row('vendor', 'https://x.example/')]).why).toMatch(/A credential row has the name vendor/)
    expect(rowName('vendor', [file('vendor')]).why).toMatch(/configuration file has the name vendor/)
  })
})

describe('New upstream with a pasted block', () => {
  const server = () => new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })

  /** The upstreams' list, the registered versions, the credentials and the three calls' answers. */
  function serve(o: { creds?: Credential[]; credential?: Response; upstream?: () => Response; check?: Response } = {}) {
    return api((c) => {
      if (c.method === 'GET') {
        if (c.path === '/api/v1/credentials') return json({ credentials: o.creds ?? [] })
        if (c.path === '/api/v1/duckdb-versions') return json({ duckdb_versions: [] })
        return json({ upstreams: [] })
      }
      if (c.path === '/api/v1/credentials') return o.credential ?? json({}, 201)
      if (c.path === '/api/v1/upstreams') return o.upstream?.() ?? json({}, 201)
      return o.check ?? json({ outcome: 'client', status: 401, error: 'invalid_client', checked_at: '2026-12-11T10:00:00Z' })
    })
  }

  async function open(b: object, name: string) {
    render(<MemoryRouter><Upstreams client={server()} root="/server" /></MemoryRouter>)
    fireEvent.click(await screen.findByRole('button', { name: 'New upstream' }))
    fireEvent.change(screen.getByLabelText('Paste block'), { target: { value: JSON.stringify(b) } })
    fireEvent.click(screen.getByRole('button', { name: 'Fill' }))
    await waitFor(() => expect((screen.getByLabelText('Repository prefix') as HTMLInputElement).value).toBe((b as typeof block).prefix))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: name } })
  }

  const writes = (calls: Call[]) => calls.filter((c) => c.method === 'POST')

  it('fills the prefix and keys; without a token endpoint, Add makes the upstream alone', async () => {
    const calls = serve()
    await open({ prefix: block.prefix, keys: [fp, 'sha256:c'], channel: 'prod' }, 'vendor')
    expect((screen.getByLabelText('Pinned keys') as HTMLInputElement).value).toBe(`${fp}, sha256:c`)
    expect(screen.getByLabelText('Credential')).toBeTruthy() // the free credential field stays
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0]).toMatchObject({ path: '/api/v1/upstreams', body: { name: 'vendor', kind: 'repository', prefix: block.prefix, keys: [fp, 'sha256:c'] } })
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

  it('makes the row by the upstream’s name, the upstream naming it, and a check, and shows each', async () => {
    const calls = serve()
    await open({ ...block, extra: true }, 'vendor')
    expect((screen.getByLabelText('Credential name') as HTMLInputElement).value).toBe('vendor')
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await screen.findByText(/made, for/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
    expect(writes(calls)[0].body).toEqual({ name: 'vendor', prefix: block.prefix, token_url: block.token_url, client_id: 'sa-1', scope: '', audience: '',
      allow_public: false })
    expect(writes(calls)[1].body).toMatchObject({ name: 'vendor', kind: 'repository', prefix: block.prefix, keys: [fp], credential: 'vendor' })
    expect(screen.getByRole('link', { name: 'vendor' }).getAttribute('href')).toBe('/server/upstreams/vendor')
    expect(screen.getByText(/refuses the client \(it answered 401 invalid_client\)/)).toBeTruthy()
    // the credentials were read first
    expect(calls.findIndex((c) => c.method === 'GET' && c.path === '/api/v1/credentials'))
      .toBeLessThan(calls.findIndex((c) => c.method === 'POST'))
  })

  it('lets a public upstream’s row allow public releases', async () => {
    const calls = serve()
    await open(block, 'vendor')
    fireEvent.change(screen.getByLabelText('New releases are'), { target: { value: 'public' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await screen.findByText(/made, for/)
    expect(writes(calls)[0].body).toMatchObject({ allow_public: true })
    expect(writes(calls)[1].body).toMatchObject({ visibility: 'public', credential: 'vendor' })
  })

  for (const [what, name, creds, why] of [
    ['does not fit a credential’s', 'vendor-' + 'x'.repeat(30), [], /not a credential’s/],
    ['is a row’s', 'vendor', [row('vendor', 'https://other.example/')], /A credential row has the name vendor/],
    ['is a file entry’s', 'vendor', [file('vendor')], /configuration file has the name vendor/],
  ] as [string, string, Credential[], RegExp][]) {
    it(`asks for a name when the upstream’s ${what}`, async () => {
      const calls = serve({ creds })
      await open(block, name)
      const field = screen.getByLabelText('Credential name') as HTMLInputElement
      expect(field.value).toBe('')
      expect(screen.getByText(why)).toBeTruthy()
      expect((screen.getByRole('button', { name: 'Add' }) as HTMLButtonElement).disabled).toBe(true)
      fireEvent.change(field, { target: { value: 'src-acme' } })
      fireEvent.click(screen.getByRole('button', { name: 'Add' }))
      await screen.findByText(/made, for/)
      expect(writes(calls)[0].body).toMatchObject({ name: 'src-acme' })
      expect(writes(calls)[1].body).toMatchObject({ name, credential: 'src-acme' })
    })
  }

  it('names the row that covers the prefix, and makes none', async () => {
    const calls = serve({ creds: [row('acme', 'https://src.example/acme'), row('other', 'https://other.example/')] })
    await open(block, 'vendor')
    expect(screen.getByText(/covers the prefix/)).toBeTruthy()
    expect(screen.queryByLabelText('Credential name')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0]).toMatchObject({ path: '/api/v1/upstreams', body: { name: 'vendor', credential: 'acme' } })
  })

  it('says when the covering row is not the block’s endpoint or client', async () => {
    serve({ creds: [row('acme', 'https://src.example/acme', { client_id: 'sa-old' })] })
    await open(block, 'vendor')
    expect(screen.getByText(/not the block’s/)).toBeTruthy()
  })

  it('shows a 409 of the row (upstreams naming the name already), asks for another name, and makes nothing else', async () => {
    const calls = serve({ credential: problem(409, 'the upstreams old name vendor already: clear their credential first') })
    await open(block, 'vendor')
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect((await screen.findByRole('alert')).textContent).toContain('the upstreams old name vendor already')
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials'])
    expect((screen.getByLabelText('Credential name') as HTMLInputElement).value).toBe('')
    expect((screen.getByRole('button', { name: 'Add' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('keeps the row when the upstream’s call fails, says so, and names it at the next Add', async () => {
    let fail = true
    const calls = serve({ upstream: () => (fail ? problem(400, 'an extension name is invalid') : json({}, 201)) })
    await open(block, 'vendor')
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect((await screen.findByRole('alert')).textContent).toContain('an extension name is invalid')
    expect(screen.getByText(/was made and stays; the upstream was not added/)).toBeTruthy()
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams'])
    fail = false
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await screen.findByText(/made, for/)
    expect(writes(calls).map((c) => c.path)).toEqual(['/api/v1/credentials', '/api/v1/upstreams', '/api/v1/upstreams', '/api/v1/credentials/vendor/check'])
    expect(writes(calls)[2].body).toMatchObject({ credential: 'vendor' })
  })

  it('shows a check that failed as such, the row and the upstream made', async () => {
    serve({ check: problem(500, 'the credential could not be read') })
    await open(block, 'vendor')
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await screen.findByText(/made, for/)
    expect(screen.getByRole('alert').textContent).toContain('the credential could not be read')
  })

  it('leaves a bundle-mode upstream without a credential', async () => {
    const calls = serve()
    await open(block, 'vendor')
    fireEvent.change(screen.getByLabelText('Mode'), { target: { value: 'bundle' } })
    expect(screen.queryByLabelText('Credential name')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(1))
    expect(writes(calls)[0].body).not.toHaveProperty('credential')
  })
})
