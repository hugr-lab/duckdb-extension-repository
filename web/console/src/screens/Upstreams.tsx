import { createContext, useContext, useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { Badge, Button, Card, Checks, Chips, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Pager, SearchBox, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, usePaged } from '../lib/context'
import { ApiError, type Client, fingerprintSeg, seg } from '../lib/http'
import { entryNames } from '../lib/names'
import { type PasteBlock, clientElsewhere, coveringRow, credentialGrammar, credentialName, maxBlock, parseBlock, rowName } from '../lib/paste'
import { platforms } from './Channel'
import { type CheckResult, CheckOutcome, type Credential, credentialPath, rowBody } from './Credentials'
import { type SyncResult, syncLine } from './Licenses'
import { every } from './Reports'

// Upstreams (spec 0009; console phase 2b): where the catalogue's mirrored extensions come from, what
// is allowed in, and what each run did. An upstream is in no channel (spec 0053 phase 4d): a channel
// of any tenant follows it, or takes its builds by its rules. Spec 0053 phase 5b-6 (P28): upstreams
// are the server's, a server administrator's, in the server area (/api/v1/upstreams…). A remote's
// revocations are never read or applied (spec 0053 phase 5b-1): a version removed there is no longer
// synced; what landed stays. Spec 0053 phase 5c-7 (spec 0049's PR 3): New upstream takes a source's
// paste block, and a run's credential outcome is said in words. Spec 0053 phase 5c-8: an upstream's
// page lists the channels taking it, and the confirmations of its removal and of making it private or
// lazy count them.

/** The server area the upstreams' screens live in: its client (the server's token) and where its
 * pages are ("/server" standalone, "" embedded). */
export interface UpstreamsArea {
  client: Client
  base: string
}

const AreaContext = createContext<UpstreamsArea | null>(null)

/** Provides the server area to an upstream's screens (the server scope's routes, and tests). */
export const UpstreamsAreaProvider = AreaContext.Provider

function useArea(): UpstreamsArea {
  const a = useContext(AreaContext)
  if (!a) throw new Error('outside the server area')
  return a
}

/** The upstreams' API path, the server's. */
const upstreamsPath = '/upstreams'

interface Entry {
  name: string
  versions: string[]
  eager?: boolean // a lazy mirror fetches it unasked (spec 0032)
}

interface RunResult {
  started: string
  ended: string
  dry_run?: boolean
  error?: string
  counts: Record<string, number>
  problems?: { duckdb_version: string; platform: string; name: string; outcome: string; detail?: string }[]
}

export interface Upstream {
  /** its source's id: upstream-id:<id> names its source, the one form that reaches it once it is
   * removed (spec 0053 phase 5b-5: a live one is upstream:<name>, its name unique on the server) */
  id?: string
  name: string
  kind: string
  prefix?: string
  mode: string
  fetch?: 'eager' | 'lazy' // a mirror's (spec 0032)
  visibility: string
  state: string
  run: 'idle' | 'requested' | 'dry_run_requested' | 'running'
  keys: string[]
  platforms: string[]
  extensions: Entry[]
  last_run_at?: string
  last_run?: RunResult
  /** What the last run met of a source newer than this kista (spec 0046). */
  older_than_source?: { api?: boolean }
  created_at: string
  created_by: string
  credential?: string
  bundle_id?: string
  bundle_created_at?: string
  /** a mirror with "*": the number of names it took from its kista source (spec 0039) */
  discovered?: number
  /** its own DuckDB versions (spec 0053 phase 4b); omitted: the server's registered ones */
  duckdb_versions?: string[]
  etag: string
}

interface Cell {
  duckdb_version: string
  platform: string
  name: string
  outcome: string
  detail?: string
  body_hash?: string
  fetched_at?: string // none for a lazy mirror's not_asked cell
}

const kinds: [string, string][] = [['duckdb-core', 'DuckDB core'], ['duckdb-community', 'DuckDB community'], ['repository', 'Another repository']]
// a cell's outcomes (spec 0053 phase 4b: an upstream fills the catalogue; the channels place;
// phase 5b-1: taken_back, a body refused because its version or the body is taken back here; phase
// 5c-1: no intake consults a tenant's block, so no cell is blocked)
const outcomes = ['landed', 'unchanged', 'conflict', 'missing', 'rejected', 'taken_back', 'failed']

/** A cell's outcome in words: a lazy mirror's not_asked reads as such (spec 0032), a refused
 * taken-back body as taken back (spec 0053 phase 5b-1). */
export function outcomeWords(o: string) {
  return o === 'not_asked' ? 'not asked yet' : o === 'taken_back' ? 'taken back' : o
}

const runWords: Record<Upstream['run'], string> = { idle: '', requested: 'a sync is requested', dry_run_requested: 'a dry run is requested', running: 'running' }

/** An upstream's mode in words: a lazy mirror says so (spec 0032). */
export function modeWords(u: Pick<Upstream, 'mode' | 'fetch'>) {
  return u.mode === 'mirror' && u.fetch === 'lazy' ? 'mirror, lazy' : u.mode
}

/** Where an upstream fetches from, in words. */
function source(u: Pick<Upstream, 'kind' | 'prefix'>) {
  return u.kind === 'repository' ? <Mono>{u.prefix}</Mono> : kinds.find(([k]) => k === u.kind)?.[1] ?? u.kind
}

/** A run's counts, those above zero. */
export function counts(r?: RunResult): [string, number][] {
  return Object.entries(r?.counts ?? {}).filter(([, n]) => n > 0)
}

/** Spec 0046: an upstream whose source is newer than this kista, in a line, from the record's own
 * member; '' otherwise. */
export function upstreamOlder(u: Pick<Upstream, 'older_than_source'>) {
  return u.older_than_source?.api ? 'This kista is older than its source: its names are not read until an upgrade.' : ''
}

/** A run's counts in a line: landed 12 · unchanged 340 · missing 3. */
export function countsLine(r?: RunResult) {
  if (!r) return ''
  return counts(r).map(([k, n]) => `${k} ${n}`).join(' · ') || 'nothing to do'
}

export { entryNames } from '../lib/names'


export interface UpstreamForm {
  name: string
  kind: string
  mode: string
  fetch: 'eager' | 'lazy'
  visibility: string
  prefix: string
  keys: string
  names: string
  credential: string
  /** its own DuckDB versions (spec 0053 phase 4b); none: the server's registered ones */
  duckdbVersions?: string[]
}

/** The body of POST /upstreams: a repository's prefix, pinned keys and credential only; a mirror's
 * fetch mode. */
export function upstreamBody(f: UpstreamForm, plats: string[]) {
  const body: Record<string, unknown> = { name: f.name, kind: f.kind, mode: f.mode, visibility: f.visibility, platforms: plats,
    extensions: entryNames(f.names).map((name) => ({ name })) }
  if (f.mode === 'mirror') body.fetch = f.fetch
  if (f.duckdbVersions?.length) body.duckdb_versions = [...f.duckdbVersions].sort()
  if (f.kind === 'repository') {
    body.prefix = f.prefix
    body.keys = entryNames(f.keys)
    if (f.credential) body.credential = f.credential
  }
  return body
}

/** The server's upstreams (spec 0053 phase 5b-6: a server administrator's). root is where the server
 * area's pages are. */
export function Upstreams({ client, root }: { client: Client; root: string }) {
  return <UpstreamsAreaProvider value={{ client, base: root }}><UpstreamList /></UpstreamsAreaProvider>
}

function UpstreamList() {
  const { client, base } = useArea()
  const [adding, setAdding] = useState(false)
  const list = usePaged<Upstream>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ upstreams: Upstream[]; next?: string }>(`${upstreamsPath}?${q}`)
    return { items: r.data.upstreams, next: r.data.next }
  }, [client])
  return (
    <>
      <PageTitle title="Upstreams">
        <span className="pb-1 text-ink-muted">What kista mirrors into the catalogue: DuckDB's signature is checked at intake, and each channel's key signs what it serves.</span>
        <span className="ml-auto"><Button tone="brand" onClick={() => setAdding(!adding)}>{adding ? 'Close' : 'New upstream'}</Button></span>
      </PageTitle>
      {adding && <NewUpstream onAdded={list.reload} />}
      {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>No upstreams: nothing is mirrored.</Empty> : (
        <Table
          rows={list.items}
          rowKey={(u) => u.name}
          columns={[
            ['Upstream', (u) => <Link className="font-mono font-medium no-underline" to={`${base}/upstreams/${seg(u.name)}`}>{u.name}</Link>],
            ['Source', source],
            ['Mode', modeWords],
            ['Allowlist', (u) => <span className="text-[13px]">{u.extensions.length} {u.extensions.length === 1 ? 'entry' : 'entries'} · {u.platforms.length} platforms</span>],
            ['Last run', (u) => (
              <span className="text-[13px]">
                {u.last_run_at ? <>{when(u.last_run_at)}<div className="text-ink-muted">{u.last_run?.error ? 'failed' : countsLine(u.last_run)}</div></> : <span className="text-ink-muted">never</span>}
                {u.run !== 'idle' && <div className="text-warning">{runWords[u.run]}</div>}
              </span>
            )],
            ['State', (u) => <span className="flex gap-1"><Badge>{u.state}</Badge><Badge>{u.visibility}</Badge></span>],
          ]}
        />
      )}
      <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      <Note>An upstream is the server's: it lands what it fetches in the catalogue, in no channel. A channel of any tenant follows it (on the
        channel's Sources tab), or takes its builds by its own rules. Two upstreams may list the same name: each is its own source.</Note>
    </>
  )
}

