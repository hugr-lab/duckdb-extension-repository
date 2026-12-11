import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Client } from '../lib/http'
import type { TakeBackRow } from './Catalogue'
import { type TakeBackAnswer, TakeBacks, liftArrives, liftPath, liftedText, serverTakeBackPath, serverTakeBacksPath, takenText, takenVersions } from './TakeBacks'

// Spec 0053 phase 5c-8: the server's Take-backs page, beside the tenant's (takeback.test.tsx). Every
// source's take-backs page by page, a version's rows as one line, filtered by source and name; Lift…
// (every row of the version, on the server's route) and Take back… (any source's version, a reason).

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

type Call = { method: string; path: string; search: string; body?: unknown; signal?: AbortSignal }

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const problem = (status: number, detail: string) =>
  new Response(JSON.stringify({ title: detail, detail }), { status, headers: { 'Content-Type': 'application/problem+json' } })

const row = (id: string, more: Partial<TakeBackRow>): TakeBackRow => ({ id, source: 'tenant:acme', name: 'maps', version: '1.1', platform: '', body_hash: '',
  by: 'ops|root', reason: 'CVE-2026-0001', taken_at: '2026-12-09T00:00:00Z', ...more })

// tenant:acme's maps 1.1, its version's row and two builds' (the CLI's), on the first page with
// upstream:core's json 1.0, which no build of had arrived; the second page: an ADBC driver's
const first = [
  row('r1', {}),
  row('r2', { platform: 'linux_amd64', body_hash: 'aa' }),
  row('r3', { platform: 'osx_arm64', body_hash: 'bb' }),
  row('r4', { source: 'upstream:core', name: 'json', version: '1.0', reason: 'a court order', by: 'os:kista' }),
]
const second = [row('r5', { source: 'upstream-id:u9', package_type: 'adbc_driver', name: 'pg', version: '2.0', reason: 'its key leaked' })]

function api(answers: { list?: (c: Call) => Response | Promise<Response>; write?: (c: Call) => Response | Promise<Response> } = {}) {
  const calls: Call[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const u = new URL(input)
    const c = { method: init?.method ?? 'GET', path: u.pathname, search: u.search, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
      signal: init?.signal ?? undefined }
    calls.push(c)
    if (c.method !== 'GET') return answers.write?.(c) ?? json({})
    if (c.path === '/api/v1/catalogue/take-backs') {
      if (answers.list) return answers.list(c)
      return new URLSearchParams(c.search).get('cursor') === 'p2' ? json({ take_backs: second }) : json({ take_backs: first, next: 'p2' })
    }
    return json({}, 404)
  }))
  return calls
}

const page = () => render(<TakeBacks client={new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })} />)
const group = (name: string) => screen.findByRole('group', { name })
const reads = (calls: Call[]) => calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/catalogue/take-backs')

