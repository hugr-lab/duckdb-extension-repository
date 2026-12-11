import { useEffect, useRef, useState } from 'react'
import { Button, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Pager, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { usePaged } from '../lib/context'
import { type Client, seg, sourceSeg } from '../lib/http'
import { maxTakeBackReason, type TakeBackRow, utf8Bytes, versionSeg } from './Catalogue'

// The server's Take-backs (spec 0053 phase 5c-8): every source's take-backs, a version's rows as one
// line; a server administrator takes back a version of any source (one that has not arrived yet too)
// and lifts any. A take-back is server-wide: only the server lifts it (spec 0053 phase 5b-1).

/** The list's filter: a source in any of its forms, and an extension's whole name; '' for any. */
export interface TakeBackFilter {
  source: string
  name: string
}

/** A page of every source's take-back rows (GET /api/v1/catalogue/take-backs), narrowed by the filter. */
export function serverTakeBacksPath(f: TakeBackFilter, cursor: string, limit: number) {
  const q = new URLSearchParams()
  if (f.source) q.set('source', f.source)
  if (f.name) q.set('name', f.name)
  q.set('limit', String(limit))
  if (cursor) q.set('cursor', cursor)
  return `/catalogue/take-backs?${q}`
}

/** A version taken back: its rows (one per build of it and the version's own, so no later build of it
 * arrives) as one; who took it back, why and when, the latest take-back's. */
export interface TakenVersion {
  source: string
  /** omitted for the default type */
  package_type?: string
  name: string
  version: string
  /** its builds' rows (a platform and a body each); none when no build of it was in the catalogue */
  builds: TakeBackRow[]
  reason: string
  by?: string
  taken_at: string
}

/** A page's rows as versions, in the page's order: a version's rows make one line. Keyed in a Map by
 * source, type, name and version (the users' names, never an object's own member). */
export function takenVersions(rows: TakeBackRow[]): TakenVersion[] {
  const out = new Map<string, TakenVersion>()
  for (const r of rows) {
    const key = [r.source, r.package_type ?? '', r.name, r.version].join('\n')
    let v = out.get(key)
    if (!v) {
      v = { source: r.source, package_type: r.package_type, name: r.name, version: r.version, builds: [], reason: r.reason, by: r.by, taken_at: r.taken_at }
      out.set(key, v)
    } else if (Date.parse(r.taken_at) > Date.parse(v.taken_at)) {
      v.reason = r.reason
      v.by = r.by
      v.taken_at = r.taken_at
    }
    if (r.platform !== '' || r.body_hash !== '') v.builds.push(r)
  }
  return [...out.values()]
}

/** What a server administrator takes back: a version of a source, of a type ('' for the default). */
export interface TakeBackForm {
  source: string
  name: string
  version: string
  type: string
  reason: string
}

/** The route of a take-back of any source's version (POST, the server's). */
export function serverTakeBackPath(t: Pick<TakeBackForm, 'source' | 'name' | 'version' | 'type'>) {
  const q = t.type ? `?${new URLSearchParams({ type: t.type })}` : ''
  return `/catalogue/${sourceSeg(t.source)}/extensions/${seg(t.name)}/versions/${versionSeg(t.version)}/take-back${q}`
}

/** The route lifting a version's take-back (DELETE, every row of the version). */
export function liftPath(v: Pick<TakenVersion, 'source' | 'package_type' | 'name' | 'version'>) {
  const q = new URLSearchParams({ source: v.source, name: v.name, version: v.version })
  if (v.package_type) q.set('type', v.package_type)
  return `/catalogue/take-backs?${q}`
}

/** A take-back's answer. */
export interface TakeBackAnswer {
  source: string
  /** omitted for the default type */
  package_type?: string
  name: string
  version: string
  reason: string
  rows: TakeBackRow[]
  /** the builds it marked */
  builds: string[]
  already: boolean
}

/** A lift's answer. */
export interface LiftAnswer {
  source: string
  /** omitted for the default type */
  package_type?: string
  name: string
  version: string
  lifted: TakeBackRow[]
  /** the builds whose mark it cleared */
  builds: string[]
}

const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

/** A version as a line names it: its name and version, its type when not the default, its source. */
const versionOf = (a: { name: string; version: string; package_type?: string; source: string }) =>
  `${a.name} ${a.version}${a.package_type ? ` (${a.package_type})` : ''} of ${a.source}`

/** What a take-back did, in a line. */
export function takenText(a: TakeBackAnswer) {
  const what = versionOf(a)
  if (!a.already) {
    return a.builds.length === 0 ? `${what} taken back: no build of it is in the catalogue, and none arrives.`
      : `${what} taken back: ${count(a.builds.length, 'build')} served and placed nowhere.`
  }
  return a.rows.length > 0 ? `${what} was taken back already: taken back again, with this reason.`
    : `${what} was taken back already, with this reason: nothing changed.`
}

/** What a lift did, in a line. */
export function liftedText(a: LiftAnswer) {
  return `The take-back of ${versionOf(a)} is lifted: ${count(a.builds.length, 'build')} served again.`
}

/** What else a lift does, by the source's form (store.Tx.LiftTakeBack): a live source's rules and
 * follows place the builds where they never did; an upstream fetches the version again, a tenant may
 * publish it again; a removed upstream, or a deleted tenant, places and brings nothing. */
export function liftArrives(source: string) {
  if (source.startsWith('upstream-id:')) return 'The upstream is removed: no rule or follow places its builds, and nothing of it arrives again.'
  const place = 'The rules and follows taking the source place its builds where they never did'
  if (source.startsWith('upstream:')) {
    return `${place}, and the upstream fetches the version again at its next run (a bundle-mode upstream: from its next bundle; a paused one: once resumed).`
  }
  return `${place}, and the tenant may publish the version again (a deleted tenant's source places and brings nothing).`
}

const none: TakeBackFilter = { source: '', name: '' }

export function TakeBacks({ client }: { client: Client }) {
  const [typed, setTyped] = useState<TakeBackFilter>(none)
  const [shown, setShown] = useState<TakeBackFilter>(none)
  const list = usePaged<TakeBackRow>(async (cursor, limit) => {
    const r = await client.get<{ take_backs: TakeBackRow[]; next?: string }>(serverTakeBacksPath(shown, cursor, limit))
    return { items: r.data.take_backs ?? [], next: r.data.next }
  }, [shown.source, shown.name])
  const versions = takenVersions(list.items)
  // a page a lift emptied (the last line of a later page): the page before it
  const emptied = !!list.data && list.items.length === 0 && list.page > 0
  useEffect(() => {
    if (emptied) list.prev()
  }, [emptied]) // eslint-disable-line react-hooks/exhaustive-deps
  const { busy, failure, act } = useAction()
  // the take-back's dialog keeps what was typed when the server refuses it, the refusal shown there
  const taker = useAction()
  const [said, setSaid] = useState('')
  const status = useRef<HTMLParagraphElement>(null)
  const [lifting, setLifting] = useState<TakenVersion | null>(null)
  const [taking, setTaking] = useState<TakeBackForm | null>(null)
  const lift = async () => {
    const v = lifting!
    setLifting(null)
    setSaid('')
    let a: LiftAnswer | undefined
    if (await act(async () => { a = (await client.del<LiftAnswer>(liftPath(v))).data })) {
      setSaid(liftedText(a!))
      status.current?.focus() // the line it was on goes
    }
    list.reload()
  }
  // the take-back in flight: Cancel (and Escape) abort it, the dialog keeping what was typed
  const inFlight = useRef<AbortController | null>(null)
  const take = async () => {
    const t = taking!
    const form = { source: t.source.trim(), name: t.name.trim(), version: t.version.trim(), type: t.type.trim() }
    setSaid('')
    let a: TakeBackAnswer | undefined
    const ctl = new AbortController()
    inFlight.current = ctl
    const ok = await taker.act(async () => {
      try {
        a = (await client.post<TakeBackAnswer>(serverTakeBackPath(form), { body: { reason: t.reason.trim() }, signal: ctl.signal })).data
      } catch (e) {
        if (!ctl.signal.aborted) throw e
        list.reload() // a take-back the server received before the abort stands: the list shows it
        throw new Error('The request was cancelled. If the server received it already, the version is taken back: the list shows it.')
      }
    })
    inFlight.current = null
    if (!ok) return
    setTaking(null)
    setSaid(takenText(a!))
    list.reload()
  }
  const open = () => {
    taker.setFailure(null)
    setTaking({ source: shown.source, name: shown.name, version: '', type: '', reason: '' })
  }
  const set = (k: keyof TakeBackForm) => (e: React.ChangeEvent<HTMLInputElement>) => setTaking((t) => t && { ...t, [k]: e.target.value })
  const reasonBytes = utf8Bytes(taking?.reason.trim() ?? '')
  const ready = !!taking && !!taking.source.trim() && !!taking.name.trim() && !!taking.version.trim() && reasonBytes > 0 && reasonBytes <= maxTakeBackReason
  const nothing = shown.source && shown.name ? 'No take-backs of that source and extension.' : shown.source ? 'No take-backs of that source.'
    : shown.name ? 'No take-backs of that extension.' : 'Nothing is taken back.'
  return (
    <>
      <PageTitle title="Take-backs">
        <span className="pb-1 text-ink-muted">Versions taken out of the catalogue, of any source: served and placed nowhere in every tenant, and no build of
          them arrives again, until lifted here.</span>
        <span className="ml-auto"><Button tone="danger-outline" disabled={busy} onClick={open}>Take back…</Button></span>
      </PageTitle>
      <p ref={status} tabIndex={-1} role="status" className="m-0 text-[13px] text-ink-muted outline-none">{said}</p>
      <form className="flex flex-wrap items-end gap-3" onSubmit={(e) => { e.preventDefault(); setShown({ source: typed.source.trim(), name: typed.name.trim() }) }}>
        <Field label="Source" hint="tenant:<tenant>, upstream:<name> or a removed upstream's upstream-id:<id>; empty: every source">
          <input className="field font-mono" value={typed.source} onChange={(e) => setTyped({ ...typed, source: e.target.value })} />
        </Field>
        <Field label="Extension" hint="its whole name; empty: every name">
          <input className="field font-mono" value={typed.name} onChange={(e) => setTyped({ ...typed, name: e.target.value })} />
        </Field>
        <Button type="submit">Show</Button>
      </form>
      {failure != null && <ErrorBox error={failure} />}
      {/* loading with nothing to show (a page a lift emptied, while the one before it is read): never the empty text */}
      {list.error ? <ErrorBox error={list.error} /> : (list.loading && versions.length === 0) || emptied ? <Loading /> : versions.length === 0
        ? <Empty>{nothing}</Empty> : (
          <Table
            rows={versions}
            rowKey={(v) => [v.source, v.package_type ?? '', v.name, v.version].join('\n')}
            columns={[
              ['Extension', (v) => <><Mono>{v.name}</Mono>{v.package_type && <div className="text-[13px] text-ink-muted">{v.package_type}</div>}</>],
              ['Version', (v) => <Mono>{v.version}</Mono>],
              ['Source', (v) => <Mono>{v.source}</Mono>],
              ['Builds', (v) => (v.builds.length === 0 ? <span className="text-[13px] text-ink-muted">none: the version&rsquo;s row keeps them out</span> : (
                <span className="text-[13px]">{count(v.builds.length, 'build')}: <Mono>{[...new Set(v.builds.map((b) => b.platform))].join(' ')}</Mono></span>
              ))],
              ['Reason', (v) => <bdi>{v.reason}</bdi>],
              ['Taken back', (v) => <span className="text-[13px]">{when(v.taken_at)}{v.by && <span className="text-ink-muted"> by <Mono>{v.by}</Mono></span>}</span>],
              ['', (v) => (
                <span role="group" aria-label={`${v.source} ${v.name} ${v.version}${v.package_type ? ` ${v.package_type}` : ''} actions`}>
                  <Button tone="outline" disabled={busy} onClick={() => setLifting(v)}>Lift…</Button>
                </span>
              )],
            ]}
          />
        )}
      <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      <Note>A version is one line: a row per build of it, and the version&rsquo;s own, which keeps any later build of it out (the pages count the rows).
        A tenant&rsquo;s administrators take back their own source&rsquo;s versions on its entry page; only a server administrator lifts a take-back.</Note>
      <Confirm open={lifting !== null} title={lifting ? `Lift the take-back of ${lifting.name} ${lifting.version}?` : ''} confirm="Lift" danger
        onConfirm={lift} onClose={() => setLifting(null)}>
        {lifting && (
          <>
            <p>Of <Mono>{lifting.source}</Mono>{lifting.package_type && <> ({lifting.package_type})</>}. Every row of the version goes: its builds are
              served again wherever their releases are, in every tenant.</p>
            <p>{liftArrives(lifting.source)}</p>
            <p className="text-[13px] text-ink-muted">Every tenant whose channels hold its builds is told.</p>
          </>
        )}
      </Confirm>
      <Confirm open={taking !== null} title="Take back a version" confirm="Take back" danger disabled={taker.busy || !ready} busy={taker.busy}
        onAbort={() => inFlight.current?.abort()} onConfirm={take} onClose={() => setTaking(null)}>
        <p>Every build of the version from the source is served and placed nowhere from now on, in every tenant; its releases stay, never served,
          and no build of it arrives again from the source, for any platform: a fix is a new version. A version that has not arrived yet never
          arrives.</p>
        <p className="text-[13px] text-ink-muted">A version taken back already takes this reason in place of the other. Every tenant holding its builds
          is told, with the reason.</p>
        {taking && (
          <>
            <Field label="Source" hint="tenant:<tenant>, upstream:<name> or a removed upstream's upstream-id:<id>">
              <input className="field font-mono" value={taking.source} onChange={set('source')} data-autofocus />
            </Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Extension"><input className="field font-mono" value={taking.name} onChange={set('name')} /></Field>
              <Field label="Version"><input className="field font-mono" value={taking.version} onChange={set('version')} /></Field>
            </div>
            <Field label="Package type" hint="empty: duckdb_extension"><input className="field font-mono" value={taking.type} onChange={set('type')} /></Field>
            <Field label="Reason" hint={reasonBytes > maxTakeBackReason ? `At most ${maxTakeBackReason} bytes of UTF-8.` : 'Shown with the mark to whoever sees the version.'}>
              <input className="field" value={taking.reason} onChange={set('reason')} />
            </Field>
            {taker.failure != null && <ErrorBox error={taker.failure} />}
          </>
        )}
      </Confirm>
    </>
  )
}