/** The DuckDB versions registered on the server (public), with their kind. */
function useRegistered() {
  const { client } = useArea()
  return useLoad(async () => (await client.get<{ duckdb_versions: { name: string; kind: string }[] }>('/duckdb-versions', { anonymous: true }))
    .data.duckdb_versions, [])
}

/** The registered DuckDB versions an upstream of a kind may list (spec 0053 phase 4b): a development
 * build for a repository upstream only (DuckDB publishes nothing for one). */
export function matrixChoices(registered: { name: string; kind: string }[], kind: string) {
  return registered.filter((v) => kind === 'repository' || v.kind === 'release').map((v) => v.name)
}

/** What an upstream's matrix is without its own list, in words. */
export function serverVersionsWords(kind: string) {
  return kind === 'repository' ? 'the server’s registered versions' : 'the server’s release versions'
}

/** What an upstream does with its matrix's DuckDB versions, by its mode. */
export function matrixWords(u: Pick<Upstream, 'mode' | 'fetch'>) {
  switch (u.mode) {
    case 'bundle':
      return 'A bundle plan asks for each, and an import takes their cells.'
    case 'pull-through':
      return 'A request for one of them is fetched while the client waits.'
  }
  return u.fetch === 'lazy' ? 'Their cells are offered: the first request of one is fetched while the client waits, and runs keep it current.'
    : 'A run fetches every listed extension and platform for each.'
}

/** A pasted block's credential (spec 0053 phase 5c-7): its token endpoint and client, and the server's
 * credentials read when it was filled (the block's row covering the prefix is named; otherwise one is
 * made, unless the block's client has a row for another host). */
interface BlockCredential {
  token_url: string
  client_id: string
  creds: Credential[]
}

/** The credential row this form made, whose upstream is not added yet: named again, never made twice. */
interface MadeRow {
  name: string
  prefix: string
  allow_public: boolean
}

/** What one Add did with a block's credential: the row made or named, the upstream naming it, the
 * row's check (null while it runs). */
interface Connected {
  row: string
  made: boolean
  upstream: string
  check: CheckResult | { failed: unknown } | null
}

