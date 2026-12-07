# Spec 0053: One catalogue: sources into the catalogue, the catalogue into channels

- **Status**: draft (the owner's decisions of 2026-12-07 and three reviews applied)
- **Date**: 2026-12-07
- **Author**: vgsml, Claude

## Summary

A kista server has **one catalogue**. Everything enters it from a **source**: an upstream (a
mirror of DuckDB's core or community repository, of Enterest, of any repository) or a **tenant
publishing its own extensions**. An entry is (source, name).

A **tenant** is its channels, the rules that fill them from the catalogue, one publisher (the
tenant itself, with its request-signing keys) and its grants. kista also stores, per tenant, what
a server administrator writes there: licences and report visibility. Upstreams are the server's.

A build reaches a channel only by the channel administrator's rule. Everything built for another
way goes: the distributor in a tenant, distribution admins, licence managers, upstreams and
several publishers per tenant, publication and promotion into a channel, an upstream's home
channel, feeds, statements, document issuers, the licence relay.

An organisation's own kista and Enterest's hosted kista run the same code. kista is unreleased:
nothing is kept for compatibility. Applied migrations are not edited.

### Decisions (2026-12-07)

The owner's:

- "Everything must be simple: upstreams into the catalogue, from the catalogue into channels.
  Upstreams: mirrors of core, community, Enterest, any repositories; developers publish their
  extensions." "The catalogue is source + name. It gets into a channel by a rule the
  administrator sets."
- "The catalogue can be shared in a kista across all tenants, and licences and reports are per
  tenant."
- **A tenant is exactly**: its channels and their rules; one publisher, the tenant itself as a
  source, its signing keys (spec 0023) managed by its administrators; its grants. There is no
  server-level publisher. An administrator's upload by hand is a publication by that tenant. A
  server administrator posting a build names an existing source.
- Upstreams and their credentials are the server administrator's. Spec 0049 is simplified.
- Any tenant may take any catalogue entry. A paid extension is limited by the tenant's licence.
- Every tenant sees every catalogue name and description.
- No private source in the hosted kista: "if they need private extensions, let them run their
  own kista and publish there."
- A report is stored once, with its build. Visibility is per (tenant, source, name), set by a
  server administrator only.
- Statements and attestation keys go: "remove, we trust the source."
- **The index (spec 0050) is built per caller view.** A tenant's view carries that tenant's
  licences (in the name's part) and the reports it sees (in the build's info). A mirror takes
  licences and reports only from the index. The licence relay goes. `<prefix>/-/licenses/<name>`
  stays for DuckDB clients.
- In an own kista, what an upstream brings for licences and reports goes to every tenant.
- Usage forwarding and the expected holder (spec 0028): "remove both".
- A tenant's administrator blocks a body, yanks a release and sets a manual rule in the tenant's
  channels. A source's take-back is server-wide; only a server administrator lifts it.
- A follow of a source takes any name. No reserved names, no skips (spec 0052).
- **A deleted tenant as a source**: its versions stay in the catalogue and in the channels that
  took them; no new versions; the source is marked removed; a server administrator may take
  versions back. Rows bind a source by id: a new tenant of the same name is another source.
- **Migration: a clean store only.**
- The per-tenant limit on catalogue bytes goes. No hardcoded limits: settings.
- Enterest adds per organisation: licence holder, report recipient, billing. Not kista's.

Taken in drafting and review, following the owner's decisions (not the owner's own):

- A build of a version that has a taken-back build is refused at intake until the take-back is
  lifted.
- `catalogue.max_bytes` is one setting for every source.
- The verb `publish` goes: a tenant publishes with its signing keys or an administrator's
  token.
- A removed upstream's row stays as a tombstone (id, name, removed), as a deleted tenant's does.
- A publishing tenant sees its own source's events in its own event stream; they are server
  events too.
- Everything else in Design.

## Problem

Checked in the code at `2de5c59`.

- **The catalogue is per tenant, so every source is configured, fetched and stored per tenant**
  (`Build.TenantID`, `internal/store/releases.go:69-70`; `internal/store/entities.go:42`).
- **A distributor therefore publishes into every tenant**, and kista carries a layer for it: the
  `distributor` mark, distribution admins, a minimum hold, withdrawals for marked publishers
  only, limits that exempt them, statistics summed over tenants
  (`internal/store/distributors.go`, `internal/release/distributors.go`,
  `internal/store/distributorstats.go`, `internal/stats/distributor.go`; 722 lines naming a
  distributor in 52 Go files outside tests).
- **The same source is ordinary in an own kista**: `upstream:<name>`, with its licences relayed
  and its take-backs applied. Two code paths do one job. A hosted tenant cannot use the ordinary
  one: egress never fetches the deployment's own host (`internal/egress/client.go:219`).
- **Channels are filled past the catalogue.**
  - Every upstream ingests into a home channel (`internal/store/upstreams.go:74`,
    `internal/release/ingest.go:67`); its rule has no mode (`internal/store/rules.go:36-37`).
  - A build is put straight into a channel (`internal/api/api.go:834-837`,
    `internal/release/release.go:244`).
  - A release is copied between channels (`api.go:842-844`, `internal/release/publish.go:36`).
- **A delay is set in four places** (`api.go:812`, `:886`, `:888`, `:918`).
- **Licences carry rules for a writer that should not be there**: licence managers (0029), the
  expected holder (0028), the licence-key mark (0021), the distributor's-entry lock and
  cross-entry `older` (0037), public-serving warnings (0035 phase 2).
- **Each thing a mirror takes has its own transport**: binaries by path, licences by relay
  (`internal/licenses/relay.go`), documents by feed, names and take-backs by dash routes.

## Design

### The model

```text
sources                          the catalogue (the server's)      a tenant
  upstream (the server's)   -->   entry (source, name)        -->   channel <- rules
  a tenant publishing             builds, metadata, documents       publisher keys, grants
                                  take-backs                        licences, report visibility
```

| Concept | Meaning |
| --- | --- |
| **Source** | `upstream:<id>` or `tenant:<id>`; shown by name. Bound by id everywhere. |
| **Catalogue entry** | (package type, source, name): its builds, metadata, documents. One per server; a body stored once. |
| **Rule** | A channel's decision: a name from a source, `auto` or `manual`; or every name of a source (a follow). The only way a build is released. Docs and the console say "rule" for both. |
| **Tenant** | Channels (keys, DuckDB versions, order, delay), rules, decisions, blocks, publisher keys, issuers and grants, licences, report visibility, statistics, events. |

### Sources

- **An upstream** is made by a server administrator and fills the catalogue only. No home
  channel.
  - **Eager**: listed names, its platforms, and the DuckDB versions served by any channel of
    its package type in an active tenant.
  - **Lazy and pull-through** (spec 0032): fetched when a channel whose rule selects it is
    asked, admitted per asking tenant. The shares (`internal/upstream/pull.go:27-30`) become
    settings.
  - **Bundle**: filled by imports, a server administrator's act.
  - It keeps the switch "apply this remote's take-backs".
- **A tenant publishes as itself**, by a request signed with one of its keys, or by its
  administrator's token (the upload by hand):
  - builds: `POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds` (exists, `api.go:783`);
  - metadata: `PUT …/tenants/{t}/catalogue/extensions/{ext}/meta`;
  - documents: `POST …/tenants/{t}/extensions/{ext}/attachments` (exists, `api.go:707-710`),
    every kind;
  - keys: `…/tenants/{t}/publisher-keys` (today's `publishers/{name}/keys`), its
    administrators';
  - `GET …/tenants/{t}/whoami` answers a signed request with the source and the key. A key
    holds no grant.
  - The signed statement names method, path and body, not the host (spec 0023). The tenant is
    in the path, so a request for one tenant is no request for another. Unchanged.
- **Credentials** are the server's (below).
- **Visibility** stays per build: from the publish request, or the upstream's setting for
  mirrored builds. A release made private no longer narrows the build (`NarrowBuild`,
  `internal/store/releases.go:598-603`, goes). `private` protects against callers outside
  tenants only: any tenant may take a private build into its channel.
- **Intake** consults no tenant's block.

### The catalogue

- **A build's lifetime is the catalogue's.** Releases never change membership. A build goes by
  its source's take-back or purge (the source, or a server administrator), or by the trim. A
  tenant's purge, retention (spec 0042) or deletion frees nothing shared; a purged slot is a
  fact of its channel.
- **The trim** is server-wide and set: `catalogue.keep_landed` (today's constant `KeepLanded`,
  `internal/release/entries.go:28`), and `catalogue.max_bytes` per source
  (`internal/config/catalogue.go:7`), one setting for every source, which counts every body
  of the source. When full, the
  least recently used body no release holds is evicted.
- **Take-back.** One row per build taken back. A source withdrawing a version marks every build
  of it. A tenant takes back its own; a mirror applies its remote's; a server administrator
  any. A taken-back build is served nowhere and placed nowhere, and a later build of its
  version is refused at intake. Lifting (a server
  administrator) deletes the row; placements return by rules or by hand. The fan-out to
  channels is a resumable pass and never fails on a deleting tenant.
- **Removing a publisher key** may take back every build published with it since a time
  (`?take_back_since=`). This replaces `purge_held`.
- **Removing a source** (an upstream, or a tenant's deletion): its releases stay in channels;
  its builds stay; no new ones; rules and follows of it go; its licences and visibility rows
  go. Its row stays as a tombstone (id, name, removed).
- **Documents** are of one kind, the source's. A row is (source, package type, name, body
  hash), without a tenant. A tenant sees a document when:
  - it is the source; or
  - a (tenant, source, name) visibility row exists, written by a server administrator
    (`PUT`, `DELETE /api/v1/tenants/{t}/documents/{source}/{ext}`); or
  - the document came through an upstream: the remote's index filtered it already.

  Reports are listed in token (install) views of the index and the API only, never in the
  public variant. A tenant's routes read what it sees and write its own source's documents; the
  block routes list its own source's only.
- **Storage.** One domain, `default`, for bodies, icons, documents and upload chunks.

### A tenant

- **Rules**: `PUT …/channels/{c}/sources/{name}`; `PUT …/channels/{c}/follows/{source}`
  (`internal/release/follows.go`, without its skips); `POST …/releases/place`.
- **Placing by hand.** A channel's administrator places any available version under a rule. A
  `promote` holder places a version that is live in the previous channel of the order (spec
  0043). The console's Promote does that.
- **One delay**: the channel's (`…/channels/{c}/hold`).
- **A passthrough channel** has exactly one follow, of a `duckdb-core` upstream. Checked at the
  channel's creation: the upstream is eager and public, no delay. Changing or removing that
  upstream is refused while a passthrough channel uses it.
- **Blocks** act at placement and serving, in their tenant.
- **Licences** per (tenant, source, name), as spec 0035. Written by the tenant's administrators
  and server administrators. Every build's key block is recorded. An earlier `iat` never
  replaces a later one in the same entry.
- **Grants**: `install`, `admin`, `promote`, `audit`. `publish`, `feed`, `license`,
  `distribute` go.
- **Limits**: `channels`.
- **Deleting a tenant**: the reaper deletes its rows only: channels, releases, rules, follows,
  decisions, blocks, licences, visibility rows, publisher keys, issuers, grants, statistics,
  events. Never a body or a build.

### Credentials (spec 0049, simplified)

- **Stays**: the `client_credentials` row with `private_key_jwt`, "check now", the bounds on the
  token endpoint's answer (`internal/credential/tenant.go`, `internal/api/credentials.go`).
- **Changes**: rows are written by a server administrator at `/api/v1/credentials`, with no
  restart. The file's entries stay, for the bootstrap. One name space: a row is refused when an
  entry has its name. `allow_public` per credential.
- **Goes**: the `client_keys` table and routes (`api.go:729-731`), `tenant:<name>`,
  `upstreams.tenant_credentials_public`, `ClientKeys.tsx`. The server has one client key, a
  setting that names a signer.

### API and what a tenant reads

- **A tenant's reads stay under `tenants/{t}/catalogue…`**, verified as a tenant token
  (`api.go:530-548`). Every entry's names, summary, icon, versions and source. Rules, delays
  and "where released" only for the reader's channels; a channel's administrator, its channels.
- **The server's**: `/api/v1/catalogue…`, `/upstreams…`, `/credentials…`: a server
  administrator's reads and writes.
- **Statistics**: per tenant as today. One read by source for a server administrator:
  `GET /api/v1/stats/downloads?source=`.
- **Events.** A source's events (runs, publications, metadata, take-backs) are server events;
  a publishing tenant also sees its own source's in its own stream. A
  tenant gets one event per effect in its channels (one `catalogue.withdrawn` per affected
  tenant), naming no other tenant or principal. A server administrator's write into a tenant (a
  licence, visibility) is an event in that tenant.
- **CLI**: `kista admin upstream`, `credential`, `catalogue` take no tenant; `publisher` becomes
  `tenant publisher-key`.

### Serving

Per channel, unchanged for DuckDB. The index per view: a token view's parts carry the tenant's
licences, its infos the documents the tenant sees. `-/licenses/<name>` stays; `-/licenses` (the
list a downstream read), `-/usage` (daily), `-/names`, `-/revocations` go.

### Bundles (spec 0014)

An import fills the catalogue: a server administrator's. Its licences and documents go to every
tenant, as an upstream's. An export of a channel carries what the channel's index shows its
tenant. A plan's DuckDB versions are the server's. The manifest keeps `tenant` for the exported
channel. The rework lands with the home channel's removal.

### Hosted Enterest and an own kista

| | Hosted | An organisation's own kista |
| --- | --- | --- |
| A developer's builds | the developer organisation's tenant publishes | an upstream of the organisation's Enterest channel |
| Metadata, documents, take-back | that tenant, once | from the index |
| Licences, report visibility | Enterest writes per tenant | from the index, to every tenant |
| Into a channel | the tenant's rule | the tenant's rule |

### What goes

| What | Where | Replaced by |
| --- | --- | --- |
| Reserved names, tenant shadows | spec 0052 | nothing |
| The distributor layer: the mark, distribution admins, `distribute`, `publisher-id:`, `removed_distributor_publishers`, `distributor-hold`, `distributors-entry`, `publisher-taken`, signed catalogue reads | `internal/store/distributors.go`, `internal/release/distributors.go`, `internal/tenants/publishers.go:43-85`, `:239-287`, `:333-421`; `api.go:563-600`, `:888-892` | a tenant publishing |
| Publishers as rows; `publish` grants; holds on publishers and upstreams; `purge_held` | `api.go:876-886`, `:918`; `internal/store/holds.go:38-62` | the tenant's keys; the channel's delay; take-back |
| Distributor statistics and their settings | `internal/store/distributorstats.go`, `internal/stats/distributor.go`, `api.go:873` | the read by source |
| Licence managers; the expected holder; the licence-key mark; the distributor's-entry lock; `older` across entries; public-serving warnings | `api.go:563`, `:686`, `:882`; `internal/tenants/holder.go`; `internal/release/licensekeys.go:25-58`; `internal/licenses/licenses.go:39-58`, `:452-589`; `internal/store/publicwarnings.go` | `older` within an entry |
| The licence relay, `license_syncs`, `…/upstreams/{name}/licenses…`, `-/licenses` as a list | `internal/licenses/relay.go`, `api.go:940-941`, `internal/serve/licenses.go` | the index |
| Usage forwarding, `-/usage` (daily) | `internal/usage/forward.go`, `api.go:919`, `usage_received`, `usage_forwards` | nothing |
| Feeds, the relay, `feed`, attestation keys, statements; spec 0050's document issuers and push route | spec 0050's "What is removed"; `internal/statement`; `api.go:722-745` | a source's documents |
| `-/names`, `-/revocations`; blocks and yanks per upstream | `internal/serve/names.go`, `revocations.go`; `upstream_blocks`, `upstream_yanks` | the index; take-back |
| The home channel; the rule without a mode; publication and add into a channel; the source `tenant`; promotion | `upstreams.channel_id`; `internal/store/rules.go:36-37`; `api.go:834-837`, `:842-844` | rules, placement |
| Upstreams per tenant; `client_keys`; `tenant:<name>` | `api.go:729-738`, `:906-926` | the server's |
| Limits `bytes`, `upstreams`, `publishers`; a tenant's storage domain; `NarrowBuild`; the constants `KeepLanded`, `pull*` | `internal/store/limits.go`; `internal/release/entries.go:28`; `internal/upstream/pull.go:27-30` | settings |
| A tenant's auditor reading publishers and upstreams (spec 0040) | `api.go:876-909` | publisher keys; the server's routes |
| Bootstrap: `upstreams` with a channel, publishers, publish grants | `internal/config/bootstrap.go:31-33`, `:439-587` | rules, follows, the tenant's keys |
| Deploy: Helm values, Azure (Bicep, the Marketplace form, the managed-app script), AWS Terraform, the three recipes, the kind run | `deploy/` | the same, as rules |
| CLI: `publisher`, `publisher key`, `publisher hold`, `license-keys`, `distributor`, `tenant holder`, `tenant distributor-hold`, `feed`, `attestation-key`, `client-key`, `upstream usage`, `upstream licenses`, `catalogue withdraw` per tenant, `release promote`, `bundle … -feed` | `cmd/kista/admin.go` | `tenant publisher-key`, `catalogue take-back`, `release place` |
| Console: `Publishers.tsx`, `Holds.tsx` but the channel's, `Feeds.tsx`, `ClientKeys.tsx`, `AddBuild.tsx` into a channel, `Promote.tsx` as a copy, the limits but channels; their tests; e2e `distribution.spec.ts`, `pipeline.spec.ts` | `web/console` | Upstreams and Credentials at the server; keys under Access |
| Wire fixtures: `feed-*.json`, `attestation-keys.json`, `names.json`, `revocations.json`; `plan.json` and `bundle.kbundle` made again | `testdata/wire/1` | the index's |
| E2E: `distributors_test.go`, `relay_test.go`, `names_test.go`, `revocations_test.go`, `licensesources_test.go`, `reserved_test.go`; `holds_test.go` and `publish_test.go` rewritten | `e2e/` | cases in Testing |
| Docs: `publishing.md`, `upstreams.md`, `catalogue.md`, `licensing.md`, `attachments.md`, `access.md`, `concepts.md`, `configuration.md`, `api.md`, `console.md`, `security.md`, `storage.md`, `administration/commands.md`, `tenants-and-channels.md`, `deployment/*` | `website/docs` | rewritten in the phase that changes them |

### What stays

Signed requests (0023). Mirrors: eager, lazy, pull-through, passthrough, bundles. Entries,
metadata, icons. Rules, follows, placement, decisions, retention, the order. Licences per entry
and `-/licenses/<name>`. SDK usage reports per tenant. Blocks. Statistics, events. Tenant
lifecycle. Issuers, grants, groups. Egress hosts. The index. The mount contract.

### Data model and migration

New migrations, three dialects, `min_reader` raised to the migration's number.

- **Become the server's** (lose `tenant_id`; `TestReapCompleteness` lists them as not a
  tenant's): `builds`, `build_license_keys`, `entry_meta`, `upstreams`, `upstream_*`,
  `blobs` claims, `icon_claims`, `attachments`, `bundle_imports`, `bundle_uploads`,
  `bundle_upload_chunks`, `credentials` (from `tenant_credentials`).
- **New**: `taken_back (build_id, by, reason, at)`; `tenant_documents (tenant_id,
  package_type, source, name)`; a removed mark on a source's row.
- **`attachments` drops**: `tenant_id`, `issuer`, `issuer_id`, `key_fp`, `statement`,
  `signature`, `seq`, `feedable`, `supersedes`, `narrowed`, `source_origin`, `issued_at`,
  `valid_until`, `origin`; gains `source`, `package_type`, `name`.
- **Dropped**: `publishers` (keys bind the tenant), `client_keys`,
  `removed_distributor_publishers`, `distributor_weeks`, `distributor_weeks_done`,
  `withdrawn_versions`, `upstream_blocks`, `upstream_yanks`, `license_syncs`,
  `usage_received`, `usage_forwards`, the feed and statement tables, `attestation_keys`,
  `upstreams.channel_id`, `upstreams.hold_seconds`, `tenants.holder_id`,
  `tenants.distributor_hold_seconds`, `tenants.storage_domain`, the limits' columns but
  `channels`.
- **Stay per tenant**: `channels`, `releases`, `channel_sources`, `channel_follows`,
  `decisions`, `blocks`, `licenses`, `publisher_keys`, statistics, events.

**A clean store only.** The lift's migration refuses a store that holds any upstream, publisher
or build: "start from a fresh store". No conversion. One test.

### Delivery

Each phase is pull requests with their reviews, docs and end-to-end case; `main` is green after
each. Counts are rough, tests included. Phases 4 and 5 are the least certain: `tenant_id` is in
419 Go lines outside tests and 617 in tests, and the upstream tests (11,700 lines) are built on
a tenant's upstream with a home channel.

| Phase | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | Spec 0052 | 500 | 5,500 |
| 2 | The distributor layer, distributor statistics, licence managers, the expected holder, the licence-key mark, the entry lock, `older` narrowed, public-serving warnings, usage forwarding | 400 | 9,500 |
| 3 | Feeds, the relay, statements, attestation keys. `statement.Timestamp` and `MemberNames` move to `internal/info` | 500 | 13,000 |
| 4a | Rules only, on today's per-tenant model: store and `release`: no home channel, no rule without a mode, no add or promotion into a channel, one delay, passthrough as a follow, placement by `promote` | 2,500 | 4,000 |
| 4b | `upstream`: runs, lazy, pull-through and bundles fill the catalogue; the matrix; its tests rebuilt | 5,000 | 7,000 |
| 4c | API, CLI, console, bootstrap, deploy templates and recipes, docs | 2,500 | 3,500 |
| 5a | The lift, store: the migrations and the clean-store check, `tenant_id` dropped, one domain, the collector, the reaper, the trim's settings | 3,000 | 3,000 |
| 5b | Services: upstreams and credentials at the server, a tenant as a source, take-back, documents and visibility, the build's lifetime, events | 4,000 | 4,000 |
| 5c | API, CLI, console, docs; the read by source | 2,500 | 2,500 |
| 6a | The index per view: licences in parts, documents in infos (token views) | 1,500 | 0 |
| 6b | The index pass in every mode: names, take-backs, metadata, icons, documents, licences. `-/names`, `-/revocations`, the licence relay go. E2E: a kista mirroring a kista | 3,500 | 3,000 |
| 6c | Bundles carry the index; fixtures made again. E2E: an own kista, a bundle, a site | 1,200 | 600 |
| 6d | Derived metadata for community and core | 1,200 | 0 |
| 6e | The skew test | 600 | 100 |
| 7 | The docs sweep; the amendments below | 800 | 800 |

- **Gaps, accepted.**
  - From phase 3 to 6b a mirror of a kista brings no documents, and a bundle carries none.
  - Until 6b a mirror's take-backs come through `-/revocations` and its licences through the
    relay, as today; 6b replaces both in one pull request.
- **In flight.**
  - PR #203 merges now.
  - Spec 0050's phase 2 serving lands now without documents (root, parts with metadata, icon,
    revoked rows and builds, infos without documents, icon artifacts) and is re-keyed in 5.
  - Spec 0051's PRs 1 (DuckDB v2.0.1), 2 (the short form) and 5 (the host repository) are
    independent and may land before; PRs 3, 4 and 6 after phase 5.
  - Spec 0049's PR 3 is not built; its screens are 5c's.
  - Spec 0047 lands after 5c: it freezes the final menu's ids.
