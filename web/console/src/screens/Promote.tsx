import { useState } from 'react'
import { Button, Confirm, ErrorBox, Field, Mono, Note } from '../components/ui'
import { type Perms, useLoad, useTenant } from '../lib/context'
import { useAction } from '../lib/action'
import { type Client, seg } from '../lib/http'
import { placeBody } from './Catalogue'
import type { Release } from './types'

// Promotion (spec 0008): releasing, in another signed channel, a version that is already in this
// one, signed with that channel's key: promote on the name in the target, publish in the source.

export interface Promoting {
  target: string
  version: string
  /** private: only callers granted install (promotion never makes a private build public) */
  narrow: boolean
  /** leave the target's current version as it is */
  notCurrent: boolean
}

/** The request body for POST …/channels/{target}/extensions/{ext}/releases/promote. */
export function promoteBody(from: string, p: Promoting) {
  const out: Record<string, unknown> = { from_channel: from, version: p.version }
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
 * channels of the same package type where the caller may promote the name. */
export function promoteTargets(channels: ChannelRow[], from: string, packageType: string | undefined, may: (c: string) => boolean) {
  return channels.filter((c) => c.name !== from && c.kind === 'signed' && (c.package_type ?? '') === (packageType ?? '') && may(c.name)).map((c) => c.name)
}

/** The distinct versions of releases, newest first (the API answers oldest first). */
export function activeVersions(rs: Pick<Release, 'version'>[]) {
  const out: string[] = []
  for (const r of [...rs].reverse()) if (!out.includes(r.version)) out.push(r.version)
  return out
}

/** Every active release of ext in channel: the API's pages followed to the end. */
export async function allActive(client: Client, api: string, channel: string, ext: string) {
  const out: Release[] = []
  let cursor = ''
  for (;;) {
    const q = new URLSearchParams({ state: 'active', limit: '500' })
    if (cursor) q.set('cursor', cursor)
    const r = await client.get<{ releases: Release[]; next?: string }>(`${api}/channels/${seg(channel)}/extensions/${seg(ext)}/releases?${q}`)
    out.push(...r.data.releases)
    if (!r.data.next || r.data.next === cursor) return out
    cursor = r.data.next
  }
}

/** Whether a promotion of ext from channel can be offered: publish on the name here (the API answers
 * 404 without it) and promote somewhere. */
export function mayPromoteFrom(perms: Perms, channel: string, ext: string) {
  return perms.mayPromoteAny && perms.mayPublish(channel, ext)
}

/** A "Promote…" button and its dialog, on an extension's page in a channel. Nothing is read unless
 * the caller may promote from here. */
export function PromoteButton({ channel, ext }: { channel: string; ext: string }) {
  const { perms } = useTenant()
  if (!mayPromoteFrom(perms, channel, ext)) return null
  return <Promote channel={channel} ext={ext} />
}

function Promote({ channel, ext }: { channel: string; ext: string }) {
  const { client, api, perms } = useTenant()
  const chans = useLoad(() => client.get<{ channels: ChannelRow[] }>(`${api}/channels`), [api])
  const active = useLoad(() => allActive(client, api, channel, ext), [api, channel, ext])
  const all = chans.data?.data.channels ?? []
  const here = all.find((c) => c.name === channel)
  const targets = promoteTargets(all, channel, here?.package_type, (c) => perms.mayPromote(c, ext))
  const versions = activeVersions(active.data ?? [])
  const [open, setOpen] = useState(false)
  const [p, setP] = useState<Promoting>({ target: '', version: '', narrow: false, notCurrent: false })
  const [done, setDone] = useState('')
  const { busy, failure, act } = useAction('The promotion')
  if (chans.error || active.error) return <ErrorBox error={chans.error ?? active.error} />
  if (here?.kind !== 'signed' || targets.length === 0 || versions.length === 0) return null
  const submit = (q: Promoting) => {
    setOpen(false)
    act(async () => {
      setDone(await promote(client, api, ext, channel, q))
    })
  }
  return (
    <>
      <span className="flex items-center gap-2">
        {done && <span className="text-[13px] text-ink-muted" role="status">{done}</span>}
        <Button disabled={busy} onClick={() => {
          setDone('')
          setP({ target: targets[0], version: versions[0], narrow: false, notCurrent: false })
          setOpen(true)
        }}>Promote…</Button>
      </span>
      {failure != null && <ErrorBox error={failure} />}
      <PromoteDialog open={open} ext={ext} from={channel} targets={targets} versions={versions} p={p} setP={setP} onSubmit={submit}
        onClose={() => setOpen(false)} />
    </>
  )
}

/** Promotes a version of ext from a channel (spec 0008's route), answering what happened in words. */
export async function promote(client: Client, api: string, ext: string, from: string, q: Promoting) {
  const status = (await client.post(`${api}/channels/${seg(q.target)}/extensions/${seg(ext)}/releases/promote`, { body: promoteBody(from, q) })).status
  return status === 200 ? `${q.version} is in ${q.target} already` : `${q.version} promoted to ${q.target}`
}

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
      <p>Every active release of the version that <Mono>{from}</Mono> serves is released in the target, every platform and slot,
        signed with its key: all or none.</p>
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
      <Note>The visibility stays the source's unless private is asked: promotion never makes a private build public. The target must serve
        each build's DuckDB version.</Note>
    </Confirm>
  )
}

