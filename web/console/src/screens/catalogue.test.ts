import { describe, expect, it } from 'vitest'
import { Perms } from '../lib/context'
import { sourceSeg } from '../lib/http'
import { buildsState, compareVersions, modeWords, placeBody, purgeable, utf8Bytes, versionSeg, versionState } from './Catalogue'
import { changeTo, holdInput, holdWords, keptMode, newer } from './Sources'

// Spec 0033 phase C: the Catalogue screen and the channel's Sources tab.

describe('catalogue', () => {
  it("names a version's state, the one that matters most first", () => {
    const e = { revoked: ['1.0'], withdrawn: ['0.9', '1.0'] }
    expect(versionState(e, '0.9')).toBe('withdrawn')
    expect(versionState(e, '1.0')).toBe('withdrawn')
    expect(versionState({ revoked: ['1.0'] }, '1.0')).toBe('revoked')
    expect(versionState({}, '1.2')).toBe('available')
  })
  it('offers a purge for a build placed nowhere and not withdrawn', () => {
    expect(purgeable({ state: 'available', placed: [] })).toBe(true)
    expect(purgeable({ state: 'available', placed: [{ channel: 'prod', state: 'yanked' }] })).toBe(false)
    expect(purgeable({ state: 'withdrawn', placed: [] })).toBe(false)
  })
  it("words a rule's mode, and sends a placement's choices only when made", () => {
    expect(modeWords('auto')).toBe('auto')
    expect(modeWords('follow', 'manual')).toBe('follow (manual)')
    const p = { channel: 'prod', version: '1.0', narrow: false, notCurrent: false }
    expect(placeBody('upstream:org', p)).toEqual({ source: 'upstream:org', version: '1.0' })
    expect(placeBody('tenant:acme', { ...p, narrow: true, notCurrent: true }))
      .toEqual({ source: 'tenant:acme', version: '1.0', visibility: 'private', current: false })
  })
  it('keeps the colon of a source and the plus of a version in a path: the API refuses escaped paths', () => {
    expect(sourceSeg('tenant:acme')).toBe('tenant:acme')
    expect(versionSeg('1.0.0+build.7')).toBe('1.0.0+build.7')
  })
  it('places only with promote, which admin does not imply', () => {
    expect(new Perms(true).mayPromote('prod', 'x')).toBe(true)
    expect(new Perms(false, [{ principal: 'role:kc|a', verbs: ['admin'] }]).mayPromote('prod', 'x')).toBe(false)
    const p = new Perms(false, [{ principal: 'role:kc|a', verbs: ['promote'], channel: 'prod', extension: 'x' }])
    expect(p.mayPromote('prod', 'x')).toBe(true)
    expect(p.mayPromote('prod', 'y')).toBe(false)
    expect(p.mayPromote('dev', 'x')).toBe(false)
  })
  it('reads and writes a hold', () => {
    expect(holdWords('0s')).toBe('none')
    expect(holdWords(undefined)).toBe('none')
    expect(holdWords('24h0m0s')).toBe('24h')
    expect(holdWords('1h30m0s')).toBe('1h30m')
    expect(holdWords('10m0s')).toBe('10m')
    expect(holdWords('10s')).toBe('10s')
    expect(holdInput(' 2d ')).toBe('48h')
    expect(holdInput('90m')).toBe('90m')
    expect(holdInput('0')).toBe('0')
  })
  it("reads a version's state from its builds", () => {
    expect(buildsState([{ state: 'available' }, { state: 'available', revoked_at: '2026-10-25T00:00:00Z' }])).toBe('revoked')
    expect(buildsState([{ state: 'withdrawn', revoked_at: '2026-10-25T00:00:00Z' }])).toBe('withdrawn')
    expect(buildsState([{ state: 'available' }])).toBe('available')
  })
  it('orders versions as the server does', () => {
    expect(compareVersions('1.9.0', '1.10.0')).toBe(-1)
    expect(compareVersions('v1.010', 'v1.10')).toBe(-1) // equal numbers: bytewise
    expect(compareVersions('1.0', '1.0-rc1')).toBe(-1)
    expect(compareVersions('e2e-dist-2', 'e2e-dist')).toBe(1)
    expect(compareVersions('2.0', '2.0')).toBe(0)
  })
  it('flags a newer version only when the catalogue has one past what the channel holds', () => {
    expect(newer({ current: '1.0', newest: '1.1' })).toBe(true)
    expect(newer({ newest: '1.1' })).toBe(true)
    expect(newer({ current: '1.2', newest: '1.1' })).toBe(false) // a version placed by hand past the newest
    expect(newer({ current: '1.1', newest: '1.1' })).toBe(false)
    expect(newer({ current: '1.1' })).toBe(false)
  })
  it("says what a change without a mode leaves, as the server does, and never starts from a removed source", () => {
    expect(keptMode({ source: '', mode: '' }, 'tenant:acme')).toBe('manual (a new rule)')
    // spec 0053 phase 5a-3: the tenant's own source keeps an automatic rule, as any source does
    expect(keptMode({ source: 'upstream:org', mode: 'auto' }, 'tenant:acme')).toBe('keep it (auto)')
    expect(keptMode({ source: 'tenant:acme', mode: 'follow' }, 'upstream:org')).toMatch(/^manual/)
    expect(keptMode({ source: 'tenant:acme', mode: 'follow' }, 'tenant:acme')).toBe('keep it (follow)')
    expect(keptMode({ source: 'upstream:org', mode: 'manual' }, 'tenant:acme')).toBe('keep it (manual)')
    expect(changeTo({ name: 'x', source: 'upstream:(removed)', available: { 'upstream:org': 1 } }, 'tenant:acme')).toBe('upstream:org')
    expect(changeTo({ name: 'x', source: 'upstream:(removed)', available: {} }, 'tenant:acme')).toBe('tenant:acme')
    expect(changeTo({ name: 'x', source: 'upstream:org', available: {} }, 'tenant:acme')).toBe('upstream:org')
  })
  it('counts a reason in bytes', () => {
    expect(utf8Bytes('CVE')).toBe(3)
    expect(utf8Bytes('Ü')).toBe(2)
  })
})