describe('the server\'s take-backs', () => {
  it("lists every source's take-backs, a version's rows as one line, page by page", async () => {
    const calls = api()
    page()
    await group('tenant:acme maps 1.1 actions')
    const lines = screen.getAllByRole('row').slice(1)
    expect(lines).toHaveLength(2) // four rows, two versions
    const maps = lines[0]
    expect(within(maps).getByRole('rowheader').textContent).toBe('maps')
    expect(within(maps).getByText('2 builds:')).toBeTruthy()
    expect(within(maps).getByText('linux_amd64 osx_arm64')).toBeTruthy()
    expect(within(maps).getByText('CVE-2026-0001')).toBeTruthy()
    expect(within(maps).getByText('ops|root')).toBeTruthy() // the server reads who took it back as written
    expect(within(lines[1]).getByText(/none: the version.s row keeps them out/)).toBeTruthy()
    expect(within(lines[1]).getByText('os:kista')).toBeTruthy()
    expect(Object.fromEntries(new URLSearchParams(reads(calls)[0].search))).toEqual({ limit: '50' })
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    await group('upstream-id:u9 pg 2.0 adbc_driver actions')
    expect(reads(calls).at(-1)?.search).toBe('?limit=50&cursor=p2')
    expect(screen.getByText('adbc_driver')).toBeTruthy()
    expect(screen.queryByText('maps')).toBeNull()
    expect(calls.some((c) => c.method !== 'GET')).toBe(false)
  })

  it('filters by a source and a name, the API answering', async () => {
    const calls = api({ list: (c) => (new URLSearchParams(c.search).get('source') ? json({ take_backs: [] }) : json({ take_backs: first })) })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.change(screen.getByLabelText('Source'), { target: { value: ' upstream:core ' } })
    fireEvent.change(screen.getByLabelText('Extension'), { target: { value: 'json' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    expect(await screen.findByText('No take-backs of that source and extension.')).toBeTruthy()
    expect(Object.fromEntries(new URLSearchParams(reads(calls).at(-1)!.search))).toEqual({ source: 'upstream:core', name: 'json', limit: '50' })
  })

  it("lifts a version with its source, type, name and version, saying what comes back", async () => {
    const calls = api({ write: () => json({ source: 'upstream-id:u9', package_type: 'adbc_driver', name: 'pg', version: '2.0', lifted: [second[0]], builds: [] }) })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    fireEvent.click(within(await group('upstream-id:u9 pg 2.0 adbc_driver actions')).getByRole('button', { name: 'Lift…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('The upstream is removed: no rule or follow places its builds, and nothing of it arrives again.')).toBeTruthy()
    expect(dialog.getByText(/served again wherever their releases are/)).toBeTruthy()
    const before = reads(calls).length
    fireEvent.click(dialog.getByRole('button', { name: 'Lift' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'DELETE')).toBeTruthy())
    const del = calls.find((c) => c.method === 'DELETE')!
    expect(del.path).toBe('/api/v1/catalogue/take-backs')
    expect(Object.fromEntries(new URLSearchParams(del.search))).toEqual({ source: 'upstream-id:u9', name: 'pg', version: '2.0', type: 'adbc_driver' })
    const status = await screen.findByText('The take-back of pg 2.0 (adbc_driver) of upstream-id:u9 is lifted: 0 builds served again.')
    expect(status.getAttribute('role')).toBe('status')
    expect(document.activeElement).toBe(status) // the line it was on goes: the focus moves to what was done
    await waitFor(() => expect(reads(calls).length).toBeGreaterThan(before))
  })

  it("says what a lift brings back by the source's form", async () => {
    api()
    page()
    fireEvent.click(within(await group('upstream:core json 1.0 actions')).getByRole('button', { name: 'Lift…' }))
    expect(within(screen.getByRole('dialog')).getByText('The rules and follows taking the source place its builds where they never did, and the upstream '
      + 'fetches the version again at its next run (a bundle-mode upstream: from its next bundle; a paused one: once resumed).')).toBeTruthy()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    fireEvent.click(within(await group('tenant:acme maps 1.1 actions')).getByRole('button', { name: 'Lift…' }))
    expect(within(screen.getByRole('dialog')).getByText('The rules and follows taking the source place its builds where they never did, and the tenant '
      + 'may publish the version again (a deleted tenant\'s source places and brings nothing).')).toBeTruthy()
  })

  it("takes back any source's version with a reason, on the server's route", async () => {
    const answer: TakeBackAnswer = { source: 'upstream:core', name: 'json', version: '1.0+b2', reason: 'a court order', rows: [], builds: ['b1', 'b2'], already: false }
    const calls = api({ write: () => json(answer) })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    const confirm = dialog.getByRole('button', { name: 'Take back' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: ' upstream:core ' } })
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'json' } })
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'r' } })
    expect(confirm.disabled).toBe(true) // a version is asked for
    fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0+b2' } })
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: ' ' } })
    expect(confirm.disabled).toBe(true) // a reason is asked for
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'x'.repeat(401) } })
    expect(confirm.disabled).toBe(true)
    expect(dialog.getByText('At most 400 bytes of UTF-8.')).toBeTruthy()
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: ' a court order ' } })
    expect(confirm.disabled).toBe(false)
    for (const field of ['Source', 'Extension']) { // each is asked for
      const was = (dialog.getByLabelText(field) as HTMLInputElement).value
      fireEvent.change(dialog.getByLabelText(field), { target: { value: ' ' } })
      expect(confirm.disabled).toBe(true)
      fireEvent.change(dialog.getByLabelText(field), { target: { value: was } })
    }
    expect(confirm.disabled).toBe(false)
    const before = reads(calls).length
    fireEvent.click(confirm)
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({
      path: '/api/v1/catalogue/upstream:core/extensions/json/versions/1.0+b2/take-back', search: '', body: { reason: 'a court order' } }))
    expect(await screen.findByText('json 1.0+b2 of upstream:core taken back: 2 builds served and placed nowhere.')).toBeTruthy()
    expect(screen.queryByRole('dialog')).toBeNull()
    await waitFor(() => expect(reads(calls).length).toBeGreaterThan(before)) // the list, read again
  })

  it('names the type, and starts from the filter shown', async () => {
    const calls = api({ write: () => json({ source: 'tenant:acme', package_type: 'adbc_driver', name: 'pg', version: '1.0', reason: 'r', rows: [], builds: [], already: false }) })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.change(screen.getByLabelText('Source'), { target: { value: 'tenant:acme' } })
    fireEvent.change(screen.getByLabelText('Extension'), { target: { value: 'pg' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    await waitFor(() => expect(reads(calls).at(-1)?.search).toContain('source=tenant%3Aacme'))
    fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    expect((dialog.getByLabelText('Source') as HTMLInputElement).value).toBe('tenant:acme')
    expect((dialog.getByLabelText('Extension') as HTMLInputElement).value).toBe('pg')
    fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0' } })
    fireEvent.change(dialog.getByLabelText('Package type'), { target: { value: 'adbc_driver' } })
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'r' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Take back' }))
    await waitFor(() => expect(calls.find((c) => c.method === 'POST')).toMatchObject({
      path: '/api/v1/catalogue/tenant:acme/extensions/pg/versions/1.0/take-back', search: '?type=adbc_driver' }))
    expect(await screen.findByText('pg 1.0 (adbc_driver) of tenant:acme taken back: no build of it is in the catalogue, and none arrives.')).toBeTruthy()
  })

  it('keeps the dialog and what was typed when the server refuses', async () => {
    let posts = 0
    api({ write: () => (posts++ === 0 ? json({ source: 'tenant:acme', name: 'maps', version: '1.2', reason: 'r', rows: [], builds: [], already: false })
      : problem(404, '"upstream:nope" is no source')) })
    page()
    await group('tenant:acme maps 1.1 actions')
    const takeBack = (source: string) => {
      fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
      const dialog = within(screen.getByRole('dialog'))
      fireEvent.change(dialog.getByLabelText('Source'), { target: { value: source } })
      fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'json' } })
      fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0' } })
      fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'r' } })
      fireEvent.click(dialog.getByRole('button', { name: 'Take back' }))
      return dialog
    }
    takeBack('tenant:acme')
    expect(await screen.findByText(/taken back: no build of it/)).toBeTruthy() // a first one, said
    const dialog = takeBack('upstream:nope')
    expect((await dialog.findByRole('alert')).textContent).toContain('"upstream:nope" is no source')
    expect(screen.getByRole('dialog')).toBeTruthy()
    expect((dialog.getByLabelText('Source') as HTMLInputElement).value).toBe('upstream:nope')
    expect(screen.getByRole('status').textContent).toBe('')
    // opened again, it starts without the refusal
    fireEvent.click(dialog.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
    expect(within(screen.getByRole('dialog')).queryByRole('alert')).toBeNull()
  })

  /** A take-back of upstream:nope's json 1.0 sent from the dialog, its answer held. */
  const sent = async () => {
    await group('tenant:acme maps 1.1 actions')
    fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: 'upstream:nope' } })
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'json' } })
    fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0' } })
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'r' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Take back' }))
    await waitFor(() => expect((dialog.getByRole('button', { name: 'Take back' }) as HTMLButtonElement).disabled).toBe(true)) // busy
    return dialog
  }

  // a held request ending only when its signal aborts it, as fetch does
  const held = (c: Call) => new Promise<Response>((_, fail) => c.signal?.addEventListener('abort', () => fail(new DOMException('aborted', 'AbortError'))))

  it('stays open while its call runs, so a refusal is shown in it', async () => {
    let answer: (r: Response) => void = () => {}
    api({ write: () => new Promise<Response>((r) => { answer = r }) })
    page()
    const dialog = await sent()
    const native = screen.getByRole('dialog') as HTMLDialogElement
    native.close() // a close the browser forces: shown again
    native.dispatchEvent(new Event('close'))
    expect(native.hasAttribute('open')).toBe(true)
    answer(problem(404, '"upstream:nope" is no source'))
    expect((await dialog.findByRole('alert')).textContent).toContain('"upstream:nope" is no source')
  })

  it('aborts the take-back in flight on Cancel, keeping what was typed, and reads the list again', async () => {
    const calls = api({ write: held })
    page()
    const dialog = await sent()
    const before = reads(calls).length
    const cancel = dialog.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement
    expect(cancel.disabled).toBe(false) // never a trap
    fireEvent.click(cancel)
    expect(calls.find((c) => c.method === 'POST')?.signal?.aborted).toBe(true)
    expect((await dialog.findByRole('alert')).textContent?.trim()).toBe('The request was cancelled. If the server received it already, the version is taken back: '
      + 'the list shows it.')
    expect(screen.getByRole('dialog')).toBeTruthy()
    expect((dialog.getByLabelText('Source') as HTMLInputElement).value).toBe('upstream:nope')
    await waitFor(() => expect(reads(calls).length).toBeGreaterThan(before))
    fireEvent.click(dialog.getByRole('button', { name: 'Cancel' })) // no longer busy: it closes
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('aborts it on Escape too', async () => {
    const calls = api({ write: held })
    page()
    const dialog = await sent()
    const escape = new Event('cancel', { cancelable: true })
    screen.getByRole('dialog').dispatchEvent(escape)
    expect(escape.defaultPrevented).toBe(true)
    expect(calls.find((c) => c.method === 'POST')?.signal?.aborted).toBe(true)
    expect((await dialog.findByRole('alert')).textContent?.trim()).toMatch(/^The request was cancelled/)
  })

  it("clears the last line when a lift is refused", async () => {
    let posts = 0
    api({ write: (c) => (c.method === 'POST' && posts++ === 0 ? json({ source: 'tenant:acme', name: 'pg', version: '1.0', reason: 'r', rows: [], builds: [], already: false })
      : problem(404, 'the version has no take-back')) })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.click(screen.getByRole('button', { name: 'Take back…' }))
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByLabelText('Source'), { target: { value: 'tenant:acme' } })
    fireEvent.change(dialog.getByLabelText('Extension'), { target: { value: 'pg' } })
    fireEvent.change(dialog.getByLabelText('Version'), { target: { value: '1.0' } })
    fireEvent.change(dialog.getByLabelText('Reason'), { target: { value: 'r' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Take back' }))
    await waitFor(() => expect(screen.getByRole('status').textContent).toMatch(/taken back/))
    fireEvent.click(within(await group('tenant:acme maps 1.1 actions')).getByRole('button', { name: 'Lift…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Lift' }))
    expect((await screen.findByRole('alert')).textContent).toContain('the version has no take-back')
    expect(screen.getByRole('status').textContent).toBe('')
  })

  it('goes back a page when a lift empties the page it is on, loading meanwhile, never saying nothing is taken back', async () => {
    let lifted = false
    let firstAgain: (r: Response) => void = () => {}
    api({
      list: (c) => {
        if (new URLSearchParams(c.search).get('cursor') === 'p2') return json({ take_backs: lifted ? [] : second })
        if (lifted) return new Promise<Response>((r) => { firstAgain = r }) // the page before, held
        return json({ take_backs: first, next: 'p2' })
      },
      write: () => {
        lifted = true
        return json({ source: 'upstream-id:u9', name: 'pg', version: '2.0', lifted: [], builds: [] })
      },
    })
    page()
    await group('tenant:acme maps 1.1 actions')
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    fireEvent.click(within(await group('upstream-id:u9 pg 2.0 adbc_driver actions')).getByRole('button', { name: 'Lift…' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Lift' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Previous page' }) as HTMLButtonElement).disabled).toBe(true)) // the page before, asked for
    expect(screen.getByText('Loading…')).toBeTruthy()
    expect(screen.queryByText('Nothing is taken back.')).toBeNull()
    firstAgain(json({ take_backs: first, next: 'p2' }))
    expect(await group('tenant:acme maps 1.1 actions')).toBeTruthy()
    expect(screen.queryByText('Nothing is taken back.')).toBeNull()
    expect((screen.getByRole('button', { name: 'Previous page' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('says which filter found nothing', async () => {
    api({ list: () => json({ take_backs: [] }) })
    page()
    expect(await screen.findByText('Nothing is taken back.')).toBeTruthy()
    const show = (source: string, name: string) => {
      fireEvent.change(screen.getByLabelText('Source'), { target: { value: source } })
      fireEvent.change(screen.getByLabelText('Extension'), { target: { value: name } })
      fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    }
    show('tenant:acme', '')
    expect(await screen.findByText('No take-backs of that source.')).toBeTruthy()
    show('', 'maps')
    expect(await screen.findByText('No take-backs of that extension.')).toBeTruthy()
    show('tenant:acme', 'maps')
    expect(await screen.findByText('No take-backs of that source and extension.')).toBeTruthy()
  })
})

describe('take-backs, read', () => {
  it("makes a version's rows one, the latest take-back's who, why and when, keyed by no object's member", () => {
    const vs = takenVersions([
      row('a', { name: 'constructor', platform: 'linux_amd64', body_hash: 'aa' }),
      row('b', { name: 'constructor', reason: 'later', by: 'ops|eve', taken_at: '2026-12-10T00:00:00.5Z' }),
      row('c', { name: 'constructor', version: '1.2' }),
      row('d', { name: 'constructor', package_type: 'adbc_driver' }),
      row('e', { name: 'constructor', source: 'tenant:beta' }),
      row('f', { name: 'toString' }),
    ])
    expect(vs.map((v) => [v.source, v.package_type, v.name, v.version, v.builds.length])).toEqual([
      ['tenant:acme', undefined, 'constructor', '1.1', 1], ['tenant:acme', undefined, 'constructor', '1.2', 0],
      ['tenant:acme', 'adbc_driver', 'constructor', '1.1', 0], ['tenant:beta', undefined, 'constructor', '1.1', 0], ['tenant:acme', undefined, 'toString', '1.1', 0]])
    expect([vs[0].reason, vs[0].by, vs[0].taken_at]).toEqual(['later', 'ops|eve', '2026-12-10T00:00:00.5Z'])
    expect(takenVersions([row('x', { taken_at: '2026-12-10T00:00:00.5Z' }), row('y', { taken_at: '2026-12-10T00:00:00Z', reason: 'older' })])[0].reason)
      .toBe('CVE-2026-0001') // time, not text: an earlier time written without a fraction is not later
  })

  it('names the routes, a source with its colon and a version with its plus as is', () => {
    expect(serverTakeBacksPath({ source: '', name: '' }, '', 50)).toBe('/catalogue/take-backs?limit=50')
    expect(serverTakeBacksPath({ source: 'tenant:acme', name: 'maps' }, 'c1', 100)).toBe('/catalogue/take-backs?source=tenant%3Aacme&name=maps&limit=100&cursor=c1')
    expect(serverTakeBackPath({ source: 'upstream-id:u9', name: 'pg', version: '1.0+b2', type: '' }))
      .toBe('/catalogue/upstream-id:u9/extensions/pg/versions/1.0+b2/take-back')
    expect(serverTakeBackPath({ source: 'tenant:acme', name: 'pg', version: '1.0', type: 'adbc_driver' }))
      .toBe('/catalogue/tenant:acme/extensions/pg/versions/1.0/take-back?type=adbc_driver')
    expect(liftPath({ source: 'tenant:acme', name: 'maps', version: '1.1' })).toBe('/catalogue/take-backs?source=tenant%3Aacme&name=maps&version=1.1')
  })

  it('says what a take-back and a lift did', () => {
    const a: TakeBackAnswer = { source: 'tenant:acme', name: 'maps', version: '1.1', reason: 'r', rows: [], builds: ['b'], already: false }
    expect(takenText(a)).toBe('maps 1.1 of tenant:acme taken back: 1 build served and placed nowhere.')
    expect(takenText({ ...a, already: true, rows: [row('r1', {})], builds: [] })).toBe('maps 1.1 of tenant:acme was taken back already: taken back again, with this reason.')
    expect(takenText({ ...a, already: true, builds: [] })).toBe('maps 1.1 of tenant:acme was taken back already, with this reason: nothing changed.')
    expect(takenText({ ...a, package_type: 'adbc_driver' })).toBe('maps 1.1 (adbc_driver) of tenant:acme taken back: 1 build served and placed nowhere.')
    expect(liftedText({ source: 'tenant:acme', name: 'maps', version: '1.1', lifted: [], builds: ['b1', 'b2'] }))
      .toBe('The take-back of maps 1.1 of tenant:acme is lifted: 2 builds served again.')
    expect(liftedText({ source: 'tenant:acme', package_type: 'adbc_driver', name: 'pg', version: '1', lifted: [], builds: ['b1'] }))
      .toBe('The take-back of pg 1 (adbc_driver) of tenant:acme is lifted: 1 build served again.')
    expect(liftArrives('upstream:core')).toMatch(/^The rules and follows .* fetches the version again at its next run \(a bundle-mode upstream: from its next bundle; a paused one: once resumed\)\.$/)
    expect(liftArrives('upstream-id:u9')).toMatch(/^The upstream is removed: no rule or follow places its builds/)
    expect(liftArrives('tenant:gone')).toMatch(/^The rules and follows .* may publish the version again \(a deleted tenant's source places and brings nothing\)\.$/)
  })
})
