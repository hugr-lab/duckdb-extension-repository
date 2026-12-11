import { useRef, useState } from 'react'
import { Badge, Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, SearchBox, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, useTenant } from '../lib/context'
import { useHome } from '../lib/home'
import { type Client, ownSource, seg, sourceSeg } from '../lib/http'
import { type CatalogueEntry, PlaceDialog, compareVersions, modeWords, placeBody } from './Catalogue'
import { type CatalogueSource, catalogueSources, isRemoved, sourceName } from '../lib/sources'
import { passthroughUpstreams, upstreamCandidates } from './Channels'
import { HoldForm } from './Holds'

// A channel's rules (specs 0031, 0033): the channel serves each extension name from one source (any
// tenant's own source, tenant:<name>, or any upstream, upstream:<name>: spec 0053 phase 5b-6, the
// server's), and takes that source's versions from the catalogue (spec 0053 phase 5b-5: every
// source's) by the rule's mode: auto, each new version once the channel's hold (its delay) has
// passed; manual, the versions placed by hand (a placement by hand writes it); follow, a rule a
// follow of the whole source wrote, as the follow's mode (spec 0053: auto or manual; phase 4d: every
// rule has a mode). A signed channel may follow whole sources and delay its automatic placements; a
// passthrough channel's rules are its one follow's, its duckdb-core upstream's, shown and never
// changed here.

export interface SourceRow {
  name: string
  source: string
  set_by?: string
  set_at?: string
  available: Record<string, number>
  mode?: string
  current?: string
  newest?: string
  outcome?: string
  outcome_at?: string
  /** spec 0041: the newest version the rule could take that the channel has not had */
  waiting?: string
  /** spec 0041: when a rule placing automatically places next, while it waits for a hold */
  waits_until?: string
  /** spec 0041: the version waits_until is of */
  waits_for?: string
  /** spec 0053 phase 4d: the removed source the rule replaced, served (current is its) until the
   * rule's source has a current release of the name */
  serving?: string
}

export interface FollowRow {
  source: string
  /** spec 0053: auto places each new version of the source's names, manual leaves them to an administrator */
  mode?: string
  set_by: string
  set_at: string
}

/** The sources a switch may name: those with releases of the name here, the current one, the
 * tenant's own (own); a removed one is none (spec 0053 phase 5c-1: told by its form, or by the sources
 * list srcs), and none is offered while the list is unknown (being read, or failed: the coordinator's
 * post-PR review); null: a caller who reads no list, the API deciding. */
export function sourceChoices(r: SourceRow, own: string, srcs: CatalogueSource[] | null | undefined): string[] {
  const all = new Set([...Object.keys(r.available), own])
  if (r.source) all.add(r.source)
  return [...all].filter((s) => isRemoved(s, srcs) === false).sort()
}

/** Whether the catalogue has a version of the rule's source newer than the channel holds (by the
 * server's version order: the one an auto rule would place next). */
export function newer(r: Pick<SourceRow, 'current' | 'newest'>) {
  return !!r.newest && (!r.current || compareVersions(r.newest, r.current) > 0)
}

/** The source a Change… starts from: the rule's, unless a removed one's (not a source to name). */
export function changeTo(r: SourceRow, own: string, srcs: CatalogueSource[] | null | undefined) {
  return r.source && isRemoved(r.source, srcs) === false ? r.source : (sourceChoices(r, own, srcs).find((s) => s !== own) ?? own)
}

/** What a change without a mode leaves the rule with, as the server decides it (SetSource): a new rule
 * is manual, a follow's rule moved to another source becomes manual, any other keeps its mode. */
export function keptMode(r: Pick<SourceRow, 'source' | 'mode'>, to: string) {
  if (!r.source) return 'manual (a new rule)'
  if (r.mode === 'follow' && to !== r.source) return "manual (a follow's rule moved to another source)"
  return `keep it (${modeWords(r.mode)})`
}

/** A follow in words, its mode after the source when manual: "upstream:core", "tenant:acme (manual)". */
export function followWords(f: Pick<FollowRow, 'source' | 'mode'>) {
  return f.mode === 'manual' ? `${f.source} (manual)` : f.source
}

/** The body of PUT …/follows/{source}: the mode chosen, or none (a new follow auto, an existing one's kept). */
export function followBody(mode: string) {
  return mode ? { body: { mode } } : {}
}

