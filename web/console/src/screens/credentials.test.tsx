import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Client } from '../lib/http'
import { type CheckResult, type Credential, Credentials, checkedText, outcomeText, rowBody } from './Credentials'

// Spec 0053 phase 5c-7 (spec 0049's PR 3): the server's Credentials page writes credential rows: +
// Credential, a row's Change… (If-Match), Remove… (a 409 naming the upstreams) and Check now, each
// outcome in words; a file entry offers none; without a client key no row is offered.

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

type Call = { method: string; path: string; body?: unknown; headers: Record<string, string> }

function api(answer: (c: Call) => Response | Promise<Response>) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const c = { method: init?.method ?? 'GET', path: new URL(input).pathname, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
      headers: (init?.headers ?? {}) as Record<string, string> }
    calls.push(c)
    return answer(c)
  }))
  return calls
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const problem = (status: number, detail: string) =>
  new Response(JSON.stringify({ title: detail, detail }), { status, headers: { 'Content-Type': 'application/problem+json' } })
const server = () => new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })

const enterest: Credential = { origin: 'row', name: 'enterest', kind: 'client_credentials', token_url: 'https://idp.example/oauth2/token', client_id: 'client-1',
  scope: 'read', prefix: 'https://enterest.example/acme', allow_public: false, used_by: [{ upstream: 'paid' }], created_at: '', changed_at: '', etag: '"v3"' }
const gh: Credential = { origin: 'file', name: 'gh', kind: 'token_file', prefixes: ['https://ext.example/acme/prod'], allow_public: false }
const pem = '-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----\n'
const checked = '2026-12-11T10:00:00Z'

/** The list (by the number of reads so far), the client key (false: none; a number: that status) and
 * the writes' answers. */
function serve(o: { key?: false | number; list?: (n: number) => Credential[]; write?: (c: Call) => Response | undefined; check?: CheckResult } = {}) {
  let reads = 0
  return api((c) => {
    if (c.method === 'GET') {
      if (c.path.endsWith('/client-key')) {
        return o.key === false ? problem(404, 'no client key') : o.key ? problem(o.key, 'the client key could not be opened now')
          : json({ public_key: pem, fingerprint: 'sha256:' + 'a'.repeat(64) })
      }
      return json({ credentials: o.list?.(reads++) ?? [enterest, gh] })
    }
    if (c.path.endsWith('/check')) return json(o.check ?? { outcome: 'ok', checked_at: checked })
    return o.write?.(c) ?? (c.method === 'DELETE' ? new Response(null, { status: 204 }) : json({}, c.method === 'POST' ? 201 : 200))
  })
}

const writes = (calls: Call[]) => calls.filter((c) => c.method !== 'GET')
const rowOf = async (name: string) => (await screen.findByText(name)).closest('tr')!

