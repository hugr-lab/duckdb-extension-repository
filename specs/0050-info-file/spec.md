# Spec 0050: The info file: what a repository says about a build beyond its binary

- **Status**: draft
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

A kista connects to another repository in one way: as an ordinary upstream, an address and, for
private content, a token. That is so for DuckDB's repositories, a static tree on a web server and
another kista alike, an organisation's own kista mirroring its Enterest tenant included.
Everything a mirror takes beyond the binaries it discovers from two signed files the source
publishes under its prefix:

1. an **info file** next to each build, `<name>.info.json`: what the build is, the entry's
   metadata (summary, links, licence text), and a list of **artifacts** fetched separately (an
   icon, reports and other documents with their issuer's signed statement, a link to the licence
   route);
2. a **channel index**, `-/index.info.json`: the names the channel serves, the hash of each
   build's info, the builds it took back, and whether it accepts usage.

A source with neither is mirrored as today: binaries only. **Feeds are removed** (the owner's
decision): the relay of spec 0045, `via` feeds, the feed route a kista serves, the `feed` grant,
and the feed client with its cursors. A document signed by an outside issuer (Enterest's reports)
is **pushed** into a tenant through the API, under a key the server's administrator listed for
that issuer in that tenant.
`-/names` and `-/revocations` (spec 0039) are removed: the index replaces them. A
mirror of DuckDB's community or core repository, which has no info file, fills the metadata from
DuckDB's own sources, and from there it travels in the info like any other.

This is possible because `v0.2.0` is the first release with a compatibility promise (spec 0046):
nothing released reads what is removed. Draft spec 0048 is dropped: its metadata relay and its
package type on the wire are here, its credentials are spec 0049.

## Problem

Checked in the code at `f6ba7e6`.

- **Each thing a mirror takes has its own mechanism.** Binaries by path (spec 0009). Names by
  `-/names` and revocations by `-/revocations` (`internal/serve/route.go:91-102`,
  `internal/upstream/names.go`, `internal/upstream/revocations.go`). Documents by a feed with its
  own URL, credential, pinned keys, cursors and grant, and for an own kista by a relay
  (`internal/attachment/client.go`, `relay.go`). Licences by `-/licenses`
  (`internal/licenses/relay.go`). Icons and summaries by nothing at all: spec 0036 left them as a
  follow-up, and draft 0048 proposed a fifth mechanism, `-/meta`.
- **None of it works with a repository that is not a kista.** A static tree cannot answer a paged
  route or a `POST`. `*` and the revocations switch are refused on a source that is not a kista
  (`internal/upstream/revocations.go:552-562`).
- **An own kista is configured three times** for one Enterest tenant: an upstream, a `via` feed
  with Enterest's key pinned by hand, and a credential holding `feed` beside `install` (spec 0045,
  "Handing received documents downstream").
- **An entry has an icon and 160 characters** (`internal/store/entrymeta.go:15-30`). There is no
  documentation link, homepage, source repository or licence text, in the model or in the console.
- **A community or core mirror shows bare names.** kista reads
  `extensions/<name>/description.yml` of duckdb/community-extensions for the name only
  (`ymlNameRE`, `internal/duckdbsrc/duckdbsrc.go:38`), and the descriptions in DuckDB's
  `internal_extensions[]` not at all (`defaultRE`, `:34`, matches the name).
- **Usage sent to a static source fails daily.** `internal/usage/forward.go:325-328` takes `404`
  as "takes no usage" and any other status as a failure; a static host answers a `POST` with
  `405`, `403` or `501`, and the day is sent again for three days, every day.
- **Limits are constants**: the icon's 256 KiB and 64 to 512 pixels (`internal/icon/icon.go:22-24`),
  the summary's 160 code points (`internal/release/meta.go:28`), 1,000 revocation rows and 500
  names a page (`internal/serve/revocations.go:19`, `names.go:16`).

### What "feed" is today

Three things share the word (specs 0011, 0014, 0045):

| Part | Code | After this spec |
| --- | --- | --- |
| **The feed client**: a tenant pulls signed statements, and then their documents, from an issuer's URL | `internal/attachment/client.go`, `runner.go`; `feeds`, `feed_keys`, `feed_channels`, `feed_cursors` | **removed**; its intake checks stay, behind a push route |
| **The feed route a kista serves**: its own feedable documents, to holders of `feed` | `internal/attachment/feed.go:147-306`, `internal/api/feeds.go:124-153`, `internal/authz/authz.go:64` | **removed** |
| **Handing on**: the relay, `via`, `export` online, and feeds in bundles | `relay.go`, `bundleimport.go`, `internal/upstream/exportfeeds.go`, `importfeeds.go`, `internal/bundle/feeds.go`, `internal/store/feedkeep.go` | **removed**; documents travel in the info |

The feed client is today the only way a document signed by an outside issuer enters a tenant, and
Enterest planned to be such a source (its spec 0018, "Delivery into kista (P3)", not built yet):
a feed per entitled tenant, a credential per organisation, Enterest's key pinned on the feed, its
host on the tenant's egress list. The API has no other way in:

- `POST …/extensions/{ext}/attachments` (`internal/api/api.go:705-708`,
  `internal/attachment/service.go:99-200`) stores a document as the **tenant's or a publisher's
  own**: it takes no statement, records no issuer, and refuses to supersede a document that has
  one (`:150`). The check at `internal/api/attachments.go:308` is of a publisher's signed
  **request** (spec 0023), not of an issuer's statement.
- What it does have: it attaches by body hash to any build the tenant holds, a catalogue build
  no channel has taken included (`TouchBuild` reads `builds`, `internal/store/attachments.go:85`).
  That is item 1 of what Enterest's spec says kista lacks, and it needs no feed offer.

So a push route is new, and small: the checks it needs are the feed client's own
(`run.store`, `internal/attachment/client.go:1191`).

## Design

### The info file

**Where.** `<name>.info.json` in the directory of the build's file, in both layouts
(`internal/serve/route.go:118-128`):