/** The sources a channel's administrator is offered to follow (spec 0053 phase 4d: an upstream is in no
 * channel, a channel follows it; phase 5b-5: the live sources it reads, GET …/catalogue/sources, which
 * phase 5c-3 opens to a channel's administrators; a passthrough channel's, a tenant administrator's): the
 * tenants listed, as tenant:<name> (its own: its keys' publications and its administrators' builds;
 * another's own), and every live upstream, as upstream:<name> (phase 5b-6: the server's); a
 * passthrough channel's, the upstreams it may follow. A source not listed (another tenant's with no
 * build yet) is followed by typing its name. */
export async function followChoices(client: Client, api: string, passthrough: boolean): Promise<string[]> {
  const srcs = await catalogueSources(client, api)
  if (passthrough) return passthroughUpstreams(upstreamCandidates(srcs)).map((n) => `upstream:${n}`)
  return srcs.filter((s) => !s.removed).map((s) => s.source).sort()
}

/** The choices a search finds (spec 0053 phase 5c-9: a server of many tenants): those containing it,
 * whatever the case; every one for an empty search. */
export function findSources(choices: string[], q: string): string[] {
  const t = q.trim().toLowerCase()
  return t ? choices.filter((s) => s.toLowerCase().includes(t)) : choices
}

/** The names a source has in the catalogue, as the catalogue's readers read them (spec 0053 phase 5c-3:
 * a channel's administrators too): GET …/catalogue?source=, that source's entries of the channel's
 * package type (type: '' the default), sorted. */
export async function sourceNames(client: Client, api: string, source: string, type = ''): Promise<string[]> {
  const q = new URLSearchParams({ source })
  if (type) q.set('type', type)
  const r = await client.get<{ entries: Pick<CatalogueEntry, 'name'>[] }>(`${api}/catalogue?${q}`)
  return [...new Set(r.data.entries.map((e) => e.name))].sort()
}

/** A hold as the API answers it (a Go duration) in words: "24h0m0s" is 24h, "0s" none. */
export function holdWords(h?: string) {
  if (!h || /^0[a-z]*$/.test(h)) return 'none'
  return h.replace(/([hm])0s$/, '$1').replace(/h0m$/, 'h')
}

/** A hold as typed, for the API: days ("2d", as the CLI takes them) as hours, the rest as is. */
export function holdInput(s: string) {
  const t = s.trim()
  const d = /^(\d+)d$/.exec(t)
  return d ? `${Number(d[1]) * 24}h` : t
}

