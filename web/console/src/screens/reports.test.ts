import { describe, expect, it } from 'vitest'
import { attachRoute, attachableKinds, kindsFor, mediaTypes, ownDocument, stale, summaryText, writtenText } from './Reports'
import type { Attachment } from './types'

// Spec 0011's summaries in the console: text, by kind.

describe('reports', () => {
  it('reads each kind of summary as a line of text', () => {
    expect(summaryText('sbom', { format: 'cyclonedx 1.6', components: 3, licences: 2, crypto_assets: 1 })).toBe(
      'cyclonedx 1.6, 3 components, 2 licences, 1 crypto assets')
    expect(summaryText('vulnerabilities', { findings: 3, critical: 1, low: 2, not_affected: 1 })).toBe(
      '3 findings: 1 critical, 2 low; 1 not affected')
    expect(summaryText('vulnerabilities', { findings: 0 })).toBe('no findings')
    expect(summaryText('review', { verdict: 'conditional', analyser: 'Enterest', findings: 1, high: 1 })).toBe(
      'conditional by Enterest; 1 findings: 1 high')
    expect(summaryText('provenance', { builder: 'gh', repository: 'https://github.com/x/y', ref: 'v1', verified: false })).toBe(
      'built by gh, from https://github.com/x/y@v1, not verified')
    expect(summaryText('notes', { first_line: '<b>hi</b>' })).toBe('<b>hi</b>') // text: React escapes it
  })
  it('flags a scan older than 30 days', () => {
    const a = { kind: 'vulnerabilities', summary: { scanned_at: '2026-01-01T00:00:00Z' }, issued_at: '2026-10-01T00:00:00Z' } as unknown as Attachment
    expect(stale(a, Date.parse('2026-01-20T00:00:00Z'))).toBe(false)
    expect(stale(a, Date.parse('2026-02-20T00:00:00Z'))).toBe(true)
    expect(stale({ ...a, kind: 'sbom' }, Date.parse('2027-01-01T00:00:00Z'))).toBe(false)
  })
  it('offers the media types the API takes, a report to read only (the server writes it)', () => {
    expect(Object.keys(mediaTypes)).toEqual(['sbom', 'vulnerabilities', 'review', 'provenance', 'notes', 'report'])
    expect(attachableKinds).toEqual(['sbom', 'vulnerabilities', 'review', 'provenance', 'notes'])
    expect(kindsFor(false)).toEqual(attachableKinds)
    expect(kindsFor(true)).toContain('report') // a server administrator attaches as the server
  })
  it('names the writer, and changes only what the tenant wrote (spec 0053 phase 5b-2)', () => {
    expect(writtenText({ written_by: 'server', source: 'tenant:acme' })).toBe('the server')
    expect(writtenText({ written_by: 'server', source: 'tenant:acme', attached_by: 'server' })).toBe('the server') // masked
    expect(writtenText({ written_by: 'server', source: 'tenant:acme', attached_by: 'ops|root' })).toBe('the server (ops|root)')
    expect(writtenText({ written_by: 'source', source: 'tenant:acme', attached_by: 'acme/kc|tom' })).toBe('tenant:acme itself (acme/kc|tom)')
    expect(ownDocument({ written_by: 'source', source: 'tenant:acme' }, 'acme')).toBe(true)
    expect(ownDocument({ written_by: 'server', source: 'tenant:acme' }, 'acme')).toBe(false)
    expect(ownDocument({ written_by: 'source', source: 'upstream:core' }, 'acme')).toBe(false)
    expect(ownDocument({ written_by: 'source', source: 'tenant:other' }, 'acme')).toBe(false)
  })
  // spec 0053 phase 5c-8 (P42): a server administrator in the server's view of a tenant attaches on any
  // source's release, on the server's route about another source's build (a tenant's route writes the
  // tenant's own source's documents only)
  it("attaches the tenant's own source's documents on its route, another source's a server administrator's alone, on the server's", () => {
    const at = { api: '/tenants/acme', tenant: 'acme', ext: 'geo' }
    const tenantRoute = '/tenants/acme/extensions/geo/attachments'
    expect(attachRoute({ ...at, server: false, manage: true, source: 'tenant:acme' })).toBe(tenantRoute)
    expect(attachRoute({ ...at, server: false, manage: true })).toBe(tenantRoute)
    expect(attachRoute({ ...at, server: true, manage: true, source: 'tenant:acme' })).toBe(tenantRoute) // as the server, on the tenant's route
    expect(attachRoute({ ...at, server: false, manage: true, source: 'upstream:core' })).toBeNull()
    expect(attachRoute({ ...at, server: false, manage: false, source: 'tenant:acme' })).toBeNull()
    expect(attachRoute({ ...at, server: true, manage: true, source: 'upstream:core' })).toBe('/catalogue/upstream:core/extensions/geo/attachments')
    expect(attachRoute({ ...at, server: true, manage: true, source: 'tenant:beta' })).toBe('/catalogue/tenant:beta/extensions/geo/attachments')
    expect(attachRoute({ ...at, server: true, manage: true, source: 'upstream-id:u9' })).toBe('/catalogue/upstream-id:u9/extensions/geo/attachments')
    expect(attachRoute({ ...at, ext: 'a b', server: true, manage: true, source: 'tenant:acme2' })).toBe('/catalogue/tenant:acme2/extensions/a%20b/attachments')
  })
})
