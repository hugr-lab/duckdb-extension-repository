---
title: HTTP API
---

# HTTP API

kista's HTTP API is under `/api/v1/`. It has two parts:

- **the index**: which extensions and versions a channel serves to the caller, computed by the same
  resolution as the DuckDB routes. The hugr node agent, the console and people use it;
- **management**: what `kista admin` does, over HTTP, with Bearer tokens.

The [console](console.md) uses only this API. Each feature page describes its routes in detail; this
page gives the common rules and the route map. The design is in
[spec 0007](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0007-api/spec.md).

## Base path and transport

- Every route is under `/api/v1/` on an **https** listener. On an http listener `/api/` answers
  `404`: tokens are never used over plain http.
- `GET /api/v1/info` (public) answers `{"kista": "<version>", "api": "1"}`.
- Paths are matched exactly as sent: a path with `%` escapes, a backslash, an empty, `.` or `..`
  segment answers `404`.
- Methods are `GET`, `HEAD` (wherever `GET` is), `POST` and `DELETE`. Another method on a known route
  answers `405` with `Allow`.

## Authentication

Tokens are sent only as `Authorization: Bearer <token>`. There are no cookies and no query-string
tokens, so there is no CSRF surface.

| Token | Used on |
| --- | --- |
| A **tenant token**: issued by one of the tenant's issuer records, for one of its audiences | that tenant's routes, `/api/v1/tenants/{t}/…` |
| A **server token**: issued by a server issuer (`auth.server_issuers`), for a server audience | routes without a tenant; on tenant routes a server administrator acts with every right ([Access](access.md)) |
| A **signed request**: `Kista-Statement` and `Kista-Signature`, signed with one of the tenant's [publisher keys](publishing.md#publisher-keys), no `Authorization` | its tenant's `whoami`, the publication (into the catalogue) and attachment routes, and the tenant's own entries' metadata and icon (`PUT`, `GET …/meta`, `GET …/icon`, spec 0036); on another public route it is anonymous (the public view); elsewhere `401` |