export function Sources({ channel, kind, packageType = '' }: { channel: string; kind?: string; packageType?: string }) {
  const { client, api, perms, tenant } = useTenant()
  const own = ownSource(tenant)
  // the sources the tenant reads, with the home's reads: which are removed, and their names (undefined
  // while read or failed: no choice offered; null for a caller who reads no home, the API deciding)
  const home = useHome()
  const srcs = home ? home.reads?.sources : null
  const signed = kind === 'signed'
  const passthrough = kind === 'passthrough'
  // the channel's follows: their card, and the mode a follow's rule acts as (spec 0053)
  const fpath = `${api}/channels/${seg(channel)}/follows`
  // read once the channel's kind is known: a signed or passthrough channel's
  const follows = useLoad(() => (signed || passthrough ? client.get<{ follows: FollowRow[] }>(fpath).then((r) => r.data.follows)
    : Promise.resolve(undefined)), [fpath, signed, passthrough])
  const followOf = (source: string) => {
    const f = follows.data?.find((x) => x.source === source)
    return f ? f.mode || 'auto' : undefined
  }
  const [prefix, setPrefix] = useState('')
  const [changing, setChanging] = useState<SourceRow | null>(null)
  const [to, setTo] = useState('')
  const [mode, setMode] = useState('')
  const [clearing, setClearing] = useState('')
  const [placing, setPlacing] = useState<SourceRow | null>(null)
  const [adding, setAdding] = useState(false)
  const path = `${api}/channels/${seg(channel)}/sources`
  const list = useLoad(() => client.get<{ sources: SourceRow[] }>(path), [path])
  // a rule changed: the channel's rules, and the home's reads (the matrix and the queue read them)
  const changed = () => {
    list.reload()
    home?.reload()
  }
  const { busy, failure, act } = useAction('The rule', list.reload)
  // the API answers every name of the channel at once (no pages): the prefix filters them here
  const all = list.data?.data.sources ?? []
  const rows = all.filter((r) => r.name.startsWith(prefix))
  const done = (ok: boolean) => {
    if (ok) changed()
  }
  const doChange = () => {
    const r = changing
    setChanging(null)
    if (r && to) act(() => client.put(`${path}/${seg(r.name)}`, { body: mode ? { source: to, mode } : { source: to } })).then(done)
  }
  // the sources the channel's rules and releases name, offered to follow
  const known = [...new Set(all.flatMap((r) => [r.source, ...Object.keys(r.available)]))].filter((s) => s && isRemoved(s, srcs) === false).sort()
  return (
    <>
      <Note>
        The channel serves each extension from one source: the tenant's own (<Mono>{own}</Mono>), another tenant's own, or an upstream (the
        server's). Its rule takes that source's versions
        from the catalogue: <b>auto</b> each new version once the channel's hold (its delay) has passed, <b>manual</b> the versions placed by hand
        (and their later builds; a placement by hand writes it), <b>follow</b> as its follow's mode while the channel follows the source.
        Other sources' releases stay stored and unserved; switching serves the new source's at once.
      </Note>
      {signed && <ChannelHold channel={channel} />}
      <div role="search" className="flex flex-wrap items-center gap-2">
        <SearchBox label="Find an extension's source" value={prefix} onChange={setPrefix} />
        <span className="ml-auto flex gap-2">
          {/* spec 0053 phase 5c-9 (spec 0041, P34): a rule for a name the channel has none for, a channel
              administrator's, as the catalogue's + Rule… is (whose matrix is a tenant administrator's page) */}
          {/* offered once the channel's rules are read: a rule the channel has for the name is never replaced unsaid */}
          {signed && perms.channelAdmin(channel) && list.data && <Button tone="outline" disabled={busy} onClick={() => setAdding(true)}>+ Rule…</Button>}
          <Button onClick={list.reload}>Refresh</Button>
        </span>
      </div>
      {failure != null && <ErrorBox error={failure} />}
      {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : rows.length === 0 ? (
        <Empty>{prefix ? `No extension starts with “${prefix}”.` : 'No extensions in this channel yet.'}</Empty>
      ) : (
        <Table
          rows={rows}
          rowKey={(r) => r.name}
          columns={[
            ['Extension', (r) => <Mono>{r.name}</Mono>],
            ['Source', (r) => (r.source ? (
              <span className="flex flex-wrap items-center gap-1">
                <span className="whitespace-nowrap"><Mono>{sourceName(r.source, srcs)}</Mono></span>
                {r.serving && (
                  <span className="chip bg-warning-soft text-warning" title="the removed source this rule replaced: its releases are served until the rule's source has a current release here">
                    serving&nbsp;<Mono>{sourceName(r.serving, srcs)}</Mono>
                  </span>
                )}
              </span>
            ) : <span className="text-ink-muted">none: nothing is served</span>)],
            ...(signed ? [['Mode', (r: SourceRow) => (r.source ? <Badge>{modeWords(r.mode, followOf(r.source))}</Badge> : '')] as [string, (r: SourceRow) => React.ReactNode]] : []),
            ['Versions', (r) => (
              <span className="flex flex-wrap items-center gap-1">
                {r.current ? <Mono>{r.current}</Mono> : r.source && <span className="text-ink-muted">none placed</span>}
                {r.waiting ? <span className="chip bg-warning-soft text-warning" title="the newest version the rule could take that the channel has not had">→ waits&nbsp;<Mono>{r.waiting}</Mono></span>
                  : newer(r) && <span className="chip bg-surface-soft text-ink-muted" title="the newest available in the catalogue">newest&nbsp;<Mono>{r.newest}</Mono></span>}
                {r.waits_until && <span className="text-[12px] text-ink-muted">next placement {when(r.waits_until)}</span>}
              </span>
            )],
            ['Last outcome', (r) => (r.outcome ? <span className="text-[13px]">{r.outcome} <span className="text-ink-muted">{when(r.outcome_at)}</span></span> : '')],
            ['Releases by source', (r) => (
              <span className="flex flex-wrap gap-1">
                {Object.entries(r.available).sort().map(([s, n]) => (
                  <span key={s} className={`chip ${s === (r.serving ?? r.source) ? 'bg-success-soft text-ink' : 'bg-surface-soft text-ink-muted'}`}>
                    <Mono>{sourceName(s, srcs)}</Mono>&nbsp;{n}
                  </span>
                ))}
              </span>
            )],
            ['Set', (r) => (r.source ? (
              <span className="flex max-w-[16rem] flex-col text-[13px]">
                <span>{when(r.set_at)}</span>
                <span className="text-ink-muted">by <Mono>{r.set_by}</Mono></span>
              </span>
            ) : '')],
            ['', (r) => (
              <span role="group" aria-label={`${r.name} source actions`} className="flex gap-1.5">
                <Button disabled={busy} onClick={() => { setChanging(r); setMode(''); setTo(changeTo(r, own, srcs)) }}>Change…</Button>
                {signed && r.source && perms.mayPromote(channel, r.name) && <Button disabled={busy} onClick={() => setPlacing(r)}>Place…</Button>}
                {r.source && <Button disabled={busy} onClick={() => setClearing(r.name)}>Clear…</Button>}
              </span>
            )],
          ]}
        />
      )}
      {(signed || passthrough) && <Follows channel={channel} known={known} follows={follows} onChanged={list.reload} fixed={!signed} />}
      {signed && <NewRuleDialog open={adding} channel={channel} packageType={packageType} rules={all} onClose={() => setAdding(false)} onSaved={changed} />}
      <Confirm open={changing !== null} title={`The rule for ${changing?.name ?? ''}`} confirm="Save" disabled={busy || !to}
        onConfirm={doChange}
        onClose={() => setChanging(null)}>
        <p>Only the chosen source's releases of <Mono>{changing?.name}</Mono> are served in <Mono>{channel}</Mono>. A source without
          releases here yet is named as <Mono>{own}</Mono> for the tenant's own, <Mono>tenant:&lt;name&gt;</Mono> for another tenant's own,
          or <Mono>upstream:&lt;name&gt;</Mono> for an upstream, the server's.</p>
        <Field label="Source">
          <input className="field font-mono" list="source-choices" value={to} onChange={(e) => setTo(e.target.value.trim())} data-autofocus
            onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); doChange() } }} />
        </Field>
        <datalist id="source-choices">
          {changing && sourceChoices(changing, own, srcs).map((s) => <option key={s} value={s} />)}
        </datalist>
        {signed && (
          <Field label="Mode">
            <select className="field" value={mode} onChange={(e) => setMode(e.target.value)}>
              <option value="">{changing ? keptMode(changing, to) : ''}</option>
              <option value="auto">auto</option>
              <option value="manual">manual</option>
            </select>
          </Field>
        )}
      </Confirm>
      <Confirm open={clearing !== ''} title={`Clear the source of ${clearing}?`} confirm="Clear" danger
        onConfirm={() => {
          const n = clearing
          setClearing('')
          act(() => client.del(`${path}/${seg(n)}`)).then(done)
        }}
        onClose={() => setClearing('')}>
        <p>Nothing serves <Mono>{clearing}</Mono> in <Mono>{channel}</Mono> until a rule names a source again: a follow takes it, an
          administrator sets one, or a version placed by hand writes the manual rule. To serve a given source, change the rule instead.</p>
      </Confirm>
      <PlaceDialog open={placing !== null} name={placing?.name ?? ''} source={placing?.source ?? ''} suggest={placing?.waiting ?? placing?.newest ?? placing?.current}
        channel={channel} onClose={() => setPlacing(null)}
        onPlace={(p) => {
          const r = placing!
          setPlacing(null)
          act(() => client.post(`${api}/channels/${seg(channel)}/extensions/${seg(r.name)}/releases/place`, { body: placeBody(r.source, p) })).then(done)
        }} />
    </>
  )
}

