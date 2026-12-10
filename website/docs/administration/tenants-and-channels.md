---
title: Tenants and channels
---

# Tenants and channels

A **tenant** is an organisation's space: its channels, its issuers and grants.
A **channel** is one DuckDB repository inside a tenant, served at
`https://<host>/<tenant>/<channel>`, and on a single-tenant server also at
`https://<host>/<channel>` ([One tenant or several](#one-tenant-or-several)). This page sets them up with `kista admin`; the same steps exist
in the [HTTP API](../api.md) and the [console](../console.md) where noted. The model is in
[Concepts](../concepts.md); the design is in
[spec 0003](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0003-store-tenants-keys/spec.md)
and [spec 0006](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0006-serve/spec.md).

In the examples, `ka` stands for `kista admin -config /etc/kista/kista.yaml`.

## Names

Tenant and channel names are URL path segments: `[a-z0-9][a-z0-9-]{0,62}`. These names are
reserved: `api`, `admin`, `healthz`, `readyz`, `metrics`, `static`, `ui`. A name never changes and
is never reused, not even after its tenant is [deleted](#deleting-a-tenant); there is no deletion of
channels yet. Names are public: anyone can learn that a
tenant or channel exists; the list of tenants is not public.

More rules apply where a tenant or a channel is made, never to one that exists:

- `livez`, `v2`, `auth`, `oauth`, `login` and `assets` are refused for a new tenant or channel:
  a later release may give them a route at the server's root. A tenant or channel made before
  with such a name keeps being served.
- On a single-tenant server no channel is made with a tenant's name, a deleted tenant's included:
  its short address would be that tenant's long one. A channel made before with such a name is
  served at its long address alone (`kista serve` logs each at start).
- On any server no tenant is made with the name of a channel of the tenant that holds the host's
  short prefixes ([One tenant or several](#one-tenant-or-several)): that channel's short address
  is its own for good.

## One tenant or several

A server is single-tenant unless its configuration says `serve.multi_tenant: true`
([The server's flavour](../configuration.md#the-servers-flavour)). A single-tenant server has one
tenant, `main` unless `serve.default_tenant` names another, made on a fresh store by `kista admin
migrate` or the first start; `tenant create` makes no other, and `tenant delete` refuses it while
it is the default. The tenant is marked as the holder of the host's short prefixes where it is
made, or at the server's first start (`tenant show`'s `short prefixes`), for good. Its channels answer at `https://<host>/<channel>` and at
`https://<host>/<tenant>/<channel>`, the same answers. A multi-tenant server has the long form
only.

| From | To | What it costs |
| --- | --- | --- |
| multi-tenant, one tenant `acme` | single-tenant | Replace `multi_tenant: true` with `default_tenant: acme`. Nothing breaks: the long addresses stay and the short ones start; hand those out once every replica has restarted. A channel named `acme`, or as a deleted tenant, keeps its long address only |
| multi-tenant, several tenants | single-tenant | Suspend and delete the others; the server starts once they are being deleted |
| single-tenant | multi-tenant | Set `multi_tenant: true` and drop `default_tenant`. **The short addresses stop**: clients that registered one register the long one and reinstall, and a DuckDB secret scoped to a short prefix is made again (one scoped to the host survives); a downstream kista's upstream rows and credentials naming a short prefix are made again |
| single-tenant | another tenant beside, the short form kept | Not in this release: switch to multi-tenant, or run a second kista |
| single-tenant `main` | single-tenant under another name | Never: tenants are not renamed, and the host's short prefixes stay with their first tenant |
| single-tenant | its tenant deleted | Refused while it is the default |

Upgrading a server that already holds tenants is in [Upgrading](upgrading.md).

## DuckDB versions

A channel serves an explicit list of DuckDB versions, chosen from the server-wide list. Register
each version once, with the highest C API version it accepts for each C API major:

```bash
ka version add v2.0.0 -kind release -c-api v1.5.6 -c-api v2.0.0
ka version add eb0d9df48e -kind dev
ka version c-api eb0d9df48e -c-api v2.0.0      # add a major later; an existing one never changes
ka version list
```

- A version name is a release tag, `v<major>.<minor>.<patch>` with an optional lowercase suffix
  such as `-rc1`, or a 10-character lowercase hex source id. Use `-kind release` for tags and
  `-kind dev` for source ids (kista checks the form of the name, not that it matches the kind).
- C API maxima are facts about the engine. They decide which `c_struct` builds a version serves.
  A version without them serves no `c_struct` build.
- A version is its name, its kind and its C API maxima, nothing else: it names no extension.

### A new DuckDB version

1. `version add <tag>` with its C API maxima.
2. `channel versions <tenant>/<channel> -add <tag>` for each channel that serves it.
3. Mirror or publish the version's builds.

Only server administrators add versions (CLI, `POST /api/v1/duckdb-versions`, or the console's
server view).

## Creating a tenant

```bash
ka tenant create acme -display-name "Acme Corp"
ka tenant list
```

`tenant create` prints the new tenant's id. Only server administrators create tenants. On a
single-tenant server the one tenant is the server's (`main` by default), made for you on a fresh
store; `tenant create` makes no other ([One tenant or several](#one-tenant-or-several)), and the
example's `acme` is a multi-tenant server's.

Every tenant's bodies live in the one storage domain, `default` ([Storage](../storage.md)); a
tenant has no domain of its own.

### Limits

A server administrator limits how many channels a tenant's administrators can make (spec 0038): the
limit `channels`, a number up to its ceiling (1000), `0` (none at all) or `unlimited` (the ceiling).
It is a tenant's one limit. Nothing bounds the bytes of a tenant's placed builds:
[`catalogue.max_bytes`](../configuration.md#catalogue) bounds each source's backlog only (the
stored bodies of its builds no release holds, and its entries' icons; spec 0053 phase 5b-1). A tenant's publisher keys are bounded
by their [ceiling](../configuration.md#limitsceilings) alone, the same for every tenant; upstreams
are the server's, bounded by `limits.ceilings.upstreams` on the server.

```bash
ka tenant limits acme                  # what is set, in force and used
ka tenant limits acme -channels 20     # set it
ka tenant limits acme -channels default # the configuration's limits: again
```

Over the API, `GET /api/v1/tenants/{t}/limits` (the tenant's administrators and server
administrators) answers the limit's `set` (a number, `"unlimited"` or `"default"`), `limit` (the
value in force) and `used`; `PUT` (server administrators only) takes it, and `POST /api/v1/tenants`
takes it as `limits` at creation. Each change is a `tenant.limits` event in the tenant's audit, with
the value before and after; the limit given at creation is one in the server's events, beside
`tenant.create`.

- **Who is checked.** The tenant's administrators and a server administrator's call; the bootstrap
  is counted but never refused. A server administrator who needs more raises the limit.
- **A refusal** is `429` with the problem type `tenant-limit` and a `limit` member naming the limit,
  without `Retry-After`: it clears as the tenant frees room or its limit is raised. kista's clients
  never retry it.
- **The console's Limits page** shows the tenant's administrators what is set, what applies and
  what is used, read only.
- **Lowering a limit removes nothing.** A tenant over its limit still reads, serves, places and
  removes; only a new channel is refused until it is back under the limit.
- **The configuration's [`limits:`](../configuration.md#limits)** is the default of a tenant
  without a value of its own: a backstop, not a plan. A hosted service sets every tenant's value.

### Suspending a tenant

```bash
ka tenant suspend acme
ka tenant resume acme
```

A suspended tenant is served nothing: DuckDB routes answer `404`, and its API answers `404` to
everyone but server administrators. Nothing is deleted.

Suspending records when it happened (`suspended_at`), and resuming clears it. Suspending is also
the first step of deleting a tenant.

### Deleting a tenant

Deleting a tenant removes its channels, keys, releases, grants, issuers, publisher keys, licences,
its visibility of other sources' documents and download statistics, and cannot be undone. The catalogue is the server's: what the
tenant published that the catalogue keeps stays (below). It takes two steps:

1. **Suspend** the tenant (above). This can be undone.
2. **Delete** it, once it has been suspended for at least `tenants.min_suspended` (default `168h`,
   at least `tenants.min_suspended_floor`, `24h` by default, outside `profile: dev`; see
   [Configuration](../configuration.md#tenants)). The minimum suspension is the window for
   changing one's mind.

```bash
ka tenant suspend acme
ka tenant show acme                    # "deletable from" says when the delete is accepted
ka tenant delete acme -confirm acme    # the name twice, so a pasted command cannot hit another tenant
```

- Only a server administrator deletes a tenant: with `kista admin`, with
  `DELETE /api/v1/tenants/{t}` ([HTTP API](../api.md#deleting-a-tenant)), or with **Delete…** in the
  console's server view. A tenant administrator cannot delete its own tenant.
- The delete is refused for an active tenant, for one suspended for less than the minimum (the
  answer says when it may be deleted), for one already being deleted, for one suspended by a
  kista older than this feature (resume it and suspend it again), and for a single-tenant server's
  tenant while it is the default.
- `tenant delete` prints the **keys to retire**: the tenant's channel keys (a record of a deletion
  started before spec 0053 phase 5b-4 lists its client keys too), with their fingerprints and signer references. kista only signed with them; disable or destroy
  them in their key sources (Vault, Key Vault, a key file). It also warns when `gc.interval` is `0`,
  since the tenant's bodies then stay in storage until `ka blob gc -apply` runs.

From the moment of the delete the tenant is **closed**: DuckDB routes and every API route answer
`404` exactly as for a tenant that never existed, every change is refused, and its re-signing
stops. Its **source** (the tenant's own, `tenant:<tenant>`) is removed at that moment: nothing
arrives from it any more; the upstreams are the server's and keep running for the other tenants; a publication or a fetch in flight
gets the closed tenant's answer. Other tenants' follows of its own source, and their decisions of
it, go then too (spec 0053 phase 5b-5), each follower told with a `follow.clear` event ("its tenant
was deleted") and the channels that followed it or whose rules name it read again; the versions
their channels took stay, and so do its licence keys there: a licence another tenant imported for
one keeps working, and is renewed where that tenant still releases a build of it
([Licensing](../licensing.md#a-deleted-tenants-keys)). Elsewhere its name answers as an unknown one
("… is no source"). Only server administrators still read its record
(`GET /api/v1/tenants/{t}`, `ka tenant show`) and its events (`ka events list acme`). Its state
shows as `deleting`.

**The reaper.** Two hours after the delete (the settle period, so publications and fetches that
started before it are done), `kista serve` removes the tenant's rows in small batches in the
background, one replica at a time. The catalogue is the server's, not the tenant's: the reaper
removes the tenant's channels and their releases, never a build, its licence keys, an entry's
metadata, a source's row, an upstream or a bundle's upload or import. A pass that fails or is interrupted is resumed later (after 1
minute, doubling up to 1 hour). When nothing is left it writes the **tombstone**: the tenant's row
stays with its id, name and dates, its display name is cleared, and its state shows
as `deleted`. A replica reaps only while the database's schema is exactly its own version.

```bash
ka tenant show acme                    # the deletion's progress, last error and keys to retire
ka tenant list -state deleting,deleted # by default, list shows every state but deleted
ka tenant reap acme                    # reap here and now, after the settle period
ka tenant reap acme -force             # skip the settle period: only when nothing else runs
```

`tenant reap` runs the reaper in the command and returns when the tombstone is written. `-force` is
for a server where no `kista serve` and no other command is running, such as a SQLite store stopped
for maintenance.

#### What is kept, and for how long

| What | Where | How long |
| --- | --- | --- |
| The tombstone: id, name, created, suspended, deleting and deleted times | `tenants` | forever: the name is never reused |
| The deletion record: who started it, the former channel ids, the keys to retire (kind, id, fingerprint, signer reference) | `tenant_deletions` | forever; server administrators only |
| Assigned audiences | `tenant_audiences` | forever: another tenant cannot take them and accept tokens minted for this one |
| Key fingerprints | `key_fingerprints` | forever: a key that signed for this tenant never signs for another |
| The tenant's events (actor names, reduced client addresses) | `events`, and every configured sink | `events.retention` in the database (sinks keep them as long as they keep anything) |
| The tenant's own source | `sources` | forever, marked removed since the delete |
| What its own source published: every build of it, taken back or not, released or not, with their bodies and licence keys; its take-backs; its entries' metadata and icons; the documents about its builds (spec 0053 phase 5b-2), the server's too; the identifiers they record (`created_by`, `provenance`, `set_by`, a document's `attached_by`, a take-back's `taken_by` and reason) | `builds`, `build_license_keys`, `taken_back`, `entry_meta`, `attachments`, blob storage | kept: they are the catalogue's, not the tenant's; another tenant's channel that took one keeps its release (spec 0053 phase 5b-5), its licence keys counting there as before, and nothing more arrives from the source (other tenants' follows of it go when the deletion starts). A server administrator reads its entries' metadata and documents on the server's routes by `tenant:<name>`, purges a build (`DELETE /api/v1/catalogue/builds/{id}`, `kista admin catalogue purge <build-id>`, the console's **Purge…** on its entry's page: its body goes, its row stays a tombstone) and takes back its versions; on a tenant's routes its entries are read while a build of it is in the catalogue |
| Bodies | blob storage | a kept build's body stays; another is collected on a collector pass at least `gc.grace` after its last build is gone, and its stream a grace later. With `gc.interval: 0`, nothing goes until `kista admin blob gc -apply` runs. |
| Objects in versioned or object-locked buckets | the bucket | as the bucket's own policy says |
| Key material | the key sources (Vault, Key Vault, a key file) | until the operator retires it; kista only signs with it |
| Backups | the operator's database and blob backups | their own retention |
| Logs and traces naming `kista.tenant.name` | the telemetry backend | its own retention |

No withdrawals are issued for documents the tenant offered to subscribers. Restoring a database
backup taken before a deletion brings the tenant back: see
[Backup and restore](backup-restore.md#a-backup-from-before-a-tenant-deletion). The design is in
[spec 0019](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0019-tenant-deletion/spec.md).

## Creating a channel

```bash
ka channel create acme/prod -kind signed
ka channel versions acme/prod -add v2.0.0 -add eb0d9df48e
ka channel list acme
```

`channel versions` without flags prints the channel's versions. Removing a version
(`-remove v2.0.0`) stops serving every build under it in that channel.

A tenant administrator may create channels and change their DuckDB versions over the API
(`POST /api/v1/tenants/{t}/channels`) or in the console. Keys are registered by a server
administrator only (see below).

A channel serves one **package type**, set when it is created and never changed:
`duckdb_extension` by default, the only type there is today (`-type` in the CLI, `"package_type"`
in the API; a passthrough channel's is always `duckdb_extension`). Builds are placed and
followed into a channel of their own type only (another is `409`), and on a channel's routes a
`?type=` other than the channel's is `400`. The channel lists show a channel's type only when it is
not the default. See [Concepts](../concepts.md#packages-and-package-types).

A signed channel may have a **hold**, its delay (`ka channel hold acme/prod 1d`, its
administrators'; `0` for none): an automatic placement into it waits until an entry's arrival plus
the delay, and it asks no lazy mirror. It is the one delay (spec 0053): a source has no hold, and a
placement by hand never waits. See [Holds](../upstreams.md#holds).

### The channels' order

A tenant may record the order in which a version moves through its channels, as a pipeline:
`nightly → staging → prod`. Each signed channel may name its **next** channel, of the same tenant
and package type; the order is a strict chain:

- a channel is the next of at most one channel (two channels never share a next), and never its
  own;
- following `next` from any channel never comes back to it (no cycle);
- a passthrough channel takes no place in it;
- a tenant may hold several chains (each starts at a channel with a next and no previous one).

```bash
ka channel order acme nightly staging prod    # sets that chain: the whole order of the type
ka channel order acme                          # prints it, a chain per line: nightly -> staging -> prod
ka channel order acme -clear                   # clears it
```

`-type` names another package type's order (the default type without it). Over the API, `GET
/api/v1/tenants/{t}/channel-order[?type=]` reads it and `PUT` replaces it whole (see the
[API](../api.md#the-channels-order)).

The [console](../console.md#screens) draws the order as a pipeline, puts the catalogue's columns in
its sequence, and offers **Promote…** from the previous stage. kista reads it in one place (spec
0053): a holder of `promote` on a name who does not administer the channel places by hand
(`release place`, or the console's **Promote…**) only a version live (active or deprecated) in the
channel's previous channel, whose rule there names the same source; without a previous channel it
places nothing (`404`). A channel's administrator who holds `promote` places any available version,
in any order. Holds and serving read no order. Only the tenant's administrators set it (it spans channels); its
auditors and the administrators of its channels of that type read it. The public channel lists do
not show it.

### Channel kinds

| | `signed` | `passthrough` |
| --- | --- | --- |
| Serves | `body ‖ channel signature` | `body ‖ DuckDB's core signature`, byte-identical to `extensions.duckdb.org` |
| Keys and `.well-known` | yes; DuckDB pins the keys at `CREATE EXTENSION REPOSITORY` | none; `.well-known` answers `404` |
| Fed by | rules, follows and placements by hand from the catalogue, which publications and upstreams of any kind fill | its one follow: one `duckdb-core` upstream |
| Private releases and grants | yes | no: every release is public, tokens are never looked at |
| DuckDB clients | `INSTALL x FROM <repo>`, `LOAD x FROM <repo>` | `custom_extension_repository` and `autoinstall_extension_repository`, so DuckDB can autoload core extensions |

A channel's kind never changes. Use separate channels, with separate keys, for builds of different
trust: a `staging` channel signs whatever the tenant's keys publish, so its key must not be trusted
where `prod` is.

**Passthrough channels** exist for autoloading. DuckDB treats those URLs as core-typed and checks
them against its built-in core keys only, so only core extensions work there. A passthrough channel
is at most one follow, of a `duckdb-core` upstream (spec 0053): the public upstream, an eager
mirror or a bundle-mode upstream, named at its creation (`channel create <tenant>/<channel> -kind
passthrough -upstream <name>`, or `"upstream"` in `POST …/channels`; spec 0053 phase 4c), or by
the bootstrap's channel `upstream:` (the section's upstream or one the server has), is its follow,
and it has no delay. Another follow, removing its follow, or a rule naming another source are
refused. The upstream is the server's: a server administrator's change that leaves it unfit
(private, lazy) proceeds, the channel keeps its follow and serves and takes nothing until the
upstream fits again, when the placement pass places what arrived meanwhile with the upstream's visibility then (the events `follow.unfit` and
`follow.fit` in the tenant say so); removing the upstream proceeds, and the channel then follows
nothing and serves nothing (`follow.clear`). A passthrough channel with no follow (none chosen at its creation, or its upstream
removed) follows a fit `duckdb-core` upstream (`channel follow <tenant>/<channel> upstream:<name>`,
`PUT …/follows/{source}` or its Sources tab; a tenant administrator's: spec 0053 phase 4c). A rule
naming the removed upstream counts as none: the follow takes each name once its new upstream brings
a build of it, and the channel serves nothing of the name until then. It serves every name its upstream brought,
whatever the tenant's signed channels hold: the tenant's own `httpfs` in a signed channel is
installed by `INSTALL httpfs FROM <that channel>`, and autoloading takes DuckDB's from the
passthrough channel. See [Upstreams](../upstreams.md).

### Retention

Without retention a channel keeps every release it ever made. A **retention rule** keeps the
newest N versions of each name per DuckDB version the channel serves (a **line**), and the
retention pass **retires** the others: a retired release is served nowhere, and an extension
administrator can **restore** it until it is purged (the grace ends, unless a pin keeps it or
purging is off; a restore holds until the next pass unless the rule or a pin keeps it): the pass
purges it as an [administrator's purge](../storage.md) does (its slot stays taken). kista has **no retention by
default**.

```bash
ka tenant retention acme -keep 3 -grace 720h        # the tenant's default, for its signed channels
ka channel retention acme/prod -keep 10             # prod's own keep, the tenant's grace
ka channel retention acme/nightly -keep none        # no retention in nightly, whatever the default
ka channel retention acme/prod -keep default        # the tenant's again; prints the rule in force
ka channel retention-plan acme/prod                 # what the next pass would retire and purge
ka channel pin acme/prod tresor 1.4.2 -duckdb-version v1.5.2 -reason "LTS nodes run it"
ka channel unpin acme/prod <pin-id>
ka channel retire-line acme/prod v1.5.2             # what only that DuckDB version keeps
ka retention run acme/prod -apply                   # the pass now (a dry run without -apply)
ka release restore acme/prod <release-id>
```

- **What is kept** in each line: its **current** versions (what the plain path serves on each
  platform, to callers who see private releases and to those who see public ones only, and each
  other source's current, so a switch of the name's source finds it), its **newest N** versions,
  ordered by when a version first arrived in the line (not by version number; a version's
  platforms count once), and the versions **pinned** for it. `keep: N` counts the current versions
  among the N. A release is retired only when no line it serves keeps it: a C API build serving
  `v1.5.2` and `v2.0.0` stays while either line keeps its version. Yanked releases, taken-back
  builds' releases and releases serving no DuckDB version of the channel are not counted and never
  touched by the pass.
- **The rule's fields** are in force each on its own: a channel may set `keep` and take the tenant's
  `grace`. A field with no value anywhere means no rule: the pass retires and purges nothing there.
  The grace is at most `limits.ceilings.retention_grace` (default `2160h`), checked where it changes;
  a lowered ceiling caps a stored grace. A passthrough channel takes no rule, pin or line act.
- **Pins** keep a version in one DuckDB version, or in every one, whatever the rule: an active one
  from retirement, a retired one from the pass's purge (not from an administrator's; a pin does not
  restore it). A purge of a version's
  last release in a pinned line removes the pin (a DuckDB version the channel no longer serves
  counts by its own C API maxima). A **restore** holds only until the next pass: one the rule still
  does not keep is retired again then unless a pin keeps it, so pin what must stay. Pinning is a
  channel administrator's act: an extension administrator can restore a release but not pin it.
- **The pass** runs every `retention.interval` (default `24h`, `0` for none) over the signed
  channels of active tenants, one replica at a time per channel. Each retirement and purge is its
  own short transaction, re-checked under the channel's lock: a release made current, pinned or
  restored meanwhile is left. Purging waits for `gc.interval` to be set (as an administrator's
  purge does).
- **Retiring a line** (`retire-line`, or the console's "Retire the line…") retires every active or
  deprecated release serving that DuckDB version that no other line keeps, current and pinned
  versions included, and removes the line's pins. The version need not be served by the channel any
  more: a C API build is matched by the version's own C API maxima.
- **What a node sees.** A retired version installs from no path (the channel's missing answer, the
  same bytes as for a version that never existed); the index answers its status `retired`. After the
  grace, a purged version is gone from the index, as after a yank. A node that must keep finding a
  fixed version needs a pin; the rule ignores downloads.
- **Pushing versions out.** Whoever publishes a name into a channel with an `auto` rule can push older
  versions out of the newest N by publishing new ones. The current versions are never retired, pins
  keep what nodes need, the grace leaves time to restore, and each retirement writes
  `release.retire` (see [Observability](../observability.md)).

## Binding keys to a signed channel

A signed channel needs an active key before anything can be released into it. A key belongs to
exactly one channel, and a fingerprint exists once on the server.

```bash
ka key check -signer prod:ext-acme-prod/0f1e...      # optional: open, check and probe the key
ka key add acme/prod -signer prod:ext-acme-prod/0f1e... -active
ka wellknown acme/prod
```

- `-signer` is a signer reference into a configured key source (`<source>:<key>`), or
  `file:<name>` for a key file in `signers.file_dir` (only with `profile: dev` or
  `signers.allow_file: true`). See [Signing keys](../signing-keys.md).
- `key add` opens the key, checks it is RSA-2048 with `e = 65537`, and verifies a probe signature.
  It prints the key id and fingerprint.
- `-active` works only for a channel that has **never** had a key: no client trusts the channel yet.
  Every later key starts `trusted` and is activated through rotation (see
  [Key rotation](key-rotation.md)).
- A channel holds at most 16 keys that are not retired by default (`limits.ceilings.signing_keys`), and its `.well-known` must fit in 64 KiB.
- A passthrough channel takes no keys.

Only a server administrator registers a key, through the CLI, `POST …/channels/{c}/keys` or the
console's key view. A tenant cannot name a signer reference.

## Issuers per tenant

Private releases and management by tenant administrators need tokens, and each tenant trusts its own
token issuers. An issuer record names the issuer URL, the accepted algorithms, the claims every
token must carry, and where roles, groups and the client id are found:

```bash
ka issuer add acme -name corp -url https://login.microsoftonline.com/<tenant id>/v2.0 \
  -require tid=<tenant id> -roles-claim roles -max-lifetime 24h
ka issuer list acme
```

- At `issuer add` kista fetches discovery and the JWKS through its egress rules; the command fails
  if they cannot be fetched.
- A tenant holds at most 16 issuer records by default (`limits.ceilings.issuers`). A record's name and URL never change; a new URL is a new
  record.
- Removing a record removes its grants.
- A token must carry the tenant's audience: the canonical `<public_url>/<tenant>`, or an audience a
  server administrator assigns with `ka tenant audience add acme api://kista-acme` (unique across
  tenants; nothing under `serve.public_url` can be assigned).
- For the administration console, register its public client at the issuer:
  `ka issuer console acme corp -client-id <id>`.

Tenant administrators manage issuer records themselves over the API and in the console; audiences
are server-only. Issuers, claims and principals are covered in [Access](../access.md).

## Tenant administrators

A tenant administrator is a principal of one of the tenant's issuers that holds the `admin` verb on
the whole tenant:

```bash
ka grant add acme -principal 'role:corp|kista.admin' -verb admin
ka grant add acme -principal 'subject:corp|<object id>' -verb admin
ka grant list acme
```

| Grant | Lets the principal manage |
| --- | --- |
| `admin` on the tenant | issuers, grants, channels, and everything inside the tenant: its publisher keys and an upload by hand (while `publishers.tenant_keys` is on), taking back its own source's versions (a server administrator lifts a take-back), purging its builds |
| `admin` with `-channel prod` | that channel's DuckDB versions, keys (activate, retire) and releases |
| `admin` with `-extension x` (optionally `-channel`) | that extension's releases |
| `audit` on the tenant | nothing: it reads the tenant's events and statistics, and its issuers, audiences, grants, extension groups and publisher keys, with the administrators' answers (spec 0040) |

Rules:

- A tenant administrator cannot create tenants, add DuckDB versions, assign audiences, register a
  key, or use `force` on key changes: those stay with server administrators.
- `admin` cannot be granted to a whole issuer (`issuer:` principals).
- A tenant administrator cannot remove the last tenant-wide `admin` grant, or an issuer record whose
  removal would remove it. A server administrator or the CLI can always recover a tenant.
- Management over the API needs a fresh token: issued at most `auth.admin_token_max_age` ago
  (default 1 hour).

## A complete example

```bash
ka version add v2.0.0 -kind release -c-api v1.5.6 -c-api v2.0.0
ka tenant create acme -display-name "Acme Corp"
ka channel create acme/prod -kind signed
ka channel versions acme/prod -add v2.0.0
ka key add acme/prod -signer prod:ext-acme-prod/0f1e... -active
ka channel create acme/core -kind passthrough
ka channel versions acme/core -add v2.0.0
ka issuer add acme -name corp -url https://login.example.com/realms/acme -require azp=duckdb
ka grant add acme -principal 'group:corp|kista-admins' -verb admin
```

Then DuckDB clients use `https://<host>/acme/prod` as described in
[Using kista from DuckDB](../duckdb.md), and the passthrough channel is fed by a `duckdb-core`
upstream of the server's that it follows ([Upstreams](../upstreams.md)).