- **Enterest stays pinned** to the kista commit before phase 1 until phase 5 lands, then moves
  in one step, spec 0052's items included.

**For Enterest** (its repository; a list, not a design):

- A developer organisation publishes through its own tenant. No Enterest publisher, no
  publisher hold, no fan-out per customer tenant (`worker/distribution.go`,
  `internal/kista/publishers.go`, `catalogue.go`, `meta.go`).
- A customer's choice is its tenant's rule: "add to my organisation" writes the rule.
- Provisioning: no holder, no reserved names (`ReservedNames`), limits `channels`. Plans lose
  the bytes, upstreams and publishers levers.
- Licences and report visibility: written per tenant with the server token. No licence
  manager, no feed, no issuer, no push.
- Install counts: the read by source in place of `DistributorDownloads`.
- Deleting an organisation: its tenant's versions stay, as the owner decided.
- The tenant watch reads issuers, audiences, grants, groups and publisher keys.
- Egress terms for customers' hosts are moot: a tenant adds no upstream.
- "Connect your own kista": a server credential and one upstream.

**For the developer kit**: ci-tools' `kista_publish.py` and the extension template publish into
the catalogue as the tenant, and drop the channel route.

## Security

- **A tenant can no longer** add an upstream or a credential, put a build into a channel that
  no source brought, or lift a source's take-back.
