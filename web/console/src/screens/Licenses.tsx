import { useId, useRef, useState } from 'react'
import { Badge, Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useLoad, useTenant } from '../lib/context'
import { useHome } from '../lib/home'
import { seg } from '../lib/http'
import type { Client } from '../lib/http'
import { isRemoved, sourceName } from '../lib/sources'

// Licences (spec 0012 phase 1d): the licences the tenant serves: its own, imported by its
// administrators, and the server rows (spec 0053 phase 5b-3: relayed from a credentialed upstream or
// brought by a bundle, a server administrator's to remove), its own row of an entry winning there
// while it counts (within its grace, its key not refused and live).
// kista issues none: it stores what verifies against a key the extension's live builds declare (spec
// 0021: their key blocks, recorded from the tenant's own source or a repository upstream) and serves
// it to the extensions' SDK. A licence belongs to a catalogue entry (spec 0035): a source's builds of
// the name, which every write names.

export interface License {
  /** The licence's package type when it is not the default (spec 0034). */
  package_type?: string
  name: string
  /** The licence's catalogue entry, by its source (spec 0035): upstream:<name>, tenant:<name> (the
   * tenant's own source), or a removed source's id form. */
  entry: string
  id: string
  issuer: string
  holder_id: string
  holder?: string
  plan: string
  versions?: { min?: string; below?: string }
  limits?: { name: string; value: boolean | number | string }[]
  issued_at: string
  expires_at: string
  grace_until: string
  key: string
  source: 'import' | 'upstream'
  upstream?: string
  visibility: 'public' | 'private'
  /** The row's level (spec 0053 phase 5b-3): the tenant's own, or a server row (relayed, or brought
   * by a bundle) the tenant serves; a server administrator removes or changes a server row. */
  level: 'tenant' | 'server'
  status: string
  etag: string
}

/** An entry a key is live for (spec 0035): its source, by kind and name, and how many of its builds
 * declare the key. */
export interface KeySource {
  kind: 'tenant' | 'upstream'
  name: string
  builds: number
}

/** The licence keys of a name's live builds, each with the entries it is live for: what an import
 * into each accepts (spec 0021, 0035). */
export interface NameKeys {
  name: string
  keys: { kid: string; sources: KeySource[] }[]
}

/** A licence's key in the list: a name has a licence per entry (spec 0035), and an entry may list
 * the tenant's own and the server's (spec 0053 phase 5b-3). */
export function licenseKey(l: Pick<License, 'name' | 'entry'> & { level?: License['level'] }) {
  return `${l.name} ${l.entry} ${l.level ?? 'tenant'}`
}

/** A licence's route, by its entry (spec 0035): the licence, or one of its actions (public,
 * private), the entry in the query after the path, and its type when it is not the default (spec
 * 0034: the licence's package_type). */
export function licensePath(api: string, l: Pick<License, 'name' | 'entry' | 'package_type'>, action?: 'public' | 'private') {
  const q = new URLSearchParams({ source: l.entry })
  if (l.package_type) q.set('type', l.package_type)
  return `${api}/licenses/${seg(l.name)}${action ? `/${action}` : ''}?${q}`
}

/** An import's route: into the entry it names (spec 0035, required), of a package type ('': the
 * default). */
export function importPath(api: string, entry: string, type = '') {
  const q = new URLSearchParams({ source: entry })
  if (type) q.set('type', type)
  return `${api}/licenses?${q}`
}

/** A tenant's licences' or licence keys' list route (…/licenses, …/license-keys), of a package type
 * ('': the default; spec 0053 phase 5c-9: the Package type choice, as the server's Licences have,
 * trimmed when chosen). */
export function typedPath(path: string, type: string) {
  return type ? `${path}?${new URLSearchParams({ type })}` : path
}

/** An entry as the licence routes name it: upstream:<name>, tenant:<name>. */
export function entryOf(s: Pick<KeySource, 'kind' | 'name'>) {
  return `${s.kind}:${s.name}`
}

/** The entries of a key in a line: tenant acme (2 builds) · upstream enterest (1 build). */
export function sourcesLine(sources: KeySource[]) {
  return sources.map((s) => `${s.kind} ${s.name} (${s.builds} ${s.builds === 1 ? 'build' : 'builds'})`).join(' · ')
}

/** Whether a licence's key is a live key of its entry (spec 0035): a live build of the entry, or
 * its newest available version, declares it. A licence signed with another key, or of a removed
 * source, is served nowhere. */
