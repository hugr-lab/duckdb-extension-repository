# Spec 0052: Reserved names are removed

- **Status**: draft
- **Date**: 2026-12-07
- **Author**: vgsml, Claude

## Summary

kista stops reserving names. No name narrows a grant any more, and the server keeps no list of
names to protect: the community names, an administrator's names, the names an upstream "brings",
the community sync and `allow_reserved` all go. What protects a name is what spec 0031 and spec
0033 already built: the catalogue is keyed by (source, name), a channel serves each name from one
selected source, and a placement under a name whose rule names another source is refused.

One list stays, as a fact and not as a reservation: **a DuckDB version's core names**. Spec 0009's
tenant shadows read it (a passthrough channel must not serve DuckDB's `httpfs` beside a tenant's
own), and spec 0050's phase 6 hangs DuckDB's descriptions on it. No grant reads it.

kista is unreleased: there is no upgrade path to keep, only a migration that drops the tables.

### Decisions (2026-12-07)

The owner's:

- "I see no point in reserving names at all, because the catalogue's key is now source + name."
- "And we can simply refuse." A placement under a name another source holds in the channel is
  refused; that is the protection that remains.
- "Entries reach a channel from the catalogue." By rules and decisions, the tenant's.
- "Enterest in an organisation's own kista is one of the sources, and in the shared one it is the
  common catalogue." A distributor's build under any name is another source's entry; it reaches a
  channel only by the tenant's rule or decision.

Taken in this draft, for the owner to confirm (see "Open questions"):

- A version's core names stay as data, for the shadows and for phase 6.
- A follow and a `*` keep skipping a core name (question 1).
- An upstream's listed name is held for it in its home channel before its first build lands
  (question 2).

## Problem

Checked in the code at `107e90b`.

- **Reservation answers a question the catalogue already answers.** Spec 0030 (parts 1 and 3;
  part 2 went with spec 0037) keeps a server-wide list so that a wide `publish` never reaches a
  name DuckDB owns. Since spec 0031 a release lands only from the name's source in the channel
  (`internal/release/release.go:102-125`, called under the channel lock at `:803`), and since
  spec 0033 every entry is one source's. Two sources' `httpfs` are two entries; the channel's rule
  picks one.
- **It costs a lot for that.** A lookup before every publish, promote, placement and attachment
  (`release.go:252`, `publish.go:53`, `place.go:69`, `entries.go:113`,
  `internal/attachment/service.go:106`); a second check under the insert's locks
  (`release.go:464-484`); a process-wide view reloaded on every channel read
  (`internal/store/releases.go:753-764`); a background job with its lease, its egress client and
  its 100-name guard (`internal/reservedsync`); a seed of 403 names in a migration of 836 lines
  per dialect; three tables; a CLI, three routes, a console screen, three events.
