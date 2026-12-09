import { useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { Badge, Button, Card, Chips, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table } from '../components/ui'
import { useLoad, useTenant } from '../lib/context'
import { useHome } from '../lib/home'
import { type Client, seg } from '../lib/http'
import { OrderDialog, Pipeline } from './Pipeline'
import type { Upstream } from './Upstreams'

interface Channel {
  name: string
  kind: string
}

export function Channels() {
  const { client, api, perms, base } = useTenant()
  const [creating, setCreating] = useState(false)
  // spec 0043: a tenant administrator's (the home's reads) switch between the list and the pipeline
  const home = useHome()
  const [params, setParams] = useSearchParams()
  const [ordering, setOrdering] = useState(false)
  const ordered = (home?.reads?.order.length ?? 0) > 0
  const view = ordered && params.get('view') === 'pipeline' ? 'pipeline' : 'list'
  const { data, error, loading } = useLoad(async () => {
    const chs = (await client.get<{ channels: Channel[] }>(`${api}/channels`)).data.channels.filter((c) => perms.anyIn(c.name))
    // each channel's DuckDB versions, from its (public) detail
    const details = await Promise.all(
      chs.map((c) => client.get<{ duckdb_versions?: { duckdb_version: string }[] }>(`${api}/channels/${seg(c.name)}`).then((r) => r.data, () => ({}))),
    )
    return chs.map((c, i) => ({ ...c, versions: (details[i] as { duckdb_versions?: { duckdb_version: string }[] }).duckdb_versions?.map((v) => v.duckdb_version) ?? [] }))
  }, [api])
  if (loading) return <Loading />
  if (error) return <ErrorBox error={error} />
  const rows = data ?? []
  return (
    <>
      <PageTitle title="Channels">
        <span className="pb-1 text-ink-muted">{rows.length} {rows.length === 1 ? 'channel' : 'channels'} · each signs what it serves with its own key.</span>
        {perms.tenantAdmin && <span className="ml-auto"><Button tone="brand" onClick={() => setCreating(!creating)}>{creating ? 'Close' : 'New channel'}</Button></span>}
      </PageTitle>
      {creating && <NewChannel />}
      {/* only once the home's reads are there: an order dialog of no channels would send none */}
      {home?.reads && (
        <div className="flex flex-wrap items-center gap-2">
          {ordered ? (
            <Chips label="Channels view" value={view} options={[['list', 'List'], ['pipeline', 'Pipeline']]}
              onChange={(v) => setParams(v === 'pipeline' ? { view: v } : {}, { replace: true })} />
          ) : <Button onClick={() => setOrdering(true)}>Set the order…</Button>}
        </div>
      )}
      {home?.reads && <OrderDialog open={ordering} channels={home.reads.channels.map((c) => c.name)} onClose={() => setOrdering(false)} onSaved={home.reload} reload={home.reload} />}
      {view === 'pipeline' ? <Pipeline onEdit={() => setOrdering(true)} /> : rows.length === 0 ? (
        <Empty>No channel you administer.</Empty>
      ) : (
        <Table
          rows={rows}
          rowKey={(c) => c.name}
          columns={[
            ['Channel', (c) => <Link className="font-mono font-medium no-underline" to={`${base}/channels/${seg(c.name)}`}>{c.name}</Link>],
            ['Kind', (c) => <Badge>{c.kind}</Badge>],
            ['DuckDB versions', (c) => <Mono>{c.versions.join(' ')}</Mono>],
            ['Your access', (c) => (perms.channelAdmin(c.name) ? 'channel administrator' : `extensions: ${perms.extensionsIn(c.name).join(', ')}`)],
          ]}
        />
      )}
    </>
  )
}

type Candidate = Pick<Upstream, 'name' | 'kind' | 'mode' | 'fetch' | 'visibility'>

/** A source as every tenant reads it (spec 0053 phase 5b-5: GET …/catalogue/sources): how routes name
 * it, its kind and name, whether it is removed, and a live upstream's kind, mode, fetch mode and
 * visibility. */
export interface CatalogueSource {
  source: string
  kind: 'tenant' | 'upstream'
  name: string
  removed?: boolean
  upstream?: { kind: string; mode: string; fetch?: 'eager' | 'lazy'; visibility: string }
}

/** Every source, removed ones included (the catalogue's readers: the tenant's administrators). */
export async function catalogueSources(client: Client, api: string): Promise<CatalogueSource[]> {
  return client.get<{ sources: CatalogueSource[] }>(`${api}/catalogue/sources`).then((r) => r.data.sources)
}

/** The live upstreams of the sources, as passthroughUnfit reads them. */
export function upstreamCandidates(srcs: CatalogueSource[]): Candidate[] {
  return srcs.filter((s) => s.kind === 'upstream' && !s.removed && s.upstream)
    .map((s) => ({ name: s.name, kind: s.upstream!.kind, mode: s.upstream!.mode, fetch: s.upstream!.fetch, visibility: s.upstream!.visibility }))
}

/** Why an upstream cannot be a passthrough channel's follow ('' when it can), as kista checks it
 * (spec 0053: DuckDB core, an eager mirror or a bundle-mode one, public). */
export function passthroughUnfit(u: Candidate) {
  if (u.kind !== 'duckdb-core') return 'not DuckDB core'
  if (u.mode === 'pull-through' || u.mode === 'mirror' && u.fetch === 'lazy') return u.mode === 'pull-through' ? 'pull-through' : 'a lazy mirror'
  if (u.visibility !== 'public') return 'private'
  return ''
}

/** The upstreams a new passthrough channel may follow, by name. */
export function passthroughUpstreams(us: Candidate[]) {
  return us.filter((u) => passthroughUnfit(u) === '').map((u) => u.name).sort()
}

/** Why the DuckDB core upstreams cannot be followed, each in words ("core: private"). */
export function unfitWords(us: Candidate[]) {
  return us.filter((u) => u.kind === 'duckdb-core' && passthroughUnfit(u) !== '').map((u) => `${u.name}: ${passthroughUnfit(u)}`).sort()
}

/** The body of POST …/channels: a passthrough channel names the upstream it follows, if one is chosen. */
export function channelBody(name: string, kind: string, upstream: string) {
  return kind === 'passthrough' && upstream ? { name, kind, upstream } : { name, kind }
}

/** Creates a channel (spec 0007 phase 3): a signed one needs a key a server administrator adds; a
 * passthrough one follows a DuckDB core upstream (spec 0053; until upstreams are the server's, one of
 * the tenant's), chosen here or later from every source (spec 0053 phase 5b-5). */
function NewChannel() {
  const { client, api, base } = useTenant()
  const nav = useNavigate()
  const [name, setName] = useState('')
  const [kind, setKind] = useState('signed')
  const [upstream, setUpstream] = useState('')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<unknown>(null)
  const ups = useLoad(async () => (kind === 'passthrough' ? upstreamCandidates(await catalogueSources(client, api)) : []), [api, kind])
  const fit = passthroughUpstreams(ups.data ?? [])
  const unfit = unfitWords(ups.data ?? [])
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setFailure(null)
    try {
      await client.post(`${api}/channels`, { body: channelBody(name, kind, upstream) })
      nav(`${base}/channels/${seg(name)}`)
    } catch (err) {
      setFailure(err)
    }
    setBusy(false)
  }
  return (
    <Card title="New channel">
      <form className="flex flex-col gap-4" onSubmit={submit}>
        <div className="flex flex-wrap gap-4">
          <Field label="Name" hint="a path segment: lowercase letters, digits and -"><input className="field font-mono" required pattern="[a-z0-9][a-z0-9-]{0,62}" value={name} onChange={(e) => setName(e.target.value)} /></Field>
          <Field label="Kind">
            <select className="field" value={kind} onChange={(e) => { setKind(e.target.value); setUpstream('') }}><option value="signed">signed</option><option value="passthrough">passthrough</option></select>
          </Field>
          {kind === 'passthrough' && fit.length > 0 && (
            <Field label="Follows upstream" hint="a public DuckDB core upstream, eager or bundle mode (the tenant's own until upstreams are the server's)">
              <select className="field font-mono" value={upstream} onChange={(e) => setUpstream(e.target.value)}>
                <option value="">none yet: one chosen on its Sources tab</option>
                {fit.map((u) => <option key={u} value={u}>{u}</option>)}
              </select>
            </Field>
          )}
        </div>
        {ups.error != null && <ErrorBox error={ups.error} />}
        {kind === 'passthrough' && ups.data && fit.length === 0 && (
          <Note>No upstream can be its follow: a passthrough channel follows a public DuckDB core upstream, an eager mirror or a
            bundle-mode one{unfit.length > 0 ? <> ({unfit.join('; ')})</> : ', and the server has none'}. It is created following
            nothing: one it follows from its Sources tab is its follow.</Note>
        )}
        <Note>A signed channel serves what its key signs: a server administrator adds the key. A passthrough channel serves DuckDB's core byte-identical: it
          follows one DuckDB core upstream, chosen here or later on its Sources tab. Give it DuckDB versions on its page.</Note>
        {failure != null && <ErrorBox error={failure} />}
        <div><Button type="submit" tone="brand" disabled={busy}>Create</Button></div>
      </form>
    </Card>
  )
}