- **A tenant sees** every catalogue name, summary, icon, version and source; a document only by
  the three rules above; never another tenant's channels, rules, releases, licences, visibility,
  blocks, keys, grants, people, statistics or events.
- **`private` is not a wall between tenants.** Any tenant can take a private build into its
  channel and serve it to its `install` holders. A paid build is protected by its licence; the
  threat model is the honest user (spec 0012).
- **A follow trusts its source with any name.** Accepted: a channel that follows a whole source
  serves whatever that source names, `httpfs` included.
- **Residual leaks, accepted.** A lazy fetch's time tells whether another tenant asked first.
  The eager matrix's DuckDB versions tell that some tenant serves one. A first install answers
  `200` or `503` by what the server already holds.
- **The server administrator holds** every upstream, credential and take-back, and writes
  licences and visibility into tenants. A tenant holds its own keys: a stolen key reaches other
  tenants' channels only through their rules, after their delay, and its builds are taken back
  once.
- **Storage isolation between tenants goes** (spec 0005): one domain.
- **Fail closed.** A taken-back build is served nowhere. No rule, nothing served. The migration
  refuses a store that is not clean.

## Testing

- The store suite on three dialects: the clean-store refusal; `TestReapCompleteness`; the trim
  and eviction; take-back and lift.
- Go tests: a second tenant reads the catalogue and none of the first's rows; a tenant writes
  only its own source; a build is released only by a rule; a tenant's purge and deletion free
  no build; a take-back reaches every tenant and skips a deleting one; the three document
  rules; reports absent from public views; the matrix; passthrough's checks.