/** A rule for a name in a channel (spec 0053 phase 5c-9, P34; spec 0041): a source among the live
 * sources the tenant reads (followChoices), a name among that source's in the catalogue (sourceNames,
 * read once a source is chosen; another may be typed, the API deciding), and a mode: PUT …/sources/{name}.
 * A rule the channel has for the name is replaced, the dialog says so. */
function NewRuleDialog({ open, channel, packageType, rules, onClose, onSaved }: {
  open: boolean; channel: string; packageType: string; rules: SourceRow[]; onClose: () => void; onSaved: () => void
}) {
  const { client, api } = useTenant()
  const [source, setSource] = useState('')
  const [name, setName] = useState('')
  const [mode, setMode] = useState('manual')
  const [opened, setOpened] = useState(false)
  const { busy, failure, act, setFailure } = useAction('The rule')
  if (open !== opened) {
    // each opening starts afresh
    setOpened(open)
    if (open) {
      setSource('')
      setName('')
      setMode('manual') // a new rule is manual, as the catalogue's (spec 0053 phase 4d)
      setFailure(null)
    }
  }
  const choices = useLoad(() => (open ? followChoices(client, api, false) : Promise.resolve(undefined)), [api, open])
  // the names read kept with their source: another source's, or its failure, is none while the next is read
  const names = useLoad(() => (open && source ? sourceNames(client, api, source, packageType)
    .then((list) => ({ source, list, error: undefined as unknown }), (error) => ({ source, list: undefined, error }))
    : Promise.resolve(undefined)), [api, open, source, packageType])
  const named = names.data?.source === source ? names.data : undefined
  const n = name.trim()
  const now = rules.find((r) => r.name === n && r.source)
  const save = () => {
    if (!source || !n) return
    act(() => client.put(`${api}/channels/${seg(channel)}/sources/${seg(n)}`, { body: { source, mode } })).then((ok) => {
      if (ok) {
        onClose()
        onSaved()
      }
    })
  }
  return (
    <Confirm open={open} title={`A rule in ${channel}`} confirm="Set rule" disabled={busy || !source || !n} busy={busy} onConfirm={save} onClose={onClose}>
      <p>The channel serves the name from the source: <b>auto</b> takes each new version once the channel's hold (its delay) has passed;
        <b> manual</b> takes the versions placed by hand.</p>
      <Field label="Source" hint={choices.error ? undefined : 'the live sources the tenant reads'}>
        <select className="field font-mono" value={source} onChange={(e) => { setSource(e.target.value); setName('') }} data-autofocus>
          <option value="">{choices.data ? 'choose a source' : 'reading the sources…'}</option>
          {(choices.data ?? []).map((s) => <option key={s} value={s}>{s}</option>)}
        </select>
      </Field>
      {choices.error != null && <ErrorBox error={choices.error} />}
      <Field label="Extension" hint={!source ? 'once a source is chosen' : named?.list ? `${named.list.length} in the catalogue from ${source}; another may be typed`
        : named?.error !== undefined ? undefined : 'reading its names…'}>
        <input className="field font-mono" list="rule-names" value={name} disabled={!source} onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); save() } }} />
      </Field>
      <datalist id="rule-names">{(named?.list ?? []).map((x) => <option key={x} value={x} />)}</datalist>
      {named?.error !== undefined && <ErrorBox error={named.error} />}
      <Field label="Mode">
        <select className="field" value={mode} onChange={(e) => setMode(e.target.value)}>
          <option value="auto">auto</option>
          <option value="manual">manual</option>
        </select>
      </Field>
      {now && <p className="text-[13px] text-warning">Its rule for <Mono>{n}</Mono> names <Mono>{now.source}</Mono> now ({modeWords(now.mode)}): this replaces it.</p>}
      {failure != null && <ErrorBox error={failure} />}
    </Confirm>
  )
}

