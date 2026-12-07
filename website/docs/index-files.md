---
title: The index
---

# The index: what a channel says beyond its binaries

A signed channel serves, beside its extensions, one small tree of files under its prefix (spec
0050): the **index**. A mirror, a bundle or a tool reads from it everything a repository says about
its builds that is not a binary: the names it has, each entry's summary, icon, links and licence
text, the builds it took back, and the documents about a build (reports, SBOMs, notes) with their
issuers' signed statements. DuckDB never asks for these paths.

```text
<prefix>/-/index.info.json                 the root, signed by the channel's serving key
<prefix>/-/index/<name>.info.json          a name's part: metadata, builds, revoked builds
<dir of the build's file>/<name>.info.json a build's info: the documents about that build
<prefix>/-/artifacts/<name>/<sha256>       an icon or a document's content
```

`<dir of the build's file>` is the build's directory in either layout:
`<prefix>/<duckdb_version>/<platform>/` and
`<prefix>/<name>/<version>/<duckdb_version>/<platform>/`. An info is the same bytes at every path
that serves its build.

**Only the root is signed**, with the key that signs the channel's binaries (the one in
`.well-known/duckdb-extension-repo.json`). A part is bound by its SHA-256 in the root, an info by
its SHA-256 in its part, an artifact by its SHA-256 in the file that lists it. Every path a file
names (`href`) is relative to the prefix.

Nothing of the index is stored: kista computes a name's part and infos from what the channel
serves, the entry's [metadata](catalogue.md#give-an-entry-an-icon-and-a-summary) and the documents
the tenant [offers](attachments.md), as canonical JSON, so every replica answers the same bytes. A
passthrough channel has no key of its own and no index: these paths answer `404` there.

## Who is answered

All four take `GET` and `HEAD`.

| Path | Answered |
| --- | --- |
| the root | anyone: the root in the caller's view |
| a part | the public part; the whole part to a token holding `install` on the name; `404` for a name with nothing in the caller's view |
| a build's info | exactly as the binary beside it, a miss included (`401` without a token, `404` with one); a miss fetches nothing from an upstream |
| an artifact | whoever is served a part or an info of the name that lists it; else `404` |

- **Views.** A caller sees the public builds, and the private ones of the names it holds `install`
  on. A part has two variants, public and whole, and a root lists for each name the hash of the
  caller's. The public view holds public names and the keys of their documents only: a change to
  something private moves no public `ETag`.
- **Whoever may install a build may read its documents.** There is no separate grant. For a public
  build that is anyone, whatever audience a document has in the API: a tenant chooses what it
  lists, document by document.
- **An `Authorization` header that does not give an accepted token is `401`** on the root and the
  parts, never the public view: a token the tenant refuses, two headers, another scheme than
  `Bearer`, an empty token, a token over plain http (kista never reads one), a server that verifies
  none. Whoever sends a credential here means it, and must not take the public view for its own. A
  server token and a retired API key are no token, as on the binaries. A failed read of the
  tenant's grants is `503`, on an artifact too. On an info and an artifact a header that gives no
  token is no token, as on the binary.
- **A suspended tenant** answers the root and the parts only to a token holding `install` on a name
  of the channel (anyone else: `404`, whatever else is wrong with the request): a root with
  `partial: true` and, for the names the token holds, parts with their `revoked` rows and nothing
  else. It still takes builds back.

## What the files hold

The formats are frozen with the release that first serves them; `v` is each file's major.

```json
{ "payload": "<base64>", "key": "sha256:<fingerprint>", "signature": "<base64>" }
```

is the root as served: the payload's exact bytes, and RSA PKCS#1 v1.5 over SHA-256 of
`kista-index-v1\0` followed by them. The payload:

```json
{ "v": 1, "package_type": "duckdb_extension", "issued_at": "2026-12-03T10:00:00Z",
  "names": [ { "name": "acl", "sha256": "<of the part's bytes>" } ],
  "issuers": [ { "issuer": "https://kista.example/api/v1/tenants/acme",
                 "keys": [ { "public_key": "<base64 SPKI DER>" } ] } ] }
```

`issuers` are the public keys of the statements in this view's infos: the tenant's
[attestation keys](attachments.md) that signed them. `partial: true` says the names are not all of
the channel's. `issued_at` is when this replica signed; it orders nothing.

A part:

