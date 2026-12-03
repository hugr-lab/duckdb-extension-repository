# Spec 0050: The info file: what a repository says about a build beyond its binary

- **Status**: draft
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

A kista connects to another repository in one way: as an ordinary upstream, an address and, for
private content, a token. That is so for DuckDB's repositories, a static tree on a web server and
another kista alike, an organisation's own kista mirroring its Enterest tenant included.
Everything a mirror takes beyond the binaries comes from one small tree of files under the
source's prefix, with one signature at its root:

1. a **channel index**: a signed root that lists the channel's names, and a part per name with
   its builds and the builds the channel took back;
2. an **info file** next to each build, `<name>.info.json`, bound by its hash in the part: the
   entry's metadata (summary, links, licence text), an icon, and the documents about the build
   (reports, SBOMs), each with its issuer's signed statement.

A source without an index is mirrored as today: binaries only. **Feeds are removed**: the relay
of spec 0045, `via` feeds, the feed route a kista serves, the `feed` grant, and the feed client
with its cursors. A document signed by an outside issuer (Enterest's reports) is **pushed** into
a tenant through the API. `-/names` and `-/revocations` (spec 0039) are removed: the index
replaces them. A mirror of DuckDB's community or core repository, which has no index, fills the
metadata from DuckDB's own sources, and from there it travels like any other.

This is possible because `v0.2.0` is the first release with a compatibility promise (spec 0046):
nothing released reads what is removed. Draft spec 0048 is dropped: its metadata relay and its
package type on the wire are here, its credentials are spec 0049.

### Decisions (the owner's, 2026-12-03)

- One ordinary upstream; a signed info next to the build; no index, binaries only; feeds removed.
- **Only the root is signed.** A part is bound by its hash in the root, an info by its hash in
  its part. An info cannot be verified without the index.
- **Whoever may install a build may read its documents.** No separate grant, no second variant
  of an info by audience. For a public build that includes anonymous callers.
- An outside issuer pushes through a new route; the feed client goes entirely.
- A long community description is cut, not skipped. Popularity (weekly downloads) is after the
  release, and nothing is reserved for it now.

## Problem

Checked in the code at `f6ba7e6`.

- **Each thing a mirror takes has its own mechanism.** Binaries by path (spec 0009). Names by
  `-/names` and revocations by `-/revocations` (`internal/serve/route.go:91-102`,
  `internal/upstream/names.go`, `internal/upstream/revocations.go`). Documents by a feed with its
  own URL, credential, pinned keys, cursors and grant, and for an own kista by a relay
  (`internal/attachment/client.go`, `relay.go`). Licences by `-/licenses`
  (`internal/licenses/relay.go`). Icons and summaries by nothing at all.
- **None of it works with a repository that is not a kista.** A static tree cannot answer a paged
  route or a `POST`. The revocations switch and `*` are refused on a source that is not a kista
  (`internal/upstream/revocations.go:552-562`, `internal/upstream/upstream.go:857-864`).
- **An own kista is configured three times** for one Enterest tenant: an upstream, a `via` feed
  with Enterest's key pinned by hand, and a credential holding `feed` beside `install`.
- **An entry has an icon and 160 characters** (`internal/store/entrymeta.go:15-30`): no
  documentation link, homepage, source repository or licence text.
- **A community or core mirror shows bare names.** kista reads `description.yml` of
  duckdb/community-extensions for the name only (`ymlNameRE`,
  `internal/duckdbsrc/duckdbsrc.go:38`), and the descriptions in DuckDB's `internal_extensions[]`
  not at all (`defaultRE`, `:34`).
- **Usage sent to a static source fails daily.** `internal/usage/forward.go:325-328` takes `404`
  as "takes no usage" and any other status as a failure.
- **Limits are constants**: the icon's size and sides (`internal/icon/icon.go:22-24`), the
  summary's 160 code points (`internal/release/meta.go:28`).

### What "feed" is today

| Part | Code | After this spec |
| --- | --- | --- |
| **The feed client**: a tenant pulls signed statements and their documents from an issuer's URL | `internal/attachment/client.go`, `runner.go`; `feeds`, `feed_keys`, `feed_channels`, `feed_cursors` | removed; its intake checks stay, behind a push route and the mirror |
| **The feed route a kista serves**, to holders of `feed` | `internal/attachment/feed.go:147-306`, `internal/api/feeds.go:124-153`, `internal/authz/authz.go:64` | removed |
| **Handing on**: the relay, `via`, `export`, feeds in bundles | `relay.go`, `bundleimport.go`, `internal/upstream/exportfeeds.go`, `importfeeds.go`, `internal/bundle/feeds.go`, `internal/store/feedkeep.go` | removed; documents travel in the info |

The feed client is today the only way a document signed by an outside issuer enters a tenant.
The attach route (`internal/api/api.go:705-708`, `internal/attachment/service.go:99-200`) stores
a tenant's or a publisher's **own** document: it takes no statement, records no issuer, and
refuses to supersede a document that has one (`:153`). What it already does is attach to any
build the tenant holds, one no channel has taken included (`TouchBuild` reads `builds`,
`internal/store/attachments.go:85`). So a push route is new, and its checks are the feed
client's own (`run.store`, `internal/attachment/client.go:1191`).

## Design

### The files

All under the channel's prefix. `-` is no DuckDB version, extension name or `.well-known`
(`internal/serve/route.go:82-83`).

```text
<prefix>/-/index.info.json                                   the root, signed
<prefix>/-/index/<name>.info.json                            a name's part
<prefix>/<duckdb_version>/<platform>/<name>.info.json        a build's info, in both layouts
<prefix>/<name>/<version>/<duckdb_version>/<platform>/<name>.info.json
<prefix>/-/artifacts/<name>/<sha256>                         an icon or a document
```

For any package type (spec 0034) the info is `<name>.info.json` beside the build's file,
wherever that type's layout puts it.

**The root** is the one signed file: the payload's exact bytes and the signature over them, as a
feed sends a statement (`attachment.WireStatement`, `internal/attachment/feed.go:122-126`).

```json
{ "payload": "<base64>", "key": "<fingerprint>", "signature": "<base64>" }
```

The payload is JSON in RFC 8785 form with integers only (`attachment.Canonicalize`,
`internal/attachment/statement.go:86`). The signature is RSA PKCS#1 v1.5 over SHA-256 of
`kista-index-v1\0` followed by the payload: the statement's scheme (`:195-203`) with a domain of
its own. The channel's serving key signs; its other input is a hash over an extension's chunk
digests, a different structure, so one cannot stand for the other.

```json
{ "v": 1, "package_type": "duckdb_extension", "issued_at": "2026-12-03T10:00:00Z",
  "names": [ { "name": "acl", "sha256": "<of the part's bytes>" } ],
  "issuers": [ { "issuer": "https://…/api/v1/tenants/acme", "keys": [ { "public_key": "<base64 DER>" } ] } ] }
```

- `package_type` is what draft 0048 wanted on `-/revocations`: a mirror refuses a source whose
  type is not its home channel's.
- `issuers` are the public keys of the statements the channel's infos carry, once for the
  channel. A reader computes each key's fingerprint itself and takes RSA of at least 2,048 bits.
- `partial: true` is written by a suspended tenant (below): the list of names is not complete.

**A part** and **an info** are plain JSON, under spec 0046's member-name rule.

```json
{ "v": 1, "name": "acl",
  "builds":  [ { "version": "1.4.2", "platform": "linux_amd64", "body_hash": "<64 hex>",
                 "info": "<sha256 of the info's bytes>", "href": "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json" } ],
  "revoked": [ { "version": "1.4.1", "platform": "linux_amd64", "body_hash": "…",
                 "state": "withdrawn", "reason": "…" } ] }
```

```json
{ "v": 1, "name": "acl", "version": "1.4.2", "platform": "linux_amd64", "body_hash": "<64 hex>",
  "meta": { "summary": "…", "docs": "https://…", "homepage": "https://…", "repository": "https://…",
            "license": "Apache-2.0" },
  "artifacts": [
    { "kind": "icon", "media_type": "image/png", "href": "-/artifacts/acl/<sha256>", "sha256": "…", "size": 4096 },
    { "kind": "report", "media_type": "application/vnd.kista.report+json", "href": "-/artifacts/acl/<sha256>",
      "sha256": "…", "size": 81234, "statement": "<base64>", "signature": "<base64>" },
    { "kind": "withdrawal", "statement": "<base64>", "signature": "<base64>" } ] }
```

- **`revoked` rows** are today's `release.RevokedRow` (`internal/release/revocations.go:15-22`),
  with spec 0039's states and precedence. They are in the part, not in the info: a build the
  channel took back is served at no path (`Flat` takes active releases, `Versioned` active and
  deprecated, `internal/release/resolve.go:193`, `:210`), so there is no file next to it.
- **No DuckDB version in the info.** One build serves several (`release.Serves`,
  `resolve.go:119-136`), so the same info is at each of its paths.
- **`meta`** is the entry's: text and addresses only, every member optional. `summary` and
  `license` are plain text under the summary's character rules (`release.CheckSummary`); `docs`,
  `homepage`, `repository` are absolute `https` URLs without credentials. A writer puts the same
  `meta` and icon in every info of a name. A reader takes the entry's from the info of the
  highest version it read (`store.CompareVersions`). See open question 2.
- **A document** (spec 0011's kinds and 0045's `report`) carries the statement its issuer
  signed, unchanged in format. `sha256` and `size` must be the statement's `content_hash` and
  `size`, and the statement's `body_hash` the info's.
- **A `withdrawal`** is the issuer's signed withdrawal statement, listed for as long as the
  source holds the withdrawn record. It has no content.
- **Absence means nothing.** A document, a build or a name that a newer file no longer lists
  keeps its state at the reader. A document goes only by its issuer's withdrawal; a re-issue is
  seen by `supersedes`. A writer may therefore cut a list at a bound without harm: it lists
  withdrawals first, then heads newest first, and shows its administrators what it left out.
- **An `href`**, in a part or an info, is relative to the repository's prefix, never to the
  file's own address and never absolute: at most 512 bytes, segments of `[A-Za-z0-9._+-]`, no
  `.` or `..`, no scheme, host or query. An info's ends in `/<name>.info.json`; an artifact's
  begins with `-/artifacts/`; any other is skipped as an unknown kind is. A reader follows no
  redirect (`internal/egress/client.go:110`) and reads no more than the declared `size` before
  hashing. The 512 bytes and a statement's 16 KiB (`attachment.MaxStatement`) are the format's,
  the same for every reader and writer; every other bound is a setting (below).
- Licences are not mentioned: `-/licenses` stays as it is (specs 0012, 0035).

### What a kista serves

For a **signed** channel; a passthrough channel has no key of its own and answers these as
missing paths.

| Route | Who is answered |
| --- | --- |
| `GET <prefix>/-/index.info.json` | anyone: the root in the caller's view |
| `GET <prefix>/-/index/<name>.info.json` | the public part; the whole part to a token holding `install` on the name; a name with nothing in the caller's view is a missing path |
| `GET <dir>/<name>.info.json` | as the binary at that path (`Handler.decide`, `internal/serve/handler.go:624`); no fetch on a miss in a lazy or pull-through channel: a build not held has no info |
| `GET <prefix>/-/artifacts/<name>/<sha256>` | whoever is served an info of the name that lists it |

- **Views.** A caller sees the public builds, and the private ones of the names it holds
  `install` on (`internal/serve/revocations.go:31-49`). A part has two variants, public and
  whole; a root lists, per name, the variant's hash for that caller.
- **A token that is presented and not accepted is `401`** on the index and part routes, never
  the public view. DuckDB does not call them. A mirror whose token expired must not read a
  shorter, validly signed list.
- **Nothing is stored and nothing is signed per build.** Parts and infos are computed from the
  channel's snapshot when an index route is first asked after the snapshot changed, never by a
  binary request: three reads over the channel's builds (the documents offered, the entries'
  effective metadata, the issuers' keys), kept with the snapshot as `RevokedIndex` is. Their
  bytes are canonical JSON, so every replica computes the same hashes.
- **When the root is signed**: once per replica, view and content, on the first request for it;
  the signed bytes are kept in memory (`info.views` roots at most, the least used dropped). The
  `ETag` is of the payload without `issued_at`, so replicas agree on it and a request that is
  unchanged for the caller is `304` wherever it lands. The public view's content holds public
  names only: a private change does not move it.
- **What changes a part or a root**, each moving the snapshot of the channels it touches, as a
  block does (`BumpUpstreamBodyChannels`, `internal/store/revocations.go:245`):

| Input | Moves |
| --- | --- |
| a release, yank, withdrawal, block, selection | as today |
| a metadata write; received metadata applied by a run | the channels serving the name |
| a document offered, re-stated, withdrawn, removed or collected (spec 0016) | the channels holding the body |
| a document issuer added, changed, its keys or `offered`; an attestation key | the tenant's channels |
| the derived metadata (below) | a server-wide version in the snapshot's key, as the reserved names' is |
| configuration (`metadata.*`, `info.*`, the documentation addresses) | a digest of them in the snapshot's key; read at start |
| the serving key | the root is signed again; no content changes |

- **Two replicas on different releases or configuration** may compute different content. Each
  serves its own, signed once; a mirror takes the newer and reports the older as a problem
  (below), and nothing is written or raised on either side. It ends when the replicas agree.
- **Headers.** Index files and infos: `Cache-Control: private, no-cache`, `Vary: Authorization`
  (an info of a public build: the binary's). An artifact: its kind's canonical media type, never
  `text/html`; `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff`,
  `Content-Security-Policy: sandbox`, as the API's download sets
  (`internal/api/attachments.go:165-172`); `public, no-cache` under a public build, else
  `private, no-store`.
- **Which documents are listed**: of the build's documents, those **offered**. A tenant's own
  document by its per-document flag (today's `feedable`, renamed `offered`), which signs its
  statement with the tenant's attestation key (`internal/attachment/feed.go:62`; it needs
  `serve.public_url`). A pushed document when its issuer is `offered` (below). A document that
  came through an upstream's index is offered like everything else of that upstream. A statement
  goes unchanged through any number of kistas.
- A **suspended** tenant answers the index only to a token holding `install` on a name, with
  `partial: true`, `revoked` rows and no builds: it still takes things away (spec 0039).

### A static repository

`kista repo index -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]`, beside
`kista ext` and `kista bundle` (`cmd/kista/main.go:40-56`). No server, no database, no previous
output: the root's `issued_at` is the time of the run, so a tree built from a clean checkout in
CI is in order.

- It reads the tree's extension files and writes an info next to each, the parts and the root.
- It **does not sign extensions**: they must already carry a signature of the same key (by
  hugr-lab/extension-ci-tools, or downloaded from a kista). It checks each and refuses a tree
  with a file that does not verify. Someone whose builds are DuckDB-signed cannot use it.
- It writes `.well-known/duckdb-extension-repo.json` with the key when the tree has none, and
  refuses a tree whose file does not list the key. One key, one tree.
- `-key` takes what a channel key's registration takes: a key file, or a key source's reference.
- `-meta` is YAML by name (`summary`, `docs`, `homepage`, `repository`, `license`, `icon`: a
  path); `-revoked` is YAML rows of a part's `revoked`. Both formats are part of the promise.
- It carries no documents: a static tree has no issuer.
- **Upload order**: artifacts and infos, then parts, the root last.

### What a mirror does

**The index pass.** Every `repository` upstream has one, in every mode. For a mirror it is the
first step of each run, where the revocation pass is today
(`internal/upstream/revocations.go:211`). A pull-through upstream, which has no runs
(`internal/store/upstreams.go:1042-1043`), gets the pass alone at `upstreams.interval`. A build
a lazy or pull-through upstream fetches at a request gets its info at the next pass, never
inside the request.

1. **The root** is asked for with the stored `ETag` and the upstream's credential, and verified
   with the keys the upstream pins (`internal/upstream/pull.go:535-570`).
2. **Order.** A root older (`issued_at`) than the stored one, with other content, is not applied.
   One with the same content is the same root.
3. **Parts** are read for the names the upstream takes and whose hash differs from the one
   applied, and checked against the root. With `*`, the root's names are what `discover` takes
   (`internal/upstream/names.go:97`), under `limits.ceilings.discovered_names`.
4. **Revocations.** `revoked` rows go through `storeRevocations` and `applyRevocations`
   unchanged (`revocations.go:280`, `:376`). An unknown state is a yank (spec 0046).
5. **Infos** are read for the builds the upstream holds whose `info` hash is not the one
   applied, and checked against the part.
6. **Applying an info**: its name, version, platform and `body_hash` are the held build's. Then
   - `meta` becomes the entry's **received** metadata, each member under the checks an
     administrator's write passes, with one difference: a `summary` or `license` over this
     kista's limit is cut (the rule for a derived one, below), a URL over it is left out;
   - an icon is fetched and passes `icon.Check`;
   - a document's statement is verified and stored by the intake a pushed document goes through
     (below), for `administrators` in this tenant's API and console, as a feed's was;
   - a `withdrawal` marks its target.

**What each failure does.**

| What | Outcome |
| --- | --- |
| `404` on the root, from a source that never had an index (also `403`, without a credential: an object store's answer for a missing key) | no index: binaries only |
| the root missing, `401`, not verifying, older, of a higher `v`, or of another package type, at a source that had one | a problem of the pass, shown on the upstream with since when; nothing is forgotten, stored revocations stand, the next pass tries again. Never read as "no index" |
| a part or an info that does not match its hash (the source changed between two requests; a tree being uploaded) | the root is read again once, then the pass waits for the next one |
| a fetch that failed; a full document quota | that item again at the next pass |
| a check that will not pass later (an icon refused, an info over `info.max_size`, a statement that does not verify) | remembered with the info's hash and a stamp of the reader (its level and settings); read again only when one of them changes |
| an unknown kind, a part or info of a higher `v` | skipped and counted; read again after an upgrade (the stamp) |

- **The index pass never fails the run.** Binaries carry their own signature and are mirrored
  whatever the index does. This also holds after a source is restored from a backup or a tree is
  rebuilt: the next root it issues is newer, and no administrator resets anything.
- **A `304` does not lose work.** The upstream keeps, per name, the part's hash it applied and,
  per build, the info's hash wanted and applied; what is pending is taken up at every pass. An
  artifact already held by its hash is not fetched again. A pass reads at most
  `info.max_pass_size` bytes; the rest is next.
- **Complete means**: a verified root, not `partial`, read with an accepted credential or none.
  Only such a root removes a discovered name. A build absent from a part changes nothing.
- **Pacing**: `429` and `503` with `Retry-After` are honoured as today (spec 0032).
- **Freshness**: a revocation, a report or a metadata edit reaches a mirror at its next pass:
  `upstreams.interval`, 6 hours by default, 15 minutes at least
  (`internal/config/upstreams.go:85`, `:118`). Unchanged from `-/revocations`.

**What it serves on.** The mirror's own channel serves its own index: the entry's effective
metadata, and the documents it holds for the build. It signs its own root, as it re-signs the
binary; a chain has any length.

**Effective metadata**, member by member: the administrator's own write on the entry
(`entry_meta`, spec 0036) wins; else what was received or derived. The console shows which.

### Connecting an own kista

What an organisation's administrator does, in full:

1. a credential for the source (server configuration today; spec 0049, in this release, lets a
   tenant's administrator store it);
2. one upstream: the prefix, the channel key's fingerprint, the credential's name, and `*` or
   the names.

- **On by default for a new `repository` upstream**: applying revocations
  (`upstreams.revocations` is off by default today,
  `migrations/sqlite/0048_upstream_revocations.sql:12`); usage forwarding already is
  (`internal/store/upstreams.go:215-216`). Each keeps its off switch. Nothing else is switched.
- A source's console and `kista admin channel show` print one block to paste: prefix, key
  fingerprint, and the name a credential must cover.
- **A key rotation at the source.** The root is signed by the serving key, which a mirror must
  pin; so a rotation that its mirrors have not followed stops new revocations and metadata, not
  only new binaries. It is never silent: the upstream shows "the index is signed by a key this
  upstream does not pin" with the fingerprint, and what was applied stands. The procedure is
  spec 0003's: the new key is `trusted` and in `.well-known` first, mirrors pin it, then it is
  activated.

### Issuers, and who vouches for them

- **A tenant's document issuers**: a name, the issuer's identity (the URL its statements name as
  `issuer`), its public keys, and `offered`. A **server administrator** writes them
  (`…/tenants/{t}/document-issuers`, `kista admin document-issuer add|list|show|remove`); the
  tenant's administrators read them and switch `offered` (off when added). This is who vouches
  for a key now that no feed pins it: the server's operator, as for an attestation key (spec
  0011). A lone operator is both roles. Removing one removes its documents, and asks first.
- **A pinned key wins everywhere.** When the tenant lists an issuer, only its keys verify that
  issuer's statements, wherever they arrive; a root's `issuers` entry for it is ignored, and a
  statement that fails is a problem of the pass. The tenant's own identity
  (`attachment.Issuer`, `internal/attachment/feed.go:31`) is never taken from a root.
- **An upstream vouches only for issuers the tenant does not list**, with the keys its root
  gives.
- **A source touches only what it delivered.** A document is one row per (voucher, issuer,
  issuer's id), the voucher being the tenant's listed issuer or one upstream. A statement updates,
  supersedes or withdraws only a document of its own voucher; documents under two vouchers never
  replace, deduplicate or count against each other.
- **The label says who vouched**, on the row, the document and the report page's border: "Report
  from <issuer>, key listed by this server's administrator" or "…, on <upstream>'s word". A
  kista that serves a received document on vouches for its key in its own root: the next kista
  sees this kista's word, whatever stood behind it.

### Documents pushed by an issuer

```text
POST /api/v1/tenants/{t}/documents     {statement, signature, content}     (base64 each)
```

- **Who**: a principal holding `admin` on the tenant, a server administrator (the API's
  `pathAdmin`, `internal/api/api.go:558`), or **a signed request of a publisher of the tenant**
  (spec 0023), as the attach route admits one (`:707`). No new grant. The right admits the
  request; what is trusted is the statement's signature under a listed key.
- **The statement** is `kista-statement-v1`, unchanged, verified by `attachment.Verify`.
- **The body** must be one the tenant holds a build of, under any name, a catalogue build
  waiting for a decision included (`TouchBody`, `internal/store/feeds.go:872`). Spec 0045's
  summary on the "Needs a decision" row is fed by this.
- **`content`** is absent for a withdrawal, and may be absent when the tenant already holds a
  document of this issuer with the statement's `content_hash`: a report for eight platforms is
  one upload and eight statements.
- **The intake** is the feed client's, taken out of it: kind, media type, title, size and
  content hash against the statement, the document's own checks and summary, the heads limit
  per issuer, the tenant's quota of received documents, spec 0016's rule.
- **Later pushes.** A higher `seq` about a document held updates it (validity; audience, which
  only narrows). A new document supersedes by `supersedes`; one naming a document never
  received is kept as an unresolved link. A withdrawal marks its target. **A withdrawal that
  arrives before its document** stores a tombstone (issuer, id, `seq`, no content), so the
  document pushed afterwards is `stale`. Removing a pushed document keeps its tombstone too.
- **Repeats.** The same statement again is `200` and changes nothing.

| Answer | When | The pusher |
| --- | --- | --- |
| `201`, `200` | stored; updated, withdrawn, or the same again | is done |
| `400` `statement` | it does not verify, its issuer is not listed, a member is malformed, the content is not the statement's | fixes it |
| `409` `stale` | a `seq` below the one held for the document | is behind |
| `409` `not-held` | the tenant holds no build with the body (a withdrawal too) | pushes again when it does |
| `409` `content` | no content sent and none held | sends it |
| `409` `limits` | the heads limit or the quota (`ErrAttachmentQuota`, `internal/store/attachments.go:134`) | pushes again later |
| `413` | over `attachments.max_size` | sends less |
| `422` `unreadable`, with spec 0046's word | a kind, media type, document version or statement `v` this kista does not read | pushes again later |

- **Nothing waits inside kista**: a refused push leaves no row. So an operator sees one, the
  issuer's row keeps its last refusal (reason, time, a count), and the `document.push` event
  keeps the exact reason.
- A statement of a higher `v`, not for `readers`, about a document held narrows it before the
  `422` (`attachments.narrowed`, spec 0046).
- **No read of what a tenant holds per issuer** is added: a push is idempotent and, without
  content, about a kilobyte, so reconciling is pushing again.
- **The pull client is kept for no one.** An own kista behind a firewall that wants an issuer
  other than its upstream gets it through its upstream, or from a script on its side pushing.

### Usage going back

As implemented (spec 0012 phase 1c): daily, `POST <prefix>/-/usage`, for an upstream with a
credential and `usage: forward`. One change: `403`, `405` and `501` are "takes no usage", as
`404` is; the day is recorded as skipped. A wrong credential is seen where it matters, on the
upstream's run.

### Metadata: new members, where it comes from, and settings

`entry_meta` gains `docs`, `homepage`, `repository` and `license`. They are written and read
through spec 0036's route (`…/catalogue/{source}/extensions/{ext}/meta`,
`internal/api/api.go:778-780`), under its rights, its signed-write rule and its replace
semantics (the request carries the whole metadata), by `kista admin … meta` and the console's
entry form, and shown on the entry, on the decision row and in the index API. The console shows a
link with `rel="noopener noreferrer"` and its host in ASCII form.

| The entry's source | Its metadata |
| --- | --- |
| The tenant's own, or a publisher's (an organisation's own extensions; a developer's through Enterest) | written through that route by a tenant administrator or the publisher's signed request |
| A `repository` upstream with an index | received |
| A `community` upstream | derived from `description.yml` |
| A `core` upstream | derived from DuckDB's own description, and one configured documentation address |
| A `repository` upstream without an index | none |

The first kista in the chain puts the result into its infos. An administrator's own write on
the entry wins, member by member.

**Community.** A pass of its own, `metadata.community`, **on by default** and run only while
some tenant has a `community` upstream. It reads the tarball the reservation sync reads
(`reserved.community_sync.url`, `internal/reservedsync`), at its interval; the two share one
fetch when both are on. Reserving names stays the sync's own switch, off by default. When the
pass is off or fails (the tarball's host must be reachable), a community upstream's page says
that descriptions are not read, and why. Per `extensions/<name>/description.yml`, keyed by its
`extension.name` (measured on the 456 files of `main`, 2026-12-03):

| Member | From | Rule |
| --- | --- | --- |
| `summary` | `extension.description` (in all; median 91 characters, 75 over 160, longest 801) | cleaned as a summary; over the limit, **cut** at a word boundary with `…` |
| `repository` | `repo.github` (`owner/repo`, in all) | `https://github.com/<owner>/<repo>` when both parts are GitHub's grammar |
| `license` | `extension.license`, or `licence` (3 files) | plain text, not an SPDX id (`BSL 1.1`, `MIT OR Apache-2.0`, a sentence); cut the same way |
| `docs` | `docs.docs_url` when `https` (3 files), else `metadata.community.docs_url` with `{name}` | default `https://duckdb.org/community_extensions/extensions/{name}` |

No icon. The file describes the newest version, not necessarily the build mirrored.

**Core.** The server never fetches DuckDB's tree. `internal_extensions[]` in
`src/main/extension/extension_helper.cpp` holds `{"name", "description", linked}`; `kista
duckdb core-extensions <tag>` (`cmd/kista/duckdb.go:23-60`) now prints the description after the
name (the literal as written, escapes not interpreted). It reaches a server two ways: `kista
admin version add -core-extensions` (`cmd/kista/admin.go:713-732`), and the API's version
registration, which gains `core_descriptions: [{name, description}]` beside `core_extensions`
(`internal/api/manage.go:332-333`), so a hosted service that registers versions sends them. It
covers the extensions in that array (about 25). `docs` is one address for every core extension,
`metadata.core_docs_url`, default `https://duckdb.org/docs/stable/core_extensions/overview`:
DuckDB's pages have no regular address by name.

- Derived metadata is stored server-wide by (type, name) with the commit it came from, and
  composed when the entry's source is a `core` or `community` upstream. That it is derived is
  kept here and shown here ("from DuckDB's sources", with a link's host); downstream it is
  received metadata like any other.
- **`description.yml` is hostile input.** It is parsed with the YAML library the configuration
  uses (`go.yaml.in/yaml/v3`) into a fixed struct; a file over `info.max_size`, with an alias or
  a merge key, or that does not parse gives no metadata. `docs` may be a string or a mapping (7
  files have a string). Names are still reserved by today's regular expression, so no file can
  stop a reservation. Every value passes the administrator's checks; nothing is rendered.

**Settings.** No bound of this spec is a constant, apart from the two the format fixes. One
server setting each, no ceiling of its own:

| Key | Default | Bounds |
| --- | --- | --- |
| `metadata.summary_max` | 160 code points | replaces `release.MaxSummary` |
| `metadata.icon_max_size`, `icon_min_side`, `icon_max_side` | 256 KiB, 64, 512 | replace `icon.MaxBytes`, `MinSide`, `MaxSide`; the decode bound follows the side |
| `metadata.license_max`, `metadata.url_max` | 100 code points, 400 bytes | new |
| `info.max_size` | 1 MiB | a root, a part, an info, each; written and read |
| `info.max_pass_size` | 256 MiB | what one index pass reads |
| `info.views` | 256 | signed roots a replica keeps |

A document's size stays `attachments.max_size`; the heads and the documents a tenant holds stay
`limits.ceilings`. The console reads the metadata limits from the API instead of holding them
(`web/console/src/screens/Catalogue.tsx:302-319`). Along a chain one rule holds: text over the
local limit is cut, anything else over it is refused and remembered.

### Bundles

A bundle carries, for the cells it reports, what the **exporting channel serves** about them:
the part of each name and the info and artifacts of each build, as plain files.
`bundle.Source` gains one member, and the manifest binds every file as today:

```text
files: [ { path, size, sha256 } ]     paths relative to the source's prefix
```

- The files are the exporter's own channel's (its home channel for an upstream's cells, as its
  revocations are today, `internal/upstream/export.go:143-147`): its effective metadata and the
  documents it offers, by the rule above. There is no other way out, online or in a bundle.
- No root is carried: the manifest, signed by the bundle key, is what binds them, as it vouches
  for the revocations.
- The import applies each info with the mirror's code. A missing artifact is skipped and
  counted. Infos come for every cell, unchanged ones too, so a site that was upgraded reads them
  again from its next bundle.
- **Removed**: a plan's and a manifest's `feeds`, the batches (`internal/bundle/feeds.go`), a
  bundle-mode feed, what an export feed keeps.
- **Revocations stay a member of the source** (`manifest.go:158-162`). The split into
  `kista-bundle/v1` and `v2` and the plan's `accepts_revocations` go: one format, written once
  before the tag.
- Spec 0046's rules for `bundle.Decode` are unchanged.

### Forward compatibility

Spec 0046's five rules, on the new formats:

1. **Majors.** `v` in a root, a part and an info. The root's is not expected to rise while a
   `v0.2.x` mirror runs: the root grows by members.
2. **Unknown members are ignored**, in the wrapper, a payload, a part, an info and `meta`, under
   the member-name rule (`attachment.MemberNames`). So a later release may add what this one
   left out (a licence link, channel-level artifacts, a usage declaration) without a new major.
3. **One item waits.** A part or an info of a higher `v`, an artifact of an unknown kind or of a
   media type its kind does not take: skipped and counted. A root of a higher `v` is a problem of
   the index pass.
4. **Verify first.** Frozen in every major: the wrapper's three members; a root's `v`,
   `issued_at`, `names` with `name` and `sha256`; a part's `v`, `name`; an info's `v`, `name`,
   `version`, `platform`, `body_hash`.
5. **Unreadable is not absent**, and here absent is nothing either. A `revoked` row in an
   unknown state is a yank, as today.

**Taking again after an upgrade** needs no cursor: what was skipped is remembered with the
reader's stamp, and read again when the stamp changes.

| Part of 0046 | Now |
| --- | --- |
| The five rules, statements and `Verify`, licences, usage, the compatibility table | unchanged |
| The table "A verified statement": waits | the same words, as a skipped artifact at a mirror and a `422` to a pusher |
| The floor (administrators), a kind's floor (`report`), `attachments.narrowed` | unchanged; a mirror that meets a higher-`v` statement not for `readers` about a document it holds narrows it, as a feed's run did |
| "Waiting and taking again": `feed_cursors.waiting_from`, `waiting`, `waiting_why`, `reader_level`, the retake | removed: no cursor exists. The reader level is part of the mirror's stamp |
| "Export feeds and relays", level-0 states, a feed's `waiting` and `waiting_without_content` | removed with what they served |
| `"api": 1`, `errNewerAPI`, `SourceAhead.API`; `POST …/feed` reading `issuer`; a feed's and a plan's `kinds` | removed. An upstream's `older_than_source` stays, fed by the index pass |
| Migration 0054 | its `feed_cursors` columns go with the table; the dropped `CHECK` on kinds and `attachments.narrowed` stay |

### Data model

New or changed, three dialects; every per-tenant table joins spec 0019's deletion
(`internal/store/tenantdelete.go:178`, `:263-273`) and the store suite's list.

| Table | Content |
| --- | --- |
| `entry_meta` | + `docs`, `homepage`, `repository`, `license` |
| `entry_meta_received` | (tenant, type, source, name): the same members and an icon, from an upstream's info |
| `derived_meta` | server-wide, (type, name): summary, docs, repository, license, commit; and a version row |
| `document_issuers`, `document_issuer_keys` | a tenant's listed issuers, their public keys; the last refusal |
| `attachments` | `origin` is `tenant`, `publisher`, `issuer` or `upstream` (SQLite: a rebuild under `-- +foreign_keys_off`, as 0054 did); `attached_by` holds the listed issuer's or the upstream's id; unique on (tenant, `attached_by`, issuer, issuer's id) in place of `uq_attachments_issuer`; a tombstone is a row without content |
| `upstreams` | − `remote_kista` (SQL Server: its default `df_upstreams_remote_kista` first), `revocations_etag`; + the index's state, `ETag`, `issued_at`, last read and problem; `revocations` on for new rows |
| `upstream_issuer_keys` | the keys an upstream's last root vouched for, which this kista's own root lists |
| `upstream_parts`, `upstream_infos` | per name the part's hash applied; per build the info's hash and `href` wanted, the hash applied, the outcome and the reader's stamp |
| removed | `feeds`, `feed_keys`, `feed_channels`, `feed_cursors`, `feed_refusals`, `feed_kept`. Migration 0018's `attestation_keys`, `statements` and `statement_counters` stay |

- **Migrations** are new files; applied ones are not edited or squashed (development and bench
  databases exist). The one that drops the feed tables raises `min_reader`
  (`internal/store/migrate.go:35`), because an older replica would run feeds against tables that
  are gone; the additive ones do not.
- **The verb**: `verbs` is a space-separated column in `grants` and `package_group_grants`
  (`internal/store/auth.go:369`, `:430`, `:587`). The migration strips `feed` in each dialect,
  deletes a grant left with no verb, and one that became equal to another.
- **Existing feed documents** (`origin = 'feed'`) are deleted with their feeds; their objects
  are collected (spec 0016). No released kista holds any.
- **The collector** (spec 0016) loses `DeleteGoneFeedCursors`
  (`internal/blob/attachments.go:137-144`) and counts two new references: a received icon, and
  the kept tombstones.

### What is removed

| What | Where |
| --- | --- |
| Routes | `GET <prefix>/-/names`, `-/revocations`; `POST …/tenants/{t}/feed`, `GET …/feed/documents/{id}`; `…/tenants/{t}/feeds` and below (`internal/api/api.go:725-731`) |
| Grant | the verb `feed` (`internal/store/auth.go:34-38`, `internal/authz/authz.go:64`, `:303`, `:339`, the refusal text at `internal/tenants/auth.go:309`) |
| Configuration | `attachments.feed_interval`, `attachments.feed_answer_max`; `limits.ceilings.feed_kept`; `feeds` and `feed_keys` renamed for document issuers; a feed URL as a credential's prefix and as an egress host (`FeedURLs`, `internal/store/publishers.go:174`, `internal/app/egress.go:71`) |
| Go | `internal/attachment/client.go` but its intake, `runner.go`, `relay.go`, `bundleimport.go`, `docspool.go`, most of `feed.go`; `internal/store/feeds.go` but what issuers and the intake keep, `feedkeep.go`; `internal/upstream/names.go`'s read, `exportfeeds.go`, `importfeeds.go`, the reads in `revocations.go:95-205`, `probeKista`; `internal/bundle/feeds.go`; `internal/api/feeds.go` but the attestation keys; `internal/serve/names.go`, `revocations.go`; `internal/release/names.go`; the wiring in `internal/app/app.go:379-398`, `serve.go`. **Not** `internal/licenses/relay.go`: the licence relay stays |
| API members | an upload's `feeds` (`internal/api/uploads.go:107-115`); `remote_kista` (`internal/api/upstreams.go:48`, `revocations.go:69`) |
| CLI | `kista admin feed …`; `bundle plan -feed`, `bundle import -feed`, `bundle reset -feed`; the feed lines of `kista bundle inspect`; `remote kista:` in `upstream show` |
| Events | `feed.*`; the subject `feed:<name>` and actor `system:feed:…`; `bundle.reset`'s and `bundle.upload`'s feed members (`internal/audit/audit.go:246-247`, `:331`, `:351`). New: `document.push`, `document_issuer.add`, `.change`, `.remove` |
| Console | `Feeds.tsx` (a short list of document issuers takes its place); `feed` in the grant form (`Access.tsx:205`); the feeds read in `Decisions.tsx`; `remote_kista` in `Upstreams.tsx`; feeds in `BundleUploads.tsx`, `lib/upload.ts`, `types.ts` |
| Docs | the feed, relay and export text of `attachments.md`, `upstreams.md`, `deployment/air-gapped.md`, `access.md`, `api.md`, `compatibility.md`, `configuration.md`, `administration/commands.md`, `duckdb.md` (its route table), `observability.md`, `state.md`, `security.md`, `concepts.md`, `console.md`, `signing-keys.md`, `administration/key-rotation.md`, `administration/upgrading.md`; "the tenant's feed statements" in `deploy/azure-container-apps/main.bicep` and `deploy/azure-marketplace/createUiDefinition.json` |
| Fixtures | `names.json`, `revocations.json`, `feed-request.json`, `feed-answer.json`, `feed-document.json`, with `README.md` and `SHA256SUMS` |

**What stays of spec 0045**: the kind `report`, its summary, the sandboxed page and the download
rule; the vulnerabilities summaries; the console's row; a document for a build no channel has
taken. **What goes**: the feed offer, the relay, `via`, the one-feed-per-issuer rule, the grant,
the quota hold (a full quota now refuses a push and defers a mirror's document),
`attachments.feed_answer_max`, migration 0055's columns.

### Delivery

Each phase is a pull request with its reviews, its docs pages and its fixtures: a fixture is
added or removed in the phase that changes its reader or writer, since `TestWireFixtures` runs
at every phase (`internal/api/wire_test.go`). `main` works after each.

| Phase | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | `internal/info`: the formats, the root's signature, `href`. The new metadata members (API, CLI, console) and the `metadata.*`, `info.*` settings | 2,000 | 100 |
| 2 | Serving: root, parts, infos, artifacts; `kista repo index`. Fixtures gained: `index.json`, `index-part.json`, `info.json`, an icon. Docs: the formats, the static repository guide | 2,600 | 0 |
| 3 | The intake taken out of the feed client (it is bound to a feed's row and run: `client.go:1250`, `:1269`, `:1307-1318`, `:1343`); document issuers; the push route; vouchers on `attachments`. Fixture: `document-push.json` | 2,200 | 300 |
| 4 | The index pass in every mode: names, revocations, metadata, icons, documents; the defaults; usage's answers. `-/names`, `-/revocations`, their readers and fixtures removed | 2,800 | 1,500 |
| 5 | Bundles: `files`, feeds out of plans and manifests, one format; `bundle.kbundle` and `plan.json` made again. The feed tables stay: the online client still uses them | 1,000 | 3,000 |
| 6 | Feeds removed: the client, the feed route, the relay, the verb, the tables, the console screen, the CLI, their fixtures | 300 | 9,000 |
| 7 | Derived metadata for community and core | 1,200 | 0 |
| 8 | End-to-end cases, the skew test, the docs sweep, the amendments below | 800 | 100 |

About 12,900 lines written and 14,000 removed, tests included (roughly 5,500 and 5,500 outside
tests). `internal/api/compat_test.go` and `compat_more_test.go` are rewritten, not removed.
Between phases 4 and 6 a document can arrive by a feed, a push and an index, each under its own
voucher.

**For Enterest** (not part of this spec). Its spec 0018, "Delivery into kista (P3)", is
rewritten before it is built.

- *No longer needed*: a feed endpoint and its check of a credential per organisation; a feed and
  a pinned key per tenant; its host on tenants' egress lists; the feed in its specs 0012 (drift)
  and 0014 (reaping). Nothing is provisioned for the own kista.
- *To build*:
  1. a delivery ledger (tenant, body, document, issue: state, retry, back-off): the cursors moved
     to the pusher;
  2. a trigger: the tenant's events for a build that arrived, or a bounded poll of its
     catalogue; `409` `not-held` and `limits` go back into the ledger;
  3. the push itself, as its publisher's signed request, content once and a statement per body;
  4. issuer provisioning: itself as a document issuer of each entitled tenant, with its key and
     `offered`; a key rotation is a pass over the tenants. **When an entitlement ends it stops
     pushing and leaves the row**: delivered documents stay (its decision 14), and a later
     withdrawal still gets in;
  5. `docs`, `homepage`, `repository`, `license` in its own model and forms, written with the
     icon and summary: the route replaces the whole metadata, so a worker that omits them clears
     them;
  6. `core_descriptions` when it registers a DuckDB version; the community pass allowed to
     reach its tarball.
- *Changes what it promises*: in a tenant, whoever may install a build reads its reports
  (decision B), not only owners and administrators.

## Security

- **One signature.** The root is verified with the keys the upstream pins before anything is
  read. A part is bound by its hash in the root, an info by its hash in the part, an artifact by
  its hash in the info, a document also by its statement. An info alone proves nothing.
- **Bound to the body.** An info names the build's `body_hash`, and a statement the same hash;
  a mirror applies an info only to a build it holds with that hash, name, version and platform.
- **Replay.** A root older than the one applied, with other content, is not applied; so an old
  root cannot drop a revocation or a withdrawal the mirror has seen. Since absence means nothing,
  a replayed file can at most delay. A statement's `seq` and the tombstones keep an old
  statement from undoing a newer one, at a push and at a mirror.
- **Withholding** is not detected, as before: a source or a carrier can serve the old root for
  ever. The upstream shows when it last read the index and the root's `issued_at`.
- **Who reads a document** (the owner's decision): whoever may install the build. For a public
  build that is anyone, anonymous callers included, for every offered document whatever
  audience its statement names; a statement's `title` and `summary` are in the info itself. What
  protects a paid report is therefore only this: Enterest pushes it into entitled tenants, and a
  tenant chooses what it offers (a listed issuer is not offered until its administrators say
  so; an own document is offered one by one). A tenant that must not show a document does not
  offer it, or keeps the build private.
- **Issuers.** A statement is stored under a key the server's administrator listed, or on an
  upstream's word, and the two never mix: an upstream cannot speak for a listed issuer or for
  this tenant, cannot touch a document it did not deliver, and its documents are labelled as its
  word. A tenant administrator can add an upstream, so a tenant administrator **can** bring in
  a document "on <that upstream>'s word" naming any unlisted issuer; the label is what tells it
  from a listed one, here and (as this kista's word) downstream.
- **What a compromised channel key can assert**, beyond signing binaries: metadata that
  misleads, and documents in the name of any issuer its mirrors do not list. **Not** a lifted
  revocation: a mirror lifts nothing by itself (spec 0039); a row that disappears stops being
  due if something was applied or lifted of it, and is otherwise forgotten.
- **A hostile source.** Every file is bounded by `info.max_size`, a pass by
  `info.max_pass_size`, an artifact by its declared size and its kind's limit. An `href` stays
  under the prefix by grammar and no redirect is followed, so a source cannot send a request,
  or the upstream's credential, elsewhere; the host is the upstream's, already checked against
  `egress.hosts` (spec 0044). `meta` URLs are shown, never fetched by kista.
- **Views.** The root lists a private name only to a token holding `install` on it; a part and
  an artifact outside the caller's view answer as a missing path. The public root does not move
  on a private change. A refused token is `401`, never a narrower list.
- **The push route.** The caller's right only admits the request; a statement is stored only
  under a listed key. The same statement again changes nothing, an older one is refused. The
  route contacts no address. A statement names no recipient: a tenant administrator who has a
  listed issuer's genuine statement and document from elsewhere can push them into their own
  tenant. Entitlement is not in the signature.
- **Third-party text.** `description.yml` and `internal_extensions[]` are data under the checks
  an administrator's input passes.
- **Signing.** One signature per replica, view and content, kept in memory. A signer that is
  down delays new roots; mirrors keep what they applied.

## Testing

- **Unit**: the formats (member names, canonical form, a wrong domain, each bound); `href` (a
  scheme, a host, `..`, an encoded slash, the two shapes); root order (older with other content,
  older with the same); effective metadata; the cut of a long summary, derived and received; a
  `description.yml` with `docs` as a string, with an alias, over the size.
- **Store suite**, three dialects: the new tables; the verb stripped from both grant tables
  (a grant left empty, two made equal); the SQL Server default; the SQLite rebuild; tenant
  deletion over the new tables.
- **Serve**: an info's access equal to the binary's; the views and their `ETag`s; the public
  root unmoved by a private change; `401` for a refused token; a part and an artifact outside
  the view; a suspended tenant; a passthrough channel; an artifact's headers; no signing on a
  binary request.
- **Push**: each answer of the table; a publisher's signed request; a statement under another
  issuer's key; pushes out of order, "withdrawal, then its document" included; content absent
  with and without a held copy; a removed document's tombstone.
- **Mirror**, against a fake source: each row of the failures table; a root from a source that
  had none and one that lost it; a partial root; a listed issuer against a root that claims its
  identity; two upstreams delivering one document; a document that stops being listed (kept);
  a withdrawal; a pull-through upstream's pass; a `304` with pending infos.
- **Wire fixtures**, read and made again by `internal/api/wire_test.go`.
- **End to end**:
  - a kista mirroring a kista: metadata, icon, a report for an unreleased build on the decision
    row, a re-issue, a withdrawal, a private name, a key rotation at the source, a chain of
    three;
  - a kista mirroring a static tree made by `kista repo index` from a clean checkout, twice,
    with DuckDB installing from both;
  - a source without an index; a community mirror with the pass on and off;
  - an own kista, a bundle, a site;
  - skew (`cmd/kista/skew_test.go`): a part and an info of `v` 2, an unknown kind, member and
    state, a root of `v` 2, and the same files after the reader's stamp changes.

## Changes to earlier specs

- **0039**: the routes and "A kista remote" are replaced by the index; the rows, states,
  precedence, the switch (now on by default) and the lift stand.
- **0045**: "The default offer", "Handing received documents downstream", the grant, `via`,
  `feed_answer_max`, `relay_stopped_at`, the one-feed rule are removed. "The document quota
  holds, it does not refuse" is reversed. "What a source must do" is restated for a push.
- **0046**: the table under "Forward compatibility"; the fixtures; "What spec 0045 and Enterest
  must respect" loses the relay and the dash routes.
- **0036**: four members; "Relaying metadata through a `repository` upstream" leaves its
  follow-ups; the limits are settings.
- **0012**: phase 1c's `404` gains `403`, `405` and `501`.
- **0011**: phase 1b's feed route, feed client, verb and cursors are replaced by document
  issuers, the push route and offering; statements, attestation keys and the intake stand.
  `feedable` is `offered`.
- **0014**: feeds leave plans and bundles; a source gains `files`; one format.
- **0034**: "how a remote channel advertises its type" is the root's `package_type`.
- **0032**, **0009**: a lazy and a pull-through upstream have an index pass.
- **0030**: `core-extensions` prints descriptions; the tarball has a second reader.
- **0044**: a feed's host leaves what `egress.hosts` checks.
- **0019**, **0016**: the tables and references under "Data model".
- **0048** (draft): dropped.

## Alternatives considered

- **Keep feeds between kistas**, or **the pull client for outside issuers only**: two mechanisms
  for ever, the second unusable by a static repository; cursors, a credential, an egress host
  and a frozen feed protocol for a case with no known user.
- **Sign every info.** A signature per build at every metadata edit, on a remote signer, for a
  property (an info verifiable alone) nothing needs.
- **A counter (`seq`) for order.** A restore at the source or a tree rebuilt in CI goes
  backwards, and every mirror waits for a hand reset.
- **Withdrawal by absence.** A cut list, a switch or an entitlement's end would read as the
  issuer's retraction.
- **A grant of its own for reading documents**, with a second variant of each info: the owner
  chose one rule.
- **`-/meta` routes** (draft 0048); **a detached `.sig`**; **absolute `href`s**; **one index
  file** signed whole for each view; **the revocation in the info**, which a build taken back
  has no path for.
- **Push through the attach route, as the tenant's own document**: the tenant's key would vouch
  for the issuer's words.
- **A switch per upstream and per document for handing on**: three switches for one question;
  one remains, on the listed issuer.

## Open questions for the owner

1. **Revocations are rows of a part, not a member of the info.** A build taken back has no
   path. Recommended: as written.
2. **The entry's metadata and icon are in each build's info**, as agreed, with the rule "the
   highest version read wins". In the name's part instead, a metadata edit would change one
   file, not one per build, and a lazy mirror would show descriptions before the first install.
   Recommended: move them to the part.
3. **A listed issuer is not offered until the tenant's administrators switch it on** (Enterest
   does at provisioning). Without the switch every pushed document is public with a public
   build at once. Recommended: keep this one switch, off when added.
4. **The community metadata pass is on by default** once a tenant has a community upstream: an
   outbound read of GitHub's tarball nobody switched on. Recommended: yes, with the off switch.

## Follow-ups

- A long description (a README) as an artifact kind.
- Popularity: weekly downloads by name, as a channel-level list in the root. For a community
  mirror from `https://community-extensions.duckdb.org/downloads-last-week.json`; a kista's own
  counts (spec 0010's, never for a private name); the catalogue showing them.
- The node agent reading the info.
- A comparison of two issues of a report held (Enterest's spec 0018).
