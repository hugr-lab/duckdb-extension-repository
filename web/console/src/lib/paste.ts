import type { Credential, CredentialRow } from '../screens/Credentials'

// The paste block (spec 0053 phase 5c-7, P54; specs 0049 and 0050): what a source prints for one of
// its channels, a JSON object, and New upstream parses:
//
//   {"prefix": "https://…/<tenant>/<channel>", "keys": ["sha256:…"], "token_url": "https://…", "client_id": "…"}
//
// prefix and keys (the channel's active and trusted keys' fingerprints) required; token_url and
// client_id both or neither (a source that is also its readers' identity provider prints them); an
// optional v, the block's major version: absent is 1, and any other is refused (spec 0046: a later
// block is read by a later kista); any other member ignored, so a later one may be added, and a member
// that is null counts as left out. Values are trimmed. The server checks the rest.

export interface PasteBlock {
  prefix: string
  keys: string[]
  token_url?: string
  client_id?: string
}

/** The longest block the form takes, in characters (a channel's prefix, its keys and an endpoint fit
 * many times over). */
export const maxBlock = 64 * 1024

const text = (v: unknown): v is string => typeof v === 'string' && v.trim() !== ''

/** A key fingerprint as a block lists it: sha256: and 64 lowercase hex digits. */
const fingerprint = /^sha256:[0-9a-f]{64}$/

/** Whether a URL is https (the URL standard gives an https URL a host, or none parses). */
function https(raw: string): boolean {
  try {
    return new URL(raw).protocol === 'https:'
  } catch {
    return false
  }
}

/** The block parsed, or an Error saying what is wrong with it. */
export function parseBlock(raw: string): PasteBlock {
  let v: unknown
  try {
    v = JSON.parse(raw)
  } catch {
    throw new Error('The block is not JSON: paste the whole object the source prints, from { to }.')
  }
  if (typeof v !== 'object' || v === null || Array.isArray(v)) {
    throw new Error('The block is a JSON object: {"prefix": "https://…", "keys": ["sha256:…"]}.')
  }
  const o = v as Record<string, unknown>
  const given = (k: string) => o[k] !== undefined && o[k] !== null
  if (given('v') && o.v !== 1) {
    if (Number.isInteger(o.v) && (o.v as number) > 1) {
      throw new Error(`The block is of a later version (v ${o.v}): upgrade this kista, or ask the source for a v1 block.`)
    }
    throw new Error('The block’s v is 1 or left out.')
  }
  if (!text(o.prefix)) throw new Error('The block names no prefix: "prefix" is the channel’s address, https://…/<tenant>/<channel>.')
  const prefix = o.prefix.trim()
  if (!https(prefix)) throw new Error('The block’s prefix is not an https address.')
  if (!Array.isArray(o.keys) || o.keys.length === 0 || !o.keys.every(text)) {
    throw new Error('The block names no keys: "keys" lists the channel’s key fingerprints, "sha256:…".')
  }
  const keys = (o.keys as string[]).map((k) => k.trim())
  if (!keys.every((k) => fingerprint.test(k))) throw new Error('The block’s keys are fingerprints: sha256: and 64 lowercase hex digits each.')
  if (given('token_url') !== given('client_id')) {
    throw new Error('The block names a token_url or a client_id alone: a source prints both, or neither.')
  }
  const b: PasteBlock = { prefix, keys }
  if (given('token_url')) {
    if (!text(o.token_url) || !text(o.client_id)) throw new Error('The block’s token_url and client_id are text.')
    b.token_url = o.token_url.trim()
    b.client_id = o.client_id.trim()
    if (!https(b.token_url)) throw new Error('The block’s token_url is not an https address.')
  }
  return b
}

/** Whether a credential's prefix covers an upstream's prefix, as the server decides it
 * (upspec.Covers): the same https host and port, and the path the prefix's or under it. */
export function covers(credPrefix: string, prefix: string): boolean {
  let p: URL, u: URL
  try {
    p = new URL(credPrefix)
    u = new URL(prefix)
  } catch {
    return false
  }
  if (p.protocol !== 'https:' || u.protocol !== 'https:' || p.hostname !== u.hostname || p.port !== u.port) return false
  const base = p.pathname.replace(/\/$/, '')
  return base === '' || u.pathname === base || u.pathname.startsWith(base + '/')
}

/** Whether a row is the block's client: the same token endpoint and client id. */
const sameClient = (c: CredentialRow, b: { token_url: string; client_id: string }) => c.token_url === b.token_url && c.client_id === b.client_id

const rows = (creds: Credential[]) => creds.filter((c): c is CredentialRow => c.origin === 'row')

/** The credential row the block's credential is: the block's token endpoint and client id, its
 * prefix covering the upstream's; the longest of them, then the first by name; none without one.
 * File entries are not looked at: the block's endpoint is a row's. */
export function coveringRow(creds: Credential[], prefix: string, b: { token_url: string; client_id: string }): CredentialRow | undefined {
  return rows(creds)
    .filter((c) => sameClient(c, b) && covers(c.prefix, prefix))
    .sort((x, y) => y.prefix.length - x.prefix.length || x.name.localeCompare(y.name))[0]
}

/** The host of an https URL as the URL standard reads it (lowercase, :443 dropped), a trailing dot
 * stripped, with any other port; '' for anything else. */
function hostOf(raw: string): string {
  try {
    const u = new URL(raw)
    if (u.protocol !== 'https:') return ''
    const h = u.hostname.replace(/\.$/, '')
    return u.port ? `${h}:${u.port}` : h
  } catch {
    return ''
  }
}

/** Whether a row is the block's client at the block's token endpoint's host: its client id, and its
 * token endpoint on that host, whatever the path (the guard's match, wider than sameClient's). */
const clientAtHost = (c: CredentialRow, b: { token_url: string; client_id: string }) => {
  const h = hostOf(b.token_url)
  return c.client_id === b.client_id && h !== '' && hostOf(c.token_url) === h
}

/** A row of the block's client at that endpoint's host whose prefix is on another host than the
 * upstream's, when none of that client's rows is on the upstream's host: a row made from the block
 * would send that client's tokens there too (a confused deputy), so the form makes none. A row of the
 * client on this host already sends them here: no refusal. */
export function clientElsewhere(creds: Credential[], prefix: string, b: { token_url: string; client_id: string }): CredentialRow | undefined {
  const host = hostOf(prefix)
  const client = rows(creds).filter((c) => clientAtHost(c, b))
  return client.some((c) => hostOf(c.prefix) === host) ? undefined : client[0]
}

/** A credential's name's grammar, in words and as an expression. */
export const credentialGrammar = 'a letter, then lowercase letters, digits and -, at most 32'
export const credentialName = /^[a-z][a-z0-9-]{0,31}$/

/** The name no credential takes: the route of the server's client key. */
const reserved = 'client-key'

/** The name a new row takes: the upstream's when it is a credential's and no row or file entry has
 * it; otherwise none, and why. */
export function rowName(upstream: string, creds: Credential[]): { name: string; why?: string } {
  if (!upstream) return { name: '' }
  if (!credentialName.test(upstream)) return { name: '', why: 'The upstream’s name is not a credential’s: name the row.' }
  if (upstream === reserved) return { name: '', why: `${reserved} is the route of the server’s client key, no credential’s name: name the row.` }
  const taken = creds.find((c) => c.name === upstream)
  if (taken) {
    return { name: '', why: `${taken.origin === 'row' ? 'A credential row' : 'An entry of the configuration file'} has the name ${upstream}: name the row.` }
  }
  return { name: upstream }
}
