// The sources a tenant reads (spec 0053 phase 5b-5, P24: GET …/catalogue/sources): those with a
// build in the catalogue, and the tenant's own (its source and its upstreams, removed ones too),
// marked own (the owner's, 2026-12-10). A source listed nowhere is still followed by typing its name.
import type { Client } from './http'

/** A source as a tenant reads it: how routes name it, its kind and name, whether it is removed and
 * whether it is the tenant's own, and a live upstream's kind, mode, fetch mode and visibility. */
export interface CatalogueSource {
  source: string
  kind: 'tenant' | 'upstream'
  name: string
  removed?: boolean
  own?: boolean
  upstream?: { kind: string; mode: string; fetch?: 'eager' | 'lazy'; visibility: string }
}

/** The sources the tenant reads (the catalogue's readers: its administrators). */
export async function catalogueSources(client: Client, api: string): Promise<CatalogueSource[]> {
  return client.get<{ sources: CatalogueSource[] }>(`${api}/catalogue/sources`).then((r) => r.data.sources)
}

/** The labels of the tenant's own sources: its source and its upstreams (a removed one by its id
 * form), what it writes; until upstreams are the server's (spec 0053 phase 5b-6) the only upstreams
 * its channels take. */
export function ownSources(srcs: CatalogueSource[]): string[] {
  return srcs.filter((s) => s.own).map((s) => s.source)
}

/** The tenant's own sources as the console knows them (the home's reads carry them: lib/home):
 * their labels; undefined while they are read, or when their read failed (the home shows the
 * failure), the actions they gate hidden; null for a caller who reads no list (no tenant
 * administrator: the API decides). */
export type Owns = string[] | null | undefined