- **It surprises.** A tenant's CI with `publish` on a channel is refused `404` for a name that
  became a community extension last week (the sync), or that a core upstream mirrored once (the
  intake's learning, `release.go:759-764`). A new DuckDB version's registration is refused over
  tenants' releases unless forced (`internal/tenants/tenants.go:235`).
- **The community list protects little.** DuckDB autoloads core extensions only, and only under
  its own keys: pointed at a signed channel it fetches the file and refuses the signature
  (`e2e/http_test.go:308-342`, `TestAutoloadIsCoreOnly`).

## Inventory

What "reserved" touches today: 53 Go files outside tests (486 matching lines), 48 test files
(317), 13 console files, 21 docs pages, 5 deploy scripts.

| Where | What | Fate |
| --- | --- | --- |
| `internal/reserved` (`reserved.go` 148, `core.txt` 38, `community.txt` 366, `extra.txt` 2) | the process's view: `Kind`, `Ensure`, `Sync`, `Seed`, `SetForTest`; the seed lists | goes |
| `internal/reserved` (`aliases.txt`, `Canonical`, `gen`, `generate.sh`) | DuckDB's aliases, from the pin | stays; the package is renamed `internal/aliases`, `make reserved` and its CI job `aliases` (`Makefile:40`, `ci.yml:255-269`) |
| `internal/reservedsync` (204 + 205 of tests) | the community sync | goes; its bounded stream (`reservedsync.go:171-204`) moves to `internal/duckdbsrc` |
| `internal/duckdbsrc`, `app.CommunityEgress` (`internal/app/egress.go:33-35`) | the tarball reader; the pass's egress client | stay, for `kista duckdb core-extensions` and phase 6 |
| `internal/store/reserved.go` (342), `reserved_test.go` (166) | the tables' code, `ReservedFor`, `ReservedAmong`, `TenantsWithReleases` | goes, but for the core names (about 40 lines) |
| `internal/tenants/reserved.go` (199) | `Reserve`, `Unreserve`, `ListReserved`, `held`, `refuseHeld` | goes; `parseType` and `typedFields` move to `tenants.go` |
| `internal/tenants/tenants.go:189-216`, `:235`, `:268` | `reserveCore`, the refusal over tenants' releases, `Force` | the names are recorded as core names; the refusal and `Force` go |
| `authz.Resource.Reserved` (`internal/authz/authz.go:89`, `:318`, `:325`), `Reaching`'s argument | the rule itself | goes |
| its callers: `release.go:252-258`, `:316-317`, `:1065-1069`; `publish.go:53-58`, `:165-166`; `place.go:69-73`, `:167-168`, `:198-203`; `entries.go:113-119`, `:212-221`; `attachment/service.go:106-110`; `api/index.go:339-340`; `api/stats.go:46-60`, `:82-95`, `:177`; `api/api.go:1295-1300`; `api/manage.go:920-946`; `cmd/kista/admin.go:1331-1383` | the lookup, the bit, the recheck, the grant explanations | go |
| `release.go:437-490`, `:706-710` | `recheck`, `recheckReserved`, `reservedCheck` | go |
| `release.go:441-443`, `:759-764`, `:919`; `ingest.go:36-38`; `place.go:560-606`; `upstream/run.go:788-795`, `:1044-1054`; `upstream/import.go:756-757` | the intake and a bundle reserving the names they bring | go |
| `release/distributors.go:38-66`, `entries.go:229-236`, `catalogue.go:160-180`, `meta.go:564` | a distributor's publisher refused a reserved name; its metadata reads blanked | go |
| `release/follows.go:310-316` | a follow skips a reserved name | core names only (question 1) |
| `release/resolve.go:445-457`, `release.go:1375-1383`, `:776-781`; `upstream/names.go:92` | `*` and a discovered name skip a reserved name | core names only (question 1) |
| `release/resolve.go:388-398` | the index's `shadows`: `core`, `community`, `upstream` | `core` (the stored list) and `upstream`; `community` goes |
| `release.go:887-906`, `upstream/upstream.go:399-420` | tenant shadows read the core kind | stay, reading the core names |
| `upstream_entries.allow_reserved`: `store/upstreams.go:157`, `:273-280`, `:609`; `upspec.go:96-115`; `upstream.go:833`; `api/upstreams.go:21` and four uses; `config/bootstrap.go:59-67`; `bootstrap/bootstrap.go:1195`; `admin.go:1924`, `:2196-2209`; `audit.go:235`; `Upstreams.tsx:21`, `:593-635` | an entry's override | goes, with its column |
| `internal/config/reserved.go` (52), `config.go:73-74`, `:740`; `app/serve.go:312-321` | `reserved.community_sync` and its start | go |
| `api/api.go:671-674`, `:1386`; `api/manage.go:1034-1092` | `GET, POST /api/v1/reserved-names`, `DELETE …/{name}` | go (`404`) |
| `authz.go:70`, `:137` | a distribution admin reads the server's names | goes |
| `cmd/kista/admin.go:127-130`, `:456-457`, `:3135-3170` | `kista admin reserved add, list, remove` | go |
| `cmd/kista/duckdb.go` | `kista duckdb community-extensions` (its only use was `reserved add`) | goes; `core-extensions` stays |
| `audit.go:140-143`, `:343-348` | `reserved.add`, `reserved.sync`, `reserved.remove` | go; a version's names are in `version.add` and a new `version.core` |
| `web/console`: `ServerLists.tsx` (`ReservedNames`, 130 of 171 lines), `Server.tsx:59`, `:73`, `:369`; `Sources.tsx:242`; `k4.test.tsx`, `k4.spec.ts:57-77` | the Reserved names screen, the hint "they become reserved names" | go |
| `e2e/reserved_test.go` (48) | a wide grant refused a core name | replaced (Testing) |
| `store/tenantdelete.go:313` | the three tables among those a tenant's deletion leaves | follows the tables |
| Migration `0030_reserved_names.sql` (836 lines, three dialects), `0039` | history | stay; a new migration drops |
| `deploy/*/recipe-live.sh`, `deploy/helm/kind/run.sh`, the Marketplace form | register a version with its core names; grant `httpfs` by name | the registration stays; the named grant is no longer needed |

**What else uses core names**, and so stays: the tenant shadows (spec 0009, `release.go:887-906`);
`core_extensions` in the registration API, the CLI, the bootstrap, the chart and the Marketplace
form; `kista duckdb core-extensions`; spec 0050 phase 6's `core_descriptions`. Passthrough serving
itself reads no list: it serves what its `duckdb-core` upstreams list, under DuckDB's signature.
Package types (spec 0034) keep nothing: the list was per type only because reservations were.

## Design

### What decides a name now

| The act | Today | After |
| --- | --- | --- |
| A publisher publishes `x` into a channel (spec 0023) | `publish` on the channel; for a reserved `x`, a grant naming it | `publish` on the channel. Refused when the channel's rule for `x` names another source (`release.go:102-125`). With no rule, the first arrival writes one, as today (`:979-998`) |
| A promotion, a placement by hand | `promote`, the same rule | `promote`. A non-administrator still needs an existing rule and takes only its source's builds (`place.go:118-120`) |
| A publication into the catalogue | `publish` tenant-wide, the same rule | `publish`. It reaches no channel by itself |
| A distributor's publisher | the catalogue only, and no reserved name | the catalogue only, any name. A publication into a channel is refused (`release.go:263-269`); it can hold no grant (`internal/tenants/auth.go:343`), so it promotes and places nothing |
| An upstream's entry `httpfs` on a `repository` upstream | needs `allow_reserved` | an entry like any other: the administrator who lists it chose it |
| A `duckdb-core` upstream registers a new DuckDB version's names | refused over tenants' releases unless forced | never refused; nobody's grant changes |
| Attachments, statistics, provenance, the grant explanations | a wide `publish` or `promote` does not reach a reserved name | it reaches every name in its scope |

Nothing new is built. The rule of a channel (`channel_sources`) is the one place a name is held.
A channel administrator writes a rule for any name and any source of the tenant before a build
exists (`internal/release/sources.go:255-310`); the docs say so where they said "grant naming it".

### Core names

```text
core_names   name varchar(64) pk, added_at
```

- Filled by a version's registration, as today: `POST /api/v1/duckdb-versions` with
  `core_extensions` (still required), `POST …/{name}/core-extensions`, `kista admin version add
  -core-extensions`, the bootstrap. The answer still lists the names that were new. `force` and
  the `409` over tenants' releases go.
- Read in three places: the shadow decision in the release insert (inside its transaction, as
  today); the shadow backfill of a tenant's first passthrough upstream (`upstream.go:399-420`,
  now a read in its transaction); and a signed channel's snapshot, which loads the names once
  when it is built, for the index's `shadows: core` and for question 1's checks.