function NewUpstream({ onAdded }: { onAdded: () => void }) {
  const { client, base } = useArea()
  const nav = useNavigate()
  const registered = useRegistered()
  const [f, setF] = useState<UpstreamForm>({ name: '', kind: 'duckdb-core', mode: 'mirror', fetch: 'eager', visibility: 'private', prefix: '', keys: '', names: '', credential: '' })
  const [plats, setPlats] = useState<string[]>(['linux_amd64', 'linux_arm64', 'osx_arm64'])
  const { busy, failure, act } = useAction()
  const [paste, setPaste] = useState('')
  const [pasteFailure, setPasteFailure] = useState<unknown>(null)
  const [block, setBlock] = useState<BlockCredential | null>(null)
  // the new row's name as typed; null: the upstream's, when it is a credential's and free
  const [typed, setTyped] = useState<string | null>(null)
  // whether the new row allows public releases: the administrator's choice, never derived
  const [allowPublic, setAllowPublic] = useState(false)
  const [made, setMade] = useState<MadeRow | null>(null)
  // a row this form made and left when it started over: said once
  const [left, setLeft] = useState('')
  const [done, setDone] = useState<Connected | null>(null)
  const upstreamLink = useRef<HTMLAnchorElement>(null)
  const shown = !!done
  useEffect(() => {
    if (shown) upstreamLink.current?.focus()
  }, [shown])
  const set = (k: keyof UpstreamForm) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setF({ ...f, [k]: e.target.value })
  const repo = f.kind === 'repository'
  const choices = matrixChoices(registered.data ?? [], f.kind)
  // the block's credential applies to a repository a token is sent to (never to bundle mode)
  const viaBlock = block && repo && f.mode !== 'bundle' ? block : null
  const covering = viaBlock && !made ? coveringRow(viaBlock.creds, f.prefix, viaBlock) : undefined
  const elsewhere = viaBlock && !made && !covering ? clientElsewhere(viaBlock.creds, f.prefix, viaBlock) : undefined
  const making = !!viaBlock && !covering && !elsewhere
  const derived = viaBlock ? rowName(f.name, viaBlock.creds) : { name: '' }
  const rowNamed = made?.name ?? typed ?? derived.name
  const publicRefused = making && !made && f.visibility === 'public' && !allowPublic
  // a made row is forgotten when the form starts over (another kind or mode): it stays on the
  // server, said once, and is one of the credentials from then on
  const startOver = () => {
    if (!made) return
    setLeft(made.name)
    setBlock((b) => b && { ...b, creds: [...b.creds, { name: made.name, origin: 'row', kind: 'client_credentials', token_url: b.token_url,
      client_id: b.client_id, prefix: made.prefix, allow_public: made.allow_public, used_by: [], created_at: '', changed_at: '', etag: '' }] })
    setMade(null)
    setTyped(null)
  }
  const fill = async () => {
    setPasteFailure(null)
    setLeft('')
    let b: PasteBlock
    try {
      b = parseBlock(paste)
    } catch (e) {
      setPasteFailure(e)
      return
    }
    let creds: Credential[] = []
    if (b.token_url) {
      // the server's credentials, read first (the form busy meanwhile): the block's row covering the
      // prefix, a row of its client elsewhere, and the names taken; a failed read said by the block
      let read = false
      await act(async () => {
        try {
          creds = (await client.get<{ credentials: Credential[] }>('/credentials')).data.credentials
          read = true
        } catch (e) {
          setPasteFailure(e)
        }
      })
      if (!read) return
    }
    if (made) setLeft(made.name)
    const keys = b.keys.join(', ')
    setF((g) => ({ ...g, kind: 'repository', prefix: b.prefix, keys }))
    setBlock(b.token_url && b.client_id ? { token_url: b.token_url, client_id: b.client_id, creds } : null)
    setTyped(null)
    setAllowPublic(false)
    setMade(null)
    setDone(null)
  }
  // the upstream added: the list read again, and the row it names checked, the card shown at once
  const added = async (row: string, wasMade: boolean, upstream: string) => {
    onAdded()
    setDone({ row, made: wasMade, upstream, check: null })
    let check: Connected['check']
    try {
      check = (await client.post<CheckResult>(`${credentialPath(row)}/check`)).data
    } catch (e) {
      check = { failed: e }
    }
    setDone({ row, made: wasMade, upstream, check })
  }
  // one Add, three calls (no compound route): the row, the upstream naming it, the row's check
  const connect = async (g: UpstreamForm, b: BlockCredential) => {
    let row = made
    if (!row) {
      const next = { name: rowNamed.trim(), prefix: g.prefix, allow_public: allowPublic }
      const ok = await act(async () => {
        try {
          await client.post('/credentials', { body: rowBody({ ...next, token_url: b.token_url, client_id: b.client_id, scope: '', audience: '' }) })
        } catch (e) {
          // a file entry's name, a row's, or upstreams naming it already: another name, nothing else made
          if (e instanceof ApiError && e.status === 409) setTyped('')
          throw e
        }
      })
      if (!ok) return
      row = next
      setMade(next)
    }
    if (await act(() => client.post(upstreamsPath, { body: upstreamBody({ ...g, credential: row.name }, plats) }))) await added(row.name, true, g.name)
  }
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setLeft('')
    // a choice another kind offered (a development build for a repository) is not sent
    const g = { ...f, duckdbVersions: (f.duckdbVersions ?? []).filter((v) => choices.includes(v)) }
    if (viaBlock && covering) {
      const name = covering.name
      if (await act(() => client.post(upstreamsPath, { body: upstreamBody({ ...g, credential: name }, plats) }))) await added(name, false, g.name)
      return
    }
    if (viaBlock) {
      if (making) await connect(g, viaBlock)
      return
    }
    if (await act(() => client.post(upstreamsPath, { body: upstreamBody(g, plats) }))) nav(`${base}/upstreams/${seg(f.name)}`)
  }
  if (done) {
    const ok = done.check && 'outcome' in done.check && done.check.outcome === 'ok'
    return (
      <Card title="New upstream">
        <div className="flex flex-col gap-3">
          <p className="m-0">{done.made ? <>Credential row <Mono>{done.row}</Mono> made, for <Mono>{f.prefix}</Mono>.</>
            : <>The credential row <Mono>{done.row}</Mono>, the block&rsquo;s, covers the prefix: named, none made.</>}</p>
          <p className="m-0">Upstream <Link ref={upstreamLink} className="font-mono" to={`${base}/upstreams/${seg(done.upstream)}`}>{done.upstream}</Link> added, naming it.</p>
          <div className="flex flex-col gap-1"><span>The row&rsquo;s check:</span>
            <CheckOutcome result={done.check ?? undefined} pending="Checking the row…" /></div>
          {done.check && <Note>{ok ? '' : 'Until a check says a token came, the upstream’s runs get none: register the server’s client key’s public key at '
            + 'the token endpoint (the Credentials page shows it), or correct the row there, then check it again. '}
            Which channels follow the upstream is theirs: a channel&rsquo;s Sources tab.</Note>}
        </div>
      </Card>
    )
  }
  const madeHint = made ? `the credential row ${made.name} was made for it: Fill again to start over` : ''
  return (
    <Card title="New upstream">
      <form onSubmit={submit} className="flex flex-col gap-4">
        <div className="flex flex-col gap-2">
          <Field label="Paste block" hint={'optional: the JSON a source prints for its channel, {"prefix", "keys"}, with its token endpoint and client when it is the identity provider too; Fill puts its prefix and keys below'}>
            <textarea className="field font-mono" rows={2} maxLength={maxBlock} value={paste} onChange={(e) => setPaste(e.target.value)} />
          </Field>
          <div><Button disabled={busy || !paste.trim()} onClick={fill}>Fill</Button></div>
          {pasteFailure != null && <ErrorBox error={pasteFailure} />}
          {left && covering?.name !== left && <Note>The credential row <Mono>{left}</Mono> this form made stays: no upstream names it yet. Remove it on the Credentials page if it
            is not wanted.</Note>}
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-[13px] font-semibold text-ink">Source</span>
          <Chips label="source" value={f.kind} options={kinds} onChange={(k) => {
            if (k === f.kind) return // the chip already pressed changes nothing
            startOver()
            setF({ ...f, kind: k })
          }} />
        </div>
        <div className="grid grid-cols-3 gap-4">
          <Field label="Name"><input className="field font-mono" required pattern="[a-z0-9][a-z0-9-]{0,62}" value={f.name} onChange={set('name')} /></Field>
          <Field label="Mode" hint={f.mode === 'bundle' ? 'filled only by bundle imports, for an air-gapped site' : 'pull-through: any allowed name, fetched when first asked for; never run'}>
            <select className="field" value={f.mode} onChange={(e) => { startOver(); set('mode')(e) }}><option>mirror</option><option>pull-through</option><option>bundle</option></select>
          </Field>
          {f.mode === 'mirror' && (
            <Field label="Fetch" hint={f.fetch === 'lazy' ? 'only what clients install, when first asked for, and the entries marked eager' : 'every listed extension, platform and DuckDB version, at every run'}>
              <select className="field" value={f.fetch} onChange={set('fetch')}><option>eager</option><option>lazy</option></select>
            </Field>
          )}
          <Field label="New releases are" hint={madeHint || undefined}>
            <select className="field" disabled={!!made} value={f.visibility} onChange={set('visibility')}><option>private</option><option>public</option></select>
          </Field>
          {repo && <Field label="Repository prefix" hint={madeHint || (f.mode === 'bundle' ? 'https://…, the source’s identity: never contacted' : 'https://…, its .well-known must list a pinned key')}>
            <input className="field font-mono" required readOnly={!!made} type="url" value={f.prefix} onChange={set('prefix')} /></Field>}
          {repo && <Field label="Pinned keys" hint="sha256:… fingerprints, separated by commas"><input className="field font-mono" required value={f.keys} onChange={set('keys')} /></Field>}
          {repo && f.mode !== 'bundle' && !viaBlock && <Field label="Credential" hint="a server credential's name, for a private repository"><input className="field font-mono" value={f.credential} onChange={set('credential')} /></Field>}
          {making && (
            <Field label="Credential name" hint={made ? 'made by this form: the upstream names it, and no other row is made'
              : `${typed === null && derived.why ? `${derived.why} ` : ''}The new credential row’s (${credentialGrammar}), which the upstream names.`}>
              <input className="field font-mono" required readOnly={!!made} pattern="[a-z][a-z0-9\-]{0,31}" value={rowNamed} onChange={(e) => setTyped(e.target.value)} />
            </Field>
          )}
        </div>
        {viaBlock && covering && (
          <Note>The credential row <Mono>{covering.name}</Mono> has the block&rsquo;s token endpoint and client and covers the prefix: the upstream names
            it, no row is made, and Add checks it.
            {f.visibility === 'public' && !covering.allow_public && <> It does not allow public releases, and the upstream&rsquo;s new releases are
              public: the server refuses the upstream. Make them private, or allow public releases on the row.</>}</Note>
        )}
        {viaBlock && elsewhere && (
          <p role="alert" className="m-0 rounded-md bg-danger-soft px-3.5 py-2.5 text-[13px] text-danger">The credential row <Mono>{elsewhere.name}</Mono> is the
            block&rsquo;s client at that endpoint&rsquo;s host, for another host (<Mono>{elsewhere.prefix}</Mono>), and none of that client&rsquo;s rows is
            for this prefix&rsquo;s host: a row made from this block would send that client&rsquo;s tokens here too. No row is made from the paste: if that
            is meant, make the row with + Credential on the Credentials page, then Fill again.</p>
        )}
        {viaBlock && making && (
          <div className="flex flex-col gap-2">
            <Note>The block names a token endpoint (<Mono>{viaBlock.token_url}</Mono>) and a client (<Mono>{viaBlock.client_id}</Mono>): Add makes a
              credential row for the prefix, signed by the server&rsquo;s client key, the upstream naming it, and a check of the row, and shows each.
              {made ? <> The row <Mono>{made.name}</Mono> was made ({made.allow_public ? 'public releases allowed' : 'no public releases'}) and
                stays: Add names it.</> : null}</Note>
            <label className="flex items-center gap-2 text-[13px]">
              <input type="checkbox" disabled={!!made} checked={made ? made.allow_public : allowPublic} onChange={(e) => setAllowPublic(e.target.checked)} />
              Allow public releases <span className="text-ink-muted">(the row&rsquo;s: what it brings may be made public, while its upstream is public)</span>
            </label>
            {publicRefused && <p role="alert" className="m-0 text-[13px] text-danger">The upstream&rsquo;s new releases are public, and a row that does not
              allow public releases is refused them: check Allow public releases, or make the releases private.</p>}
          </div>
        )}
        <div className="flex flex-col gap-1">
          <span className="text-[13px] font-semibold text-ink">Platforms</span>
          <Checks label="platforms" options={platforms} value={plats} onChange={setPlats} />
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-[13px] font-semibold text-ink">DuckDB versions</span>
          <Checks label="DuckDB versions" options={choices} value={(f.duckdbVersions ?? []).filter((v) => choices.includes(v))}
            onChange={(v) => setF({ ...f, duckdbVersions: v })} />
          <span className="text-[12px] text-ink-muted">none chosen: {serverVersionsWords(f.kind)}, each one registered later too</span>
        </div>
        <Field label="Extensions" hint="names separated by commas or spaces; * takes every name: in pull-through mode, or a repository mirror of a kista channel (the names it serves).">
          <input className="field font-mono" value={f.names} onChange={set('names')} />
        </Field>
        {failure != null && <ErrorBox error={failure} />}
        {failure != null && made && <Note>The credential row <Mono>{made.name}</Mono> was made and stays; the upstream was not added. Correct the form and
          Add again: the upstream names the row, and no other is made. A row no upstream names does nothing (remove it on the Credentials page).</Note>}
        <div><Button type="submit" tone="brand" disabled={busy || plats.length === 0 || !!elsewhere || publicRefused
          || (making && !credentialName.test(rowNamed.trim()))}>Add</Button></div>
      </form>
    </Card>
  )
}