```json
{ "v": 1, "name": "acl",
  "revoked": [ { "version": "1.4.1", "platform": "linux_amd64", "body_hash": "…", "state": "withdrawn", "reason": "…" } ],
  "meta": { "summary": "…", "docs": "https://…", "homepage": "https://…", "repository": "https://…", "license": "Apache-2.0" },
  "icon": { "href": "-/artifacts/acl/<sha256>", "sha256": "…", "size": 4096 },
  "builds": [ { "version": "1.4.2", "platform": "linux_amd64", "body_hash": "…",
                "info": "<sha256 of the info's bytes>", "href": "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json" } ] }
```

- `revoked` are the builds the channel took back, each at its strongest state (`withdrawn`,
  `blocked`, `yanked`): a build taken back is served at no path, so no file beside it could say so.
- `builds` are the builds the channel serves at a path in the view. A build without documents has
  no `info` and no file. `href` is one of the build's paths; the info answers at each.
- `meta` and `icon` are the entry's metadata, of the source the channel serves the name from.

An info:

```json
{ "v": 1, "name": "acl", "version": "1.4.2", "platform": "linux_amd64", "body_hash": "…",
  "artifacts": [
    { "kind": "withdrawal", "statement": "<base64>", "signature": "<base64>" },
    { "kind": "report", "media_type": "application/vnd.kista.report+json", "href": "-/artifacts/acl/<sha256>",
      "sha256": "…", "size": 81234, "statement": "<base64>", "signature": "<base64>" } ] }
```

It lists the tenant's own and its publishers' documents about the build's body that are offered
(`feedable`), each with the statement the tenant's attestation key signed, unchanged, and the
withdrawals: the last statement about a document that withdraws it (a document removed), for as
long as kista holds it. What a newer file no longer lists says nothing: a document that is no
longer offered leaves the info without a withdrawal, and a reader that has it keeps it. A document
goes only by its issuer's withdrawal.

## Headers and caching

| Answer | Headers |
| --- | --- |
| the root and a part, without a token; an info and an artifact under a public build | `Cache-Control: public, no-cache, no-transform`, as a public binary |
| any of them in a token's view or under a private build | `Cache-Control: private, no-cache` |
| all | `Vary: Authorization`, `X-Content-Type-Options: nosniff`, an `ETag`, `304` on `If-None-Match` |
| an artifact | its kind's media type (an icon: `image/png`), never `text/html`; `Content-Disposition: attachment`; `Content-Security-Policy: sandbox` |

An artifact is a download: a `GET` takes one of the replica's and of the client's download slots
(`serve.max_downloads`, `serve.max_downloads_per_client`; `503` with `Retry-After` when none is
free) and is sent within the time the API gives a document.

A replica signs a view's root on the first request for it, once however many ask at the same time,
and keeps it in memory: the public view's with the channel's parts, a token's view's one per view,
[`info.root_cache`](configuration.md#info) bytes in all. Once its copy is older than
[`info.root_age`](configuration.md#info) it signs again, so `issued_at` shows a live source. The
root's `ETag` is of the payload without `issued_at`, and of the serving key: replicas agree on it,
signing again moves nothing a reader holds, and a rotated serving key moves it, so that a mirror
reads the root the new key signed and sees a key it does not pin. The parts and infos a replica
computed are kept by channel, in [`info.index_cache`](configuration.md#info) bytes. While the key source is down, a root this replica has not signed, or whose
copy is older than `info.root_age`, answers `503` (`304` to a reader that holds it); a younger
copy, the parts, the infos and the artifacts are answered as before.

## Sizes

A root, a part and an info are each at most 4 MiB: the format's bound, the same for every reader
and writer, and no setting. A writer leaves out only what a reader loses nothing by:

1. an info's documents, down to [`info.max_size`](configuration.md#info): superseded ones first,
   then the oldest; the content of a document left out is no artifact;
2. then a part's `builds`, those of the oldest versions first, when the part does not fit 4 MiB.

Both are logged. What only takes away is never left out: when a part's `revoked` rows, an info's
withdrawals or a root's names do not fit 4 MiB, kista **does not serve that file** (a root is
refused before anything signs it, and answers `503`). Beside a part that is not served the root
says `partial: true` and lists the name no more (a reader removes nothing on a partial root), the
part answers `503`, a build whose info is not served has no `info` in its part, and the tenant's
administrators see why in the event
[`index.refused`](observability.md#events), told once per file and reason.
