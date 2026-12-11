---
title: Publishing and promotion
---

# Publishing and promotion

Your own builds enter the catalogue as the tenant's own source, `tenant:<tenant>`, and reach a
channel by its rules and follows, or by a placement by hand (spec 0053):

- **over the API**: CI of any forge, signing its requests with one of the tenant's
  [publisher keys](#publisher-keys), or a tenant administrator (the upload by hand), uploads the
  file into the [catalogue](#publishing-into-the-catalogue) as the tenant's own source, and
  the channels whose rules or follows take it place it (the developer kit's route);
- **with the CLI** on the server: `kista admin catalogue add`, as the server administrator, then
  `kista admin release place` ([Placing from the catalogue](#placing-from-the-catalogue));
- **from the previous channel**: a version live in one channel (usually `staging`) is placed in the
  next (`prod`) with that channel's signature, by a holder of `promote` there
  ([Placing from the catalogue](#placing-from-the-catalogue)). Nothing is copied.

A build is never published straight into a channel.

Every route below is under `/api/v1/tenants/{tenant}`. The design reasoning is in
[spec 0008](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0008-publication/spec.md).

## What is checked

kista checks the uploaded file before anything is committed. A file that fails any check is refused
with `400`, naming the check.

1. **The footer.** The `version` and `platform` you declare must equal what the file's footer says.
   A CI job that picked the wrong artifact fails instead of publishing it.
2. **The metadata prefix.** The 22-byte prefix DuckDB's build writes before the metadata must be
   there. kista never rewrites a body it signs.
3. **The binary format** matches the platform: `linux_*` is an ELF shared object, `osx_*` a thin
   Mach-O dylib or bundle, `windows_*` a PE DLL, on the platform's machine (`amd64`, `arm64`).
   `wasm_*` and unknown platforms are refused.
4. **The entry point.** The binary must export the symbol DuckDB looks up to load the name, and no
   other extension's entry point:

   | ABI in the footer | Symbol |
   | --- | --- |
   | `CPP` (or empty) | `<name>_duckdb_cpp_init` |
   | `C_STRUCT_UNSTABLE`, or `C_STRUCT` with C API `v2.x.y` | `<name>_init_c_api_v2` |
   | any other `C_STRUCT` | `<name>_init_c_api` |

   So a binary built as `y` cannot be published as `x`. This is a naming check, not a code review:
   whoever publishes a name controls the code behind it.
5. The trailing 256 bytes (a signature the upload may carry) are ignored and replaced by the
   channel's signature.

To see what a file's footer says before you publish it, run `kista ext inspect <file>`: it prints
the platform, ABI, DuckDB or C API version, extension version, body hash, and the licence keys
of an extension built with the kista SDK.

The build's DuckDB version must be registered on the server (`kista admin version add`; a
`c_struct` build's is not checked), otherwise the answer is `400`. A channel places only the builds
it serves: a `cpp` or `c_struct_unstable` build needs its exact DuckDB version in the channel's
list, a `c_struct` build a channel version whose C API maximum accepts it (see
[Tenants and channels](administration/tenants-and-channels.md)).

## Versions, platforms and slots

A release fills a **slot**: (channel, source, name, extension version, platform, and the DuckDB
version for `cpp` and `c_struct_unstable` builds, or `capi:<major>` for `c_struct` builds). One
extension version therefore ships one file per platform and DuckDB version, and may ship both a C
API v1 and a v2 build. A slot is its source's ([A name's source in a
channel](upstreams.md#a-names-source-in-a-channel)): another source may release the same version of
the name in the channel, and the channel serves the one whose source it selected.

- **A published version is immutable** within its source, the tenant's own included, in the
  catalogue and every channel. The same body again is the existing build (`200`); another
  body for the version's slot is `409`, whichever channel the first one went to. A fix is a new
  version. A body another source has is a build of the tenant's own (`201`).
- A yanked release keeps its slot, and so does a retired one ([Retention](administration/tenants-and-channels.md#retention)):
  any body for a retired release's slot is `409` (problem type `…/retired`); restore it instead.
- The extension version is matched exactly and case-sensitively: `1.0` and `v1.0` differ, and DuckDB
  asks for the string as typed in `INSTALL x FROM r VERSION '…'`.
- Platforms follow DuckDB's names: `linux_amd64`, `linux_arm64`, `osx_arm64`, `windows_amd64`, ...

**Current.** A release placed (automatically, or by hand by default) becomes the one DuckDB gets on
the plain path (`INSTALL x FROM r`). A placement by hand with `"current": false` (`release place
-not-current`) is served only on the versioned path (`INSTALL x FROM r VERSION 'v1.2.0'`) until
someone makes it current. "Current" is decided per
caller: a caller who may not see private releases gets the newest public one.

## Visibility

A release is `public` (served to anyone) or `private` (served only to a token holding `install`; see
[Access](access.md)). Over the API a publication is **private unless you pass
`visibility=public`**, so a forgotten parameter never publishes to everyone. The CLI's
`catalogue add` is public unless you pass `-private`.

A release is public only if its build is, unless the build's source is the tenant itself (spec
0053). The tenant may release its own private build as public. A
mirror's build is as its upstream is now (private while the upstream is private or removed), and
the credential or bundle it came through is a ceiling besides (`allow_public`): making such a
release public otherwise is `409`. Making a release private no longer makes its build private.

## Names and the channel's rule

No name is reserved, and kista keeps no list of names. A publisher key publishes any name of its
tenant, and `promote` on a tenant, a channel or an extension group reaches every name in its scope, the names DuckDB's core and
community repositories have among them (`httpfs`, `h3`).

What holds a name in a channel is the channel's **rule** for it
([A name's source in a channel](upstreams.md#a-names-source-in-a-channel)):

- a channel serves each name from one source. The first rule written for a name names its source
  (the tenant itself, `tenant:<tenant>`, another tenant's own source, or an upstream, the
  server's): a follow's, a placement by hand's (`manual`), or an administrator's;
- a placement under a name whose rule names another source is refused (`409`, problem type
  `…/source`), whatever the caller's grants. An administrator of the channel switches the source to
  let it in;
- a channel that must take a name from one source gets a rule for it beforehand: a channel
  administrator writes a rule for any name and any such source before a build exists.

A client gets a signed channel's `httpfs` only by `INSTALL httpfs FROM <repo>`: DuckDB autoloads
core extensions under its own keys only ([DuckDB](duckdb.md#autoloading-and-the-passthrough-channel)).
See [Who can take a name in a channel](security.md#who-can-take-a-name-in-a-channel).

DuckDB's alias names (`http`, `https`, `s3`, `postgres`, `sqlite`, ...) and Windows device names are
refused by the name grammar: DuckDB rewrites an alias before it builds the URL, so nothing could ever
install them. Aliases are `duckdb_extension`'s: a package of another
[type](concepts.md#packages-and-package-types) has none.

## Who may publish

| Action | Needs |
| --- | --- |
| Publish name `n` into the catalogue (the developer kit's route) | one of the tenant's [publisher keys](#publisher-keys) (any name) |
| Upload a build by hand (the same route, a token) | `admin` on the tenant: a tenant administrator, never an extension's; refused while [`publishers.tenant_keys`](configuration.md#publishers) is off |
| Take back a version of the tenant's own | `admin` on the tenant ([Take-backs](upstreams.md#take-backs)); only a server administrator lifts a take-back |
| Place `n` in channel `c` by hand | `promote` covering (`c`, `n`); without `admin` on `c`, only a version live in `c`'s previous channel of the order ([below](#placing-from-the-catalogue)) |
| Read the extension's releases in `c` | `admin` or `promote` covering (`c`, `n`) |
| Block a body, manage the publisher keys | `admin` on the tenant (the keys: a server administrator's while `publishers.tenant_keys` is off) |

`publish` is a publisher key's alone (spec 0053 phase 5b-1): no grant carries it (a grant naming it
is `400`), and CI identities publish with keys. `promote` is **never implied by `admin`**, and an
issuer-wide grant (`issuer:<record>`) cannot carry it. A placement is into a `signed` channel of
the tenant; nothing is placed by hand into a passthrough channel. A publisher key holds no grant.
What a key and a tenant administrator's upload (or `catalogue add`) bring is one source,
`tenant:<tenant>`: every channel following it, or holding an `auto` rule of the name, places it
after the channel's delay, without `promote`.

A person's token used to publish, place or block must be fresh: issued within
`auth.admin_token_max_age` (default 1h), with a `sub` or client claim naming the writer. A DuckDB
secret holding a long-lived install token is not enough.

## Publishing over the API

A publication is into the catalogue, as the tenant's own source, naming no channel
([Publishing into the catalogue](#publishing-into-the-catalogue) says what places it and what the
answer holds). The channel's route, `POST …/channels/{c}/extensions/{ext}/releases`, answers `405`;
its `GET`, the channel's releases of the name, stays.

```text
POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds
     ?version=<ext version>&platform=<platform>[&visibility=public|private][&type=<package type>]
     Content-Type: application/octet-stream
     Content-Length: <required>
     body: the extension file
```

```bash
curl --fail-with-body -sS -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @build/release/extension/acl/acl.duckdb_extension \
  "https://kista.example.com/api/v1/tenants/acme/catalogue/extensions/acl/builds?version=v0.3.0&platform=linux_amd64&visibility=private"
```

The answer is `201` with the build (`200` when the source has the body already):

```json
{
  "id": "4f0c…",
  "platform": "linux_amd64",
  "slot": "capi:1",
  "abi": "c_struct",
  "c_api": "v1.2.0",
  "body_hash": "9a1b…",
  "visibility": "private",
  "origin": "publication",
  "checked": true,
  "created_at": "2026-10-12T09:30:00Z",
  "state": "available",
  "source": "tenant:acme",
  "placed": [{"channel": "staging", "state": "active"}]
}
```

| Status | Meaning |
| --- | --- |
| `400` | a footer, prefix, format or entry-point mismatch; an unknown query parameter (`current` included: a placement decides it); a DuckDB version not registered on the server; an upload that ended before its length |
| `401` | no valid token, or a stale one; for a signed request, see [Signed requests](#signed-requests) |
| `403` | `publishers.tenant_keys` is off: a tenant principal uploads nothing by hand (type `forbidden`) |
| `404` | the token may not upload into the tenant (a tenant administrator's) |
| `405` | `POST` on a channel's `…/extensions/{ext}/releases`: publish into the catalogue |
| `408` | the upload was slower than `serve.min_rate` |
| `409` | the source's slot of the version holds another body (a purged build's too); the body is blocked; a taken-back version or body (`…/withdrawn`) |
| `411` | no `Content-Length` (chunked uploads are refused) |
| `413` | longer than `blob.max_body` plus the 256-byte signature |
| `415` | a `Content-Type` other than `application/octet-stream` |
| `429` | busy or full, by its problem type (below) |

A client that sends `Expect: 100-continue` gets its `401` or `404` before sending the file.

**A `429` says why in its problem type** (spec 0037), so a CI script acts on the type:

| Type | Why | `Retry-After` | A script |
| --- | --- | --- | --- |
| `…/upload-slots` | too many uploads at once, of the caller, the tenant or the server | `5` | retries |
| `…/ingest-busy` | every ingest slot is taken | `5` | retries |
| `…/rate-limited` | the per-client rate limit | the limiter's | retries |
| `…/catalogue-full` | the source's backlog (the stored bodies of its builds no release holds) is at `catalogue.max_bytes` | none | stops: it clears when the source's builds no release holds are purged, or placed in a channel (a released build counts nothing) |

A publication's body is read before the source's backlog is checked (`catalogue.max_bytes`: it
carries no digest before its body), so a full backlog costs one upload per refused publication;
a body the source has already is no new entry and always passes.

**Limits.** The upload must arrive at no less than `serve.min_rate` (default 16 KiB/s) and within
`Content-Length / min_rate` plus a minute. At most `publish.max_per_principal` uploads run at once
per caller (each publisher key is a caller of its own; an attachment takes one too) and
`publish.max_per_tenant` per tenant, and uploads leave one of `blob.max_ingests` free
for the CLI and upstream intake. The counters are per replica.

```yaml title="kista.yaml"
publish:                     # file-only
  max_per_principal: 2       # 1..64, default 2
  max_per_tenant: 8          # 1..256, default 8
```

See [Configuration](configuration.md) for every setting.

## Publishing with the CLI

On a host with the server's configuration, the server administrator puts a file into the tenant's
catalogue, then places it in a channel:

```bash
kista admin -config /etc/kista/kista.yaml \
  catalogue add acme build/acl.duckdb_extension -name acl -private
kista admin -config /etc/kista/kista.yaml \
  release place acme/staging -name acl -source tenant:acme -version v0.3.0
```

It is an upload by hand as the tenant: the build lands in the catalogue as the tenant's own source,
`tenant:acme` (`catalogue.arrival`), the source a publication lands in, and every build is checked
(spec 0008: the footer, the prefix, the format and the entry point). The channels whose rules or
follows take the tenant's source place it at once, as a publication is (`catalogue add` prints
where); the placement by hand places it anywhere else, writing the name's `manual` rule where it has
none.

| Flag of `catalogue add` | Meaning |
| --- | --- |
| `-name <name>` | the extension name (required; the footer has none) |
| `-private` | a private build (the CLI's default is public) |
| `-type <t>` | its [package type](concepts.md#packages-and-package-types), `duckdb_extension` by default |

`-` reads the file from standard input. `release place` takes `-private` and `-not-current` (served
on the versioned path only). The CLI is not limited by grants. See
[commands](administration/commands.md) for the rest of `release` and `catalogue`.

## Publishing into the catalogue

A build is published into the [catalogue](upstreams.md#the-catalogue-and-a-channels-rules), as the
tenant's own source, naming no channel: the **developer kit's route** (spec 0053 phase 4c), the one publication route.

```text
POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds?version=&platform=[&visibility=][&type=]
```

Every build lands as the tenant's own source's, `tenant:<tenant>`, whoever publishes it (one of the
tenant's keys, a tenant administrator's upload, the server administrator's `catalogue add`), and the
tenant's channels whose rules or follows take that source **place it at once**, as an upstream's
arrivals are: an `auto` rule or follow once the channel's delay has passed (a channel with a delay
places it when the delay ends, by the placement pass), a `manual` one no new version by itself (it
waits for an administrator, who places it by hand; the versions it holds are completed). A channel
that takes nothing from the tenant's source serves nothing of it. A placement that fails leaves the
build in the catalogue for the placement pass, which finishes it; the publication succeeds all the
same. Another tenant's channels may take the source too (spec 0053 phase 5b-5: every tenant reads
every source): they place its builds by their own rules and follows through the placement pass, and
a private build is released private there (only the tenant itself releases its private build as
public).

The request is [above](#publishing-over-the-api): the body is the file, a key signs it as any
request (the signed statement is checked, not recorded on the build: the build records the key in
its provenance, and a placement records who placed it), and its checks and answers are there: the
footer, the prefix, the format and the entry point (`400`), a blocked body or
another body in the source's slot of the version, a purged one's included (`409`), a taken-back
version or body (`409`, `…/withdrawn`), the upload's limits and the `429` types. The build's DuckDB
version must be registered on the server, rather than served by a channel (a C API build's is not
checked). A key publishes any name of the tenant, and so does a tenant administrator's upload by
hand; an extension's administrator uploads nothing (spec 0053 phase 5b-1). The same body again
answers the build as it is, whatever `visibility` asks; a purged build's body brings it back. The
answer is the build (`201`, or `200` when the source has the body already):
`{"id", "platform", "slot", "abi", "duckdb_version", "c_api", "body_hash", "visibility", "origin",
"checked", "created_at", "state", "source", "placed"}`:
- `source` is the build's source as kista names it, `tenant:<tenant>` (the entry an [icon and a
  summary](#an-entrys-icon-and-summary) are written to);
- `placed` is every channel the build is released in once its placements completed,
  `[{"channel", "state"}]`, `[]` when no channel takes it now; it is **left out** when a placement
  failed or the placements could not be read (the placement pass finishes it): a client then reads
  where it is from the catalogue (`GET …/catalogue/{source}/extensions/{ext}`, a tenant
  administrator's) or the channels' releases;
- `state` is `available`, or `withdrawn` once the version is
  [taken back](upstreams.md#take-backs) (with `withdrawn_at`; the reason is the take-back's).

The CLI's form is `kista admin catalogue add <tenant> <file|-> -name <name> [-private]` (the server
administrator's, the tenant's own source, placed at once by the channels that take it).

**Making a channel take the tenant's builds.** Make it follow the tenant's own source (`channel
follow <tenant>/<channel> tenant:<tenant>`, `auto` or `manual`), or give it a rule of each name
naming it, then publish with the route above (`kista_publish.py`'s, extension-ci-tools `0f64905`
or later, below). A channel's delay is then the time to look at a build, or to remove a stolen
key, before it is served there.

The catalogue is per [package type](concepts.md#packages-and-package-types): a publication into it
names its type in the query (`?type=`, `duckdb_extension` by default), which a key's signed
statement covers like the rest of the request; the catalogue's routes and `kista admin catalogue`
take `?type=` / `-type`. A build's identity and slot are within its type, and this server reads
DuckDB extensions only: another type is refused (`409`).

## Placing from the catalogue

Every build that arrives is a build of its source in the server's one
[catalogue](upstreams.md#the-catalogue-and-a-channels-rules), which every tenant reads (spec 0053
phase 5b-5). Placing releases a version of a name from a source in a channel: any tenant's own
source, or any upstream; every build of the version the channel serves, all or none, signed
with the channel's key.

```text
POST /api/v1/tenants/{t}/channels/{c}/extensions/{ext}/releases/place
{"source": "upstream:core", "version": "1.2.0"}
optional: "visibility": "private", "current": false, "package_type": "duckdb_extension"
```

```bash
kista admin -config /etc/kista/kista.yaml \
  release place acme/prod -name h3 -source upstream:community -version v4.1.2
```

It is also how a tested version moves from one channel to the next: a holder of `promote` places
the version its previous channel of the order serves.

```bash
curl --fail-with-body -sS -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"source":"tenant:acme","version":"v0.3.0"}' \
  https://kista.example.com/api/v1/tenants/acme/channels/prod/extensions/acl/releases/place
```

- It needs `promote` on the name in the channel, which `admin` does not imply; a publisher key
  places nothing (`401`). A placement by hand is the manual rule (spec 0053): where the name has no
  rule yet, or one naming a removed source, the placement writes it, mode `manual`, whoever places.
  A channel administrator who
  holds `promote` places any checked build of the catalogue the channel serves. Anyone else places
  only a version live (active or deprecated) in the channel's previous channel of the
  [order](administration/tenants-and-channels.md#the-channels-order), whose rule there names the
  same source: the builds of the version released there, with their visibility there (public where
  public, even a build that arrived private; private where private; a mirror's no wider than its
  upstream now); for anything else (no previous channel, a previous channel serving the name from
  another source, no such source or build, a version the previous channel does not serve) it gets
  `404`. A placement under a name whose rule names another source is `409` (problem type
  `…/source`). A build whose body a purge took is never placed again (until the same body brings it
  back), and a taken-back version is placed by no one (`409`, problem type `…/withdrawn`).
- A removed source brings no new release: a placement of its build is `400` ("… was removed: it
  brings no new release"), in every channel; its releases already placed stay.
- A placement by hand never waits for the channel's delay.
- The version's builds that arrive later for another DuckDB version or platform the channel serves
  are placed by the placement pass: the channel holds the version, not its builds.
- **Visibility** is the build's as it arrived (a mirror's, or a publication's), unless you ask for
  `private`; a private upstream's credential keeps it private. A mirror's build keeps origin
  `upstream` and its original signature.
- The answer is `201` with `{"releases": [...]}`, or `200` when the channel already holds them all
  with the same choices; `404` when the catalogue has no build of the version the channel serves.
- A placement takes builds of the channel's [package type](concepts.md#packages-and-package-types)
  only; a body naming another `package_type` is `409`.

### A stolen key

A source has no hold: a channel's own delay is the one delay, for automatic placements only, and
the time to remove a stolen key before its builds reach the channel automatically
([Holds](upstreams.md#holds)).

Removing one of the tenant's publisher keys with `?take_back_since=<RFC 3339 time>` (`tenant
publisher-key remove … -take-back-since <time>`; spec 0053 phase 5b-1) takes back, in the
removal's transaction, every version of the tenant's own source with a build the key published at
or after that time, wholly (every platform), with the reason `its publisher key was removed` (the
fingerprint is in the removal's event, not in the reason every reader sees):
served nowhere at once, wherever it was placed, and never published again
([Take-backs](upstreams.md#take-backs)). The answer is `200` with `{"taken_back": [{"name",
"version"}]}` (a version taken back already is left out); the removal's event,
`publisher.key.remove`, carries `take_back_since` and how many it took back, and each version is a
`catalogue.withdrawn` event. A time in the future is `400`. A server administrator lifts a
version that should stay. An upload in flight when its key is removed is refused (`401`). A
rotation without `take_back_since` keeps everything (`204`).

A build uploaded without a key, a tenant administrator's upload by hand, one with the server token
on the tenant's route or by `kista admin catalogue add`, carries no key fingerprint, so a key's
`take_back_since` never takes it back: take such a version back by name
([Take-backs](upstreams.md#take-backs): the tenant's administrators their own source's, a server
administrator any).

## An entry's icon and summary

A publisher key sets the metadata of the tenant's own source's entries: the icon and the summary
(spec 0036), the links and the licence text (spec 0050; what they are and who else sets them:
[The catalogue](catalogue.md#give-an-entry-an-icon-and-a-summary)), with a signed request, any key
of the tenant:

```text
PUT /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/meta[?type=]
    {"summary": "Geometry tools", "icon": {"content_type": "image/png", "data": "<standard base64>"},
     "docs": "https://docs.example/geo", "homepage": "https://geo.example",
     "repository": "https://github.com/acme/geo", "license": "Apache-2.0"}
GET /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/meta[?type=]
GET /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/icon[?type=]
```

`{source}` is `tenant:<the tenant's name>`; any other source, or an entry that does not exist (no
build of the name and type from the source), answers `404`. A signed `GET` names an empty body, as
`whoami` does.

- **The whole metadata.** A `PUT` replaces every member (`summary`, `icon`, `docs`, `homepage`,
  `repository`, `license`): one left out or `null` is cleared, and so is a text member sent as `""`.
  The icon is new (`{"content_type": "image/png", "data": …}`), the stored one kept by its hash
  (`{"sha256": "<the icon's sha256>"}`), or `null`. To change one member alone, read the metadata
  and send the others back, the icon by its hash: a hash that is no longer the stored one is `409`,
  type `conflict` (someone wrote meanwhile: read again). The same metadata again changes nothing.
  **A client written before the links existed** sends the summary and the icon only, and so clears
  the links and the licence text someone else set: update it to send back what it read.
- **The links and the licence text** (`400`, type `invalid`, naming the member): `docs`, `homepage`
  and `repository` are absolute `https` URLs without credentials, in ASCII (anything else
  percent-encoded, an internationalised host in its `xn--` form), their host a DNS name or an IPv4
  address of four decimal parts, a port at most 65535, at most `url_max` bytes; `license`
  is plain text under the summary's character rules, at most `license_max` characters. kista never
  fetches a link.
- **The answer**: `{"source", "name", "summary": string | null, "icon": {"sha256", "width",
  "height"} | null, "docs", "homepage", "repository", "license" (each a string or `null`), "set_at",
  "signed_at", "limits"}`; `set_by` too, of the tenant's own source, to the tenant's administrators
  and its channels' administrators, and to server administrators only.
- **The bounds** are the server's [`metadata`](configuration.md#metadata) settings, answered as
  `limits`: `{"summary_max", "license_max"` (code points)`, "url_max"` (bytes)`, "icon_max_size"`
  (bytes)`, "icon_min_side", "icon_max_side"` (pixels)`}`. A client reads them instead of holding
  the defaults named on this page.
- **Replay.** A signed write whose `signed-at` is older than the entry's `signed_at`, or the same
  second with another body, is `409`, type `stale`: within the five minutes a signed request lives, a
  captured one never undoes a newer write, and the same request again changes nothing. Every
  accepted signed write moves `signed_at` to its `signed-at`; a token's write (an administrator's)
  that changes something moves it to the later of kista's clock and
  `signed_at` (it never goes back), and a token's write that changes nothing writes nothing. A client
  answered `stale` reads again, and waits until its clock passes `signed_at` when that is ahead of
  it. A request signed ahead of kista's clock (within the five minutes) and never delivered can still
  land within its window, over a token's write made before its `signed-at`.
- **Checked first.** A write is checked against the entry (stale, a kept icon changed), the key, and
  the byte cap before anything is uploaded; an icon the entry has already is not uploaded again
  while its object is there and matches (a missing one is uploaded again: the write repairs it). A
  write that fails after its icon was uploaded leaves the object to the collector, and is recorded.
- **The body** is at most the largest icon in base64 and 64 KiB: about 405 KiB with the default
  256 KiB icon (`413`, "the body is at most 405 KiB"); every other management route keeps 64 KiB.
  The caller is authorized before the body is read.
- **The rate**: a caller's metadata writes in a tenant (each publisher key's its own) are limited,
  on each replica, to one a second in bursts of ten (`429`, type `rate-limited`, with `Retry-After`), beside the API's
  per-client rate. A write spends it only once its body is the signed one and it passed its checks:
  a captured request replayed (`stale`) spends none.
- **The byte cap**: the icon counts toward the source's `catalogue.max_bytes` with its builds; a
  write that grows it beyond the cap is `429`, type `catalogue-full`, with no
  `Retry-After` (a smaller icon, or the same one kept, passes).
- **Busy**: a write of an icon the collector is deleting waits up to ten seconds, then answers `503`
  with `Retry-After`.
- A key removed while the write is in flight writes nothing (`401`).
- **Recorded**: a stale write, and one that failed after its icon was uploaded, are `catalogue.meta`
  events with the outcome `refused` or `failed` and a `reason`.

**The icon's rules** (`400`, type `invalid`, naming the rule):

- `content_type` `image/png`, at most 256 KiB, square, 64 to 512 pixels a side (the defaults of
  `metadata.icon_max_size`, `icon_min_side` and `icon_max_side`);
- PNG chunks: the image's own (`IHDR`, `PLTE`, `tRNS`, `IDAT`, `IEND`) and `sRGB`, `gAMA`, `cHRM`,
  `pHYs`, `bKGD` with their exact sizes and in the PNG specification's order, each once but `IDAT`,
  the `IDAT` chunks consecutive and their image data ending with the last of them, nothing after
  `IEND`;
- refused, never stripped: colour profiles (`iCCP`), text (`tEXt`, `zTXt`, `iTXt`), Exif (`eXIf`),
  animation (`acTL`, `fcTL`, `fdAT`), `sPLT`, and any other chunk. Most exporters write some of
  these; strip them first:

```bash
oxipng --strip all icon.png            # or
pngcrush -rem allb icon.png icon-stripped.png
```

kista keeps the bytes as sent, so the same icon has one hash wherever it goes, and serves the icon
with its own type and headers (`image/png`, `nosniff`, `Content-Security-Policy: default-src 'none';
sandbox`, `inline`, `same-origin`, `no-store`), after the caller is authorized and the entry found,
checked against its hash.

With the [CI script below](#publishing-from-ci):

```bash
M="/api/v1/tenants/acme/catalogue/tenant:acme/extensions/geo_tools/meta"
printf '{"summary":"Geometry tools","icon":{"content_type":"image/png","data":"%s"}}' \
  "$(base64 < icon.png | tr -d '\r\n')" > meta.json
{ read -r ST; read -r SIG; } < <(signed PUT "$M" meta.json)
curl --fail-with-body -sS -X PUT "$KISTA$M" -H "Kista-Statement: $ST" -H "Kista-Signature: $SIG" \
  -H "Content-Type: application/json" --data-binary @meta.json
```

The publication's body stays the file alone: the metadata travels in its own request, and a new
version keeps the entry's metadata. `kista_publish.py` in the [developer kit](#publishing-from-ci)
sets them with `--entry-summary <text>` and `--icon <file.png>` after an extension's builds: it
reads the metadata, checks the values against the `limits` it answers, merges what is given (the
icon kept by its hash), sends back the links and the licence text as it read them, and writes only a
change; an empty value clears that field. `_kista_publish.yml` passes its `entry_summary` and
`icon` inputs (an empty input leaves the field as it is). The entry is the tenant's own,
`tenant:<tenant>`, as the publication's answer names it (`source`). Use the kit from
extension-ci-tools `0f64905` or later: an older kit stops before the upload when given
`--entry-summary` or `--icon`.

## Changing a release

An administrator of the extension (or of its channel or tenant) changes a release with
`POST …/channels/{c}/extensions/{ext}/releases/{id}/{change}` and `If-Match` with the release's ETag
(`*` for any), or `kista admin release <change> <tenant>/<channel> <release-id>`:

| Change | Effect |
| --- | --- |
| `yank` | final: never served again; the previous release becomes current again |
| `deprecate` | still served on the versioned path, no longer current |
| `activate` | a deprecated release is active again |
| `current` | makes an active release current (a rollback, or a release placed with `"current": false`) |
| `public`, `private` | changes visibility |
| `restore` | a retired release back to the state it had (active or deprecated), keeping its sequence number: current again only if nothing newer is. It holds until the next pass unless the rule or a pin keeps it; pin what must stay (a channel administrator's act) |

A release is in one of four states: `active`, `deprecated`, `yanked` (final: do not run it) and
`retired`: the channel's [retention](administration/tenants-and-channels.md#retention) took it out
of the channel (housekeeping, not a security event). A retired release is served nowhere: DuckDB gets
the channel's missing answer, the same as for a version that never existed, and the index shows it
`retired`. It stays signed, so a `restore` serves it again at once, until the next pass unless the rule or a pin keeps it: pin what must stay (a channel administrator's act); a
`yank` and a purge take it too. A taken-back build's release is never restored.

`DELETE …/releases/{id}` (and `kista admin release purge`) deletes a yanked or retired release for
good; its slot stays taken (see [Storage](storage.md)).

Every change bumps the channel's release version, so every replica serves the change at the next
request.

## Blocking a body

A tenant administrator can **block** a body hash: every release of that body in every channel of the
tenant, passthrough channels included, is yanked, and the body is never released again in the
tenant (publication, `catalogue add`, placement and upstream intake all check it).

```bash
curl -sS -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"body_hash":"9a1b…","reason":"CVE-2026-1234"}' \
  https://kista.example.com/api/v1/tenants/acme/blocks
```

| Route | |
| --- | --- |
| `GET /blocks`, `GET /blocks/{hash}` | list, read |
| `POST /blocks {body_hash, reason}` | `201`; blocking a blocked hash sweeps again and answers `200` |
| `DELETE /blocks/{hash}` | `204`; the body may be released again, yanked releases stay yanked |

CLI: `kista admin block add <tenant> <hash> -reason …`, `block list`, `block remove`. A hash the
tenant does not hold may be blocked ahead of time. A tenant holds at most 10,000 blocks by default (`limits.ceilings.blocks`). The index
shows `blocked: true` on a yanked row whose body is blocked. A block stops one artifact; to stop a
key, remove it (with `take_back_since` for a stolen one). A remote's blocks and take-backs are never
applied here ([Upstreams](upstreams.md#revocations-from-a-kista)): a tenant blocks what it does not
want.

## Publisher keys

A tenant **publishes as itself**: its builds are the tenant's own source, `tenant:<tenant>`, and CI
signs its requests with one of the tenant's **publisher keys**, SSH keys whose public half a tenant
administrator registers on the tenant, like an SSH key on GitHub: CI on GitHub, GitLab, Gitea or
anywhere else publishes the same way, and kista holds no secret that publishes. A key holds no
grant: whatever it signs acts as `publisher:<tenant>`, the same actor for every key of the tenant.
An event of what a key did names it, its id `key` and its `fingerprint` (`catalogue.arrival`,
`catalogue.meta`, `attachment.add`). Each key has its own upload slots (`publish.max_per_principal`, its attachments
included) and its own rate of metadata writes, so one busy key does not stop another.

What a key's signed request may do: publish any name into the catalogue
([above](#publishing-into-the-catalogue)), read and write the metadata of the tenant's own entries
([An entry's icon and summary](#an-entrys-icon-and-summary)), read an entry's icon, add an SBOM or
provenance to a body the tenant's keys published into the catalogue (a document of the tenant's own
source; see [Attachments](attachments.md)), and `GET …/whoami`, which answers `{"tenant", "source":
"tenant:<tenant>", "key": {"id", "fingerprint"}}`. Nothing else: no install, nothing on a channel
(no placement, no release reads: `401`), no management. A key removed while its publication,
attachment or metadata write is in flight fails it (`401`), and nothing it sent lands.

**Every key publishes every name of the tenant**: a key is not limited to an extension or a
channel, so what keeps a stolen or mistaken key's build out of production is how the channels take
the tenant's source. Recommended: a production channel follows `tenant:<tenant>` in `manual` mode
(an administrator places each version) or with a [delay](catalogue.md#hold) long enough to remove a
stolen key with `take_back_since`; `auto` is for development and staging channels. Builds that must not
share a trust boundary (another team, another customer) belong in separate tenants.

```bash
# the developer: a key for CI (the private half becomes a CI secret)
ssh-keygen -t ed25519 -N '' -C acl-ci -f publisher_key

# a tenant administrator, or the server administrator with the CLI
kista admin -config /etc/kista/kista.yaml tenant publisher-key add acme publisher_key.pub -expires 365d
kista admin -config /etc/kista/kista.yaml channel follow acme/staging tenant:acme
```

Over the API (tenant administrators; the tenant's auditors read them, spec 0040):

| Route (under `/api/v1/tenants/{t}`) | |
| --- | --- |
| `GET /publisher-keys`, `POST /publisher-keys {"public_key": …, "expires_at": …}` | list the tenant's keys, register one (`201`) |
| `GET /publisher-keys/{id}`, `DELETE /publisher-keys/{id}[?take_back_since=<RFC 3339>]` | read, remove one (`204`); `take_back_since` takes back what it published since then ([A stolen key](#a-stolen-key)), and answers the versions (`200`) |

A key's addition and removal are `publisher.key.add` and `publisher.key.remove` events of the
tenant. With [`publishers.tenant_keys`](configuration.md#publishers) off (a hosted server whose
pipeline signs every build), adding and removing them is a server administrator's (`403`, type
`forbidden`, for the tenant's principals); the keys still publish, and the tenant's administrators
still write its metadata and documents and take back its versions.

**From the bootstrap.** A template's first start can register the tenant's keys: the
[bootstrap](configuration.md#bootstrap) section's `publisher_keys`, each the `.pub` line and an
optional `lifetime`, a duration from the apply (`8760h` for a year; at least a minute), added as the
bootstrap's actor (`system:bootstrap` in `serve`, the OS user in `kista admin bootstrap`) whatever
`publishers.tenant_keys` says. A key the tenant holds is left alone, an expired one too: it is not
renewed, so rotate it with a new key in the section. `kista admin bootstrap -rearm` then `-adopt`
adds again a key removed since, as it restores a revoked grant, but never one removed as stolen
(with `take_back_since`) and not added again by an administrator since: the plan refuses it while
the removal's event is kept (`events.retention` only: `events.max_rows_per_tenant` never removes
it); take a stolen key out of the section.

```yaml
bootstrap:
  publisher_keys:
    - { public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA… acl-ci", lifetime: 8760h }
```

### Keys

- **Types**: `ssh-ed25519` (recommended) and `ecdsa-sha2-nistp256`, for a key held in a KMS. RSA,
  DSA, certificates and hardware (`sk-`) keys are refused.
- **The input** is the line of the `.pub` file `ssh-keygen` writes: `ssh-ed25519 AAAA… comment`. The
  comment becomes the key's title (printable ASCII, at most 100 characters).
- **A key is known by its fingerprint**, `SHA256:…`, as `ssh-keygen -lf publisher_key.pub` prints
  it. A fingerprint is unique in a tenant (`409`); the same key may also be another tenant's.
- **Expiry** is optional: `-expires` takes `<days>d` or an RFC 3339 time, within the server's limit (`limits.ceilings.publisher_key_lifetime`, a year by default); over the
  API, `expires_at` in RFC 3339; in the bootstrap section, `lifetime` a duration from the apply
  (`8760h`). A year is recommended. An expired key verifies nothing.
- **A tenant holds at most 100 keys** by default (`limits.ceilings.publisher_keys`), expired ones
  not counted: a rotation never waits for an old key's removal. Counting expired ones it holds at
  most twice that: past it an add is refused (`400`) until expired keys are removed; nothing removes
  them by itself.
- **Removing a key** stops it at once: keys are looked up on every request, never cached.

**Rotation**: register the new key, replace the CI secret, watch the old key's `last_used_at` stop
(`tenant publisher-key list`), then remove the old key. An expired key is not renewed in place: its
own line again is `409` (the fingerprint is taken) until the expired key is removed. To extend a
key, remove it and add it again: it gets a new id, and `take_back_since` on the new key no longer
reaches the builds recorded under the old one.

### Signed requests

A key's request carries two headers and no `Authorization`:

```text
Kista-Statement: <the statement, standard base64>
Kista-Signature: <the SSH signature, standard base64 on one line, without its armor lines>
```

The **statement** names the request exactly: five lines, each ending in LF.

```text
kista-request v1
method POST
path /api/v1/tenants/acme/catalogue/extensions/acl/builds?version=1.4.0&platform=linux_amd64
sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
signed-at 2026-10-19T12:00:00Z
```

- `path` is the request's path and query, exactly as sent: the same parameters in the same order,
  encoded the same way (a `+` in a version is sent, and stated, as `%2B`). A reverse proxy in front
  of kista must pass the request URI unchanged.
- `sha256` is the plain SHA-256 of the request body: the file for a publication, the JSON for a
  placement, and the SHA-256 of nothing for a `GET`.
- `signed-at` is UTC, to the second.

The **signature** is OpenSSH's `ssh-keygen -Y sign` over the statement in the namespace
`kista-request@v1`, so a signature made for git commits or anything else never verifies here.
OpenSSH 8.1 or later makes it; any CI host has it.

```bash
ssh-keygen -Y sign -f publisher_key -n kista-request@v1 < statement > statement.sig
```

**What kista checks**:

| Answer | When |
| --- | --- |
| `400` | the headers or the statement are malformed; the signature is malformed, of a key type kista does not take, or not in the namespace `kista-request@v1` or with a hash other than `sha256` and `sha512`; `method` or `path` is not this request's; a request carries both a signature and `Authorization`; the body's SHA-256 is not the statement's (checked as it is read, before anything is written) |
| `401` | `signed-at` is more than five minutes from kista's clock; the key is not one of the tenant's, or it expired; the signature does not verify; a route a key does not reach (a channel's: a placement, a release read; management); the key removed while the request was in flight |

A `401` of a failed check names the key's fingerprint that kista found and kista's clock, so a
wrong key and a skewed clock can be told apart; it does not say which check failed. A route a key
does not reach, and a key removed in flight, answer a bare `401`. A client sending `Expect:
100-continue` gets its `401` or `404` before the file.

A captured request can be replayed only within its five minutes, to the same path, with the same
body: a publication then answers the existing build (`200`) and changes nothing; an attachment is
added again; an entry's metadata write older than the entry's
last one, or of its second with another body, is refused (`409`, type `stale`: [An entry's icon
and summary](#an-entrys-icon-and-summary)), and the same one again changes nothing. kista keeps no
statement or signature after the request, so none can be read back to replay.

### Publishing from CI

Any CI publishes with a shell, OpenSSH 8.1 or later (`openssh-client` on Debian and Ubuntu,
`openssh-keygen` on Alpine), `curl`, and the private key as a secret:

```bash
# the key, from a secret; ssh-keygen wants a file of mode 0600 ending in a newline
install -m 600 "$KISTA_PUBLISHER_KEY_FILE" publisher_key   # a file variable (GitLab), or
# printf '%s' "$KISTA_PUBLISHER_KEY_B64" | base64 -d > publisher_key && chmod 600 publisher_key
# (the key in base64: GitLab's masked variables hold no newlines)

KISTA=https://kista.example.com
sha256() { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1; }
signed() {   # signed <method> <path and query> [file]: the two headers' values, one per line
  { printf 'kista-request v1\nmethod %s\npath %s\n' "$1" "$2"
    printf 'sha256 %s\n' "$( if [ -n "${3:-}" ]; then sha256 < "$3"; else printf '' | sha256; fi )"
    printf 'signed-at %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"; } > statement
  ssh-keygen -Y sign -q -f publisher_key -n kista-request@v1 < statement > statement.sig
  base64 < statement | tr -d '\r\n'; echo
  grep -v -- ----- statement.sig | tr -d '\r\n'; echo
}

# first, the key: whoami
W=/api/v1/tenants/acme/whoami
{ read -r ST; read -r SIG; } < <(signed GET "$W")
curl --fail-with-body -sS "$KISTA$W" -H "Kista-Statement: $ST" -H "Kista-Signature: $SIG"

# then each build, into the catalogue: the channels following the tenant's source place it
FILE=build/release/extension/acl/acl.duckdb_extension
P="/api/v1/tenants/acme/catalogue/extensions/acl/builds?version=1.4.0&platform=linux_amd64"
{ read -r ST; read -r SIG; } < <(signed POST "$P" "$FILE")
curl --fail-with-body -sS -X POST "$KISTA$P" -H "Kista-Statement: $ST" -H "Kista-Signature: $SIG" \
  -H "Content-Type: application/octet-stream" --data-binary @"$FILE"
```

A retry signs again, so it never outlives `signed-at`. A client written in Go can sign with
`golang.org/x/crypto/ssh` instead, for example over a KMS's signer (`ssh.NewSignerFromSigner`).

```yaml title=".gitlab-ci.yml"
publish:
  stage: deploy
  image: alpine:3
  rules: [{if: $CI_COMMIT_TAG =~ /^v/}]
  script:
    - apk add --no-cache bash curl openssh-keygen
    - bash scripts/publish.sh   # the commands above; KISTA_PUBLISHER_KEY_FILE is a protected File variable
```

**The developer kit.** The [extension template](development.md#starting-an-extension-the-template)
publishes from GitHub Actions with the fork's `kista_publish.py`, which does the above for every
build of a distribution: it reads each build's version and platform from its footer, skips wasm
builds (refused, above), signs each request, and retries a `429`, a `408`, a `5xx` or a broken
connection, signing again; it stops on a `429` typed `catalogue-full`
([above](#publishing-over-the-api)), which clears only when room is made. Its `--check` signs a
`whoami` first and checks the key's tenant and source. Use the kit from extension-ci-tools
`0f64905` or later: an older kit's `--check` fails against this kista (so its `_kista_publish.yml`
publishes nothing), and its `--entry-summary` and `--icon` stop before the upload. It publishes
[into the catalogue](#publishing-into-the-catalogue), the one publication route, and prints where
each build was placed (the answer's `placed`): in which channels, in none yet (no channel follows the tenant's source, a `manual` follow, a delay, a DuckDB version the channel
does not serve), or left to the placement pass. The job succeeds even when no channel places a
build: read its summary. `--entry-summary` and `--icon` set the entry's [summary and
icon](#an-entrys-icon-and-summary). It
needs only Python 3 and OpenSSH, so it also runs in another CI: see the fork's
[KISTA.md](https://github.com/hugr-lab/extension-ci-tools/blob/main/KISTA.md).

A publication keeps no statement, on the build or on a release: the source is trusted. The build
records the key in its provenance (`key:<fingerprint>`), and a placement records who placed it.

CI signs its requests with the tenant's publisher keys. An issuer record cannot have a CI token issuer's URL
(GitHub Actions', GitHub Enterprise's), since any workflow there can request a token for any
audience; records that had one stay unused.

### Sources of licence keys

A licensed extension's build declares its licence keys in a key block (see
[Licensing](licensing.md#the-keys-a-licence-verifies-against)). kista records them only when a
trusted source brings the build. The tenant itself is one: its keys count for its own
[entry](licensing.md#a-licences-entry), `tenant:<tenant>`, only.

- **Every build of the tenant's own source records keys**: a key's publication, an administrator's upload, and
  the server administrator's `catalogue add` alike, a body already released (from another path,
  say) included. They count once the build is released in a signed channel that serves the tenant's
  source for the name.
- **A malformed key block is refused**: `400`, with `license_keys` in the detail. `kista ext
  inspect <file>` shows what kista reads.
- **A tenant being deleted** brings no keys: its keys count for nothing from its deletion's start.

## Provenance in the index

Every release has an `origin`: `placement` (from the catalogue, spec 0033) or `upstream` (a
mirror's, also when placed from the catalogue); a release made before spec 0053 phase 4d may say
`admin` (the CLI's add), `publication` or `promotion`. Its `provenance` (its build's: the actor and
a publisher key's fingerprint, or the upstream's fetch; with who placed it and how, as
[Observability](observability.md#provenance) lists; for an older promotion, the source channel and
release) is shown to the
extension's administrators and to holders of `promote` covering it; a release whose build is not
the tenant's own source's (another tenant's, or an upstream's) shows only who placed it and how
(`placed_by`, `placed`; spec 0053 phase 5b-5). Who made the
release, and who placed it, is shown to administrators only, as `created_by` is: a server
identity masked to anyone but a server administrator.

## Signatures and key rotation

A placement is signed with the channel's active key (and its serving key, when they
differ) outside any transaction, and each signature is verified before it is stored. When a channel's
active key changes, the re-signer (`serve.resign: true` on a replica, or
`kista admin key resign <tenant>/<channel>`) signs every non-yanked release with the new key, and
then moves the serving key. Nothing has to be published again. See
[Key rotation](administration/key-rotation.md).

Publications (`catalogue.arrival`), placements (`release.place`) and blocks are recorded as events
(see [Observability](observability.md)).
