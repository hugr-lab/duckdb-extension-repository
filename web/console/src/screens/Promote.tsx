import { useState } from 'react'
import { Button, Confirm, ErrorBox, Field, Mono, Note } from '../components/ui'
import { useLoad, useTenant } from '../lib/context'
import { useHome } from '../lib/home'
import { useAction } from '../lib/action'
import { ApiError, type Client, seg } from '../lib/http'
import { type OrderEdge, previousOf } from '../lib/order'
import { isRemoved } from '../lib/sources'
import type { Release } from './types'

// Promote… (spec 0053 phase 4d: a placement by hand, the promotion route gone): placing, in another
// signed channel, a version this one serves, from this channel's source of the name, signed with that
// channel's key: promote on the name in the target. A holder of promote alone places only what the
// target's previous channel in the order (spec 0043) serves, kista checks it; a channel administrator
// of the target places any version of the catalogue.

export interface Promoting {
  target: string
  version: string
  /** the source the version is placed from: what this channel serves it from */
  source: string
  /** private: only callers granted install (a placement never makes a private build public) */
  narrow: boolean
  /** leave the target's current version as it is */
  notCurrent: boolean
}

/** The request body for POST …/channels/{target}/extensions/{ext}/releases/place. */
export function promoteBody(p: Promoting) {
  const out: Record<string, unknown> = { source: p.source, version: p.version }
  if (p.narrow) out.visibility = 'private'
  if (p.notCurrent) out.current = false
  return out
}

interface ChannelRow {
  name: string
  kind: string
  package_type?: string
}

/** The channels a version of ext may be promoted to from channel: the tenant's other signed
 * channels of the same package type where the caller may place the name (promote), and either
 * administers (any version) or whose previous channel in the order is this one (what this channel
 * serves). order null: the caller may not read the order (no auditor, no channel administrator),
 * every channel where it holds promote is offered, and the API decides. */
export function promoteTargets(channels: ChannelRow[], from: string, packageType: string | undefined, may: (c: string) => boolean,
  admin: (c: string) => boolean, order: OrderEdge[] | null) {
  return channels.filter((c) => c.name !== from && c.kind === 'signed' && (c.package_type ?? '') === (packageType ?? '') && may(c.name) &&
    (order === null || admin(c.name) || previousOf(order, c.name) === from)).map((c) => c.name)
}

/** The distinct versions of releases, newest first (the API answers oldest first). */
export function liveVersions(rs: Pick<Release, 'version'>[]) {
  const out: string[] = []
  for (const r of [...rs].reverse()) if (!out.includes(r.version)) out.push(r.version)
  return out
}

type Served = Pick<Release, 'version' | 'source'> & { selected?: boolean }

/** The source a version of ext is placed from: the one this channel serves it from, as its newest
 * live release of the version selected by the channel's rule says, else its newest release of the
 * version, else the newest release's ('' for none). */
export function sourceOf(rs: Served[], version: string) {
  const newest = [...rs].reverse()
  const pick = (xs: Served[]) => xs.find((r) => r.selected) ?? xs[0]
  return (pick(newest.filter((r) => r.version === version)) ?? pick(newest))?.source ?? ''
}

/** Every release of ext in channel in a state: the API's pages followed to the end. */
async function allIn(client: Client, api: string, channel: string, ext: string, state: string) {
  const out: Release[] = []
  let cursor = ''
  for (;;) {
    const q = new URLSearchParams({ state, limit: '500' })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ releases: Release[]; next?: string }>(`${api}/channels/${seg(channel)}/extensions/${seg(ext)}/releases?${q}`)
    out.push(...r.data.releases)
    if (!r.data.next || r.data.next === cursor) return out
    cursor = r.data.next
  }
}

/** Every live release of ext in channel, oldest first: the active and the deprecated (still served),
 * a read of each (the API filters one state). */
