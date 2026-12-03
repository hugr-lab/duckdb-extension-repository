import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { Badge, Button, Card, Checks, Chips, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Pager, SearchBox, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, usePaged, useTenant } from '../lib/context'
import { ApiError, fingerprintSeg, seg } from '../lib/http'
import { entryNames } from '../lib/names'
import { platforms } from './Channel'
import { BundleUploads } from './BundleUploads'
import { ClientKeys } from './ClientKeys'
import { Feeds } from './Feeds'
import { HoldForm } from './Holds'
import { holdWords } from './Sources'

// Upstreams (spec 0009; console phase 2b): where a channel's mirrored extensions come from, what is
// allowed in, and what each run did.

interface Entry {
  name: string
  versions: string[]
  allow_reserved?: boolean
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
  name: string
  kind: string
  prefix?: string
  channel: string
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
  older_than_source?: { api?: boolean; revocations_unknown?: number }
  created_at: string
  created_by: string
  credential?: string
  usage: 'forward' | 'off'
  bundle_id?: string
  bundle_created_at?: string
  /** whether its source answered as a kista, and whether its revocations are applied (spec 0039) */
  remote_kista?: boolean
  revocations?: boolean
  /** a mirror with "*": the number of names it took from its kista source (spec 0039) */
  discovered?: number
  /** an eager mirror's hold (spec 0033): its new versions wait this long for any channel; omitted for none */
  hold?: string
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
const outcomes = ['released', 'unchanged', 'yanked', 'retired', 'conflict', 'missing', 'rejected', 'blocked', 'shadowed', 'other_source', 'landed', 'held', 'failed']

/** A cell's outcome in words: a lazy mirror's not_asked reads as such (spec 0032). */
export function outcomeWords(o: string) {
  return o === 'not_asked' ? 'not asked yet' : o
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
  const a = u.older_than_source
  if (a?.api) return 'This kista is older than its source: its revocations and names are not read until an upgrade.'
  const n = a?.revocations_unknown ?? 0
  return n > 0 ? `This kista is older than its source: ${n} revocations in a state it does not know are taken as yanks.` : ''
}

/** A run's counts in a line: released 12 · unchanged 340 · missing 3. */
export function countsLine(r?: RunResult) {
  if (!r) return ''
  return counts(r).map(([k, n]) => `${k} ${n}`).join(' · ') || 'nothing to do'
}

export { entryNames } from '../lib/names'


export interface UpstreamForm {
  name: string
  kind: string
  channel: string
  mode: string
  fetch: 'eager' | 'lazy'
  visibility: string
  prefix: string
  keys: string
  names: string
  credential: string
  revocations: boolean
}

/** Whether an upstream applies its source's revocations when switched on (spec 0039): a repository
 * mirror (of a kista), or a bundle-mode upstream (from a kista's bundles). */
export function takesRevocations(u: Pick<Upstream, 'kind' | 'mode'>) {
  return u.mode === 'bundle' || (u.kind === 'repository' && u.mode === 'mirror')
}

/** The body of POST …/upstreams: a repository's prefix, pinned keys and credential only; a mirror's
 * fetch mode (eager in a passthrough channel, which takes no lazy mirror); the revocations switch
 * where it applies. */
export function upstreamBody(f: UpstreamForm, plats: string[], passthrough = false) {
  const body: Record<string, unknown> = { name: f.name, kind: f.kind, channel: f.channel, mode: f.mode, visibility: f.visibility, platforms: plats,
    extensions: entryNames(f.names).map((name) => ({ name })) }
  if (f.mode === 'mirror') body.fetch = passthrough ? 'eager' : f.fetch
  if (f.revocations && takesRevocations(f)) body.revocations = true
  if (f.kind === 'repository') {
    body.prefix = f.prefix
    body.keys = entryNames(f.keys)
    if (f.credential) body.credential = f.credential
  }
  return body
}

export function Upstreams() {
  const { client, api, base, perms } = useTenant()
  const [adding, setAdding] = useState(false)
  const list = usePaged<Upstream>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ upstreams: Upstream[]; next?: string }>(`${api}/upstreams?${q}`)
    return { items: r.data.upstreams, next: r.data.next }
  }, [api])
  return (
    <>
      <PageTitle title="Upstreams">
        <span className="pb-1 text-ink-muted">What kista mirrors: DuckDB's signature is checked at intake, and the channel's key signs what it serves.</span>
        <span className="ml-auto"><Button tone="brand" onClick={() => setAdding(!adding)}>{adding ? 'Close' : 'New upstream'}</Button></span>
      </PageTitle>
      {adding && <NewUpstream />}
      {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>No upstreams: nothing is mirrored.</Empty> : (
        <Table
          rows={list.items}
          rowKey={(u) => u.name}
          columns={[
            ['Upstream', (u) => <Link className="font-mono font-medium no-underline" to={`${base}/upstreams/${seg(u.name)}`}>{u.name}</Link>],
            ['Source', source],
            ['Feeds', (u) => <Mono>{u.channel}</Mono>],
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
      <Note>Each upstream feeds one channel. Two upstreams of a channel never supply the same name: one source decides its current release.</Note>
      <ClientKeys />
      {perms.server && <BundleUploads />}
      <Shadows />
      <Feeds />
    </>
  )
}

/** The core names the tenant released itself (spec 0009): passthrough channels stop serving
 * DuckDB's build of them until the shadow is removed. */
function Shadows() {
  const { client, api } = useTenant()
  const list = usePaged<{ name: string; created_at: string; created_by: string }>(async (cursor, limit) => {
    const q = new URLSearchParams({ limit: String(limit) })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ shadows: { name: string; created_at: string; created_by: string }[]; next?: string }>(`${api}/shadows?${q}`)
    return { items: r.data.shadows, next: r.data.next }
  }, [api])
  const [removing, setRemoving] = useState('')
  const { busy, failure, act } = useAction()
  return (
    <Card title="Shadowed core names">
      <div className="flex flex-col gap-3">
        <Note>A core name the tenant released itself: passthrough channels no longer serve DuckDB's build of it. Removing the shadow serves DuckDB's again.</Note>
        {failure != null && <ErrorBox error={failure} />}
        {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>None.</Empty> : (
          <Table rows={list.items} rowKey={(x) => x.name} columns={[
            ['Name', (x) => <Mono>{x.name}</Mono>],
            ['Since', (x) => when(x.created_at)],
            ['', (x) => <Button tone="danger-outline" disabled={busy} onClick={() => setRemoving(x.name)}>Remove…</Button>],
          ]} />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      </div>
      <Confirm open={removing !== ''} title={`Serve DuckDB's ${removing} again?`} confirm="Remove the shadow" danger
        onConfirm={() => { const n = removing; setRemoving(''); act(() => client.del(`${api}/shadows/${seg(n)}`)).then(list.reload) }} onClose={() => setRemoving('')}>
        <p>Passthrough channels serve DuckDB's own <Mono>{removing}</Mono> again; the tenant's releases of it stay.</p>
      </Confirm>
    </Card>
  )
}

function NewUpstream() {
  const { client, api, base } = useTenant()
  const nav = useNavigate()
  const channels = useLoad(() => client.get<{ channels: { name: string; kind: string }[] }>(`${api}/channels`), [api])
  const [f, setF] = useState<UpstreamForm>({ name: '', kind: 'duckdb-core', channel: '', mode: 'mirror', fetch: 'eager', visibility: 'private', prefix: '', keys: '', names: '', credential: '', revocations: false })
  const [plats, setPlats] = useState<string[]>(['linux_amd64', 'linux_arm64', 'osx_arm64'])
  const { busy, failure, act } = useAction()
  const set = (k: keyof UpstreamForm) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setF({ ...f, [k]: e.target.value })
  const repo = f.kind === 'repository'
  const passthrough = channels.data?.data.channels.find((c) => c.name === f.channel)?.kind === 'passthrough'
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (await act(() => client.post(`${api}/upstreams`, { body: upstreamBody(f, plats, passthrough) }))) nav(`${base}/upstreams/${seg(f.name)}`)
  }
  return (
    <Card title="New upstream">
      <form onSubmit={submit} className="flex flex-col gap-4">
        <div className="flex flex-col gap-1">
          <span className="text-[13px] font-semibold text-ink">Source</span>
          <Chips label="source" value={f.kind} options={kinds} onChange={(k) => setF({ ...f, kind: k })} />
        </div>
        <div className="grid grid-cols-3 gap-4">
          <Field label="Name"><input className="field font-mono" required pattern="[a-z0-9][a-z0-9-]{0,62}" value={f.name} onChange={set('name')} /></Field>
          <Field label="Into channel" hint={passthrough ? 'a passthrough channel takes only a public DuckDB core mirror' : undefined}>
            <select className="field" required value={f.channel} onChange={set('channel')}>
              <option value="" disabled>choose…</option>
              {(channels.data?.data.channels ?? []).map((c) => <option key={c.name} value={c.name}>{c.name} ({c.kind})</option>)}
            </select>
          </Field>
          <Field label="Mode" hint={f.mode === 'bundle' ? 'filled only by bundle imports, for an air-gapped site' : 'pull-through: any allowed name, fetched when first asked for; never run'}>
            <select className="field" value={f.mode} onChange={set('mode')}><option>mirror</option><option>pull-through</option><option>bundle</option></select>
          </Field>
          {f.mode === 'mirror' && !passthrough && (
            <Field label="Fetch" hint={f.fetch === 'lazy' ? 'only what clients install, when first asked for, and the entries marked eager' : 'every listed extension, platform and DuckDB version, at every run'}>
              <select className="field" value={f.fetch} onChange={set('fetch')}><option>eager</option><option>lazy</option></select>
            </Field>
          )}
          <Field label="New releases are">
            <select className="field" value={f.visibility} onChange={set('visibility')}><option>private</option><option>public</option></select>
          </Field>
          {repo && <Field label="Repository prefix" hint={f.mode === 'bundle' ? 'https://…, the source’s identity: never contacted' : 'https://…, its .well-known must list a pinned key'}><input className="field font-mono" required type="url" value={f.prefix} onChange={set('prefix')} /></Field>}
          {repo && <Field label="Pinned keys" hint="sha256:… fingerprints, separated by commas"><input className="field font-mono" required value={f.keys} onChange={set('keys')} /></Field>}
          {repo && f.mode !== 'bundle' && <Field label="Credential" hint="a configured credential's name, for a private repository"><input className="field font-mono" value={f.credential} onChange={set('credential')} /></Field>}
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-[13px] font-semibold text-ink">Platforms</span>
          <Checks label="platforms" options={platforms} value={plats} onChange={setPlats} />
        </div>
        <Field label="Extensions" hint="names separated by commas or spaces; * takes every name: in pull-through mode, or a repository mirror of a kista channel (the names it serves), never for DuckDB core. A reserved name is allowed from the upstream's page.">
          <input className="field font-mono" value={f.names} onChange={set('names')} />
        </Field>
        {takesRevocations(f) && (
          <label className="flex items-center gap-2 text-[13px]">
            <input type="checkbox" checked={f.revocations} onChange={(e) => setF({ ...f, revocations: e.target.checked })} />
            apply the source's revocations (a kista's withdrawals, blocks and yanks of what it sent; each lifted from the upstream's page)
          </label>
        )}
        {failure != null && <ErrorBox error={failure} />}
        <div><Button type="submit" tone="brand" disabled={busy || plats.length === 0}>Add</Button></div>
      </form>
    </Card>
  )
}

/** One upstream, its state kept per upstream. */
export function UpstreamPage() {
  const { name = '' } = useParams()
  return <UpstreamView key={name} name={name} />
}

type Action = 'sync' | 'dry' | 'pause' | 'resume' | 'public' | 'private' | 'remove' | 'lazy' | 'eager'

function UpstreamView({ name }: { name: string }) {
  const { client, api, base } = useTenant()
  const nav = useNavigate()
  const path = `${api}/upstreams/${seg(name)}`
  const up = useLoad(() => client.get<Upstream>(path), [path])
  const [pending, setPending] = useState<Action | null>(null)
  const { busy, failure, act } = useAction('The upstream', up.reload)
  if (up.loading && !up.data) return <Loading />
  if (up.error) return up.error instanceof ApiError && up.error.status === 404 ? <Empty>No such upstream.</Empty> : <ErrorBox error={up.error} />
  const u = up.data!.data
  const etag = up.data!.etag || u.etag
  const run = async (a: Action) => {
    setPending(null)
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
      : { title: `Sync ${u.name} now?`, confirm: 'Sync', explain: 'A running kista serve takes the run: it fetches what the allowlist names, checks DuckDB’s signature and releases what passes.' },
    dry: { title: `Dry run ${u.name}?`, confirm: 'Run', explain: lazy ? 'A dry run checks what a scheduled run would fetch (the asked cells and eager entries) and releases nothing.' : 'A dry run checks what a sync would do and releases nothing.' },
    lazy: { title: `Make ${u.name} lazy?`, confirm: 'Make lazy', explain: 'Runs then fetch only the cells clients asked for and the entries marked eager; a first install of any other listed extension is fetched while the client waits. What was fetched stays, and is kept current.' },
    eager: { title: `Make ${u.name} eager?`, confirm: 'Make eager', explain: 'It runs as soon as it is active, and every run fetches every listed extension for every platform and DuckDB version.' },
    pause: { title: `Pause ${u.name}?`, confirm: 'Pause', explain: 'A paused upstream is never run, and pull-through fetches nothing from it.' },
    resume: { title: `Resume ${u.name}?`, confirm: 'Resume', explain: 'The upstream runs again when asked.' },
    public: { title: `Make ${u.name}'s releases public?`, confirm: 'Make public', danger: true, explain: 'Its new releases are public: anyone may install them.' },
    private: { title: `Make ${u.name}'s releases private?`, confirm: 'Make private', explain: 'Its new releases are private: only callers granted install may install them.' },
    remove: { title: `Remove ${u.name}?`, confirm: 'Remove', danger: true, explain: 'The upstream, its allowlist and its cells go. Releases it made stay in the channel.' },
  }
  const facts: [string, React.ReactNode][] = [
    ['Source', source(u)],
    ['Home channel', <><Link to={`${base}/channels/${seg(u.channel)}`} className="font-mono">{u.channel}</Link> · {modeWords(u)}</>],
    ['New releases are', u.visibility],
    ...(u.mode === 'mirror' ? [['Hold', holdWords(u.hold)] as [string, React.ReactNode]] : []),
    ['Signature keys', u.kind === 'repository' ? `${u.keys.length} pinned (below)` : `DuckDB ${u.kind === 'duckdb-core' ? 'core' : 'community'}'s own, from the pin`],
    ['Allowlist', `${u.extensions.length} ${u.extensions.length === 1 ? 'entry' : 'entries'} × ${u.platforms.length} platforms, for each DuckDB version the channel serves`],
    ...(u.mode === 'bundle' ? [['Last bundle', u.bundle_id ? <><Mono>{u.bundle_id}</Mono>, made {when(u.bundle_created_at!)}</> : 'none imported yet'] as [string, React.ReactNode]] : []),
    ['Added', `${when(u.created_at)} by ${u.created_by}`],
  ]
  const w = pending ? words[pending] : null
  return (
    <>
      <PageTitle eyebrow={<Link to={`${base}/upstreams`} className="no-underline">Upstreams</Link>} title={<span className="font-mono">{u.name}</span>}>
        <span className="flex gap-1 pb-1"><Badge>{u.state}</Badge><Badge>{u.visibility}</Badge>{u.run !== 'idle' && <span className="chip bg-warning-soft text-warning">{runWords[u.run]}</span>}</span>
        <div role="group" aria-label="upstream actions" className="ml-auto flex flex-wrap gap-2">
          {u.mode !== 'bundle' && <Button tone="brand" disabled={busy || u.state !== 'active'} onClick={() => setPending('sync')}>{lazy ? 'Fetch now' : 'Sync now'}</Button>}
          {u.mode !== 'bundle' && <Button tone="outline" disabled={busy || u.state !== 'active'} onClick={() => setPending('dry')}>Dry run</Button>}
          {u.mode === 'mirror' && <FetchModeButton channel={u.channel} lazy={lazy} disabled={busy} onClick={() => setPending(lazy ? 'eager' : 'lazy')} />}
          <Button tone="outline" disabled={busy} onClick={() => setPending(u.state === 'active' ? 'pause' : 'resume')}>{u.state === 'active' ? 'Pause' : 'Resume'}</Button>
          <Button tone="outline" disabled={busy} onClick={() => setPending(u.visibility === 'public' ? 'private' : 'public')}>Make {u.visibility === 'public' ? 'private' : 'public'}</Button>
          <Button tone="danger-outline" disabled={busy} onClick={() => setPending('remove')}>Remove…</Button>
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
      <LastRun u={u} onRefresh={up.reload} />
      {u.mode === 'mirror' && !lazy && <MirrorHold u={u} path={path} etag={etag} onChanged={up.reload} />}
      {u.kind === 'repository' && u.mode !== 'bundle' && <Usage u={u} path={path} etag={etag} onChanged={up.reload} />}
      {takesRevocations(u) && <Revocations u={u} path={path} etag={etag} onChanged={up.reload} />}
      <Allowlist path={path} mirror={u.mode === 'mirror'} lazy={lazy} onChanged={up.reload} />
      {u.discovered !== undefined && <Discovered u={u} path={path} />}
      <Items key={u.etag} u={u} path={path} etag={etag} onChanged={up.reload} />
      <Cells key={String(lazy)} path={path} lazy={lazy} />
      <Confirm open={w !== null} title={w?.title ?? ''} confirm={w?.confirm ?? ''} danger={w?.danger} onConfirm={() => run(pending!)} onClose={() => setPending(null)}>
        <p>{w?.explain}</p>
      </Confirm>
    </>
  )
}

/** Make lazy or eager (spec 0032); a passthrough channel takes no lazy mirror, so it offers nothing
 * there. */
function FetchModeButton({ channel, lazy, disabled, onClick }: { channel: string; lazy: boolean; disabled: boolean; onClick: () => void }) {
  const { client, api } = useTenant()
  const ch = useLoad(() => client.get<{ kind: string }>(`${api}/channels/${seg(channel)}`), [api, channel])
  if (!lazy && ch.data?.data.kind !== 'signed') return null
  return <Button tone="outline" disabled={disabled} onClick={onClick}>Make {lazy ? 'eager' : 'lazy'}</Button>
}

/** An eager mirror's hold (spec 0033), set with the upstream's ETag: a hold is an eager mirror's of a
 * signed channel (kista refuses a lazy mirror's and a passthrough channel's), so it is offered there
 * only, the channel's kind read as the fetch mode's button does. */
export function MirrorHold({ u, path, etag, onChanged }: { u: Upstream; path: string; etag: string; onChanged: () => void }) {
  const { client, api, base } = useTenant()
  const ch = useLoad(() => client.get<{ kind: string }>(`${api}/channels/${seg(u.channel)}`), [api, u.channel])
  if (ch.data?.data.kind !== 'signed') return null
  return (
    <HoldForm card="Hold" path={`${path}/hold`} label="upstream hold" current={u.hold} ifMatch={etag} owner="The upstream" onChanged={onChanged}
      note={<>New versions it brings wait this long in the <Link to={`${base}/catalogue`}>catalogue</Link> before a channel's automatic
        placement takes them, so a bad upstream release can be blocked first; a channel administrator may place one earlier by hand.
        0 clears it.</>} />
  )
}

function LastRun({ u, onRefresh }: { u: Upstream; onRefresh: () => void }) {
  const r = u.last_run
  return (
    <Card title="Last run" actions={<Button onClick={onRefresh}>Refresh</Button>}>
      {!r ? <Empty>{u.run !== 'idle' ? `Not run yet: ${runWords[u.run]}.` : 'Never run.'}</Empty> : (
        <div className="flex flex-col gap-3">
          <p className="m-0">{when(r.started)} – {when(r.ended)}{r.dry_run && <span className="chip ml-2 bg-surface-soft text-ink">dry run</span>}</p>
          {r.error && <ErrorBox error={r.error} />}
          {upstreamOlder(u) && <Note>{upstreamOlder(u)}</Note>}
          <div className="flex flex-wrap gap-1.5">
            {counts(r).length === 0 ? <span className="text-ink-muted">nothing to do</span> : counts(r).map(([k, n]) => <span key={k} className="chip bg-surface-soft text-ink">{k} {n}</span>)}
          </div>
          {r.problems && r.problems.length > 0 && (
            <Table rows={r.problems} rowKey={(p) => `${p.duckdb_version}/${p.platform}/${p.name}`} columns={[
              ['Extension', (p) => <Mono>{p.name}</Mono>],
              ['For', (p) => <Mono>{p.duckdb_version} {p.platform}</Mono>],
              ['Outcome', (p) => <Badge>{p.outcome}</Badge>],
              ['Why', (p) => <span className="text-[13px]">{p.detail ?? ''}</span>],
            ]} />
          )}
        </div>
      )}
    </Card>
  )
}

interface UsageRun {
  usage: 'forward' | 'off'
  last_run_at?: string
  result: { sent: string[]; skipped: string[]; failed: { day: string; reason: string }[] } | null
}

/** Whether the upstream gets this tenant's daily usage of what it supplied (spec 0012 phase 1c),
 * and the last forwarding run. */
function Usage({ u, path, etag, onChanged }: { u: Upstream; path: string; etag: string; onChanged: () => void }) {
  const { client } = useTenant()
  const run = useLoad(() => client.get<UsageRun>(`${path}/usage`), [path])
  const [pending, setPending] = useState(false)
  const { busy, failure, act } = useAction('The upstream', onChanged)
  const next = u.usage === 'forward' ? 'off' : 'forward'
  const r = run.data?.data
  const change = async () => {
    setPending(false)
    if (await act(() => client.post(`${path}/usage`, { ifMatch: etag, body: { usage: next } }))) {
      onChanged()
      run.reload()
    }
  }
  return (
    <Card title="Usage forwarding" actions={<Button tone="outline" disabled={busy} onClick={() => setPending(true)}>{u.usage === 'forward' ? 'Stop forwarding…' : 'Forward…'}</Button>}>
      <div className="flex flex-col gap-3">
        <p className="m-0">{u.usage === 'forward' ? <><Badge>forward</Badge> Once a day</> : <><Badge>off</Badge> When on, once a day</>} this tenant sends the upstream how the versions it supplied were used, including what downstream kistas forwarded: per day, extension and version, the events, counters and number of users (none below 5). No principal, address, channel or licence goes.</p>
        {!u.credential && <Note>Only an upstream with a credential gets usage.</Note>}
        {run.loading && !run.data ? <Loading /> : run.error ? <ErrorBox error={run.error} /> : !r?.last_run_at ? <span className="text-ink-muted">Never forwarded.</span> : (
          <div className="flex flex-col gap-2 text-[13px]">
            <span>Last run {when(r.last_run_at)}: {[r.result?.sent.length && `sent ${r.result.sent.join(', ')}`, r.result?.skipped.length && `skipped ${r.result.skipped.join(', ')} (the upstream takes no usage)`].filter(Boolean).join(' · ') || 'nothing sent'}</span>
            {(r.result?.failed ?? []).map((f) => <span key={f.day} className="text-danger">{f.day}: {f.reason}</span>)}
          </div>
        )}
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={pending} title={next === 'off' ? `Stop forwarding usage to ${u.name}?` : `Forward usage to ${u.name}?`} confirm={next === 'off' ? 'Stop' : 'Forward'}
        onConfirm={change} onClose={() => setPending(false)}>
        <p>{next === 'off'
          ? 'The upstream gets no more usage from this tenant; what it received stays there.'
          : 'From the next daily run the upstream gets the last three finished days, and every day after.'}</p>
      </Confirm>
    </Card>
  )
}

export interface Revocation {
  build: string
  name: string
  version: string
  platform: string
  body_hash: string
  state: string // the source's: withdrawn, blocked or yanked
  reason: string
  seen_at: string
  applied_state?: string
  applied_at?: string
  lifted_state?: string
  lifted_at?: string
  unlisted_at?: string
  status: 'waiting' | 'applied' | 'lifted' // applied: something applied is left to lift
}

/** A stored revocation's status in words: what was applied or lifted of it, and what waits. */
export function revocationWords(r: Pick<Revocation, 'status' | 'state' | 'applied_state' | 'lifted_state' | 'unlisted_at'>) {
  const rank = (s?: string) => ['yanked', 'blocked', 'withdrawn'].indexOf(s ?? '') + 1
  // a stronger state the source shows now waits for the next run (or the switch); an unlisted row is
  // kept for what was applied or lifted, and applies nothing more
  const more = !r.unlisted_at && rank(r.state) > Math.max(rank(r.applied_state), rank(r.lifted_state)) ? `; ${r.state} waits` : ''
  const gone = r.unlisted_at ? '; no longer listed by the source' : ''
  switch (r.status) {
    case 'applied':
      return `applied as ${r.applied_state === 'yanked' ? 'a yank' : 'a block'}${more}${gone}`
    case 'lifted':
      return `${r.lifted_state} lifted${more}${gone}`
    default:
      return 'waits: nothing applied'
  }
}

/** Whether the upstream applies its source's revocations, and those stored, each lifted by a tenant
 * administrator (spec 0039). */
function Revocations({ u, path, etag, onChanged }: { u: Upstream; path: string; etag: string; onChanged: () => void }) {
  const { client } = useTenant()
  // read again after each run too: a run stores, applies and forgets rows without moving the upstream's ETag
  const list = useLoad(() => client.get<{ stored: Revocation[] }>(`${path}/revocations`), [path, etag, u.last_run_at])
  const [switching, setSwitching] = useState(false)
  const [lifting, setLifting] = useState<Revocation | null>(null)
  const { busy, failure, act } = useAction('The upstream', onChanged)
  const change = async () => {
    setSwitching(false)
    if (await act(() => client.post(`${path}/revocations`, { ifMatch: etag, body: { revocations: !u.revocations } }))) onChanged()
  }
  const lift = async (r: Revocation) => {
    setLifting(null)
    if (await act(() => client.del(`${path}/revocations/${seg(r.build)}`, { ifMatch: etag }))) onChanged()
  }
  const stored = list.data?.data.stored ?? []
  return (
    <Card title="Revocations" actions={<Button tone="outline" disabled={busy} onClick={() => setSwitching(true)}>{u.revocations ? 'Stop applying…' : 'Apply…'}</Button>}>
      <div className="flex flex-col gap-3">
        <p className="m-0">{u.revocations ? <Badge>on</Badge> : <Badge>off</Badge>} The source's withdrawals, blocks and yanks of the builds it sent {u.revocations ? 'are' : 'are shown, not'} applied: a withdrawal or block refuses the body from this upstream and yanks its releases in every channel, a yank yanks it in the home channel. Nothing else is touched.</p>
        {u.mode === 'mirror' && !u.remote_kista && <Note>The source has not answered as a kista: it has no revocations to read.</Note>}
        {list.loading && !list.data ? <Loading /> : list.error ? <ErrorBox error={list.error} /> : stored.length === 0 ? <span className="text-ink-muted">None stored.</span> : (
          <Table rows={stored} rowKey={(r) => r.build} columns={[
            ['Extension', (r) => <Mono>{r.name} {r.version}</Mono>],
            ['Platform', (r) => <Mono>{r.platform}</Mono>],
            ['Source', (r) => <Badge>{r.state}</Badge>],
            ['Why', (r) => <span className="text-[13px]">{r.reason}</span>],
            ['Here', (r) => <span className="text-[13px]">{revocationWords(r)}</span>],
            ['', (r) => r.status === 'applied' && <Button tone="outline" disabled={busy} onClick={() => setLifting(r)}>Lift…</Button>],
          ]} />
        )}
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={switching} title={u.revocations ? `Stop applying ${u.name}'s revocations?` : `Apply ${u.name}'s revocations?`} confirm={u.revocations ? 'Stop' : 'Apply'}
        danger={!u.revocations} onConfirm={change} onClose={() => setSwitching(false)}>
        <p>{u.revocations
          ? 'They are still read and shown; none is applied. What was applied stays until lifted.'
          : 'The stored ones are applied at the next run, and every run after applies what the source revokes.'}</p>
      </Confirm>
      <Confirm open={lifting !== null} title={`Lift the revocation of ${lifting?.name} ${lifting?.version}?`} confirm="Lift" danger
        onConfirm={() => lift(lifting!)} onClose={() => setLifting(null)}>
        <p>The body is taken from this upstream again and the releases the revocation yanked are restored, but not one an administrator yanked or blocked since, nor a withdrawn build. It is not applied again unless the source revokes it more strongly.</p>
      </Confirm>
    </Card>
  )
}

/** The names a mirror's "*" took from its kista source (spec 0039): read again after each run, as a
 * run changes them without moving the upstream's ETag. */
export function Discovered({ u, path }: { u: Upstream; path: string }) {
  const { client } = useTenant()
  const list = useLoad(() => client.get<{ names: string[] }>(`${path}/names`), [path, u.last_run_at])
  const names = list.data?.data.names ?? []
  const problems = (u.last_run?.problems ?? []).filter((p) => p.outcome === 'names')
  return (
    <Card title="Discovered names">
      <div className="flex flex-col gap-3">
        <p className="m-0">The allowlist's <Mono>*</Mono> takes every name the source channel serves to this upstream, except names another upstream of the channel lists or took first, and names the tenant's own or a distributor's sources hold. A name the source stops listing leaves the list; its releases stay.</p>
        {problems.map((p, i) => <Note key={i}>The last run's reading of the names: {p.detail}</Note>)}
        {list.loading && !list.data ? <Loading /> : list.error ? <ErrorBox error={list.error} /> : names.length === 0
          ? <span className="text-ink-muted">None yet: the next run reads them.</span>
          : <div className="flex flex-wrap gap-2">{names.map((n) => <Mono key={n}>{n}</Mono>)}</div>}
      </div>
    </Card>
  )
}

/** The allowlist, page by page with a prefix; entries added (or their versions replaced) and removed. */
function Allowlist({ path, mirror, lazy, onChanged }: { path: string; mirror: boolean; lazy: boolean; onChanged: () => void }) {
  const { client } = useTenant()
  const [prefix, setPrefix] = useState('')
  const [f, setF] = useState({ name: '', versions: '', allow_reserved: false, eager: false })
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
    if (await act(() => client.post(`${path}/extensions`, { body: { name: f.name, versions: entryNames(f.versions), allow_reserved: f.allow_reserved, eager: mirror && f.eager } }))) {
      setF({ name: '', versions: '', allow_reserved: false, eager: false })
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
            ['Reserved name', (e) => (e.allow_reserved ? 'allowed' : '')],
            ...(lazy ? [['Fetched', (e: Entry) => (e.eager ? 'eagerly' : <span className="text-ink-muted">when asked for</span>)] as [string, (e: Entry) => React.ReactNode]] : []),
            ['', (e) => <Button tone="danger-outline" disabled={busy} onClick={() => setRemoving(e.name)}>Remove…</Button>],
          ]} />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
        <form className="flex flex-wrap items-end gap-3 border-t border-line pt-4" onSubmit={add}>
          <Field label="Name" hint="* for every name: pull-through, or a repository mirror of a kista channel; never for DuckDB core"><input className="field font-mono" required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
          <Field label="Versions" hint="empty: every version; an existing entry's versions, reserved-name and eager marks are replaced"><input className="field font-mono" value={f.versions} onChange={(e) => setF({ ...f, versions: e.target.value })} /></Field>
          <label className="flex items-center gap-2 pb-2 text-[13px]"><input type="checkbox" checked={f.allow_reserved} onChange={(e) => setF({ ...f, allow_reserved: e.target.checked })} /> allow a reserved name (core or community)</label>
          {mirror && <label className="flex items-center gap-2 pb-2 text-[13px]"><input type="checkbox" checked={f.eager} onChange={(e) => setF({ ...f, eager: e.target.checked })} /> eager (a lazy mirror fetches it before anyone asks)</label>}
          <Button type="submit" tone="brand" disabled={busy}>Add</Button>
        </form>
        {f.allow_reserved && <Note>A mirrored build then serves under a name DuckDB itself ships or lists: clients installing it get this upstream's build.</Note>}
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
  const { client } = useTenant()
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
            <Field label="Credential" hint="a configured credential's name; empty clears it"><input className="field font-mono" value={credential} onChange={(e) => setCredential(e.target.value)} /></Field>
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

/** The cells (DuckDB version × platform × name) and their last outcome, page by page; a lazy
 * mirror's offered cells nobody asked for yet too (not_asked). */
function Cells({ path, lazy }: { path: string; lazy: boolean }) {
  const { client } = useTenant()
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
        <Chips label="outcome" value={outcome} onChange={setOutcome} options={[['', 'All'], ...outcomes.map((o) => [o, o] as [string, string]),
          ...(lazy ? [['not_asked', 'not asked yet'] as [string, string]] : [])]} />
        {outcome === 'not_asked' && <Note>Offered, not fetched: the first install of one is fetched while the client waits, and Fetch now fetches them all.</Note>}
        {list.error ? <ErrorBox error={list.error} /> : list.loading && !list.data ? <Loading /> : list.items.length === 0 ? <Empty>No cells{outcome ? ` ${outcomeWords(outcome)}` : ''}.</Empty> : (
          <Table rows={list.items} rowKey={(c) => `${c.duckdb_version}/${c.platform}/${c.name}`} columns={[
            ['Extension', (c) => <Mono>{c.name}</Mono>],
            ['DuckDB', (c) => <Mono>{c.duckdb_version}</Mono>],
            ['Platform', (c) => <Mono>{c.platform}</Mono>],
            ['Outcome', (c) => <Badge>{outcomeWords(c.outcome)}</Badge>],
            ['Why', (c) => <span className="text-[13px]">{c.detail ?? ''}</span>],
            ['Fetched', (c) => <span className="text-[13px] text-ink-muted">{c.fetched_at ? when(c.fetched_at) : ''}</span>],
          ]} />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      </div>
    </Card>
  )
}
