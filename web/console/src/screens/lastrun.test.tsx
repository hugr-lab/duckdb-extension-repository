import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { Client } from '../lib/http'
import { LastRun, type Upstream, UpstreamPage, Why, authWords } from './Upstreams'

// Spec 0053 phase 5c-7 (spec 0049's PR 3): a credential row's outcome, which a run's reason and a
// cell's detail carry in brackets, said in words on an upstream's last run and its cells.

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })

const upstream = (more: Partial<Upstream> = {}): Upstream => ({ name: 'vendor', kind: 'repository', prefix: 'https://src.example/acme/prod', mode: 'mirror',
  visibility: 'private', state: 'active', run: 'idle', keys: ['sha256:b'], platforms: ['linux_amd64'], extensions: [], created_at: '', created_by: 'root',
  credential: 'vendor', etag: '"1"', ...more })

describe("a credential's outcome in a run", () => {
  it('is said for each outcome the brackets carry', () => {
    expect(authWords('the run failed: upstream.auth: the client is refused (client)')).toMatch(/^The token endpoint refuses kista’s client: register/)
    expect(authWords('upstream.auth: the client is refused (clock)')).toMatch(/this server’s clock is off/)
    expect(authWords('upstream.auth: the client is refused (denied)')).toMatch(/gives it no token: at the source, give the client the channels/)
    expect(authWords('upstream.auth: no token (key)')).toMatch(/client key is missing or changed/)
    expect(authWords('upstream.auth: no token (no-token)')).toMatch(/gave none, or the credentials’ token requests were over their budget/)
    expect(authWords('upstream.auth: no token (unreachable)')).toMatch(/could not be reached: check its address, or egress\.allow/)
    expect(authWords('egress-host: idp.example')).toBe('No token: the token endpoint’s host idp.example is not on egress.hosts: the server’s operator lists it.')
  })

  it('is nothing for a text without one', () => {
    expect(authWords(undefined)).toBe('')
    expect(authWords('upstream.auth: no token')).toBe('') // a file entry's
    expect(authWords('upstream.auth: the upstream answered 401')).toBe('')
    expect(authWords('upstream.auth: the credential is not configured for this upstream')).toBe('')
    expect(authWords('credential: the identity provider refuses kista\'s own client (its configuration)')).toBe('')
    expect(authWords('upstream.auth: no token (later)')).toBe('')
    expect(authWords('upstream.auth: no token (constructor)')).toBe('') // no object's own member read
    expect(authWords('the run failed: not.egress-host: idp.example')).toBe('') // the failure's text, not a word ending so
    expect(authWords('upstream.auth: the client is refused (tostring)')).toBe('')
    expect(authWords('egress: refused: the host is not on this server\'s egress host list')).toBe('')
  })

  it("is shown under the run's reason and beside a problem's detail", () => {
    render(<LastRun onRefresh={() => {}} u={upstream({ last_run_at: '2026-12-11T10:00:00Z', last_run: { started: '2026-12-11T10:00:00Z', ended: '2026-12-11T10:00:01Z',
      error: 'the run failed: upstream.auth: the client is refused (denied)', counts: { failed: 1 },
      problems: [{ duckdb_version: 'v2.0.0', platform: 'linux_amd64', name: 'tresor', outcome: 'failed', detail: 'upstream.auth: no token (unreachable)' }] } })} />)
    expect(screen.getByRole('alert').textContent).toContain('upstream.auth: the client is refused (denied)')
    expect(screen.getByText(/gives it no token: at the source/)).toBeTruthy()
    const row = screen.getByText('tresor').closest('tr')!
    expect(within(row).getByText('upstream.auth: no token (unreachable)')).toBeTruthy()
    expect(within(row).getByText(/could not be reached/)).toBeTruthy()
  })

  it("is shown beside a cell's detail", async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const path = new URL(input).pathname
      return path === '/api/v1/upstreams/vendor' ? json(upstream())
        : path.endsWith('/cells') ? json({ cells: [{ duckdb_version: 'v2.0.0', platform: 'linux_amd64', name: 'tresor', outcome: 'failed', detail: 'egress-host: idp.example' }] })
          : path.endsWith('/licenses') ? json({ result: null }) : path.endsWith('/duckdb-versions') ? json({ duckdb_versions: [] }) : json({ extensions: [] })
    }))
    render(
      <MemoryRouter initialEntries={['/server/upstreams/vendor']}>
        <Routes><Route path="/server/upstreams/:name" element={<UpstreamPage client={new Client({ base: 'https://k.example/api/v1', prefix: '/', getToken: async () => 'tok' })} root="/server" />} /></Routes>
      </MemoryRouter>)
    const detail = await screen.findByText('egress-host: idp.example')
    expect(within(detail.closest('tr')!).getByText(/idp\.example is not on egress\.hosts/)).toBeTruthy()
  })

  it('leaves a detail without an outcome as it is', () => {
    render(<Why detail="a 304 to a request that was not conditional" />)
    expect(screen.getByText('a 304 to a request that was not conditional').children).toHaveLength(0)
  })
})