/** One of the server's upstreams, its state kept per upstream. */
export function UpstreamPage({ client, root }: { client: Client; root: string }) {
  const { name = '' } = useParams()
  return <UpstreamsAreaProvider value={{ client, base: root }}><UpstreamView key={name} name={name} /></UpstreamsAreaProvider>
}

type Action = 'sync' | 'dry' | 'pause' | 'resume' | 'public' | 'private' | 'remove' | 'lazy' | 'eager'

/** A channel taking an upstream (spec 0053 phase 5c-2, GET /api/v1/upstreams/{name}/channels): of any
 * tenant, it follows the upstream, has rules of its own naming it, or holds its releases. */
export interface TakingChannel {
  tenant: string
  channel: string
  /** its follow's mode; omitted without a follow */
  follow?: 'auto' | 'manual'
  /** its own rules naming the upstream (a follow's too once the channel no longer follows it) */
  rules: number
  /** its releases of the upstream's builds, in any state */
  releases: number
}

const counted = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

/** The channels taking an upstream, counted in a line (spec 0053 phase 5c-8): how many, of how many
 * tenants, and how many of them follow it, rule its names and hold its releases. */
export function takingText(chs: TakingChannel[]): string {
  if (chs.length === 0) return 'No channel takes it: none follows it, has a rule naming it or holds its releases.'
  const parts = ([
    [chs.filter((c) => c.follow).length, 'follows it', 'follow it'],
    [chs.filter((c) => c.rules > 0).length, 'has rules naming it', 'have rules naming it'],
    [chs.filter((c) => c.releases > 0).length, 'holds its releases', 'hold its releases'],
  ] as const).filter(([n]) => n > 0).map(([n, one, many]) => counted(n, one, many))
  const taken = `Taken by ${counted(chs.length, 'channel', 'channels')} of ${counted(new Set(chs.map((c) => c.tenant)).size, 'tenant', 'tenants')}`
  return parts.length > 0 ? `${taken}: ${parts.join(', ')}.` : `${taken}.`
}

/** The changes whose confirmation counts the channels taking the upstream (spec 0053 phase 5c-8). */
export const countsChannels = (a: Action) => a === 'remove' || a === 'private' || a === 'lazy'

/** The channels taking the upstream, for a confirmation: being counted (undefined), counted, or not. */
type Taking = TakingChannel[] | { failed: unknown } | undefined

/** A channel's Sources tab, in the server's view of its tenant. */
export const channelSourcesPath = (base: string, c: Pick<TakingChannel, 'tenant' | 'channel'>) =>
  `${base}/tenants/${seg(c.tenant)}/channels/${seg(c.channel)}?tab=sources`