export async function allLive(client: Client, api: string, channel: string, ext: string) {
  const [active, deprecated] = await Promise.all(['active', 'deprecated'].map((s) => allIn(client, api, channel, ext, s)))
  const at = (r: Release) => Date.parse(r.created_at) || 0
  return [...active, ...deprecated].sort((a, b) => at(a) - at(b) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
}

/** The channels' order of a package type (spec 0043; '' the default), null when the caller may not
 * read it: only auditors and channel administrators do, anyone else is refused. */
export async function readOrder(client: Client, api: string, packageType = ''): Promise<OrderEdge[] | null> {
  const q = packageType ? `?${new URLSearchParams({ type: packageType })}` : ''
  try {
    return (await client.get<{ order: OrderEdge[] }>(`${api}/channel-order${q}`)).data.order
  } catch (e) {
    if (e instanceof ApiError && [401, 403, 404].includes(e.status)) return null
    throw e
  }
}

/** A "Promote…" button and its dialog, on an extension's page in a channel. Nothing is read unless
 * the caller may promote somewhere (spec 0053 phase 4d: the place route takes nothing in the channel
 * it places from). */
export function PromoteButton({ channel, ext }: { channel: string; ext: string }) {
  const { perms } = useTenant()
  if (!perms.mayPromoteAny) return null
  return <Promote channel={channel} ext={ext} />
}

function Promote({ channel, ext }: { channel: string; ext: string }) {
  const { client, api, perms } = useTenant()
  // the channels, then the order of this channel's package type (where it is a signed one)
  const chans = useLoad(async () => {
    const channels = (await client.get<{ channels: ChannelRow[] }>(`${api}/channels`)).data.channels
    const here = channels.find((c) => c.name === channel)
    return { channels, order: here?.kind === 'signed' ? await readOrder(client, api, here.package_type) : null }
  }, [api, channel])
  const active = useLoad(() => allLive(client, api, channel, ext), [api, channel, ext])
  const all = chans.data?.channels ?? []
  const here = all.find((c) => c.name === channel)
  const targets = promoteTargets(all, channel, here?.package_type, (c) => perms.mayPromote(c, ext), (c) => perms.channelAdmin(c),
    chans.data?.order ?? null)
  // a removed source's releases (a rule that replaced it serves them until its source places) are
  // promoted by no one: a removed source brings no new release (spec 0053 phase 5b-5); told by its
  // form, or by the sources list where the caller reads it (lib/sources, isRemoved), and nothing is
  // offered while that list is unknown (being read, or failed: the coordinator's post-PR review); a
  // caller who reads no home leaves it to the API
  const home = useHome()
  const srcs = home ? home.reads?.sources : null
  const placeable = (active.data ?? []).filter((r) => !r.source || isRemoved(r.source, srcs) === false)
  const versions = liveVersions(placeable)
  const [open, setOpen] = useState(false)
  const [p, setP] = useState<Promoting>({ target: '', version: '', source: '', narrow: false, notCurrent: false })
  const [done, setDone] = useState('')
  const { busy, failure, act } = useAction('The promotion')
  if (chans.error || active.error) return <ErrorBox error={chans.error ?? active.error} />
  if (here?.kind !== 'signed' || targets.length === 0 || (active.data ?? []).length === 0 || srcs === undefined) return null
  if (versions.length === 0) {
    return (
      <Button disabled title="this channel serves a removed source's releases of it: they are promoted from nowhere; promote once the rule's source has placed its own">
        Promote…
      </Button>
    )
  }
  const submit = (q: Promoting) => {
    setOpen(false)
    act(async () => {
      setDone(await promote(client, api, ext, channel, { ...q, source: sourceOf(placeable, q.version) }))
    })
  }
  return (
    <>
      <span className="flex items-center gap-2">
        {done && <span className="text-[13px] text-ink-muted" role="status">{done}</span>}
        <Button disabled={busy} onClick={() => {
          setDone('')
          setP({ target: targets[0], version: versions[0], source: '', narrow: false, notCurrent: false })
          setOpen(true)
        }}>Promote…</Button>
      </span>
      {failure != null && <ErrorBox error={failure} />}
      <PromoteDialog open={open} ext={ext} from={channel} targets={targets} versions={versions} p={p} setP={setP} onSubmit={submit}
        onClose={() => setOpen(false)} />
    </>
  )
}

/** Places a version of ext in the target from its source (the place route), answering what happened
 * in words; from is the channel it is promoted from. A 404 is what a holder of promote alone learns
 * of a placement it may not make, worded. */
export async function promote(client: Client, api: string, ext: string, from: string, q: Promoting) {
  let status: number
  try {
    status = (await client.post(`${api}/channels/${seg(q.target)}/extensions/${seg(ext)}/releases/place`, { body: promoteBody(q) })).status
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) throw new Error(notPlaced(ext, from, q))
    throw e
  }
  return status === 200 ? `${q.version} is in ${q.target} already` : `${q.version} promoted to ${q.target}`
}

/** A refused placement's words (spec 0053 phase 4d: the place route answers 404). */
export const notPlaced = (ext: string, from: string, q: Pick<Promoting, 'target' | 'version' | 'source'>) =>
  `${q.target} places only what its previous channel in the order serves: ${from} is not its previous channel, or does not serve ` +
  `${ext} ${q.version} from ${q.source}; or you hold no promote on ${ext} in ${q.target}.`

/** The promotion dialog (K4's): the target, the version, private and not current; from is the source
 * channel. The pipeline (spec 0043) opens it with its source and version filled in. */
export function PromoteDialog({ open, ext, from, targets, versions, p, setP, onSubmit, onClose }: {
  open: boolean; ext: string; from: string; targets: string[]; versions: string[]; p: Promoting; setP: (p: Promoting) => void
  onSubmit: (p: Promoting) => void; onClose: () => void
}) {
  const ready = p.target !== '' && p.version.trim() !== ''
  const submit = () => ready && onSubmit({ ...p, version: p.version.trim() })
  return (
    <Confirm open={open} title={`Promote ${ext} from ${from}`} confirm="Promote" disabled={!ready} onConfirm={submit} onClose={onClose}>
      <p>Every build of the version from the source that <Mono>{from}</Mono> serves the name from is released in the target, every
        platform and slot the target serves, signed with its key: all or none.</p>
      <Field label="To channel">
        <select className="field" value={p.target} onChange={(e) => setP({ ...p, target: e.target.value })}>
          {targets.map((c) => <option key={c}>{c}</option>)}
        </select>
      </Field>
      <Field label="Version">
        <input className="field font-mono" list={`promote-versions-${from}`} value={p.version} data-autofocus
          onChange={(e) => setP({ ...p, version: e.target.value })}
          onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); submit() } }} />
      </Field>
      <datalist id={`promote-versions-${from}`}>{versions.map((v) => <option key={v} value={v} />)}</datalist>
      <label className="flex items-center gap-2 text-[13px]">
        <input type="checkbox" checked={p.narrow} onChange={(e) => setP({ ...p, narrow: e.target.checked })} /> private: only callers granted install
      </label>
      <label className="flex items-center gap-2 text-[13px]">
        <input type="checkbox" checked={p.notCurrent} onChange={(e) => setP({ ...p, notCurrent: e.target.checked })} /> not current: leave the target's
        current version as it is
      </label>
      <Note>A holder of promote alone places only what the target's previous channel in the order serves, as private there as it is
        there; a channel administrator of the target places any version. A placement never makes a private build public.</Note>
    </Confirm>
  )
}
