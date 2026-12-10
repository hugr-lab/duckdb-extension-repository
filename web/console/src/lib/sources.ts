// The sources a tenant reads (spec 0053 phase 5b-5, P24: GET …/catalogue/sources): those with a
// build in the catalogue, removed ones too, every live upstream (phase 5b-6: the server's), and the
// tenant's own source, marked own (the owner's, 2026-12-10). A source listed nowhere (another tenant's
// with no build yet) is still followed by typing its name.
import { useLoad, useTenant } from './context'
import { type Client, ownSource } from './http'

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

/** The labels of the tenant's own sources: its source (spec 0053 phase 5b-6: an upstream is the
 * server's, no tenant's own), what it writes: its entries' metadata, its builds' purge. */
export function ownSources(srcs: CatalogueSource[]): string[] {
  return srcs.filter((s) => s.own).map((s) => s.source)
}

/** The tenant's own sources' labels (ownSources), read for its administrators; its own source alone
 * until they are read, and for anyone else (the API lists them to its administrators only). */
export function useOwnSources(): string[] {
  const { client, api, tenant, perms } = useTenant()
  const l = useLoad(() => (perms.tenantAdmin ? catalogueSources(client, api) : Promise.resolve(null)), [api, perms.tenantAdmin])
  return l.data ? ownSources(l.data) : [ownSource(tenant)]
}