/** A channel's hold (spec 0033): its automatic placements wait until a build's arrival plus it. */
function ChannelHold({ channel }: { channel: string }) {
  const { client, api } = useTenant()
  const path = `${api}/channels/${seg(channel)}/hold`
  const hold = useLoad(() => client.get<{ hold: string }>(path), [path])
  return (
    <div className="flex flex-col gap-2">
      <HoldForm path={path} label="channel hold" caption="Channel hold" current={hold.data ? hold.data.data.hold : null} onChanged={hold.reload}
        inline="(the channel's delay for automatic placements after a build arrives)" />
      {hold.error != null && <ErrorBox error={hold.error} />}
    </div>
  )
}

/** What useLoad answers: the data once read, its error, and a reload. */
type Loaded<T> = { data?: T; error?: unknown; loading: boolean; reload: () => void }

/** The mode a Follow form leaves as it is: an existing follow's ("keep"), or a new one's (auto). */
export function keptFollowWords(followed?: string) {
  return followed ? `keep its mode (${followed})` : 'auto (a new follow)'
}

/** A channel's follows (spec 0033): each a whole source, its mode (spec 0053: auto places each new
 * version, manual takes the names and leaves their versions to an administrator) set when it is
 * followed and changed in its row; a name it does not take is told as the event follow.skip (spec
 * 0053 phase 4d). A passthrough channel (fixed) has at most one follow,
 * its duckdb-core upstream's: shown, never changed here; without one (its upstream removed) it may
 * follow one again. */