export function declared(keys: NameKeys[], l: Pick<License, 'name' | 'key' | 'entry'>) {
  return keys.some((n) => n.name === l.name && n.keys.some((k) => k.kid === l.key && k.sources.some((s) => entryOf(s) === l.entry)))
}

/** The entries a licence of a name signed with kid would be accepted into: those its key is live
 * for (spec 0035). */
export function entriesFor(keys: NameKeys[] | undefined, ext: string, kid?: string): KeySource[] {
  if (!kid) return []
  return keys?.find((n) => n.name === ext)?.keys.find((k) => k.kid === kid)?.sources ?? []
}

/** The entry an import preselects: the only one listing the key, never one among several (spec
 * 0035: a copied key is another entry, and the choice is the administrator's). */
export function preselect(entries: KeySource[]) {
  return entries.length === 1 ? entryOf(entries[0]) : ''
}

/** The stored licence an import into an entry replaces (spec 0035): the tenant's own licence of the
 * name in that entry, never a server row (spec 0053 phase 5b-3). undefined: the import stores a new
 * one. */
export function replaced(licenses: License[], ext: string, entry: string): License | undefined {
  return entry ? licenses.find((l) => l.name === ext && l.entry === entry && l.level !== 'server') : undefined
}

/** The server row an import into an entry takes precedence over in the tenant (spec 0053 phase
 * 5b-3): the server's licence of the name in that entry, which stays the server's. */
export function overridden(licenses: License[], ext: string, entry: string): License | undefined {
  return entry ? licenses.find((l) => l.name === ext && l.entry === entry && l.level === 'server') : undefined
}

/** Whether a licence's entry is a removed upstream's, named by its id form (upstream-id:<id>, spec
 * 0053 phase 5c-1: the one form that reaches it; lib/sources, isRemoved): its name names no live
 * upstream, so no page of it is linked. */
export function removedEntry(entry: string) {
  return isRemoved(entry, null) === true
}

/** How a licence arrived, in words: imported here, or the server's (relayed from an upstream, or
 * brought by a bundle). */
export function arrival(l: Pick<License, 'level' | 'upstream'>) {
  if (l.level === 'server') return `the server's, from upstream ${l.upstream ?? ''}`.trimEnd()
  return 'imported'
}

/** An upstream's licence relay run (spec 0012), as GET /upstreams/{name}/licenses answers it. */
export interface SyncResult {
  counts: Record<string, number>
  refused?: { name?: string; id?: string; rule: string; reason: string }[]
  error?: string
}

const day = 86_400_000

/** Whole days until an instant (negative once past). */
export function daysUntil(at: string, now = Date.now()) {
  return Math.ceil((new Date(at).getTime() - now) / day)
}

/** What the list says about a licence's end: in grace, expiring within 30 days, or nothing. */
export function expiry(l: Pick<License, 'status' | 'expires_at' | 'grace_until'>, now = Date.now()): string {
  if (l.status === 'grace') return `in grace: ${Math.max(0, daysUntil(l.grace_until, now))} days left`
  if (l.status !== 'valid') return ''
  const n = daysUntil(l.expires_at, now)
  return n <= 30 ? `expires in ${Math.max(0, n)} ${n === 1 ? 'day' : 'days'}` : ''
}

/** A licence file's claims and its header's kid, read without verifying (the server verifies):
 * only to name what an import stores and replaces. null when it is no licence. */
export function peek(token: string): { ext: string; kid?: string; plan?: string; holder?: string; exp?: number } | null {
  const parts = token.trim().split('.')
  if (parts.length !== 3) return null
  const json = (part: string) => {
    const b64 = part.replace(/-/g, '+').replace(/_/g, '/')
    return JSON.parse(new TextDecoder().decode(Uint8Array.from(atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4)), (c) => c.charCodeAt(0))))
  }
  try {
    const p = json(parts[1])
    if (typeof p?.ext !== 'string' || p.ext === '') return null
    let kid: string | undefined
    try {
      const h = json(parts[0])
      kid = typeof h?.kid === 'string' ? h.kid : undefined
    } catch {
      kid = undefined
    }
    return { ext: p.ext, kid, plan: typeof p.plan === 'string' ? p.plan : undefined, holder: typeof p.holder === 'string' ? p.holder : undefined,
      exp: typeof p.exp === 'number' ? p.exp : undefined }
  } catch {
    return null
  }
}