- The process-wide view and `reserved_version` go. `GetServeChannel` reads one column less. A
  snapshot built before a version was registered lacks its new names until the channel's next
  change; the insert reads the table under its locks, so only the index's label waits.
- The list only grows, has no kinds and no sources. Which version brought a name is in the
  event: `version.add` gains `core_extensions` and `commit`; `version.core` records a later
  addition (subject `version:<name>`).
- DuckDB's names only: the table has no package type.

### What the removal opens

Stated plainly; the Security section weighs each.

1. **A tenant's wide `publish` reaches every name.** A publisher with `publish` on a channel can
   be the first to place `httpfs`, `h3` or a name an upstream lists, in a channel that has no
   rule for it, and so becomes its source there. Today that takes a grant naming the name.
2. **A third party's entry under a core name.** Enterest's distributor in a shared kista, or the
   remote of a `repository` upstream in an organisation's own, may hold an entry `httpfs`. That
   alone changes no channel. A channel takes it by a rule naming that source, by a decision, or
   by one of two automatic paths the tenant set up for the whole source: a **follow**
   (`follows.go:153-162`) and a **`*`** entry (`resolve.go:416-432`, `upstream/names.go:92-96`).
   Both skip a name "the tenant uses from another source" (`follows.go:328-337`,
   `resolve.go:425-427`); a tenant that mirrors no core has no such use, and the automatic path
   would take the name.