```text
<prefix>/<duckdb_version>/<platform>/<name>.info.json
<prefix>/<name>/<version>/<duckdb_version>/<platform>/<name>.info.json
```

The rule for any package type (spec 0034): the info is named after the package, `<name>.info.json`,
beside the build's file wherever that type's layout puts it. A later type's spec fixes its layout
and keeps this name.

**The file** is one small JSON object: the payload's exact bytes and the signature over them, as a
feed sends a statement (`attachment.WireStatement`, `internal/attachment/feed.go:122-126`), so a
reader verifies bytes and never re-canonicalises.

```json
{ "payload": "<base64 of the payload>", "key": "<fingerprint>", "signature": "<base64>" }
```

- The payload is JSON in RFC 8785 form with integers only (`attachment.Canonicalize`,
  `internal/attachment/statement.go:86`).
- The signature is RSA PKCS#1 v1.5 over SHA-256 of `kista-info-v1\0` followed by the payload: the
  statement's scheme (`:195-203`) with a domain of its own. `key` is the fingerprint of the
  channel key that signed, one of those in the channel's `.well-known`.
- The channel's serving key signs it, the key that signs the binaries. Its other input is a
  32-byte body hash; an info digest could stand for one only by a SHA-256 preimage.

**The payload** (the members and their bounds; names by spec 0046's grammar):

```json
{ "v": 1, "package_type": "duckdb_extension", "name": "acl", "version": "1.4.2",
  "platform": "linux_amd64", "body_hash": "<64 hex>", "seq": 17, "issued_at": "2026-12-03T10:00:00Z",
  "meta": { "summary": "…", "docs": "https://…", "homepage": "https://…", "repository": "https://…",
            "license": "Apache-2.0", "derived": ["summary", "repository"] },
  "issuers": [ { "issuer": "https://…/api/v1/tenants/acme",
                 "keys": [ { "key": "<fingerprint>", "public_key": "<base64 DER>" } ] } ],
  "artifacts": [
    { "kind": "icon", "media_type": "image/png", "href": "-/artifacts/acl/<sha256>", "sha256": "…", "size": 4096 },
    { "kind": "report", "media_type": "application/vnd.kista.report+json", "href": "-/artifacts/acl/<sha256>",
      "sha256": "…", "size": 81234, "statement": "<base64>", "signature": "<base64>" },
    { "kind": "license", "href": "-/licenses/acl" } ] }
```

| Member | Rule |
| --- | --- |
| `v` | the format's major, 1 |
| `package_type`, `name`, `version`, `platform`, `body_hash` | the build this info is about. `body_hash` is the same in every repository that holds the build; signatures differ |
| `seq` | an integer raised each time the info's content changes; `issued_at` is RFC 3339 |
| `meta` | text and addresses only; every member optional. `summary` and `license` are plain text under the summary's character rules (`release.CheckSummary`); `docs`, `homepage`, `repository` are absolute `https` URLs. `derived` names the members filled from DuckDB's sources (below) |
| `issuers` | the public keys of the statements in `artifacts`, by issuer |
| `artifacts` | what is fetched separately: `kind`, `media_type`, `href`, `sha256`, `size`; a document adds its issuer's `statement` and `signature` |

- **No DuckDB version in the payload.** One build serves several DuckDB versions (a `c_struct`
  build, `release.Serves`, `internal/release/resolve.go:119-136`), so the same info is served at
  each of its paths.
- **No state in the payload.** A build the channel took back is served at no path
  (`Flat` and `Versioned` take active and deprecated releases only, `resolve.go:186-222`; a
  withdrawn one is left out of the snapshot's releases), so there is no place next to it for a file
  to say so. Revocations are rows of the signed index (below). This differs from the sketch the
  owner agreed to; see open question 1.
- **An `href` is relative to the repository's prefix**, never to the info's own address and never
  absolute: at most 512 bytes, segments of `[A-Za-z0-9._+-]`, no `.` or `..`, no scheme, host or
  query. The same info is right at the flat and the versioned path, a static mirror on another
  host works, and a reader only ever asks under the prefix it was configured with.
- **A document** (`report`, `sbom`, `vulnerabilities`, `review`, `provenance`, `notes`: spec 0011's
  kinds and 0045's) carries the statement its issuer signed, unchanged in format. `sha256` and
  `size` must be the statement's `content_hash` and `size`, and the statement's `body_hash` the
  info's. The channel vouches for the issuer's keys by signing `issuers`.
- **A licence** is a link to the per-caller route (`-/licenses/<name>`, specs 0012 and 0035), not
  a file: a licence is issued to one organisation. It is listed when the build declares licence
  keys (`Snapshot.Kids`, `resolve.go:41-43`).
- **The list is the same for every caller who may see the build.** The right is checked at the
  download (below). A document no longer listed in a newer info is no longer offered.
- A long description (a README) is not in this release; later it is one more kind.

### The channel index

Two levels, both under `-`, which is no DuckDB version, extension name or `.well-known`
(`route.go:82-83`):

```text
<prefix>/-/index.info.json            the root: signed, lists the names
<prefix>/-/index/<name>.info.json     a name's part: its builds and what was taken back
```

**The root** is a signed file like an info (the domain is `kista-index-v1\0`), with the payload:

```json
{ "v": 1, "package_type": "duckdb_extension", "seq": 204, "issued_at": "…", "usage": true,
  "names": [ { "name": "acl", "sha256": "<of the part's bytes>", "size": 2210 } ] }
```

**A part** is plain JSON, bound by its hash in the root:

```json
{ "v": 1, "name": "acl",
  "builds":  [ { "version": "1.4.2", "platform": "linux_amd64", "body_hash": "…",
                 "info": "<sha256 of the info file>", "href": "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json" } ],
  "revoked": [ { "version": "1.4.1", "platform": "linux_amd64", "body_hash": "…",
                 "state": "withdrawn", "reason": "…" } ] }
```

- `revoked` rows are today's `release.RevokedRow` (`internal/release/revocations.go:15-22`), with
  spec 0039's states and precedence: nothing changes in what a row means or how a mirror applies it.
- `package_type` in the root is what draft 0048 wanted on `-/revocations`: a mirror refuses a
  source whose type is not its home channel's.
- `usage: true` says the source takes `POST <prefix>/-/usage`.
- **Channel-level artifacts.** The root may carry `artifacts`: things that belong to the channel,
  not to a build, in the shape an info's have (`kind`, `media_type`, `href`, `sha256`, `size`),
  at most `info.max_artifacts`. This release writes none and a reader skips every kind, as it
  skips an unknown kind in an info. The place is reserved for what changes often and must not
  move every info's hash: first, popularity (weekly downloads by name). See open question 9.
- **Why two levels.** A caller sees the public builds, and the private ones of the names it holds
  `install` on (`internal/serve/revocations.go:31-49`). So the list differs by caller and must be
  signed per view. The root is small (a line per name); a name's part has at most two variants,
  public and whole, shared by all callers. One changed name is one part read again. A channel of
  300 names, 8 platforms and 9 builds each is a root of about 40 KiB and parts of about 20 KiB,
  against one file of 5 MiB signed again for each view at every change.
- **One conditional request per mirror pass**: the root, by `ETag`. Unchanged, nothing else is read.
- A source without an index is read as today, and an info is read only with its build (when the
  build is fetched or changes). `*` and the revocations switch need an index; they no longer need
  a kista.

### What a kista serves

For a **signed** channel; a passthrough channel has no key of its own and answers these as
missing paths.

| Route | Who | Answer |
| --- | --- | --- |
| `GET <dir>/<name>.info.json` | as the binary at that path (`Handler.decide`, `internal/serve/handler.go:624`): a private build's needs the token | the build's info; the binary's cache headers |
| `GET <prefix>/-/index.info.json` | anyone | the root in the caller's view; `ETag`, `Cache-Control: private, no-cache`, `Vary: Authorization` |
| `GET <prefix>/-/index/<name>.info.json` | anyone | the public part; the whole part to a token holding `install` on the name; a name with nothing in the caller's view is a missing path |
| `GET <prefix>/-/artifacts/<name>/<sha256>` | below | an artifact some current info of the name lists |

- **Who downloads an artifact.** An icon, and a document whose audience is `readers`: whoever may
  see a build of the name that lists it. A document for `administrators`: a token holding `install`
  on the name. Anyone else gets the answer of a missing path. See open question 2.
- **Which documents are listed**: the heads (spec 0011) of the build's documents that are handed
  on. A tenant's own document is handed on by its existing flag (`feedable`, shown as "Offered to
  mirrors"), which signs its statement with the tenant's attestation key as today
  (`internal/attachment/feed.go:62`). A pushed document is handed on when its issuer has
  `hand_on` (below), one received from an upstream when that upstream has `hand_on`. Its issuer's
  statement goes unchanged, through any number of kistas.
- **`seq` is stored, not computed.** A table holds, per channel and build, the hash of the
  payload without `seq`, `issued_at` and the signature, the current `seq` and the signed file.
  An info is made when first asked for or when a part is built; it is signed again only when that
  hash changes. A row per channel holds the root's `seq` the same way, raised whenever the
  whole-view content changes; every view carries it.
- **What moves an info moves the channel's snapshot**: a metadata write and a document offered,
  changed or withdrawn bump `release_version` on the channels that hold the name or the body, as a
  block does (`BumpUpstreamBodyChannels`, `internal/store/revocations.go:245`). The index is then
  computed once per snapshot, as `RevokedIndex` and `NamesIndex` are.
- A **suspended** tenant answers the index only to a token holding `install` on a name, with
  `revoked` rows and no builds: it still takes things away (spec 0039).
- `-/names` and `-/revocations` are removed with their code (`internal/serve/names.go`,
  `revocations.go`, `internal/release/names.go`).

### A static repository

`kista repo index -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]`, beside
`kista ext` and `kista bundle` (`cmd/kista/main.go:40-56`). It reads the tree's extension files,
writes an info next to each and the index under `-/`, and reads the files it wrote before to keep
`seq` (raised only where the content changed). `-meta` is a YAML file of metadata and icons by
name; `-revoked` a list of rows. It needs no server and no database. `kista repo show <file>`
prints a payload. The key is the one that signs the tree's extensions.

### What a mirror does

A `repository` upstream, in any mode; nothing new is configured.

1. **The index.** Each run asks for the root with the stored `ETag`. `404`: the source has none.
   Otherwise it verifies the root with the source's pinned keys (those it verifies binaries with,
   `internal/upstream/pull.go:535-570`) and refuses one whose `seq` is below the stored one.
2. **Names.** With `*`, the root's names are what `discover` takes
   (`internal/upstream/names.go:97`), under the same rules and `limits.ceilings.discovered_names`.
3. **Parts** are read for the upstream's names whose hash in the root changed, and checked
   against it.
4. **Revocations.** `revoked` rows go through `storeRevocations` and `applyRevocations`
   unchanged (`internal/upstream/revocations.go:280`, `:376`): matched by build, applied when the
   switch is on, shown otherwise. An unknown state is a yank (spec 0046).
5. **Infos.** For each build the mirror holds whose `info` hash differs from the one it applied,
   it reads `href`, at most `info.max_reads_per_run` a run, the rest next run. Without an index
   it reads `<name>.info.json` beside a build when it fetches the build.
6. **Applying an info.** Verify the signature; the name, version, platform and `body_hash` are
   the held build's; `seq` is not below the stored one. Then:
   - `meta` becomes the entry's **received** metadata, each member checked exactly as an
     administrator's write is. A member that fails is left out, not the info.
   - an `icon` is fetched and passes `icon.Check`;
   - a document's statement is verified with the key `issuers` gives for its issuer, then stored
     by the intake a pushed document goes through (below; today's `run.store`): the same
     kind, size, content-hash and quota checks, the issuer recorded and shown, the statement's
     bytes kept. It is stored for `administrators`; one whose signed audience is `readers` may be
     widened by an administrator, as today. The same document from two sources is stored once;
   - a document this upstream delivered for the build that the info no longer lists is marked
     withdrawn, as a withdrawal statement does;
   - a `license` needs nothing: the licence relay reads `-/licenses` as today.
7. **What it keeps**: per build, the source's info file as received, its `seq` and the reader
   level it was applied at. The file is what a bundle carries on, and what is read again after an
   upgrade without asking the source.
8. **What it serves on.** The mirror issues its own info for the build under its own channel
   key: its entry's effective metadata, and the documents it hands on. It re-signs as it re-signs
   the binary; a chain has any length.

- **An administrator's metadata wins, member by member.** Effective metadata is the entry's own
  (`entry_meta`, spec 0036) and, for each member it leaves empty, the received one. The console
  shows which is which.
- **A failure is a problem of the run**, never its failure: a missing artifact, a refused icon, a
  full document quota. The info is then not marked applied and is read again next run; nothing
  needs a cursor. Two things fail the run and change nothing: a root of a higher `v`, and a root
  with a lower `seq`.
- A switch per upstream, `info`, default on; off takes binaries only.
- `upstreams.remote_kista` and `revocations_etag` give way to "the source has an index" and the
  root's `seq` and `ETag`.

### Documents pushed by an issuer

The owner's decision (2026-12-03): an outside issuer puts a document, with its signed statement,
into a tenant through a new route, and the feed client is removed entirely.

**A tenant's document issuers.** The issuers whose documents a tenant accepts: a name, the
issuer's identity (the URL its statements name as `issuer`), its public keys (given as keys,
shown by fingerprint), whether its `readers` documents may be shown to readers, and `hand_on`.

- **A server administrator writes them** (`…/tenants/{t}/document-issuers`, `kista admin
  document-issuer add|list|show|remove`); the tenant's administrators read them, and switch
  `hand_on`. This is who vouches for an issuer's key now that no feed pins it: the server's
  operator, as for an attestation key (spec 0011). Enterest lists itself at provisioning; a lone
  operator of an own kista is both roles.
- This is what remains of a feed's row. No address is contacted, so there is no credential,
  schedule, offer, cursor or egress host.
- Bounded by `limits.ceilings.document_issuers` and `document_issuer_keys` (today's `feeds` and
  `feed_keys`).

**The route.**

```text
POST /api/v1/tenants/{t}/documents     {statement, signature, content}     (base64 each)
```

- **Who**: a principal holding `admin` on the tenant, or a server administrator (the API's
  `pathAdmin`, `internal/api/api.go:558`), by a fresh token as other management routes. No new
  grant. The right admits the request; what is trusted is the statement's signature.
- **The statement** is `kista-statement-v1`, unchanged, verified by `attachment.Verify` with the
  keys of the document issuer whose identity is the statement's `issuer`. `content` is absent for
  a withdrawal.
- **The body** must be one of a build the tenant holds, a catalogue build still waiting for a
  decision included; the statement names it, so the route names no extension. Spec 0045's summary
  on the "Needs a decision" row is fed by this.
- **The checks** are the feed client's, moved: kind, media type, title, size and content hash
  against the statement, the document's own checks and summary, the heads limit per issuer, the
  tenant's quota of received documents, spec 0016's intake rule.
- **Later pushes.** A statement with a higher `seq` about a document held updates it (validity,
  audience, which only narrows). A new document supersedes by `supersedes`, as today; one naming
  a document never received is kept as an unresolved link. A withdrawal marks its target; one for
  a document never received is answered as applied and stores nothing.
- **Repeats and replays.** The same statement again is `200` and changes nothing. One with a
  `seq` below the one held for the document is refused: an old statement never undoes a newer one.

| Answer | When | What the pusher does |
| --- | --- | --- |
| `201`, `200` | stored; updated, withdrawn, or the same statement again | nothing |
| `400` `statement` | it does not verify, its issuer is not listed, its key is not the issuer's, a member is malformed, the content is not the statement's | fixes it |
| `409` `stale` | a `seq` below the one held for the document | nothing: it is behind |
| `409` `not-held` | the tenant holds no build with the body | pushes again when it does |
| `409` `limits` | the heads limit or the quota (`ErrAttachmentQuota`, `internal/store/attachments.go:133`) | pushes again later |
| `413` | over `attachments.max_size` | sends less |
| `422` `unreadable`, with the reason (`newer`, `unknown kind`, `media type`, `document version`) | this kista does not read it | pushes again later |

- **Nothing waits inside kista.** A refused push leaves no row; the pusher knows what it sent and
  what was refused. The quota hold, the cursors and the retake have no subject left.
- **No version skew is designed for here.** The tenants Enterest writes into are on the kista
  Enterest runs: pusher and receiver are one release. A kista elsewhere gets the documents
  through the info, where skew is handled by reading again after an upgrade. `422` is the plain
  answer for the rest.
- Events: `document.push` with the outcome; refusals are counted, not one event each.
- Handing a pushed document on is only through the info: there is no other way out of a tenant.

**The pull client is not kept for anyone.** One case loses its direct path: an own kista behind
a firewall taking an issuer that is not its upstream. It gets that issuer's documents through its
upstream's info, or by a script on its side pushing them.

### Usage going back

As implemented (spec 0012 phase 1c): daily, `POST <prefix>/-/usage`, only for an upstream with a
credential and `usage: forward`. Two changes:

- It is sent only to a source whose index says `usage: true`. No index, no request: a static
  source is never posted to.
- `405` and `501` are "takes no usage", as `404` is. `403` stays a failure: it is also what a
  wrong credential gets.

### Metadata: new members, and settings instead of constants

- `entry_meta` gains `docs`, `homepage`, `repository` (absolute `https` URLs, at most
  `metadata.url_max` bytes, no credentials in them) and `license` (plain text, at most
  `metadata.license_max` code points). They are written and read through spec 0036's route
  (`…/catalogue/{source}/extensions/{ext}/meta`, `internal/api/api.go:778-780`), under its rights
  and signed-write rule, by `kista admin … meta` and in the console's entry form, and shown on the
  entry, on the decision row and in the index API's extension rows. The console renders a link
  with `rel="noopener noreferrer"` and its host visible.
- **No bound of this spec is a constant.** New keys, each with a default and a ceiling in
  `limits.ceilings` as spec 0038's are:

| Key | Default | Bounds |
| --- | --- | --- |
| `metadata.summary_max` | 160 code points | replaces `release.MaxSummary` |
| `metadata.icon_max_size`, `icon_min_side`, `icon_max_side` | 256 KiB, 64, 512 | replace `icon.MaxBytes`, `MinSide`, `MaxSide`; the decode bound follows the side |
| `metadata.license_max`, `metadata.url_max` | 100 code points, 400 bytes | new |
| `info.max_size` | 256 KiB | an info file, written and read |
| `info.max_artifacts` | 32 | written and read; a writer lists the newest heads first |
| `info.index_max_size`, `info.part_max_size` | 4 MiB each | written and read |
| `info.max_reads_per_run` | 2,000 | infos a run reads |

  A document's size stays `attachments.max_size`; the names a `*` keeps stay
  `limits.ceilings.discovered_names`. A reader applies its own bounds: what is over them is
  skipped with a problem, never cut.

### Where an entry's metadata comes from

| The entry's source | Its metadata |
| --- | --- |
| The tenant's own, or a publisher's (an organisation's own extensions, a developer's through Enterest) | written through spec 0036's route by a tenant administrator or the publisher's signed request, the four new members with the rest |
| A `repository` upstream with info files | received from the info |
| A `community` upstream | derived from `description.yml` (below) |
| A `core` upstream | derived from DuckDB's own description, and one configured documentation address (below) |
| A `repository` upstream without info files | none |

In every case the first kista in the chain puts the result into its info, and from then on it
travels like any other. An administrator's own write on the entry wins, member by member.

### Metadata for a source that has no info

A `community` or `core` upstream has nothing to read at its source, so the kista that mirrors it
fills `meta` from DuckDB's own sources.

**Community.** The community sync (`reserved.community_sync`, `internal/reservedsync`, off by
default) already holds every `extensions/<name>/description.yml` of duckdb/community-extensions
in memory at each pass. It now also reads, per name (measured on the 456 files of `main`,
2026-12-03):

| Member | From | Rule |
| --- | --- | --- |
| `summary` | `extension.description` (present in all; median 91 characters, 75 over 160, longest 801) | cleaned as a summary; over the limit it is **cut** at a word boundary with `…`, or 1 in 6 would have none |
| `repository` | `repo.github` (`owner/repo`, in all) | `https://github.com/<owner>/<repo>` when both parts are `[A-Za-z0-9._-]{1,100}` |
| `license` | `extension.license`, or `licence` (3 files) | plain text, not an SPDX id: values include `BSL 1.1`, `MIT OR Apache-2.0` and a sentence |
| `docs` | `docs.docs_url` when it is an `https` URL (3 files), else `reserved.community_sync.docs_url` with `{name}` | default `https://duckdb.org/community_extensions/extensions/{name}` |

No icon. `docs.extended_description` and `hello_world` are the future README artifact.

**Core.** The server never fetches DuckDB's tree: an operator runs `kista duckdb core-extensions
<tag>` and gives the list to `kista admin version add -core-extensions`
(`cmd/kista/duckdb.go:23-60`, `cmd/kista/admin.go:713-732`). `internal_extensions[]` in
`src/main/extension/extension_helper.cpp` holds `{"name", "description", linked}`; the command
now prints the description after the name, and `version add` stores it as the summary. It covers
the extensions in that array (about 25), not every core name. `docs` is one configured address
for all core extensions, `metadata.core_docs_url`, default
`https://duckdb.org/docs/stable/core_extensions/overview`, with an optional map by name: DuckDB's
pages have no regular per-name address (`…/icu` exists, `…/json` and `…/httpfs` do not).

- **Stored server-wide**, by (type, name), with the commit it was read from; composed into a
  tenant's info when the entry's source is a `core` or `community` upstream. Each member so
  filled is named in `meta.derived`, and the console says "from DuckDB's sources".
- An administrator's own metadata wins, member by member, as over received metadata.
- **`description.yml` is hostile input.** It is parsed with the YAML library the configuration
  already uses (`go.yaml.in/yaml/v3`), into a fixed struct, from a file of at most 64 KiB; `docs`
  may be a string or a mapping (7 files have a string). A file that does not parse gives no
  metadata; its name is still reserved by today's regular expression, so no file can stop a
  reservation. Every value passes the administrator's checks; nothing is rendered.
- The tarball address, the templates and the map are configuration with defaults, as
  `reserved.community_sync.url` is; no address is a constant.

### Bundles

A bundle carries, for a source, what a static tree would hold. `bundle.Source` gains one member:

```text
files: [ { path, size, sha256 } ]     paths relative to the source's prefix
```

- For each cell it carries, the export adds the build's info file and the artifacts it lists
  that the exporter holds. For a source that is an upstream, the info is the source's own file as
  the mirror kept it, verified at import with the keys the plan pins, as the binary is
  (`internal/upstream/export.go:209-214`); for an own channel, the info the channel serves.
- The import reads a cell's info at the cell's path and its artifacts by `href`, with the code a
  mirror's run uses. The manifest binds every file, as today.
- **Removed**: a plan's and a manifest's `feeds`, the batches (`internal/bundle/feeds.go`), a
  bundle-mode feed, what an export feed keeps (`feed_refusals`, `feed_kept`,
  `limits.ceilings.feed_kept`).
- **Revocations stay a member of the source** (`manifest.go:158-162`): they are rows of the
  exporter's channel, and the bundle key vouches for them. The split into `kista-bundle/v1` and
  `v2` and the plan's `accepts_revocations` go: there is one format, `kista-bundle/v1`, written
  once before the tag.
- Spec 0046's rules for `bundle.Decode` are unchanged. `files` is an array, not a map keyed by
  data; an entry the manifest does not name is still read through.

### Forward compatibility

Spec 0046's five rules, on the new formats:

1. **Majors.** `v` in an info, a root and a part; the digest's domains are not versions.
2. **Unknown members are ignored**, in the wrapper, a payload, a part and `meta`, under the
   member-name rule (`attachment.MemberNames`).
3. **One item waits.** An info of a higher `v`: that build's info is not applied and is counted.
   A part of a higher `v`: that name waits, and nothing of it is forgotten. An artifact of an
   unknown kind, or of a media type its kind does not take: skipped and counted. A root of a
   higher `v` fails the run, reads nothing and forgets nothing, as a newer `api` did.
4. **Verify first.** Frozen in every major: the wrapper's `payload`, `key`, `signature`; an
   info's `v`, `name`, `version`, `platform`, `body_hash`, `seq`; a root's `v`, `seq`; a part's
   `v`, `name`.
5. **Unreadable is not absent.** A `revoked` row in an unknown state is a yank, as today. A
   document is withdrawn for being unlisted only by an info the mirror read in full: one of a
   higher `v` withdraws nothing.

**Taking again after an upgrade** needs no cursor: a mirror records the reader level each info
was applied at, and one applied below the binary's level is read again from the kept file. A
pushed document this kista could not read was refused `422`; its issuer pushes it again.

What the five rules still govern: the info, the root and a part (above); statements, wherever
they arrive; licences; usage reports; bundles.

What becomes of spec 0046:

| Part of 0046 | Now |
| --- | --- |
| The five rules, statements and `Verify`, licences, usage, the compatibility table | unchanged |
| The table "A verified statement": waits | the same words, as a skipped artifact at a mirror, and as a `422` to a pusher |
| The floor (administrators), a kind's floor (`report`) | unchanged |
| `attachments.narrowed` | stays, with a new subject: a mirror that meets, in an info, a statement of a higher `v` not for `readers` about a document it holds narrows the document, as a feed's run did. The push route never needs it |
| A feed's record and run counts: `waiting`, `waiting_without_content`, `narrowed`, `would_wait`; `OlderThanSource` on a feed | removed. An upstream's `older_than_source` stays, fed by the index and infos: a root's `v`, infos and artifacts skipped, unknown states |
| Migration 0054 | its `feed_cursors` columns go with the table; the dropped `CHECK` on kinds and `attachments.narrowed` stay |
| "Waiting and taking again": `feed_cursors.waiting_from`, `waiting`, `waiting_why`, `reader_level`, the retake, a plan's retake | removed: no cursor exists. The reader level becomes a constant of the info reader, kept per applied info |
| "Export feeds and relays", level-0 states, "the exporting kista is older" | removed with what they served |
| `"api": 1` on the dash routes, `errNewerAPI`, `SourceAhead.API` | replaced by a root's `v` |
| `POST …/feed` reading `issuer`; a feed's and a plan's `kinds` | removed |

**Fixtures** (`testdata/wire/1/`, regenerated once before the tag): lose `names.json`,
`revocations.json`, `feed-request.json`, `feed-answer.json` and `feed-document.json`; gain
`index.json`, `index-part.json`, `info.json`, an icon, and `document-push.json` (what an issuer
writes and kista reads); `bundle.kbundle` is made again with `files` and without feeds, and
`plan.json` without feeds. `attestation-keys.json` stays: the route is public and statements are
still signed.

### What is removed

| What | Where |
| --- | --- |
| Routes | `GET <prefix>/-/names`, `-/revocations`; `POST …/tenants/{t}/feed`, `GET …/feed/documents/{id}`; `…/tenants/{t}/feeds` and below (`internal/api/api.go:725-731`) |
| Grant | the verb `feed` (`internal/store/auth.go:34-38`, `internal/authz/authz.go:64`, `:303`, `:339`); existing grants lose it by migration |
| Configuration | `attachments.feed_interval`, `attachments.feed_answer_max`; `limits.ceilings.feed_kept`; `feeds` and `feed_keys` renamed for document issuers; a feed URL as a credential's prefix and as an egress host (spec 0044) |
| Tables and columns | `feeds`, `feed_keys`, `feed_channels`, `feed_cursors`, `feed_refusals`, `feed_kept` (migrations 0018, 0021, and 0054's and 0055's columns with them); `upstreams.remote_kista`, `revocations_etag`. New: `document_issuers` and their keys; `attachments.feed_id` gives way to the issuer's or the upstream's id |
| Go | `internal/attachment/client.go` but its intake, `runner.go`, `relay.go`, `bundleimport.go`, most of `feed.go`; `internal/store/feeds.go` but what document issuers keep, `feedkeep.go`; `internal/upstream/names.go`, `exportfeeds.go`, `importfeeds.go`, the reads in `revocations.go:95-205` and `probeKista`; `internal/bundle/feeds.go`; `internal/api/feeds.go` but the attestation keys; `internal/serve/names.go`, `revocations.go`; `internal/release/names.go` |
| CLI | `kista admin feed …`; `bundle plan -feed`, `bundle reset -feed` |
| Console | `Feeds.tsx` (a short list of document issuers takes its place); the feed lines on reports and uploads |
| Events | `feed.add`, `feed.run` and the rest of `feed.*` |
| Docs | the feed, relay and export sections of `attachments.md` and `upstreams.md`, the feed parts of `deployment/air-gapped.md`, `access.md` (`feed`), `api.md`, `compatibility.md`, `configuration.md`, `administration/commands.md` |

About 5,500 lines of Go outside tests and 8,000 of tests go; about 4,300 and 5,500 are written.

**Migrations.** New migrations drop the tables and columns and raise `min_reader`
(`-- +min_reader`, `internal/store/migrate.go:35`), as every schema change does today; the
applied ones are not edited or squashed. `v0.1.x` has no upgrade path, but development and bench
databases exist, a squash would save nothing at run time, and the rule "never edit an applied
migration" then needs no exception. `migrate54_internal_test.go` goes with what it tests.

**What stays of spec 0045**: the kind `report`, its summary, the sandboxed page and the download
rule; the vulnerabilities summaries; the console's row; a document for a build no channel has
taken. **What goes**: the feed offer, the relay, `via`, the one-feed-per-issuer rule, the grant,
the quota hold, `attachments.feed_answer_max`, and migration 0055's columns.

### Delivery

Each phase is a pull request with its reviews; `main` works after each.

| Phase | Content | Size (Go, with tests) |
| --- | --- | --- |
| 1 | `internal/info`: the formats, signing, verifying, `href`. The new metadata members through the API, CLI and console. The `metadata.*` and `info.*` settings in place of the constants | about 2,200 |
| 2 | Serving: the info, the index, the artifacts route, the stored `seq`, the bumps; `kista repo`. The old dash routes still answer | about 3,000 |
| 3 | The mirror reads the index and infos: names, revocations, metadata, icons, documents; the usage rules. `-/names` and `-/revocations` and their readers are removed | about 2,500 written, 1,500 removed |
| 4 | Document issuers and the push route, on the feed client's intake | about 1,500 |
| 5 | Bundles: `files`, no feeds, one format | about 1,200 written, 3,000 removed |
| 6 | Feeds removed: the client, the feed route, the relay, the verb, the tables, the console screen and CLI | about 200 written, 9,000 removed |
| 7 | Derived metadata for community and core | about 1,200 |
| 8 | The fixtures made again, the end-to-end cases, the amendments below | about 800 |

Between phases 3 and 6 a document can arrive by a feed, a push and an info; it is stored once.

**For Enterest** (not part of this spec):

- Enterest's spec 0018, "Delivery into kista (P3)", is rewritten before it is built: Enterest
  has no feed endpoint. Its worker signs each statement as planned and **pushes** it, with the
  document, into each entitled tenant. Provisioning lists Enterest as a document issuer of the
  tenant, with its key and `hand_on`, and removes it when the entitlement ends, keeping the
  documents.
- Which bodies to push for, Enterest reads from the tenant's catalogue through the API; no
  tenant tells an outside address what it holds. A `409` `not-held` or `limits` is pushed again
  later.
- No feed is provisioned, no credential per organisation for one, and Enterest's host is not on
  any tenant's egress list. Nothing is provisioned for the own kista.
- The own kista's credential needs `install` only. The "connect your own kista" page is an
  address and a credential; no feed, no key to pin.
- Enterest writes `docs`, `homepage`, `repository` and `license` through the metadata route.
- A new revocation state still means at least a yank downstream.

## Security

- **Authenticity.** An info and a root are verified with the keys the upstream pins, before
  anything is read. A part is bound by its hash in the root, an artifact by its hash in the info,
  a document also by its statement.
- **Bound to the body.** An info names the build's `body_hash`; a mirror applies it only to a
  build it holds with that hash, name, version and platform. A statement names the same hash. An
  info moved next to another build is refused.
- **Replay and rollback.** A mirror never applies an info or a root whose `seq` is below the one
  it holds, so an old file cannot bring back a withdrawn document or drop a revocation. Since
  revocations are in the root's tree, one `seq` covers them all. A source that restores an old
  backup stops its mirrors' runs until an administrator resets the upstream's stored `seq`, an
  audited act.
- **Withholding** is not detected, as before: a source or a carrier can serve the old root for
  ever. The mirror shows when it last read the index.
- **A hostile source.** Every read is bounded by the reader's settings: the root, a part, an
  info, the number of artifacts, each artifact by its kind's limit, infos per run. An `href` stays
  under the prefix by grammar, so the source cannot direct a request, or the upstream's
  credential, to another host or path; the host is the upstream's, already checked against
  `egress.hosts` (spec 0044). `meta` URLs are shown, never fetched by kista.
- **What a compromised channel key can now assert**, beyond signing binaries:
  - an issuer's key, so a forged report "from" any issuer. Before, the own kista pinned the
    issuer's key itself. The console therefore says "Report from <issuer>, as vouched for by
    <upstream>", and never "signature verified" alone;
  - metadata: a summary and links that mislead;
  - **not** a lifted revocation: a mirror lifts nothing by itself (an administrator does, spec
    0039), and a row that disappears only stops being due.
  Such a key can already serve any binary, so this widens what it says, not what it can run.
- **The push route.** The caller's right only admits the request. A document is stored only
  under a statement signed by a key a server administrator listed for that issuer in that tenant,
  so a tenant's administrator cannot make a document look like an issuer's. A replayed statement
  changes nothing and an older one is refused. The route contacts no address. A document is held
  in memory as an attachment is, under the same upload slots and size limit.
- **Rights at the download.** An info lists a document to everyone who sees the build: its
  existence, kind, size, date and signed title and summary are visible, its content only to those
  entitled. A tenant that must hide a document's existence does not hand it on.
- **Private names.** The root lists a private name only to a token holding `install` on it; a
  part and an artifact of a name outside the caller's view answer as a missing path, so no name,
  hash or count leaks. A view's signature is cached by the view's content.
- **Third-party text.** `description.yml` and `internal_extensions[]` are read as data under the
  checks an administrator's input passes; a cut summary is cut by kista, and marked derived.
- **Signing cost.** An info is signed when its content changes, a root once per view and change;
  neither per request.

## Testing

- **Unit**: the formats (member names, canonical form, a wrong domain, each bound); `href` (a
  scheme, a host, `..`, an encoded slash); `seq` (lower refused, equal taken); the effective
  metadata, member by member; the cut of a long description; a `description.yml` with `docs` as
  a string, with anchors, over the size; each new metadata member's checks; each setting replacing
  a constant.
- **Store suite**, three dialects: the new tables and columns, the migration that drops the
  feed tables and the verb, the document issuers, the stored `seq` under two writers.
- **Serve**: the info's access equal to the binary's; the root's views and their `ETag`s; a part
  and an artifact outside the view answered as missing; a suspended tenant; a passthrough channel.
- **Push**: each answer of the table; a statement under another issuer's key; an unlisted issuer;
  a body not held, then held; pushes out of order; a supersession and a withdrawal; a `v: 2`
  statement narrowing a held document; the quota.
- **Mirror**: against a fake source, each failure of step 6; a document withdrawn by absence; a
  full quota read again next run; `*` and revocations from the index; usage with and without the
  declaration, and `405`.
- **Wire fixtures** as above, read and made again by `internal/api/wire_test.go`.
- **End to end**:
  - a kista mirroring a kista: metadata, icon, a report for an unreleased build on the decision
    row, a withdrawal, a private name, a chain of three;
  - a kista mirroring a static tree made by `kista repo index`, with DuckDB installing from both;
  - a static tree with info files and no index; one with neither;
  - an own kista, a bundle, a site;
  - version skew (`cmd/kista/skew_test.go`): an info and a part of `v` 2, an unknown kind, an
    unknown member, an unknown state, a root of `v` 2, and the same files after the level is
    raised.

## Changes to earlier specs

- **0039**: the routes section (`-/revocations`, `-/names`) and "A kista remote" are replaced by
  the index; the rows, states, precedence, the switch and the lift stand. Status gains "changed
  by 0050".
- **0045**: "The default offer", "Handing received documents downstream", the quota hold under
  "Limits", the grant, `via`, `feed_answer_max`, `relay_stopped_at` and the one-feed rule are
  removed; "What a source must do" items 2 and 4 to 6 are restated for a push.
- **0046**: as the table under "Forward compatibility"; the fixtures list; "What spec 0045 and
  Enterest must respect" loses the relay.
- **0036**: the model gains four members; "Relaying metadata through a `repository` upstream"
  leaves its follow-ups; the limits become settings.
- **0012**: phase 1c's "`404` means the upstream takes no usage" gains the declaration, `405`
  and `501`.
- **0011**: phase 1b's feed route, feed client, verb and cursors are replaced by document
  issuers and the push route; statements, attestation keys and the intake checks stand.
- **0014**: feeds in plans and bundles are removed; a source gains `files`; one format.
- **0034**: "how a remote channel advertises its type" is the root's `package_type`.
- **0030**: the community sync also reads metadata; `core-extensions` prints descriptions.
- **0044**: a feed's host is gone from what `egress.hosts` checks; an `href` adds no host.
- **0048** (draft): dropped.

## Alternatives considered

- **Keep the feeds between kistas.** Two mechanisms for ever, the second one unusable by a
  static repository and configured apart.
- **Keep the pull client for outside issuers only.** It keeps the cursors, the waiting state, a
  feed's credential and egress host, and a feed protocol frozen for ever, for a case with no
  known user. The owner chose the push.
- **Push through the attach route, as the tenant's own document.** No new route, but the
  tenant's key would vouch for the issuer's words, and a tenant administrator's own upload would
  look the same downstream.
- **`-/meta` routes** (draft 0048): a fifth mechanism, and again only a kista can answer it.
- **A detached `.sig` file.** Two requests and two files that can be out of step.
- **The revocation in the info.** A build taken back has no path to carry it; see open question 1.
- **A revocations file of its own.** That is the part's `revoked` list, without the root's `seq`.
- **One info per extension, not per build.** It could not bind documents to a body, and a
  private build's documents would sit in a file a public caller reads.
- **One index file.** Signed whole for each view at every change; see "Why two levels".
- **Absolute `href`s.** A source could send the mirror, and its credential, anywhere.
- **Pinning issuers at the mirror.** It is the hand configuration this spec removes; the owner
  chose the channel's word.

## Open questions for the owner

1. **Revocations are rows of the signed index, not a member of the info.** A build taken back is
   served nowhere, so there is no file next to it. Keeping them in the info would mean serving
   infos of dead builds and listing replaced bodies in them. Recommended: as written.
2. **`install` by token downloads the administrators' documents that are handed on.** With the
   `feed` verb gone, nothing else tells a mirror's credential from a node's, and a node's token
   holds `install` too. Recommended: accept; a tenant that minds does not hand the issuer on. The
   alternative is a new grant for one route.
3. **Handing on is a switch per upstream and per document issuer, off by default**, as `export`
   was. The info is now the only way a received document leaves a tenant, so this switch is the
   whole decision. Recommended: keep it deliberate; Enterest sets it at provisioning; metadata is
   always passed on.
4. **A server administrator lists a tenant's document issuers.** Recommended: yes; a tenant's
   administrators only read them and switch `hand_on`.
5. **Usage is posted only when the index declares it.** Recommended: yes.
6. **A long community description is cut**, not skipped. Recommended: cut.
7. **Core summaries come through `version add -core-extensions`**, because the server never
   reads DuckDB's tree; the community sync stays off by default, so derived metadata appears
   only where it is switched on. Recommended: as written.
8. **A mirror keeps each source's info file** in the database (bounded by `info.max_size`), for
   bundles and for reading again after an upgrade. Recommended: yes.
9. **Popularity in `v0.2.0` or after?** The root reserves channel-level artifacts; reading and
   publishing weekly downloads is not built. Recommended: after the release.

## Follow-ups

- A long description as an artifact kind.
- The node agent reading the info (links and licence text at install time).
- **Popularity**, a channel-level artifact kind: weekly downloads by name. For a community
  mirror, from `https://community-extensions.duckdb.org/downloads-last-week.json` (a JSON object
  of name to count with a `_last_update` member, about 7 KiB, refreshed daily, with `ETag`; the
  counts are CDN downloads, CI and mirrors included). A kista publishing its own counts (spec
  0010's counters, never for a private name) and the catalogue showing them belong to the same
  step.
