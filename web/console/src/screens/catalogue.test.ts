import { describe, expect, it } from 'vitest'
import { Perms } from '../lib/context'
import { sourceSeg } from '../lib/http'
import { buildsState, compareVersions, liftPath, modeWords, placeBody, purgeable, takeBackOf, takeBackPath, utf8Bytes, versionSeg, versionState } from './Catalogue'
import { changeTo, holdInput, holdWords, keptMode, newer } from './Sources'

// Spec 0033 phase C: the Catalogue screen and the channel's Sources tab.

describe('catalogue', () => {
  it("names a version's state: taken back (spec 0053 phase 5b-1) or available", () => {
    const e = { withdrawn: ['0.9', '1.0'] }
    expect(versionState(e, '0.9')).toBe('taken back')
    expect(versionState(e, '1.0')).toBe('taken back')
    expect(versionState({}, '1.2')).toBe('available')
  })
  it('offers a purge for a build no release holds, a taken-back one too (spec 0053 phase 5b-1)', () => {
    expect(purgeable({ placed: [] })).toBe(true)
    expect(purgeable({ placed: [{ channel: 'prod', state: 'yanked' }] })).toBe(false)
    expect(purgeable({})).toBe(true)
  })
  it("takes back and lifts on the tenant's routes, and lifts only what every row of the version says is the source's", () => {
    expect(takeBackPath('/tenants/acme', 'geo', '1.0.0+b.7')).toBe('/tenants/acme/catalogue/extensions/geo/versions/1.0.0+b.7/take-back')
    expect(liftPath('/tenants/acme', 'geo', '1.0+b')).toBe('/tenants/acme/catalogue/take-backs?name=geo&version=1.0%2Bb')
    const row = (version: string, platform: string, written_by: 'source' | 'server', reason = 'CVE-1') =>
      ({ id: `${version}${platform}`, source: 'tenant:acme', name: 'geo', version, platform, body_hash: platform ? 'ab' : '', written_by, reason,
        taken_at: '2026-12-09T00:00:00Z' })
    const rows = [row('1.0', 'linux_amd64', 'source', 'build'), row('1.0', '', 'source', 'the version'), row('0.9', '', 'server'), row('0.9', 'osx_arm64', 'server')]
    const one = takeBackOf(rows, '1.0')
    expect(one.rows).toHaveLength(2)
    expect(one.head?.reason).toBe('the version') // the version's row, whatever the order
    expect(one.liftable).toBe(true)
    expect(takeBackOf(rows, '0.9').liftable).toBe(false) // the server's: a server administrator lifts it
    expect(takeBackOf([row('0.8', '', 'source'), row('0.8', 'linux_amd64', 'server')], '0.8').liftable).toBe(false)
    expect(takeBackOf(rows, '2.0')).toMatchObject({ rows: [], head: undefined, liftable: false })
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
    expect(buildsState([{ state: 'available' }, { state: 'withdrawn' }])).toBe('taken back')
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
