import { useEffect, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { Badge, Button, Card, Confirm, Empty, ErrorBox, Field, Loading, Mono, Note, PageTitle, Pager, SearchBox, Table, when } from '../components/ui'
import { useAction } from '../lib/action'
import { useKeyedLoad, useLoad, usePaged, useTenant } from '../lib/context'
import { homeSources, useHome } from '../lib/home'
import { ApiError, ownSource, seg, sourceSeg } from '../lib/http'
import { type Cell, type HomeReads, cellOf, followMode, groups } from '../lib/queue'
import { sizeText } from '../lib/size'
import { type CatalogueSource, type Owns, catalogueSources, isRemoved, sourceName } from '../lib/sources'
import { bytesOf } from '../lib/upload'
import { AddBuildButton } from './AddBuild'
import { PromoteButton } from './Promote'
import { Reports } from './Reports'
import { followWords, holdWords, type SourceRow } from './Sources'

// The catalogue (spec 0033; spec 0053: the server's, every tenant reading every source, phase 5b-5):
// every build that arrives, mirrored or published, lands there as a build of its source (an upstream,
// or a tenant's own: tenant:<name>), names side by side; a channel takes from it by its rules, and its
// administrators place versions by hand. A taken-back
// version (spec 0053 phase 5b-1) is served and placed nowhere, shown with its reason for every
// source: the tenant's administrators take back a version of its own source here; only a server
// administrator lifts a take-back.

export interface CatalogueEntry {
  source: string
  name: string
  versions: string[] // newest first
  rules: Record<string, string> // the channels whose rule takes the source, with its mode
  /** the versions with a taken-back build (spec 0053 phase 5b-1), newest first */
  withdrawn?: string[]
  /** the entry's metadata (spec 0036): a line of plain text, and an icon by its hash */
  summary?: string
  icon?: EntryIconRef
  /** its links (absolute https URLs) and its licence text (spec 0050) */
  docs?: string
  homepage?: string
  repository?: string
  license?: string
}

/** The bounds a metadata write is checked against, as the API answers them with an entry's
 * metadata (spec 0050: the server's metadata settings; the console holds none). */
export interface MetaLimits {
  summary_max: number // code points
  license_max: number // code points
  url_max: number // bytes
  icon_max_size: number // bytes
  icon_min_side: number // pixels
  icon_max_side: number
}

/** An entry's metadata as GET …/meta answers it (specs 0036 and 0050): the members a write
 * replaces, null for none, and the bounds it is checked against. An older kista answers no limits. */
export interface MetaAnswer {
  summary: string | null
  icon: EntryIconRef | null
  docs?: string | null
  homepage?: string | null
  repository?: string | null
  license?: string | null
  limits?: MetaLimits
}

/** The links of an entry's metadata, with the words the console shows them under. */
export const metaLinks = [['docs', 'Docs'], ['homepage', 'Homepage'], ['repository', 'Repository']] as const

/** An entry's text metadata as the Edit dialog holds it: '' for none. */
export interface MetaText {
  summary: string
  docs: string
  homepage: string
  repository: string
  license: string
}

/** An entry's icon as the API answers it (spec 0036). */
export interface EntryIconRef {
  sha256: string
  width: number
  height: number
}

/** The one type an icon is shown as: a fixed allow-list, never the response's header (spec 0036). */
const iconTypes = ['image/png'] as const

/** An icon's bytes as an image the page shows, of a type from the allow-list whatever the bytes
 * came with: shown from a blob: URL, the console's API calls carrying a Bearer token <img src>
 * cannot send. */
export function iconBlob(b: Blob): Blob {
  return new Blob([b], { type: iconTypes[0] })
}

/** Bytes as standard base64. */
export function base64Of(bytes: Uint8Array): string {
  let bin = ''
  for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(bin)
}

/** What an Edit sends for the icon: a new file's bytes, the stored one kept, or none. */
export type IconChoice = { file: Uint8Array } | { keep: string } | null

/** The body of a metadata write (PUT …/meta): the whole metadata, since the route replaces it. So
 * every text member is sent (null for none), and the icon not changed is sent back by its hash: a
 * summary-only edit uploads nothing and clears nothing. */
export function metaBody(text: MetaText, icon: IconChoice) {
  const t = (v: string) => (v.trim() === '' ? null : v.trim())
  let i: unknown = null
  if (icon && 'file' in icon) i = { content_type: iconTypes[0], data: base64Of(icon.file) }
  else if (icon) i = { sha256: icon.keep }
  return { summary: t(text.summary), icon: i, docs: t(text.docs), homepage: t(text.homepage), repository: t(text.repository), license: t(text.license) }
}

/** A link of an entry's metadata as the console shows it: the address a click opens and its host
 * in ASCII form (an internationalised name as its xn-- labels), with its port when it names one,
 * both from one parse, so the host shown is the host opened. Null for anything that is not an
 * absolute https URL without credentials: the server refuses those, and the console never renders
 * one as a link. It is lenient on purpose: it shows what a browser would open of whatever is
 * stored; linkProblem is the server's rule for what may be written. */
export function linkOf(value: string | undefined): { href: string; host: string } | null {
  if (!value) return null
  let u: URL
  try {
    u = new URL(value)
  } catch {
    return null
  }
  if (u.protocol !== 'https:' || u.username !== '' || u.password !== '' || u.hostname === '') return null
  return { href: u.href, host: u.host }
}

/** Whether a source is not the reading tenant's own (spec 0053 phase 5b-5: every tenant reads every
 * source, and writes its own only): another tenant's source, a deleted one's too, or an upstream, a
 * removed one's too (phase 5b-6: the server's, written by a server administrator). own: its own
 * sources' labels (the home's reads.own). Any live source is taken: followed, ruled, placed and
 * licensed. */
export function anotherTenant(source: string, own: string[]) {
  return !own.includes(source)
}

/** Whether the console offers to edit an entry's metadata: the tenant's administrators, on an entry
 * of its own sources (the API decides anyway: another tenant's is refused there, 403). */
export function mayEditMeta(e: Pick<CatalogueEntry, 'source'> | undefined, tenantAdmin: boolean, own: string[]) {
  return !!e && tenantAdmin && !anotherTenant(e.source, own)
}

/** An entry's summary as the server counts it: code points. */
export const codePoints = (s: string) => [...s.trim().normalize('NFC')].length

// The server's rule for a link (release.CheckURL), mirrored so that the dialog says before the
// request what the API would refuse; internal/release/testdata/links.json holds both to one table.
const linkBytes = /[^A-Za-z0-9\-._~:/?#[\]@!$&'()*+,;=%]/ // RFC 3986's characters, nothing else
const linkHost = /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$/
const numericLabel = /^([0-9]+|0[xX][0-9A-Fa-f]*)$/ // a last label a browser reads as a number
const octet = '(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])'
const dottedQuad = new RegExp(`^${octet}(\\.${octet}){3}$`)
const badEscape = /%(?![0-9A-Fa-f]{2})/

/** Whether a link is one the server takes: https://, RFC 3986's ASCII, no credentials, a host that
 * is a DNS name or an IPv4 address of four decimal parts, a port up to 65535, whole escapes. */
function serverTakes(v: string): boolean {
  if (!v.startsWith('https://') || linkBytes.test(v)) return false
  const rest = v.slice('https://'.length)
  const end = rest.search(/[/?#]/)
  const authority = end < 0 ? rest : rest.slice(0, end)
  const after = end < 0 ? '' : rest.slice(end)
  if (authority.includes('@')) return false
  let host = authority
  const colon = authority.lastIndexOf(':')
  if (colon >= 0 && !authority.endsWith(']')) {
    const port = authority.slice(colon + 1)
    if (!/^[0-9]{1,5}$/.test(port) || Number(port) > 65535) return false
    host = authority.slice(0, colon)
  }
  if (!linkHost.test(host)) return false
  if (numericLabel.test(host.slice(host.lastIndexOf('.') + 1)) && !dottedQuad.test(host)) return false
  // the path and the fragment are read for escapes (the query is not), as the server's parser does
  const hash = after.indexOf('#')
  const query = after.indexOf('?')
  const path = after.slice(0, query >= 0 && (hash < 0 || query < hash) ? query : hash >= 0 ? hash : after.length)
  const fragment = hash >= 0 ? after.slice(hash + 1) : ''
  return !badEscape.test(path) && !badEscape.test(fragment)
}

/** Why the Edit dialog does not send a link, or '' when it may: the server's rule, checked here to
 * say so before the request (the API decides anyway). */
export function linkProblem(value: string, limits: MetaLimits): string {
  const v = value.trim()
  if (v === '') return ''
  if (new TextEncoder().encode(v).length > limits.url_max) return `At most ${limits.url_max} bytes.`
  if (!serverTakes(v)) return 'An absolute https:// URL without credentials, in ASCII; its host a DNS name.'
  return ''
}

export interface CatalogueBuild {
  id: string
  platform: string
  slot: string
  abi: string
  duckdb_version?: string
  c_api?: string
  body_hash: string
  visibility: string
  origin: string
  checked: boolean
  created_at: string
  /** withdrawn: taken back (spec 0053 phase 5b-1) */
  state: 'available' | 'withdrawn'
  withdrawn_at?: string
  /** a taken-back build's reason, from its take-back's row: shown with the mark to every reader, the
   * actor never (spec 0053 phase 5b-1) */
  withdrawn_reason?: string
  placed?: { channel: string; state: string }[]
}

/** A take-back's row (spec 0053 phase 5b-1): one per build of the version, and the version's own
 * (platform and body_hash empty), so no later build of it arrives. The tenant reads its own source's
 * rows, with who took them back (its own principal's name; a server administrator's or the CLI's
 * reads "server", as the API masks it); only a server administrator lifts them. */
export interface TakeBackRow {
  id: string
  source: string
  /** omitted for the default type (spec 0034) */
  package_type?: string
  name: string
  version: string
  platform: string
  body_hash: string
  by?: string
  reason: string
  taken_at: string
}

interface CatalogueVersion {
  version: string
  builds: CatalogueBuild[]
}

type VersionState = 'taken back' | 'available'

/** A version's state in an entry: taken back (served and placed nowhere), or available. */
export function versionState(e: Pick<CatalogueEntry, 'withdrawn'>, v: string): VersionState {
  return e.withdrawn?.includes(v) ? 'taken back' : 'available'
}

/** A version's state from its builds, as the entry's list would give it. */
export function buildsState(builds: Pick<CatalogueBuild, 'state'>[]): VersionState {
  return builds.some((b) => b.state === 'withdrawn') ? 'taken back' : 'available'
}

/** A taken-back version's mark from its builds (spec 0053 phase 5b-1): when, and the reason the
 * build answers carry for every source; null when no build of it is taken back. */
export function takenBackMark(builds: Pick<CatalogueBuild, 'state' | 'withdrawn_at' | 'withdrawn_reason'>[]) {
  const b = builds.find((x) => x.state === 'withdrawn')
  return b ? { at: b.withdrawn_at, reason: b.withdrawn_reason ?? '' } : null
}

/** Orders versions as the server does (store.CompareVersions): digit runs as numbers ("1.9" before
 * "1.10"), the rest bytewise, a shorter rest first. */
export function compareVersions(a: string, b: string): number {
  const digit = (c: string) => c >= '0' && c <= '9'
  const numbers = (x: string, y: string) => {
    x = x.replace(/^0+(?=.)/, '')
    y = y.replace(/^0+(?=.)/, '')
    if (x.length !== y.length) return x.length < y.length ? -1 : 1
    return x < y ? -1 : x > y ? 1 : 0
  }
  let i = 0
  let j = 0
  while (i < a.length && j < b.length) {
    if (digit(a[i]) && digit(b[j])) {
      let ei = i
      let ej = j
      while (ei < a.length && digit(a[ei])) ei++
      while (ej < b.length && digit(b[ej])) ej++
      const c = numbers(a.slice(i, ei), b.slice(j, ej))
      if (c !== 0) return c
      i = ei
      j = ej
      continue
    }
    if (a[i] !== b[j]) return a[i] < b[j] ? -1 : 1
    i++
    j++
  }
  if (a.length - i !== b.length - j) return a.length - i < b.length - j ? -1 : 1
  return a < b ? -1 : a > b ? 1 : 0
}

/** A reason's length as the server counts it: bytes of UTF-8. */
export const utf8Bytes = (s: string) => new TextEncoder().encode(s).length

/** A take-back's reason is at most this many bytes of UTF-8 (the API's grammar, store.MaxTakeBackReason). */
export const maxTakeBackReason = 400

/** Whether a build is offered for a purge (spec 0053 phase 5b-1): no release holds it, a once-released
 * or taken-back one included. */
export function purgeable(b: Pick<CatalogueBuild, 'placed'>) {
  return (b.placed ?? []).length === 0
}

/** A rule's mode as words (auto, manual or follow); a follow's rule under a manual follow (follow:
 * the follow's mode, spec 0053) says so. */
export function modeWords(mode?: string, follow?: string) {
  if (mode === 'follow' && follow === 'manual') return 'follow (manual)'
  return mode ?? ''
}

export interface Placing {
  channel: string
  version: string
  narrow: boolean
  notCurrent: boolean
}

/** A version as a path segment: its "+" (spec 0008's grammar allows it) as is, since the API refuses
 * an escaped path. */
export const versionSeg = (v: string) => seg(v).replace(/%2B/gi, '+')

/** The body of a placement by hand (POST …/releases/place). */
export function placeBody(source: string, p: Placing) {
  const out: Record<string, unknown> = { source, version: p.version }
  if (p.narrow) out.visibility = 'private'
  if (p.notCurrent) out.current = false
  return out
}

const chipTone: Record<VersionState, string> = {
  available: 'bg-surface-soft text-ink',
  'taken back': 'bg-danger-soft text-danger',
}

const shownVersions = 8

/** An entry's versions, newest first, each with its state. */
function Versions({ e }: { e: CatalogueEntry }) {
  const more = e.versions.length - shownVersions
  return (
    <span className="flex flex-wrap gap-1">
      {e.versions.slice(0, shownVersions).map((v) => {
        const s = versionState(e, v)
        return (
          <span key={v} className={`chip ${chipTone[s]}`}>
            <Mono>{v}</Mono>{s !== 'available' && <>&nbsp;{s}</>}
          </span>
        )
      })}
      {more > 0 && <span className="chip bg-surface-soft text-ink-muted">+{more} older</span>}
    </span>
  )
}

/** The channels whose rule takes an entry's source for its name, with the rule's mode (a follow's
 * rule as its follow's, from the home's reads when there are). */
function Rules({ rules, source }: { rules: Record<string, string>; source: string }) {
  const reads = useHome()?.reads
  const chs = Object.keys(rules).sort()
  if (chs.length === 0) return <span className="text-ink-muted">no channel</span>
  const follow = (c: string) => {
    const ch = reads?.channels.find((x) => x.name === c)
    return ch ? followMode(ch, source) : undefined
  }
  return (
    <span className="flex flex-wrap gap-1">
      {chs.map((c) => <span key={c} className="chip border border-line text-ink"><Mono>{c}</Mono>&nbsp;· {modeWords(rules[c], follow(c))}</span>)}
    </span>
  )
}

/** An entry's path in the API: …/catalogue/{source}/extensions/{name}. */
export const entryPath = (api: string, source: string, name: string) => `${api}/catalogue/${sourceSeg(source)}/extensions/${seg(name)}`

/** An entry's icon at a size: fetched with the console's client (the token), shown from a blob: URL
 * of the allow-listed type; a box of the size while there is none. No cache, no batching. */
export function EntryIcon({ path, icon, size }: { path: string; icon?: EntryIconRef; size: number }) {
  const { client } = useTenant()
  const [url, setUrl] = useState('')
  const sha = icon?.sha256 ?? ''
  useEffect(() => {
    setUrl('')
    if (!sha) return
    let gone = false
    let made = ''
    client.blob(`${path}/icon`).then((b) => {
      if (gone) return
      made = URL.createObjectURL(iconBlob(b))
      setUrl(made)
    }).catch(() => {}) // an icon that cannot be read is not shown
    return () => {
      gone = true
      if (made) URL.revokeObjectURL(made)
    }
  }, [client, path, sha])
  const box = { width: size, height: size }
  if (!url) return <span aria-hidden className="inline-block shrink-0 rounded bg-surface-soft" style={box} />
  return <img src={url} alt="" width={size} height={size} className="shrink-0 rounded" style={box} />
}

/** An entry's summary: plain text, never markup or a link, its direction isolated. */
export function EntrySummary({ summary }: { summary?: string }) {
  if (!summary) return null
  // isolated: a right-to-left summary does not reorder the text around it
  return <bdi className="text-[13px] text-ink-muted">{summary}</bdi>
}

/** An entry's links and licence text (spec 0050), on its page: each link opens in a new tab with
 * rel="noopener noreferrer" (its name says whose it is and that it opens a tab) and shows its host
 * in ASCII form; the licence text is plain text. A value that is no https link is not rendered. A
 * long host or text wraps instead of widening the page. */
export function EntryLinks({ entry, name, source }: {
  entry: Pick<CatalogueEntry, 'docs' | 'homepage' | 'repository' | 'license'>
  name: string
  source: string
}) {
  const links = metaLinks.map(([key, label]) => ({ label, link: linkOf(entry[key]) })).filter((l) => l.link !== null)
  if (links.length === 0 && !entry.license) return null
  return (
    <p className="m-0 flex min-w-0 flex-wrap items-baseline gap-x-4 gap-y-1 text-[13px]">
      {links.map(({ label, link }) => (
        <span key={label} className="min-w-0 max-w-full">
          <a href={link!.href} target="_blank" rel="noopener noreferrer" aria-label={`${label} of ${name} from ${source} (opens in a new tab)`}>{label}</a>
          {' '}<span className="break-all font-mono text-ink-muted">{link!.host}</span>
        </span>
      ))}
      {entry.license && (
        <span className="min-w-0 max-w-full text-ink-muted">Licence text: <bdi className="text-ink [overflow-wrap:anywhere]">{entry.license}</bdi></span>
      )}
    </p>
  )
}

const noText: MetaText = { summary: '', docs: '', homepage: '', repository: '', license: '' }

/** Editing an entry's metadata (spec 0036; spec 0050: its links and licence text): the summary, the
 * links, the licence text, a PNG file for the icon, or clearing it.
 *
 * The dialog starts from the entry's metadata as the API answers it when it opens (meta: GET
 * …/meta), not from the page's copy, so it does not undo what someone else wrote since the page was
 * read; the bounds come with the same answer (limits: the console holds none). Until it is read
 * nothing is typed or saved. The write replaces the whole metadata, so every member is sent, the
 * icon not changed by the hash of that read.
 *
 * A write the API refuses keeps the dialog open with what was typed and says why. On a 409 (the
 * icon changed meanwhile) the metadata is read again (onRead), so the same Save can go through. */
export function MetaDialog(props: {
  open: boolean
  name: string
  meta?: MetaAnswer
  /** the read of the metadata failed */
  error?: unknown
  /** sends the write: answers null when it went through, else its failure */
  onSave: (body: ReturnType<typeof metaBody>) => Promise<unknown>
  /** reads the metadata again */
  onRead?: () => void
  onClose: () => void
}) {
  const { meta } = props
  const limits = meta?.limits
  const [text, setText] = useState<MetaText>(noText)
  const [file, setFile] = useState<File | null>(null)
  const [clear, setClear] = useState(false)
  const [failure, setFailure] = useState<unknown>(null)
  const [opened, setOpened] = useState(false)
  const [seeded, setSeeded] = useState(false)
  const [saving, setSaving] = useState(false)
  if (props.open !== opened) {
    // each opening starts afresh
    setOpened(props.open)
    setSeeded(false)
    setText(noText)
    setFile(null)
    setClear(false)
    setFailure(null)
  }
  if (props.open && opened && meta && !seeded) {
    // once per opening: a later read (after a 409) refreshes the icon's hash, not what was typed
    setSeeded(true)
    setText({ summary: meta.summary ?? '', docs: meta.docs ?? '', homepage: meta.homepage ?? '', repository: meta.repository ?? '',
      license: meta.license ?? '' })
  }
  const set = (key: keyof MetaText) => (e: { target: { value: string } }) => setText((t) => ({ ...t, [key]: e.target.value }))
  const long = !!limits && codePoints(text.summary) > limits.summary_max
  const longLicence = !!limits && codePoints(text.license) > limits.license_max
  const problems = Object.fromEntries(metaLinks.map(([key]) => [key, limits ? linkProblem(text[key], limits) : ''])) as Record<string, string>
  const ready = seeded && !!limits
  const invalid = !ready || saving || long || longLicence || metaLinks.some(([key]) => problems[key] !== '')
  const save = async () => {
    if (!limits || !meta) return
    let icon: IconChoice = null
    if (file) {
      if (file.size > limits.icon_max_size) {
        setFailure(new Error(`The icon is at most ${sizeText(limits.icon_max_size)}.`))
        return
      }
      icon = { file: new Uint8Array(await bytesOf(file)) }
    } else if (!clear && meta.icon) icon = { keep: meta.icon.sha256 }
    setSaving(true)
    setFailure(null)
    const refused = await props.onSave(metaBody(text, icon))
    setSaving(false)
    if (refused == null) return
    if (refused instanceof ApiError && refused.status === 409) {
      setFailure(new Error("The entry's metadata changed meanwhile: it was read again. Check what you typed and save again."))
      props.onRead?.()
    } else setFailure(refused)
  }
  return (
    <Confirm open={props.open} title={`Edit ${props.name}`} confirm="Save" disabled={invalid} onConfirm={() => void save()} onClose={props.onClose}>
      {props.error != null && <ErrorBox error={props.error} />}
      {meta && !limits && <Note>This kista does not answer the metadata's bounds: the console is newer than its server. Edit with kista admin catalogue meta.</Note>}
      {failure != null && <ErrorBox error={failure} />}
      <Field label="Summary" hint={limits && long ? `At most ${limits.summary_max} characters.` : 'One line of plain text; empty for none.'}>
        <input className="field" value={text.summary} onChange={set('summary')} disabled={!ready} data-autofocus />
      </Field>
      {metaLinks.map(([key, label]) => (
        <Field key={key} label={label} hint={problems[key] || undefined}>
          <input className="field" type="url" inputMode="url" placeholder="https://" value={text[key]} onChange={set(key)} disabled={!ready} />
        </Field>
      ))}
      <Field label="Licence text" hint={limits && longLicence ? `At most ${limits.license_max} characters.` : 'Plain text, as Apache-2.0; empty for none.'}>
        <input className="field" value={text.license} onChange={set('license')} disabled={!ready} />
      </Field>
      <Field label="Icon" hint={limits
        ? `A square PNG, ${limits.icon_min_side} to ${limits.icon_max_side} pixels a side, at most ${sizeText(limits.icon_max_size)}, without text or colour-profile chunks.`
        : 'A square PNG, without text or colour-profile chunks.'}>
        <input className="field" type="file" accept="image/png" disabled={!ready} onChange={(e) => { setFile(e.target.files?.[0] ?? null); setFailure(null) }} />
      </Field>
      {meta?.icon && (
        <label className="flex items-center gap-2 text-[13px]">
          <input type="checkbox" checked={clear && !file} disabled={!!file || !ready} onChange={(e) => setClear(e.target.checked)} /> remove the icon
        </label>
      )}
    </Confirm>
  )
}

/** The sources the source choice offers (spec 0053 phase 5c-9, P46): every source the tenant reads
 * (the sources list, removed ones among them), and any the home's entries name besides. */
export function sourceOptions(reads: Pick<HomeReads, 'entries' | 'sources'>): string[] {
  return [...new Set([...(reads.sources ?? []).map((s) => s.source), ...reads.entries.map((e) => e.source)])].sort()
}

/** Whether a source chosen is read on demand (spec 0053 phase 5c-9, P46): one the home did not read
 * (homeSources: the tenant's own, and those its channels rule or follow). */
export function readOnDemand(source: string, reads: HomeReads | undefined): boolean {
  return !!source && !!reads && !homeSources(reads.own ?? [], reads.channels, reads.sources).includes(source)
}

/** The tenant's home (spec 0041): the catalogue, as the tenant reads it, against the tenant's signed
 * channels of the default type, each cell what the channel's rule does with the entry; filtered by a
 * name prefix and a source. The home reads the sources the tenant has to do with (homeSources; its
 * queue covers those), and the source choice offers every source the tenant reads, one the home did
 * not read read on demand, its rows offering + Rule… (spec 0053 phase 5c-9, P46). The API answers a
 * read whole, so the filters are applied here. */
export function Catalogue() {
  const { client, api, base } = useTenant()
  const home = useHome()
  const [prefix, setPrefix] = useState('')
  const [source, setSource] = useState('')
  const [ruling, setRuling] = useState<{ e: CatalogueEntry; channel: string } | null>(null)
  const reads = home?.reads
  const onDemand = readOnDemand(source, reads)
  // the read of the source chosen, its entries or its failure kept with its source: another's, still
  // held while the next is read, is none (Loading meanwhile)
  const other = useKeyedLoad(onDemand ? source : '', () => (onDemand
    ? client.get<{ entries: CatalogueEntry[] }>(`${api}/catalogue?${new URLSearchParams({ source })}`).then((r) => r.data.entries)
    : Promise.resolve(undefined)), [api])
  const demanded = other.data
  if (!home) return <Empty>The catalogue's matrix is its tenant administrators' page: a channel's rules are on its Sources tab.</Empty>
  const reload = () => {
    home.reload()
    other.reload()
  }
  const all = ((onDemand ? demanded : reads?.entries) ?? []).map((e) => ({ ...e, key: `${e.source} ${e.name}` }))
  const sources = reads ? sourceOptions(reads) : []
  const rows = all.filter((e) => e.name.startsWith(prefix) && (!source || e.source === source))
  const waiting = home.items.length
  const counts = groups.map(([g, title]) => [title, home.items.filter((i) => i.group === g).length] as const).filter(([, n]) => n > 0)
  const error = home.error ?? (onDemand ? other.error : undefined)
  const ready = !!reads && (!onDemand || demanded !== undefined)
  return (
    <>
      <PageTitle title="Catalogue">
        <span className="pb-1 text-ink-muted">The catalogue, as the tenant reads it: the sources it has to do with (its own, and those its channels rule or
          follow), against what each of its channels takes of them. Any other source is read when chosen.</span>
        <span className="ml-auto pb-1"><AddBuildButton onAdded={reload} /></span>
      </PageTitle>
      {waiting > 0 && (
        <Note><Link to={`${base}/decisions`}>{waiting === 1 ? '1 decision waits' : `${waiting} decisions wait`}</Link>:{' '}
          {counts.map(([title, n]) => `${title.toLowerCase()} ${n}`).join(', ')}.</Note>
      )}
      <div role="search" className="flex flex-wrap items-center gap-2">
        <SearchBox label="Find an extension in the catalogue" value={prefix} onChange={setPrefix} />
        <select aria-label="source" className="field py-1 text-[13px]" value={source} onChange={(e) => setSource(e.target.value)}>
          <option value="">The sources the tenant has to do with</option>
          {sources.map((s) => <option key={s} value={s}>{sourceName(s, reads?.sources)}</option>)}
        </select>
        <span className="ml-auto"><Button onClick={reload}>Refresh</Button></span>
      </div>
      {error ? <ErrorBox error={error} /> : !ready || !reads ? <Loading /> : rows.length === 0 ? (
        <Empty>{prefix || source ? 'Nothing matches.' : 'The catalogue is empty.'}</Empty>
      ) : (
        <Matrix rows={rows} reads={reads} onRule={(e, channel) => setRuling({ e, channel })} />
      )}
      <RuleDialog open={ruling !== null} channel={ruling?.channel ?? ''} name={ruling?.e.name ?? ''} source={ruling?.e.source ?? ''}
        entry={ruling?.e} rule={ruling ? reads?.channels.find((c) => c.name === ruling.channel)?.sources.find((s) => s.name === ruling.e.name && s.source) : undefined}
        hold={reads?.channels.find((c) => c.name === ruling?.channel)?.hold} onClose={() => setRuling(null)} onSaved={reload} />
    </>
  )
}

/** The matrix: a row per entry, a column per signed channel of the default type, its header the
 * channel's follows and hold. */
function Matrix({ rows, reads, onRule }: { rows: (CatalogueEntry & { key: string })[]; reads: HomeReads; onRule: (e: CatalogueEntry, channel: string) => void }) {
  const { api, base, perms } = useTenant()
  return (
    <div className="overflow-x-auto rounded-md border border-line">
      <table className="w-full border-collapse">
        <thead className="bg-surface-soft">
          <tr>
            <th className="th pl-4">Extension</th>
            <th className="th">Versions</th>
            {reads.channels.map((c) => (
              <th key={c.name} className="th">
                <span className="flex flex-col gap-0.5">
                  <Link className="font-mono no-underline" to={`${base}/channels/${seg(c.name)}`}>{c.name}</Link>
                  <span className="text-[12px] font-normal normal-case tracking-normal text-ink-muted">
                    {c.follows.length > 0 ? `follows ${c.follows.map(followWords).join(', ')}` : 'follows nothing'} · hold {holdWords(c.hold)}
                  </span>
                </span>
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((e) => (
            <tr key={e.key} className="border-t border-line hover:bg-row">
              <td className="td pl-4">
                <span className="flex items-start gap-2">
                  <EntryIcon path={entryPath(api, e.source, e.name)} icon={e.icon} size={24} />
                  <span className="flex flex-col">
                    <Link className="font-mono font-medium no-underline" to={`${base}/catalogue/${seg(e.name)}`}>{e.name}</Link>
                    <span className="text-[12px]"><Mono>{sourceName(e.source, reads.sources)}</Mono></span>
                    <EntrySummary summary={e.summary} />
                  </span>
                </span>
              </td>
              <td className="td"><Versions e={e} /></td>
              {reads.channels.map((c) => (
                <td key={c.name} className="td">
                  <CellView cell={cellOf(e, c, reads.decisions)} name={e.name} channel={c.name}
                    onRule={!isRemoved(e.source, reads.sources) && perms.channelAdmin(c.name) ? () => onRule(e, c.name) : undefined} />
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/** A channel's cell for an entry: its rule's mode and current version, what waits and when its next
 * placement is, a failed placement; another source's rule; or a rule to add. */
function CellView({ cell, name, channel, onRule }: { cell: Cell; name: string; channel: string; onRule?: () => void }) {
  const button = (label: string, aria: string) => onRule && (
    <button type="button" className="text-[13px] text-brand-strong hover:underline" aria-label={aria} onClick={onRule}>{label}</button>
  )
  const add = button('+ Rule…', `Add a rule for ${name} in ${channel}`)
  const set = button('Set rule…', `Set the rule for ${name} in ${channel}`)
  switch (cell.kind) {
    case 'rule':
      return (
        <span className="flex flex-col items-start gap-0.5">
          <span className="flex items-center gap-1"><Badge>{modeWords(cell.mode, cell.follow)}</Badge>{cell.current && <Mono>{cell.current}</Mono>}</span>
          {cell.waiting && <span className="chip bg-warning-soft text-warning">→ waits&nbsp;<Mono>{cell.waiting}</Mono></span>}
          {cell.waitsUntil && <span className="text-[12px] text-ink-muted">next placement {when(cell.waitsUntil)}</span>}
          {cell.outcome && <span className="max-w-[14rem] truncate text-[12px] text-danger" title={cell.outcome}>failed: {cell.outcome}</span>}
          {set}
        </span>
      )
    case 'other':
      return <span className="flex flex-col items-start gap-0.5"><span className="text-[13px] text-ink-muted">serves it from <Mono>{cell.source}</Mono></span>{set}</span>
  }
  return add ?? <span className="text-ink-muted">·</span>
}

/** A rule for a name in a channel, from a source (spec 0033), set from the catalogue's matrix or
 * the queue: PUT …/sources/{name}. The channel is given, or chosen among channels. */
export function RuleDialog(props: {
  open: boolean
  channel: string
  channels?: string[]
  name: string
  source: string
  mode?: string
  /** the entry, the channel's rule for the name and the channel's hold: what happens next */
  entry?: Pick<CatalogueEntry, 'versions'>
  rule?: Pick<SourceRow, 'source' | 'mode' | 'current' | 'waits_until'>
  hold?: string
  onClose: () => void
  onSaved: () => void
}) {
  const { client, api } = useTenant()
  const [mode, setMode] = useState('manual')
  const [channel, setChannel] = useState('')
  const [opened, setOpened] = useState(false)
  const { busy, failure, act, setFailure } = useAction('The rule')
  if (props.open !== opened) {
    setOpened(props.open)
    if (props.open) {
      const kept = props.rule?.source === props.source && (props.rule.mode === 'auto' || props.rule.mode === 'manual') ? props.rule.mode : undefined
      setMode(props.mode ?? kept ?? 'manual') // a new rule is manual, as the Rules card's (spec 0053 phase 4d)
      setChannel(props.channel || (props.channels?.[0] ?? ''))
      setFailure(null)
    }
  }
  const save = () => {
    if (!channel) return
    act(() => client.put(`${api}/channels/${seg(channel)}/sources/${seg(props.name)}`, { body: { source: props.source, mode } })).then((ok) => {
      if (ok) {
        props.onClose()
        props.onSaved()
      }
    })
  }
  return (
    <Confirm open={props.open} title={`A rule for ${props.name}${props.channel ? ` in ${props.channel}` : ''}`} confirm="Set rule" disabled={busy || !channel}
      onConfirm={save} onClose={props.onClose}>
      <p>The channel serves <Mono>{props.name}</Mono> from <Mono>{props.source}</Mono>: <b>auto</b> takes each new version once the channel's hold (its
        delay) has passed; <b>manual</b> takes the versions placed by hand.</p>
      {!props.channel && (
        <Field label="Channel">
          <select className="field" value={channel} onChange={(e) => setChannel(e.target.value)}>
            {(props.channels ?? []).map((c) => <option key={c}>{c}</option>)}
          </select>
        </Field>
      )}
      <Field label="Mode">
        <select className="field" value={mode} onChange={(e) => setMode(e.target.value)} data-autofocus>
          <option value="auto">auto</option>
          <option value="manual">manual</option>
        </select>
      </Field>
      <p className="text-[13px]" aria-label="what happens"><b>What happens:</b> {whatHappens(mode, props.entry,
        props.rule?.source === props.source ? props.rule.current : undefined, props.hold, mode === props.rule?.mode ? props.rule?.waits_until : undefined)}</p>
      {failure != null && <ErrorBox error={failure} />}
    </Confirm>
  )
}

/** What a rule does next (spec 0041, the queue's rule dialog): under manual, nothing is placed by
 * itself; under auto, the newest version the channel does not have yet is placed at the placement
 * pass's look once the channel's hold has passed (from each build's arrival: spec 0053, the one
 * delay), or when the rule says it places next (waits_until). */
export function whatHappens(mode: string, e: Pick<CatalogueEntry, 'versions'> | undefined, current: string | undefined, hold: string | undefined,
  waitsUntil?: string): string {
  const newest = e?.versions[0]
  const next = newest && (!current || compareVersions(newest, current) > 0) ? newest : ''
  if (mode !== 'auto') {
    return next ? `nothing is placed by itself: ${next} waits for a placement by hand.` : 'nothing is placed by itself; a newer version waits for a placement by hand.'
  }
  if (!next) return `nothing newer than ${current} yet: each new version is placed once the channel's hold has passed.`
  if (waitsUntil) return `${next} is placed at the placement pass's first look after ${when(waitsUntil)}.`
  if (holdWords(hold) === 'none') return `${next} is placed at the placement pass's next look (within a minute).`
  return `${next} is placed at the placement pass's look once the channel's hold, ${holdWords(hold)} after each build's arrival, has passed.`
}

interface ChannelRow {
  name: string
  kind: string
  package_type?: string
}

/** An entry's page (spec 0041): a name with every source of it side by side, each channel's rule for
 * it edited in place, and each source's versions with their builds (placing, taking back,
 * purging), its licence; the name's reports. The route with a source names the same page. */
export function CatalogueNamePage() {
  const { name = '' } = useParams()
  const { client, api, base, perms } = useTenant()
  const home = useHome()
  const entries = useLoad(() => client.get<{ entries: CatalogueEntry[] }>(`${api}/catalogue?${new URLSearchParams({ name })}`), [api, name])
  // the signed channels of the catalogue's type (the default) where the caller may place the name
  const channels = useLoad(() => client.get<{ channels: ChannelRow[] }>(`${api}/channels`), [api])
  const targets = (channels.data?.data.channels ?? []).filter((c) => c.kind === 'signed' && !c.package_type && perms.mayPromote(c.name, name)).map((c) => c.name)
  const list = (entries.data?.data.entries ?? []).filter((e) => e.name === name)
  const meta = list.find((e) => e.icon || e.summary) ?? list[0]
  // the tenant's own sources (what it edits and purges), read with the home's reads; none known for
  // a caller who reads no home (no tenant administrator)
  const owns: Owns = home ? home.reads?.own : null
  // the sources list (which source is removed): the home's, or read here for a caller without one (a
  // channel's administrator, spec 0053 phase 5c-3); undefined while it is read or when it failed
  const listed = useLoad(() => (home ? Promise.resolve(undefined) : catalogueSources(client, api)), [api, !!home])
  const srcs = home ? home.reads?.sources : listed.data
  const reload = () => {
    entries.reload()
    home?.reload()
  }
  // the Reports' reads: again once another source's documents are shown or hidden here
  const [docs, setDocs] = useState(0)
  return (
    <>
      <PageTitle eyebrow={<Link to={`${base}/catalogue`} className="no-underline">Catalogue</Link>}
        title={<span className="flex items-center gap-3">
          {meta ? <EntryIcon path={entryPath(api, meta.source, name)} icon={meta.icon} size={64} /> : <EntryIcon path="" size={64} />}
          <span className="font-mono">{name}</span></span>}>
        {list.length > 1 && <span className="pb-1 text-ink-muted">from {list.length} sources</span>}
      </PageTitle>
      {meta?.summary && <p className="m-0"><EntrySummary summary={meta.summary} /></p>}
      {entries.error != null && <ErrorBox error={entries.error} />}
      {channels.error != null && <ErrorBox error={channels.error} />}
      {listed.error != null && <ErrorBox error={listed.error} />}
      {home?.error != null && <ErrorBox error={home.error} />}
      {home?.reads && list.length > 0 && <RulesCard name={name} entries={list} reads={home.reads} onSaved={reload} />}
      {!entries.data ? (entries.error ? null : <Loading />) : list.length === 0 ? <Empty>No build of it in the catalogue.</Empty> : (
        list.map((e) => (
          <SourceSection key={e.source} entry={e} many={list.length > 1} targets={targets} owns={owns} srcs={srcs} onChanged={reload}
            onDocuments={() => setDocs((n) => n + 1)} />
        ))
      )}
      {list.length > 0 && <Reports ext={name} reread={docs} />}
    </>
  )
}

/** A channel's rule for the name being edited: its source and mode. */
interface Draft {
  source: string
  mode: string
}

/** What a rule's draft changes, per channel: the PUT …/sources/{name} bodies, the unchanged left out. */
export function ruleChanges(rules: Record<string, Pick<SourceRow, 'source' | 'mode'> | undefined>, drafts: Record<string, Draft>) {
  const out: { channel: string; body: { source: string; mode?: string }; from: string; to: string }[] = []
  for (const [channel, d] of Object.entries(drafts).sort()) {
    const r = rules[channel]
    if (!d.source || (r?.source === d.source && (r?.mode ?? '') === d.mode)) continue
    const body: { source: string; mode?: string } = { source: d.source }
    if (d.mode === 'auto' || d.mode === 'manual') body.mode = d.mode
    // a new rule without a mode is manual (spec 0053 phase 4d: every rule has one)
    out.push({ channel, body, from: r?.source ? `${r.source} ${modeWords(r.mode)}` : 'no rule', to: `${d.source} ${modeWords(body.mode ?? r?.mode ?? 'manual')}` })
  }
  return out
}

/** Each channel's rule for a name, edited in place: the changes listed until Save sends one PUT per
 * changed channel. */
function RulesCard({ name, entries, reads, onSaved }: { name: string; entries: CatalogueEntry[]; reads: HomeReads; onSaved: () => void }) {
  const { client, api, perms } = useTenant()
  const [drafts, setDrafts] = useState<Record<string, Draft>>({})
  const [clearing, setClearing] = useState('')
  const { busy, failure, act } = useAction('A rule', onSaved)
  // the name's downloads per channel, over the statistics' default 30 days
  const downloads = useLoad(() => client.get<{ rows: { channel?: string; count: number }[] }>(
    `${api}/stats/downloads?${new URLSearchParams({ extension: name, group: 'channel' })}`), [api, name])
  const count = (c: string) => (downloads.data?.data.rows ?? []).filter((r) => r.channel === c).reduce((n, r) => n + r.count, 0)
  const rules: Record<string, SourceRow | undefined> = {}
  for (const c of reads.channels) rules[c.name] = c.sources.find((s) => s.name === name && s.source)
  const draft = (c: string): Draft => drafts[c] ?? { source: rules[c]?.source ?? '', mode: rules[c]?.mode ?? 'manual' }
  const sources = [...new Set(entries.map((e) => e.source).filter((s) => !isRemoved(s, reads.sources)))].sort()
  const changes = ruleChanges(rules, drafts)
  const save = () => {
    act(async () => {
      for (const ch of changes) await client.put(`${api}/channels/${seg(ch.channel)}/sources/${seg(name)}`, { body: ch.body })
    }).then((ok) => {
      if (ok) setDrafts({})
      onSaved()
    })
  }
  return (
    <Card title="Rules" actions={<Button tone="brand" disabled={busy || changes.length === 0} onClick={save}>Save</Button>}>
      <div className="flex flex-col gap-3">
        <Table rows={reads.channels.map((c) => c.name)} rowKey={(c) => c} columns={[
          ['Channel', (c) => <Mono>{c}</Mono>],
          ['Now', (c) => {
            const r = rules[c]
            if (!r) return <span className="text-ink-muted">no rule</span>
            return (
              <span className="flex flex-wrap items-center gap-1">
                <Mono>{r.source}</Mono><Badge>{modeWords(r.mode, followMode(reads.channels.find((x) => x.name === c)!, r.source))}</Badge>{r.current && <Mono>{r.current}</Mono>}
                {r.waiting && <span className="chip bg-warning-soft text-warning">→ waits&nbsp;<Mono>{r.waiting}</Mono></span>}
              </span>
            )
          }],
          ['Source', (c) => {
            const d = draft(c)
            const choices = [...new Set([...sources, ...(rules[c]?.source ? [rules[c]!.source] : [])])].sort()
            return (
              <select aria-label={`${c} takes it from`} className="field py-1 font-mono text-[13px]" value={d.source} disabled={!perms.channelAdmin(c)}
                onChange={(e) => setDrafts({ ...drafts, [c]: { source: e.target.value, mode: d.mode } })}>
                {!rules[c] && <option value="">no rule</option>}
                {choices.map((s) => <option key={s} value={s} disabled={isRemoved(s, reads.sources)}>{sourceName(s, reads.sources)}</option>)}
              </select>
            )
          }],
          ['Mode', (c) => {
            const d = draft(c)
            return (
              <select aria-label={`${c} rule's mode`} className="field py-1 text-[13px]" value={d.mode} disabled={!perms.channelAdmin(c) || !d.source}
                onChange={(e) => setDrafts({ ...drafts, [c]: { ...d, mode: e.target.value } })}>
                {d.mode !== 'auto' && d.mode !== 'manual' && <option value={d.mode}>{modeWords(d.mode)}</option>}
                <option value="auto">auto</option>
                <option value="manual">manual</option>
              </select>
            )
          }],
          ['Downloads', (c) => (downloads.data ? <span className="text-[13px]">{count(c)}</span> : '')],
          ['', (c) => (
            <span role="group" aria-label={`${c} rule actions`} className="flex flex-wrap gap-1.5">
              <PromoteButton channel={c} ext={name} />
              {rules[c] && perms.channelAdmin(c) && <Button disabled={busy} onClick={() => setClearing(c)}>Clear…</Button>}
            </span>
          )],
        ]} />
        {downloads.data && <span className="text-[12px] text-ink-muted">Downloads: the last 30 days.</span>}
        {downloads.error != null && <p role="alert" className="m-0 text-[12px] text-danger">The downloads could not be read: {errorText(downloads.error)}</p>}
        {changes.length > 0 && (
          <div role="status" aria-label="unsaved changes" className="text-[13px]">
            Not saved yet:
            <ul className="m-0 pl-5">{changes.map((ch) => <li key={ch.channel}><Mono>{ch.channel}</Mono>: {ch.from} → {ch.to}</li>)}</ul>
          </div>
        )}
        {failure != null && <ErrorBox error={failure} />}
      </div>
      <Confirm open={clearing !== ''} title={`Clear the rule for ${name} in ${clearing}?`} confirm="Clear" danger
        onConfirm={() => {
          const c = clearing
          setClearing('')
          act(() => client.del(`${api}/channels/${seg(c)}/sources/${seg(name)}`)).then(() => onSaved())
        }}
        onClose={() => setClearing('')}>
        <p>Nothing serves <Mono>{name}</Mono> in <Mono>{clearing}</Mono> until a rule names a source again: a follow takes it, an
          administrator sets one, or a version placed by hand writes the manual rule.</p>
      </Confirm>
    </Card>
  )
}

/** A source's builds of a name (spec 0053 phase 5b-5: any source's, another tenant's too; phase 5c-1:
 * a removed one's, named "<name> (removed)"): its versions with their builds and where each is placed
 * in the caller's channels (spec 0053 phase 5c-3: a channel's administrator's, its own); placing a version; taking back a version of the tenant's own source (its
 * administrators, spec 0053 phase 5b-1) and its take-backs' rows, each taken-back version of any
 * source with its reason; purging a build no release holds, of the tenant's own source (its
 * administrators, on the tenant's route) or of a removed source (a server administrator, on the
 * server's route: a deleted tenant's builds, a removed upstream's; the coordinator's review); its
 * licence. While the sources list (srcs: the home's, or the page's own read for a caller without a
 * home) is unknown (read, or failed) what a removed source does not take is hidden: Place, the licence
 * panel, the purge of a removed source's build. */
function SourceSection({ entry: e, many, targets, owns, srcs, onChanged, onDocuments }: {
  entry: CatalogueEntry; many: boolean; targets: string[]; owns: Owns; srcs: CatalogueSource[] | undefined; onChanged: () => void
  /** the documents shown in the tenant changed: the page's Reports are read again */
  onDocuments?: () => void
}) {
  const { client, api, perms, tenant } = useTenant()
  const { source, name } = e
  // a removed source brings no new release (spec 0053 phase 5b-5): none of its versions is placed;
  // undefined while the sources list is unknown: what it gates is hidden
  const removed = isRemoved(source, srcs)
  const path = entryPath(api, source, name)
  const versions = useLoad(() => client.get<{ versions: CatalogueVersion[] }>(path), [path])
  // the tenant's own source: its administrators take back, and read its take-backs' rows page by page
  const own = perms.tenantAdmin && source === ownSource(tenant)
  const takeBacks = useTakeBacks(own, name)
  const reload = () => {
    versions.reload()
    takeBacks.reload()
    onChanged()
  }
  const { busy, failure, act } = useAction('The entry', reload)
  const [placing, setPlacing] = useState<string | null>(null)
  const [takingBack, setTakingBack] = useState('')
  const [reason, setReason] = useState('')
  const [purging, setPurging] = useState<{ b: CatalogueBuild; version: string } | null>(null)
  const [editing, setEditing] = useState(false)
  // spec 0050: the Edit dialog starts from the entry's metadata and its bounds as the API answers
  // them when it opens
  const meta = useLoad(() => (editing ? client.get<MetaAnswer>(`${path}/meta`) : Promise.resolve(null)), [path, editing])
  const done = (ok: boolean) => ok && reload()
  const actions = (v: string) => (many ? `${source} ${v} actions` : `${v} actions`)
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="m-0 text-[18px] font-bold leading-[26px]"><Mono>{sourceName(source, srcs)}</Mono></h2>
        <span className="flex items-center gap-2 text-ink-muted">Taken by <Rules rules={e.rules} source={source} /></span>
        {mayEditMeta(e, perms.tenantAdmin, owns ?? []) && <span className="ml-auto"><Button disabled={busy} onClick={() => setEditing(true)}>Edit…</Button></span>}
      </div>
      <EntryLinks entry={e} name={name} source={source} />
      {perms.canAudit && source !== ownSource(tenant) && <DocumentsShown source={source} name={name} onChanged={onDocuments} />}
      {perms.tenantAdmin && <SourceLicence source={source} name={name} />}
      {failure != null && <ErrorBox error={failure} />}
      {versions.error instanceof ApiError && versions.error.status === 404 ? <Empty>No build of it from this source in the catalogue.</Empty>
        : versions.error ? <ErrorBox error={versions.error} /> : !versions.data ? <Loading /> : versions.data.data.versions.length === 0 ? <Empty>No builds.</Empty> : (
        versions.data.data.versions.map((v) => {
          const st = buildsState(v.builds)
          const mark = takenBackMark(v.builds)
          return (
            <Card key={v.version} title={<span className="flex items-center gap-2"><span className="font-mono">{v.version}</span> <Badge>{st}</Badge></span>}
              actions={(
                <span role="group" aria-label={actions(v.version)} className="flex gap-1.5">
                  {st === 'available' && removed === false && targets.length > 0 && <Button disabled={busy} onClick={() => setPlacing(v.version)}>Place…</Button>}
                  {st === 'available' && own && (
                    <Button tone="danger-outline" disabled={busy} onClick={() => { setReason(''); setTakingBack(v.version) }}>Take back…</Button>
                  )}
                </span>
              )}>
              {mark && <TakenBack mark={mark} />}
              <Table
                rows={v.builds}
                rowKey={(b) => b.id}
                columns={[
                  ['Platform', (b) => <Mono>{b.platform}</Mono>],
                  ['Build', (b) => <Mono>{b.abi} {b.duckdb_version ?? (b.c_api ? `C API ${b.c_api}` : '')}</Mono>],
                  ['State', (b) => <BuildState b={b} />],
                  ['Visibility', (b) => <Badge>{b.visibility}</Badge>],
                  ['Placed in', (b) => ((b.placed ?? []).length === 0 ? <span className="text-ink-muted">nowhere</span> : (
                    <span className="flex flex-wrap gap-1">
                      {b.placed!.map((p) => <span key={p.channel} className="chip border border-line text-ink"><Mono>{p.channel}</Mono>&nbsp;{p.state}</span>)}
                    </span>
                  ))],
                  ['Arrived', (b) => <span className="text-[13px] text-ink-muted">{when(b.created_at)}</span>],
                  ['', (b) => (purgeable(b) && (perms.server && removed === true || perms.tenantAdmin && !anotherTenant(source, owns ?? []))
                    ? <Button tone="danger-outline" disabled={busy} onClick={() => setPurging({ b, version: v.version })}>Purge…</Button> : '')],
                ]}
              />
            </Card>
          )
        })
      )}
      {own && <OwnTakeBacks list={takeBacks} />}
      <PlaceDialog open={placing !== null} name={name} source={source} version={placing ?? undefined} channels={targets}
        onClose={() => setPlacing(null)}
        onPlace={(p) => {
          setPlacing(null)
          act(() => client.post(`${api}/channels/${seg(p.channel)}/extensions/${seg(name)}/releases/place`, { body: placeBody(source, p) })).then(done)
        }} />
      <Confirm open={takingBack !== ''} title={`Take back ${name} ${takingBack}?`} confirm="Take back" danger
        disabled={busy || reason.trim() === '' || utf8Bytes(reason.trim()) > maxTakeBackReason}
        onConfirm={() => {
          const v = takingBack
          setTakingBack('')
          act(() => client.post(takeBackPath(api, name, v), { body: { reason: reason.trim() } })).then(done)
        }}
        onClose={() => setTakingBack('')}>
        <p>Every build of the version is served and placed nowhere from now on, in any channel; its releases stay, never served, and no build
          of it is published again, for any platform: a fix is a new version. Every tenant holding it is told, with the reason.</p>
        <p className="text-[13px] text-ink-muted">Only a server administrator lifts a take-back.</p>
        <Field label="Reason" hint={utf8Bytes(reason.trim()) > maxTakeBackReason ? `At most ${maxTakeBackReason} bytes of UTF-8.` : 'Shown with the mark to whoever sees the version.'}>
          <input className="field" value={reason} onChange={(ev) => setReason(ev.target.value)} data-autofocus />
        </Field>
      </Confirm>
      <MetaDialog open={editing} name={name} meta={editing ? meta.data?.data : undefined} error={editing ? meta.error : undefined}
        onClose={() => setEditing(false)} onRead={meta.reload}
        onSave={async (body) => {
          try {
            await client.put(`${path}/meta`, { body })
          } catch (err) {
            return err // the dialog stays open with what was typed
          }
          setEditing(false)
          reload()
          return null
        }} />
      <Confirm open={purging !== null} title="Purge this build?" confirm="Purge" danger
        onConfirm={() => {
          const { b } = purging!
          setPurging(null)
          // a removed source's build: the server's route, a server administrator's (spec 0053 phase 5c-1)
          act(() => client.del(`${removed ? '' : api}/catalogue/builds/${seg(b.id)}`)).then(done)
        }}
        onClose={() => setPurging(null)}>
        <p><Mono>{name} {purging?.version}</Mono> for <Mono>{purging?.b.platform}</Mono>, body <Mono>{purging?.b.body_hash}</Mono></p>
        <p>No release of the tenant's holds it: its body is deleted. The version stays as it was: another body of it is refused, and the same body arriving
          again (published, or fetched by the mirror that brought it) brings it back.</p>
        <p className="text-[13px] text-ink-muted">A release in another tenant's channel holds it? Then it is refused: take the version back, after which a
          server administrator drops its releases{perms.server && <> (<Mono>kista admin catalogue take-back {source} {name} {purging?.version} -reason …</Mono>,
          then <Mono>kista admin catalogue purge {purging?.b.id} -drop-releases</Mono>)</>}.</p>
      </Confirm>
    </div>
  )
}

/** The licence an entry serves of its rows (spec 0053 phase 5b-3: the tenant's own row first, then
 * the server row; the first that counts: valid or in grace, its key among the entry's live keys, which
 * leave out the keys the server refuses); undefined for none, or while the keys are unread. */
export function servedRow<L extends { status: string; key: string }>(rows: L[], kids?: string[]): L | undefined {
  return kids && rows.find((l) => (l.status === 'valid' || l.status === 'grace') && kids.includes(l.key))
}

/** A source's licence for a name (spec 0035: a licence belongs to a catalogue entry), read from the
 * tenant's licences: its own row and the entry's server row (spec 0053 phase 5b-3), the server's
 * marked, and the one it serves. */
export function SourceLicence({ source, name }: { source: string; name: string }) {
  const { client, api } = useTenant()
  const list = useLoad(() => client.get<{ licenses: { name: string; entry: string; plan: string; holder?: string; holder_id: string; expires_at: string;
    status: string; visibility: string; key: string; level: 'tenant' | 'server' }[] }>(`${api}/licenses`), [api])
  // the licence keys the entry's live builds declare (spec 0035): what an import into it accepts; a
  // removed source's keys count for nothing (spec 0053 phase 5b-5): not read, nor while the sources
  // list is unknown, the panel hidden then (the coordinator's review)
  const home = useHome()
  const removed = isRemoved(source, home ? home.reads?.sources : null)
  const keys = useLoad(() => (removed !== false ? Promise.resolve(null)
    : client.get<{ names: { name: string; keys: { kid: string; sources: { builds: number }[] }[] }[] }>(
      `${api}/license-keys/${seg(name)}?${new URLSearchParams({ source })}`)), [api, name, source, removed])
  if (removed === undefined) return null
  if (list.error) return <ErrorBox error={list.error} />
  if (!list.data) return null
  const ls = list.data.data.licenses.filter((l) => l.name === name && l.entry === source)
  const kids = (keys.data?.data.names ?? []).flatMap((n) => n.keys.map((k) => ({ kid: k.kid, builds: k.sources.reduce((x, s) => x + s.builds, 0) })))
  const served = servedRow(ls, keys.data ? kids.map((k) => k.kid) : undefined)
  return (
    <ul className="m-0 list-none p-0 text-[13px]">
      {ls.length === 0 && <li className="text-ink-muted">No licence in this entry.</li>}
      {ls.map((l) => (
        <li key={`${l.entry} ${l.level}`}>Licence{l.level === 'server' && <> <Badge>server</Badge></>}: plan <b>{l.plan}</b> for {l.holder || <Mono>{l.holder_id}</Mono>}, expires {when(l.expires_at)} <Badge>{l.status}</Badge> <Badge>{l.visibility}</Badge>
          {ls.length > 1 && served === l && <> <Badge>served</Badge></>}</li>
      ))}
      {keys.error != null && <li role="alert" className="text-danger">The licence keys could not be read: {errorText(keys.error)}</li>}
      {keys.data && (kids.length === 0 ? <li className="text-ink-muted">Its builds declare no licence key.</li>
        : <li>Licence keys its builds declare: {kids.map((k) => <span key={k.kid} className="mr-2"><Mono>{k.kid}</Mono> ({k.builds} {k.builds === 1 ? 'build' : 'builds'})</span>)}</li>)}
    </ul>
  )
}

/** A tenant's row of an entry's documents (spec 0053 phase 5b-2): the tenant sees them. */
export interface DocumentsRow {
  source: string
  name: string
  package_type?: string
  set_by: string
  set_at: string
}

/** The route of a tenant's row of an entry's documents (spec 0053 phase 5b-2; its GET phase 5c-9). */
export const documentsPath = (api: string, source: string, name: string) => `${api}/documents/${sourceSeg(source)}/extensions/${seg(name)}`

/** Whether a source's documents of a name are shown in this tenant, in words: shown (its row), not
 * shown (null), or not known yet (undefined). */
export function shownWords(tenant: string, row: DocumentsRow | null | undefined): string {
  if (row === undefined) return 'Reading whether its documents are shown here…'
  if (row === null) return `Its documents are not shown in ${tenant}: a tenant sees another source's documents once a server administrator shows them to it.`
  return `Its documents are shown in ${tenant}: set by ${row.set_by}, ${when(row.set_at)}.`
}

/** The words of Show its documents' confirmation: whose documents, to which tenant, and that a later
 * Hide cannot take back what was read. */
export function showWords(tenant: string, source: string, name: string): string {
  return `${tenant}'s members then read ${source}'s documents of ${name}: the server's, and those the source shows to readers. Hiding them `
    + 'later cannot take back what was read meanwhile.'
}

/** Whether a source's documents of a name are shown in this tenant (spec 0053 phase 5c-9, P43), on an
 * entry's page for a source not the tenant's own (whose documents it always sees): its row, GET
 * …/documents/{source}/extensions/{ext} (200 the row, 404 none), read by the tenant's administrators
 * and auditors and a server administrator, kept with its path, so another entry's state is never acted
 * on while this one's is read. A server administrator shows them (Show its documents, after a
 * confirmation: PUT) and hides them (Hide its documents, at once: DELETE); onChanged then (the page's
 * Reports read again). One status says the state, and takes the focus after a change. */
export function DocumentsShown({ source, name, onChanged }: { source: string; name: string; onChanged?: () => void }) {
  const { client, api, perms, tenant } = useTenant()
  const path = documentsPath(api, source, name)
  // the row kept with its path (a 404: none): another entry's state, still held while this one's is read,
  // is never acted on
  const row = useKeyedLoad(path, () => client.get<DocumentsRow>(path).then((r): DocumentsRow | null => r.data, (err) => {
    if (err instanceof ApiError && err.status === 404) return null
    throw err
  }))
  const { busy, failure, act, setFailure } = useAction('The visibility', row.reload)
  const status = useRef<HTMLParagraphElement>(null)
  const [showing, setShowing] = useState(false)
  // a change that went through: the focus goes to the status (the button pressed goes), in an effect,
  // after the dialog's own (a child's effects run first), whose close gives the focus back to the button
  const [moved, setMoved] = useState(0)
  useEffect(() => {
    if (moved > 0) status.current?.focus()
  }, [moved])
  // a refusal is this entry's and this dialog's: forgotten when the dialog closes and when the entry
  // changes (the coordinator's post-PR review)
  const close = () => {
    setShowing(false)
    setFailure(null)
  }
  useEffect(() => {
    setFailure(null)
  }, [path, setFailure])
  const known = row.error === undefined ? row.data : undefined
  // a refused Show whose read again says shown (another's write meanwhile): nothing left to show
  useEffect(() => {
    if (showing && known) {
      close()
      setMoved((n) => n + 1)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [showing, known])
  const change = (show: boolean) => {
    act(() => (show ? client.put(path) : client.del(path))).then((ok) => {
      row.reload()
      if (!ok) return // a refusal is shown where it was asked: the dialog, or the group
      setShowing(false)
      setMoved((n) => n + 1)
      onChanged?.()
    })
  }
  return (
    <div role="group" aria-label={`${source}'s documents`} className="flex flex-col gap-1.5 text-[13px]">
      <div className="flex flex-wrap items-center gap-2">
        <p ref={status} tabIndex={-1} role="status" className="m-0 outline-none">
          {row.error !== undefined ? `Whether its documents are shown here could not be read: ${errorText(row.error)}` : shownWords(tenant, known)}
        </p>
        {perms.server && known !== undefined && (known
          ? <Button tone="outline" disabled={busy} onClick={() => change(false)}>Hide its documents</Button>
          : <Button tone="outline" disabled={busy} onClick={() => { setFailure(null); setShowing(true) }}>Show its documents</Button>)}
      </div>
      {failure != null && !showing && <ErrorBox error={failure} />}
      <Confirm open={showing} title={`Show ${source}'s documents of ${name} in ${tenant}?`} confirm="Show" busy={busy} disabled={busy}
        onConfirm={() => change(true)} onClose={close}>
        <p>{showWords(tenant, source, name)}</p>
        {showing && failure != null && <ErrorBox error={failure} />}
      </Confirm>
    </div>
  )
}

/** A failed read's message, in a line. */
export const errorText = (e: unknown) => (e instanceof Error ? e.message : String(e))

/** A build's state: available, or taken back and when (its reason is the version's, above). */
function BuildState({ b }: { b: CatalogueBuild }) {
  if (b.state !== 'withdrawn') return <Badge>{b.state}</Badge>
  return (
    <span className="flex flex-col gap-0.5">
      <Badge>taken back</Badge>
      {b.withdrawn_at && <span className="text-[12px] text-ink-muted">{when(b.withdrawn_at)}</span>}
    </span>
  )
}

/** The route of a take-back of a version of the tenant's own source (spec 0053 phase 5b-1). */
export const takeBackPath = (api: string, name: string, version: string) =>
  `${api}/catalogue/extensions/${seg(name)}/versions/${versionSeg(version)}/take-back`

/** The route of the tenant's own source's take-backs of a name, a page of them (spec 0053 phase 5b-1). */
export function takeBacksPath(api: string, name: string, cursor: string, limit: number) {
  const q = new URLSearchParams({ name, limit: String(limit) })
  if (cursor) q.set('cursor', cursor)
  return `${api}/catalogue/take-backs?${q}`
}

/** The tenant's own source's take-backs of a name, page by page; nothing is read for another source. */
function useTakeBacks(own: boolean, name: string) {
  const { client, api } = useTenant()
  return usePaged<TakeBackRow>(async (cursor, limit) => {
    if (!own) return { items: [] }
    const r = await client.get<{ take_backs: TakeBackRow[]; next?: string }>(takeBacksPath(api, name, cursor, limit))
    return { items: r.data.take_backs ?? [], next: r.data.next }
  }, [api, name, own])
}

/** A taken-back version's mark, for any source: when, its reason, and that a server administrator
 * lifts it. Who took it back is in the tenant's own take-backs only. */
function TakenBack({ mark }: { mark: NonNullable<ReturnType<typeof takenBackMark>> }) {
  return (
    <p className="m-0 text-[13px]">
      Taken back{mark.at && <> {when(mark.at)}</>}{mark.reason && <>: <bdi>{mark.reason}</bdi></>}
      <span className="text-ink-muted"> · served and placed nowhere; a server administrator lifts it</span>
    </p>
  )
}

/** The rows of the tenant's own source's take-backs of a name (spec 0053 phase 5b-1): a row per build
 * and the version's own, with who took it back; shown once there are any. */
function OwnTakeBacks({ list }: { list: ReturnType<typeof useTakeBacks> }) {
  if (list.error == null && list.items.length === 0 && list.page === 0) return null
  return (
    <Card title="Take-backs">
      <div className="flex flex-col gap-3">
        {list.error != null ? <ErrorBox error={list.error} /> : (
          <Table
            rows={list.items}
            rowKey={(r) => r.id}
            columns={[
              ['Version', (r) => <Mono>{r.version}</Mono>],
              ['Build', (r) => (r.platform === '' && r.body_hash === '' ? <span className="text-ink-muted">the version: no build of it arrives</span>
                : <Mono>{r.platform} {r.body_hash.slice(0, 12)}</Mono>)],
              ['Reason', (r) => <bdi>{r.reason}</bdi>],
              ['Taken back', (r) => <span className="text-[13px]">{when(r.taken_at)}{r.by && <span className="text-ink-muted"> by <Mono>{r.by}</Mono></span>}</span>],
            ]}
          />
        )}
        <Pager page={list.page} size={list.size} count={list.items.length} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} onSize={list.setSize} />
      </div>
    </Card>
  )
}

/** Placing a version of a source by hand (spec 0033): into a channel the caller may place it in,
 * every build of the version the channel serves, all or none. version and channel are asked for
 * unless given. */
export function PlaceDialog(props: {
  open: boolean
  name: string
  source: string
  version?: string
  /** a version to start the field with, when version is not given */
  suggest?: string
  channel?: string
  channels?: string[]
  onPlace: (p: Placing) => void
  onClose: () => void
}) {
  const [p, setP] = useState<Placing>({ channel: '', version: '', narrow: false, notCurrent: false })
  const [opened, setOpened] = useState(false)
  if (props.open !== opened) {
    // each opening starts from what it is given
    setOpened(props.open)
    if (props.open) setP({ channel: props.channel ?? props.channels?.[0] ?? '', version: props.version ?? props.suggest ?? '', narrow: false, notCurrent: false })
  }
  const ready = p.channel !== '' && p.version.trim() !== ''
  const submit = () => ready && props.onPlace({ ...p, version: p.version.trim() })
  return (
    <Confirm open={props.open} title={`Place ${props.name}${props.version ? ` ${props.version}` : ''}`} confirm="Place" disabled={!ready} onConfirm={submit} onClose={props.onClose}>
      <p>Every build of the version from <Mono>{props.source}</Mono> that the channel serves is released there, signed with its key, all or none.
        Builds of it that arrive later for its other DuckDB versions or platforms follow.</p>
      {!props.channel && (
        <Field label="Channel">
          <select className="field" value={p.channel} onChange={(e) => setP({ ...p, channel: e.target.value })}>
            {(props.channels ?? []).map((c) => <option key={c}>{c}</option>)}
          </select>
        </Field>
      )}
      {!props.version && (
        <Field label="Version"><input className="field font-mono" value={p.version} onChange={(e) => setP({ ...p, version: e.target.value })} data-autofocus
          onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); submit() } }} /></Field>
      )}
      <label className="flex items-center gap-2 text-[13px]">
        <input type="checkbox" checked={p.narrow} onChange={(e) => setP({ ...p, narrow: e.target.checked })} /> private: only callers granted install
      </label>
      <label className="flex items-center gap-2 text-[13px]">
        <input type="checkbox" checked={p.notCurrent} onChange={(e) => setP({ ...p, notCurrent: e.target.checked })} /> not current: leave the current version as it is
      </label>
      <Note>A channel administrator places any version of the catalogue the channel serves, at once (the channel's hold delays automatic placements
        only); a holder of promote alone places only what the channel's previous channel in the order serves.</Note>
    </Confirm>
  )
}