3. **An upstream's name before its first build.** A rule is written when a build lands. A lazy
   mirror's or a pull-through upstream's listed name has no rule until someone asks for it, so
   case 1 reaches it in the upstream's own channel.

**Taken in this draft:**

- *For 2 (question 1).* A follow and a `*` skip a core name, as they do today, with today's
  answer ("a name DuckDB's core repository has: a rule naming it takes it"). The checks stay
  where they are and read the core names: `followLimit`, `AnyTakes`, `anyTakesNow`, the
  discovered-name check. `*` on `duckdb-core` stays refused. A follow of a `duckdb-core` upstream
  takes core names, as today. Community names are no longer special: a follow or a `*` takes
  them from any source.
- *For 3 (question 2).* `checkSource` treats a name an upstream **of the channel** lists as that
  upstream's while the channel has no rule for it: a publication under it is refused with the
  same `SourceError`, naming the upstream (`ChannelEntryOwner` exists,
  `internal/upstream/upstream.go:591`; the insert already holds the tenant's upstream lock,
  `release.go:684-688`). An administrator's rule for another source lifts it, as it lifts any
  rule. About 15 lines. In the tenant's other channels the name is free.
- A follow of a distributor's publisher keeps skipping a name an upstream of the tenant lists
  (spec 0037, `follows.go:317-326`). It reads the allowlists, not a reservation; its message
  stays.
- *For 1.* Nothing. It is the tenant's own grant.

### Settings

`reserved.community_sync.*` goes; a configuration that still carries it is refused as an unknown
key, like any other.

Spec 0050's phase 6 read "the tarball the reservation sync reads (`reserved.community_sync.url`)".
The community metadata pass gets its own, added by phase 6 with its reader:

| Key | Default | |
| --- | --- | --- |
| `metadata.community.enabled` | `true` | phase 6's switch, as spec 0050 has it |
| `metadata.community.interval` | `24h` (`1h..168h`) | the sync's interval and bounds |
| `metadata.community.url` | `https://codeload.github.com/duckdb/community-extensions/tar.gz/HEAD` | the sync's default and validation (`https`, a `git archive` tarball) |

What phase 6 reuses stays in the tree: `duckdbsrc.Read`, `CommunityFiles`, `CommunityNames`, the
bounded stream moved beside them (256 MiB, 10 minutes, 16 KiB/s), and `app.CommunityEgress`
(spec 0044: `egress.hosts` does not narrow it). The lease, the 100-name guard and the "tenant
has releases under it" skip go with the reservations they guarded.

### Data model

One migration, `0060_remove_reserved` (the next free number when the code lands), in three
dialects:

```text
CREATE TABLE core_names …
INSERT INTO core_names SELECT name, added_at FROM reserved_names
    WHERE kind = 'core' AND package_type = 'duckdb_extension'
DROP TABLE reserved_name_sources;  DROP TABLE reserved_names;  DROP TABLE reserved_version
ALTER TABLE upstream_entries DROP COLUMN allow_reserved
```

- **`min_reader` rises to this migration.** An older replica reads `reserved_version` with every
  channel row (`store/releases.go:753`) and writes `allow_reserved` with every entry
  (`store/upstreams.go:609`).
- `allow_reserved` is `NOT NULL` without a default in all three dialects
  (`migrations/*/0008_upstreams.sql:40`), so SQL Server drops it without a constraint to find.