- End to end with the pinned DuckDB: two tenants take one entry, one with a licence; an own
  kista mirrors a channel and gets its licences and reports from the index; a bundle and a site.
- `TestWireFixtures` at every phase.

## Changes to earlier specs

| Spec | Change |
| --- | --- |
| 0001 | The model |
| 0005 | One storage domain |
| 0006 | `publish` and `feed` go; a publisher key holds no grant |
| 0008 | Publication into the catalogue only, as the tenant; promotion goes |
| 0009 | An upstream is the server's, without a home channel; shadows go; pull shares are settings |
| 0010 | Source events are server events; the read by source |
| 0011 | Feeds, statements, attestation keys go; documents are a source's |
| 0012 | The relay and usage forwarding go; licences travel in the index |
| 0013, 0020, 0024 | Chart values, recipes and bootstrap express rules, follows and the tenant's keys |
| 0014 | An import is the server's; an export carries the channel's index; feeds go |
| 0016 | The collector and the trim are server-wide; a tenant's purge frees nothing shared |
| 0019 | The reaper deletes a tenant's rows only; its source stays, removed |
| 0021 | The licence-key mark goes |
| 0022 | The kit publishes into the catalogue |
| 0023 | One publisher per tenant: the tenant |
| 0028, 0029, 0030, 0037 | Superseded |
| 0031, 0033 | The catalogue is the server's; the rule without a mode, the source `tenant`, source holds, phase B go |
| 0032 | Lazy fetches fill the catalogue, admitted per asking tenant |
| 0034 | The eager matrix by package type, server-wide |
| 0035 | Phase 2 goes; `older` within an entry |
| 0036 | Metadata by the entry's source; phase 2 goes |
| 0038 | The limit `channels` only |
| 0039 | Dash routes go; blocks per upstream become take-backs; lifted by a server administrator |
| 0040 | A tenant's auditor reads publisher keys, no upstreams |
| 0041 | The catalogue read is filtered to the reader's channels |
| 0042 | Retention retires and purges releases, never builds |
| 0043 | Promote is a placement from the previous channel |
| 0045 | Superseded but the `report` kind and its page |
| 0046 | The rules for feeds, statements and the relay go with them |
| 0049 | Rows at the server; one client key as a setting; `client_keys`, `tenant:<name>`, PR 3 go |
| 0050 | The index stays (root, parts, infos, artifacts), built per view with licences and documents. "Issuers, and whose word a key is", "Documents pushed by an issuer" and "Usage going back" are superseded |
| 0052 | Absorbed as phase 1 |

## Alternatives considered

- **A hosted tenant mirrors Enterest's tenant on the same server**: a credential, a run and a
  copy per tenant.
- **Server-level publishers**: a second kind of source with no owner but the operator. The
  tenant is the publisher.
- **Converting per-tenant stores**: guesswork across tenants. A clean store.
- **The lift before the rules**: every bypass path would be lifted, then removed.
- **Report visibility per document**: a write per build and tenant.
- **A delay per rule**: the channel's does it.

## Open questions for the owner

None.

## Follow-ups

- Federation at the source in place of a client key.
- Popularity in the catalogue.