/** A sync's counts in a line: received 3 · stored 1 · refused 1. */
export function syncLine(r?: SyncResult | null) {
  if (!r) return ''
  return Object.entries(r.counts ?? {}).filter(([, n]) => n > 0).map(([k, n]) => `${k} ${n}`).join(' · ') || 'nothing received'
}

export function Licenses() {
  const { client, api } = useTenant()
  const [open, setOpen] = useState('')
  // spec 0053 phase 5c-9: the licences of one package type, as the server's Licences (spec 0034)
  const [type, setType] = useState('')
  const [shown, setShown] = useState('')
  // each read kept with its type: another type's rows or failure, still held while the next is read,
  // are none (Loading meanwhile, the import card unmounted), so a change or an import never meets
  // another type's rows or ETags
  const list = useLoad(() => client.get<{ licenses: License[] }>(typedPath(`${api}/licenses`, shown))
    .then((r) => ({ type: shown, licenses: r.data.licenses, error: undefined as unknown }), (error) => ({ type: shown, licenses: undefined, error })),
  [api, shown])
  const keys = useLoad(() => client.get<{ names: NameKeys[] }>(typedPath(`${api}/license-keys`, shown))
    .then((r) => ({ type: shown, names: r.data.names, error: undefined as unknown }), (error) => ({ type: shown, names: undefined, error })),
  [api, shown])
  const lr = list.data?.type === shown ? list.data : undefined
  const kr = keys.data?.type === shown ? keys.data : undefined
  const choice = (
    <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); setOpen(''); setShown(type.trim()) }}>
      <Field label="Package type" hint="empty: DuckDB extensions, the default"><input className="field font-mono" placeholder="duckdb_extension" value={type}
        onChange={(e) => setType(e.target.value)} /></Field>
      <Button type="submit">Show</Button>
    </form>
  )
  const title = (
    <PageTitle title="Licences">
      <span className="pb-1 text-ink-muted">What extensions read from this tenant: imported here, or the server's (relayed from an upstream, or brought by a bundle); a licence imported here wins in its entry while it counts. kista issues none.</span>
    </PageTitle>
  )
  if (!lr) return <>{title}{choice}<Loading /></>
  if (lr.error !== undefined || !lr.licenses) return <>{title}{choice}<ErrorBox error={lr.error} /></>
  const ls = lr.licenses
  const nks = kr?.names
  const selected = ls.find((l) => licenseKey(l) === open)
  return (
    <>
      {title}
      {choice}
      <Card title={shown ? <>Licences of <Mono>{shown}</Mono></> : 'Licences'} actions={<Button onClick={list.reload}>Refresh</Button>}>
        {ls.length === 0 ? <Empty>No licences.</Empty> : (
          <Table
            rows={ls}
            rowKey={licenseKey}
            columns={[
              ['Extension', (l) => (
                <button type="button" className="font-mono font-medium text-brand-strong underline-offset-2 hover:underline" aria-expanded={open === licenseKey(l)}
                  onClick={() => setOpen(open === licenseKey(l) ? '' : licenseKey(l))}>{l.name}</button>
              )],
              ['Plan', (l) => l.plan],
              ['Holder', (l) => l.holder || <Mono>{l.holder_id}</Mono>],
              ['Source', (l) => (l.level === 'server' ? <><Badge>server</Badge> upstream <Mono>{l.upstream ?? ''}</Mono></> : 'import')],
              ['Visibility', (l) => <Badge>{l.visibility}</Badge>],
              ['Expires', (l) => (
                <span className="text-[13px]">{when(l.expires_at)}{expiry(l) && <div className="text-warning">{expiry(l)}</div>}</span>
              )],
              ['Status', (l) => (
                <span className="flex flex-wrap items-center gap-2"><Badge>{l.status}</Badge>
                  {nks && !declared(nks, l) && <span className="text-[13px] text-warning">no live build of its entry declares its key</span>}</span>
              )],
              ['Entry', (l) => <Mono>{l.entry}</Mono>],
            ]}
          />
        )}
      </Card>
      {selected && <LicenseView key={licenseKey(selected)} l={selected} onChanged={() => { list.reload() }} onRemoved={() => { setOpen(''); list.reload() }} />}
      <Import client={client} api={api} type={shown} licenses={ls} keys={nks} keysLoading={!kr} keysError={kr?.error}
        onImported={(key) => { setOpen(key); list.reload(); keys.reload() }} onStale={() => { list.reload(); keys.reload() }} />
      <Keys names={nks} loading={!kr} error={kr?.error} reload={keys.reload} />
    </>
  )
}