function UpstreamView({ name }: { name: string }) {
  const { client, base } = useArea()
  const nav = useNavigate()
  const path = `${upstreamsPath}/${seg(name)}`
  const up = useLoad(() => client.get<Upstream>(path), [path])
  const [pending, setPending] = useState<Action | null>(null)
  const { busy, failure, act } = useAction('The upstream', up.reload)
  // the channels taking it, counted when a confirmation that names them opens; a count stops (its
  // answer dropped, its next page not read) once another confirmation opens, its dialog closes or is
  // confirmed, or the page goes
  const [taking, setTaking] = useState<Taking>(undefined)
  const asked = useRef(0)
  useEffect(() => () => { asked.current++ }, [])
  if (up.loading && !up.data) return <Loading />
  if (up.error) return up.error instanceof ApiError && up.error.status === 404 ? <Empty>No such upstream.</Empty> : <ErrorBox error={up.error} />
  const u = up.data!.data
  const etag = up.data!.etag || u.etag
  const ask = (a: Action) => {
    const n = ++asked.current
    setPending(a)
    setTaking(undefined)
    if (!countsChannels(a)) return
    // the route's largest page; a count another opening replaced stops reading
    every<TakingChannel>(client, `${path}/channels`, 'channels', { limit: 500, stop: () => asked.current !== n }).then(
      (chs) => { if (asked.current === n) setTaking(chs) },
      (e: unknown) => { if (asked.current === n) setTaking({ failed: e }) })
  }
  const close = () => {
    asked.current++
    setPending(null)
  }
  const run = async (a: Action) => {
    close()
    if (a === 'remove') {
      if (await act(() => client.del(path, { ifMatch: etag }))) nav(`${base}/upstreams`)
      return
    }
    await act(() => (a === 'sync' || a === 'dry' ? client.post(`${path}/sync${a === 'dry' ? '?dry_run=true' : ''}`)
      : a === 'lazy' || a === 'eager' ? client.post(`${path}/fetch`, { ifMatch: etag, body: { fetch: a } })
        : client.post(`${path}/${a}`, { ifMatch: etag })))
    up.reload()
  }
  const lazy = u.mode === 'mirror' && u.fetch === 'lazy'
  const words: Record<Action, { title: string; confirm: string; explain: string; danger?: boolean }> = {
    sync: lazy
      ? { title: `Fetch ${u.name}'s whole matrix now?`, confirm: 'Fetch now', explain: 'A running kista serve takes the run: it fetches every listed extension for every platform and DuckDB version, once, asked for or not. Later runs stay lazy and keep only the asked cells and eager entries current.' }
      : { title: `Sync ${u.name} now?`, confirm: 'Sync', explain: 'A running kista serve takes the run: it fetches what the allowlist names, checks the signature and lands what passes in the catalogue; the channels following it place it by their rules.' },
    dry: { title: `Dry run ${u.name}?`, confirm: 'Run', explain: lazy ? 'A dry run checks what a scheduled run would fetch (the asked cells and eager entries) and lands nothing.' : 'A dry run checks what a sync would do and lands nothing.' },
    lazy: { title: `Make ${u.name} lazy?`, confirm: 'Make lazy', explain: 'Runs then fetch only the cells clients asked for and the entries marked eager; a first install of any other listed extension is fetched while the client waits. What was fetched stays, and is kept current. A passthrough channel following it serves and takes nothing until it is eager again, then what arrived meanwhile is placed (its tenant is told).' },
    eager: { title: `Make ${u.name} eager?`, confirm: 'Make eager', explain: 'It runs as soon as it is active, and every run fetches every listed extension for every platform and DuckDB version.' },
    pause: { title: `Pause ${u.name}?`, confirm: 'Pause', explain: 'A paused upstream is never run, and pull-through fetches nothing from it.' },
    resume: { title: `Resume ${u.name}?`, confirm: 'Resume', explain: 'The upstream runs again when asked.' },
    public: { title: `Make ${u.name}'s releases public?`, confirm: 'Make public', danger: true, explain: 'Its new releases are public: anyone may install them.' },
    private: { title: `Make ${u.name}'s releases private?`, confirm: 'Make private', explain: 'Its new releases are private: only callers granted install may install them. A passthrough channel following it serves and takes nothing until it is public again, then what arrived meanwhile is placed (its tenant is told).' },
    remove: { title: `Remove ${u.name}?`, confirm: 'Remove', danger: true, explain: 'The upstream, its allowlist and its cells go, and every channel of every tenant stops following it (a passthrough channel then serves nothing). Releases of its builds, and the rules naming it, stay in their channels (the rules counting as none).' },
  }
  const facts: [string, React.ReactNode][] = [
    ['Source', source(u)],
    ...(u.id ? [['Id', <><Mono>{`upstream-id:${u.id}`}</Mono> <span className="text-ink-muted">names its source once it is removed</span></>] as [string, React.ReactNode]] : []),
    ['Mode', modeWords(u)],
    ['New releases are', u.visibility],
    ['Signature keys', u.kind === 'repository' ? `${u.keys.length} pinned (below)` : `DuckDB ${u.kind === 'duckdb-core' ? 'core' : 'community'}'s own, from the pin`],
    ['DuckDB versions', u.duckdb_versions?.length ? <Mono>{u.duckdb_versions.join(', ')}</Mono> : serverVersionsWords(u.kind)],
    ['Allowlist', `${u.extensions.length} ${u.extensions.length === 1 ? 'entry' : 'entries'} × ${u.platforms.length} platforms, for each of its DuckDB versions`],
    ...(u.mode === 'bundle' ? [['Last bundle', u.bundle_id ? <><Mono>{u.bundle_id}</Mono>, made {when(u.bundle_created_at!)}</> : 'none imported yet'] as [string, React.ReactNode]] : []),
    ['Added', `${when(u.created_at)} by ${u.created_by}`],
  ]
  const w = pending ? words[pending] : null
  return (
    <>
      <PageTitle eyebrow={<Link to={`${base}/upstreams`} className="no-underline">Upstreams</Link>} title={<span className="font-mono">{u.name}</span>}>
        <span className="flex gap-1 pb-1"><Badge>{u.state}</Badge><Badge>{u.visibility}</Badge>{u.run !== 'idle' && <span className="chip bg-warning-soft text-warning">{runWords[u.run]}</span>}</span>
        <div role="group" aria-label="upstream actions" className="ml-auto flex flex-wrap gap-2">
          {u.mode !== 'bundle' && <Button tone="brand" disabled={busy || u.state !== 'active'} onClick={() => ask('sync')}>{lazy ? 'Fetch now' : 'Sync now'}</Button>}
          {u.mode !== 'bundle' && <Button tone="outline" disabled={busy || u.state !== 'active'} onClick={() => ask('dry')}>Dry run</Button>}
          {u.mode === 'mirror' && <Button tone="outline" disabled={busy} onClick={() => ask(lazy ? 'eager' : 'lazy')}>Make {lazy ? 'eager' : 'lazy'}</Button>}
          <Button tone="outline" disabled={busy} onClick={() => ask(u.state === 'active' ? 'pause' : 'resume')}>{u.state === 'active' ? 'Pause' : 'Resume'}</Button>
          <Button tone="outline" disabled={busy} onClick={() => ask(u.visibility === 'public' ? 'private' : 'public')}>Make {u.visibility === 'public' ? 'private' : 'public'}</Button>
          <Button tone="danger-outline" disabled={busy} onClick={() => ask('remove')}>Remove…</Button>
        </div>
      </PageTitle>
      {failure != null && <ErrorBox error={failure} />}
      <Card>
        <dl className="m-0 grid grid-cols-[10rem_1fr] gap-x-4 gap-y-2">
          {facts.map(([k, v]) => (
            <div key={k} className="contents"><dt className="text-ink-muted">{k}</dt><dd className="m-0 min-w-0 break-words">{v}</dd></div>
          ))}
        </dl>
      </Card>
      <Channels path={path} />
      <LastRun u={u} onRefresh={up.reload} />
      <MatrixVersions u={u} path={path} etag={etag} onChanged={up.reload} />
      <Allowlist path={path} mirror={u.mode === 'mirror'} lazy={lazy} onChanged={up.reload} />
      {u.discovered !== undefined && <Discovered u={u} path={path} />}
      <Items key={u.etag} u={u} path={path} etag={etag} onChanged={up.reload} />
      {relays(u) && <Relay u={u} path={path} />}
      <Cells key={String(lazy)} path={path} lazy={lazy} />
      <Confirm open={w !== null} title={w?.title ?? ''} confirm={w?.confirm ?? ''} danger={w?.danger} disabled={!!pending && countsChannels(pending) && taking === undefined}
        onConfirm={() => run(pending!)} onClose={close}>
        <p>{w?.explain}</p>
        {/* one status that stays: the count while it is read, then what it found or why not (the change is the server's to allow) */}
        <p role="status" className={taking && !Array.isArray(taking) ? 'text-danger' : Array.isArray(taking) ? '' : 'text-ink-muted'}>
          {!pending || !countsChannels(pending) ? null : taking === undefined ? 'Counting the channels that take it…' : Array.isArray(taking) ? takingText(taking)
            : `The channels that take it could not be counted (${taking.failed instanceof Error ? taking.failed.message : String(taking.failed)}): the Channels card lists them.`}
        </p>
      </Confirm>
    </>
  )
}

