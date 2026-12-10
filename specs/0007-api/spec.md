# Spec 0007: The HTTP API: index and management

- **Status**: implemented (phases 1-3)
- **Changed by** [0042](../0042-channel-retention/spec.md): the retention routes (`tenants/{t}/retention`, `…/channels/{c}/retention` with `/plan`, `/pins` and `/lines`), `POST …/extensions/{ext}/releases/{id}/restore`, the release state `retired` (with `retired_from`, `retired_at`) in the release lists and the index, the problem type `retired` (`409`), and `DELETE …/releases/{id}` purging a retired release too.
- **Changed by** [0037](../0037-distributor-in-a-tenant/spec.md) (PR 2): `GET|PUT|DELETE tenants/{t}/reserved-names[/{name}]` are removed (`404`); the grants routes are a tenant administrator's again, not a distribution admin's; `GET|PUT tenants/{t}/distributor-hold` (a tenant administrator's: the minimum hold for distributors' publishers); the problem type `publisher-taken` (`409`, a distribution admin's new publisher whose name a tenant's own publisher holds); publisher answers gain `effective_hold` for distributors' publishers.
- **Changed by** [0037](../0037-distributor-in-a-tenant/spec.md) (PR 1): the `429`s each have a problem type of their own (`rate-limited`, `upload-slots`, `ingest-busy`, `chunks-busy`, `catalogue-full`, `issuer-busy`) and `too-many-requests` leaves the set; a tenant administrator's write on a distributor's publisher's licence entry is a `404` with the type `distributors-entry` and a detail; a distribution admin reads `GET /api/v1/tenants/{t}` (name, state, expected holder) of an active or suspended tenant.
- **Changed by** [0036](../0036-entry-meta/spec.md) (phase 1): `PUT`, `GET …/catalogue/{source}/extensions/{ext}/meta` and `GET …/icon` with an access rule of their own (any verified caller of the tenant, the service deciding); the catalogue's reads answer `summary`, `icon` and `distributor`; the problem type `stale`; `body()` takes a limit (384 KiB for the metadata, 64 KiB elsewhere).
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: the `reserved-names`, `core-extensions` and `shadows` routes go; a version's `core_extensions` and `force`; `shadows` on a release row.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: the routes `tenants/{t}/holder`, `tenants/{t}/distributor-hold`, `…/publishers/{name}/distributor`, `…/publishers/{name}/license-keys`, `…/upstreams/{name}/usage` and `distributor-stats/downloads` go; the licence routes are a tenant administrator's (no `licenseAdmin`), and the publishers' and catalogue routes no distribution admin's (`GET tenants/{t}` is the tenant administrators', no signed catalogue reads); a withdrawal is a server administrator's, naming `publisher:<name>` (`publisher-id:` goes); the problem types `distributors-entry`, `publisher-taken` and `not-computed`, the answers' `warnings` member, and `license_manager` and `distribution_admin` in `whoami` go.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: the routes `tenants/{t}/attestation-keys` and below, `POST tenants/{t}/feed`, `GET …/feed/documents/{id}`, `tenants/{t}/feeds` and below, and `POST …/attachments/{id}/feedable`, `/unfeedable` go; a document's `issuer`, `valid_until`, `expired`, `feedable`, `withdrawn`, `source_origin`, `key` and `audience`, an index row's `expired`, an upload's `feeds`, an export's `feeds` and an import's `feeds` and `gaps` go; every JSON body is strict (no wire route reads unknown members).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 4d): the removal: the channel's publication route `POST …/channels/{c}/extensions/{ext}/releases` answers `405` (a publication goes into the catalogue), and `POST …/releases/promote`, `…/upstreams/{u}/hold` and `…/publishers/{p}/hold` go; an upstream's `channel` member is refused at its creation (an unknown field), and the members `hold` (an upstream's, a publisher's), `held` and `held_until` (a catalogue entry's), `available_at` (a build's), `early` (the place body: refused), `skips` (a follow's) and a release's publisher statement go; a channel's dismissal in `PUT …/decisions` is `400`; a placement by hand with only revoked builds is the problem type `revoked` (was `held`).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-2): one storage domain and the channels limit: `storage_domain` goes from a tenant's answer and from `POST tenants` (an unknown member: `400`); `tenants/{t}/limits` takes and answers `channels` only (`bytes`, `upstreams` and `publishers` are `400`); a tenant's 101st upstream and 201st publisher are refused `400` by their ceilings, not `429 tenant-limit`.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-3): the publishers become the tenant's keys: `tenants/{t}/publishers` and below go; `tenants/{t}/publisher-keys` and `…/publisher-keys/{id}` (an auditor reads them); a signed request reaches the catalogue publication, the tenant's own entries' metadata and icon, attachments and `whoami`, no release read and no placement; the grants refuse a `publisher:` principal; source labels name the tenant's own source `tenant:<tenant>` (the bare `tenant` refused); a publication's answer loses `publisher_id`.
- **Changed by** [0051](../0051-single-tenant/spec.md) (2026-12-10, PR 2): on a single-tenant server `POST tenants` of any name but the server's tenant's, and `DELETE tenants/{t}` of that tenant, are `409 conflict`; a new tenant or channel named `livez`, `v2`, `auth`, `oauth`, `login` or `assets` is `400`, and a new channel named as a tenant row (single-tenant) or a tenant named as a channel of the short-prefix holder (any server) `409`; the tenant record gains `short_prefix_at`.
- **Date**: 2026-10-08
- **Author**: vgsml, Claude

## Summary

`/api/v1` on kista's https listeners:

- the **index**: which extensions and versions a channel serves to the caller, computed by the same
  resolution as the DuckDB routes, for the hugr node agent, the console and people. It obeys the
  existence rule of specs 0001 and 0006;
- **management**: what `kista admin` does, over HTTP, with Bearer tokens. Tenant administrators act
  through grants; **server administrators** come from config.

Delivery is phased:

1. **The index**, on tenant tokens (spec 0006): channels, extensions, versions, an item lookup,
   `whoami`.
2. **Server identity and tenant-level management**: server issuers and administrators from config;
   the authorizer over principals; tenants, DuckDB versions, audiences, issuer records, grants.
3. **Channel-level management**: channels and their DuckDB versions, keys (activate, retire, the
   re-sign status), releases (state, current, visibility).

Uploading builds is publication (spec 0008). Creating keys in a vault on a tenant's request is key
provisioning (a follow-up): until then only a server administrator registers a key, by its signer
reference. The console's login settings and CORS belong to the console (spec 0015).

## Problem

After spec 0006, kista serves DuckDB, but everything else goes through `kista admin` on the server:

- a hugr node (duckdb-acl spec 093) installs `name VERSION v FROM repo`. Its agent needs to ask "is
  `name@v` installable here, and is it deprecated or yanked now", and "what is current", for its own
  DuckDB version and platform, with the same view its DuckDB secret has;
- a tenant administrator on Enterest, or in an organisation that runs kista as a managed service,
  has no shell on the server;
- the console (spec 0015) needs an API to call with the administrator's own token.

## Design

### Common rules

- Routes are under `/api/v1/` on https listeners only (spec 0006: tokens are never used over http);
  on an http listener `/api/` answers `404`. `serve`'s handler hands `/api/` to the API handler
  before its own path rules (which refuse query strings and bodies); the access log and client
  address are shared.
- **Tokens**: only `Authorization: Bearer`; no cookies, no query-string tokens. On the API an
  `Authorization` header with a token that is not valid answers `401` (unlike the DuckDB routes,
  where it falls back to anonymous): a client learns its token is bad instead of silently seeing
  the public view.
- **Existence**: authorisation comes first, from the path, before the body is read, before
  `If-Match` is compared, before anything else is looked up. A caller without a valid token gets
  `401` for anything not public; a caller with a valid token that may not see or do something gets
  `404`; both with constant bytes. Tenant and channel names are public; the list of tenants is not
  (on Enterest it would enumerate customers).
- **Suspended tenants**: `404` for everyone but server administrators.
- **Deleting and deleted tenants** (spec 0019): every route answers the unknown tenant's `404`, the
  same bytes and headers, to every caller. Server administrators alone still reach
  `GET /api/v1/tenants/{t}`, `DELETE /api/v1/tenants/{t}` and `GET …/{t}/events[/{id}]`.
- **Errors**: `application/problem+json`, `type` `urn:kista:problem:<name>` from a fixed set
  (unauthorized, not-found, method-not-allowed, invalid, conflict, precondition-failed,
  precondition-required, gone, too-large, unsupported-media-type, too-many-requests, unavailable), a
  `title`, and for an allowed caller a `detail` taken from typed public messages, never from
  internal error strings, never naming another resource.
- **Requests**: `GET`, `HEAD`, `POST`, `DELETE` (and `405` with `Allow` from the route's shape);
  bodies `application/json` exactly (`charset=utf-8` allowed; `415` otherwise), one object, at most
  64 KiB (`413`), read only after the decision, with a read deadline; unknown and duplicate JSON
  keys refused (the feed route another kista calls, `POST …/tenants/{t}/feed`, is the one route
  that ignores unknown keys: spec 0046); a request that takes no body (`GET`, `DELETE`, suspend and resume) refuses one. A
  required `If-Match` is one strong ETag or `*` (any version of the existing resource). Spec 0008's
  publication route is the one exception: its body is the extension file, with its own limits.
- **Responses**: `X-Content-Type-Options: nosniff`; management answers `Cache-Control: no-store`.
- **Limits**: a token bucket per client address (IPv6 by /64; spec 0006's trusted proxies),
  checked before token verification, the table bounded; file-only `serve.api_rate` and
  `serve.api_burst` (default 20 a second, burst 40); when the table is full, buckets that have
  refilled are dropped (at most one sweep a second) and a new client waits rather than everyone
  being reset; `429` with `Retry-After`. Calls that make egress requests (issuer add) also run
  one at a time per tenant: a second one meanwhile is `429`. A tenant holds at most 1000 grants (spec 0017: those on extension groups included).
  A store that stays busy (lock timeouts, deadlocks) is `503` with `Retry-After`, never `412`.
- **Logs**: one line per request as in spec 0006, never a header value, query string or body; one
  structured line per write and per authenticated request refused by authorisation: actor, route
  template, resource ids, result, client address. Spec 0010 turns them into audit events.

### The index (phase 1)

```text
GET /api/v1/info
GET /api/v1/tenants/{t}/whoami
GET /api/v1/tenants/{t}/channels
GET /api/v1/tenants/{t}/channels/{c}
GET /api/v1/tenants/{t}/channels/{c}/extensions[?duckdb_version=&platform=&cursor=&limit=]
GET /api/v1/tenants/{t}/channels/{c}/extensions/{name}[?duckdb_version=&platform=]
GET /api/v1/tenants/{t}/channels/{c}/extensions/{name}/versions/{v}?duckdb_version=&platform=
```

**The caller's view** of a channel: public releases, plus those of the extensions it holds `install`
on **in that channel** (a tenant- or channel-wide grant covers every extension). A helper next to
spec 0006's `auth.Allows` returns `(all, names)` for a principal set and a channel, computed per
request from the tenant's cached grants (linear in the grants, no cache of its own). A server
administrator (phase 2) sees everything. Everything below is computed in that view.

**One computation.** A channel's releases with their builds (active, deprecated and yanked), its C
API maxima and keys are read once per (channel, `channels.version`, `release_version`),
independently of any caller, and kept in memory, indexed by (name, platform): only the newest
snapshot of a channel is kept, concurrent requests wait for one build, and a request holding older
counters uses a newer snapshot; the view is applied in memory, so the work does not depend on who
asks or what is private (spec 0006's rule). Then the resolution functions decide, for each of the
channel's DuckDB versions and each platform, which release the **flat** path serves (current) and
which the **versioned** path serves for each extension version. Those functions take a raw candidate
list and apply every rule themselves (state, `seq` order, visibility, which DuckDB versions a build
serves, the highest C API major for `c_struct`, nothing without a serving key; a passthrough channel
has no releases); they move from `internal/serve` and `internal/store`'s query filters to
`internal/release`, and the DuckDB routes use them too (their SQL keeps at most a pre-filter), so
the index cannot disagree with what DuckDB gets.

**Routes:**

- `info` (public): kista's version and API version.
- `whoami` (a valid tenant token): its principals in the tenant (as strings), the grants that match
  them (spec 0017: those on extension groups too), and whether any of them is `admin` (an install
  identity should hold none).
- `channels` (public): name and kind of each channel of the tenant.
- `channels/{c}` (public): kind; the DuckDB versions served with their C API maxima; for a signed
  channel the trusted and active keys' fingerprints and states (`.well-known`, structured).
- `extensions` (one row per extension name in the view): name, visibility (public, private, or
  mixed); with `duckdb_version` and `platform`, the current version there (or none). Ordered by
  name; `limit` up to 500 (default 100); `cursor` is the last name returned, so it never expires and
  says nothing about changes the caller cannot see.
- `extensions/{name}`: the releases of that name in the view, one row per release (an extension
  version on a platform has one row per build: a `cpp` build per DuckDB version, a `c_struct` build
  per C API major), newest first:
  - extension version, platform, ABI, the build's DuckDB version (`cpp`, `c_struct_unstable`) or C
    API version (`c_struct`), visibility, state (`active`, `deprecated`, `yanked`), created at;
  - the body hash (spec 0002's composite hash of the file without its last 256 bytes, as
    `kista ext inspect` prints it) and the serving key's fingerprint;
  - `serves`: for each DuckDB version whose versioned path resolves to this row, the version, its
    relative versioned path, and the flat path when this row is also current there; `current_for`
    lists those versions; a yanked row serves nothing and lists instead, in `would_serve`, the DuckDB
    versions whose versioned path it would serve if nothing were yanked;
  With `duckdb_version` and `platform`, only rows those paths reach (`serves` or `would_serve`). A name the caller cannot see, or
  that does not exist, answers `200` with no rows.
- `…/versions/{v}` (the agent's question): for that DuckDB version and platform, `status` is the state
  of the row the versioned path serves (`available` or `deprecated`); otherwise `yanked` if a yanked
  row in view would have served it; otherwise `missing`, which covers "does not exist" and "not in
  your view" alike. The row and whether it is current come with it, and `yanked` lists the yanked
  rows in view that would have served the path: with two C API majors of one version, yanking the
  higher one leaves the path `available` with the lower build, and a node that installed the higher
  one learns it by its body hash.
- Yanked releases appear to every caller whose view would include the release (public to anyone,
  private to `install` holders): a node with a yanked version installed learns it.
- Every index answer has an ETag over its bytes (`304` on `If-None-Match`), `Vary: Authorization`,
  and `Cache-Control: public, no-cache` for an anonymous public answer, `private, no-cache`
  otherwise.
- `current_for` is computed for the caller's view, like the DuckDB routes (spec 0006): the agent
  should ask with the token its DuckDB secret uses.
- Passthrough channels list no extensions until spec 0009.

### Server administrators and the authorizer (phase 2)

```yaml
auth:                                   # file-only
  server_issuers:                       # an issuer record's fields; required_claims is mandatory
    - name: ops
      url: https://login.microsoftonline.com/<tid>/v2.0
      required_claims: { tid: "<tid>" }
      roles_claim: roles
  server_audiences: [ "<application client id>" ]  # Entra v2 tokens carry the app's client id; default: [ serve.public_url ]
  server_egress_allow: []               # CIDRs only the server issuers' fetcher may reach (never tenants)
  server_admins:                        # principals of the server issuers; issuer: is refused
    - role:ops|kista.admin
    - subject:ops|<object id>
  admin_token_max_age: 1h               # management needs a token issued at most this long ago (default 1h)
```

- **Which identity.** A token whose `aud` contains a server audience is verified against the server
  issuers only; any other token against the tenant's records only. Server audiences are disjoint
  from every tenant audience: none may lie under `public_url` (except `public_url` itself), so no
  tenant created later can have one as its canonical audience; assigned audiences are checked at
  startup (a conflict refuses to start) and at `audience add`. So a token is a server token or a
  tenant token, never both, even with an `aud` array. The DuckDB routes treat a token carrying a
  server audience as no token.
- A server token on `/api/v1/tenants/{t}/whoami` is `404`: its identity is at `/api/v1/whoami`.
- **Routes without a tenant** (`info`, `/api/v1/whoami`, `/api/v1/duckdb-versions`, tenants): a
  token without a server audience is ignored on public ones; on the others it answers `404`, and
  `/api/v1/whoami` answers `400` "not a server token". On tenant routes, a server administrator
  acts with every right and sees everything in the index.
- **Namespaces.** A server issuer's principals carry the issuer id `server:<name>`, which no tenant
  record can have (tenant record ids are UUIDs), so `server_admins` never matches a tenant
  principal, whatever a tenant names its records. Actors are recorded as `server:<issuer>|<sub>` and
  `principal:<tenant>/<issuer record id>|<sub>` (or `client:` and the client id when there is no
  `sub`).
- **Server issuers** are checked at load (name grammar, https URL, algorithms, required claims,
  `server_admins` parsed against them, server audiences set); discovery and JWKS are fetched lazily
  through egress, with a verifier and cache of their own, so tenant issuer churn cannot evict them.
  A server issuer on a private network is reached through `auth.server_egress_allow`, used only by
  the server issuers' fetcher: tenants' issuer records (which tenant administrators add over the API)
  never reach it.
- **Fresh tokens for management.** Every management route, reads included (they show issuers,
  grants, keys and who changed what), needs `iat` within `admin_token_max_age`. A DuckDB secret
  holding a long-lived install token (up to 7 days, spec 0006) is not enough. An install principal
  (a node's identity) should not hold `admin`; `whoami` flags a token whose principals do.
- **Writers are named**: a write needs a `sub` or a client claim to record as the actor.
- A management request with a token that is stale, or (for a write) names nobody, is `401` like
  any other token that is not valid for it; a token that may not use the route at all is `404`
  first.
- Configuration changes (server issuers, administrators) take effect at restart.

**The authorizer** (`internal/authz`):

```go
type Actor struct {
    Kind       ActorKind       // os | principal | server | system
    ID         string          // the recorded actor string
    Tenant     string          // a principal actor's tenant (its token's)
    Principals auth.Principals // a principal actor's
}
type Resource struct{ Tenant, Channel, Extension string }
type Authorizer interface {
    Allow(ctx context.Context, a Actor, verb Verb, r Resource) error
}
```

- `ServerAdmin` (the CLI) allows OS actors everything, as today.
- `Grants` (the API) allows OS actors and server administrators everything (the API makes a server
  actor of an administrator only). Tenant principals, by their grants:
  - `admin` on the tenant: tenant-wide operations (issuers, grants, channels) and everything inside;
  - `admin` on a channel: that channel's DuckDB versions, keys and releases;
  - `admin` on an extension (in one channel or every channel): that extension's releases;
  - `install`: the index rows of its extensions;
  - reading management data (issuers, grants, keys, releases) needs `admin` on that resource; the
    old `read` verb goes.
- **Server-only**, inside the services (so the CLI and the API agree): creating tenants, DuckDB
  versions and their C APIs, audiences, registering a key by signer reference, and `force` on key
  operations.
- **No lock-out by accident** (best effort): a tenant administrator cannot remove the last
  tenant-wide `admin` grant, or an issuer record whose removal would remove it; the check runs inside
  the transaction under the tenant's lock, so two concurrent removals cannot both pass. It counts
  grants, not people who hold them; a server administrator or the CLI recovers.
- `issuer:` grants with `admin` are refused when added (CLI and API), and ignored when evaluated
  (rows added before this spec grant no `admin`).
- **Infrastructure details** (a key's signer reference, a tenant's storage domain) are shown to
  server administrators only, and so is who among them made a record (over the API, or with the CLI
  as an OS user): a tenant administrator sees `created_by: server`.
- An actor's `<sub>` is recorded as `sub:<sub>` when it starts with `client:` or `sub:`, so it
  never reads as a client id. Server issuers' names and URLs are unique in config.

### Management (phases 2 and 3)

**ETags and `If-Match`.** Resources with a `version` column that writes change (tenants, keys,
releases) have `ETag: "v<version>"`, returned by their `GET` and carried in list rows as `etag`;
every write to them needs `If-Match` (`428` without; `412` when stale, weak or another resource's).
A channel's `version` is a cache counter that key and release activity moves, so a channel takes no
`If-Match`: its `GET` is the index's channel detail, and its DuckDB versions are add/remove items.
Issuer records are immutable: their ETag is their id, and deleting one needs it (a record re-added
under the same name is not removed by mistake). Grants, audiences and DuckDB versions are added and
removed, never changed, and take no `If-Match`. Creating is a `POST` to the collection: `201` with
`Location` where the created resource has a `GET` (tenants, channels, issuers, grants, keys, DuckDB
versions; audiences and a channel's DuckDB versions are add/remove items without one), `409` for a
duplicate. Services take an expected version (0 from the CLI) compared inside the transaction.

**Lists** are ordered and paged with an opaque `(sort key, id)` cursor (management lists are
administrator-only, so a cursor may expire without telling anything): releases by
`(created_at, id)`, key events by `(at, id)` through the channel's keys, grants by `(created_at, id)`,
issuers and tenants by name. `limit` is 1..500 (default 100).

**Shapes** (phase 2): a tenant is `name, display_name, state, created_at, etag` (and
`storage_domain` for server administrators); a DuckDB version `name, kind, c_api_maxima`; an issuer
record the fields of spec 0006 with claim paths as arrays of keys and `max_token_lifetime` as a
duration (`24h`), plus `created_at, created_by, etag`; a grant `id, principal, verbs, channel,
extension, created_at, created_by`. Audience changes answer the tenant's audiences. Deletions
answer `204` unless a shape below says otherwise. Management answers carry `Cache-Control:
no-store`.

**Deleting a tenant** (spec 0019). A tenant also has `suspended_at`, and its `state` may be
`deleting` or `deleted`. Server administrators also see `deletable_at` (a suspended tenant) and,
on the tenant's `GET` and `DELETE`, `deletion` (`started_at, started_by, passes, table,
deleted_rows, last_error, next_attempt_at, finished_at, keys`). `GET /api/v1/tenants?state=a,b`
filters the list (`400` for another value); without it every state but `deleted` is listed.
`DELETE /api/v1/tenants/{t}` needs `If-Match` with the tenant's ETag (`*` answers `428`), answers
`202` with the record, and `409` when the tenant is not suspended, suspended for less than
`tenants.min_suspended`, suspended by an older binary, or already deleting or deleted.

Phase 2:

| Route | Who |
| --- | --- |
| `GET /api/v1/whoami` | a server token |
| `GET, POST /api/v1/tenants`; `GET /api/v1/tenants/{t}`; `POST …/{t}/suspend`, `/resume` | server (a tenant administrator may `GET` its own tenant) |
| `DELETE /api/v1/tenants/{t}` (spec 0019) | server |
| `GET /api/v1/duckdb-versions`, `…/{v}` | public |
| `POST /api/v1/duckdb-versions`; `POST …/{v}/c-apis` | server |
| `GET /api/v1/tenants/{t}/audiences` | tenant admin |
| `POST …/audiences {audience}`; `POST …/audiences/remove {audience}` | server |
| `GET, POST /api/v1/tenants/{t}/issuers`; `GET, DELETE …/issuers/{name}` | tenant admin |
| `GET, POST /api/v1/tenants/{t}/grants[?principal=]`; `GET, DELETE …/grants/{id}` | tenant admin (spec 0017 adds `extension_group`, `?extension_group=` and `?extension=`) |

Phase 3 (every id is looked up with the tenant and channel from the path; release routes carry the
extension name, so an extension administrator's right is decided from the path too):

| Route | Who |
| --- | --- |
| `POST /api/v1/tenants/{t}/channels` | tenant admin |
| `GET, POST …/channels/{c}/duckdb-versions`; `DELETE …/duckdb-versions/{v}` | channel admin |
| `GET …/channels/{c}/keys` | channel admin: keys, the serving key, the active key, releases still unsigned by the active key, the last time a re-signer held the channel's lease |
| `GET …/keys/events[?cursor=]` | channel admin |
| `GET …/keys/{id}` | channel admin |
| `POST …/keys {signer_ref, active}` | server |
| `POST …/keys/{id}/activate`, `/retire` (`force` for server administrators only) | channel admin |
| `GET …/channels/{c}/releases[?state=&cursor=]` | channel admin |
| `GET …/extensions/{name}/releases[/{id}]` | extension admin, or its publishers (spec 0008) |
| `POST …/extensions/{name}/releases/{id}/yank`, `/deprecate`, `/activate`, `/current`, `/public`, `/private` | extension admin |
| `DELETE …/extensions/{name}/releases/{id}` (a yanked release, for good: spec 0016) | extension admin |

There is no re-sign endpoint: replicas with `serve.resign` re-sign on their own (spec 0006); the key
view shows whether one is working and how much is left. A re-signer giving up its lease now leaves
the lease row expired rather than deleted, so the view can say when one last held the channel.

**Shapes** (phase 3): a key is `id, fingerprint, state, trusted_since, state_changed_at,
state_changed_by, created_at, created_by, etag` (and `signer_ref` for server administrators); the
key view is `keys`, `serving_key`, `active_key`, `unsigned_by_active` (non-yanked releases without
the active key's signature) and `resigner: {working, last_held_at}` (and `holder`, a host name, for
server administrators); a key event is `id, key_id, from, to, actor, forced, at`; a release is
`id, name, version, platform, slot, abi, build_duckdb_version | build_c_api, state, visibility, seq
(0: never current), body_hash, created_at, created_by, state_changed_at, state_changed_by, etag`,
and spec 0008's `origin`, `provenance` and `shadows` (its publishers see it without `created_by`,
`state_changed_by` and the provenance's actor).
The key view leaves out what a channel lacks (no active key: no `active_key` or
`unsigned_by_active`; a re-signer never ran: no `resigner`). A created channel answers `name, kind`.
Release lists run oldest first, so a cursor survives new releases; `?state=` filters. `force` is a
query parameter (`?force=true`) of activate and retire; a tenant principal asking for it gets `404`
like any other server-only operation, decided before `If-Match` is read. A release change answers the release; a channel's
DuckDB versions answer the channel's list (adding an unknown version is `400`, removing one the
channel does not serve `404`). A release id under another extension's path is `404`, whoever
asks: the path's extension decides the right and must be the release's.

Errors map from typed service errors: a stale expected version is `412`; a refused state change
(spec 0003/0006 rules), a duplicate, or the lock-out rule is `409`; an invalid value, a reference in
the body to something that does not exist (a grant's issuer or channel, an audience to remove), or
an issuer whose discovery document or JWKS cannot be fetched at add is `400`; a path resource the
caller may not see, or that does not exist, is `404`.

### Package layout

```text
internal/api      /api/v1: routing, problems, limits, the index (phase 1), management (phases 2-3)
internal/release  + the resolution functions the DuckDB routes and the index share
internal/auth     + server issuers and principals, the install scope helper, a shared tenant-auth cache
internal/authz    Actor with principals, Resource, the Grants authorizer (phase 2)
internal/serve    hands /api/ to the API handler on https listeners; server tokens are no token
internal/config   + auth.server_issuers, server_audiences, server_egress_allow, server_admins,
                  admin_token_max_age, serve.api_rate and serve.api_burst
internal/app      + server identity (its own verifier and egress), the startup audience check,
                  the services with the API's authorizer
internal/tenants  + server-only checks, lock-out, expected versions (keys: signer references and
internal/keys       force are server-only)
```

## Security

- **Identity**: tokens only over https; server and tenant tokens separated by audience, with
  disjoint audiences enforced; server principals in a namespace tenant records cannot reach; server
  issuers must have required claims; writes need fresh tokens.
- **Escalation**: a tenant administrator's grants stay inside its tenant; tenants, DuckDB versions,
  audiences, signer references and `force` are server-only and checked in the services; extension
  administrators are scoped by the path; ids are looked up within the path's tenant and channel;
  the server issuers' private network is not reachable by tenants' issuer records.
- **No existence leaks**: authorisation first; constant `401` and `404`; the index computes only the
  caller's view, its cursors are names in that view and never expire, its ETags are over the bytes
  it answers; `missing` is the same for "absent" and "not yours".
- **No CSRF surface**: Bearer tokens only, no cookies (CORS comes with the console, spec 0015).
- **DoS**: rate limit before verification, body caps and read deadlines, pagination limits,
  per-tenant serialisation of egress-backed calls.

## Testing

- **Index**: rows per view (anonymous, `install` on one extension in one channel and not another,
  channel-wide, tenant-wide, server administrator), with `serves` and `current_for` checked against
  real `HEAD` answers of the DuckDB routes for every (DuckDB version, platform, name, version) of the
  channel, including two C API majors of one version in different states and a newer private
  release;
  yanked rows per view; the item lookup's four statuses; pagination by name across changes (no
  expiry); `304`; anonymous and invalid-token answers.
- **Authorizer** (phase 2-3): every route × caller (anonymous, tenant token without grants, with
  `install`, extension admin, channel admin, tenant admin, server admin, another tenant's admin, a
  stale token for writes), with `401` and `404` bytes and headers compared; a tenant record named
  like a server issuer; an `aud` array mixing a server and a tenant audience; ids from another
  tenant or channel; an extension administrator probing another extension's release ids.
- **Management**: each write's rules surfacing as `409`/`400`; `If-Match` (`428`, `412`); `force`
  refused for tenant administrators; the lock-out rules; server audiences disjoint at startup and at
  `audience add`.
- **HTTP**: problem bodies, `405`, `413`, `415`, unknown and duplicate keys, `429` before
  verification.
- **e2e**: with the token its DuckDB secret uses, the agent asks `…/versions/{v}` for the pinned
  DuckDB and platform, gets `available`, and `INSTALL x FROM r VERSION '{v}'` succeeds; after a
  yank it gets `yanked`; a second extension version and a C API build exercise `current_for`.

## Alternatives considered

- **Server administrators as a special tenant.** Tenant records could then reach server rights by
  naming.
- **Trying tenant records, then server issuers.** Two verifications per request, misleading logs,
  and an `aud` array could satisfy both.
- **Cursors bound to change counters.** They expire on changes the caller cannot see, which tells it
  they happened.
- **One row per release as "extensions"**: it duplicates the release listing and answers the agent's
  question poorly; rows per name and per version do both.
- **Accept signer references from tenant administrators.** It lets a tenant point kista at any key
  kista's identity can use (spec 0003).
- **A re-sign endpoint.** The re-signer already runs where sign permission is; an endpoint would
  run signing on replicas without it.

## Follow-ups

- Key provisioning on a tenant's request (spec 0004's "tenant key provisioning").
- Spec 0008: publication over this API (implemented there: `publish` and `promote` are never implied
  by `admin`; the publication route is the API's one raw-body route; an extension's release reads
  are open to its publishers).
- Spec 0010: the `audit` verb, events and their routes.
- Spec 0015: the console, its login settings (client ids, scopes per issuer) and CORS.
