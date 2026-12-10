import { describe, expect, it } from 'vitest'
import { renewAt } from './auth'
import { Perms } from './context'
import { apiPrefix, scopeOf } from './scope'
import { type CatalogueSource, isRemoved, sourceName } from './sources'
import { days } from '../screens/Stats'

describe('renewAt', () => {
  it('renews before the API refuses the token as stale, or before it expires', () => {
    // a token valid 8 hours, the API wanting it issued within an hour: renewed after 55 minutes
    expect(renewAt(1000, 1000 + 8 * 3600, 3600)).toBe((1000 + 3600 - 300) * 1000)
    // a token valid 10 minutes: a minute before it expires
    expect(renewAt(1000, 1600, 3600)).toBe(1540 * 1000)
    expect(renewAt(undefined, undefined, 3600)).toBe(Infinity)
    // a short limit: half of it, never at once
    expect(renewAt(1000, 1000 + 8 * 3600, 120)).toBe((1000 + 60) * 1000)
  })
})

describe('scopes', () => {
  it('come from the path', () => {
    expect(scopeOf('/ui/')).toEqual({ kind: 'landing' })
    expect(scopeOf('/ui/server/tenants/acme')).toEqual({ kind: 'server' })
    expect(scopeOf('/ui/t/acme/channels/prod')).toEqual({ kind: 'tenant', tenant: 'acme' })
    expect(scopeOf('/ui/t/Bad_Name/')).toEqual({ kind: 'landing' })
    expect(apiPrefix({ kind: 'tenant', tenant: 'acme' })).toBe('/tenants/acme/')
  })
})

describe('Perms', () => {
  const g = (verbs: string[], channel?: string, extension?: string) => ({ principal: 'subject:corp|x', verbs, channel, extension })
  it('reads what whoami grants', () => {
    const ext = new Perms(false, [g(['admin'], 'prod', 'tresor'), g(['install'])])
    expect(ext.tenantAdmin).toBe(false)
    expect(ext.channelAdmin('prod')).toBe(false)
    expect(ext.extensionsIn('prod')).toEqual(['tresor'])
    expect(ext.anyIn('staging')).toBe(false)
    const ch = new Perms(false, [g(['admin'], 'prod')])
    expect(ch.channelAdmin('prod') && !ch.channelAdmin('staging')).toBe(true)
    expect(new Perms(false, [g(['admin'])]).tenantAdmin).toBe(true)
    expect(new Perms(false, [], true).canAudit).toBe(true)
    expect(new Perms(false, [g(['install'])]).anything).toBe(false)
    expect(new Perms(true).channelAdmin('any')).toBe(true)
  })

  // spec 0034: a tenant-wide admin grant of one type covers that type's channels and packages, nothing
  // tenant-level (the API answers …/decisions and the other tenant reads 404 to it): no tenant
  // administrator, so the console offers it no home of the catalogue and no decision queue
  it('counts no tenant-wide grant of one type as a tenant administrator', () => {
    const typed = new Perms(false, [{ principal: 'subject:corp|x', verbs: ['admin'], package_type: 'duckdb_extension' }])
    expect(typed.tenantAdmin).toBe(false)
    expect(typed.anything).toBe(true)
    expect(new Perms(false, [{ principal: 'subject:corp|x', verbs: ['admin'] }]).tenantAdmin).toBe(true)
  })
})

describe('days', () => {
  it('lists every day of a range', () => {
    expect(days('2026-02-27', '2026-03-02')).toEqual(['2026-02-27', '2026-02-28', '2026-03-01', '2026-03-02'])
  })
})

// spec 0053 phase 5c-1: one label per source; a removed one told by its form (upstream-id:<id>) or by the
// sources list (a deleted tenant's tenant:<name>), and shown by its name, said removed
describe('a removed source', () => {
  const srcs: CatalogueSource[] = [{ source: 'upstream-id:u1', kind: 'upstream', name: 'core', removed: true },
    { source: 'tenant:gone', kind: 'tenant', name: 'gone', removed: true }, { source: 'tenant:beta', kind: 'tenant', name: 'beta' }]
  it('is told by its form or the sources list', () => {
    expect(isRemoved('upstream-id:u2', undefined)).toBe(true) // its form, listed or not
    // a deleted tenant's label is a live one's form: unknown while the list is (the coordinator's
    // review), live to a caller who reads no list (the API decides)
    expect(isRemoved('tenant:gone', undefined)).toBe(undefined)
    expect(isRemoved('tenant:gone', null)).toBe(false)
    expect(isRemoved('tenant:gone', srcs)).toBe(true)
    expect(isRemoved('tenant:beta', srcs)).toBe(false)
    expect(isRemoved('upstream:core', srcs)).toBe(false)
  })
  it('is shown by its name, said removed; any other by its label', () => {
    expect(sourceName('upstream-id:u1', srcs)).toBe('core (removed)')
    expect(sourceName('tenant:gone', srcs)).toBe('gone (removed)')
    expect(sourceName('tenant:beta', srcs)).toBe('tenant:beta')
    expect(sourceName('upstream-id:u2', srcs)).toBe('upstream-id:u2') // the list names it not: the form itself
    expect(sourceName('tenant:gone')).toBe('tenant:gone')
  })
})