/** The channels taking the upstream (spec 0053 phase 5c-8, 5c-2's read), page by page: of any tenant,
 * following it (the follow's mode), with rules of their own naming it, or holding its releases; each
 * opens the channel's Sources tab in the server's view of its tenant. */
function Channels({ path }: { path: string }) {
  const { client, base } = useArea()
  const list = usePaged<TakingChannel>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ channels: TakingChannel[]; next?: string }>(`${path}/channels?${q}`)
    return { items: r.data.channels ?? [], next: r.data.next }
  }, [path])
  return (
    <Card title="Channels" actions={<Button onClick={list.reload}>Refresh</Button>}>
      <div className="flex flex-col gap-4">
        {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0
          ? <Empty>No channel takes it: a channel of any tenant follows it on its Sources tab, or takes a name of it by a rule.</Empty> : (
            <Table rows={list.items} rowKey={(c) => `${c.tenant}\n${c.channel}`} columns={[
              // tenant/channel heads the row: a channel's name alone is not unique on the server
              ['Channel', (c) => <Link className="font-mono" to={channelSourcesPath(base, c)}>{c.tenant}/{c.channel}</Link>],
              ['Follow', (c) => (c.follow ? <Badge>{c.follow}</Badge> : <span className="text-ink-muted">none</span>)],
              ['Rules', (c) => String(c.rules)],
              ['Releases', (c) => String(c.releases)],
            ]} />
          )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
        <Note>A channel of any tenant is listed while it follows the upstream, has rules of its own naming it (a follow&rsquo;s count once the channel
          no longer follows it) or holds its releases, in any state. A channel opens on its Sources tab, in its tenant.</Note>
      </div>
    </Card>
  )
}

// A credential row's outcome as a run's reason or a cell's detail carries it, in brackets (spec 0049's
// PR 3): "upstream.auth: the client is refused (<outcome>)", "upstream.auth: no token (<outcome>)", and
// "egress-host: <host>" for its token endpoint's host.
const authOutcomes = new Map<string, string>([
  ['client', 'The token endpoint refuses kista’s client: register the server’s client key’s public key there for the credential’s client, or correct its client id.'],
  ['clock', 'The token endpoint refuses kista’s client, and this server’s clock is off: set it (the credential’s check says by how much).'],
  ['denied', 'The token endpoint knows the client and gives it no token: at the source, give the client the channels.'],
  ['key', 'No token: the server’s client key is missing or changed at its key source (the credential’s check says which).'],
  ['no-token', 'No token: the token endpoint gave none, or the credentials’ token requests were over their budget (the credential’s check says which).'],
  ['unreachable', 'No token: the token endpoint could not be reached: check its address, or egress.allow.'],
])

/** What a run's reason or a cell's detail says of a credential row's token request, in words, with
 * what to do; '' when it carries no outcome. The credential's check (the server's Credentials page)
 * says more. */
export function authWords(text?: string): string {
  if (!text) return ''
  const m = /upstream\.auth: (?:the client is refused|no token) \(([a-z-]+)\)/.exec(text)
  if (m) return authOutcomes.get(m[1]) ?? ''
  const h = /(?:^|: )egress-host: (\S+)/.exec(text)
  return h ? `No token: the token endpoint’s host ${h[1]} is not on egress.hosts: the server’s operator lists it.` : ''
}

/** A cell's detail, and its credential outcome in words. */
export function Why({ detail }: { detail?: string }) {
  const words = authWords(detail)
  return <span className="text-[13px]">{detail ?? ''}{words && <span className="block text-ink-muted">{words}</span>}</span>
}

export function LastRun({ u, onRefresh }: { u: Upstream; onRefresh: () => void }) {
  const r = u.last_run
  return (
    <Card title="Last run" actions={<Button onClick={onRefresh}>Refresh</Button>}>
      {!r ? <Empty>{u.run !== 'idle' ? `Not run yet: ${runWords[u.run]}.` : 'Never run.'}</Empty> : (
        <div className="flex flex-col gap-3">
          <p className="m-0">{when(r.started)} – {when(r.ended)}{r.dry_run && <span className="chip ml-2 bg-surface-soft text-ink">dry run</span>}</p>
          {r.error && <ErrorBox error={r.error} />}
          {authWords(r.error) && <Note>{authWords(r.error)}</Note>}
          {upstreamOlder(u) && <Note>{upstreamOlder(u)}</Note>}
          <div className="flex flex-wrap gap-1.5">
            {counts(r).length === 0 ? <span className="text-ink-muted">nothing to do</span> : counts(r).map(([k, n]) => <span key={k} className="chip bg-surface-soft text-ink">{k} {n}</span>)}
          </div>
          {r.problems && r.problems.length > 0 && (
            <Table rows={r.problems} rowKey={(p) => `${p.duckdb_version}/${p.platform}/${p.name}`} columns={[
              ['Extension', (p) => <Mono>{p.name}</Mono>],
              ['For', (p) => <Mono>{p.duckdb_version} {p.platform}</Mono>],
              ['Outcome', (p) => <Badge>{outcomeWords(p.outcome)}</Badge>],
              ['Why', (p) => <Why detail={p.detail} />],
            ]} />
          )}
        </div>
      )}
    </Card>
  )
}

/** The names a mirror's "*" took from its kista source (spec 0039): read again after each run, as a
 * run changes them without moving the upstream's ETag. */
