import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { Client } from './http'

export interface Grant {
  principal: string
  verbs: string[]
  channel?: string
  extension?: string
  /** spec 0017: a grant on an extension group */
  extension_group?: string
  /** spec 0034: a grant's package type, answered only when it is not its shape's default (a
   * tenant-wide grant of one type: no tenant administrator's) */
  package_type?: string
}

/** What a caller may administer in a tenant (from whoami's grants; a server administrator: all).
 * It only hides things: the API decides. */
export class Perms {
  constructor(
    readonly server: boolean,
    readonly grants: Grant[] = [],
    readonly audit = false,
  ) {}

  private admin(g: Grant) {
    return g.verbs.includes('admin')
  }
  /** A tenant-wide admin grant of every type: a tenant-wide grant of one type covers that type's
   * channels and packages, nothing tenant-level (spec 0034; the API answers its tenant reads 404). */
  get tenantAdmin() {
    return this.server || this.grants.some((g) => this.admin(g) && !g.channel && !g.extension && !g.extension_group && !g.package_type)
  }
  channelAdmin(c: string) {
    return this.tenantAdmin || this.grants.some((g) => this.admin(g) && g.channel === c && !g.extension && !g.extension_group)
  }
  /** The extension groups the caller administers by a grant on them (spec 0017: it reads them). */
  get groups(): string[] {
    return [...new Set(this.grants.filter((g) => this.admin(g) && g.extension_group).map((g) => g.extension_group!))].sort()
  }
  /** The extensions of a channel the caller administers by an extension grant. */
  extensionsIn(c: string): string[] {
    const out = new Set<string>()
    for (const g of this.grants) {
      if (this.admin(g) && g.extension && (!g.channel || g.channel === c)) out.add(g.extension)
    }
    return [...out].sort()
  }
  /** Whether the caller administers an extension in every channel (a tenant administrator, or a
   * grant on the extension without a channel): it manages the extension's documents (spec 0011). */
  extensionAdmin(ext: string) {
    return this.tenantAdmin || this.grants.some((g) => this.admin(g) && g.extension === ext && !g.channel)
  }
  /** Whether the caller may place a version of an extension in a channel (spec 0033): promote on it,
   * which admin does not imply (spec 0008). A grant on a group may cover it (its members are not
   * known here): the API decides. */
  mayPromote(c: string, ext: string) {
    return this.server || this.grants.some((g) => g.verbs.includes('promote') && (!g.channel || g.channel === c) && (!g.extension || g.extension === ext))
  }
  /** Whether the caller may promote anything anywhere: a server administrator, or a grant with promote. */
  get mayPromoteAny() {
    return this.server || this.grants.some((g) => g.verbs.includes('promote'))
  }
  /** Whether the caller may upload a build by hand into the catalogue (spec 0053 phase 5b-1): a tenant
   * administrator (CI publishes with the tenant's publisher keys; the publish verb is a key's alone).
   * With publishers.tenant_keys off only a server administrator does (useTenantKeys). */
  get mayPublishCatalogue() {
    return this.tenantAdmin
  }
  /** Whether the caller administers anything in a channel. */
  anyIn(c: string) {
    return this.channelAdmin(c) || this.extensionsIn(c).length > 0
  }
  get canAudit() {
    return this.server || this.audit || this.tenantAdmin
  }
  get anything() {
    return this.server || this.audit || this.grants.some((g) => this.admin(g))
  }
}

export interface TenantCtx {
  client: Client
  tenant: string
  perms: Perms
  /** The API path of the tenant, "/tenants/acme". */
  api: string
  /** The console's path of the tenant under /ui, "/t/acme" or "/server/tenants/acme". */
  base: string
}

export const TenantContext = createContext<TenantCtx | null>(null)

/** The session's sign-in count: a load that failed loads again after a new sign-in. */
export const EpochContext = createContext(0)

export function useTenant(): TenantCtx {
  const c = useContext(TenantContext)
  if (!c) throw new Error('no tenant context')
  return c
}