/** The sources of a name's releases in a channel, the newest release's first (the API answers oldest
 * first): what a placement there names, the channel's source of the name first. */
export function releaseSources(rs: Pick<Release, 'source' | 'selected'>[]) {
  const out: string[] = []
  for (const r of [...rs].reverse().sort((a, b) => Number(b.selected !== false) - Number(a.selected !== false))) {
    if (r.source && !r.source.endsWith('(removed)') && !out.includes(r.source)) out.push(r.source)
  }
  return out
}

/** A "Place…" button and its dialog on an extension's page in a signed channel (spec 0053 phase 4c):
 * a holder of promote on the name places a version from the catalogue, the manual rule. A channel
 * administrator places any version; anyone else, a version live in the channel's previous channel of
 * the order, as that channel serves it (kista decides, and answers 404 for anything else). */
export function PlaceButton({ channel, ext }: { channel: string; ext: string }) {
  const { perms } = useTenant()
  if (!perms.mayPromote(channel, ext)) return null
  return <Place channel={channel} ext={ext} />
}

function Place({ channel, ext }: { channel: string; ext: string }) {
  const { client, api, perms } = useTenant()
  const chans = useLoad(() => client.get<{ channels: ChannelRow[] }>(`${api}/channels`), [api])
  const rels = useLoad(async () => (await client.get<{ releases: Release[] }>(`${api}/channels/${seg(channel)}/extensions/${seg(ext)}/releases?limit=500`)).data.releases,
    [api, channel, ext])
  const [open, setOpen] = useState(false)
  const [p, setP] = useState({ source: '', version: '', narrow: false, notCurrent: false })
  const [done, setDone] = useState('')
  const { busy, failure, act } = useAction('The placement')
  if (chans.data?.data.channels.find((c) => c.name === channel)?.kind !== 'signed') return null
  const sources = releaseSources(rels.data ?? [])
  const admin = perms.channelAdmin(channel)
  const ready = p.source.trim() !== '' && p.version.trim() !== ''
  const submit = () => {
    if (!ready) return
    setOpen(false)
    const q = { ...p, source: p.source.trim(), version: p.version.trim() }
    act(async () => {
      const body = placeBody(q.source, { channel, version: q.version, narrow: q.narrow, notCurrent: q.notCurrent, early: false })
      const status = (await client.post(`${api}/channels/${seg(channel)}/extensions/${seg(ext)}/releases/place`, { body })).status
      setDone(status === 200 ? `${q.version} is placed already` : `${q.version} placed`)
    })
  }
  return (
    <>
      <span className="flex items-center gap-2">
        {done && <span className="text-[13px] text-ink-muted" role="status">{done}</span>}
        <Button disabled={busy} onClick={() => {
          setDone('')
          setP({ source: sources[0] ?? '', version: '', narrow: false, notCurrent: false })
          setOpen(true)
        }}>Place…</Button>
      </span>
      {failure != null && <ErrorBox error={failure} />}
      <Confirm open={open} title={`Place ${ext} in ${channel}`} confirm="Place" disabled={!ready} onConfirm={submit} onClose={() => setOpen(false)}>
        <p>Every build of the version from the source that <Mono>{channel}</Mono> serves is released there, signed with its key, all or none. A
          placement by hand is the name's manual rule where it has none.</p>
        <Field label="Source" hint="tenant, upstream:<name> or publisher:<name>">
          <input className="field font-mono" list={`place-sources-${channel}`} value={p.source} onChange={(e) => setP({ ...p, source: e.target.value })} />
        </Field>
        <datalist id={`place-sources-${channel}`}>{sources.map((s) => <option key={s} value={s} />)}</datalist>
        <Field label="Version">
          <input className="field font-mono" value={p.version} data-autofocus onChange={(e) => setP({ ...p, version: e.target.value })}
            onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); submit() } }} />
        </Field>
        <label className="flex items-center gap-2 text-[13px]">
          <input type="checkbox" checked={p.narrow} onChange={(e) => setP({ ...p, narrow: e.target.checked })} /> private: only callers granted install
        </label>
        <label className="flex items-center gap-2 text-[13px]">
          <input type="checkbox" checked={p.notCurrent} onChange={(e) => setP({ ...p, notCurrent: e.target.checked })} /> not current: leave the current version as it is
        </label>
        <Note>{admin
          ? 'As the channel’s administrator you place any checked version of the catalogue.'
          : 'You place a version live in the channel’s previous channel of the order, as that channel serves it (its visibility there); anything else is not found.'}</Note>
      </Confirm>
    </>
  )
}