export function Discovered({ u, path }: { u: Upstream; path: string }) {
  const { client } = useArea()
  const list = useLoad(() => client.get<{ names: string[] }>(`${path}/names`), [path, u.last_run_at])
  const names = list.data?.data.names ?? []
  const problems = (u.last_run?.problems ?? []).filter((p) => p.outcome === 'names')
  return (
    <Card title="Discovered names">
      <div className="flex flex-col gap-3">
        <p className="m-0">The allowlist's <Mono>*</Mono> takes every name the source channel serves to this upstream. A channel whose rule of a name names another source keeps that source. A name the source stops listing leaves the list; its releases stay.</p>
        {problems.map((p, i) => <Note key={i}>The last run's reading of the names: {p.detail}</Note>)}
        {list.loading && !list.data ? <Loading /> : list.error ? <ErrorBox error={list.error} /> : names.length === 0
          ? <span className="text-ink-muted">None yet: the next run reads them.</span>
          : <div className="flex flex-wrap gap-2">{names.map((n) => <Mono key={n}>{n}</Mono>)}</div>}
      </div>
    </Card>
  )
}

/** An upstream's own DuckDB versions, its matrix's (spec 0053 phase 4b), set with its ETag: none
 * chosen is the server's release versions (a repository's: every registered one). The choice starts
 * again from the own list whenever that list changes (a save, or another administrator's), and a
 * refusal stays shown (a 412 reads the upstream again). */
export function MatrixVersions({ u, path, etag, onChanged }: { u: Upstream; path: string; etag: string; onChanged: () => void }) {
  const { client } = useArea()
  const registered = useRegistered()
  const own = u.duckdb_versions ?? []
  const ownKey = [...own].sort().join(',')
  const [chosen, setChosen] = useState<{ from: string; versions: string[] }>({ from: ownKey, versions: own })
  if (chosen.from !== ownKey) setChosen({ from: ownKey, versions: own })
  const { busy, failure, act } = useAction('The upstream', onChanged)
  const changed = [...chosen.versions].sort().join(',') !== ownKey
  const options = [...new Set([...matrixChoices(registered.data ?? [], u.kind), ...own])]
  const choose = (versions: string[]) => setChosen({ from: ownKey, versions })
  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    if (await act(() => client.post(`${path}/duckdb-versions`, { ifMatch: etag, body: { duckdb_versions: [...chosen.versions].sort() } }))) onChanged()
  }
  const server = serverVersionsWords(u.kind)
  return (
    <Card title="DuckDB versions">
      <form className="flex flex-col gap-3" onSubmit={save}>
        <p className="m-0">{own.length ? <>Its own list: <Mono>{own.join(', ')}</Mono>.</> : <>{server[0].toUpperCase() + server.slice(1)}, each one registered later
          too.</>} {matrixWords(u)}</p>
        {registered.error != null && <ErrorBox error={registered.error} />}
        <Checks label="the upstream's DuckDB versions" options={options} value={chosen.versions} onChange={choose} />
        <div className="flex items-center gap-2">
          <Button type="submit" disabled={busy || !changed}>Save</Button>
          {chosen.versions.length > 0 && <Button disabled={busy} onClick={() => choose([])}>The server’s</Button>}
        </div>
        {failure != null && <ErrorBox error={failure} />}
      </form>
    </Card>
  )
}

/** The allowlist, page by page with a prefix; entries added (or their versions replaced) and removed. */
function Allowlist({ path, mirror, lazy, onChanged }: { path: string; mirror: boolean; lazy: boolean; onChanged: () => void }) {
  const { client } = useArea()
  const [prefix, setPrefix] = useState('')
  const [f, setF] = useState({ name: '', versions: '', eager: false })
  const [removing, setRemoving] = useState('')
  const { busy, failure, act } = useAction()
  const list = usePaged<Entry>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (prefix) q.set('prefix', prefix)
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ extensions: Entry[]; next?: string }>(`${path}/extensions?${q}`)
    return { items: r.data.extensions, next: r.data.next }
  }, [path, prefix])
  const changed = () => {
    list.reload()
    onChanged()
  }
  const add = async (e: React.FormEvent) => {
    e.preventDefault()
    if (await act(() => client.post(`${path}/extensions`, { body: { name: f.name, versions: entryNames(f.versions), eager: mirror && f.eager } }))) {
      setF({ name: '', versions: '', eager: false })
    }
    changed()
  }
  return (
    <Card title="Allowlist">
      <div className="flex flex-col gap-4">
        <SearchBox label="Find an entry" value={prefix} onChange={setPrefix} />
        {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>{prefix ? `No entry starts with “${prefix}”.` : 'Nothing allowed in yet.'}</Empty> : (
          <Table rows={list.items} rowKey={(e) => e.name} columns={[
            ['Extension', (e) => <Mono>{e.name}</Mono>],
            ['Versions', (e) => (e.versions.length ? <Mono>{e.versions.join(' ')}</Mono> : <span className="text-ink-muted">every version</span>)],
            ...(lazy ? [['Fetched', (e: Entry) => (e.eager ? 'eagerly' : <span className="text-ink-muted">when asked for</span>)] as [string, (e: Entry) => React.ReactNode]] : []),
            ['', (e) => <Button tone="danger-outline" disabled={busy} onClick={() => setRemoving(e.name)}>Remove…</Button>],
          ]} />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
        <form className="flex flex-wrap items-end gap-3 border-t border-line pt-4" onSubmit={add}>
          <Field label="Name" hint="* for every name: pull-through, or a repository mirror of a kista channel"><input className="field font-mono" required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
          <Field label="Versions" hint="empty: every version; an existing entry's versions and eager mark are replaced"><input className="field font-mono" value={f.versions} onChange={(e) => setF({ ...f, versions: e.target.value })} /></Field>
          {mirror && <label className="flex items-center gap-2 pb-2 text-[13px]"><input type="checkbox" checked={f.eager} onChange={(e) => setF({ ...f, eager: e.target.checked })} /> eager (a lazy mirror fetches it before anyone asks)</label>}
          <Button type="submit" tone="brand" disabled={busy}>Add</Button>
        </form>
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={removing !== ''} title={`Remove ${removing} from the allowlist?`} confirm="Remove" danger
        onConfirm={() => { const n = removing; setRemoving(''); act(() => client.del(`${path}/extensions/${seg(n)}`)).then(changed) }} onClose={() => setRemoving('')}>
        <p>Runs stop fetching it. Releases already made stay.</p>
      </Confirm>
    </Card>
  )
}

/** Platforms and, for a repository, pinned keys and the credential. Keyed by the upstream's ETag,
 * so a reload resets what was typed. */
function Items({ u, path, etag, onChanged }: { u: Upstream; path: string; etag: string; onChanged: () => void }) {
  const { client } = useArea()
  const [platform, setPlatform] = useState('')
  const [key, setKey] = useState('')
  const [credential, setCredential] = useState(u.credential ?? '')
  const [removing, setRemoving] = useState<{ what: 'platform' | 'key'; value: string } | null>(null)
  const { busy, failure, act } = useAction('The upstream', onChanged)
  const repo = u.kind === 'repository'
  const run = async (fn: () => Promise<unknown>) => {
    await act(fn)
    onChanged()
  }
  const chip = (what: 'platform' | 'key', value: string) => (
    <span key={value} className="chip flex items-center gap-1 border border-line text-ink">
      <Mono>{value}</Mono>
      <button type="button" aria-label={`remove ${value}`} disabled={busy} onClick={() => setRemoving({ what, value })} className="text-ink-muted hover:text-danger">×</button>
    </span>
  )
  return (
    <Card title={repo ? (u.mode === 'bundle' ? 'Platforms and keys' : 'Platforms, keys and credential') : 'Platforms'}>
      <div className="flex flex-col gap-4">
        <div className="flex flex-col gap-2">
          {repo && <span className="text-[13px] font-semibold">Platforms</span>}
          <div className="flex flex-wrap gap-1.5">{u.platforms.map((p) => chip('platform', p))}</div>
          <form className="flex items-center gap-2" onSubmit={(e) => { e.preventDefault(); run(() => client.post(`${path}/platforms`, { body: { platform } })) }}>
            <select aria-label="platform to add" className="field" value={platform} onChange={(e) => setPlatform(e.target.value)} required>
              <option value="" disabled>add a platform…</option>
              {platforms.filter((p) => !u.platforms.includes(p)).map((p) => <option key={p}>{p}</option>)}
            </select>
            <Button type="submit" disabled={busy || !platform}>Add</Button>
          </form>
        </div>
        {repo && (
          <div className="flex flex-col gap-2">
            <span className="text-[13px] font-semibold">Pinned keys</span>
            <div className="flex flex-wrap gap-1.5">{u.keys.map((k) => chip('key', k))}</div>
            <form className="flex items-center gap-2" onSubmit={(e) => { e.preventDefault(); run(() => client.post(`${path}/keys`, { body: { fingerprint: key } })) }}>
              <input aria-label="key fingerprint to pin" className="field w-[36rem] font-mono" placeholder="sha256:…" value={key} onChange={(e) => setKey(e.target.value)} required />
              <Button type="submit" disabled={busy}>Pin</Button>
            </form>
          </div>
        )}
        {repo && u.mode !== 'bundle' && (
          <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); run(() => client.post(`${path}/credential`, { ifMatch: etag, body: { credential } })) }}>
            <Field label="Credential" hint="a server credential's name; empty clears it"><input className="field font-mono" value={credential} onChange={(e) => setCredential(e.target.value)} /></Field>
            <Button type="submit" disabled={busy || credential === (u.credential ?? '')}>Save</Button>
          </form>
        )}
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={removing !== null} title={removing?.what === 'key' ? 'Unpin this key?' : `Stop mirroring ${removing?.value ?? ''}?`} confirm={removing?.what === 'key' ? 'Unpin' : 'Remove'} danger
        onConfirm={() => {
          const r = removing!
          setRemoving(null)
          run(() => client.del(r.what === 'key' ? `${path}/keys/${fingerprintSeg(r.value)}` : `${path}/platforms/${seg(r.value)}`))
        }} onClose={() => setRemoving(null)}>
        <p>{removing?.what === 'key'
          ? <>Builds signed with <Mono>{removing.value}</Mono> are refused at intake from now on. The last pinned key cannot be unpinned.</>
          : 'Runs stop fetching it; releases already made stay.'}</p>
      </Confirm>
    </Card>
  )
}

