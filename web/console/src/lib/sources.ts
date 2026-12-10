// The sources a tenant reads (spec 0053 phase 5b-5, P24: GET …/catalogue/sources): those with a
// build in the catalogue, removed ones too, every live upstream (phase 5b-6: the server's), and the
// tenant's own source, marked own (the owner's, 2026-12-10). A source listed nowhere (another tenant's
// with no build yet) is still followed by typing its name.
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

/** The sources the tenant reads (the catalogue's readers: its administrators, and its channels'
 * administrators, spec 0053 phase 5c-3). */
export async function catalogueSources(client: Client, api: string): Promise<CatalogueSource[]> {
  return client.get<{ sources: CatalogueSource[] }>(`${api}/catalogue/sources`).then((r) => r.data.sources)
}

/** The labels of the tenant's own sources: its source (spec 0053 phase 5b-6: an upstream is the
 * server's, no tenant's own), what it writes: its entries' metadata, its builds' purge. */
export function ownSources(srcs: CatalogueSource[]): string[] {
  return srcs.filter((s) => s.own).map((s) => s.source)
}

/** The tenant's own sources as the console knows them (the home's reads carry them: lib/home):
 * their labels; undefined while they are read, or when their read failed (the home shows the
 * failure), the actions they gate (edit, purge) hidden; null for a caller without the home's reads (no
 * tenant administrator: those actions are the tenant administrators'; the API decides). */
export type Owns = string[] | null | undefined

/** Whether a source, as answers name it, is a removed one (spec 0053 phase 5c-1: every answer names a
 * source by the form that reaches it): true for a removed upstream, by its form (upstream-id:<id>),
 * and for a source the sources list (srcs: the home's reads.sources, or an entry page's own read for a
 * caller without the home: spec 0053 phase 5c-3) says removed, a deleted tenant's
 * tenant:<name> among them; false for any other the list tells; undefined while the list is unknown
 * (being read, or its read failed: the coordinator's review, as Owns: what a removed source does not
 * take is hidden then); false for a caller who reads no list (null: the API decides). */
export function isRemoved(source: string, srcs: CatalogueSource[] | null | undefined): boolean | undefined {
  if (source.startsWith('upstream-id:')) return true
  if (srcs === undefined) return undefined
  return !!srcs?.some((s) => s.removed && s.source === source)
}

/** A source as the console shows it: a removed one as "<name> (removed)", its name from the sources
 * list (srcs); a live one, and one the list does not name, as its label (the form itself). */
export function sourceName(source: string, srcs?: CatalogueSource[] | null): string {
  const s = srcs?.find((x) => x.source === source)
  return s?.removed ? `${s.name} (removed)` : source
}