function Follows({ channel, known, follows: list, onChanged, fixed }: {
  channel: string; known: string[]; follows: Loaded<FollowRow[]>; onChanged: () => void; fixed: boolean
}) {
  const { client, api, perms, tenant } = useTenant()
  const home = useHome()
  const path = `${api}/channels/${seg(channel)}/follows`
  const own = ownSource(tenant)
  // every source suggested, from the sources list, which the catalogue's readers read: gated as the
  // catalogue's + Rule… is, a signed channel's administrators (spec 0053 phase 5c-3, P34); a passthrough
  // channel's upstream is a tenant administrator's choice (the API refuses anyone else's)
  const suggests = fixed ? perms.tenantAdmin : perms.channelAdmin(channel)
  const offered = useLoad(() => (suggests ? followChoices(client, api, fixed) : Promise.resolve([])), [api, fixed, suggests])
  const choices = [...new Set([...known, ...(offered.data ?? [])])].sort()
  const [source, setSource] = useState('')
  const [mode, setMode] = useState('')
  const [removing, setRemoving] = useState('')
  const [switching, setSwitching] = useState<FollowRow | null>(null)
  // spec 0053 phase 5c-9: the choices searched, for a server of many tenants; one found fills the field
  const [find, setFind] = useState('')
  const found = findSources(choices, find)
  const field = useRef<HTMLInputElement>(null)
  const reload = () => {
    list.reload()
    onChanged()
    home?.reload() // the queue and the matrix read the follows' modes too
  }
  const { busy, failure, act } = useAction('The follow', reload)
  const follows = list.data ?? []
  const followed = follows.find((f) => f.source === source.trim())
  // a passthrough channel follows again only once its follow is gone, as read for it (not a read
  // still on its way, nor one made before its kind was known), and by a tenant administrator's choice
  // (the API refuses its channel's administrators: spec 0053 phase 4c)
  const offer = !fixed || (perms.tenantAdmin && !list.loading && list.data !== undefined && follows.length === 0)
  return (
    <Card title="Follows">
      <div className="flex flex-col gap-4">
        {fixed ? (
          <Note>A passthrough channel has at most one follow, of its DuckDB core upstream: everything the upstream brings, byte-identical,
            never changed here. The upstream is the server's: while a server administrator's change leaves it private or lazy the channel
            serves and takes nothing, and once it fits again it serves, what arrived meanwhile placed; removing it ends the follow, and the channel serves nothing until it follows a
            public DuckDB core upstream again (an eager mirror or a bundle-mode one).
            {!perms.tenantAdmin && ' Which upstream it follows is a tenant administrator\'s choice.'}</Note>
        ) : (
          <Note>A follow takes a name of its source the channel has no rule for once the source has a build of it the channel can serve
            (fitting its DuckDB versions or C API, not taken back or blocked): <b>auto</b> places each new version once the
            channel's hold (its delay) has passed, <b>manual</b> takes the names and leaves their versions to be placed by hand. It skips
            a name a rule of the channel names another source for, and one with no rule that a follow set before it takes; a rule naming
            the source takes such a name. A name it skips is told once, as the event <Mono>follow.skip</Mono>, when its source brings a
            new build of it.</Note>
        )}
        {failure != null && <ErrorBox error={failure} />}
        {list.error ? <ErrorBox error={list.error} /> : !list.data ? <Loading /> : follows.length === 0 ? <Empty>Follows no source.</Empty> : (
          <Table rows={follows} rowKey={(f) => f.source} columns={[
            ['Source', (f) => <Mono>{f.source}</Mono>],
            ['Mode', (f) => <Badge>{f.mode || 'auto'}</Badge>],
            ['Since', (f) => <span className="text-[13px] text-ink-muted">{when(f.set_at)} by <Mono>{f.set_by}</Mono></span>],
            ...(fixed ? [] : [['', (f: FollowRow) => (
              <span role="group" aria-label={`${f.source} follow actions`} className="flex gap-1.5">
                <Button disabled={busy} onClick={() => setSwitching(f)}>Make {f.mode === 'manual' ? 'auto' : 'manual'}…</Button>
                <Button tone="danger-outline" disabled={busy} onClick={() => setRemoving(f.source)}>Unfollow…</Button>
              </span>
            )] as [string, (f: FollowRow) => React.ReactNode]]),
          ]} />
        )}
        {offer && choices.length > 0 && (
          <div className="flex flex-col gap-2">
            <SearchBox label="Find a source to follow" placeholder="Source contains…" value={find} onChange={setFind} refuse={/[^A-Za-z0-9_.:-]/g} mono />
            {find.trim() !== '' && (found.length === 0 ? <span className="text-[13px] text-ink-muted">No source suggested contains “{find.trim()}”: a source not
              listed is followed by typing its name.</span> : (
              <ul aria-label="sources found" className="m-0 flex max-h-40 list-none flex-wrap gap-1.5 overflow-y-auto p-0">
                {found.map((s) => (
                  <li key={s}>
                    <button type="button" className="chip border border-line font-mono text-ink hover:bg-row" aria-label={`Follow ${s}: fill the form`}
                      onClick={() => { setSource(s); field.current?.focus() }}>{s}</button>
                  </li>
                ))}
              </ul>
            ))}
          </div>
        )}
        {offer && (
          <form className="flex items-end gap-2" onSubmit={(e) => {
            e.preventDefault()
            const s = source.trim()
            act(() => client.put(`${path}/${sourceSeg(s)}`, followBody(fixed ? '' : mode))).then((ok) => {
              if (ok) {
                setSource('')
                setMode('')
                reload()
              }
            })
          }}>
            <Field label="Follow a source" hint={fixed ? 'upstream:<name> of a public DuckDB core upstream' : `tenant:<name> (${own}: the tenant's own) or upstream:<name>`}>
              <input ref={field} className="field font-mono" list="follow-choices" required value={source} onChange={(e) => setSource(e.target.value)} />
            </Field>
            <datalist id="follow-choices">{choices.map((s) => <option key={s} value={s} />)}</datalist>
            {!fixed && (
              <Field label="Follow mode" hint="auto places each new version; manual leaves them to be placed by hand">
                <select className="field" value={mode} onChange={(e) => setMode(e.target.value)}>
                  <option value="">{keptFollowWords(followed ? followed.mode || 'auto' : undefined)}</option>
                  <option value="auto">auto</option>
                  <option value="manual">manual</option>
                </select>
              </Field>
            )}
            <Button type="submit" disabled={busy}>Follow</Button>
          </form>
        )}
      </div>
      <Confirm open={switching !== null} title={`Make the follow of ${switching?.source ?? ''} ${switching?.mode === 'manual' ? 'auto' : 'manual'}?`}
        confirm={switching?.mode === 'manual' ? 'Make auto' : 'Make manual'}
        onConfirm={() => {
          const f = switching!
          setSwitching(null)
          act(() => client.put(`${path}/${sourceSeg(f.source)}`, followBody(f.mode === 'manual' ? 'auto' : 'manual'))).then((ok) => ok && reload())
        }}
        onClose={() => setSwitching(null)}>
        <p>{switching?.mode === 'manual'
          ? 'Its names then take each new version automatically, once the channel’s hold has passed; the placement pass looks at them again at once.'
          : 'Its names keep the versions they hold; new versions wait to be placed by hand.'} The follow keeps its place in the order: between two
          follows offering a name, the first set takes it.</p>
      </Confirm>
      <Confirm open={removing !== ''} title={`Stop following ${removing}?`} confirm="Unfollow" danger
        onConfirm={() => {
          const s = removing
          setRemoving('')
          act(() => client.del(`${path}/${sourceSeg(s)}`)).then((ok) => ok && reload())
        }}
        onClose={() => setRemoving('')}>
        <p>Nothing more is placed by it; what it placed stays, and the rules it wrote keep the versions they hold, as manual rules.</p>
      </Confirm>
    </Card>
  )
}