/** A licence's claims and limits, and what an administrator changes. */
function LicenseView({ l, onChanged, onRemoved }: { l: License; onChanged: () => void; onRemoved: () => void }) {
  const { client, api } = useTenant()
  const srcs = useHome()?.reads?.sources // a removed entry named "<name> (removed)" (spec 0053 phase 5c-1)
  const [pending, setPending] = useState<'public' | 'private' | 'remove' | null>(null)
  const { busy, failure, act } = useAction('The licence', onChanged)
  const run = async () => {
    const p = pending!
    setPending(null)
    if (p === 'remove') {
      if (await act(() => client.del(licensePath(api, l), { ifMatch: l.etag }))) onRemoved()
      return
    }
    if (await act(() => client.post(licensePath(api, l, p), { ifMatch: l.etag }))) onChanged()
  }
  const versions = l.versions ? [l.versions.min && `from ${l.versions.min}`, l.versions.below && `below ${l.versions.below}`].filter(Boolean).join(', ') : ''
  const facts: [string, React.ReactNode][] = [
    ['Licence', <Mono>{l.id}</Mono>],
    ['Issuer', <Mono>{l.issuer}</Mono>],
    ['Holder', <>{l.holder ? `${l.holder} · ` : ''}<Mono>{l.holder_id}</Mono></>],
    ['Plan', l.plan],
    ['Versions', versions || 'every version'],
    ['Issued', when(l.issued_at)],
    ['Expires', when(l.expires_at)],
    ['Grace until', when(l.grace_until)],
    ['Signed by', <Mono>{l.key}</Mono>],
    ['Entry', <><Mono>{sourceName(l.entry, srcs)}</Mono>: the catalogue entry it belongs to; a channel serves it where it serves {l.name} from this entry</>],
    // spec 0053 phase 5b-6: the upstream is the server's, its page a server administrator's
    ['Source', l.level === 'server'
      ? <>the server's, from upstream <Mono>{l.upstream ?? ''}</Mono>{removedEntry(l.entry) && ' (removed)'} (its relay, or a bundle)</>
      : 'imported'],
  ]
  const server = l.level === 'server'
  return (
    <Card title={<span className="font-mono">{l.name}</span>} actions={server ? undefined : (
      <>
        <Button tone="outline" disabled={busy} onClick={() => setPending(l.visibility === 'public' ? 'private' : 'public')}>Make {l.visibility === 'public' ? 'private' : 'public'}</Button>
        <Button tone="danger-outline" disabled={busy} onClick={() => setPending('remove')}>Remove…</Button>
      </>
    )}>
      <div className="flex flex-col gap-4">
        <dl className="m-0 grid grid-cols-[10rem_1fr] gap-x-4 gap-y-2">
          {facts.map(([k, v]) => (
            <div key={k} className="contents"><dt className="text-ink-muted">{k}</dt><dd className="m-0 min-w-0 break-words">{v}</dd></div>
          ))}
        </dl>
        {(l.limits ?? []).length > 0 ? (
          <Table rows={l.limits!} rowKey={(x) => x.name} columns={[
            ['Limit', (x) => <Mono>{x.name}</Mono>],
            ['Value', (x) => <Mono>{String(x.value)}</Mono>],
          ]} />
        ) : <Empty>No limits: the extension's defaults apply.</Empty>}
        <Note>The extension enforces the plan and limits, not kista. A build accepts a licence only when its own key block holds the key that signed it. kista serves the licence in a channel only while a live build there declares that key.</Note>
        {server && <Note>A server row: every tenant whose channel serves {l.name} from this entry serves it, unless the tenant's own licence of the entry counts (within its grace, its key live and not refused). A server administrator removes it or makes it public or private; a licence imported into this entry here takes precedence over it in this tenant while it counts.</Note>}
        {l.visibility === 'public' && <Note>Public: anyone who is served a public release of {l.name} here gets this licence, and can copy it.</Note>}
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={pending !== null} title={pending === 'remove' ? `Remove the licence for ${l.name} in ${l.entry}?` : `Make the licence for ${l.name} in ${l.entry} ${pending}?`}
        confirm={pending === 'remove' ? 'Remove' : `Make ${pending}`} danger={pending !== 'private'} onConfirm={run} onClose={() => setPending(null)}>
        <p>{pending === 'remove'
          ? <>Extensions stop getting it at their next load, unless the server holds a licence of this entry, which is then served where it counts.</>
          : pending === 'public'
            ? 'Whoever is served a public release of the extension in a channel gets it too, without a token: anyone who reaches the channel can copy it.'
            : 'Only tokens holding install on the extension get it.'}</p>
      </Confirm>
    </Card>
  )
}

/** The entry an import goes into (spec 0035), from what is listed (the entries whose live keys
 * include the licence's key), what the administrator chose ('' none yet, 'other', or a listed
 * entry) and what they typed: the chosen listed entry; with no choice yet, the only one listed,
 * never one among several; a choice no longer listed is no entry (the administrator chooses again,
 * nothing taken in its place); the typed one when they chose another or none is listed. A typed entry is named by its source's name (upstream:<name>, tenant:<name>), as the
 * licences list shows live entries: otherwise the licence it replaces would not be found and no
 * If-Match sent. bad says why a typed entry is not one ('' none). */
export function importEntry(listed: KeySource[], choice: string, typed: string): { entry: string; bad: string } {
  const names = listed.map(entryOf)
  if (listed.length > 0 && choice !== 'other') {
    return { entry: choice === '' ? preselect(listed) : names.includes(choice) ? choice : '', bad: '' }
  }
  const entry = typed.trim()
  if (entry !== '' && !/^(upstream|tenant):[^:\s]+$/.test(entry)) {
    return { entry: '', bad: 'Name the entry by its source: upstream:<name> or tenant:<name>.' }
  }
  return { entry, bad: '' }
}

/** Import a licence file into a catalogue entry (spec 0035): the entries whose live keys include
 * the file's key are listed, the only one preselected (never one among several); another may be
 * named, and kista refuses it unless its keys verify the licence. The licence stored in that entry is
 * replaced after a confirmation. A refusal reads the list and the keys again. */
export function Import({ client, api, type = '', licenses, keys, keysLoading, keysError, onImported, onStale }: {
  client: Client; api: string; type?: string; licenses: License[]; keys?: NameKeys[]; keysLoading: boolean; keysError?: unknown
  onImported: (key: string) => void; onStale: () => void
}) {
  const file = useRef<HTMLInputElement>(null)
  const legend = useId()
  const [token, setToken] = useState('')
  const [bad, setBad] = useState(false)
  const [choice, setChoice] = useState('') // '' none yet, a listed entry, or 'other'
  const [other, setOther] = useState('')
  const [replacing, setReplacing] = useState(false)
  const { busy, failure, act } = useAction()
  const p = token ? peek(token) : null
  const listed = p ? entriesFor(keys, p.ext, p.kid) : []
  const { entry, bad: badEntry } = importEntry(listed, choice, other)
  const stored = p ? replaced(licenses, p.ext, entry) : undefined
  const over = p ? overridden(licenses, p.ext, entry) : undefined
  const clear = () => {
    setToken('')
    setBad(false)
    setChoice('')
    setOther('')
  }
  const pick = async (f?: File) => {
    clear()
    if (!f) return
    if (f.size > 16384) {
      setBad(true)
      return
    }
    const t = (await f.text()).trim()
    setBad(peek(t) === null)
    setToken(t)
  }
  const send = async () => {
    setReplacing(false)
    const ok = await act(async () => {
      const r = await client.post<License>(importPath(api, entry, type), { raw: { body: new Blob([token]), type: 'application/jwt' }, ifMatch: stored?.etag })
      onImported(licenseKey(r.data))
      return r
    })
    if (ok) {
      clear()
      if (file.current) file.current.value = ''
    } else onStale()
  }
  const otherInput = (labelled: boolean) => (
    <input className="field font-mono" aria-label={labelled ? 'other entry' : undefined} placeholder="upstream:<name> or tenant:<name>" value={other}
      onChange={(e) => { setOther(e.target.value); if (listed.length > 0) setChoice('other') }} />
  )
  const entries = () => {
    if (keysLoading && !keys) return <Loading />
    if (keysError != null && !keys) return <ErrorBox error={keysError} />
    if (listed.length === 0) {
      return (
        <div className="flex flex-col gap-1.5">
          <Note>No entry's live builds declare this licence's key: kista refuses it unless the entry you name declares it.</Note>
          <Field label="Into the entry">{otherInput(false)}</Field>
        </div>
      )
    }
    return (
      <div role="radiogroup" aria-labelledby={legend} className="flex flex-col gap-1.5">
        <span id={legend} className="text-[13px] font-semibold text-ink">Into the entry{listed.length > 1 ? ': several declare its key, choose one' : ''}</span>
        {listed.map((s) => (
          <label key={entryOf(s)} className="flex items-center gap-2 text-[13px]">
            <input type="radio" name="entry" value={entryOf(s)} checked={choice !== 'other' && entry === entryOf(s)}
              onChange={() => setChoice(entryOf(s))} />
            <Mono>{entryOf(s)}</Mono><span className="text-ink-muted">{s.kind}</span>
          </label>
        ))}
        <div className="flex items-center gap-2 text-[13px]">
          <label className="flex items-center gap-2">
            <input type="radio" name="entry" value="other" checked={choice === 'other'} onChange={() => setChoice('other')} />
            <span>another entry</span>
          </label>
          {otherInput(true)}
        </div>
      </div>
    )
  }
  return (
    <Card title={type ? <>Import a licence of <Mono>{type}</Mono></> : 'Import a licence'}>
      <div className="flex flex-col gap-3">
        <Note>For an air-gapped site, or a licence received by other means. It goes into one catalogue entry, a source's builds of its extension: it must be in force and verify against a key that a live build of that entry declares (Licence keys, below).</Note>
        <input ref={file} aria-label="licence file" type="file" onChange={(e) => pick(e.target.files?.[0])} />
        {bad && <ErrorBox error="This file is no licence." />}
        {p && !bad && (
          <>
            <p className="m-0">For <Mono>{p.ext}</Mono>{p.plan ? `, plan ${p.plan}` : ''}{p.holder ? `, held by ${p.holder}` : ''}{p.exp ? `, until ${when(new Date(p.exp * 1000).toISOString())}` : ''}.</p>
            {entries()}
            {badEntry && <p className="m-0 text-[13px] text-warning">{badEntry}</p>}
            {stored && <p className="m-0 text-warning">It replaces the licence stored for {p.ext} in {stored.entry} ({arrival(stored)}).</p>}
            {over && <p className="m-0 text-warning">It takes precedence in this tenant, while it counts, over the server's licence for {p.ext} in {over.entry} ({arrival(over)}), which stays the server's.</p>}
          </>
        )}
        {failure != null && <ErrorBox error={failure} />}
        <div><Button tone="brand" disabled={busy || !p || bad || !entry} onClick={() => (stored ? setReplacing(true) : send())}>{stored ? 'Replace…' : 'Import'}</Button></div>
      </div>
      <Confirm open={replacing} title={`Replace the licence for ${p?.ext ?? ''} in ${entry}?`} confirm="Replace" danger onConfirm={send} onClose={() => setReplacing(false)}>
        <p>The stored licence goes; extensions get this one at their next load. Its visibility stays.</p>
      </Confirm>
    </Card>
  )
}

/** The licence keys of the tenant's live builds, by name, with the entries each is live for (spec
 * 0021, 0035). */
function Keys({ names, loading, error, reload }: { names?: NameKeys[]; loading: boolean; error?: unknown; reload: () => void }) {
  const rows = (names ?? []).flatMap((n) => n.keys.map((k) => ({ name: n.name, ...k })))
  return (
    <Card title="Licence keys" actions={<Button onClick={reload}>Refresh</Button>}>
      <div className="flex flex-col gap-3">
        <Note>The keys licences verify against: those declared in the key blocks of live builds, recorded when a trusted source brought the build (the tenant's own source, or a repository upstream). Each is listed with the entries it is live for: an import into one of them accepts it. A key live for several entries is declared by several sources.</Note>
        {loading && !names ? <Loading /> : error ? <ErrorBox error={error} /> : rows.length === 0 ? <Empty>No live build declares a licence key.</Empty> : (
          <Table rows={rows} rowKey={(r) => `${r.name}|${r.kid}`} columns={[
            ['Extension', (r) => <Mono>{r.name}</Mono>],
            ['Key', (r) => <Mono>{r.kid}</Mono>],
            ['Entries', (r) => <span className="text-[13px]">{sourcesLine(r.sources)}</span>],
          ]} />
        )}
      </div>
    </Card>
  )
}