/** Whether the caller may add and remove the tenant's publisher keys and upload builds by hand (spec
 * 0053 phase 5b-1): the server's publishers.tenant_keys, which the tenant's answer (GET
 * /api/v1/tenants/{t}) carries as tenant_keys. A server administrator always may; a tenant principal
 * unless the answer says false (a failed read hides nothing: the API decides). undefined while it is
 * read. */
export function useTenantKeys(): boolean | undefined {
  const { client, api, perms } = useTenant()
  const info = useLoad(() => (perms.server ? Promise.resolve(null) : client.get<{ tenant_keys?: boolean }>(api)), [api, perms.server])
  if (perms.server) return true
  if (info.data === undefined && info.error === undefined) return undefined
  return info.data?.data.tenant_keys !== false
}

/** Loads with f when deps change; reload() loads again. */
export function useLoad<T>(f: () => Promise<T>, deps: unknown[]) {
  const [state, setState] = useState<{ data?: T; error?: unknown; loading: boolean }>({ loading: true })
  const [n, setN] = useState(0)
  const epoch = useContext(EpochContext)
  const failed = useRef(false)
  failed.current = state.error !== undefined
  useEffect(() => {
    if (failed.current) setN((x) => x + 1)
  }, [epoch])
  useEffect(() => {
    let alive = true
    setState((s) => ({ ...s, loading: true }))
    f().then(
      (data) => alive && setState({ data, loading: false }),
      (error) => alive && setState({ error, loading: false }),
    )
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, n])
  const reload = useCallback(() => setN((x) => x + 1), [])
  return { ...state, reload }
}

/** A failure kept with the key it was read for (useKeyedLoad). */
class KeyedFailure {
  constructor(
    readonly key: string,
    readonly cause: unknown,
  ) {}
}

/** useLoad of a read for a key (the source chosen, a path, a package type): its data and its error
 * only while the key is the one they were read for, both undefined while the key's read is on its way
 * (another key's, still held, is none). A failure stays a rejection, so a new sign-in loads it again as
 * any useLoad's; reload() reads the key again, its data kept meanwhile. */
export function useKeyedLoad<T>(key: string, f: () => Promise<T>, deps: unknown[] = []) {
  const load = useLoad(() => f().then((data) => ({ key, data }), (cause: unknown) => Promise.reject(new KeyedFailure(key, cause))), [key, ...deps])
  const data = load.data?.key === key ? load.data.data : undefined
  const error = load.error instanceof KeyedFailure && load.error.key === key ? load.error.cause : undefined
  return { data, error, loading: load.loading, reload: load.reload }
}

export interface Page<T> {
  items: T[]
  next?: string
}

/** A list read page by page from the API's cursors (spec 0015 phase 1b): nothing is loaded ahead,
 * and "previous" replays the cursors seen. A change of deps starts again from the first page. */
export function usePaged<T>(fetchPage: (cursor: string, limit: number) => Promise<Page<T>>, deps: unknown[]) {
  const key = JSON.stringify(deps)
  const [size, setSizeState] = useState(50)
  const [at, setAt] = useState<{ key: string; cursors: string[] }>({ key, cursors: [''] })
  if (at.key !== key) setAt({ key, cursors: [''] }) // other filters: the first page, never cursors kept from before
  const cursors = at.key === key ? at.cursors : ['']
  const page = cursors.length - 1
  const load = useLoad(() => fetchPage(cursors[page], size), [key, size, cursors.join('\n')])
  const next = load.data?.next
  return {
    ...load,
    items: load.data?.items ?? [],
    page,
    size,
    hasNext: !!next && !load.loading,
    next: () => next && setAt({ key, cursors: [...cursors, next] }),
    prev: () => page > 0 && setAt({ key, cursors: cursors.slice(0, -1) }),
    setSize: (n: number) => {
      setSizeState(n)
      setAt({ key, cursors: [''] })
    },
  }
}