Server and tenant audiences are disjoint, so a token is one or the other. See [Access](access.md)
for issuers, principals and grants, and [Publishing](publishing.md#signed-requests) for signed requests.

- A request without a token on a route that is not public answers `401`.
- A token that does not verify answers `401` on the API (the DuckDB routes fall back to anonymous
  instead), so a client learns its token is bad.
- A valid token that may not see or do something answers `404`, with the same bytes as a resource
  that does not exist. One exception: while [`publishers.tenant_keys`](configuration.md#publishers)
  is off, a tenant principal adding or removing a publisher key or uploading a build by hand gets
  `403` (`forbidden`), since the tenant's administrators may see the keys but not change them.
- Authorisation is decided from the path first, before the body is read or `If-Match` compared.
- An unknown or suspended tenant answers `404` to everyone but server administrators.
- A tenant whose deletion started (`deleting` or `deleted`) answers the unknown tenant's `404`, the
  same bytes and headers, to every caller. Server administrators alone still reach its record
  (`GET tenants/{t}`), `DELETE tenants/{t}` and its events; see [Deleting a tenant](#deleting-a-tenant).
- `GET /api/v1/tenants/{t}/whoami` shows a tenant token's principals, the grants that match them,
  `holds_admin` and `holds_audit`. `GET /api/v1/whoami` shows a server token's issuer, principals
  and `administrator`. A server token on the tenant `whoami` answers `404`; a tenant token on the
  server `whoami` answers `400`.

### Fresh tokens for management

Management routes, reads included, need a token issued (`iat`) within `auth.admin_token_max_age`
(default 1h). A node's long-lived install token is not enough. A write also needs a token that names
its writer (a `sub` or a client claim). Either failure answers `401`.

## Requests and responses

- **JSON bodies** are `application/json` (optionally `charset=utf-8`; otherwise `415`), one object, at
  most 64 KiB (`413`). Unknown and duplicate keys are refused (`400`), so a newer client fails
  loudly instead of dropping what it asked. A route that takes no body refuses one.
- **Raw bodies**: the publication route takes the extension file (`application/octet-stream`); the
  attachment route takes the document with its media type; a licence import takes the licence (at
  most 16 KiB). All need `Content-Length`.
- Every answer carries `X-Content-Type-Options: nosniff` and `Vary: Authorization`.
- **Index answers** have an ETag over their bytes and answer `304` to a matching `If-None-Match`.
  `Cache-Control` is `public, no-cache` for an anonymous answer and `private, no-cache` otherwise.
- **Management answers** carry `Cache-Control: no-store`.
- **Creating** is a `POST` to a collection: `201` with `Location` (when the resource has a `GET`),
  `409` for a duplicate. **Deleting** answers `204`; deleting a tenant answers `202`, since its
  rows are removed in the background.
- **Package types** (spec 0034; see [Concepts](concepts.md#packages-and-package-types)): a body
  names one as `package_type` (a channel, a grant, a group's member change, a placement), and the
  routes keyed or filtered by a name take `?type=`: the licences and licence keys,
  attachments, the catalogue (and `catalogue?name=`),
  `grants?extension=`, `extension-groups?extension=`, `stats/*?extension=` and the server's
  `stats/downloads`. Both default to
  `duckdb_extension`, the only type there is today, and answers leave `package_type` out when it is
  the default, so an existing client reads what it read. A type the server does not know is `400`
  on every route, and so is `?type=` on a route that takes none (a body names the type there); on
  a channel's routes and an upstream's the type is the channel's, and a `?type=` that differs is
  `400` (a channel of a type the server does not know is `404`, as a missing one); the channels
  taking an upstream (`upstreams/{name}/channels`) take none. The routes
  DuckDB installs from take the type from the channel and ignore `?type=`.

### ETags and If-Match

Resources that writes change carry a version: their `GET` returns `ETag: "v<version>"` and list rows
carry it as `etag`. Tenants, keys, credential rows, releases, attachments and other
versioned resources work this way.

- A change to a versioned resource needs `If-Match` with its ETag: `428` without one, `412` when it is
  stale or another resource's. `If-Match: *` matches any version of an existing resource, except
  where a route refuses it (deleting a tenant, a console client).
- `If-Match` takes one strong ETag.
- Issuer records are immutable: their ETag is their id. Deleting a record, and setting or removing
  its console client, takes `If-Match: "<issuer id>"` (`*` is refused for the console client).
- What is only added and removed, never changed, takes no `If-Match`: grants, audiences, DuckDB
  versions, channels and their DuckDB versions, the tenant's publisher keys, blocks,
  an upstream's extensions, platforms and keys, and a group's members. Removing an attachment takes
  none either.

A `412` means "it changed: read it again".

### Errors

Errors are `application/problem+json`:

```json
{"type": "urn:kista:problem:invalid", "title": "Invalid", "status": 400, "detail": "limit is 1..500"}
```

| `type` suffix | Status |
| --- | --- |
| `unauthorized` | `401`, with `WWW-Authenticate: Bearer realm="kista"` |
| `not-found` | `404` (also "not yours") |
| `method-not-allowed` | `405` |
| `invalid` | `400`; `411` when `Content-Length` is missing; `408` for an upload slower than the server accepts |
| `conflict` | `409`: a duplicate, a refused state change, the last-admin rule |
| `source` | `409`: another source holds the extension's name in the channel; the detail names it ([spec 0031](upstreams.md#a-names-source-in-a-channel)) |
| `forbidden` | `403`: a server administrator's only while [`publishers.tenant_keys`](configuration.md#publishers) is off: a tenant's publisher keys added or removed, or a build uploaded by hand, by a tenant principal (spec 0053 phase 5b-1) |
| `withdrawn` | `409`: a [taken-back](upstreams.md#take-backs) version or body published or fetched again, placed, or its release made active, current, public or restored (spec 0053 phase 5b-1) |
| `retired` | `409`: a placement into the slot of a [retired](administration/tenants-and-channels.md#retention) release, of its body or another (spec 0042); restore it instead |
| `stale` | `409`: a signed metadata write older than the entry's last one, or of its second with another body ([spec 0036](publishing.md#an-entrys-icon-and-summary)); read the metadata again |
| `egress-host` | `400`: an upstream or issuer add naming a host that is off the server's [`egress.hosts`](upstreams.md#the-host-list) (spec 0044): the problem's `host` member names it (a prefix's or a duckdb-core or duckdb-community upstream's built-in host, an issuer's URL or JWKS host, discovered included), with the detail `<host> is not among the hosts this server may reach (egress.hosts); the server's operator adds it`. It wins over the generic `invalid`, and each is recorded as an audited refusal (`authz.refused`, reason `egress-host`) |
| `precondition-failed` | `412` |
| `precondition-required` | `428` |
| `too-many-rows` | `400`: a statistics read past the rows one answer holds (100,000), the detail saying what to narrow (the range; for the server's read, the sources or `group`) |
| `too-large` | `413`: a management body over 64 KiB (for an entry's metadata, over the largest icon in base64 and 64 KiB: about 405 KiB by default), the detail saying which |
| `unsupported-media-type` | `415` |
| `rate-limited` | `429`: the per-client [rate limit](#rate-limits), or a caller's entry metadata writes (per replica); `Retry-After` the limiter's |
| `upload-slots` | `429`: the upload slots per caller, tenant or server, for publications and attachments; `Retry-After: 5` |
| `ingest-busy` | `429`: every ingest slot taken, for a publication (`Retry-After: 5`) or a bundle's chunk (`Retry-After: 1`) |
| `chunks-busy` | `429`: too many chunks of one bundle upload in flight; `Retry-After: 1` |
| `catalogue-full` | `429`: the source's backlog (the stored bodies of its builds no release holds, and its entries' icons, spec 0036) is at `catalogue.max_bytes`, after evicting what it may; no `Retry-After`: it clears when the source's builds are purged or trimmed, so a client stops |
| `issuer-busy` | `429`: an issuer is being added to the tenant; `Retry-After: 5` |
| `tenant-limit` | `429`: a [tenant limit](administration/tenants-and-channels.md#limits) reached (spec 0038), named by the problem's `limit` member (`channels`), without figures; no `Retry-After`: it clears when the tenant frees room or a server administrator raises the limit, so a client stops |
| `unavailable` | `503`; with `Retry-After: 1` when the store or the storage collector is busy |

`401` and `404` have constant bytes and no `detail`, except a signed request's `401`,
which names the key's fingerprint kista found and kista's clock ([spec 0023](publishing.md#signed-requests)).
Each `429` has its own type (spec 0037): a client
acts on the type, retrying all but `catalogue-full` and `tenant-limit`. Other answers to an allowed caller carry a
`detail`: a fixed message, or for an invalid value the service's own wording of the value and the
rule (at most 300 bytes). It is never an internal error.

### Pagination

Lists that can be long are paged with an opaque cursor:

- `limit` is 1 to 500 (default 100);
- the answer carries `next` when there is more; pass it back as `cursor`;
- a cursor is only valid for the list that returned it (`400` otherwise); one that does not decode
  to text (valid UTF-8 without a NUL byte) is `400` on every list, "the cursor is not one this
  server returned".

The events with `order=asc` page differently (spec 0040), for a reader following them: `next` is
always there. A full page's `next` is its last event; a shorter page is the tail, and its `next` is
the time the read covered (now minus `events.settle`, or `until` when sooner), whatever `kind`
matched; `covered_at` beside it is the time it stands for. A reader keeps it and asks again later; see [Following the events](observability.md#following-the-events).

The index's `extensions` list is ordered by name and its cursor is the last name, so it never
expires. Some lists take a name `prefix` (`…/channels/{c}/extensions`, `…/channels/{c}/releases`,
`…/grants/principals`, `…/extension-groups`, `…/extension-groups/{g}/members`,
`…/upstreams/{name}/extensions`).

### Rate limits

A token bucket per client address (IPv6 by /64, after `serve.trusted_proxies`) is checked before
anything else: `serve.api_rate` requests a second, burst `serve.api_burst` (default 20 and 40; set
both or neither). Over the limit the answer is `429` (`rate-limited`) with `Retry-After`. Adding
an issuer (which fetches its discovery document) runs one at a time per tenant: a second one
meanwhile answers `429` (`issuer-busy`). Uploads (publications and attachments) take a slot per
caller, per tenant and per server; without one the answer is `429` (`upload-slots`). An entry's
metadata writes (spec 0036) are limited per caller and tenant, on each replica, to one a second in
bursts of ten, counted once a write passed its checks (`429`, `rate-limited`). See
[Configuration](configuration.md).

### CORS

CORS is off unless `ui.allowed_origins` lists exact origins (for the console mounted in a shell on
another origin). Then `/api/v1/*` allows those origins, no credentials, the methods
`GET, HEAD, POST, PUT, DELETE`, the headers
`Authorization, Content-Type, Content-Digest, If-Match, If-None-Match, traceparent`, and exposes
`ETag, Location, Retry-After`.
See [Console](console.md).

## Who may call

The tables below use these names:

| Name | Meaning |
| --- | --- |
| public | anyone; a tenant token, if sent, selects the caller's view |
| server | a server administrator |
| tenant admin | `admin` on the tenant (or a server administrator) |
| channel admin, extension admin | `admin` on that channel or extension (a tenant admin is both) |
| auditor | `audit` on the tenant (`admin` on the tenant implies it) |
| principal | any principal of a tenant token; the route decides what it shows |

## Routes

All paths are relative to `/api/v1`. `{t}` is a tenant, `{c}` a channel.

### A source's forms

A route names a [source](catalogue.md#the-sources-a-tenant-reads) in `{source}`, `?source=` or a
body's `source` by one of three forms, and every answer and event names a source by the form that
reaches it:

| Source | Its form | Reached |
| --- | --- | --- |
| a live upstream | `upstream:<name>`, its name unique among the server's live upstreams | everywhere; `upstream-id:<id>` reaches it too, though no answer gives that form |
| a removed upstream | `upstream-id:<id>`, its `id` (its name may be another upstream's now) | the catalogue's reads, take-backs, licences, documents, statistics (`stats/downloads?source=`) and the channels taking it (`upstreams/upstream-id:<id>/channels`); a follow, a rule or a placement of it is `400` "… was removed" |
| a tenant's own source | `tenant:<name>` | everywhere |
| a deleted tenant's source | `tenant:<name>` (a tenant's name is never reused) | the server's routes (`catalogue/{source}/…`, take-backs, documents and their visibility, `stats/downloads?source=`); on a tenant's routes, for every caller, the server token too, the catalogue's reads (an entry, its metadata and icon, its documents' `?source=`, the catalogue's `?source=`) while the [sources list](catalogue.md#the-sources-a-tenant-reads) names it (a build of it is in the catalogue), and the licence routes where the tenant releases a build of it or holds a licence of it; a follow, a rule, a placement or a decision of it is `400` "… is no source" |

An event's `source` is written when the event is: a later removal does not relabel it. Only the
`install` event, labelled from the channel's snapshot, omits `source` when it has no label (none is
stored without one).

### Server and tenants

| Route | Who |
| --- | --- |
| `GET info` | public |
| `GET whoami` | a server token |
| `GET console`, `GET tenants/{t}/console` | public: the console's sign-in configuration; `GET console` names a single-tenant server's tenant as `default_tenant` (absent on a multi-tenant server; [the server's flavour](configuration.md#the-servers-flavour)) |
| `GET duckdb-versions`, `GET duckdb-versions/{v}` | public |
| `POST duckdb-versions`, `POST duckdb-versions/{v}/c-apis` | server: [DuckDB versions](#duckdb-versions) |
| `GET tenants[?state=]`, `POST tenants`; `POST tenants/{t}/suspend`, `/resume` | server |
| `GET tenants/{t}` | tenant admin; a deleting or deleted tenant: server |
| `POST catalogue/{source}/extensions/{ext}/versions/{v}/take-back[?type=] {"reason": "…"}` | server: [take back](upstreams.md#take-backs) a version of any source, named `tenant:<tenant>`, `upstream:<name>` (an upstream's name is unique among the server's live upstreams) or a removed upstream's `upstream-id:<id>` (spec 0053 phase 5b-5; a source not found is `404`, the detail naming the forms), a version not arrived yet too (spec 0053 phase 5b-1); answers as a tenant's take-back; a version taken back already answers `"already": true` with its rows' reason, `by` and `taken_at` replaced |
| `GET catalogue/take-backs[?source=&name=&version=&type=&cursor=&limit=]` | server: every source's take-back rows, as a tenant's list answers them, `by` as written, each `source` by [its form](#a-sources-forms) |
| `DELETE catalogue/take-backs?source=&name=&version=[&type=]` | server (the one lift: no tenant lifts): lift every row of a version; answers `{"source", "name", "version", "package_type" (omitted for the default), "lifted": [rows], "builds": [ids]}`; `400` without `name` and `version`, `404` when the version has no take-back |
| `DELETE catalogue/builds/{id}[?releases=drop]` | server: [purge](upstreams.md#purging-a-build) a build of any source, a deleted tenant's or an upstream's included, that no release holds (`204`); `releases=drop` purges a taken-back build's dead releases first (their slots kept); a release holding the build is `409` unless the build is taken back and `releases=drop` is given; another `releases` value is `400` |
| `GET, PUT catalogue/{source}/extensions/{ext}/meta[?type=]` | server: an entry's metadata, of any source, an [upstream's](upstreams.md#changing-an-upstream) above all, a deleted tenant's too (`{source}` as the take-back route names it); the body and the answer of the tenant's route (below), `set_by` always; a write's `catalogue.meta` at the server and, for a live tenant's own source, in that tenant |
| `DELETE tenants/{t}` | server: [deleting a tenant](#deleting-a-tenant) |
| `GET tenants/{t}/limits`; `PUT tenants/{t}/limits` (`If-Match` optional) | tenant admin reads, server sets: [the tenant's limits](#the-tenants-limits) |
| `GET tenants/{t}/audiences` | tenant admin, an auditor (spec 0040) |
| `POST tenants/{t}/audiences`, `POST tenants/{t}/audiences/remove` | server |

#### The tenant record

```json
{"name": "acme", "display_name": "Acme Corp", "state": "suspended",
 "created_at": "2026-10-01T09:00:00Z", "suspended_at": "2026-10-02T09:00:00Z",
 "deletable_at": "2026-10-09T09:00:00Z", "tenant_keys": true, "etag": "\"v7\""}
```

- `state` is `active`, `suspended`, `deleting` or `deleted`.
- `tenant_keys` is the server's [`publishers.tenant_keys`](configuration.md#publishers): `false`
  while only a server administrator adds and removes the tenant's publisher keys and no tenant
  principal uploads a build by hand (the console hides those controls then).
- `suspended_at` is set while the tenant is suspended (it stays set once its deletion started).
- `short_prefix_at` is set on the tenant that holds the host's short prefixes: when a single-tenant
  server made it or first started with it ([the server's flavour](configuration.md#the-servers-flavour)).
- Server administrators only: `deletable_at`, when a suspended tenant may be
  deleted (`suspended_at` plus `tenants.min_suspended`; absent for a tenant suspended by an older
  kista); and, on `GET tenants/{t}` and `DELETE tenants/{t}` of a deleting or deleted tenant,
  `deletion`: `started_at`, `started_by`, `passes`, `table` (the table the reaper reached),
  `deleted_rows`, `last_error` (a class: `lease`, `interrupted` or `error`), `next_attempt_at`
  (until it finishes), `finished_at`, and `keys`, the keys to retire (`kind` `channel`, `id`,
  `fingerprint`, `signer_ref`).
- `GET tenants?state=deleting,deleted` lists the tenants in those states (`400` for another value).
  Without `state`, every state but `deleted` is listed.
- `POST tenants` takes `name`, and optionally `display_name` and `limits` (the limits' `PUT` body:
  [the tenant's limits](#the-tenants-limits)), applied in the creating transaction and recorded as
  `tenant.limits` beside `tenant.create`. Another member is `400`. A name a later route at the root
  may take (`livez`, `v2`, `auth`, `oauth`, `login`, `assets`) is `400`. On a single-tenant server
  any name but the server's tenant's is `409 conflict`, naming `serve.default_tenant`
  ([The server's flavour](configuration.md#the-servers-flavour)).

#### The tenant's limits

A server administrator limits how many channels a tenant holds (spec 0038,
[Limits](administration/tenants-and-channels.md#limits)).

- `GET tenants/{t}/limits` (the tenant's administrators and server administrators, a suspended
  tenant's too for the latter) answers `{"limits": {"channels": {"set", "limit", "used"}}}`: `set` is
  the tenant's own value (a number, `"unlimited"`, or `"default"` when the configuration's `limits:`
  applies), `limit` the value in force (a number; unlimited is the ceiling), `used` what it counts.
  Its `ETag` is over the stored value.
- `PUT tenants/{t}/limits` (server administrators) takes the limit it names, e.g.
  `{"channels": 20}`: a number, `0` for none, `"unlimited"`, or `"default"`. A count above its
  ceiling, a negative number or an unknown name is `400`. `If-Match`, when sent, must be the
  `GET`'s ETag (`412` otherwise). It answers as the `GET`. A change writes `tenant.limits` with each
  changed limit's `old` and `new` stored value and the `limit` in force; one that changes nothing
  writes nothing. The tenant's version is not bumped.

#### Deleting a tenant

`DELETE tenants/{t}` deletes a tenant that has been suspended for at least
`tenants.min_suspended`. It cannot be undone; see
[Deleting a tenant](administration/tenants-and-channels.md#deleting-a-tenant) for what goes and what
is kept.

- It needs `If-Match` with the tenant's ETag: `428` without one or with `*`, `412` when it is stale.
- It answers `202` with the tenant record, `deletion` included: the reaper removes the rows later.
- It answers `409 conflict`, with the reason in `detail`, when the tenant is active ("only a
  suspended tenant can be deleted"), when it has been suspended for less than the minimum (the
  `detail` says from when it may be deleted), when an older kista suspended it ("resume it and
  suspend it again"), when its deletion already started ("the tenant is being deleted", "the
  tenant was deleted"), and for a single-tenant server's tenant ("it is not deleted while it is the
  default").
- From then on the tenant answers as unknown on every route except its `GET`, this `DELETE` and its
  events, for server administrators. Suspend and resume answer `404`.

```bash
ETAG=$(curl -sS -D - -o /dev/null -H "Authorization: Bearer $SERVER_TOKEN" \
  https://extensions.example.com/api/v1/tenants/acme | awk -F': ' 'tolower($1)=="etag"{print $2}' | tr -d '\r')
curl -sS -X DELETE -H "Authorization: Bearer $SERVER_TOKEN" -H "If-Match: $ETAG" \
  https://extensions.example.com/api/v1/tenants/acme
```

#### DuckDB versions

- `POST duckdb-versions` takes `name`, `kind` (`release` or `dev`) and `c_api_maxima`. It answers
  `201` with the version. A version names no extension: any other member is refused as unknown
  (`400`).
- `POST duckdb-versions/{v}/c-apis` with `c_api` adds the maximum of a major the version does not
  have yet.

### The index

| Route | Who |
| --- | --- |
| `GET tenants/{t}/whoami` | public (a tenant token, or a publisher key's signed request: `{"tenant", "source": "tenant:<tenant>", "key": {"id", "fingerprint"}}`) |
| `GET tenants/{t}/channels` | public |
| `GET tenants/{t}/channels/{c}` | public: kind, DuckDB versions and C API maxima, signing keys |
| `GET tenants/{t}/channels/{c}/extensions[?duckdb_version=&platform=&prefix=&cursor=&limit=]` | public, in the caller's view |
| `GET tenants/{t}/channels/{c}/extensions/{name}[?duckdb_version=&platform=]` | public, in the caller's view; beside its rows, the entry's metadata as the name's part of the channel's [index](index-files.md) carries it (spec 0050): `"meta": {"summary", "docs", "homepage", "repository", "license"}` (each omitted for none) and `"icon": {"href" (under the channel's prefix), "sha256", "size"}`, both omitted for none and for a name without rows in the view; to the name's administrators also `purged`, the releases the channel purged of its selected source, `[{"version", "platform", "slot", "duckdb_version"}]` (the slot as the release had it; `duckdb_version` the DuckDB version the slot is, `""` for a C API build's `capi:<major>`), filtered as the rows are (a C API build's by its platform) (spec 0043) |
| `GET tenants/{t}/channels/{c}/extensions/{name}/versions/{v}?duckdb_version=&platform=` | public: `available`, `deprecated`, `yanked`, `withdrawn` (only a [taken-back](upstreams.md#take-backs) release would serve it: a `withdrawn` list of its rows), `retired` (only a [retired](administration/tenants-and-channels.md#retention) release would serve it: gone from this channel, not "do not run it"; spec 0042) or `missing`. A retired release's row has `state: "retired"` and its DuckDB versions in `would_serve`, as a yanked one's. An index row of a taken-back build carries `"withdrawn": true` and `withdrawn_reason`, the take-back's reason, its DuckDB versions in `would_serve` (spec 0039) |
| `GET tenants/{t}/channels/{c}/extensions/{name}/attachments[/{id}]` | a caller whose install grant covers the name in the channel, or a server administrator (spec 0053 phase 5b-2): the `readers` heads of the documents the tenant sees, of the bodies in the caller's view; any other caller (the public view, a token without such a grant, a server token that is no administrator's) gets none (the list empty, a document `404`), and its rows carry no `attachments` |

The caller's view is the public releases plus those of the extensions it holds `install` on in that
channel. See [Using kista from DuckDB](duckdb.md).

### Channels and keys

| Route | Who |
| --- | --- |
| `POST tenants/{t}/channels` | tenant admin: `{"name", "kind": "signed" \| "passthrough", "package_type"}`; a passthrough channel's optional `"upstream"` names the existing `duckdb-core` upstream it follows (spec 0053 phase 4c: an eager mirror or a bundle-mode one, public, any of the server's; `400` otherwise, and on a signed channel), echoed in the answer. A name a later route at the root may take is `400`; on a single-tenant server a tenant's name (a deleted one's too) is `409` ([Names](administration/tenants-and-channels.md#names)) |
| `GET, POST tenants/{t}/channels/{c}/duckdb-versions`; `DELETE …/duckdb-versions/{v}` | channel admin |
| `GET tenants/{t}/channels/{c}/sources`; `GET, PUT, DELETE …/sources/{name}` | channel admin: [a name's source in the channel](upstreams.md#a-names-source-in-a-channel) and its [rule](upstreams.md#the-catalogue-and-a-channels-rules) (`PUT` takes `{"source": "tenant:<tenant>" \| "upstream:<name>", "mode": "auto" \| "manual"}`, any tenant's own source or any upstream, `mode` optional: an existing rule keeps its mode, a new one is `manual` (spec 0053 phase 4d: every rule has a mode; in a passthrough channel `follow`); a follow's rules have mode `follow`; each answer is `{"name", "source", "mode", "current", "newest" (the newest available in the catalogue: a taken-back version is not), "waiting" (spec 0041: the newest version the rule could take that the channel has not had, as the placement pass reads its candidates; omitted for none), "waits_until" (a rule placing automatically, while its next placement waits for the channel's hold; omitted otherwise) and "waits_for" (the version it is of), "outcome", "outcome_at", "set_by", "set_at", "available": {"<source>": <releases>}, "serving" (spec 0053 phase 4d: the removed source the rule replaced, whose releases are served until the rule's source has a current release of the name; `current` is its; omitted otherwise)}`, `source` `""` when none; a list is `{"sources": [...]}`). A release's management answer carries `source` and `selected` (whether it is the source the channel serves the name from: the rule's, or the removed source the rule replaced; only those are served) |
| `GET tenants/{t}/channels/{c}/follows`; `GET, PUT, DELETE …/follows/{source}` | channel admin: the channel's [follows](upstreams.md#the-catalogue-and-a-channels-rules) of any tenant's own source or any upstream (a removed source, a removed upstream by `upstream-id:<id>`, `400` "… was removed"; a deleted tenant's name answers as an unknown one, `400` "… is no source") (`PUT` takes an optional `{"mode": "auto" \| "manual"}`, spec 0053 phase 4c: without a body or a mode a new follow is `auto` and an existing one keeps its mode; a passthrough channel's one follow is never changed, but a passthrough channel with no follow (none chosen at its creation, or its upstream removed) follows a public eager or bundle-mode `duckdb-core` upstream, `auto`, a tenant administrator's choice, and takes each name once that upstream brings a build of it (a rule naming a removed source counts as none); each answer is `{"source", "mode", "set_by", "set_at"}` (no `skips`: a name a follow loses is the event `follow.skip`); a list is `{"follows": [...]}`) |
| `GET tenants/{t}/catalogue[?source=&name=]` | tenant admin, a channel admin (of any of the tenant's channels, of any package type: its channels' rules only; an extension or group admin, an auditor, a promote or install holder `404`): the [catalogue](upstreams.md#the-catalogue-and-a-channels-rules), every source's entries (spec 0053 phase 5b-5: any tenant's, every upstream's, each `source` by [its form](#a-sources-forms); `?source=` in any form, repeated for several, each matched by the source it names, so `upstream-id:<id>` names a live upstream too, one that names no source the caller reads matching nothing; `?name=` one name), the rules of the channels the caller administers beside each (a tenant admin's: every channel's), `{"entries": [{"source", "name", "versions": [newest first], "rules": {"<channel>": "<mode>"}, "withdrawn": [taken-back versions], "summary", "icon": {"sha256", "width", "height"}, "docs", "homepage", "repository", "license" (spec 0050; spec 0036, the metadata omitted for none)}]}` |
| `GET tenants/{t}/catalogue/sources` | tenant admin, a channel admin (as the catalogue's): [the sources it reads](catalogue.md#the-sources-a-tenant-reads) (spec 0053 phase 5b-5), by kind and name: those with a build in the catalogue, removed ones too, every live upstream, and the tenant's own source (`"own": true`, its only one: an upstream is the server's): `{"sources": [{"source", "kind": "tenant" \| "upstream", "name", "removed" and "own" (omitted when false), "upstream": {"kind", "mode", "fetch" (a mirror's), "visibility"} (a live upstream's)}]}`, `source` as routes name it (`tenant:<name>`, `upstream:<name>`, a removed upstream's `upstream-id:<id>`); never an upstream's prefix, credential, keys, platforms, entries or cells; a source not listed is still named by its form |
| `GET tenants/{t}/catalogue/{source}/extensions/{ext}` | tenant admin, a channel admin (as the catalogue's): an entry's versions (newest first), of any source (a removed upstream by `upstream-id:<id>`, a deleted tenant's [as its form reaches it](#a-sources-forms)), each with its builds: `{"source" (the source by [its form](#a-sources-forms), whichever form the path named), "name", "package_type" (omitted for the default), "versions": [{"version", "builds": [{"id", "platform", "slot", "abi", "duckdb_version", "c_api", "body_hash", "visibility", "origin", "checked", "created_at", "state": "available" \| "withdrawn" (taken back), "withdrawn_at", "withdrawn_reason" (a taken-back build's: the take-back's reason, of any source; never who took it back), "placed": [{"channel", "state"}] (in the channels the caller administers)}]}], "summary", "icon", "docs", "homepage", "repository", "license"}` (specs 0036 and 0050); a build's `visibility` is the stored one, as its arrival gave it: a mirror's build is placed and released as its upstream is now (spec 0053) |
| `GET, PUT tenants/{t}/channels/{c}/hold` | channel admin: the channel's [hold](upstreams.md#holds), its delay, the one an automatic placement waits for (spec 0053), `{"channel", "hold": "2h0m0s"}`; `PUT` takes `{"hold": "2h"}` (`0s` for none, at most `limits.ceilings.max_hold`, 90 days by default) |
| `POST tenants/{t}/catalogue/extensions/{ext}/builds?version=&platform=[&visibility=][&type=]` | one of the tenant's publisher keys (any name), or a tenant admin's upload by hand (spec 0053 phase 5b-1: never an extension admin's; `403` `forbidden` while `publishers.tenant_keys` is off): [publishing into the catalogue](publishing.md#publishing-into-the-catalogue), the developer kit's route and the one publication route (spec 0053 phase 4d); no `current` (a placement decides it); the build is the tenant's own source's and is placed at once by the tenant's channels whose rules or follows take that source (spec 0053 phase 4c). The answer is the build with its `source` (`tenant:<tenant>`) and `placed`, every channel it is released in (`[]` for none), left out when a placement failed or could not be read (the placement pass finishes it); a second body of a version of the source is `409`, in any channel, a purged build's too; a taken-back version or body is `409` `withdrawn` |
| `GET, PUT tenants/{t}/catalogue/{source}/extensions/{ext}/meta`; `GET …/icon` | spec 0036, [an entry's icon and summary](publishing.md#an-entrys-icon-and-summary), a rule of their own: any verified caller of the tenant (a signed request with any of its publisher keys too), the service deciding by the entry's source, every refusal `404` but one: a tenant admin's write of another source's, another tenant's or an upstream's, is `403` `forbidden` (an upstream's metadata is written on the server's route, above). Any source: tenant admin, reading (another tenant's source's without `set_by`), writing the tenant's own source only; a channel admin (of any of the tenant's channels) reading, as a tenant admin reads (`set_by` too, of the tenant's own source), and writing nothing; a server administrator's write of a source not the tenant's own is the server's write, as on the server's route; a publisher key's signed request: the tenant's own source only (`tenant:<tenant>`). `PUT {"summary": string \| null, "icon": {"content_type": "image/png", "data": "<base64>"} \| {"sha256"} \| null, "docs", "homepage", "repository" (absolute `https` URLs without credentials), "license" (plain text): each a string or `null`}` replaces the whole metadata, a member left out cleared (the body at most the largest icon in base64 and 64 KiB, about 405 KiB by default); answers `{"package_type" (omitted for the default), "source", "name", "summary", "icon": {"sha256", "width", "height"} \| null, "docs", "homepage", "repository", "license", "set_at", "signed_at", "set_by" (not to a publisher key), "limits": {"summary_max", "license_max", "url_max", "icon_max_size", "icon_min_side", "icon_max_side"}}` (spec 0050: the [`metadata`](configuration.md#metadata) settings a write is checked against); `409` `stale`, or `conflict` when a kept icon's hash changed; `429` `catalogue-full`, or `rate-limited` beyond a caller's metadata writes (one a second, bursts of ten); `503` when the icon is being collected. The caller is authorized before the body is read. `GET …/icon` answers the PNG with kista's own headers |
| `DELETE tenants/{t}/catalogue/builds/{id}` | tenant admin: [purge](upstreams.md#purging-a-build) a build of the tenant's own source no release holds, a once-released or taken-back one too (`204`; another source's build, an upstream's included, `404`); its row stays a tombstone, so the version stays immutable. A held build is `409`: "a release holds the build: yank and purge its releases first", or, held only by another tenant's channel, "a release holds the build, in another tenant's channel: take the version back, after which a server administrator drops its releases" (`DELETE /api/v1/catalogue/builds/{id}?releases=drop`) |
| `POST tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back[?type=] {"reason": "…"}` | tenant admin (never an extension admin, never a publisher key): [take back](upstreams.md#take-backs) a version of the tenant's own source that has a build of it, a purged build's tombstone included (`404` otherwise); answers `{"source", "name", "version", "package_type" (omitted for the default), "reason", "rows": [...], "builds": [ids], "already"}` (spec 0053 phase 5b-1); a version taken back already answers `"already": true`, its rows' reason, `by` and `taken_at` replaced, except one the server took back (a server administrator or the CLI): `"already": true` with the server's `reason`, no rows, nothing changed. Only a server administrator lifts a take-back |
| `GET tenants/{t}/catalogue/take-backs[?name=&version=&type=&cursor=&limit=]` | tenant admin: its own source's take-back rows, `{"take_backs": [{"id", "source", "package_type" (omitted for the default), "name", "version", "platform", "body_hash", "by", "reason", "taken_at"}], "next"}`; a version's own row has empty `platform` and `body_hash`; `by` is a principal's name, or `server` for a server administrator's or the CLI's take-back; `taken_at` the latest take-back's; its `DELETE` answers `405`: only a server administrator lifts |
| `GET tenants/{t}/channels/{c}/keys` | channel admin: keys, serving and active key, re-sign progress; a server administrator also sees each key's `signer_ref` and `protection` tier |
| `POST tenants/{t}/channels/{c}/keys` | server: a key by signer reference |
| `GET …/keys/events`, `GET …/keys/{id}` | channel admin |
| `POST …/keys/{id}/activate`, `/retire` (`?force=true` for server) | channel admin |

See [Tenants and channels](administration/tenants-and-channels.md) and
[Key rotation](administration/key-rotation.md).

### Releases, publication and blocks

| Route | Who |
| --- | --- |
| `GET tenants/{t}/channels/{c}/releases[?state=&prefix=&cursor=&limit=]` | channel admin; `state` is `active`, `deprecated`, `yanked` or `retired`; a retired release carries `retired_from` and `retired_at`; a release whose build is [taken back](upstreams.md#take-backs) carries `"withdrawn": true` and `withdrawn_reason`, the take-back's reason (as every release answer does); a release whose build is not the tenant's own source's (another tenant's, or an upstream's) shows only `placed_by` and `placed` in its `provenance` (spec 0053 phase 5b-5; as every release answer does); `placed_by`, and a provenance's `actor`, are shown as `created_by` is (a server identity masked to anyone but a server administrator) |
| `GET tenants/{t}/channels/{c}/extensions/{ext}/releases[/{id}]` | extension admin, a holder of `promote` on it |
| `POST …/extensions/{ext}/releases/place` | `promote` on the extension; a placement by hand is the manual rule: where the name has no rule, or one naming a removed source, it writes it (spec 0053); a channel admin places any checked build of the catalogue the channel serves, anyone else a version live (active or deprecated) in the channel's previous channel of the order, whose rule there names the same source, with that release's visibility; a taken-back version is `409` (`withdrawn`); `{"source", "version", "visibility": "private"?, "current": false?, "package_type"?}` ([placing from the catalogue](publishing.md#placing-from-the-catalogue)); `source` as answers name it, any tenant's own source or any upstream; a removed source's build is `400` ("… was removed: it brings no new release") |
| `POST …/extensions/{ext}/releases/{id}/yank`, `/deprecate`, `/activate`, `/current`, `/public`, `/private`, `/restore` | extension admin; `restore` returns a retired release to its state before (spec 0042), until the next retention pass unless the rule or a pin keeps it: pin what must stay (channel admin) |
| `DELETE …/extensions/{ext}/releases/{id}` | extension admin: purge a yanked or retired release |
| `GET, POST tenants/{t}/blocks`; `GET, DELETE tenants/{t}/blocks/{hash}` | tenant admin; the reads answer each block with `builds` (spec 0041), what the body is in the catalogue, every source's builds of it (spec 0053 phase 5b-5): `[{"source", "name", "version", "platform", "slot", "package_type" (omitted for the default)}]`, any state, `[]` when the catalogue holds nothing of it |
| `GET, POST tenants/{t}/publisher-keys`; `GET, DELETE …/publisher-keys/{id}` | tenant admin, an auditor (`GET`, spec 0040): the tenant's [publisher keys](publishing.md#publisher-keys), each `{"id", "type", "fingerprint", "title", "public_key", "expires_at", "created_at", "created_by", "last_used_at"}`, a list `{"keys": [...]}`. `POST {"public_key", "expires_at"?}` registers one (`201`); a key is unique in the tenant (`409`); a tenant holds at most `limits.ceilings.publisher_keys` unexpired keys (100 by default) and twice that counting expired ones (`400` past either: remove expired keys). `DELETE` answers `204`; `?take_back_since=<RFC 3339>` takes back every version of the tenant's own source with a build the key published at or after the time (a time in the future is `400`), with the reason `its publisher key was removed`, and answers `200` with `{"taken_back": [{"package_type" (omitted for the default), "name", "version"}]}` ([a stolen key](publishing.md#a-stolen-key)); any other parameter is `400` ("the parameter is take_back_since, once"). While `publishers.tenant_keys` is off, `POST` and `DELETE` are a server admin's (`403` `forbidden`) |

`POST …/extensions/{ext}/releases` (its `GET` stays) and `POST …/extensions/{ext}/releases/promote` answer `405`: publish into the catalogue, then place (`…/releases/place`). A build of the tenant's own source whose key block is
malformed answers `400` (`license_keys`).

See [Publishing](publishing.md).

### Decisions

Spec 0041: an administrator's answers to the console's [decision queue](catalogue.md#know-what-waits).

| Route | Who |
| --- | --- |
| `GET tenants/{t}/decisions[?type=&channel=&cursor=&limit=]` | tenant admin, an auditor: every decision of the tenant, paged by id, `{"decisions": [...], "next"}` |
| `GET tenants/{t}/channels/{c}/decisions[?cursor=&limit=]` | channel admin, tenant admin, an auditor: the channel's decisions |
| `PUT tenants/{t}/decisions` | tenant admin: `{"kind": "skip" \| "dismiss", "channel"?, "source", "name", "version"?, "situation"?, "type"?}` writes the decision of (scope, kind, source, name), or replaces the one there (`201` when new, `200`). A `skip` names a channel and the waiting `version`; a `dismiss` is the tenant's: it names no channel and no version, and its `situation` is the channels whose rules take the name (a JSON array of channel names, stored sorted and without duplicates). A `dismiss` naming a `channel` (a follow's skip, before spec 0053 phase 4d) is `400`. The source is any live source (spec 0053 phase 5b-5: another tenant's too; a removed one `400` "… was removed") and the name has entries of it in the catalogue, of the channel's package type (`type`, the default, for the tenant's); a skip's version is one of them, in a signed channel: `400` for a shape, `404` for what is not there |
| `DELETE tenants/{t}/decisions/{id}` | tenant admin, with `If-Match` (the decision's `etag`): Undo; `412` when another administrator changed it since |

A decision answers `{"id", "kind", "channel" (a channel's), "source", "name", "version" (a skip's),
"situation" (a dismissal's), "decided_by", "decided_at", "package_type" (omitted for the default),
"etag"}`: `etag`, the row version as a strong ETag, in lists too, and as the `ETag` header of a single
decision's answer. An id of another tenant, or outside the route's channel, is `404`. Writes are
`decision.set` (with `before` when it replaced one) and `decision.clear` events. A decision is
advisory: it changes no placement, rule, follow or answer that serves an extension.

### Retention

Spec 0042: [version retention](administration/tenants-and-channels.md#retention) in signed channels
(a passthrough channel answers `400`).

| Route | Who |
| --- | --- |
| `GET, PUT tenants/{t}/retention` | tenant admin (`GET` also an auditor): the tenant's default, `{"keep": 3 \| null, "grace": "720h" \| null, "etag"}` (null: not set); `PUT` the whole rule, a field left out unset (`{}` clears it; `"keep": "none"` is leaving it out) |
| `GET, PUT tenants/{t}/channels/{c}/retention` | channel admin (`GET` also an auditor): the channel's own (`keep` a number, `"none"` for no retention there, null for the tenant's; `grace` null for the tenant's) with `in_force` (`{"keep": {"value", "from": "channel" \| "tenant"} \| null, "grace": {"value", "from", "capped"?} \| null, "missing": ["keep" \| "grace"]}`: a field with no value anywhere is no rule; a passthrough channel's is `{"keep": null, "grace": null, "missing": [], "passthrough": true}`), `checked_at`, `next_run` and `etag`; `PUT` the whole rule, `{}` the tenant's |
| `GET tenants/{t}/channels/{c}/retention/plan[?cursor=&limit=]` | channel admin, an auditor: what the next pass would do, paged by (name, version): `retire` (`[{"source", "name", "version", "lines", "platforms", "releases", "bytes", "kept": {"<line>": [the versions it keeps]}, "kept_by": [the version's releases another line keeps, with their `lines`]}]`), `purge` (the retired releases past their grace, `pinned` true for those a pin keeps) and `retired` (in the grace, each with `purge_at`), `in_force`, `next_run` and `purge_off` (`gc.interval` is `0`: nothing is purged). Each release gives its `bytes` and whether a purge would leave its body `shared`: `shared_by` names the holders among the channels the caller administers and `catalogue` for a landed build, `others` counts the rest |
| `GET, POST tenants/{t}/channels/{c}/retention/pins`; `DELETE …/pins/{id}` | channel admin (`GET` also an auditor, `?name=&cursor=&limit=`): `POST {"name", "version", "duckdb_version"?, "reason"}` (no `duckdb_version`: every line; a reason of 1 to 400 bytes of printable text; the version must have a release in the channel and the line be one a release of it serves) answers the pin `201`, or `200` with the one already there; a pin is `{"id", "name", "version", "duckdb_version"?, "reason", "pinned_by", "pinned_at"}`; another channel's id is `404` |
| `POST tenants/{t}/channels/{c}/retention/lines {"duckdb_version", "name"?}` | channel admin: retire a DuckDB version's line (the version need not be served any more); answers `{"duckdb_version", "retired": [{"id", "name", "version", "platform"}], "kept": [... with the `lines` keeping each], "withdrawn", "pins_removed"}` |

A rule's `GET` and `PUT` answer the stored rule's `ETag`, the body's `etag` the same: what a
`PUT`'s optional `If-Match` takes (`412` when stale). As for a tenant's limits, a `GET` never
answers `304`: what is in force (the tenant's default, the last pass) changes without the stored
rule. A `PUT` refuses `keep` outside 1 to
2147483647 and a `grace` that is not whole seconds, or above `limits.ceilings.retention_grace`
where it changes (an unchanged one sent again passes), and writes
`retention.set` only when something changes. Pins write `retention.pin` and `retention.unpin`, the
line act `retention.line` and a `release.retire` per (name, version).

### The channels' order

Spec 0043: [the channels' order](administration/tenants-and-channels.md#the-channels-order), a
strict chain per package type, for the console's display; kista reads it in one place: what a
promote holder may place by hand (spec 0053).

| Route | Who |
| --- | --- |
| `GET tenants/{t}/channel-order[?type=]` | tenant admin, a channel admin (of one of the tenant's channels of the type), an auditor: `{"order": [{"channel": "nightly", "next": "staging"}, {"channel": "staging", "next": "prod"}]}`, by channel, with an `ETag` |
| `PUT tenants/{t}/channel-order[?type=]` | tenant admin: the whole order of the type, the same body (`{"order": []}` clears it); `If-Match` optional (`412` when it no longer matches). Every channel named is the tenant's, signed and of the type; no channel twice as `channel` nor twice as `next`, none its own next, no cycle: `400` naming the first problem. It answers the order in force |

A `PUT` that changes the order writes `channel.order` (subject `tenant:<name>`, `before` and
`after` the edges); one that changes nothing writes no event. The order is in no public answer:
`GET tenants/{t}/channels` and `…/channels/{c}` are unchanged.

### Upstreams

An upstream is the server's: every route is a server administrator's; there is no tenant's route of
an upstream.

| Route | Who |
| --- | --- |
| `GET, POST upstreams`; `GET, DELETE upstreams/{name}` | server. An upstream's answer carries its `id`, which names its source once it is removed (`upstream-id:<id>`; a live one is `upstream:<name>`, its name unique on the server: `409` otherwise). An upstream is made in no channel: `POST` refuses a `channel` member (`400`, an unknown member); a tenant's channel follows it (`PUT tenants/{t}/channels/{c}/follows/upstream:<name>`). |
| `POST upstreams/{name}/public`, `/private`, `/pause`, `/resume`, `/sync`, `/credential` | server |
| `POST upstreams/{name}/fetch {"fetch": "eager"\|"lazy"}` (`If-Match`) | server: a mirror's fetch mode ([Lazy mirrors](upstreams.md#lazy-mirrors)); an upstream answers `fetch`, an entry `eager` |
| `POST upstreams/{name}/duckdb-versions {"duckdb_versions": [...]}` (`If-Match`) | server: its own DuckDB versions (`[]`: the server's) |
| `GET upstreams/{name}/channels[?cursor=&limit=]` | server: the channels of any tenant that take the upstream, by channel id, paged: `{"channels": [{"tenant", "channel", "follow"?, "rules", "releases"}], "next"}`, a channel listed when it follows the upstream (`follow`: `auto` or `manual`, absent without a follow), has a rule naming it, or holds a release of it; `rules` counts its rules naming the upstream that are its own (`auto` or `manual`; the rules a follow wrote count once the channel no longer follows the upstream, when they act as `manual`) and `releases` its releases of it, of any state; a deleting tenant's channels are left out. `{name}` is a live upstream's name or `upstream-id:<id>`, a removed upstream's only form (its rules and releases outlive it, its follows went with it); no `?type=` (`400`) |
| `GET upstreams/{name}/cells[?outcome=]` | server; `outcome` one of `landed`, `unchanged`, `conflict`, `missing`, `rejected`, `taken_back` (spec 0053 phase 5b-1), `failed`, or `not_asked`: a lazy mirror's cells offered, not fetched; another is `400`, naming them |
| `GET, POST upstreams/{name}/extensions`; `DELETE …/extensions/{entry}` | server |
| `GET, POST upstreams/{name}/platforms`; `DELETE …/platforms/{item}` | server |
| `GET, POST upstreams/{name}/keys`; `DELETE …/keys/{item}` | server |
| `GET upstreams/{name}/names[?prefix=&limit=&after=]` | server: the names a mirror's `*` took from its kista remote ([`*` on a mirror of a kista](upstreams.md#on-a-mirror-of-a-kista)), `{"names": [...], "next"}`; none without `*`. The upstream's answer carries their number, `discovered`, on a mirror with `*` |
| `GET upstreams/{name}/licenses`; `POST upstreams/{name}/licenses/sync` | server: the upstream's [licence relay](licensing.md#server-rows) |
| `GET credentials` | server: the server's [credentials](upstreams.md#private-upstreams), by name, `{"credentials": [...]}`, not paged: the file's entries, `{"name", "origin": "file", "kind", "prefixes", "allow_public"}` (never their settings), and the [credential rows](upstreams.md#credential-rows), `{"name", "origin": "row", "kind": "client_credentials", "token_url", "client_id", "scope"?, "audience"?, "prefix", "allow_public", "used_by": [{"upstream"}], "created_at", "created_by", "changed_at", "changed_by", "etag"}`. Nothing in one is a secret; `used_by` are the upstreams that name it (spec 0053 phase 5b-4) |
| `POST credentials {"name", "token_url", "client_id", "scope"?, "audience"?, "prefix", "allow_public"?}` | server: a credential row, `201` with it, its `ETag` and `Location`; `400` for a member off its grammar, an unknown member, the name `client-key`, at `limits.ceilings.credentials`, and without the server's client key (`upstreams.client_key`); `400` `egress-host` for a `token_url` or `prefix` on a host off `egress.hosts`; `409` for a name taken, a row's or a file entry's, and while an upstream names the name already (naming them: clear their credential first) |
| `GET credentials/client-key` | server: the server's [client key](signing-keys.md#the-client-key), `{"public_key", "fingerprint", "protection"?}`: `public_key` one PKIX PEM block (`-----BEGIN PUBLIC KEY-----`) with nothing before or after it, what a token endpoint registers for the client; never its reference; `404` without one; a key not opened yet (its key source failed at the start) is opened now, `503` with `Retry-After` when it cannot be |
| `GET credentials/{name}` | server: a row, with its `ETag`, or the file's entry of the name |
| `PUT credentials/{name}` (`If-Match`) | server: every member the `POST` takes stated (`scope`, `audience` and `allow_public` left out are cleared; what a `GET` adds is not sent back); the name (the path's) and the `prefix` do not change (`400`); `400` without the server's client key, unless `allow_public` alone changes; `400` `egress-host` as at the `POST`; `412` for a stale `If-Match`, `404` for no such row, `409` for a file entry's name; a body that changes nothing writes nothing |
| `DELETE credentials/{name}` (`If-Match`) | server: `204`; `409` naming them while an upstream names the row, and for a file entry's name; `412` for a stale `If-Match`, `404` for no such row |
| `POST credentials/{name}/check` | server: what a token request for a row brought, `200` with `{"outcome", "status"?, "error"?, "checked_at"?, "retry_after_seconds"?, "clock_skew_seconds"?, "key_state"?, "host"?}`, the outcome one of `ok`, `client`, `clock`, `denied`, `egress-host`, `unreachable`, `no-token`, `key`. The endpoint is asked now unless it was asked within 30 seconds: `checked_at` is when it was asked, and `retry_after_seconds` is present when no request was made for this call (the answer is from memory). `clock_skew_seconds` comes only with `clock`, `key_state` (`missing` or `changed`) only with `key`, `host` only with `egress-host` ([Check now](upstreams.md#credential-rows)); `409` for a file entry's name; not an event |

See [Upstreams](upstreams.md).

### Licences

| Route | Who |
| --- | --- |
| `GET tenants/{t}/licenses[?source=]`; `GET …/licenses/{name}[?source=]` | tenant admin |
| `POST tenants/{t}/licenses?source=` (the licence as the body; `If-Match` to replace one) | tenant admin |
| `DELETE …/licenses/{name}?source=`; `POST …/licenses/{name}/private?source=`, `…/public?source=` (`If-Match`) | tenant admin |
| `GET tenants/{t}/license-keys[?source=]`, `GET …/license-keys/{name}[?source=]` | tenant admin: the live licence keys, each with the entries it is live for, any source's (spec 0053 phase 5b-5); without `?source=`, of the entries the tenant has to do with: its own source, the entries its licences name, and the sources its channels take (rules, follows, releases) |
| `GET licenses[?source=&type=]` | server: the [server rows](licensing.md#server-rows), `{"licenses": [...]}`, of one entry with `?source=upstream:<name>` (a removed upstream's `upstream-id:<id>`) |
| `DELETE licenses/{name}?source=`; `POST licenses/{name}/public?source=`, `…/private?source=` (`If-Match`, `*` for any) | server: a server row removed, or made public or private in every tenant that serves it |

A licence is answered as its claims and state (`name`, `entry`, `id`, `issuer`, `holder_id`,
`holder`, `plan`, `versions`, `limits`, `issued_at`, `expires_at`, `grace_until`, `key`, `source`,
`upstream`, `visibility`, `level`, `status`, `etag`), never with the token. A tenant holds a licence per
catalogue entry (spec 0035): `entry` is the licence's entry, by its source (`upstream:<name>`,
`tenant:<tenant>`, or a removed upstream's `upstream-id:<id>`), and `source` how
it arrived (`import` or `upstream`): the query's `?source=` names the entry, the answer's `source`
is how the licence arrived. `level` is `tenant` for the tenant's own row or `server` for a
[server row](licensing.md#server-rows) (spec 0053: relayed from an upstream or brought by a bundle;
`source` `upstream`; every server row is every tenant's to serve); a tenant's list shows an entry's two side by side, its
own first, served while it counts (within its grace, its key not refused and declared by a live build
of the entry), and a read of one entry answers the one it serves, else the first: its own, or the
server row when it has none. A server row's ETag
is `"s<N>"`, the tenant's own `"v<N>"`. A tenant's `DELETE`, `…/public` and `…/private` act on its own
rows only: on an entry where it has no row of its own and the server row is there, or with a server
row's tag in `If-Match`, they answer `403` `forbidden`; an import with a server row's tag makes the tenant's own row (as without
`If-Match`). Every write (the import, `DELETE`, `…/public`, `…/private`)
**requires** `?source=` naming the entry (`upstream:<name>`, `tenant:<tenant>`,
`upstream-id:<id>`), given once: `400` without it or given twice, and `400` naming why for
a malformed form, an unknown source, a removed source, or a DuckDB core or community upstream;
`DELETE` also takes the id form of a removed source
whose entry still holds a licence (`400` when it holds none, `404` for a live entry without one).
On the licence routes a deleted tenant's entry (`tenant:<its name>`) is named only by a tenant that releases a build of it
or holds a licence of it, and answers any other as an unknown name ("… is no source"); an import, a
`…/public` or `…/private` and a keys' read (`GET …/license-keys?source=`) of it go through where the
tenant still releases a build of the name (a renewal, spec 0053 phase 5b-5), and are `400` "… is
removed" elsewhere.
The checks run in that order: the caller, licensing (`409` while it is off, on an import), the
entry, then the licence itself. A read (`GET
…/licenses/{name}`) takes `?source=` optionally: without it, the extension's only licence, and
`409` naming the entries where it has several. A removed upstream is `upstream-id:<id>` in the
licence routes, as everywhere. An import stores the licence in the entry it names; a new one
answers `201` with `Location` (`…/licenses/<name>?source=<entry>`); over the licence stored in that
entry without `If-Match`, `409`. `GET upstreams/{name}/licenses` (a server administrator's)
answers the last relay run, `{"last_run_at", "result": {"counts", "refused", "error"}}`, and the sync
request (`202`) answers the same; `409` for an upstream that relays nothing or is paused, and while
licensing is off (an import too). An import verifies against the live keys of the entry it names,
and a relayed licence against those of its upstream's own entry (spec 0021, 0035: that source's own
builds declaring the key that count: the tenant's own released in a channel of the tenant, its build
in the catalogue alone counting for nothing; an upstream's in the catalogue, not taken back, read
server-wide for a server row); without one it is
refused (`400`, `kid_untrusted`, naming the entry). A licence older (by `iat`) than the one its
entry holds of the same name from the same issuer for the same holder is refused (`400`, "the
licence is refused (older): …"), checked after the key and before the stored licence is compared, so not `409` (spec 0037,
[Licensing](licensing.md#older-licences-are-refused)), recorded as a `license.refused` event; the
relay and bundles refuse it with the rule `older` in their results.
`GET …/license-keys` answers `{"names": [{"name", "keys": [{"kid", "sources": [{"kind":
"tenant"|"upstream", "name", "builds": n}]}]}]}`: exactly what an import's key check would accept
now, per entry (`sources`: the entries the key is live for, `builds` the entry's builds declaring
the key that count: the tenant's own released in a channel of the tenant, an upstream's in the
catalogue); keys the server refuses are
left out. With `?source=`, one entry's keys: `200` with an empty list when it has none, `400` as for
a write (an unknown, removed or malformed source, a DuckDB core or community upstream; a deleted
tenant's entry is read where the tenant still releases a build of it, as an import takes it).
A licence is a
package's (spec 0034): these
routes take `?type=` (`duckdb_extension` by default), an import stores the licence under that type,
and a channel serves only its own type's licences. See [Licensing](licensing.md).

The server's routes name a [server row](licensing.md#server-rows)'s entry as they name an
upstream, `upstream:<name>`, a removed one's `upstream-id:<id>` (spec 0053 phase 5b-5), in
`?source=` and in `entry`, with `upstream` (its name). A write requires `?source=` (`400` without it, or naming no source) and `If-Match`,
the row's `"s<N>"` or `*` (`428` without it, `412` for a stale tag or a tenant row's); `404` for an
entry with no server row of the name. A tenant's token on them is `404`. A server row's changes are
told at the server and in every tenant whose channels serve its entry (`license.remove`, reason
`admin`; `license.change`). A server row is written only by an upstream's relay or a bundle's import: there is
no `POST licenses`. A licence a server administrator writes for a tenant is the tenant's own row,
imported on the tenant's route with the server token. `GET licenses/{name}` is no route
(`405`: `licenses/{name}` is a server row's, removed only).

### Identity, grants and groups

| Route | Who |
| --- | --- |
| `GET, POST tenants/{t}/issuers`; `GET, DELETE …/issuers/{name}` | tenant admin, an auditor (`GET`, spec 0040). An issuer answers its `id` (the one a principal's `created_by` names) and, once set, its console client as `console` (`client_id`, `scopes`, `audience_parameter`, `audience`, `created_at`, `created_by`); its ETag is its id, so `GET …/issuers/{name}` never answers `304` |
| `POST, DELETE …/issuers/{name}/console` | tenant admin: the console's client at that issuer |
| `GET tenants/{t}/grants[?principal=&extension_group=&extension=]`, `POST tenants/{t}/grants` | tenant admin, an auditor (`GET`, spec 0040) |
| `GET tenants/{t}/grants/principals[?prefix=]` | tenant admin |
| `GET, DELETE tenants/{t}/grants/{id}` | tenant admin, an auditor (`GET`) |
| `GET tenants/{t}/extension-groups` | principal (tenant admins and auditors see all, with their grants, and may ask `?extension=`; group administrators theirs) |
| `POST tenants/{t}/extension-groups` | tenant admin |
| `GET tenants/{t}/extension-groups/{g}`, `GET …/{g}/members` | tenant admin, an auditor, the group's administrators |
| `DELETE …/extension-groups/{g}`; `POST …/{g}/description`, `POST …/{g}/members` | tenant admin |

See [Access](access.md).

### Attachments

| Route | Who |
| --- | --- |
| `GET, POST tenants/{t}/extensions/{ext}/attachments` | extension admin, auditor (`GET`: the documents the tenant sees, spec 0053 phase 5b-2: its own source's, an entry's a server administrator made visible to it, an upstream source's own); `POST` (a document of the tenant's own source, never a `report`: a tenant principal's `403` `forbidden`; a body of another source's `400`; a server administrator's token writes as the server, any kind) also the tenant's publisher keys (an SBOM or provenance, any other kind `400`, a `report` too; a key removed while its attachment is in flight fails it, `401`). `GET` takes `body_hash`, `kind` (`sbom`, `vulnerabilities`, `review`, `provenance`, `notes`, `report`), `written_by` (`source` or `server`; `origin` is `400`), and `source` (in [any form](#a-sources-forms), a deleted tenant's as its form reaches it; one that names no source the caller reads answers an empty list, as the catalogue's does), `version`, `head=true` (the chain heads held about a source's version). A document's answer: `{"id", "source", "body_hash", "kind", "media_type", "title", "size", "summary", "written_by", "issued_at", "attached_by" (the tenant's own source's, and the server's writer as `server`), "supersedes", "head", "visibility", "etag"}` |
| `GET, DELETE …/attachments/{id}`; `GET …/attachments/{id}/content` | extension admin, auditor (`GET`); `DELETE` the tenant's own source's documents only (another writer's: `403` `forbidden`; a server administrator any) |
| `POST …/attachments/{id}/readers`, `/administrators` | tenant admin, of the tenant's own source's documents (another writer's: `403`); a server administrator, any |
| `GET tenants/{t}/documents[?cursor=&limit=]` | server, tenant admin, auditor: the entries whose documents the tenant sees beyond its own source's (`source` by [its form](#a-sources-forms)), `{"documents": [{"source", "name", "package_type" (omitted for the default), "set_by", "set_at"}], "next"}` |
| `GET tenants/{t}/documents/{source}/extensions/{ext}[?type=]` | server, tenant admin, auditor: one entry's row, as the list's members (`source` by [its form](#a-sources-forms), whichever form the path named); `404` without one (an unknown source or name answering the same); `400` for a `{source}` in no source's form and for a `?type=` the server does not know |
| `PUT, DELETE tenants/{t}/documents/{source}/extensions/{ext}[?type=]` | server: the tenant sees the entry's documents (`{source}` `tenant:<name>`, `upstream:<name>` or a removed upstream's `upstream-id:<id>`); `PUT` answers the row, `201` new or `200`; `DELETE` `204`, `404` without a row; `documents.set` and `documents.clear` in the tenant, at the server and in the source's tenant (these two naming the tenant) |
| `POST catalogue/{source}/extensions/{ext}/attachments?body_hash=&kind=[&supersedes=&type=]` | server: a document of the server's (`written_by: server`), any kind, a `report` included, about a body of the source's build of `{ext}`; the source as the take-back route names it |
| `GET catalogue/{source}/extensions/{ext}/attachments[?…]`; `GET, DELETE …/attachments/{id}`; `GET …/{id}/content`; `POST …/{id}/readers`, `/administrators` | server: every document of the entry, the server's on a purged build's tombstone too (`build_purged: true`); any document's visibility and removal (moderation) |

See [Attachments](attachments.md).

### Bundles

| Route | Who |
| --- | --- |
| `GET, POST bundle-uploads`; `GET, DELETE bundle-uploads/{id}`; `POST bundle-uploads/{id}/complete` | server |
| `PUT bundle-uploads/{id}/chunks/{n}` (the chunk's bytes, with `Content-Digest: sha-256=:…:`) | server |
| `GET bundle-imports`, `GET bundle-imports/{id}` | server |

Uploads and imports are the server's: an import fills the server's bundle-mode upstreams. An
upload's state, a limit or another chunk for the same number answer `409`; a
chunk whose bytes do not match its `Content-Digest` or its size, `400`; a chunk number past the
last, `404`; a chunk without `Content-Length`, `411`; too many chunks at once, `429` with
`Retry-After`. See
[Uploading a bundle](upstreams.md#uploading-a-bundle).

### Events and statistics

| Route | Who |
| --- | --- |
| `GET event-kinds` | public: the event catalogue |
| `GET tenants/{t}/events[?since=&until=&kind=&actor=&subject=&outcome=&order=&cursor=&limit=]`, `GET …/events/{id}` | auditor; a deleting or deleted tenant: server. `kind` is a comma-separated list of kinds and families (`grant.*`), or of the kinds left out, each after a `!` (`!install,!extension.*`); the answer carries `pruned_through` (the newest time retention removed), and `covered_at` with `order=asc` ([Following the events](observability.md#following-the-events), spec 0040). `actor` is exact; to a reader who is not a server administrator, `actor=server` matches every masked actor and a masked actor's own form is `400`. A channel admin (spec 0041): its channel's events only, naming `subject=channel:<c>` (that subject and those under `channel:<c>/`, never `channel:<c>2`'s) or a longer prefix, without the serving plane's kinds (`install`, `extension.use`; an explicit `kind=install` is `404`), each event without `actor_name` and `client`; `…/events/{id}` of an event it could list; anything else `404` |
| `GET events[...]`, `GET events/{id}` | server: the server's own events |
| `GET tenants/{t}/stats/downloads?from=&to=&channel=&extension=&group=` | principal: everything with `audit`, otherwise what its `admin` or `promote` grants cover; `group` takes `source` too, by the source's [form](#a-sources-forms) |
| `GET tenants/{t}/stats/releases?channel=&extension=` | the same |
| `GET tenants/{t}/stats/usage?from=&to=&channel=&extension=&group=` | the same; usage reports ([Licensing](licensing.md#usage-reports)) |
| `GET stats/downloads?source=&from=&to=&type=&group=` | server, over the API only: downloads across tenants by source ([Downloads by source](observability.md#downloads-by-source)). `source` in any of its [forms](#a-sources-forms), repeated for several (each once; summed unless grouped by `source`), or left out (or empty) for every source, grouped by `source`; one no form resolves is `404`, its detail naming it. `group` takes `day`, `tenant`, `channel` (with its `tenant`), `source`, `extension`, `version`, `platform`, `duckdb_version`; `{from, to, group, rows: [{dimensions…, count, authenticated, installers}]}`. Any other parameter is `400` |

Statistics are of one package type, `?type=` (`duckdb_extension` by default): the rows of that
type's channels. A `?channel=` of another type is `400`. A dimension `group` names twice is read
once. An answer spans at most 366 days; a tenant's read reads at most 100,000 stored rows, the
server's answers at most 100,000 rows once aggregated (`400` `too-many-rows` beyond): the API's
bounds on one answer, not limits on what is stored.

See [Observability](observability.md).

## Logs and events

Each request is one line of kista's JSON log, without header values, query strings or bodies. Each
management write and each refusal of an authenticated caller adds a structured line (actor, route
template, resource ids, status, client). A refused caller (`404` standing for forbidden), a token
that is not accepted, and a `5xx` are also recorded as events (`authz.refused`, `auth.failure`,
`request.failed`).

## Example

```bash
# $TOKEN: a tenant token from one of the tenant's issuers, for the tenant's audience
curl -s -H "Authorization: Bearer $TOKEN" \
  "https://repo.example.com/api/v1/tenants/acme/channels/stable/extensions/httpfs/versions/1.2.0?duckdb_version=v2.0.0&platform=linux_amd64"

# yank a release: read its ETag, then send it back
curl -si -H "Authorization: Bearer $TOKEN" \
  https://repo.example.com/api/v1/tenants/acme/channels/stable/extensions/httpfs/releases/<id> | grep -i etag
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'If-Match: "v3"' \
  https://repo.example.com/api/v1/tenants/acme/channels/stable/extensions/httpfs/releases/<id>/yank
```