describe('a credential row', () => {
  it('is sent with every member, trimmed', () => {
    expect(rowBody({ name: ' a ', prefix: 'https://p.example/x ', token_url: ' https://t.example/token', client_id: 'c', scope: '', audience: ' aud ',
      allow_public: true })).toEqual({ name: 'a', prefix: 'https://p.example/x', token_url: 'https://t.example/token', client_id: 'c', scope: '', audience: 'aud',
      allow_public: true })
  })

  it('is added with + Credential, then checked, the outcome shown', async () => {
    const calls = serve({ check: { outcome: 'client', status: 401, error: 'invalid_client', checked_at: checked } })
    render(<Credentials client={server()} />)
    fireEvent.click(await screen.findByRole('button', { name: '+ Credential' }))
    const form = screen.getByRole('form', { name: 'New credential row' })
    fireEvent.change(within(form).getByLabelText('Name'), { target: { value: 'vendor' } })
    fireEvent.change(within(form).getByLabelText('Prefix'), { target: { value: 'https://vendor.example/acme' } })
    fireEvent.change(within(form).getByLabelText('Token URL'), { target: { value: 'https://vendor.example/oauth2/token' } })
    fireEvent.change(within(form).getByLabelText('Client id'), { target: { value: 'kista-mirror' } })
    fireEvent.change(within(form).getByLabelText('Audience'), { target: { value: 'api://vendor' } })
    fireEvent.click(within(form).getByRole('checkbox', { name: /Allow public releases/ }))
    fireEvent.click(within(form).getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(2))
    expect(writes(calls)[0]).toMatchObject({ method: 'POST', path: '/api/v1/credentials', body: { name: 'vendor', prefix: 'https://vendor.example/acme',
      token_url: 'https://vendor.example/oauth2/token', client_id: 'kista-mirror', scope: '', audience: 'api://vendor', allow_public: true } })
    expect(writes(calls)[1]).toMatchObject({ method: 'POST', path: '/api/v1/credentials/vendor/check' })
    expect(screen.queryByRole('form', { name: 'New credential row' })).toBeNull()
  })

  it('is offered while the client key cannot be opened now', async () => {
    serve({ key: 503 })
    render(<Credentials client={server()} />)
    expect((await screen.findByRole('alert')).textContent).toContain('the client key could not be opened now')
    expect(screen.getByRole('button', { name: '+ Credential' })).toBeTruthy()
    expect(screen.queryByText(/No row can be added/)).toBeNull()
  })

  it('is not offered without the server’s client key, and the page says why', async () => {
    serve({ key: false })
    render(<Credentials client={server()} />)
    expect(await screen.findByText(/No row can be added without the server's client key/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: '+ Credential' })).toBeNull()
    expect(screen.getByText(/upstreams\.client_key names one/)).toBeTruthy()
  })

  it('is changed with its ETag, its name and prefix fixed, every member stated, then checked', async () => {
    const calls = serve()
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Change…' }))
    const form = screen.getByRole('form', { name: 'Change enterest' })
    expect(within(form).queryByLabelText('Name')).toBeNull()
    expect(within(form).queryByLabelText('Prefix')).toBeNull()
    expect((within(form).getByLabelText('Scope') as HTMLInputElement).value).toBe('read')
    fireEvent.change(within(form).getByLabelText('Client id'), { target: { value: 'client-2' } })
    fireEvent.change(within(form).getByLabelText('Scope'), { target: { value: '' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(2))
    expect(writes(calls)[0]).toMatchObject({ method: 'PUT', path: '/api/v1/credentials/enterest', headers: { 'If-Match': '"v3"' },
      body: { name: 'enterest', prefix: 'https://enterest.example/acme', token_url: 'https://idp.example/oauth2/token', client_id: 'client-2', scope: '',
        audience: '', allow_public: false } })
    expect(writes(calls)[1].path).toBe('/api/v1/credentials/enterest/check')
    expect(await screen.findByText('A token came: the credential works.')).toBeTruthy()
  })

  it('opens its change with the focus on its first field, and its actions grouped under its name', async () => {
    serve()
    render(<Credentials client={server()} />)
    const actions = await screen.findByRole('group', { name: 'enterest actions' })
    expect(within(await rowOf('gh')).queryByRole('group')).toBeNull()
    fireEvent.click(within(actions).getByRole('button', { name: 'Change…' }))
    expect(document.activeElement).toBe(within(screen.getByRole('form', { name: 'Change enterest' })).getByLabelText('Token URL'))
  })

  it('says a change that met another one was not saved, and shows the row as it is now', async () => {
    const now = { ...enterest, client_id: 'client-9', etag: '"v4"' }
    const calls = serve({ list: (n) => [n === 0 ? enterest : now, gh], write: () => problem(412, 'the credential changed') })
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Change…' }))
    fireEvent.change(screen.getByLabelText('Client id'), { target: { value: 'mine' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect((await screen.findByRole('alert')).textContent?.trim())
      .toBe('The credential changed meanwhile: your changes were not saved; the form shows the row as it is now.')
    await waitFor(() => expect((screen.getByLabelText('Client id') as HTMLInputElement).value).toBe('client-9'))
    expect(calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/credentials')).toHaveLength(2)
    expect(calls.some((c) => c.path.endsWith('/check'))).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(writes(calls)).toHaveLength(2))
    expect(writes(calls)[1]).toMatchObject({ method: 'PUT', headers: { 'If-Match': '"v4"' }, body: { client_id: 'client-9' } })
  })

  it('is removed with the ETag it has at the confirmation', async () => {
    const now = { ...enterest, used_by: [], etag: '"v4"' }
    const calls = serve({ list: (n) => [n === 0 ? enterest : now, gh] })
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Remove…' }))
    expect(within(screen.getByRole('dialog')).getByText(/The upstreams paid name it/)).toBeTruthy()
    // the row changes while the dialog is open (here: its change saved)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Change…' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(within(screen.getByRole('dialog')).getByText(/No upstream names it/)).toBeTruthy())
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(writes(calls).some((c) => c.method === 'DELETE')).toBe(true))
    expect(writes(calls).find((c) => c.method === 'DELETE')).toMatchObject({ headers: { 'If-Match': '"v4"' } })
  })

  it('forgets its check once removed', async () => {
    serve() // the list still names it after the removal: another administrator added it again
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Check now' }))
    expect(within(await rowOf('enterest')).getByRole('status').textContent).toMatch(/A token came/)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Remove…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(screen.queryByText(/A token came/)).toBeNull())
  })

  it('is removed with its ETag; a 409 names the upstreams that name it', async () => {
    const calls = serve({ write: () => problem(409, 'the upstreams paid name the credential: give each another or none first') })
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Remove…' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/The upstreams paid name it/)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }))
    expect((await screen.findByRole('alert')).textContent).toContain('the upstreams paid name the credential')
    expect(writes(calls)).toEqual([expect.objectContaining({ method: 'DELETE', path: '/api/v1/credentials/enterest', headers: expect.objectContaining({ 'If-Match': '"v3"' }) })])
  })

  it('is checked now, the outcome in words with when it was asked', async () => {
    const calls = serve({ check: { outcome: 'clock', status: 401, error: 'invalid_client', clock_skew_seconds: 42, checked_at: checked } })
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Check now' }))
    const row = (await screen.findByText(/clock is 42 seconds ahead/)).closest('tr')!
    expect(within(row).getByRole('status').textContent).toMatch(/clock is 42 seconds ahead.*Checked /)
    expect(writes(calls)).toEqual([expect.objectContaining({ method: 'POST', path: '/api/v1/credentials/enterest/check' })])
  })

  it('keeps its actions disabled while a check runs', async () => {
    let answer: (r: Response) => void = () => {}
    api((c) => (c.method === 'POST' ? new Promise<Response>((r) => { answer = r })
      : c.path.endsWith('/client-key') ? json({ public_key: pem, fingerprint: 'sha256:' + 'a'.repeat(64) }) : json({ credentials: [enterest] })))
    render(<Credentials client={server()} />)
    const actions = await screen.findByRole('group', { name: 'enterest actions' })
    fireEvent.click(within(actions).getByRole('button', { name: 'Check now' }))
    await waitFor(() => expect((within(actions).getByRole('button', { name: 'Remove…' }) as HTMLButtonElement).disabled).toBe(true))
    answer(json({ outcome: 'ok', checked_at: checked }))
    await waitFor(() => expect((within(actions).getByRole('button', { name: 'Remove…' }) as HTMLButtonElement).disabled).toBe(false))
  })

  it('keeps one status per row, empty until a check, whatever its name', async () => {
    const constructor: Credential = { ...enterest, name: 'constructor', used_by: [] }
    serve({ list: () => [constructor, enterest, gh] })
    render(<Credentials client={server()} />)
    const row = await rowOf('constructor')
    const status = within(row).getByRole('status')
    expect(status.textContent).toBe('')
    expect(within(await rowOf('gh')).queryByRole('status')).toBeNull()
    fireEvent.click(within(row).getByRole('button', { name: 'Check now' }))
    await waitFor(() => expect(status.textContent).toMatch(/A token came/))
    expect(within(await rowOf('enterest')).getByRole('status').textContent).toBe('')
  })

  it('says a check whose call failed in the row', async () => {
    api((c) => (c.method === 'POST' ? problem(500, 'the credential could not be read')
      : c.path.endsWith('/client-key') ? json({ public_key: pem, fingerprint: 'sha256:' + 'a'.repeat(64) }) : json({ credentials: [enterest] })))
    render(<Credentials client={server()} />)
    fireEvent.click(within(await rowOf('enterest')).getByRole('button', { name: 'Check now' }))
    await waitFor(() => expect(within(screen.getByText('enterest').closest('tr')!).getByRole('status').textContent)
      .toBe('The check could not be made: the credential could not be read'))
  })

  it('of the file offers nothing', async () => {
    serve()
    render(<Credentials client={server()} />)
    const row = (await screen.findByText('gh')).closest('tr')!
    expect(within(row).queryByRole('button')).toBeNull()
  })
})

describe("a check's words", () => {
  const r = (o: Partial<CheckResult>): CheckResult => ({ outcome: 'ok', checked_at: checked, ...o })

  it('say each outcome, and what to do', () => {
    expect(outcomeText(r({}))).toBe('A token came: the credential works.')
    expect(outcomeText(r({ outcome: 'client', status: 401, error: 'invalid_client' })))
      .toBe("The token endpoint refuses the client (it answered 401 invalid_client): register the server's client key's public key there for this client, or correct the client id.")
    expect(outcomeText(r({ outcome: 'clock', clock_skew_seconds: 42 }))).toMatch(/clock is 42 seconds ahead of the endpoint's/)
    expect(outcomeText(r({ outcome: 'clock', clock_skew_seconds: -7200 }))).toMatch(/clock is 7200 seconds behind the endpoint's/)
    expect(outcomeText(r({ outcome: 'denied', status: 403 }))).toMatch(/knows the client and gives it no token \(it answered 403\): at the source, give the client the channels/)
    expect(outcomeText(r({ outcome: 'egress-host', host: 'idp.example' }))).toBe("The token endpoint's host idp.example is not on egress.hosts: the server's operator lists it.")
    expect(outcomeText(r({ outcome: 'unreachable' }))).toMatch(/could not be reached.*egress\.allow/)
    expect(outcomeText(r({ outcome: 'no-token', status: 500 }))).toBe('The token endpoint gave no token (it answered 500).')
    expect(outcomeText(r({ outcome: 'no-token', checked_at: undefined, retry_after_seconds: 12 }))).toMatch(/^Nothing was asked: .* over their budget/)
    expect(outcomeText(r({ outcome: 'key', key_state: 'missing' }))).toMatch(/client key is missing.*the server’s operator sets or restores the key, and restarts\.$/)
    expect(outcomeText(r({ outcome: 'key', key_state: 'changed' }))).toMatch(/client key changed at its key source/)
    expect(outcomeText(r({ outcome: 'later', status: 418 }))).toBe('Outcome later (it answered 418).')
  })

  it('say whether the endpoint was asked now', () => {
    expect(checkedText(r({}))).toMatch(/^Checked /)
    expect(checkedText(r({ retry_after_seconds: 17 }))).toMatch(/^Not asked now: the answer of the request of .*; a check asks the endpoint again after 17 seconds\.$/)
    expect(checkedText(r({ checked_at: undefined, retry_after_seconds: 3 }))).toBe('Not asked: a check asks the endpoint again after 3 seconds.')
    expect(checkedText(r({ checked_at: undefined }))).toBe('')
  })
})