/** Whether an upstream relays licences (spec 0012): a repository with a credential, not bundle mode. */
export const relays = (u: Pick<Upstream, 'kind' | 'mode' | 'credential'>) => u.kind === 'repository' && u.mode !== 'bundle' && !!u.credential

/** The upstream's licence relay (spec 0012; spec 0053 phase 5b-6: the server's, moved here from a
 * tenant's Licences page): its last run with its refusals, and a sync on request. What it stores
 * are server rows (the server's Licences). */
export function Relay({ u, path }: { u: Pick<Upstream, 'name' | 'state'>; path: string }) {
  const { client } = useArea()
  const s = useLoad(() => client.get<{ last_run_at?: string; result: SyncResult | null }>(`${path}/licenses`).then((r) => r.data), [path])
  const { busy, failure, act } = useAction()
  const result = s.data?.result
  return (
    <Card title="Licence relay" actions={<Button onClick={s.reload}>Refresh</Button>}>
      <div className="flex flex-col gap-3">
        <Note>It hands on the licences its credential holds, for the extensions it supplies, every few hours: server rows, which every tenant
          whose channel serves the entry serves.</Note>
        {failure != null && <ErrorBox error={failure} />}
        {s.loading && !s.data ? <Loading /> : s.error ? <ErrorBox error={s.error} /> : (
          <div className="flex flex-wrap items-center gap-3">
            <span className="text-[13px] text-ink-muted">{s.data!.last_run_at ? <>last {when(s.data!.last_run_at)} · {result?.error ? 'failed' : syncLine(result)}</> : 'never relayed'}</span>
            <span className="ml-auto"><Button tone="outline" disabled={busy || u.state !== 'active'} onClick={() => act(() => client.post(`${path}/licenses/sync`)).then(s.reload)}>Sync licences</Button></span>
          </div>
        )}
        {result?.error && <ErrorBox error={result.error} />}
        {(result?.refused ?? []).length > 0 && (
          <Table rows={result!.refused!} rowKey={(x) => `${x.name}|${x.id}|${x.rule}`} columns={[
            ['Extension', (x) => <Mono>{x.name ?? ''}</Mono>],
            ['Licence', (x) => <Mono>{x.id ?? ''}</Mono>],
            ['Rule', (x) => <Badge>{x.rule}</Badge>],
            ['Why', (x) => <span className="text-[13px]">{x.reason}</span>],
          ]} />
        )}
      </div>
    </Card>
  )
}

/** The cells (DuckDB version × platform × name) and their last outcome, page by page; a lazy
 * mirror's offered cells nobody asked for yet too (not_asked). */
function Cells({ path, lazy }: { path: string; lazy: boolean }) {
  const { client } = useArea()
  const [outcome, setOutcome] = useState('')
  const list = usePaged<Cell>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (outcome) q.set('outcome', outcome)
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ cells: Cell[]; next?: string }>(`${path}/cells?${q}`)
    return { items: r.data.cells, next: r.data.next }
  }, [path, outcome])
  return (
    <Card title="Cells">
      <div className="flex flex-col gap-4">
        <Chips label="outcome" value={outcome} onChange={setOutcome} options={[['', 'All'], ...outcomes.map((o) => [o, outcomeWords(o)] as [string, string]),
          ...(lazy ? [['not_asked', 'not asked yet'] as [string, string]] : [])]} />
        {outcome === 'not_asked' && <Note>Offered, not fetched: the first install of one is fetched while the client waits, and Fetch now fetches them all.</Note>}
        {outcome === 'taken_back' && <Note>The version or the body is taken back here: nothing of it lands. The next run asks the source
          conditionally and downloads nothing while it answers the same.</Note>}
        {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>No cells{outcome ? ` ${outcomeWords(outcome)}` : ''}.</Empty> : (
          <Table rows={list.items} rowKey={(c) => `${c.duckdb_version}/${c.platform}/${c.name}`} columns={[
            ['Extension', (c) => <Mono>{c.name}</Mono>],
            ['DuckDB', (c) => <Mono>{c.duckdb_version}</Mono>],
            ['Platform', (c) => <Mono>{c.platform}</Mono>],
            ['Outcome', (c) => <Badge>{outcomeWords(c.outcome)}</Badge>],
            ['Why', (c) => <Why detail={c.detail} />],
            ['Fetched', (c) => <span className="text-[13px] text-ink-muted">{c.fetched_at ? when(c.fetched_at) : ''}</span>],
          ]} />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      </div>
    </Card>
  )
}
