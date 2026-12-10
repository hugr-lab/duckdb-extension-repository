// The reads behind a tenant administrator's home (spec 0041): the catalogue, each signed channel's
// rules, follows and hold, and the decisions, read once for the matrix, the queue and the
// navigation's count, and read again after a change.
import { createContext, useContext, useMemo, type ReactNode } from 'react'
import type { CatalogueEntry } from '../screens/Catalogue'
import type { FollowRow, SourceRow } from '../screens/Sources'
import { useLoad, useTenant } from './context'
import { type Client, seg } from './http'
import { type OrderEdge, inOrder } from './order'
import { type ChannelReads, type Decision, type HomeReads, type Item, queue } from './queue'
import { type CatalogueSource, catalogueSources, isRemoved, ownSources } from './sources'

interface ChannelRow {
  name: string
  kind: string
  package_type?: string
}

/** Every decision of the tenant: the API's pages followed to the end. */
export async function allDecisions(client: Client, api: string): Promise<Decision[]> {
  const out: Decision[] = []
  let cursor = ''
  for (;;) {
    const q = new URLSearchParams({ limit: '500' })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ decisions: Decision[]; next?: string }>(`${api}/decisions?${q}`)
    out.push(...r.data.decisions)
    if (!r.data.next || r.data.next === cursor) return out
    cursor = r.data.next
  }
}

/** The sources the home reads the catalogue of (spec 0053 phase 5b-5, the coordinator's review): the
 * tenant's own source, and those its signed channels rule or follow, not every source the server has.
 * A removed source a rule still names is not read (spec 0053 phase 5c-1: isRemoved, by its form or the
 * sources list srcs): its entries are no choice of the home. */
export function homeSources(own: string[], channels: Pick<ChannelReads, 'sources' | 'follows'>[], srcs?: CatalogueSource[]): string[] {
  const out = new Set(own)
  for (const c of channels) {
    for (const r of c.sources) if (r.source && !isRemoved(r.source, srcs)) out.add(r.source)
    for (const f of c.follows) out.add(f.source)
  }
  return [...out].sort()
}

/** The home's reads: the signed channels of the default package type (other types through the API,
 * as the Catalogue section does), one read of each's rules, follows and hold, the channels' order
 * (spec 0043), whose sequence the channels are listed in, and the catalogue of the sources the
 * tenant has to do with (homeSources). */
export async function readHome(client: Client, api: string): Promise<HomeReads> {
  const [chs, decisions, order, srcs] = await Promise.all([
    client.get<{ channels: ChannelRow[] }>(`${api}/channels`),
    allDecisions(client, api),
    client.get<{ order: OrderEdge[] }>(`${api}/channel-order`),
    catalogueSources(client, api),
  ])
  // spec 0043: the columns in the order's sequence, then the others by name
  const signed = inOrder(chs.data.channels.filter((c) => c.kind === 'signed' && !c.package_type).map((c) => c.name), order.data.order)
  const channels = await Promise.all(signed.map(async (name): Promise<ChannelReads> => {
    const path = `${api}/channels/${seg(name)}`
    const [sources, fs, hold] = await Promise.all([
      client.get<{ sources: SourceRow[] }>(`${path}/sources`),
      client.get<{ follows: FollowRow[] }>(`${path}/follows`),
      client.get<{ hold: string }>(`${path}/hold`),
    ])
    return { name, hold: hold.data.hold, follows: fs.data.follows, sources: sources.data.sources }
  }))
  const own = ownSources(srcs)
  const q = new URLSearchParams()
  for (const s of homeSources(own, channels, srcs)) q.append('source', s)
  const cat = await client.get<{ entries: CatalogueEntry[] }>(`${api}/catalogue?${q}`)
  return { entries: cat.data.entries, channels, decisions, order: order.data.order, own, sources: srcs }
}

export interface Home {
  reads?: HomeReads
  error?: unknown
  loading: boolean
  reload: () => void
  /** The decision queue: what waits for an administrator. */
  items: Item[]
}

const HomeContext = createContext<Home | null>(null)

/** The home's reads for a tenant administrator's pages. */
export function HomeProvider({ children }: { children: ReactNode }) {
  const { client, api } = useTenant()
  const load = useLoad(() => readHome(client, api), [api])
  const items = useMemo(() => (load.data ? queue(load.data) : []), [load.data])
  const value = useMemo<Home>(() => ({ reads: load.data, error: load.error, loading: load.loading, reload: load.reload, items }),
    [load.data, load.error, load.loading, load.reload, items])
  return <HomeContext.Provider value={value}>{children}</HomeContext.Provider>
}

/** The home's reads; null outside a tenant administrator's pages. */
export function useHome(): Home | null {
  return useContext(HomeContext)
}
