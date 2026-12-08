---
title: Publishing and promotion
---

# Publishing and promotion

Your own builds reach a channel in one of three ways:

- **over the API**: a person with a tenant token, or a **publisher** (CI of any forge, signing its
  requests with its key), uploads the file into the tenant's [catalogue](#publishing-into-the-catalogue),
  and the channels whose rules or follows take it place it (the developer kit's route, spec 0053), or
  into a signed channel (the channel's route, which spec 0053 phase 4d removes);
- **with the CLI** on the server: `kista admin release add`, as the server administrator;
- **by promotion**: a release already in one channel (usually `staging`) is released in another
  (`prod`) with that channel's signature. Nothing is copied.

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
   a publisher granted a name controls the code behind it.
5. The trailing 256 bytes (a signature the upload may carry) are ignored and replaced by the
   channel's signature.

To see what a file's footer says before you publish it, run `kista ext inspect <file>`: it prints
the platform, ABI, DuckDB or C API version, extension version, body hash, and the licence keys
of an extension built with the kista SDK.

The channel must also serve the build's DuckDB version: a `cpp` or `c_struct_unstable` build needs
its exact DuckDB version in the channel's list, a `c_struct` build a channel version whose C API
maximum accepts it (see [Tenants and channels](administration/tenants-and-channels.md)). Otherwise
the answer is `400`.

## Versions, platforms and slots

A release fills a **slot**: (channel, source, name, extension version, platform, and the DuckDB
version for `cpp` and `c_struct_unstable` builds, or `capi:<major>` for `c_struct` builds). One
extension version therefore ships one file per platform and DuckDB version, and may ship both a C
API v1 and a v2 build. A slot is its source's ([A name's source in a
channel](upstreams.md#a-names-source-in-a-channel)): another source may release the same version of
the name in the channel, and the channel serves the one whose source it selected.

- **A released version is immutable** within its source, in every channel of the tenant and in its
  catalogue (the tenant's own source, per channel). The same body in the same slot with the same choices is the existing release (`200`);
  another body, or other choices, is `409`. A fix is a new version. A body another source released
  in the channel is a release of the publisher's own (`201`).
- A yanked release keeps its slot, and so does a retired one ([Retention](administration/tenants-and-channels.md#retention)):
  any body for a retired release's slot is `409` (problem type `…/retired`); restore it instead.
- The extension version is matched exactly and case-sensitively: `1.0` and `v1.0` differ, and DuckDB
  asks for the string as typed in `INSTALL x FROM r VERSION '…'`.
- Platforms follow DuckDB's names: `linux_amd64`, `linux_arm64`, `osx_arm64`, `windows_amd64`, ...

**Current.** A release published with `current=true` (the default) becomes the one DuckDB gets on
the plain path (`INSTALL x FROM r`). With `current=false` it is served only on the versioned path
(`INSTALL x FROM r VERSION 'v1.2.0'`) until someone makes it current. "Current" is decided per
caller: a caller who may not see private releases gets the newest public one.

## Visibility

A release is `public` (served to anyone) or `private` (served only to a token holding `install`; see
[Access](access.md)). Over the API a publication is **private unless you pass
`visibility=public`**, so a forgotten parameter never publishes to everyone. The CLI's
`release add` is public unless you pass `-private`.

A release is public only if its build is, unless the build's source is the tenant itself: its own
source and its publishers (spec 0053). The tenant may release its own private build as public. A
mirror's build is as its upstream is now (private while the upstream is private or removed), and
the credential or bundle it came through is a ceiling besides (`allow_public`): making such a
release public otherwise is `409`. Making a release private no longer makes its build private.

## Names and the channel's rule

No name is reserved, and kista keeps no list of names. `publish` and `promote` on a tenant, a
channel or an extension group reach every name in their scope, the names DuckDB's core and
community repositories have among them (`httpfs`, `h3`).

What holds a name in a channel is the channel's **rule** for it
([A name's source in a channel](upstreams.md#a-names-source-in-a-channel)):

- a channel serves each name from one source. The first build to land under a name writes the
  rule, naming its source: the publisher, the tenant, an upstream;
- a release under a name whose rule names another source is refused (`409`, problem type
  `…/source`), whatever the caller's grants. An administrator of the channel switches the source to
  let it in;
- a channel that must take a name from one source gets a rule for it beforehand: a channel
  administrator writes a rule for any name and any source of the tenant before a build exists.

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
| Publish name `n` into the catalogue (the developer kit's route) | `publish` covering `n` without a channel: on the name, an extension group, or the tenant |
| Publish name `n` into channel `c` | `publish` covering (`c`, `n`) |
| Promote `n` from channel `s` to channel `t` | `promote` covering (`t`, `n`) **and** `publish` covering (`s`, `n`) |
| Read the extension's releases in `c` | `admin`, `publish` or `promote` covering (`c`, `n`) |
| Block a body, manage publishers | `admin` on the tenant |

`publish` and `promote` are **never implied by `admin`**, and an issuer-wide grant
(`issuer:<record>`) cannot carry them: publishing native code is granted explicitly. Both channels
must be `signed` channels of the tenant; nothing is published or promoted into a passthrough
channel.

A person's token used to publish, promote or block must be fresh: issued within
`auth.admin_token_max_age` (default 1h), with a `sub` or client claim naming the writer. A DuckDB
secret holding a long-lived install token is not enough.

## Publishing over the API

```text
POST /api/v1/tenants/{t}/channels/{c}/extensions/{ext}/releases
     ?version=<ext version>&platform=<platform>[&visibility=public|private][&current=true|false]
     Content-Type: application/octet-stream
     Content-Length: <required>
     body: the extension file
```

```bash
curl --fail-with-body -sS -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @build/release/extension/acl/acl.duckdb_extension \
  "https://kista.example.com/api/v1/tenants/acme/channels/staging/extensions/acl/releases?version=v0.3.0&platform=linux_amd64&visibility=private"
```

The answer is `201` with the release and `Location: …/extensions/acl/releases/<id>` (`200` when the
same body was already released in that slot with the same choices):

```json
{
  "id": "4f0c…",
  "name": "acl",
  "version": "v0.3.0",
  "platform": "linux_amd64",
  "slot": "capi:1",
  "abi": "c_struct",
  "build_c_api": "v1.2.0",
  "state": "active",
  "visibility": "private",
  "seq": 7,
  "body_hash": "9a1b…",
  "created_at": "2026-10-12T09:30:00Z",
  "origin": "publication",
  "etag": "\"v1\""
}
```

| Status | Meaning |
| --- | --- |
| `400` | a footer, prefix, format or entry-point mismatch; an unknown query parameter; a DuckDB version the channel does not serve; an upload that ended before its length |
| `401` | no valid token, or a stale one; for a publisher's signed request, see [Signed requests](#signed-requests) |
| `404` | the token may not publish this name in this channel |
| `408` | the upload was slower than `serve.min_rate` |
| `409` | the slot holds another body or other choices; the body is blocked; the channel has no active key; another source holds the name in the channel (problem type `…/source`, which names it: [A name's source in a channel](upstreams.md#a-names-source-in-a-channel)) |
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
| `…/catalogue-full` | the source's catalogue holds as many entries or bytes as it may (`catalogue.max_entries`, `max_bytes`) | none | stops: it clears only when the source's builds are placed, purged or trimmed |
| `…/tenant-limit` | the tenant's [limit](administration/tenants-and-channels.md#limits) on its own bytes is reached (spec 0038; the problem's `limit` names it, without figures) | none | stops: it clears only when the tenant frees room or a server administrator raises the limit |

A publication's body is read before the tenant's bytes are checked (it carries no digest before
its body), so a full tenant costs one upload per refused publication; the same body again is no
growth and always passes.

**Limits.** The upload must arrive at no less than `serve.min_rate` (default 16 KiB/s) and within
`Content-Length / min_rate` plus a minute. At most `publish.max_per_principal` uploads run at once
per caller and `publish.max_per_tenant` per tenant, and uploads leave one of `blob.max_ingests` free
for the CLI and upstream intake. The counters are per replica.

```yaml title="kista.yaml"
publish:                     # file-only
  max_per_principal: 2       # 1..64, default 2
  max_per_tenant: 8          # 1..256, default 8
```

See [Configuration](configuration.md) for every setting.

## Publishing with the CLI

On a host with the server's configuration, the server administrator adds a file directly:

```bash
kista admin -config /etc/kista/kista.yaml \
  release add acme/staging build/acl.duckdb_extension -name acl -private
```

It is an upload by hand as the tenant (spec 0053: the tenant's own source arrives in the catalogue
only): the build lands in the catalogue as source `tenant` (`catalogue.arrival`), then is placed by
hand into the channel, which writes the name's `manual` rule where it has none. A tenant principal's
publication on a channel's route is the same. A check that would refuse the release (the name's
source in the channel, the slot) refuses the upload before anything is stored; a release refused
later leaves the build in the catalogue, to be placed.

| Flag | Meaning |
| --- | --- |
| `-name <name>` | the extension name (required; the footer has none) |
| `-private` | a private release (the CLI's default is public) |
| `-not-current` | served on the versioned path only |
| `-unchecked` | skip the prefix, format and entry-point checks, for a body the operator vouches for (a test fixture, a platform kista cannot parse). An unchecked release cannot be promoted (`409` over the API); adding or publishing the same body with the checks marks it checked |

`-` reads the file from standard input. The command prints the release id. The CLI is not limited by
grants. See [commands](administration/commands.md) for the rest of `release`.

## Promotion

Promotion releases, in the target channel, Builds that are already in another channel of the tenant,
signed with the target channel's key.

```text
POST /api/v1/tenants/{t}/channels/{target}/extensions/{ext}/releases/promote
{"from_channel": "staging", "release": "<id>"}        one release, or
{"from_channel": "staging", "version": "v0.3.0"}      every active release of that version
optional: "visibility": "private", "current": false
```

```bash
curl --fail-with-body -sS -X POST \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"from_channel":"staging","version":"v0.3.0"}' \
  https://kista.example.com/api/v1/tenants/acme/channels/prod/extensions/acl/releases/promote
```

A publisher promotes with a [signed request](#signed-requests) whose `sha256` is that of the exact
JSON bytes sent (`--data-binary`).

- Promoting a **version** takes every active release of (`ext`, `version`) in the source: every
  platform and every slot. All of them are inserted, or none (a slot conflict on any is `409` for
  all). The answer lists the releases: `{"releases": [...]}`.
- Promoting one **release** by id answers that release with its `Location`.
- The answer is `201`, or `200` when the target already holds them all with the same choices.
- Source releases must be `active` (not deprecated or yanked), checked, and not blocked.
- **Visibility** is the source's, unless you ask for `private`. Promotion never makes a private
  build public; that is `POST …/releases/{id}/public` by the extension's administrator.
- The target must serve each build's DuckDB version (`400` names the platform and version).
- A source channel you may not publish from answers `404`, like a missing release.
- Only the releases the source channel serves are promoted: its [source](upstreams.md#a-names-source-in-a-channel)
  of the name's. A promotion keeps their source: in the target, it lands only if the name has no
  source there yet (it sets it) or the same one; otherwise `409` with problem type `…/source`.

The CLI does the same:

```bash
kista admin -config /etc/kista/kista.yaml \
  release promote acme/prod -name acl -from staging -version v0.3.0
```

`-release <id>` promotes one release; `-private` and `-not-current` narrow the result.

## Publishing into the catalogue

A build is published into the tenant's [catalogue](upstreams.md#the-catalogue-and-a-channels-rules),
naming no channel: the **developer kit's route** (spec 0053 phase 4c), the one a publisher keeps
when spec 0053 phase 4d removes the channel's route.

```text
POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds?version=&platform=[&visibility=]
```

A publisher's build lands as its source's, and the tenant's channels whose rules or follows take
that publisher **place it at once**, as an upstream's arrivals are: an `auto` rule or follow once
the channel's delay has passed (a channel with a delay places it when the delay ends, by the
placement pass), a `manual` one no new version by itself (it waits for an administrator, who places
it by hand; the versions it holds are completed). A channel that takes nothing from the publisher
serves nothing of it. A placement that fails leaves the build in the catalogue for the placement
pass, which finishes it; the publication succeeds all the same. A tenant principal's build (source
`tenant`) is placed by hand only, as an administrator's upload is: nothing places it at its arrival.

The request is a channel's publication's, without `current`: the body is the file, a publisher
signs it as any request (the signed statement is checked, not recorded on the build: a later
placement carries the build's provenance only), and its checks and answers are a channel's where
they apply: the footer, the prefix, the format and the entry point (`400`), a blocked body or
another body in the source's slot of the version (`409`), a withdrawn version (`409`, `…/withdrawn`),
the upload's limits and the `429` types; a revoked build's body again answers the build, placed
nowhere ([below](#holds-and-early-placement)). The build's DuckDB version must be
registered on the server, rather than served by a channel (a C API build's is not checked). It takes
`publish` on the extension tenant-wide: a grant on a channel does not reach it. The same body
again answers the build as it is, whatever `visibility` asks. The answer is the build (`201`, or
`200` when the source has the body already): `{"id", "platform", "slot", "abi", "duckdb_version", "c_api", "body_hash", "visibility",
"origin", "checked", "created_at", "state", "available_at", "source", "placed", "publisher_id"}`:
- `source` is the build's source as kista names it, `publisher:<name>` (the entry an [icon and a
  summary](#an-entrys-icon-and-summary) are written to: no `whoami` needed), or `tenant`;
- `placed` is every channel the build is released in once its placements completed,
  `[{"channel", "state"}]`, `[]` when no channel takes it now; it is **left out** when a placement
  failed or the placements could not be read (the placement pass finishes it): a client then reads
  where it is from the catalogue (`GET …/catalogue/{source}/extensions/{ext}`, a tenant
  administrator's) or the channels' releases;
- `state` is `held` until `available_at` when the publisher has a [hold](#holds-and-early-placement),
  else `available`; `publisher_id` names the publisher that published (spec 0037), left out for a
  tenant principal's publication.

The CLI's form is `kista admin catalogue add <tenant> <file|-> -name <name> [-private]` (a tenant
administrator's, source `tenant`: placed nowhere until placed by hand).

**Moving a publisher to the catalogue's route.** Grant it `publish` on its names without a channel
(`grant add <tenant> -principal publisher:<name> -verb publish -extension <name>`, or an extension
group), make the channels that should take its builds follow it (`channel follow <tenant>/<channel>
publisher:<name>`, `auto` or `manual`) or give them a rule of each name naming it, then publish with
the route above (`kista_publish.py --catalogue`, below). A channel's delay is then the time to look
at a build, or to revoke a stolen key, before it is served there. Until spec 0053 phase 4d removes
it, a grant without a channel also reaches every channel's publication route: a publisher granted
so may still publish straight into a channel.

The catalogue is per [package type](concepts.md#packages-and-package-types): a publication into it
names its type in the query (`?type=`, `duckdb_extension` by default), which a publisher's signed
statement covers like the rest of the request; the catalogue's routes and `kista admin catalogue`
take `?type=` / `-type`. A build's identity and slot are within its type, and this server reads
DuckDB extensions only: another type is refused (`409`).

## Placing from the catalogue

Every build that arrives in a tenant is a build of its source in the tenant's
[catalogue](upstreams.md#the-catalogue-and-a-channels-rules). Placing releases a version of a name from a source of the
tenant in a channel: every build of the version the channel serves, all or none, signed with the
channel's key.

```text
POST /api/v1/tenants/{t}/channels/{c}/extensions/{ext}/releases/place
{"source": "upstream:core", "version": "1.2.0"}
optional: "visibility": "private", "current": false
```

```bash
kista admin -config /etc/kista/kista.yaml \
  release place acme/prod -name h3 -source upstream:community -version v4.1.2
```

- It needs `promote` on the name in the channel (a publisher may, with a signed request). A
  placement by hand is the manual rule (spec 0053): where the name has no rule yet, the placement
  writes it, mode `manual`, whoever places. A channel administrator places any checked build of the
  catalogue. Anyone else places only a version live (active or deprecated) in the channel's
  previous channel of the [order](administration/tenants-and-channels.md#the-channels-order), which
  must serve the name from that source: the builds of the version released there, with their
  visibility there, as a promotion takes it (public where public, even a build that arrived private;
  private where private; a mirror's no wider than its upstream now); for anything else (no previous channel, a previous channel serving the name from
  another source, no such source or build, a version the previous channel does not serve) it gets
  `404`. A placement under a name
  whose rule names another source is `409` (problem type `…/source`). A build whose body a purge
  took is never placed again.
- The version's builds that arrive later for another DuckDB version or platform the channel serves
  are placed by the placement pass: the channel holds the version, not its builds.
- **Visibility** is the build's as it arrived (a mirror's, or a publication's), unless you ask for
  `private`; a private upstream's credential keeps it private as promotion does. A mirror's build
  keeps origin `upstream` and its original signature.
- The answer is `201` with `{"releases": [...]}`, or `200` when the channel already holds them all
  with the same choices; `404` when the catalogue has no build of the version the channel serves.
- A placement takes builds of the channel's [package type](concepts.md#packages-and-package-types)
  only; a body naming another `package_type` is `409`, and so is a promotion between channels of
  two types.
- A held version is placed only with `"early": true` (below).

### Holds and early placement

A publisher may have a [hold](upstreams.md#holds) (`kista admin publisher hold <tenant> <name>
<duration>`, or `PUT …/publishers/{name}/hold {"hold": "24h"}`, a tenant administrator's): every
build it publishes is held until its arrival plus the hold, from a placement by hand and a
promotion. It delays no automatic placement: a channel's own delay does (spec 0053: the one delay),
and spec 0053 phase 4d removes publishers' holds.

- **It publishes into the catalogue only.** The channel's publication route refuses it with `409`
  and the problem type `…/held`, whose detail names the catalogue's route; a refusal stores nothing.
  It publishes with `POST …/catalogue/extensions/{ext}/builds` (above), which needs `publish` on the
  extension tenant-wide, and channels take its builds by their rules (`auto`, or a follow), after
  each channel's delay. A publisher without a hold that holds `publish` on a channel reaches it at
  once, as before.
- **Placing early.** A held version is placed by hand only with `"early": true` (`release place
  … -early`), by a channel administrator holding `promote` on the name: the tenant's own choice to
  take a version sooner, recorded in `release.place` (`"early": true`). Anyone else is refused; a
  placement or a promotion of a held entry without it is `409` (`…/held`).
- **Revoking a stolen key.** Removing a publisher's key with `?purge_held=true` (`publisher key
  remove … -purge-held`, a tenant administrator's) purges every build published with it that no
  release holds, whatever its hold (spec 0053). A build already placed (by a rule, a follow or by
  hand) is kept, revoked: it stays where it was placed and **is still served there; block its body**
  (`block add`) to stop serving it. No rule, follow or promotion takes a revoked build again, only
  another placement with `early`. A channel's delay is the time to revoke a stolen key before its
  builds reach the channel automatically. Removing the publisher purges every build of it that no
  release holds, whatever its hold, and keeps those placed, revoked. The
  answer (`200`), the command and the removal's event list what was purged and what was kept, with
  how many channels hold it. A revoked build stays
  revoked for its bytes: publishing the same file again, even signed with a new key, is refused on a
  channel's route (`409`) and placed nowhere from the catalogue's; publish a new version. An upload
  in flight when its key or its publisher is removed is refused (`401`). A rotation without
  `purge_held` keeps them (`204`).

## An entry's icon and summary

A publisher sets the metadata of its own catalogue entries: the icon and the summary (spec 0036),
the links and the licence text (spec 0050; what they are and who else sets them:
[The catalogue](catalogue.md#give-an-entry-an-icon-and-a-summary)), with a signed request, any
publisher of the tenant:

```text
PUT /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/meta[?type=]
    {"summary": "Geometry tools", "icon": {"content_type": "image/png", "data": "<standard base64>"},
     "docs": "https://docs.example/geo", "homepage": "https://geo.example",
     "repository": "https://github.com/acme/geo", "license": "Apache-2.0"}
GET /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/meta[?type=]
GET /api/v1/tenants/{t}/catalogue/{source}/extensions/{ext}/icon[?type=]
```

`{source}` is `publisher:<its name>`; any other source, or an entry that does not exist (no build of
the name and type from the source), answers `404`. A signed `GET` names an empty body, as `whoami` does.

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
  "signed_at", "limits"}`; `set_by` too, to the tenant's administrators and server administrators
  only.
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
- **The rate**: a caller's metadata writes in a tenant are limited, on each replica, to one a
  second in bursts of ten (`429`, type `rate-limited`, with `Retry-After`), beside the API's
  per-client rate. A write spends it only once its body is the signed one and it passed its checks:
  a captured request replayed (`stale`) spends none.
- **The byte cap**: the icon counts toward the source's `catalogue.max_bytes` with its builds placed
  nowhere; a write that grows it beyond the cap is `429`, type `catalogue-full`, with no
  `Retry-After` (a smaller icon, or the same one kept, passes). An icon of the tenant's own source
  also counts toward the tenant's [bytes limit](administration/tenants-and-channels.md#limits)
  (spec 0038), for every writer: beyond it, `429` typed `tenant-limit`.
- **Busy**: a write of an icon the collector is deleting waits up to ten seconds, then answers `503`
  with `Retry-After`.
- A key revoked, or a publisher removed, while the write is in flight writes nothing (`401`).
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
M="/api/v1/tenants/acme/catalogue/publisher:geo-ci/extensions/geo_tools/meta"
printf '{"summary":"Geometry tools","icon":{"content_type":"image/png","data":"%s"}}' \
  "$(base64 < icon.png | tr -d '\r\n')" > meta.json
{ read -r ST; read -r SIG; } < <(signed PUT "$M" meta.json)
curl --fail-with-body -sS -X PUT "$KISTA$M" -H "Kista-Statement: $ST" -H "Kista-Signature: $SIG" \
  -H "Content-Type: application/json" --data-binary @meta.json
```

The publication's body stays the file alone: the metadata travels in its own request, and a new
version keeps the entry's metadata. `kista_publish.py` in the [developer kit](#publishing-from-ci)
sets them with `--entry-summary <text>` and `--icon <file.png>` after an extension's builds: it
reads the metadata, merges what is given (the icon kept by its hash), and writes only a change; an
empty value clears that field. Until it sends back the links and the licence text too, a run with
either flag clears them. `_kista_publish.yml` passes its `entry_summary` and `icon` inputs
(an empty input leaves the field as it is). **They fail today**: the script names the entry
`publisher-id:<id>`, a form spec 0053 phase 2 removed, so the metadata route answers `404`. Until
extension-ci-tools names it `publisher:<name>` (or takes the publication's answer's `source`), leave
`--entry-summary`, `--icon`, `entry_summary` and `icon` empty, and set the metadata with the signed
`PUT …/meta` request above.

## Changing a release

An administrator of the extension (or of its channel or tenant) changes a release with
`POST …/channels/{c}/extensions/{ext}/releases/{id}/{change}` and `If-Match` with the release's ETag
(`*` for any), or `kista admin release <change> <tenant>/<channel> <release-id>`:

| Change | Effect |
| --- | --- |
| `yank` | final: never served again; the previous release becomes current again |
| `deprecate` | still served on the versioned path, no longer current |
| `activate` | a deprecated release is active again |
| `current` | makes an active release current (a rollback, or a release published with `current=false`) |
| `public`, `private` | changes visibility |
| `restore` | a retired release back to the state it had (active or deprecated), keeping its sequence number: current again only if nothing newer is. It holds until the next pass unless the rule or a pin keeps it; pin what must stay (a channel administrator's act) |

A release is in one of four states: `active`, `deprecated`, `yanked` (final: do not run it) and
`retired`: the channel's [retention](administration/tenants-and-channels.md#retention) took it out
of the channel (housekeeping, not a security event). A retired release is served nowhere: DuckDB gets
the channel's missing answer, the same as for a version that never existed, and the index shows it
`retired`. It stays signed, so a `restore` serves it again at once, until the next pass unless the rule or a pin keeps it: pin what must stay (a channel administrator's act); a
`yank` and a purge take it too. A withdrawn entry's release is never restored.

`DELETE …/releases/{id}` (and `kista admin release purge`) deletes a yanked or retired release for
good; its slot stays taken (see [Storage](storage.md)).

Every change bumps the channel's release version, so every replica serves the change at the next
request.

## Blocking a body

A tenant administrator can **block** a body hash: every release of that body in every channel of the
tenant, passthrough channels included, is yanked, and the body is never released again in the
tenant (publication, promotion, `release add` and upstream intake all check it).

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
publisher, remove its grants or the publisher.

An **upstream's block** (spec 0039) is narrower and kept apart: a mirror of a kista, switched on to
apply its source's revocations, blocks a body the source withdrew or blocked for that upstream only,
yanking only the releases of that upstream's builds. It is listed and lifted on the upstream
([Revocations from a kista](upstreams.md#revocations-from-a-kista)), not here; an administrator's
block of the same body takes over (what the upstream yanked stays yanked).

## Publishers

A **publisher** is a named identity in a tenant that may only publish and promote. Grants name it
as `publisher:<name>`. It authenticates by **signing its requests** with its developer's SSH key,
whose public half is registered on it, like an SSH key on GitHub: CI on GitHub, GitLab, Gitea or
anywhere else publishes the same way, and kista holds no secret that publishes. Its keys can change
without touching its grants.

What a publisher may do, whatever its grants say: publish, promote, read the releases its grants
cover, add attachments to what it publishes (see [Attachments](attachments.md)), and
`GET …/whoami`, whose `publishers` give each publisher's `id` (spec 0037). Nothing else: no install,
no management. A grant to a publisher may carry only
`publish` and `promote`.

```bash
# the developer: a key for CI (the private half becomes a CI secret)
ssh-keygen -t ed25519 -N '' -C acl-ci -f publisher_key

# a tenant administrator, or the server administrator with the CLI
kista admin -config /etc/kista/kista.yaml publisher add acme ci
kista admin -config /etc/kista/kista.yaml publisher key add acme ci publisher_key.pub -expires 365d
kista admin -config /etc/kista/kista.yaml grant add acme -principal publisher:ci -verb publish -channel staging
```

One publisher per family of extensions keeps
grants readable; a grant may also name an extension group (see [Access](access.md)).

Over the API (tenant administrators):

| Route (under `/api/v1/tenants/{t}`) | |
| --- | --- |
| `GET /publishers`, `POST /publishers {"name": …}` | list, add; a publisher's answer has its `id` (spec 0037) and lists its keys |
| `GET /publishers/{name}`, `DELETE /publishers/{name}` | read, remove: `200` with `{"purged": [...], "kept": [...]}`, as a key's removal with `purge_held` (spec 0053: every build of it that no release holds is purged; those released are kept, revoked, still served until their bodies are blocked) |
| `GET /publishers/{name}/keys`, `POST /publishers/{name}/keys {"public_key": …, "expires_at": …}` | list, register a key |
| `GET /publishers/{name}/keys/{id}`, `DELETE /publishers/{name}/keys/{id}[?purge_held=true]` | read, remove one; `purge_held` purges what it published that no release holds (spec 0053: whatever its hold), and answers what it purged and kept (released, revoked: block their bodies to stop serving them) |
| `PUT /publishers/{name}/hold {"hold": "24h"}` | its [hold](#holds-and-early-placement) (`0s` for none); answers the publisher, with `hold` |

Removing a publisher removes its keys and grants, and purges every build it published that no
release holds, whatever its hold (spec 0053); those placed in channels stay there, revoked and still
served: block their bodies to stop that. `kista admin publisher remove` prints what it purged and
kept. Caches drop the publisher at the next request.

The tenant's auditors (`audit` on the tenant) read every publisher and its keys through the `GET`
routes, with the administrators' answers, and change nothing (spec 0040).

### Keys

- **Types**: `ssh-ed25519` (recommended) and `ecdsa-sha2-nistp256`, for a key held in a KMS. RSA,
  DSA, certificates and hardware (`sk-`) keys are refused.
- **The input** is the line of the `.pub` file `ssh-keygen` writes: `ssh-ed25519 AAAA… comment`. The
  comment becomes the key's title (printable ASCII, at most 100 characters).
- **A key is known by its fingerprint**, `SHA256:…`, as `ssh-keygen -lf publisher_key.pub` prints
  it. A fingerprint is unique in a tenant (`409`); the same key may serve publishers of other
  tenants.
- **Expiry** is optional: `-expires` takes `<days>d` or an RFC 3339 time, within the server's limit (`limits.ceilings.publisher_key_lifetime`, a year by default); over the
  API, `expires_at` in RFC 3339. A year is recommended. An expired key verifies nothing.
- **A publisher holds at most 10 keys** by default (`limits.ceilings.publisher_keys`), expired ones included.
- **Removing a key** stops it at once: keys are looked up on every request, never cached.

**Rotation**: register the new key, replace the CI secret, watch the old key's `last_used_at` stop
(`publisher key list`), then remove the old key.

### Signed requests

A publisher's request carries two headers and no `Authorization`:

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
  promotion, and the SHA-256 of nothing for a `GET`.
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
| `401` | `signed-at` is more than five minutes from kista's clock; the key is not one of the tenant's, or it expired; the signature does not verify |
| `404` | the publisher's grants do not cover the request, as for any caller |

A `401` names the key's fingerprint that kista found and kista's clock, so a wrong key and a skewed
clock can be told apart; it does not say which check failed. A client sending `Expect:
100-continue` gets its `401` or `404` before the file.

A captured request can be replayed only within its five minutes, to the same path, with the same
body: a publication then answers the existing release (`200`) and changes nothing; a promotion
promotes the same; an attachment is added again; an entry's metadata write older than the entry's
last one, or of its second with another body, is refused (`409`, type `stale`: [An entry's icon
and summary](#an-entrys-icon-and-summary)), and the same one again changes nothing. The statement
and the signature a release keeps are shown to the extension's administrators only, so another
publisher of the channel cannot replay them.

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

# first, the key and its grants: whoami
W=/api/v1/tenants/acme/whoami
{ read -r ST; read -r SIG; } < <(signed GET "$W")
curl --fail-with-body -sS "$KISTA$W" -H "Kista-Statement: $ST" -H "Kista-Signature: $SIG"

# then each build, into the catalogue: the channels following the publisher place it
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
connection, signing again; it stops on a `429` typed `catalogue-full` or `tenant-limit`
([above](#publishing-over-the-api)), which clears only when room is made. Its `--check` signs a
`whoami` first. With `--catalogue` instead of `--channel` it publishes [into the
catalogue](#publishing-into-the-catalogue), the route to use (a publisher with a hold publishes
so only, and spec 0053 phase 4d removes the channel's route that `--channel` takes), and
`--entry-summary` and `--icon` set the entry's [summary and icon](#an-entrys-icon-and-summary)
(they fail until extension-ci-tools names the entry `publisher:<name>`: leave them empty and use
the [signed `PUT …/meta`](#an-entrys-icon-and-summary) meanwhile). It
needs only Python 3 and OpenSSH, so it also runs in another CI: see the fork's
[KISTA.md](https://github.com/hugr-lab/extension-ci-tools/blob/main/KISTA.md).

A publication on a channel's route (until spec 0053 phase 4d) keeps the statement and the signature on
its release as they came (`publisher_statement`,
`publisher_signature` in its management answer, for the extension's administrators), and its
provenance records the credential, `key:<fingerprint>`. The signature carries the public key, so who
asked for this body at this path can be checked after the key is removed.

GitHub Actions trusted publishing and API keys (before spec 0023) are removed: a configuration with
`publish.providers` is refused at startup. An issuer record cannot have a CI token issuer's URL
(GitHub Actions', GitHub Enterprise's), since any workflow there can request a token for any
audience; records that had one stay unused.

### Sources of licence keys

A licensed extension's build declares its licence keys in a key block (see
[Licensing](licensing.md#the-keys-a-licence-verifies-against)). kista records them only when a
trusted source brings the build. Every publisher is one (spec 0053: the licence-key mark of spec
0021 is gone): its keys count for its own [entry](licensing.md#a-licences-entry) only.

- **Its publications record keys.** Each publication by a publisher records the keys the body
  declares, including a publication of a body that is already released (from another path, say).
  The publisher must hold `publish` on the name itself.
- **A malformed key block is refused**: `400`, with `license_keys` in the detail. `kista ext
  inspect <file>` shows what kista reads.
- **Removing the publisher** drops the licence keys it brought.

Publications by a principal, and `release add`, record no keys.

## Provenance in the index

Every release has an `origin`: `admin` (the CLI), `publication`, `promotion`, `placement` (from the
catalogue, spec 0033) or `upstream` (a mirror's, also when placed from the catalogue). Its
`provenance` (the actor, a publisher's key, the source channel and release for a promotion) is shown to the extension's administrators and to holders of `publish` or `promote`
covering it. Who made the release is shown to administrators only, not to publishers.

## Signatures and key rotation

A publication or promotion is signed with the channel's active key (and its serving key, when they
differ) outside any transaction, and each signature is verified before it is stored. When a channel's
active key changes, the re-signer (`serve.resign: true` on a replica, or
`kista admin key resign <tenant>/<channel>`) signs every non-yanked release with the new key, and
then moves the serving key. Nothing has to be published again. See
[Key rotation](administration/key-rotation.md).

Publications, promotions and blocks are recorded as events (see [Observability](observability.md)).
