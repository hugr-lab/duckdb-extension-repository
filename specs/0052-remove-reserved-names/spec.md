# Spec 0052: Reserved names and tenant shadows are removed

- **Status**: implemented (2026-12-07; delivered as spec 0053's phase 1, in one pull request)
- **Amended at implementation** (2026-12-07, after three reviews; marked *(amended)* below): `internal/duckdbsrc` and `app.CommunityEgress` go whole; `*` is accepted on a pull-through `duckdb-core` upstream; a pull-through `*` racing a newly listed name is settled by the channel's rule; a follow takes a name a lazy or pull-through mirror lists but has not landed; one pull request, not two
- **Date**: 2026-12-07
- **Author**: vgsml, Claude

## Summary

kista stops reserving names, and keeps no list of names at all. No name narrows a grant. The
core and community lists, an administrator's names, the names an upstream "brings", the
community sync, `allow_reserved` and a DuckDB version's core extensions all go. A version is
registered with its kind and its C APIs, nothing else.

Spec 0009's **tenant shadows** go with them: a passthrough channel no longer answers `404` for a
name because the tenant has its own build of it in a signed channel.

What holds a name is what specs 0031 and 0033 built: the catalogue is keyed by (source, name), a
channel serves each name from one selected source, and a release under a name whose rule names
another source is refused.

kista is unreleased: there is no upgrade path to keep, only a migration that drops the tables.

### Decisions (2026-12-07)

The owner's:

- "I see no point in reserving names at all, because the catalogue's key is now source + name."
- "And we can simply refuse." A release under a name another source holds in the channel is
  refused; that is the protection that remains.
- "Entries reach a channel from the catalogue." By rules and decisions, the tenant's.
- "Enterest in an organisation's own kista is one of the sources, and in the shared one it is
  the common catalogue." A distributor's build under any name is another source's entry; it
  reaches a channel only by the tenant's rule, follow or decision.
- "Reservation is not needed. Remove everything related to it", the list of core names included.
  So, answering the first draft's questions:
  - no list of core names anywhere; `version add` takes no names;
  - a follow and a `*` take any name;
  - an upstream's listed name is not held for it before its first build;
  - a conflict is refused by the channel's rule check that exists, and by nothing else.
- "Shadowing will not work, because to install and load an extension from a repository the
  repository has to be named on DuckDB's side." A client says `INSTALL x FROM r`: which build it
  gets is decided by the repository it names. Hiding DuckDB's build in a passthrough channel
  because another channel has the tenant's own is pointless. Tenant shadows go whole.

## Problem

Checked in the code at `107e90b`.

- **Reservation answers a question the catalogue already answers.** Spec 0030 (parts 1 and 3;
  part 2 went with spec 0037) keeps a server-wide list so that a wide `publish` never reaches a
  name DuckDB owns. Since spec 0031 a release lands only from the name's source in the channel
  (`internal/release/release.go:102-125`, called under the channel lock at `:803`), and since
  spec 0033 every entry is one source's. Two sources' `httpfs` are two entries; the channel's
  rule picks one.
- **It costs a lot for that.** A lookup before every publish, promote, placement and attachment
  (`release.go:252`, `publish.go:53`, `place.go:69`, `entries.go:113`,
  `internal/attachment/service.go:106`); a second check under the insert's locks
  (`release.go:464-484`); a process-wide view reloaded on every channel read
  (`internal/store/releases.go:753-764`); a background job with its lease and its egress client
  (`internal/reservedsync`); a seed of 403 names in a migration of 836 lines per dialect; three
  tables; a CLI, four routes, a console screen, three events; a generator that parses DuckDB's
  sources, and a step in every install recipe that runs it.
- **It surprises.** A tenant's CI with `publish` on a channel is refused `404` for a name that
  became a community extension last week, or that a core upstream mirrored once
  (`release.go:759-764`). A new DuckDB version cannot be registered without a list of names
  (`internal/tenants/tenants.go:174-177`), and is refused over tenants' releases unless forced
  (`:235`).
- **The lists protect little.** DuckDB autoloads core extensions only, and only under its own
  keys: pointed at a signed channel it fetches the file and refuses the signature
  (`e2e/http_test.go:308-342`, `TestAutoloadIsCoreOnly`).
- **Shadows guard a choice the client makes anyway.** A signed channel and a passthrough channel
  are two repositories with two addresses. The tenant's `httpfs` is installed by `INSTALL httpfs
  FROM <signed>`; autoload asks the passthrough channel and accepts DuckDB's bytes only. Neither
  can pick the other's build, yet a release of the tenant's `httpfs` silently turns DuckDB's into
  `404` in every passthrough channel of the tenant (`internal/release/resolve.go:139-142`) until
  an administrator finds `shadow remove`.

## Inventory

"Reserved" touches 53 Go files outside tests (486 matching lines), 48 test files (317), 13
console files and 21 docs pages; a version's core extensions touch 12 more Go files, 20 test
files, 12 docs pages and 6 deploy scripts; tenant shadows 9 Go files, 12 test files (22 mentions
in `passthrough_test.go`), `Upstreams.tsx` and 10 docs pages.

| Where | What | Fate |
| --- | --- | --- |
| `internal/reserved`: `reserved.go` (148), `core.txt`, `community.txt`, `extra.txt` (406) | the process's view (`Kind`, `Ensure`, `Sync`, `Seed`, `SetForTest`); the seed lists | goes |
| `internal/reserved`: `aliases.txt`, `Canonical`, `gen`, `generate.sh` | DuckDB's aliases, from the pin | stays; the package is renamed `internal/aliases`, and `make reserved` with its CI job `aliases` (`Makefile:40`, `ci.yml:255-269`) |
| `internal/reservedsync` (204, and 205 of tests); `config/reserved.go` (52), `config.go:73-74`, `:740`; `app/serve.go:312-321` | the community sync, `reserved.community_sync`, its start | go |
| `internal/store/reserved.go` (342), `reserved_test.go` (166) | the tables' code, `ReservedFor`, `ReservedAmong`, `TenantsWithReleases` | go |
| `internal/tenants/reserved.go` (199) | `Reserve`, `Unreserve`, `ListReserved`, the refusal over tenants' releases | goes; `parseType` and `typedFields` move to `tenants.go` |
| `authz.Resource.Reserved` (`internal/authz/authz.go:89`, `:318`, `:325`), `Reaching`'s argument | the rule itself | goes |
| its callers: `release.go:252-258`, `:316-317`, `:1065-1069`; `publish.go:53-58`, `:165-166`; `place.go:69-73`, `:167-168`, `:198-203`; `entries.go:113-119`, `:212-221`; `attachment/service.go:106-110`; `api/index.go:339-340`; `api/stats.go:46-60`, `:82-95`, `:177`; `api/api.go:1295-1300`; `api/manage.go:920-946`; `cmd/kista/admin.go:1331-1383` | the lookup, the bit, the recheck, the grant explanations | go |
| `release.go:437-490`, `:706-710` | `recheck`, `recheckReserved`, `reservedCheck` | go |
| `release.go:441-443`, `:759-764`, `:919`; `ingest.go:36-38`; `place.go:560-606`; `upstream/run.go:788-795`, `:1044-1054`; `upstream/import.go:756-757` | the intake and a bundle reserving the names they bring | go |
| `release/distributors.go:38-66`, `entries.go:229-236`, `catalogue.go:160-180`, `meta.go:564` | a distributor's publisher refused a reserved name; its metadata reads blanked | go |
| `release/follows.go:310-327`, `:359-375` | a follow skips a reserved name, and for a distributor a name an upstream lists | go |
| `release/resolve.go:428`, `:445-457`; `release.go:771-781`, `:1375-1383`; `upstream/names.go:92` | `*` and a discovered name skip a reserved name and a name any upstream of the tenant lists | go; the alias check stays |
| `release/resolve.go:384-398`, `:360`; `store/releases.go:1167`; `api/index.go:305`, `:391`; `api/channels.go:408-435`; `release.go:411`, `publish.go:185`; `audit.go:192-194`; `Release.tsx:82` | the label `shadows` (`core`, `community`, `upstream`) on a release row and in three events; the snapshot's `Provided` | go |
| `release.go:880-908`, `upstream/upstream.go:399-420` | a shadow recorded at a release; the backfill at a tenant's first passthrough upstream | go |
| `store/upstreams.go:928-1019` | `Shadow`, `AddShadow`, `DeleteShadow`, `ListShadows`, `LiveSignedBuilds`, `TakeShadowBackfill`, `PassthroughProvides` (no other caller) | go |
| `release/resolve.go:33-35`, `:139-142`, `:371-380` | `snap.Shadowed`: a passthrough channel's `404` for a shadowed name | goes; a passthrough channel serves every name it holds |
| `release.go:138-139`, `:183-199` | `DuckDBCore`, `Service.CoreKeys`: used by the two shadow decisions only | go |
| `internal/upstream/duckdbkeys`, `upstream.go:112`, `:1046-1053`, `cmd/kista/bundle.go:547-549` | DuckDB's core and community keys: the intake's verification, a bundle's | stay |
| `upstream.go:1118-1140`; `api/api.go:951-952`, `api/upstreams.go:461-493`; `admin.go:268-269`, `:495-496`, `:2229-2250` | `GET /api/v1/tenants/{t}/shadows`, `DELETE …/shadows/{name}`; `kista admin shadow list, remove` | go |
| `audit.go:268`, `:272`, `:361` | `shadow.add`, `shadow.remove`, the subject `shadow:<name>` | go |
| `Upstreams.tsx:204-232` and its tests | the console's Shadows list | goes |
| `release.go:32-33`, `store/upstreams.go:49` | `ErrShadowed`, the cell outcome `shadowed` | stay: spec 0039's tenant-wide check of a name a mirror's `*` discovered, which a source of the tenant other than an upstream holds since; not a tenant shadow (a name another source holds in the channel is `ErrOtherSource`) |
| A version's core extensions: `tenants.go:158-216`, `:232-236`, `:259-285`; `api/api.go:670`, `api/manage.go:284-371`; `admin.go:119-124`, `:727-751`; `config/bootstrap.go:73-79`, `:271-278`; `bootstrap/bootstrap.go:396-428`, `:789-810`, `:1203-1210`; `Server.tsx:318-369` | `core_extensions`, `core_extensions_commit`, `force`; `POST …/core-extensions`; `version core-extensions` | go |
| `cmd/kista/duckdb.go` (143, and 89 of tests), `main.go:6`, `:52` | `kista duckdb core-extensions`, `community-extensions` | goes whole |
| `internal/duckdbsrc` (332, and 167 of tests) | the core generator (`CoreNames`, `CoreFiles`, `Fetch`); the tarball reader and the community files | *(amended)* goes whole, with `app.CommunityEgress`: nothing calls it, and spec 0050's phase 6 needs the `description.yml` files, not the names; it restores what it needs from git history |
| `e2e/build-duckdb.sh:99-107`, `e2e.yml:69`, `:89`, `:164`, `e2e/serve_test.go:215-216` | `core-src`, the checkout the generator read | go |
| `upstream_entries.allow_reserved`: `store/upstreams.go:157`, `:273-280`, `:609`; `upspec.go:96-115`; `upstream.go:833`; `api/upstreams.go:21` and four uses; `config/bootstrap.go:59-67`; `bootstrap/bootstrap.go:1195`; `admin.go:1924`, `:2196-2209`; `audit.go:235`; `Upstreams.tsx:21`, `:593-635` | an entry's override | goes, with its column |
| `api/api.go:671-674`, `:1386`; `api/manage.go:1034-1092`; `authz.go:70`, `:137` | `GET, POST /api/v1/reserved-names`, `DELETE …/{name}`; a distribution admin's read | go (`404`) |
| `cmd/kista/admin.go:127-130`, `:456-457`, `:3135-3170` | `kista admin reserved add, list, remove` | go |
| `audit.go:140-143`, `:343-348` | `reserved.add`, `reserved.sync`, `reserved.remove` | go |
| `web/console`: `ServerLists.tsx` (`ReservedNames`, 130 of 171 lines), `Server.tsx:59`, `:73`; `Sources.tsx:242`; `k4.test.tsx`, `server.test.tsx`, `k4.spec.ts:57-77`, `distribution.spec.ts:192`, `e2e/run.sh:167-168` | the Reserved names screen; the version form's Core extensions field | go |
| `deploy/aws`, `azure`, `gcp` `recipe-live.sh`, `deploy/azure/managed-app-live.sh:141-150`, `deploy/helm/kind/run.sh:286-287`, `deploy/azure-marketplace/createUiDefinition.json:224`, `:383` | a version registered with its core names (the Marketplace form carries v2.0.0's list in its DuckDB choice); `httpfs` granted by name | a plain `version add`; the lists and the named grants go |
| `e2e/reserved_test.go` (48) | a wide grant refused a core name | replaced (Testing) |
| `store/tenantdelete.go:313` | the three tables among those a tenant's deletion leaves | follows the tables |
| Migrations `0030_reserved_names.sql` (836 lines, three dialects), `0031`, `0039` | history | stay; a new migration drops |

**What else read core names**, checked: only the tenant shadows, which go too. Passthrough
serving reads no list: it serves what its `duckdb-core` upstreams list, under DuckDB's signature,
verified at intake with DuckDB's core keys (`upstream.go:1046-1053`), which stay. Autoload is
DuckDB's. Package types (spec 0034) keep nothing: the list was per type only because
reservations were. Spec 0050's phase 6 is not built.

## Design

### What decides a name now

| The act | Today | After |
| --- | --- | --- |
| A publisher publishes `x` into a channel (spec 0023) | `publish` on the channel; for a reserved `x`, a grant naming it | `publish` on the channel. Refused when the channel's rule for `x` names another source (`release.go:102-125`). With no rule, the first arrival writes one, as today (`:979-998`) |
| A promotion, a placement by hand | `promote`, the same rule | `promote`. A promotion is an arrival: with no rule, its release writes one, as a publication's (`release.go:979-998`). A placement from the catalogue by a non-administrator still needs an existing rule and takes only its source's builds (`place.go:118-120`) |
| A publication into the catalogue | `publish` tenant-wide, the same rule | `publish`. It reaches no channel by itself |
| A distributor's publisher | the catalogue only, and no reserved name | the catalogue only, any name |
| A follow | skips a reserved name; a distributor's also a name an upstream lists | takes every name of its source the channel has no rule for, but one the tenant uses from another source, or another follow of the channel offers (`follows.go:328-337`, unchanged). *(amended)* That includes a name a lazy mirror or a pull-through upstream of the channel lists but has not landed yet |
| `*` on an upstream | never a reserved name, nor a name any upstream of the tenant lists; refused on `duckdb-core` | *(amended)* any name that is not an alias, on an upstream of any kind (`duckdb-core` too: its refusal was reservation's). A name another upstream of the channel lists is skipped when it is listed before the fetch; a race is settled by the channel's rule. Never a name another source holds in the channel (`resolve.go:425-427`, unchanged) |
| An entry `httpfs` on a `repository` upstream | needs `allow_reserved` | an entry like any other |
| A DuckDB version is registered | with its core names; refused over tenants' releases | `name`, `kind`, `c_apis` |
| Attachments, statistics, provenance, the grant explanations | a wide `publish` or `promote` does not reach a reserved name | it reaches every name in its scope |

Nothing new is built. A channel's rule (`channel_sources`) is the one place a name is held. A
channel administrator writes a rule for any name and any source of the tenant before a build
exists (`internal/release/sources.go:255-310`); the docs say so where they said "a grant naming
it".

### Tenant shadows

They go whole: the table `shadows`, `tenants.shadows_backfilled`, the decision in the release
insert, the backfill, the snapshot's `Shadowed`, the routes, the CLI, the console's list and the
two events.

- **A passthrough channel serves every name its upstreams brought**, whatever the tenant's
  signed channels hold. Its index rows are never "active, with no versions served" for that
  reason any more.
- A signed channel's insert still takes the tenant's upstream lock before the channel lock
  (`release.go:684-688`): spec 0039's check of a discovered name relies on it.
- **The label `shadows` on a release row goes too** (spec 0008's, `core | community | upstream`),
  with `release.Shadows`, the snapshot's `Provided` and `ProvidedNames`: a row's source already
  says whose build it is. The events `release.add`, `release.publish` and `release.promote` lose
  the member.
- The cell outcome `shadowed` is not a tenant shadow and stays.

### Settings

`reserved.community_sync.*` goes; a configuration that carries it is refused as an unknown key.

Spec 0050's phase 6 read "the tarball the reservation sync reads (`reserved.community_sync.url`)".
The community metadata pass gets its own keys, added by phase 6 with their reader:

| Key | Default | |
| --- | --- | --- |
| `metadata.community.enabled` | `true` | phase 6's switch, as spec 0050 has it |
| `metadata.community.interval` | `24h` (`1h..168h`) | the sync's interval and bounds |
| `metadata.community.url` | `https://codeload.github.com/duckdb/community-extensions/tar.gz/HEAD` | the sync's default and validation (`https`, a `git archive` tarball) |

*(amended)* The download code goes with the rest: `internal/duckdbsrc` (`Read`, `CommunityFiles`,
`CommunityNames`), the sync's bounded stream (256 MiB, 10 minutes, 16 KiB/s) and
`app.CommunityEgress`. Nothing calls them, and their shape does not fit phase 6, which needs the
`description.yml` files themselves. Phase 6 restores what it needs from git history (the commit
before this spec's), with its own client: spec 0044's rule that `egress.hosts` does not narrow an
operator's destination applies to it then.

### Data model

One migration, the next free number when the code lands, in three dialects:

```text
DROP TABLE reserved_name_sources;  DROP TABLE reserved_names;  DROP TABLE reserved_version
DROP TABLE shadows
ALTER TABLE upstream_entries DROP COLUMN allow_reserved
ALTER TABLE tenants DROP COLUMN shadows_backfilled
```

- **`min_reader` rises to this migration.** An older replica reads `reserved_version` with every
  channel row (`store/releases.go:753`) and writes `allow_reserved` with every entry
  (`store/upstreams.go:609`).
- `allow_reserved` is `NOT NULL` without a default in all three dialects
  (`migrations/*/0008_upstreams.sql:40`), so SQL Server has no constraint to find first.
  `shadows_backfilled` has a default: SQL Server drops `df_tenants_shadows_backfilled` first
  (`migrations/sqlserver/0009_shadows_backfilled.sql`).
- An older replica also reads `shadows` for every passthrough snapshot (`resolve.go:371-372`).
- Migrations 0030, 0031 and 0039 stay as written.
- `GetServeChannel` reads one column less; `tenantdelete.go:313` loses its three names and
  `:290` the tenant's `shadows`.

### API, CLI, console

- **Gone** (`404`, or an unknown member refused as any other): `GET, POST
  /api/v1/reserved-names`, `DELETE /api/v1/reserved-names/{name}`, `POST
  /api/v1/duckdb-versions/{v}/core-extensions`; `core_extensions`, `core_extensions_commit` and
  `force` on a version, in the API and in the bootstrap; `core_extensions_added` in the answer;
  `allow_reserved` on an upstream's entries; `reserved` in a grant listing's explanation;
  `shadows` on a release row; `GET /api/v1/tenants/{t}/shadows` and `DELETE …/shadows/{name}`.
- **CLI**: `kista duckdb`, `kista admin reserved …`, `kista admin shadow …` and `version
  core-extensions` are unknown commands; `-core-extensions`, `-force` on `version add` and `-allow-reserved` are unknown flags.
- **Console**: the Reserved names screen and its navigation entry; the version form's Core
  extensions field; the entry form's "Reserved name" checkbox, column and note; the release
  page's Shadows fact; the upstreams page's Shadows list.
- **Events**: `reserved.add`, `reserved.sync`, `reserved.remove`, `shadow.add` and
  `shadow.remove` leave the catalogue of kinds;
  `upstream.change` loses `allow_reserved`.
- **Install surfaces**: the bootstrap, the three cloud recipes, the kind run and the Marketplace
  form register a version without a list. Spec 0051's "Before the tag" loses two of its three
  lines.

### Docs

`upstreams.md` (`allow_reserved`, `*`, the Shadows section: 13 mentions), `duckdb.md`,
`configuration.md` (the sync's section and keys, the
bootstrap's `core_extensions`), `api.md`, `publishing.md` ("a grant naming it" becomes "the
channel's rule"), `administration/commands.md`, `administration/tenants-and-channels.md`
(registering a version), `administration/upgrading.md` (the migration),
`deployment/air-gapped.md` (no list to carry), `getting-started.md`, `security.md`,
`observability.md`, `concepts.md`, `access.md`, `catalogue.md`, `console.md`, `development.md`
and five pages with one to three mentions each. `security.md` gains "Who can take a name in a
channel", from the Security section below.

## Security

From what the code does at `107e90b`.

- **What still refuses.** A release under a name whose rule names another source: for every
  caller, under the channel lock, whatever its grants (`release.go:102-125`, `:803`). A
  placement from the catalogue by a non-administrator into a channel with no rule for the name
  (`place.go:118-120`); a promotion is an arrival and writes the rule. Two upstreams of one channel
  listing one name (`internal/upstream/upstream.go:585-603`). An alias as a name.
- **A distributor cannot place.** Its publisher's publication into a channel is
  `authz.ErrDenied` before anything is read (`release.go:263-269`), and a grant to it is refused
  (`internal/tenants/auth.go:343`), so it holds neither `publish` nor `promote` anywhere. The
  code allows nothing more. Its build under `httpfs` is an entry of its source in the tenant's
  catalogue, held for the larger of its hold and the tenant's minimum (spec 0037). It reaches a
  channel by the tenant's rule naming that source, by an administrator's decision or placement,
  or by a follow the tenant set up. In an organisation's own kista the same holds for Enterest
  as an upstream: one source among others.
- **Weaker: a follow and a `*` take DuckDB's names.** *(amended)* A follow also takes a name a lazy
  mirror or a pull-through upstream of the channel lists but has not landed yet, as a publisher
  does. A `*` takes no name another upstream of the channel lists when its fetch starts; a name
  listed after that is settled by the channel's rule. The rule is written by the first build to
  land, a followed source's as a publisher's. A follow is the tenant's consent to a source, not to
  a name. A tenant that follows a distributor, or lists `*` on a `repository` upstream, and uses
  `httpfs` from no other source, gets that source's `httpfs` in the channel
  (after the hold, for a follow). Today both skip it. A client receives it only by `INSTALL
  httpfs FROM <repo>`: autoload fetches core from DuckDB's repository or a passthrough channel
  and accepts DuckDB's key only (`e2e/http_test.go:308-342`). Not verified at the pin: whether a
  later autoload loads the copy such an install left in the extension directory. A tenant that
  wants a name from one source writes its rule; a channel that mirrors core already has it.
- **Weaker: a tenant's wide `publish`.** A publisher with `publish` on a tenant or a channel can
  take any name in a channel that has no rule for it: a core or community name, and a name a
  lazy mirror or a pull-through upstream of that channel lists but nobody has asked for yet (a
  rule is written when a build lands). Why this is acceptable:
  - the tenant's own administrators gave that grant, and can give a narrow one;
  - the publisher could already publish any other name its clients install;
  - the arrival is audited (`source.set` with `arrival: true`), and an administrator switches
    the rule back, which lets the upstream in again (there is no `shadow.add` any more);
  - a channel that must never take a name from a publisher gets a rule for it beforehand.
- **Weaker: reads.** A wide `publish` or `promote` now reads the provenance and the download
  statistics of every name in its scope, mirrored ones included (`api/index.go:339-345`,
  `api/stats.go:46-95`), and attaches documents to their builds.
- **Shadows protected nothing a client does not choose.** A passthrough channel serves DuckDB's
  own bytes under DuckDB's signature, verified at intake with DuckDB's keys; that is unchanged. A
  client that points autoload at it gets DuckDB's `httpfs`; a client that wants the tenant's
  build names the signed channel. What goes is a `404` that made the first fail when the second
  existed. A tenant that wants DuckDB's build of a name not served from its passthrough channel
  removes the entry from the upstream's allowlist.
- **Stronger.** The server fetches no third party's list and runs no job that changes who may
  publish. Nothing parses DuckDB's sources. A version's registration cannot be blocked.
- **Aliases and DuckDB's keys stay compiled in**, refused or used as before.
- **Existence.** The removed routes answer `404` to everyone.
- **Fail closed.** The migration raises `min_reader`: no older replica serves beside the new
  schema.

## Testing

- **Store suite, three dialects**: the migration over a store with reserved names, sources and
  `allow_reserved` entries: the tables and the column gone, `min_reader`; an upstream's entries
  read and written without the column.
- **Authorization**: the reserved cases of `authz_test.go` go; a wide and a group `publish` and
  `promote` reach `httpfs`.
- **Release**: a wide-grant publication under `httpfs` lands in a channel without a rule and
  writes the rule; with a rule for another source it is refused, whatever the grant; the same
  for a name a lazy mirror lists, before and after its first build; a distributor's publisher
  publishes `httpfs` into the catalogue and is refused on a channel's route.
- **Follows and `*`**: `httpfs` taken from a distributor's publisher and from a `repository`
  upstream; skipped when the tenant uses it from another source; an alias never taken.
- **Passthrough**: the shadow cases of `passthrough_test.go` go; a passthrough channel serves
  `httpfs` while a signed channel of the tenant holds the tenant's own build of it; its intake
  still refuses a body DuckDB's core keys do not verify.
- **Upstreams and bootstrap**: `httpfs` listed on a `repository` upstream; the bootstrap's
  versions and entries without the removed members, and each refused when present.
- **Versions**: registered without names; over a tenant's releases.
- **Config**: `reserved.community_sync` refused as unknown.
- **API and CLI**: the routes `404`; the commands and flags unknown; the audit coverage test.
- **Console**: the server screens without the list and the field; the entry form.
- **End to end** (replaces `e2e/reserved_test.go`): a wide-grant publisher publishes a build
  under `httpfs` into `prod`, DuckDB installs it `FROM` the channel; a second publisher under
  the same name is refused; `e2e/auth_test.go:371` no longer reads `shadows`. `TestAutoloadIsCoreOnly` stays as it is. The harness registers its
  version without `core-src`.
- The kind run after the scripts' change.

## Delivery

*(amended)* One pull request: the two below were folded together, so that main's console and
published docs are never wrong between them. The table is the plan as accepted.

| PR | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | The server: the migration; `authz`, `release`, `upstream`, `tenants`, `attachment`, `api`, `cmd/kista`, `config`, `bootstrap`; `internal/reservedsync`, the lists, the generator, `kista duckdb`; tenant shadows; the package rename; the tests and the end-to-end case; the deploy scripts and the Marketplace form; `upgrading.md` | 80 of code, 350 of tests | 3,000 of code and lists, 1,900 of tests |
| 2 | The console (screens, tests, end to end); the docs pages; the amendments below | 30 of code, 250 of docs | 550 of code and tests, 550 of docs |

About 110 lines of code and 350 of tests written; 3,400 of code and lists and 2,100 of tests
removed.

- PR 1 is one piece: the bit, its callers and the tables cannot go apart.
- Before spec 0050's phase 6, which then starts from `metadata.community.*`.
- **Enterest**: its kista's configuration drops `reserved.community_sync` if set; its version
  registration drops `core_extensions`; its bench scripts drop `reserved add` and named grants
  on DuckDB's names; its forms drop `allow_reserved`.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0030 | superseded by this spec: parts 1 and 3 go whole. The distribution admins are spec 0037's |
| 0001 | "Shadowing" goes: no name is reserved, a channel's rule holds a name; the passthrough paragraph "If a tenant shadows a core name…" goes |
| 0003 | `version add` takes a kind and C APIs only |
| 0007 | the `reserved-names`, `core-extensions` and `shadows` routes go; a version's `core_extensions` and `force`; `shadows` on a release row |
| 0008 | "Reserved names" goes: `publish` and `promote` reach every name; the label `shadows`; `make reserved` is `make aliases` |
| 0009 | "Reservation and shadowing": an upstream's name is not reserved in the tenant; `allow_reserved` goes; `*` takes any name no other upstream of the channel lists; "Tenant shadows" goes whole (the table, `shadows_backfilled`, the routes, the CLI, the passthrough `404`); the cell outcome `shadowed` stands |
| 0010 | the `reserved.*` and `shadow.*` events go; `shadows` leaves the release events; `upstream.change` |
| 0014 | a bundle's intake reserves nothing; a plan's entries carry no `allow_reserved` |
| 0015 | the Reserved names screen, the Core extensions field, the entry's override and the Shadows list go |
| 0017 | a group's `publish` and `promote` reach every member |
| 0019 | the tables a deletion leaves; the reaper's `shadows` step |
| 0020 | the recipes and the Marketplace form register a version without a list |
| 0023 | a publication into a channel: the grant, then the channel's rule |
| 0024 | the bootstrap's versions have no `core_extensions`, its entries no `allow_reserved` |
| 0031 | "What changes in spec 0009": "Tenant shadows … stay as they are" goes with the shadows; "Reserved names … stay" goes: the source rule alone decides |
| 0032 | "What does not change": a lazy mirror's allowlisted names are not provided in the tenant, and its first fetch reserves nothing server-wide: the first build to land writes the channel's rule |
| 0033 | a distributor's publisher publishes any name; a follow's limits are another source's use and another follow's offer; the landing transaction's reservation check goes |
| 0034 | reservations per type and "shadows are DuckDB's" are history |
| 0036 | `distributorMay` and `distributorMayNow` go: a distributor's publisher's name needs only an existing entry; the row's transaction checks the tenant active as for every caller but a server administrator; no metadata is blanked for a reserved name |
| 0037 | "not reserved server-wide" goes from the distributor's rules; the distribution admin's read of `reserved-names` and the follow's skip of an upstream-listed name go |
| 0039 | a discovered name passes the grammar and the aliases; `UpstreamProvides` as a reservation goes |
| 0044 | the community sync's row goes; phase 6's pass (`metadata.community.url`) brings its own client under the same rule |
| 0050 | phase 6's community pass reads `metadata.community.url` at `metadata.community.interval`, and restores its tarball reader from git history; "reserving names stays the sync's own switch" and "names are still reserved" go. Core descriptions (`core_descriptions`, `kista duckdb core-extensions`): decided at phase 6 |
| 0051 | `reserved …` leaves the `kista admin` table; `make reserved` and the core names lines leave "Moving the pin" and "Before the tag" |

## Alternatives considered

- **Keep a version's core names as data** (the first draft), for the shadows and so that a follow
  and a `*` skip them. The owner: nothing related to reservation stays.
- **Keep shadows for names a passthrough upstream lists** (the second draft). The owner: the
  client names its repository; the shadow decides nothing.
- **Hold an upstream's listed name in its channel before its first build.** The same answer: the
  rule check that exists is the only refusal.
- **Keep the tables, drop only the authorization rule.** Lists kept for nothing.
- **Edit migration 0030 to stop seeding.** A store that ran it would differ from one that did
  not.

## Open questions for the owner

None.

## Follow-ups

- Whether DuckDB's autoload loads an extension an explicit `INSTALL … FROM` left in the extension
  directory: one end-to-end case at the pin, to settle the wording in `security.md`.
- A channel setting "arrivals write no rule", if a tenant asks for it.
