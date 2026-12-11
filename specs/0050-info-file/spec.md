# Spec 0050: The info file: what a repository says about a build beyond its binary

- **Status**: accepted (2026-12-03; the owner's decisions of 2026-12-03; three reviews and a re-review applied); phase 1 implemented
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: phase 6's community pass reads `metadata.community.url` at `metadata.community.interval`, and restores its tarball reader (`internal/duckdbsrc`, removed) from git history; "reserving names stays the sync's own switch" and "names are still reserved" go. Core descriptions (`core_descriptions`, `kista duckdb core-extensions`): decided at phase 6.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: "Usage going back" is superseded (usage forwarding is removed); `license.public_warning` goes.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: "Issuers, and whose word a key is" and "Documents pushed by an issuer" are superseded (no document issuer, key or push route is built), and so is this spec's phase 3, whose removal of feeds spec 0053's phase 3 made (migration 0063 drops the feed tables with `statements`, `statement_counters` and `attestation_keys`). The formats lose what carried statements, which no writer wrote: the root's `issuers` and the info's `artifacts` (`info.Root.Issuers`, `info.Artifact` with `Bind`, `Skipped.Issuers`, `Skipped.Artifacts`); a reader ignores them as unknown members, and the documents an info lists come with spec 0053's phase 6. `internal/statement` goes: its `Timestamp`, `MemberNames` and `Canonicalize` (the index's canonical form) are `internal/info`'s.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-09, phase 5b-4): "Connecting an own kista" is a server administrator's: the public key from `GET /api/v1/credentials/client-key` (the server's one client key), a credential row at `POST /api/v1/credentials`, and an upstream naming it by its bare name.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, the plan of phase 5c): the block to paste is spec 0053's (Plan (phase 5c), 5c-7): a JSON object, `{"prefix": "https://…/<tenant>/<channel>", "keys": ["sha256:…"], "token_url": "https://…", "client_id": "…"}`, `prefix` and `keys` (the channel's active and trusted keys' fingerprints) required, `token_url` and `client_id` both or neither, any other member ignored; kista prints it on a signed channel's card and with `kista admin channel show`, which spec 0051's PR 5 adds.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-7): the console's New upstream parses the block (`web/console/src/lib/paste.ts`): `prefix` and `keys` fill the form, `token_url` and `client_id` name or make the credential row; an optional `v`, 1 when left out, any other refused (spec 0046), which a printer writes none of; any other member is ignored, a `null` one counts as left out, and values are trimmed. Its printers stay spec 0051's PR 5's.
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

A kista connects to another repository in one way: as an ordinary upstream, an address and, for
private content, a token. That is so for DuckDB's repositories, a static tree on a web server and
another kista alike, an organisation's own kista mirroring its Enterest tenant included.
Everything a mirror takes beyond the binaries comes from one small tree of files under the
source's prefix, the **index**, with one signature at its root:

1. the **root** lists the channel's names;
2. a **part** per name holds the entry's metadata (summary, icon, links, licence text), its
   builds, and the builds the channel took back;
3. an **info file** next to each build, `<name>.info.json`, holds the documents about that build
   (reports, SBOMs), each with its issuer's signed statement.

A source without an index is mirrored as today: binaries only. **Feeds are removed**: the relay
of spec 0045, `via` feeds, the feed route a kista serves, the `feed` grant, and the feed client
with its cursors. A document signed by an outside issuer (Enterest's reports) is **pushed** into
a tenant through the API. `-/names` and `-/revocations` (spec 0039) are removed: the index
replaces them. A mirror of DuckDB's community or core repository, which has no index, fills the
metadata from DuckDB's own sources, and from there it travels like any other.

`v0.2.0` is the first release with a compatibility promise (spec 0046): nothing released reads
what is removed. Draft spec 0048 is dropped: its metadata relay and its package type on the wire
are here, its credentials are spec 0049.

### Decisions (2026-12-03)

The owner's:

- One ordinary upstream; no index, binaries only; feeds removed, the feed client included.
- **Only the root is signed.** A part is bound by its hash in the root, an info by its hash in
  its part.
- **Whoever may install a build may read its documents.** No separate grant. For a public build
  that includes anonymous callers.
- An entry's metadata lives once, in the name's part. An info holds only what belongs to its
  build.
- An outside issuer pushes through a new route.
- A long community description is cut, not skipped. Popularity is after the release.

Taken in review:

- Revocations are rows of a part.
- A listed issuer's documents are not offered until switched on (Enterest does at provisioning).
- The community metadata pass is on by default once a tenant has a community upstream.
- Absence means nothing, and no file is ordered against an earlier one.

## Problem

Checked in the code at `f6ba7e6`.

- **Each thing a mirror takes has its own mechanism.** Binaries by path (spec 0009). Names by
  `-/names` and revocations by `-/revocations` (`internal/serve/route.go:91-102`). Documents by
  a feed with its own URL, credential, pinned keys, cursors and grant, and for an own kista by a
  relay (`internal/attachment/client.go`, `relay.go`). Icons and summaries by nothing at all.
- **None of it works with a repository that is not a kista.** A static tree cannot answer a
  paged route or a `POST`; the revocations switch and `*` are refused on such a source
  (`internal/upstream/revocations.go:552-562`, `internal/upstream/upstream.go:857-864`).
- **An own kista is configured three times** for one Enterest tenant: an upstream, a `via` feed
  with Enterest's key pinned by hand, and a credential holding `feed` beside `install`.
- **An entry has an icon and 160 characters** (`internal/store/entrymeta.go:15-30`).
- **A community or core mirror shows bare names**: `description.yml` is read for the name only
  (`ymlNameRE`, `internal/duckdbsrc/duckdbsrc.go:38`), DuckDB's own descriptions not at all
  (`defaultRE`, `:34`).
- **Usage sent to a static source fails daily** (`internal/usage/forward.go:325-328`).
- **Limits are constants** (`internal/icon/icon.go:22-24`, `internal/release/meta.go:28`).
- **Only the feed client brings in a document signed by an outside issuer.** The attach route
  (`internal/api/api.go:705-708`, `internal/attachment/service.go:99-200`) stores a tenant's or
  a publisher's own document: no statement, no issuer (`:153`). So a push route is new; its
  checks are the feed client's (`run.store`, `internal/attachment/client.go:1191`).

## Design

### The files

All under the channel's prefix; `-` is no DuckDB version, extension name or `.well-known`
(`internal/serve/route.go:82-83`).

```text
<prefix>/-/index.info.json                 the root, signed
<prefix>/-/index/<name>.info.json          a name's part
<dir of the build's file>/<name>.info.json a build's info, in both layouts
<prefix>/-/artifacts/<name>/<sha256>       an icon or a document
```

For any package type (spec 0034) the info is `<name>.info.json` beside the build's file.

**The root** is the one signed file: the payload's exact bytes and the signature over them, as a
feed sends a statement (`attachment.WireStatement`, `internal/attachment/feed.go:122-126`).

```json
{ "payload": "<base64>", "key": "<fingerprint>", "signature": "<base64>" }
```

The payload is JSON in RFC 8785 form with integers only (`attachment.Canonicalize`,
`internal/attachment/statement.go:86`); the signature is RSA PKCS#1 v1.5 over SHA-256 of
`kista-index-v1\0` followed by it, the statement's scheme (`:195-203`) with its own domain. The
channel's serving key signs. Its other input is a hash over an extension's chunk digests, a
different structure.

```json
{ "v": 1, "package_type": "duckdb_extension", "issued_at": "2026-12-03T10:00:00Z",
  "names": [ { "name": "acl", "sha256": "<of the part's bytes>" } ],
  "issuers": [ { "issuer": "https://…/api/v1/tenants/acme", "keys": [ { "public_key": "<base64 DER>" } ] } ] }
```

- `package_type`: a mirror refuses a source whose type is not its home channel's.
- `issuers`: the public keys of the statements in **this view's** infos. A reader computes each
  fingerprint itself and takes RSA of 2,048 to 4,096 bits (the upper bound keeps a root from making
  each verification as costly as it likes). A statement's signature is as long as its key: the
  256 bytes of an extension's signature are DuckDB's rule, not a statement's.
- `package_type` is `[a-z][a-z0-9_]{0,31}`, the grammar of every type's name; `issued_at` is
  written in UTC to the second, so two replicas write one form.
- `partial: true`: the names are not all of them (a suspended tenant).
- `issued_at` orders nothing. It says when the source last signed, and is shown.

**A part** and **an info** are plain JSON under spec 0046's member-name rule.

```json
{ "v": 1, "name": "acl",
  "revoked": [ { "version": "1.4.1", "platform": "linux_amd64", "body_hash": "…", "state": "withdrawn", "reason": "…" } ],
  "meta": { "summary": "…", "docs": "https://…", "homepage": "https://…", "repository": "https://…", "license": "Apache-2.0" },
  "icon": { "href": "-/artifacts/acl/<sha256>", "sha256": "…", "size": 4096 },
  "builds": [ { "version": "1.4.2", "platform": "linux_amd64", "body_hash": "<64 hex>",
                "info": "<sha256 of the info's bytes>", "href": "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json" } ] }
```

```json
{ "v": 1, "name": "acl", "version": "1.4.2", "platform": "linux_amd64", "body_hash": "<64 hex>",
  "artifacts": [
    { "kind": "withdrawal", "statement": "<base64>", "signature": "<base64>" },
    { "kind": "report", "media_type": "application/vnd.kista.report+json", "href": "-/artifacts/acl/<sha256>",
      "sha256": "…", "size": 81234, "statement": "<base64>", "signature": "<base64>" } ] }
```

- **`revoked`** rows are today's `release.RevokedRow` (`internal/release/revocations.go:15-22`),
  with spec 0039's states and precedence. A row is read by its own frozen members: `version`,
  `platform`, `body_hash`, `state`; `reason` is not frozen, and one that does not read is an empty
  reason. A writer words a state as `[a-z][a-z0-9_-]{0,15}`. A build the channel took back is served at no path
  (`Flat` takes active releases, `Versioned` active and deprecated,
  `internal/release/resolve.go:193`, `:210`), so no file next to it could say so.
- **`builds`** are those the channel serves at a path; a build without an info has no `info`.
- **`meta`**: text and addresses only, every member optional. `summary` and `license` are plain
  text under the summary's character rules (`release.CheckSummary`); `docs`, `homepage`,
  `repository` are absolute `https` URLs without credentials. The icon is a PNG (spec 0036).
- **A document** (spec 0011's kinds and 0045's `report`) carries the statement its issuer
  signed, unchanged. `kind`, `media_type`, `sha256` and `size` must be the statement's `kind`,
  `media_type`, `content_hash` and `size` (the unsigned row cannot relabel a signed document), and
  the statement's `body_hash` the info's. One build serves several DuckDB versions
  (`release.Serves`, `resolve.go:119-136`), so an info names none and is the same at each path.
- **A `withdrawal`** is the issuer's signed withdrawal statement, listed for as long as the
  source holds its record. What a row is, is its signed statement's word: a row whose statement
  withdraws is a withdrawal whatever kind it names and whatever sits beside it; a row of the kind
  `withdrawal` whose statement does not withdraw is refused.
- **Absence means nothing.** What a newer file no longer lists keeps its state at the reader. A
  document goes only by its issuer's withdrawal; a re-issue is seen by `supersedes`.
- **Sizes.** A root, a part and an info are each at most 4 MiB, an `href` 512 bytes, a statement
  16 KiB (`attachment.MaxStatement`): the format's, the same for every reader and writer, so no
  setting on either side can stop a revocation or a withdrawal. A writer that cannot fit a root,
  a part's `revoked` rows or an info's withdrawals **refuses to serve that file** and shows its
  administrators why; it never cuts them. What it may cut, in this order: an info's documents
  (oldest heads first, down to its `info.max_size`), then a part's `builds`.
- **An `href`** is relative to the repository's prefix, never to the file's own address and
  never absolute: segments of `[A-Za-z0-9._+-]`, no `.` or `..`, no scheme, host or query. An
  info's ends in `/<name>.info.json` and is not under `-/` (an info is beside its build); an
  artifact's begins with `-/artifacts/`; any other is skipped. A reader follows no redirect (`internal/egress/client.go:110`) and reads no more than
  the declared `size` before hashing.
- Licences are not mentioned: `-/licenses` stays (specs 0012, 0035).

### What a kista serves

For a **signed** channel; a passthrough channel has no key of its own and answers these as
missing paths.

| Route | Who is answered |
| --- | --- |
| `GET <prefix>/-/index.info.json` | anyone: the root in the caller's view |
| `GET <prefix>/-/index/<name>.info.json` | the public part; the whole part to a token holding `install` on the name; a name with nothing in the caller's view is a missing path |
| `GET <dir>/<name>.info.json` | as the binary at that path (`Handler.decide`, `internal/serve/handler.go:624`); no fetch on a miss |
| `GET <prefix>/-/artifacts/<name>/<sha256>` | whoever is served a part or an info of the name that lists it |

- **Views.** A caller sees the public builds, and the private ones of the names it holds
  `install` on (`internal/serve/revocations.go:31-49`). A part has two variants, public and
  whole; a root lists, per name, the hash of the caller's variant.
- **A token presented and not accepted is `401`** on the root and part routes, never the public
  view (DuckDB does not call them). A server token and a retired API key are no token, as today;
  a failed read of the tenant's grants is `503`.
- **Nothing is stored and nothing is signed per build.** A name's part and infos are computed
  from the channel's snapshot, the entry's effective metadata, the documents listed (below) and
  their keys, as canonical JSON, so every replica computes the same hashes. They are kept in
  memory and computed again only for a name something touched.
- **What moves them.** A release, yank, withdrawal, block or selection moves the snapshot, as
  today. Everything else moves a counter of its own, `channels.info_version`, and marks the name
  (`channel_info_names`): a metadata write, received metadata applied, a document listed,
  re-stated, withdrawn, removed or collected, a listed issuer's keys or switch, an attestation
  key. The binary snapshot is not rebuilt for a document. Derived metadata and the settings that
  shape a part are a version and a digest in the same key.
- **When the root is signed**: by a replica, for a view's current content, on the first request
  for it; and again once its copy is older than `info.root_age` (24 hours), so `issued_at` shows
  a live source. One signed root per view is kept, in memory, `info.root_cache` bytes in all (64
  MiB), the least used dropped. The `ETag` is of the payload without `issued_at`: replicas agree
  on it, and re-signing moves nothing a mirror reads. The public view holds public names and
  their issuers only: a private change does not move it.
- **Headers.** A token's view: `private, no-cache`, `Vary: Authorization`; the public view and
  what is under a public build: the binary's. An artifact: its kind's canonical media type,
  never `text/html`; `Content-Disposition: attachment`, `nosniff`, `Content-Security-Policy:
  sandbox`, as the API's download sets (`internal/api/attachments.go:165-172`).
- A **suspended** tenant answers the index only to a token holding `install` on a name (anyone
  else: `404`), with `partial: true`, `revoked` rows and no builds: it still takes things away.

**Which documents an info lists.** Three switches of three kinds, one word each:

| The document | Listed when | Switching it off |
| --- | --- | --- |
| The tenant's own or a publisher's | it is **shared**: its per-document flag (today's `feedable`, renamed), which signs its statement with the tenant's attestation key (`internal/attachment/feed.go:62`; needs `serve.public_url`) | stops listing it. It issues no withdrawal (today it does, `internal/attachment/service.go:334-340`); removing the document does |
| Pushed by a listed issuer | the issuer is **offered**: one switch on its row, off when added, switched by a tenant or server administrator | stops listing; what mirrors took stays. It is not a retraction: only the issuer withdraws |
| Received through an upstream's index | always, like everything else of that upstream | - |

The API follows: its channel routes for documents (`…/channels/{c}/extensions/{ext}/attachments`)
answer what the channel's infos list, to the callers who may install; a document not listed keeps
spec 0011's `visibility`.

### A static repository

`kista repo index -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]`, beside
`kista ext` and `kista bundle` (`cmd/kista/main.go:40-56`). No server, no database, no previous
output.

- It reads the tree's extension files and writes the infos, the parts and the root.
- It **does not sign extensions**: they must already carry a signature of the same key (by
  hugr-lab/extension-ci-tools, or downloaded from a kista). It checks each and refuses a tree
  with one that does not verify. Someone whose builds are DuckDB-signed cannot use it.
- It writes `.well-known/duckdb-extension-repo.json` with the key when the tree has none, and
  refuses a tree whose file does not list it. One key, one tree.
- `-key` takes a key file or a key source's reference, as a channel key's registration does.
- `-meta` is YAML by name (`summary`, `docs`, `homepage`, `repository`, `license`, `icon`: a
  path); `-revoked` is YAML rows of `revoked`. Both formats are part of the promise.
- It carries no documents: a static tree has no issuer.
- **Upload order**: artifacts and infos, then parts, the root last.

### What a mirror does

**The index pass.** Every `repository` upstream has one, in every mode, at
`upstreams.interval`. For a mirror it is the first step of each run, where the revocation pass
is today (`internal/upstream/revocations.go:211`). A pull-through upstream, which has no runs
(`internal/store/upstreams.go:1042-1043`), is scheduled for the pass alone, by the same
`next_run_at` and lease.

1. **The root** is asked for with the stored `ETag` and the upstream's credential, and verified
   with the keys the upstream pins (`internal/upstream/pull.go:535-570`).
2. **Parts** are read where the hash differs from the one applied: for a mirror, of its names
   (with `*`, the root's, as `discover` takes them, `internal/upstream/names.go:97`, under
   `limits.ceilings.discovered_names`); for a pull-through upstream, of the names it holds a
   build of.
3. **A part is applied**: `revoked` through `storeRevocations` and `applyRevocations` unchanged
   (`revocations.go:280`, `:376`; an unknown state is a yank, spec 0046); `meta` and the icon as
   the entry's **received** metadata, so a lazy mirror shows descriptions before any install.
   Each member passes the checks an administrator's write passes, with one difference: a
   `summary` or `license` over this kista's limit is cut as a derived one is; a URL or an icon
   over it is left out.
4. **Infos** are read for the builds the upstream holds whose `info` hash is not the one
   applied. A build fetched at a request (lazy, pull-through) gets its info at the next pass.
5. **An info is applied**: its name, version, platform and `body_hash` are the held build's;
   each document's statement is verified (below) and stored by the intake a pushed document goes
   through; a `withdrawal` marks its target.

- **Revocations by default.** A new `repository` upstream applies its source's revocations
  (today off, `migrations/sqlite/0048_upstream_revocations.sql:12`; the off switch stays). The
  switch and the block now hold for a pull-through upstream too (`revocationsAllowed`,
  `revocations.go:552-562`).
- **Complete means** a verified root, not `partial`, read with an accepted credential or none.
  Only such a root removes a discovered name. A build absent from a part changes nothing.
- **A `304` loses no work.** The upstream keeps, per name, the part's hash applied and, per
  build, the info's hash wanted and applied; what is pending is taken up at every pass. An
  artifact held by its hash is not fetched again. A pass reads at most `info.max_pass_size`.
- **The index pass never fails the run**: binaries carry their own signature.
- `429` and `503` with `Retry-After` are honoured as today (spec 0032).
- **Freshness**: a revocation, a report or a metadata edit reaches a mirror at its next pass:
  6 hours by default, 15 minutes at least (`internal/config/upstreams.go:85`, `:118`), as
  `-/revocations` did. An upstream shows when it last read the index and the root's
  `issued_at`, and is marked stale when that is older than `upstreams.index_stale_after` (off by
  default; a static tree is as old as its last build).

| What | Outcome |
| --- | --- |
| `404` on the root (or `403` without a credential, an object store's answer for a missing key), at an upstream that never applied a root | no index: binaries only |
| any other answer or failure, whatever the history: `401`, `403` with a credential, `5xx`, a root that does not verify, of a higher `v`, of another package type, or `404` after a root was applied | a problem of the pass, shown on the upstream with since when; nothing is forgotten, the next pass tries again |
| a part or an info that does not match its hash | the root is read again once, then the next pass |
| a fetch that failed; a full document quota | that item at the next pass |
| a check that will not pass later (an icon refused, a statement that does not verify) | remembered with the file's hash and the reader's stamp: its level, its settings, and the version of the tenant's issuer list. Read again only when one changes |
| an unknown kind; a part or an info of a higher `v` | skipped and counted; read again after an upgrade (the stamp). A part of a higher `v` still gives its `revoked` rows, which apply (they are frozen, and can only take away) |

- **Back to "no index"** is an administrator's act, `kista admin upstream index forget`
  (audited), for a source that stopped having one. It keeps everything applied.
- **Removing an upstream** keeps its documents, under its name in their label, and the keys
  they verify by; received metadata stays while the entry does.

**What it serves on.** The mirror's own channel serves its own index: the entry's effective
metadata, and the documents it holds. It signs its own root, as it re-signs the binary.

**Effective metadata**, member by member: the administrator's own write on the entry
(`entry_meta`, spec 0036) wins; else what was received or derived. The console shows which.

### Connecting an own kista

1. A credential for the source (server configuration today; spec 0049, in this release, lets a
   tenant's administrator store it).
2. One upstream: the prefix, the channel key's fingerprint, the credential's name, and `*` or
   the names.

Revocations are applied and usage is forwarded (`internal/store/upstreams.go:215-216`) without
another step. A source's console and `kista admin channel show` print one block to paste:
prefix, key fingerprint, the name a credential must cover. *(Spec 0053, the plan of phase 5c,
2026-12-10: the block is a JSON object, `prefix`, `keys`, and a source's `token_url` and
`client_id`; the command and the card are spec 0051's PR 5's. Phase 5c-7, 2026-12-11: an optional
`v`, 1 when left out and any other refused; a `null` member counts as left out.)*

**A key rotation at the source** that its mirrors have not followed stops new revocations and
metadata, not only new binaries, because the root is signed by the serving key. It is never
silent: the upstream shows "the index is signed by a key this upstream does not pin" with the
fingerprint, and what was applied stands. The procedure is spec 0003's: the new key is `trusted`
and in `.well-known` first, mirrors pin it, then it is activated.

### Issuers, and whose word a key is

- **A tenant's document issuers**: a name, the issuer's identity (the URL its statements name),
  its public keys, `offered`, and optionally the one publisher that may push in its name. A
  **server administrator** writes them (`…/tenants/{t}/document-issuers`, `kista admin
  document-issuer`); the tenant's administrators read them and switch `offered`. This is who
  vouches for a key now that no feed pins it: the server's operator, as for an attestation key
  (spec 0011). Removing one removes its documents, and asks first.
- **Keys**, one table by fingerprint, each with where it came from: **listed** (a document
  issuer's) or **an upstream's root**. A key is kept while a held statement names it, whatever
  later roots say; a view's root lists the keys of the statements its infos carry.
- **A listed issuer's keys win everywhere.** Only they verify that identity's statements,
  whatever brought them; a root's entry for it is ignored. The tenant's own identity
  (`attachment.Issuer`, `internal/attachment/feed.go:31`) is never taken from a root. An
  upstream's word counts only for issuers the tenant does not list.
- **A document is one row per (issuer, issuer's id)**, as today, and remembers its key. A later
  statement about it (a re-statement, a supersession, a withdrawal) applies when it verifies by
  that key, by a key of the same origin, or by a listed one, **whichever source brought it**: an
  issuer's withdrawal read from one upstream withdraws the copy another delivered. A statement
  under an unrelated key is a problem of the pass and writes nothing. The heads limit counts
  listed keys apart from each upstream's.
- **Listing an issuer later**, or changing its keys, re-verifies what the tenant holds in its
  name: what verifies becomes the listed issuer's, the rest is removed and counted in the event.
- **The label says whose word the key is**, on the row, the document and the report page's
  border: "Report from <issuer>, key listed by this server's administrator" or "…, on
  <upstream>'s word". A kista that serves a document on vouches for its key in its own root: the
  next kista sees this kista's word.

### Documents pushed by an issuer

```text
POST /api/v1/tenants/{t}/documents     {statement, signature, content}     (base64 each)
```

- **Who**: a principal holding `admin` on the tenant, or a server administrator (`pathAdmin`,
  `internal/api/api.go:558`); or the signed request (spec 0023) of **the publisher the issuer's
  row names**, for statements of that issuer only. No new grant, nothing wider. A signed request
  is bound as everywhere: method, path, query, the body's SHA-256, a signing time within five
  minutes (`internal/api/signed.go:20-24`); a replay inside them is the idempotent `200`.
- **The statement** is `kista-statement-v1`, unchanged, verified by `attachment.Verify` with the
  listed keys.
- **The body** must be one the tenant holds a build of, under any name, a catalogue build
  waiting for a decision included (`TouchBody`, `internal/store/feeds.go:872`).
- **`content`** is absent for a withdrawal, and may be absent when the tenant holds a document
  of this issuer with the statement's `content_hash`: a report for eight platforms is one upload
  and eight statements.
- **The intake** is the feed client's, moved: kind, media type, title, size and content hash
  against the statement, the document's own checks and summary, the heads limit, the tenant's
  quota of received documents, spec 0016's rule.
- **Later pushes.** A higher `seq` about a document held updates it (validity; audience, which
  only narrows). A new document supersedes by `supersedes`. A withdrawal marks its target; one
  that **arrives before its document** stores a tombstone (issuer, id, `seq`, no content), so
  the document pushed afterwards is `stale`. Removing a pushed document keeps its tombstone. A
  tombstone counts as a document of its issuer and goes when no build of its body is held.

| Answer | When | The pusher |
| --- | --- | --- |
| `201`, `200` | stored; updated, withdrawn, or the same statement again | is done |
| `400` `statement` | it does not verify, its issuer is not listed, a member is malformed, the content is not the statement's, or it has the held `seq` and other bytes | fixes it |
| `409` `stale` | a `seq` below the one held for the document | is behind |
| `409` `not-held` | the tenant holds no build with the body (a withdrawal too) | pushes again when it does |
| `409` `content` | no content sent and none held | sends it |
| `409` `limits` | the heads limit or the quota | pushes again later |
| `413` | over `attachments.max_size` | sends less |
| `422` `unreadable`, with spec 0046's word | a kind, media type, document version or statement `v` this kista does not read | pushes again later |

- **Nothing waits inside kista**: a refused push leaves no row. The issuer's row keeps its last
  refusal (reason, time, a count) and the `document.push` event the exact reason.
- A statement of a higher `v`, not for `readers`, about a document held narrows it before the
  `422` (`attachments.narrowed`, spec 0046).
- No read of what a tenant holds per issuer is added: a push is idempotent and, without
  content, about a kilobyte, so reconciling is pushing again.
- **A tenant's own statements after a restore.** They are numbered by one counter per tenant
  (`NextStatementSeq`, `internal/store/feeds.go:85`), which a restore puts back, and a mirror
  drops a statement whose `seq` is not above the one it holds. The counter therefore gives
  `max(previous + 1, the time in seconds)`: after a restore the next statement is above
  everything issued before. An outside issuer owes its statements the same.

### Usage going back

As implemented (spec 0012 phase 1c): daily, `POST <prefix>/-/usage`, for an upstream with a
credential and `usage: forward`. One change: `403`, `405` and `501` are "takes no usage", as
`404` is, and the day is recorded as skipped.

### Metadata: new members, where it comes from, and settings

`entry_meta` gains `docs`, `homepage`, `repository` and `license`, written and read through
spec 0036's route (`…/catalogue/{source}/extensions/{ext}/meta`,
`internal/api/api.go:778-780`), under its rights, its signed-write rule and its replace
semantics (a request carries the whole metadata), by `kista admin … meta` and the console's
entry form, and shown on the entry, on the decision row and in the index API. The console shows
a link with `rel="noopener noreferrer"` and its host in ASCII form.

| The entry's source | Its metadata |
| --- | --- |
| The tenant's own, or a publisher's (an organisation's own extensions; a developer's through Enterest) | written through that route by a tenant administrator or the publisher's signed request |
| A `repository` upstream with an index | received |
| A `community` upstream | derived from `description.yml` |
| A `core` upstream | derived from DuckDB's own description |
| A `repository` upstream without an index | none |

The first kista in the chain puts the result into its parts. An administrator's own write on
the entry wins, member by member.

**Community.** A pass of its own, `metadata.community`, on by default and run only while some
tenant has a `community` upstream. It reads the tarball the reservation sync reads
(`reserved.community_sync.url`, `internal/reservedsync`), at its interval; reserving names stays
the sync's own switch, off by default. When the pass is off or fails, a community upstream's
page says that descriptions are not read, and why. Per `extensions/<name>/description.yml`,
keyed by its `extension.name`:

| Member | From | Rule |
| --- | --- | --- |
| `summary` | `extension.description` | cleaned as a summary; over the limit, **cut** at a word boundary with `…` |
| `repository` | `repo.github` (`owner/repo`) | `https://github.com/<owner>/<repo>` when both parts are GitHub's grammar |
| `license` | `extension.license`, or `licence` | plain text, not an SPDX id; cut the same way |
| `docs` | `docs.docs_url` when `https`, else `metadata.community.docs_url` with `{name}` | default `https://duckdb.org/community_extensions/extensions/{name}` |

Measured on `main` (456 files, 2026-12-03): descriptions have a median of 91 characters and 75
are over 160; 3 files spell `licence`; 3 have `docs_url`; in 7 `docs` is a string. No icon. The
file describes the newest version, not necessarily the build mirrored.

**Core.** The server never fetches DuckDB's tree. `internal_extensions[]` in
`src/main/extension/extension_helper.cpp` holds `{"name", "description", linked}`; `kista
duckdb core-extensions <tag>` (`cmd/kista/duckdb.go:23-60`) now prints the description after the
name (the literal as written). It reaches a server by `kista admin version add
-core-extensions` (`cmd/kista/admin.go:713-732`) and by the API's version registration, which
gains `core_descriptions: [{name, description}]` beside `core_extensions`
(`internal/api/manage.go:332-333`), so a hosted service sends them. About 25 extensions have
one. No `docs`: DuckDB's pages have no regular address by name.

- Derived metadata is stored server-wide by (type, name) with its commit. That it is derived is
  kept and shown here ("from DuckDB's sources"); downstream it is received like any other.
- **`description.yml` is hostile input.** It is parsed with the YAML library the configuration
  uses (`go.yaml.in/yaml/v3`) into a fixed struct; a file over `info.max_size`, with an alias or a merge
  key, or that does not parse gives no metadata. Names are still reserved by today's regular
  expression. Every value passes the administrator's checks; nothing is rendered.

**Settings**, one each, no ceiling of its own:

| Key | Default | |
| --- | --- | --- |
| `metadata.summary_max` | 160 code points | replaces `release.MaxSummary` |
| `metadata.icon_max_size`, `icon_min_side`, `icon_max_side` | 256 KiB, 64, 512 | replace `icon.MaxBytes`, `MinSide`, `MaxSide` |
| `metadata.license_max`, `metadata.url_max` | 100 code points, 400 bytes | new |
| `info.max_size` | 1 MiB | what a writer puts in an info before it cuts documents |
| `info.max_pass_size` | 256 MiB | what one index pass reads |
| `info.root_age`, `info.root_cache` | 24 h, 64 MiB | signed roots a replica keeps |
| `upstreams.index_stale_after` | off | when an upstream's index is shown as stale |

A document's size stays `attachments.max_size`; heads and documents stay `limits.ceilings`. The
console reads the metadata limits from the API (`web/console/src/screens/Catalogue.tsx:302-319`
holds them today). Along a chain: text over the local limit is cut, anything else over it is
left out and remembered.

### Bundles

A bundle carries, for each source, **the exporting channel's index as plain files**: the root,
the parts of the names it reports, the infos of the cells and their artifacts. `bundle.Source`
gains one member, and the manifest binds every file as today:

```text
files: [ { path, size, sha256 } ]     paths relative to the source's prefix
```

- **One pass.** The site runs the mirror's index pass over these files: issuers from the root,
  revocations and metadata from the parts, documents from the infos.
- **What verifies it.** The manifest, signed by the bundle key, binds each file. The root's own
  signature is by the exporter's channel key, which a site pins only when the source is that
  channel; for an upstream's cells the site pins the upstream's keys, and the binaries carry
  that signature (`internal/upstream/export.go:209-214`). So at an import the manifest stands
  where the root's signature stands online, and the root's signature is checked only where its
  key is pinned. This is the one difference from a mirror.
- **The view** is the export's: the public one, and the whole one for the sources `-private`
  names, as today (`export.go:143-147`).
- **What comes each time.** The root and the parts always. An info and its artifacts when the
  plan's cell does not name that info's hash (`PlanCell` gains `info`, what the site applied).
  A missing artifact is skipped and counted.
- **Removed**: the source's `revocations` member (`manifest.go:158-162`: the parts carry them,
  one carrier), with `kista-bundle/v2` and the plan's `accepts_revocations`; a plan's and a
  manifest's `feeds`, the batches (`internal/bundle/feeds.go`), a bundle-mode feed. One format,
  `kista-bundle/v1`, written once before the tag. Spec 0046's rules for `bundle.Decode` stand.

### Forward compatibility

Spec 0046's rules hold on the new formats: `v` is each file's major; unknown members are
ignored under the member-name rule (`attachment.MemberNames`), so a later release may add what
this one left out without a new major; one unreadable item waits and the rest goes on; a
`revoked` row in an unknown state is a yank.

**What refuses a whole file, and what does not.** A reader refuses a file only for what makes it
untrustworthy or unidentifiable: its size, its signature or its hash, a root's payload that is not
its own canonical form, bytes that are not one JSON object in UTF-8 under the member-name rule,
and a frozen member that is missing, of the wrong type, or another file's (a part of another name,
an info of another build). A name twice in a root has no right answer and refuses it too.
Everything else degrades item by item, the same in major 1 and above it, and is counted by what it
was: a non-frozen member of the wrong type (a `null` too) is taken as absent; a list item that
does not read or is outside its grammar is left out (a root's name, one issuer's row, a `revoked`
row, the icon, a build, a build's info, an artifact); a document whose content is outside the
grammar is kept as its statement alone. So a revocation or a withdrawal is never lost to an
unrelated defect in the same file. Only a verified root of this major that is not `partial`, with
no name and no member left out, lists all of its names.

**In every major** a file's member names are `[a-z0-9_]{1,64}` at every depth and none is twice
in its object, also inside members a reader does not know: a map keyed by data is an array. A
writer writes no `null`: a list that is required is `[]`, anything else without a value is left
out. **Frozen in every major**: the wrapper's three
members; a root's `v`, `names` with `name` and `sha256`; a part's `v`, `name`, `revoked`; an
info's `v`, `name`, `version`, `platform`, `body_hash`. The root's `v` is not expected to rise
while a `v0.2.x` mirror runs: it grows by members. Taking again after an upgrade needs no
cursor: the reader's stamp.

### Data model

Three dialects; every per-tenant table joins spec 0019's deletion
(`internal/store/tenantdelete.go:178`, `:263-273`) and the store suite's list.

| Table | Content |
| --- | --- |
| `entry_meta` | + `docs`, `homepage`, `repository`, `license` |
| `entry_meta_received` | (tenant, type, source, name): the same members and an icon |
| `derived_meta` | server-wide, (type, name): summary, docs, repository, license, commit; a version row |
| `document_issuers` | a tenant's listed issuers: identity, `offered`, the publisher that may push, the last refusal, a version |
| `document_keys` | (tenant, fingerprint, origin): the public key, its issuer; origin is `listed` or an upstream's id |
| `attachments` | `feedable` renamed `shared`; origin `feed` becomes `issuer`, and `ck_attachments_origin` is dropped as 0054 dropped the one on kinds (SQLite: one rebuild); a tombstone is a row without content. `uq_attachments_issuer` is unchanged |
| `channels` | + `info_version`; `channel_info_names` (channel, name, version) |
| `upstreams` | − `remote_kista` (SQL Server: its default `df_upstreams_remote_kista` first), `revocations_etag`; + the index's state, `ETag`, `issued_at`, last read, problem; `revocations` on for new rows; `next_run_at` used by pull-through |
| `upstream_parts`, `upstream_infos` | per name the part's hash applied; per build the info's hash and `href` wanted, the hash applied, the outcome, the stamp |
| `statement_counters` | unchanged; the next value is at least the time (superseded by [0053](../0053-one-catalogue/spec.md): dropped by its migration 0063) |
| removed | `feeds`, `feed_keys`, `feed_channels`, `feed_cursors`, `feed_refusals`, `feed_kept`. Migration 0018's `attestation_keys`, `statements`, `statement_counters` stay (superseded by [0053](../0053-one-catalogue/spec.md): its migration 0063 drops all nine tables) |

- **Migrations** are new files; applied ones are not edited or squashed. Two raise `min_reader`
  (`internal/store/migrate.go:35`): phase 3's (the feed tables, the verb and the origin: an
  older replica would run feeds against tables that are gone) and phase 4's (the dropped
  `upstreams` columns, which an older replica selects, `internal/store/upstreams.go:184`). The
  others are additive.
- **The verb**: `verbs` is a space-separated column in `grants` and `package_group_grants`
  (`internal/store/auth.go:369`, `:430`, `:587`). The migration strips `feed` in each dialect,
  deletes a grant left with no verb, and one that became equal to another.
- **Existing feed documents** are deleted with their feeds and their objects collected (spec
  0016). No released kista holds any.
- **The collector** loses `DeleteGoneFeedCursors` (`internal/blob/attachments.go:137-144`),
  counts a received icon as a reference, and keeps a tombstone while a build of its body is held.

### What is removed

| What | Where |
| --- | --- |
| Routes | `GET <prefix>/-/names`, `-/revocations`; `POST …/tenants/{t}/feed`, `GET …/feed/documents/{id}`; `…/tenants/{t}/feeds` and below (`internal/api/api.go:725-731`) |
| Grant | the verb `feed` (`internal/store/auth.go:34-38`, `internal/authz/authz.go:64`, `:303`, `:339`, `internal/tenants/auth.go:309`) |
| Configuration | `attachments.feed_interval`, `feed_answer_max`; `limits.ceilings.feed_kept`; `feeds` and `feed_keys` renamed for document issuers; a feed URL as a credential's prefix and an egress host (`FeedURLs`, `internal/store/publishers.go:177`, `internal/app/egress.go:71`) |
| Go | `internal/attachment/client.go` but its intake, `runner.go`, `relay.go`, `bundleimport.go`, `docspool.go`, most of `feed.go`; `internal/store/feeds.go` but what the intake keeps, `feedkeep.go`; `internal/upstream/names.go`'s read, `exportfeeds.go`, `importfeeds.go`, the reads in `revocations.go:95-205`, `probeKista`, the feed parts of `uploads.go`; `internal/bundle/feeds.go`; `internal/api/feeds.go` but the attestation keys; `internal/serve/names.go`, `revocations.go`; `internal/release/names.go`; the wiring in `internal/app/app.go:379-398`. **Not** `internal/licenses/relay.go`: the licence relay stays |
| API members | an upload's `feeds` (`internal/api/uploads.go:107-115`); `remote_kista` (`internal/api/upstreams.go:48`, `revocations.go:69`) |
| CLI | `kista admin feed …`; `bundle plan -feed`, `bundle import -feed`, `bundle reset -feed`; the feed lines of `kista bundle inspect`; `remote kista:` in `upstream show` |
| Events | `feed.*`, the subject `feed:<name>`, the actor `system:feed:…`, the feed members of `bundle.reset` and `bundle.upload` (`internal/audit/audit.go:246-247`, `:331`, `:351`). New: `document.push`, `document_issuer.add`, `.change`, `.remove`, `upstream.index.forget` |
| Console, docs, deploy | every screen and page that names a feed, the relay or the dash routes (`Feeds.tsx` gives way to a short list of document issuers); "the tenant's feed statements" in the two Azure templates under `deploy/` |
| Fixtures | `names.json`, `revocations.json`, `feed-request.json`, `feed-answer.json`, `feed-document.json` |

### Delivery

Each phase is a pull request with its reviews, its docs pages, its fixtures and its end-to-end
case: `TestWireFixtures` runs at every phase (`internal/api/wire_test.go`), so a fixture is
added or removed with its reader or writer. `main` works after each.

| Phase | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | `internal/info`: the formats, the root's signature, `href`. The new metadata members (API, CLI, console) and the settings | 2,000 | 100 |
| 2 | Serving: root, parts, infos (a tenant's own shared documents), artifacts; `info_version`; `kista repo index`. Fixtures: a root, a part, an info, an icon. E2E: a static tree, DuckDB installing from it | 2,800 | 0 |
| 3 | Document issuers, keys and the push route, on the intake **moved** out of the feed client (it is bound to a feed's row and run: `client.go:1247`, `:1270`, `:1307-1318`, `:1343`). In the same pull request every feed goes: the client, the feed route, the relay, feeds in bundles, the verb, the tables, the screen, the CLI, their fixtures. Until phase 5 a bundle carries no documents | 2,400 | 12,000 |
| 4 | The index pass in every mode: names, revocations, metadata, icons, documents; the defaults; usage's answers. `-/names`, `-/revocations`, their readers and fixtures go. E2E: a kista mirroring a kista | 3,000 | 1,500 |
| 5 | Bundles carry the index; the `revocations` member and `v2` go; `bundle.kbundle` and `plan.json` made again. E2E: an own kista, a bundle, a site | 1,200 | 600 |
| 6 | Derived metadata for community and core | 1,200 | 0 |
| 7 | The skew test, the docs sweep, the amendments below | 600 | 100 |

**Phase 1 as built.** `internal/info` holds the formats, readers and writers alike; the statement's
format moved to a leaf package (`internal/statement`) so that `release`, `store` and `config` may
import `internal/info`. Left to later phases, each with its consumer: the new members **on the
decision row and in the index API**, which need the effective metadata (the index API with phase
2, where the parts carry `meta`; the decision row with phase 4, whose end-to-end case shows it);
**the writer's cut** (a part's `builds` with phase 2's writer; an info's documents, and the
setting `info.max_size` that bounds them, with the model that lists documents, see "Phase 2
(serving) as built"; until then a file over the format's size is refused, not cut); the settings
`info.root_age` and `info.root_cache` (phase 2), `info.max_pass_size` and `upstreams.index_stale_after` (phase 4);
**spec 0036's text** and the frozen members in `website/docs/compatibility.md` (phase 7; the
latter no later than the phase that first serves a root). The `metadata` settings have ranges
(`summary_max` and `license_max` 1 to 1,000 code points, `url_max` 16 to 2,000 bytes,
`icon_max_size` 1 KiB to 4 MiB, a side 16 to 1,024 pixels): what the `entry_meta` columns and an
icon's decode are sized for, so a value beyond them is a migration, not a setting. A link is
written in ASCII (RFC 3986's characters, an internationalised host in its `xn--` form), its host
a DNS name or an IPv4 address of four decimal parts. The console reads the bounds from the
metadata route's answer (`limits`).

**Phase 2 (serving) as built.** `internal/infoindex` computes a name's parts and infos and keeps
them per channel; `internal/serve` answers the four routes through the route table (five rows, the
prefix step untouched) and signs the root. Migration `0060_info_version` is additive.

**Documents are not served by this phase.** The owner's next model (spec 0053, a draft: one
catalogue per server, documents the source's and trusted on its word) removes issuer statements
and attestation keys, so this phase carries none of what "Which documents an info lists" describes:
an info names its build (`v`, `name`, `version`, `platform`, `body_hash`) and lists no artifact, a
root names no issuer, and the artifact route serves an entry's icon only. `feedable`, its
withdrawal on un-sharing and the feeds are as on main. The setting `info.max_size` is not added:
nothing would read it. What the info lists, what bounds it and what marks a name for a document
come with that model.

Choices made in the code, each within the design:

- **Three variants of a part**, not two: public, whole, and what a suspended tenant says (the
  `revoked` rows alone). A suspended tenant's root lists the names its token holds that have such
  rows.
- **Every build served has an info**, so a part's build always carries `info` and `href`.
- **What marks a name**: a write of an entry's metadata (its icon too). The metadata is its
  source's, so the write marks the name in every signed channel of the tenant of that type; the
  store's write marks (`PutEntryMeta`), so no caller can forget. **Such a write locks the rows of
  the tenant's signed channels of the type for its transaction**: the count is taken there, and the
  marks are written by set for the channels that were counted.
- **What is read again.** A snapshot that moves reads everything of the channel again and computes
  every part, so a write no replica marked (an older replica's during a rolling upgrade) is served
  from then on. Marks decide only between two snapshots: the marked names are read and computed
  again, the others kept.
- **One order and one `href` for every writer** (`info.SortBuilds`, `info.ChooseHref`): a part's
  builds are written by version, platform and body hash in byte order, and a build's `href` is a
  versioned path before a flat one, then the first in byte order. The server and `kista repo index`
  use both, so the same builds and metadata give the same part, byte for byte (a test holds it).
- **A part's cut** takes the builds of the oldest versions first (as versions are numbered), and is
  logged.
- **A file that is not served.** A part whose `revoked` rows do not fit is not written: the root
  says `partial: true` and does not list the name (a reader removes nothing on a partial root) and
  the part answers `503`. A root that does not fit, as a payload or as its file, is refused before
  any key is opened and answers `503`. Administrators see why in a new event, `index.refused`,
  under a subject of its own (`index:<channel>[/ext:<name>]`), once per file and reason by each
  replica while it keeps the channel's index (a root: once per channel and `info.root_age`, however
  many views do not fit): the events are the one place
  administrators already see a channel's advisory problems (`source.waiting`,
  `license.public_warning`). It is read by the tenant's administrators and auditors, not by a
  channel's administrators, whose reads are of `channel:<c>` subjects.
- **The root's `ETag`** is of the payload with a fixed `issued_at` **and of the serving key's
  fingerprint**: replicas agree on it and signing again moves nothing, and a key rotation moves it,
  so a mirror that has not followed the rotation reads the new root and shows the key it does not
  pin, as "Connecting an own kista" wants, instead of being answered `304` for ever. A request
  with a matching `If-None-Match` signs nothing, so while the signer is down a mirror that holds
  the root is still answered; a root that cannot be signed is `503`. The root is signed with the
  serving key of the index its `ETag` was computed from, whatever the channel's row said when the
  request read it.
- **Signing.** One signature however many requests ask at once; it does not end with the request
  that started it and has the time a snapshot's reads have. The public view's content and `ETag`
  are computed once with the channel's index and its signed root kept with it, standing while that
  content does; `info.root_cache` holds the roots of tokens' views. A token that holds nothing of
  the channel reads the public root's signature.
- **Tokens.** On the root and the parts any `Authorization` header that does not give an accepted
  token is `401`: a refused token, two headers, another scheme, an empty token, a token over plain
  http, a server that verifies none; a server token and a retired API key stay no token. A
  suspended tenant answers `404` to everyone who is not a token holding `install`, whatever else
  is wrong. On the info and artifact routes a header that gives no token is no token, as on the
  binary; unread grants are `503` on the artifact too.
- **A missing path** is `404` on the root, part and artifact routes, as on the other dash routes;
  an info's miss is the binary's (`401` without a token), for a channel without a serving key too,
  and a valid token without `install` is recorded as `authz.refused` (`route:info`), as on the
  binary.
- **An icon is a download**: it is read whole before anything is sent, and a `GET` takes a
  download slot of the replica and of the client and the deadline the API's download has.
- **Headers.** Every answer has `Vary: Authorization`; a private one is `private, no-cache` (a
  private binary is `no-store`: these files are read conditionally by mirrors).
- **Settings and ranges**: `info.root_age` 1 minute to 720 hours,
  `info.root_cache` 4 MiB to 4 GiB, and one the spec's table does not have, `info.index_cache`
  (256 MiB, 16 MiB to 64 GiB): the parts and infos a replica keeps, by channel, the least recently
  used dropped. An index counts its names' files and rows, a fixed overhead, its snapshot's
  releases and its public root, approximately.
- **The index API** is `GET …/channels/{c}/extensions/{name}`: it gains `meta` and `icon` as the
  part carries them, beside rows only.
- **The effective metadata** is the entry's own (`infoindex.Effective`); received and derived
  metadata join there in phases 4 and 6.
- **Fixtures**: `index.info.json`, `part.info.json`, `build.info.json` (no documents), `icon.png`;
  a suspended source's `partial.info.json` and `suspended-part.info.json` (a revoked row with a
  reason); and `index-well-known.json`, the `.well-known` file whose key signed those roots (the
  earlier fixtures' keys were thrown away).

Left: `kista repo index` with its end-to-end case is the other half of this phase, and the frozen
members in `website/docs/compatibility.md` come with it (#203); both halves land before any tag.

**Phase 2 (static repository) as built.** `internal/repoindex` computes the index and
`cmd/kista/repo.go` is the command; serving, and the phase's wire fixtures (a root, a part, an
info, an icon), are the phase's other half. Choices made, each tested:

- **`-key` is a key file** (`signer.OpenFile`: RSA-2048 PEM, mode `0600`) or, with
  **`-config <file|env:NAME>`**, **a signer reference**. The flag is an implementation choice
  (2026-12-07) for the reference this spec asks for: a reference names a key inside a configured
  source, so it needs the configuration that defines the source. The command loads a complete,
  valid kista configuration as `kista admin -config` does (`KISTA_*` variables included) and uses
  its signers alone, through the server's own code (`app.KeySources`, the registry's `Open`,
  `keys.Probe`). No database is opened. The metadata limits stay the defaults with `-config` too.
- **A build with no document has no `artifacts` member**: phase 1's writer leaves out a list that
  is not required (`Info.Encode`), so any writer of the format gives the same bytes for the same build.
- **The path a part names** for a build at several: the versioned one when there is one, then the
  first in byte order. A flat path is the next version's tomorrow.
- **What is read**: every `<name>.duckdb_extension` and `.duckdb_extension.gz` outside the top-level
  `-/` and `.well-known/`; the plain file and its `.gz` in one directory are one build. A file is
  refused when it is in neither layout, when its directory names another platform or (versioned)
  another version than its footer, when a C++ or unstable-ABI build sits under another DuckDB
  version than its footer's (a C API build is not checked: it is served under several), when kista
  would not take it as a build (`release.BuildFrom`, which gives the `body_hash`), or when the key
  does not verify it. DuckDB itself installs a versioned path whose version is not the footer's; a
  kista could not mirror it by version, so it is refused.
- **The tree is read and written through an `os.Root`** of `-dir` (resolved once), and **a link
  anywhere in it refuses the run**, the index's own directories and `.well-known` included.
- **`.well-known` is read exactly**: `signature_keys` by that name, once, every entry a key DuckDB
  takes; a file that lists any key but the given one is refused (one key, one tree). This reader is
  the command's own: kista's others read a remote repository's file and stay lenient.
- **The two YAML formats** have a top-level key each, so they can grow: `-meta` is
  `extensions:`, a mapping by name (an icon's path is absolute or relative to the file);
  `-revoked` is `revoked:`, a list of rows with `name`, `version`, `platform`, `body_hash`,
  `state` (`withdrawn`, `blocked`, `yanked`) and an optional `reason` (printable, at most 400
  bytes: `store.CleanReason` unchanged), a build once. They are read from the parsed nodes: an
  unknown key at any level, a key twice, a null key, entry, row or value, an anchor, alias, merge
  key or explicit tag, and a scalar under a text member that YAML does not read as text (an
  unquoted `1.10`) refuse the run. A name `-meta` describes has a build or a `-revoked` row. A row
  whose body is still in the tree under its name, at any path, refuses the run; a name with rows
  and no build has a part. Neither file has a size bound of its own (a path that is not a regular
  file is refused before it is opened): the format's bound is each part's 4 MiB, refused by name.
- **A refused tree is left as it was**: every check, the places of the output included, comes
  before the first write and before the root is signed. Each file is then written whole and
  flushed beside its place, and all are renamed into place in upload order; what a killed run left
  under the command's own temporary prefix, in the directories a run writes to, is removed first. An I/O error while writing may leave part of the output;
  the error names what was replaced, and the next run writes it whole. Files of an earlier run that
  nothing names any more are left. Standard output lists the files written, in upload order,
  `.well-known` (when written) first.
- The frozen members of the three formats and the two YAML formats are in
  `website/docs/compatibility.md` from this phase: it is the first that produces a root.

About 13,200 lines written and 14,300 removed, tests included. `internal/api/compat_test.go` and
`internal/attachment/compat_more_test.go` are rewritten, not removed.

**For Enterest** (its spec 0018's "Delivery into kista" is rewritten there): it pushes as its
publisher, content once and a statement per body, and keeps a ledger of what each tenant took
(`409` `not-held` and `limits` go back into it); provisioning lists it as a document issuer of
each entitled tenant, offered, with its publisher. When an entitlement ends it stops pushing and
leaves the row: delivered documents stay, and a later withdrawal still gets in. It needs no feed
endpoint, no credential per organisation and no egress entry on tenants. It writes the four new
metadata members with the icon and summary (the route replaces the whole metadata), and sends
`core_descriptions`. In a tenant, whoever may install a build now reads its reports.

## Security

- **Replay and withholding.** No signature prevents either. A source or a carrier can serve an
  old root for ever, or put an older one back, and a mirror cannot tell: it shows when it last
  read the index and the root's `issued_at`, and may mark a source stale. What an older root can
  do is hide news and undo what is not security: received metadata, a discovered name (its
  releases stay), a revocation row that was stored and never applied. What it cannot: lift an
  applied revocation (only an administrator lifts, spec 0039), bring back a withdrawn document
  (a withdrawal is a row or a tombstone, and statements order by the issuer's `seq`), or change
  a binary.
- **Who reads a document**: whoever may install the build. For a public build that is anyone,
  anonymous callers included, for every listed document whatever audience its statement names;
  a statement's `title` and `summary` are in the info itself. What protects a paid report is
  only this: Enterest pushes it into entitled tenants, and a tenant chooses what it lists (an
  issuer is not offered until switched on; an own document is shared one by one). Switching off
  takes nothing back from a mirror that has it. A tenant that must not show a document does not
  list it, or keeps the build private.
- **Whose word a key is.** A statement verifies by a listed key or by a key an upstream's root
  gave, and the label says which. An upstream cannot speak for a listed issuer or for this
  tenant, and cannot touch a document held under a key it did not give. A tenant administrator
  can add an upstream, and so **can** bring in a document in the name of any unlisted issuer,
  "on <that upstream>'s word"; downstream it is this kista's word.
- **A compromised channel key** can, beyond signing binaries, assert metadata that misleads and
  documents in the name of any issuer its mirrors do not list.
- **A hostile source.** A file is at most the format's 4 MiB, a pass `info.max_pass_size`, an
  artifact its declared size and its kind's limit. An `href` stays under the prefix by grammar
  and no redirect is followed, so a source cannot send a request, or the upstream's credential,
  elsewhere; the host is the upstream's, checked against `egress.hosts` (spec 0044). `meta`
  URLs are shown, never fetched.
- **Views.** A private name is in a root only for a token holding `install` on it; the public
  root does not move on a private change; a refused token is `401`, never a narrower list.
- **The push route.** The right only admits the request; a statement is stored only under a
  listed key, and a publisher pushes only for the issuer that names it. A statement names no
  recipient: an administrator who has a listed issuer's genuine statement and document from
  elsewhere can push them into their own tenant. Entitlement is not in the signature.
- **A root names no channel.** A root, and the parts and infos it binds, verify at any prefix
  whose reader pins its key: where one key serves two channels, a carrier can serve one channel's
  index at the other. This is the trust binaries have.
- **The key an upstream shows as "not pinned"** is the file's own claim, in a fingerprint's
  grammar; nothing verified it. The page says so and points at the source's `.well-known`.
- **Signing.** One signature per replica and view when its content changes, and once a day. A
  signer that is down delays new roots; mirrors keep what they applied.

## Testing

- **Unit**: the formats (member names, canonical form, a wrong domain, the sizes); `href`; a
  writer's cut (documents first, `builds` next, a part that cannot fit `revoked` refused, an
  info that cannot fit its withdrawals refused); effective metadata; the cut of a long summary,
  derived and received; a `description.yml` with `docs` as a string, with an alias, over the
  size; the statement counter after a restore.
- **Store suite**, three dialects: the new tables; the verb stripped from both grant tables;
  the SQL Server default; the SQLite rebuild; feed documents deleted and their objects
  collected; tenant deletion over the new tables.
- **Serve**: an info's access equal to the binary's; views and `ETag`s; the public root unmoved
  by a private change and by a private issuer; `401`; a server token; a suspended tenant; a
  passthrough channel; an artifact's headers; a document moving `info_version` and not the
  snapshot; re-signing after `info.root_age` with an unchanged `ETag`; a serving key rotated;
  `info.root_cache` full; a signer that is down.
- **`kista repo index`**: a file that does not verify; a `.well-known` without the key; `-meta`
  and `-revoked`; a second run from a clean checkout.
- **Document issuers**: who writes and who switches; removal with documents; listing after an
  upstream delivered; a key rotated out while a document is held (still in the root).
- **Push**: each answer of the table; the named publisher, and another; a statement under
  another issuer's key; "withdrawal, then its document"; the held `seq` with other bytes; content
  absent with and without a held copy; the last refusal on the row.
- **Mirror**, against a fake source: each row of the failures table, first-contact `401` and
  `index forget` included; a partial root; a listed issuer against a root that claims it; one
  document from two upstreams, withdrawn through one; a document no longer listed (kept); a
  pull-through upstream's pass with `*` and a revocation; a `304` with pending infos; a received
  icon over the local limit and its stamp; an upstream removed.
- **Usage**: `403`, `405`, `501` recorded as skipped. **Console**: the limits read from the
  API. **API**: `core_descriptions`; documents on the channel routes to an install token.
- **Bundles**: the files in the export's view; the import through the mirror's pass; issuers
  from the root; revocations from the parts; an info left out by the plan's hash; a missing
  artifact.
- **Wire fixtures**, read and made again by `internal/api/wire_test.go`.
- **End to end**, with their phases: a static tree; a kista mirroring a kista (metadata, icon, a
  report for an unreleased build on the decision row, a re-issue, a withdrawal, a private name,
  a key rotation, a chain of three); a community mirror with the pass on and off; an own kista,
  a bundle, a site; skew (`cmd/kista/skew_test.go`): a part and an info of `v` 2, an unknown
  kind, member and state, a root of `v` 2, and the same after the stamp changes.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0039 | the routes and "A kista remote" are replaced by the index; the rows, states, precedence and the lift stand; the switch is on by default and holds for pull-through |
| 0045 | stays: the kind `report`, its summary, the sandboxed page, the download rule, the vulnerabilities summaries, the console's row, a document for a build no channel has taken. Goes: the feed offer, the relay, `via`, the one-feed rule, the grant, the quota hold (a full quota now refuses a push and defers a mirror's document), `feed_answer_max`, migration 0055's columns |
| 0046 | stays: the five rules, statements and `Verify`, the floors, `attachments.narrowed` (a mirror narrows as a feed's run did), licences, usage. Goes: "Waiting and taking again" and its `feed_cursors` columns, "Export feeds and relays", level-0 states, `"api": 1` and `errNewerAPI`, `POST …/feed` reading `issuer`, a feed's and a plan's `kinds`. An upstream's `older_than_source` is fed by the index pass |
| 0011 | phase 1b's feed route, feed client, verb and cursors give way to document issuers, the push route and listing; statements, attestation keys and the intake stand; `feedable` is `shared`, and un-sharing issues no withdrawal; the channel routes answer what is listed |
| 0036 | four members; the relay leaves its follow-ups; the limits are settings |
| 0014 | feeds and the `revocations` member leave plans and bundles; a source gains `files`; one format |
| 0012 | phase 1c's `404` gains `403`, `405`, `501` |
| 0034 | "how a remote channel advertises its type" is the root's `package_type` |
| 0032, 0009 | a lazy and a pull-through upstream have an index pass |
| 0030 | `core-extensions` prints descriptions; the tarball has a second reader |
| 0044 | a feed's host leaves what `egress.hosts` checks |
| 0019, 0016 | the tables and references under "Data model" |
| 0048 (draft) | dropped |

## Alternatives considered

- **Keep feeds**, between kistas or for outside issuers only: a second mechanism that a static
  repository cannot serve, with cursors, a credential, an egress host and a frozen protocol.
- **Sign every info**: a signature per build at every edit, for a property nothing needs.
- **Order roots**, by a counter or by `issued_at`: a restore, a clean CI build, one clock ahead
  or two replicas apart each stop a mirror, and the rule protected nothing that is not already
  monotonic by itself.
- **Withdrawal by absence**: a cut list, a switch or an entitlement's end would read as the
  issuer's retraction.
- **A grant for reading documents**, with two variants of each info: the owner chose one rule.
- **Metadata in each build's info**: one edit would change a file per build, and a lazy mirror
  would show nothing before a first install.
- **A row per source for one document**: an issuer's withdrawal read from one source would
  leave the other's copy live.
- **`-/meta` routes** (draft 0048); **a detached `.sig`**; **absolute `href`s**; **one index
  file** signed whole for each view.
- **Push through the attach route, as the tenant's own document**: the tenant's key would vouch
  for the issuer's words.

## Open questions for the owner

None.

## Before the tag

- **The dev kit and Enterest send the four new members.** The metadata route replaces the whole
  metadata, so a client that sends the summary and the icon only clears `docs`, `homepage`,
  `repository` and `license` that someone else set. `kista_publish.py`
  (hugr-lab/extension-ci-tools) reads the metadata and merges two members: it must send back every
  member it read. Enterest's writer sends all six. Both before `v0.2.0`.

## Follow-ups

- A long description (a README) as an artifact kind.
- Popularity: weekly downloads by name, as a channel-level list in the root. For a community
  mirror from `https://community-extensions.duckdb.org/downloads-last-week.json`; a kista's own
  counts (spec 0010's, never for a private name); the catalogue showing them.
- The node agent reading the index.
- A comparison of two issues of a report held (Enterest's spec 0018).
