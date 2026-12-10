import { describe, expect, it } from 'vitest'
import { sourceChoices } from './Sources'

describe('sourceChoices', () => {
  // spec 0053 phase 5c-1: a removed upstream is named upstream-id:<id>, a deleted tenant tenant:<name>
  // (told removed by the sources list)
  const srcs = [{ source: 'tenant:gone', kind: 'tenant' as const, name: 'gone', removed: true }]
  it("offers the sources with releases, the current one and the tenant's own, never a removed one", () => {
    expect(sourceChoices({ name: 'x', source: 'upstream:core', available: { 'upstream:org': 2, 'upstream-id:u1': 1, 'tenant:gone': 1 } },
      'tenant:acme', srcs)).toEqual(['tenant:acme', 'upstream:core', 'upstream:org'])
    expect(sourceChoices({ name: 'x', source: '', available: {} }, 'tenant:acme', srcs)).toEqual(['tenant:acme'])
    // a removed source cannot be chosen again, even the current one
    expect(sourceChoices({ name: 'x', source: 'upstream-id:u1', available: { 'upstream-id:u1': 3 } }, 'tenant:acme', srcs)).toEqual(['tenant:acme'])
    expect(sourceChoices({ name: 'x', source: 'tenant:gone', available: { 'tenant:gone': 3 } }, 'tenant:acme', srcs)).toEqual(['tenant:acme'])
    // a caller who reads no list (null): a deleted tenant is not told from a live one, the API refuses it
    expect(sourceChoices({ name: 'x', source: 'tenant:gone', available: {} }, 'tenant:acme', null)).toEqual(['tenant:acme', 'tenant:gone'])
  })
  // the coordinator's post-PR review: while the list is unknown (read, or failed), nothing is offered
  it('offers nothing while the sources list is unknown', () => {
    expect(sourceChoices({ name: 'x', source: 'upstream:core', available: { 'upstream:org': 2 } }, 'tenant:acme', undefined)).toEqual([])
  })
})