- Migrations 0030, 0031 and 0039 stay as written.
- `tenantdelete.go:313` lists `core_names` in place of the three tables.

### API, CLI, console

- **Gone**: `GET, POST /api/v1/reserved-names`, `DELETE /api/v1/reserved-names/{name}`;
  `allow_reserved` on an upstream's entries (an unknown member, refused as any other);
  `force` on a version's core extensions; `reserved` in a grant listing's explanation;
  `shadows: "community"`.
- **CLI**: `kista admin reserved …` and `kista duckdb community-extensions` are unknown commands;
  `-allow-reserved` and `version add -force` are unknown flags.
- **Console**: the Reserved names screen and its navigation entry; the entry form's "Reserved
  name" checkbox, column and note; the core extensions hint reads "DuckDB's own names: a
  replacement under one hides DuckDB's build from the tenant's passthrough channels".
- **Events**: `reserved.add`, `reserved.sync`, `reserved.remove` leave the catalogue of kinds;
  `upstream.change` loses `allow_reserved`; `version.core` is new.

### Docs

`upstreams.md` (29 mentions: `allow_reserved`, `*`), `configuration.md` (27: the sync's section
and keys, the bootstrap), `api.md`, `publishing.md` ("a grant naming it" becomes "the channel's
rule"), `administration/commands.md`, `administration/tenants-and-channels.md`,
`administration/upgrading.md` (the migration), `deployment/air-gapped.md`, `security.md`,
`observability.md`, `getting-started.md`, `concepts.md`, `access.md`, `catalogue.md`, `console.md`
and six pages with one to three mentions each. `security.md` gains the paragraph "Who can take a
name in a channel", from the Security section below.

## Security

From what the code does at `107e90b`.

- **What still refuses.** A release under a name whose rule names another source: for every
  caller, under the channel lock, whatever its grants (`release.go:102-125`, `:803`). A
  promotion or placement by a non-administrator into a channel with no rule for the name
  (`place.go:118-120`). Two upstreams of a channel listing one name (`upstream.go:585-603`).
- **A distributor cannot place.** Its publisher's publication into a channel is `authz.ErrDenied`
  before anything is read (`release.go:263-269`); a grant to it is refused
  (`tenants/auth.go:343`); so it holds neither `publish` nor `promote` anywhere. Its build under
  `httpfs` is an entry of its source in the tenant's catalogue, held for the larger of its hold
  and the tenant's minimum (spec 0037). It reaches a channel by the tenant's rule naming that
  source for that name, by an administrator's decision or placement, or by a follow. This is the
  owner's model: in the shared kista the distributor fills the common catalogue and the tenant
  chooses.
- **The follow is the one automatic door**, with `*` its twin for a `repository` upstream. A
  follow is the tenant's consent to a source, not to a name. With question 1 taken, neither
  takes a DuckDB core name, as today. Without it, a compromised distributor key, or a compromised
  remote, puts its `httpfs` into every following channel whose tenant uses `httpfs` from no other
  source, after the hold. A client then gets it only by `INSTALL httpfs FROM <repo>`: autoload
  fetches core from DuckDB's repository or a passthrough channel and accepts DuckDB's key only
  (`e2e/http_test.go:308-342`). Not verified at the pin: whether a later autoload of `httpfs`
  loads the copy that such an explicit install left in the extension directory.
- **Weaker: a tenant's wide `publish`.** A publisher with `publish` on a tenant or a channel can
  take a core, community or (without question 2) upstream-listed name in a channel that has no
  rule for it. Why this is acceptable:
  - the tenant's own administrators gave that grant, and can give a narrow one;
  - the publisher could already publish any other name its clients install;
  - the arrival is audited (`source.set` with `arrival: true`, and `shadow.add` for a core name),
    and an administrator switches the rule back;
  - a channel that must never take such a name from a publisher gets a rule for it;
  - where an upstream serves the name already, the rule exists and the publication is refused.
- **Weaker: reads.** A wide `publish` or `promote` now reads the provenance and the download
  statistics of mirrored names in its scope (`api/index.go:339-345`, `api/stats.go:46-95`), and
  attaches documents to their builds. Only a grant naming the name did before.
- **Stronger.** No background job fetches a third party's list and changes who may publish. A
  version's registration cannot be blocked by a tenant's release.
- **Shadows are unchanged.** A body that is not DuckDB's own core build, released under a core
  name or a name a passthrough upstream of the tenant lists, hides DuckDB's build from the
  tenant's passthrough channels until an administrator removes the shadow.
- **Aliases and DuckDB's keys stay compiled in**, refused or used as before.
- **Existence.** The removed routes answer `404` to everyone. `core_names` is DuckDB's public
  list and has no read route of its own.
- **Fail closed.** The migration raises `min_reader`: no older replica serves beside the new
  schema.

## Testing

- **Store suite, three dialects**: the migration over a store with core, community and
  administrator's names, sources and `allow_reserved` entries: core names kept, the rest gone,
  the column gone, `min_reader`; `core_names` insert-if-absent and the "new names" answer.
- **Authorization**: the reserved cases of `authz_test.go` go; a wide and a group `publish` and
  `promote` reach a core name.
- **Release**: a publication under a core name with a wide grant lands in a channel without a
  rule, writes the rule and the shadow; with a rule for another source it is refused, whatever
  the grant; a distributor's publisher publishes `httpfs` into the catalogue and is refused on a
  channel's route; question 2's refusal before a lazy mirror's first build, lifted by a rule.
- **Follows and `*`**: a core name skipped with its message, taken from a `duckdb-core` source,
  taken by a rule naming the source; a community name taken; the insert's check under its locks
  with a version registered meanwhile.
- **Upstreams**: `httpfs` listed on a `repository` upstream without a flag; the bootstrap's diff
  without `allow_reserved`.
- **Versions**: registration with names a tenant has releases under succeeds; the events.
- **Config**: `reserved.community_sync` refused as unknown.
- **API and CLI**: the routes `404`; the commands and flags unknown; the audit coverage test.
- **Console**: the server screens without the list; the entry form.
- **End to end** (replaces `e2e/reserved_test.go`): the version registered with its sources'
  core names (`legacy_parser` among them); a wide-grant publisher publishes a build under a core
  name into `prod`, DuckDB installs it `FROM` the channel; the tenant's passthrough channel
  answers `404` for the name; a second publisher under the same name is refused.
  `TestAutoloadIsCoreOnly` stays as it is.
- The deploy scripts lose the named `httpfs` grant and are run on kind.

## Delivery

Two pull requests.

| PR | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | The server: the migration; `core_names`; `authz`, `release`, `upstream`, `tenants`, `attachment`, `api`, `cmd/kista`, `config`, `bootstrap`; `internal/reservedsync` and the seed lists; the package rename; the tests and the end-to-end case; the deploy scripts; `upgrading.md` | 250 of code, 450 of tests | 1,900 of code and lists, 1,000 of tests |
| 2 | The console (screens, tests, end to end); the docs pages; the amendments below | 80 of code, 250 of docs | 350 of code and tests, 350 of docs |

About 330 lines of code and 450 of tests written, 2,250 of code and lists and 1,000 of tests
removed. Without questions 1 and 2, PR 1 writes about 80 lines fewer and reads `core_names` in
two places instead of three.

- PR 1 is one piece: the bit, its callers and the tables cannot go apart.
- Before spec 0050's phase 6, which then starts from `metadata.community.*`.
- **Enterest**: its kista's configuration drops `reserved.community_sync` if set; its bench
  scripts drop `reserved add` and named grants on DuckDB's names; its forms drop
  `allow_reserved`. Nothing in its API client changes besides those members.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0030 | superseded by this spec. Part 1's tables, sources, administrator's names, intake learning and lookup go; a version's core extensions, `kista duckdb core-extensions` and the generator stay. Part 3 goes. The distribution admins are spec 0037's |
| 0001 | "Shadowing": names are not reserved; a channel's rule holds a name; the tenant shadow stands |
| 0003 | `version add` takes core extensions as a fact; no `-force` |
| 0007 | the `reserved-names` routes go; `shadows` is `core` or `upstream`; a version's `force` goes |
| 0008 | "Reserved names" goes: `publish` and `promote` reach every name; the lists are no seed; `make reserved` is `make aliases` |
| 0009 | "Reservation and shadowing": an upstream's name is not reserved in the tenant; it is held in its home channel (question 2); `allow_reserved` goes; `*` skips core names only; the shadow reads `core_names` |
| 0010 | the `reserved.*` events go; `version.core`; `upstream.change` |
| 0014 | a bundle's intake reserves nothing; a plan's entries carry no `allow_reserved` |
| 0015 | the Reserved names screen and the entry's override go |
| 0017 | a group's `publish` and `promote` reach every member |
| 0019 | the tables a deletion leaves: `core_names` |
| 0023 | a publication into a channel: the grant, then the channel's rule; no named grant for DuckDB's names |
| 0024 | the bootstrap's entries have no `allow_reserved`; `core_extensions` stays |
| 0031 | "Reserved names stay" (line 119) goes: the source rule alone decides |
| 0033 | a distributor's publisher publishes any name; a follow's limits are a core name (question 1), another source's use, another follow's offer, an upstream's list; the landing transaction's reservation check goes |
| 0034 | reservations per type are history; `core_names` has no type |
| 0036 | `distributorMay` is the name's grammar only; no metadata is blanked for a reserved name |
| 0037 | "not reserved server-wide" goes from the distributor's rules; the distribution admin's read of `GET /api/v1/reserved-names` goes; the follow's skip of an upstream-listed name stands |
| 0039 | a discovered name passes the grammar, the aliases and the core names |
| 0044 | the community sync's row becomes phase 6's pass, `metadata.community.url` |
| 0050 | phase 6 reads `metadata.community.url` at `metadata.community.interval`; "reserving names stays the sync's own switch" and "names are still reserved" go; the 0030 row reads "the tarball has one reader" |
| 0051 | `reserved …` leaves the `kista admin` table; "Before the tag" keeps its core names line |

## Alternatives considered

- **No list at all.** `version add` takes no names; a shadow is recorded only for a name a
  passthrough upstream lists, and again when a name enters such a list; nothing knows `httpfs`
  is DuckDB's. It removes the registration step, 120 more lines and the recipes' `core-extensions`
  calls. It needs a new check when a passthrough entry is added, leaves question 1 with no
  answer, and phase 6 brings the names back as `core_descriptions`. Question 3.
- **Keep the tables, drop only the authorization rule.** The community names, the sync and the
  sources would be kept for nothing.
- **Keep the rule for upstream-listed names only.** `Resource.Reserved` and its eleven callers
  would stay for one case the channel's rule covers better.
- **Write a rule when an entry is listed.** It answers question 2 too, but makes rules for names
  no build exists for, in every mode, and a removal would have to tell them from an
  administrator's.
- **Edit migration 0030 to stop seeding.** A store that ran it would differ from one that did
  not.

## Open questions for the owner

1. **Does a follow, and a `*`, keep skipping DuckDB's core names?** Recommended: yes, as
   drafted. The list stays for the shadows anyway, the checks exist, and a tenant that wants a
   source's `httpfs` writes one rule. Without it a follow takes a distributor's or a remote's
   `httpfs` in a tenant that uses the name from no other source.
2. **Is an upstream's listed name held for it in its home channel before its first build?**
   Recommended: yes, as drafted (15 lines in `checkSource`). Without it a wide `publish` can take
   a lazy mirror's name before the first client asks for it.
3. **Do a version's core names stay at all?** Recommended: yes. The first alternative is the
   other answer; it is smaller for an operator and larger in this change.
4. **Community names get no protection of any kind.** Recommended: accept. A tenant's publisher
   or a followed source may hold `h3`; DuckDB never autoloads a community name.

## Follow-ups

- Whether DuckDB's autoload loads an extension an explicit `INSTALL … FROM` left in the extension
  directory: one end-to-end case at the pin, to settle the wording in `security.md`.
- `core_extensions` could become optional at registration once nothing but descriptions and
  shadows read it.
- A channel setting "arrivals write no rule" (a channel whose every name is chosen by an
  administrator), if a tenant asks for it.
