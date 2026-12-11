# Spec 0053: One catalogue: sources into the catalogue, the catalogue into channels

- **Status**: accepted (2026-12-07; the owner's decisions, three reviews and a re-review applied); phases 1 (spec 0052), 2, 3, 4a, 4b, 4c and 4d implemented; phase 5a implemented: 5a-1 (the settings), 5a-2 (one storage domain and the limits), 5a-3 (the publishers become the tenant's keys) and 5a-4 (the sources and the catalogue lifted); phase 5b implemented: 5b-1 (a tenant as a source: take-backs, the build's lifetime, the keys setting, no `publish` verb), 5b-2 (documents and their visibility), 5b-3 (server licence rows), 5b-4 (credentials at the server), 5b-5 (every tenant reads every source) and 5b-6 (upstreams and bundles at the server); phase 5c in progress: 5c-1 (one label for a source, a deleted tenant's builds, what kista says), 5c-2 (the server's reads: downloads by source, the channels taking an upstream), 5c-3 (the catalogue for a channel's administrators), 5c-4 (the CLI's server forms), 5c-5 (the bootstrap: what a channel takes), 5c-6 (the bootstrap: server credentials, the tenant's keys, a section without a tenant), 5c-7 (the console: credentials and the paste), 5c-8 (the console: take-backs, the channels taking an upstream, the server's reports) and 5c-9 (the console: a tenant's area and its final sections) implemented, the deploy files and the docs' history to come in spec 0051's PRs 3 and 6; phases 6a–6e and 7 to come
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
  source, its signing keys (spec 0023) managed by its administrators; its grants. *(The owner,
  2026-12-07: "на уровне тенанта… сама организация делает и добавляет", but in Enterest the
  publication is its own pipeline's, after its review, so there the keys come another way.)* One
  server setting, `publishers.tenant_keys` (on by default), lets a tenant's administrators add
  and remove its signing keys; with it off (Enterest) only a server administrator does, so
  nothing reaches the shared catalogue but what the operator's pipeline signs. There is no
  server-level publisher. An administrator's upload by hand is a publication by that tenant. A
  server administrator posting a build names an existing source *(owner, 2026-12-10: a tenant's, on
  the tenant's route with the server token; an upstream's builds come by its fetch or a bundle only:
  Design, "Sources")*.
- Upstreams and their credentials are the server administrator's. Spec 0049 is simplified.
- **Every key is per package type** (spec 0034; the owner, 2026-12-07: DuckDB extensions today,
  ADBC drivers later): a catalogue entry, a channel, a rule, a licence, a document, its
  visibility and a take-back all carry the type. Only passthrough channels and an upstream's
  DuckDB versions are DuckDB extensions' alone.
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
  channels. A source's take-back is server-wide; only a server administrator lifts it. *(Coordinator,
  review of 5b-1: 5b-1's plan let the source's tenant lift what it took back; reverted, this stands
  for every take-back.)*
- A follow of a source takes any name. No reserved names, no skips (spec 0052).
- **A deleted tenant as a source**: its versions stay in the catalogue and in the channels that
  took them; no new versions; the source is marked removed; a server administrator may take
  versions back. Rows bind a source by id: a new tenant of the same name is another source.
  *(The owner, 2026-12-08: a tenant's name is never reused, as spec 0019 has it, since DuckDB clients
  pin keys by the prefix `https://host/<tenant>/<channel>`; sources still differ by id.)*
- **Migration: a clean store only.**
- The per-tenant limit on catalogue bytes goes. No hardcoded limits: settings.
- Enterest adds per organisation: licence holder, report recipient, billing. Not kista's.

Taken in drafting and review, following the owner's decisions (not the owner's own):

- A taken-back version is never published again; only a server administrator deletes a
  take-back row, by lifting the version (every row of it). A row has no foreign key to a build.
  A take-back binds one source: the same bytes from another source are that source's, and a
  tenant keeps them out of its channels by a block *(coordinator, review of 5b-1)*.
- `catalogue.max_bytes` is one setting for every source.
- The verb `publish` goes: a tenant publishes with its signing keys or an administrator's
  token.
- A removed upstream's row stays as a tombstone (id, name, removed), as a deleted tenant's does.
- A publishing tenant sees its own source's events in its own event stream; they are server
  events too.
- Removing a source keeps its licences and visibility rows, bound to its id.
- Licences an upstream or a bundle brings are server rows every tenant serves; a tenant's own
  licence of the entry wins there while it counts *(coordinator, review of 5b-3)*.
- A release may be public only if its build is public, unless the channel's tenant is the
  build's source.
- The trim applies to upstream sources only.
- Phase 4 is additive until its last pull request.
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
| **Source** | A row of `sources` (id, kind `upstream` or `tenant`, name, removed). Bound by id everywhere; shown as `upstream:<name>`, `tenant:<name>`. Names are unique among live rows only; a route resolves a name to the live source and reaches a removed one by id. A tenant's name is never reused (spec 0019; the owner, 2026-12-08). |
| **Catalogue entry** | (package type, source, name): its builds, metadata, documents. One per server; a body stored once. |
| **Rule** | A channel's decision: a name from a source, or every name of a source (a follow); each `auto` or `manual`. The only way a build is released. Docs and the console say "rule" for both. |
| **Tenant** | Channels (keys, DuckDB versions, order, delay), rules, decisions, blocks, publisher keys, issuers and grants, its own licences, report visibility, statistics, events. |

### Sources

- **An upstream** is made by a server administrator and fills the catalogue only. No home
  channel.
  - **Eager**: listed names, its platforms, and the DuckDB versions registered on the server,
    or the upstream's own list, set by the server administrator. No tenant drives it.
  - **Lazy and pull-through** (spec 0032): fetched when a channel whose rule selects it is
    asked, admitted per asking tenant. The shares (`internal/upstream/pull.go:27-30`) become
    settings.
  - **Bundle**: filled by imports, a server administrator's act.
  - A remote's removals are not applied *(owner, 2026-12-09)*: a remote kista's channel is an upstream like
    any repository, extended with its info (and taking usage reports); nothing is managed across. A
    version removed there is simply no longer synced; what landed from it stays (its cells may still
    hold it, channels keep what they placed; a tenant blocks it, its source or the server takes it
    back here). A take-back is internal to each kista. At most a mirror marks them *(owner, 2026-12-09)*: from
    the remote's index (6b) its administrators see which versions were taken back at the source
    ("taken back at the source" on the entry's versions, with its reason) and decide: block in a channel, or take
    back here when the source is their own. Nothing is applied automatically.
- **A tenant publishes as itself**, by a request signed with one of its keys, or by its
  administrator's token (the upload by hand):
  - builds: `POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds` (exists, `api.go:783`);
  - metadata: `PUT …/tenants/{t}/catalogue/extensions/{ext}/meta`;
  - documents: `POST …/tenants/{t}/extensions/{ext}/attachments` (exists, `api.go:707-710`),
    every kind but `report`;
  - take-back: `POST …/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back`;
  - keys: `…/tenants/{t}/publisher-keys` (today's `publishers/{name}/keys`), its
    administrators';
  - `GET …/tenants/{t}/whoami` answers a signed request with the source and the key. A key
    holds no grant.
  - The signed statement names method, path and body, not the host (spec 0023). The tenant is
    in the path, so a request for one tenant is no request for another. Unchanged.
- **A server administrator writes for any source, naming it**: `PUT
  /api/v1/catalogue/{source}/extensions/{ext}/meta`, `POST …/{ext}/attachments`, `POST
  …/{ext}/versions/{v}/take-back`, and lifts a take-back per version, `DELETE
  /api/v1/catalogue/take-backs?source=&type=&name=&version=` *(coordinator, review of 5b-1)*. It
  publishes a tenant's build on the tenant's route with the server token, `POST
  /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds`: there is no second builds route, and an
  upstream source gets builds only by its fetch or a bundle *(owner, 2026-12-10)*. Such a build
  carries no key fingerprint, so a key's `take_back_since` never takes it back; the server takes its
  version back by name.
- **Visibility** stays per build: from the publish request, or the upstream's setting for
  mirrored builds. A release made private no longer narrows the build (`NarrowBuild`,
  `internal/store/releases.go:598-603`, goes). **A release may be public only if its build is
  public, unless the channel's tenant is the build's source.** `private` protects against
  callers outside tenants only: any tenant may take a private build into its channel.
- **Intake** consults no tenant's block. It refuses when the source's backlog, the stored bodies
  of its builds no release holds, is at `catalogue.max_bytes`, after evicting the upstream's trimmed
  builds *(coordinator, review of 5b-1: released builds count nothing; the owner removed the
  per-tenant bytes limit)*.

### The catalogue

- **A build's lifetime is the catalogue's.** Releases never change membership. A tenant's
  purge of a release, retention (spec 0042) or deletion frees nothing shared; a purged slot is a
  fact of its channel.
- **A purge of a build** is its source's or a server administrator's, and is refused while any
  release holds the build.
- **The trim applies to upstream sources only**: their bodies can be fetched again.
  `catalogue.keep_landed` (today's constant `KeepLanded`, `internal/release/entries.go:28`), and
  under `catalogue.max_bytes` (`internal/config/catalogue.go:7`, one setting for every source,
  bounding its backlog: the stored bodies of its builds no release holds) the least recently used
  trimmed body is evicted at intake. A removed upstream's builds, and a removed entry's or
  platform's, are trimmed whatever `keep_landed` says *(coordinator, review of 5b-1)*, a removed
  entry's or platform's kept while a placing channel's delay lasts *(coordinator, post-PR review of
  5b-1: the docs match the code)*. A publishing
  tenant's builds stay until the tenant or a server administrator purges them.
  `catalogue.max_entries` goes.
- **Take-back.** A row keyed by (source, package type, name, version, platform, body hash),
  with no foreign key to a build: it survives the trim and a purge. A source withdrawing a
  version writes a row for every build of it. A tenant takes back its own; a server administrator
  any; a mirror applies none of its remote's, only marks them for its administrators (6b)
  *(owner, 2026-12-09)*. A taken-back build is served nowhere and placed
  nowhere. **A taken-back version is never published again**: versions are immutable, a fix is
  a new version. Only a server administrator lifts a take-back, per version (every row of it)
  *(coordinator, review of 5b-1: the Decisions' rule, the plan's tenant lift reverted)*;
  placements then return by rules or by hand, and an upstream's cells fetch the version again. The
  channels are bumped in the take-back's transaction; the other tenants' events are a resumable
  pass, at least once, that never fails on a deleting tenant *(coordinator, review)*. A take-back
  binds one source (the same bytes from another source are not taken back: a tenant blocks them);
  a tenant takes back only a version its source has a build of (a tombstone counts), the server
  also one not arrived yet *(coordinator, review of 5b-1)*.
- **Removing a publisher key** may take back every build published with it since a time
  (`?take_back_since=`). This replaces `purge_held`.
- **Removing a source** (an upstream, or a tenant's deletion): its row stays, marked removed.
  Its releases in channels stay; no new ones. A deleted tenant's own builds stay until purged; a
  removed upstream's builds stay only while a release holds them (the trim, above) *(coordinator,
  review of 5b-1)*. Rules and follows of it go. Licences and document-visibility rows stay, bound
  to its id.
- **Documents** are of one kind, about a body of an entry: a row (source, package type, name,
  body hash), without a tenant, recording its writer: the source, or the server. A tenant
  cannot remove or supersede a server-written document, and cannot write the kind `report`. A
  tenant sees a document when:
  - it is the source (a developer sees Enterest's report about its own build); or
  - a (tenant, package type, source, name) visibility row exists, written by a server
    administrator (`PUT`, `DELETE
    /api/v1/tenants/{t}/documents/{source}/extensions/{ext}?type=`); or
  - the document came through an upstream: the remote's index filtered it already.

  Documents are listed in token (install) views of the index and the API only: to a caller whose
  install grant covers the name, or a server administrator. The public view lists none. The block
  routes of documents go *(coordinator, review of 5b-2)*.
- **Storage.** One domain, `default`, for bodies, icons, documents and upload chunks.

### A tenant

- **Rules**: `PUT …/channels/{c}/sources/{name}`; `PUT …/channels/{c}/follows/{source}`
  (`internal/release/follows.go`), with a mode as a named rule has;
  `POST …/channels/{c}/extensions/{ext}/releases/place`.
- **Precedence.** A named rule wins over a follow. Between two follows the first set wins. The
  loser is an event, not a row.
- **Placing by hand** is the manual rule: it needs none set before. A channel's administrator
  places any available version. A `promote` holder places a version that is live in the
  previous channel of the order (spec 0043). The console's Promote does that.
- **One delay**: the channel's (`…/channels/{c}/hold`).
- **A passthrough channel** has exactly one follow, of a `duckdb-core` upstream. Checked at the
  channel's creation: the upstream is eager and public, no delay. A tenant-side change that
  breaks this is refused. A server administrator's change or removal of the upstream proceeds:
  the channel then serves nothing, and an event in the tenant says so.
- **Blocks** act at placement and serving, in their tenant.
- **Licences** per (source, name), as spec 0035.
  - A tenant's own imports are per tenant, written by its administrators and server
    administrators.
  - Licences an upstream or a bundle brings are **server rows that every tenant serves**.
  - A tenant's licence of the same entry wins in that tenant while it counts (within its grace, its
    key not refused and live: spec 0021's rule) *(coordinator, review of 5b-3)*.
  - Every build's key block is recorded. An earlier `iat` from the same issuer for the same
    holder never replaces a later one in the same entry and level.
- **Grants**: `install`, `admin`, `promote`, `audit`. `publish`, `feed`, `license`,
  `distribute` go.
- **Limits**: `channels`.
- **Deleting a tenant**: the reaper deletes its rows only (the per-tenant tables below). Never
  a body, a build, or its source's row.

### Credentials (spec 0049, simplified)

- **Stays**: the `client_credentials` row with `private_key_jwt`, "check now", the bounds on the
  token endpoint's answer (`internal/credential/tenant.go`, `internal/api/credentials.go`).
- **Changes**: rows are written by a server administrator at `/api/v1/credentials`, with no
  restart. The file's entries stay, for the bootstrap. One name space: a row is refused when an
  entry has its name. `allow_public` per credential.
- **Goes**: the `client_keys` table and routes (`api.go:729-731`), the routes
  `tenants/{t}/credentials…` and `tenant-credentials` (`api.go:733-738`, `:929`),
  `tenant:<name>`, `upstreams.tenant_credentials_public`, `ClientKeys.tsx`. The server has one
  client key, a setting that names a signer.

### API and what a tenant reads

- **A tenant's reads stay under `tenants/{t}/catalogue…`**, verified as a tenant token
  (`api.go:530-548`). Every entry's names, summary, icon, versions and source. Rules, delays
  and "where released" only for the reader's channels; a channel's administrator, its channels.
  A take-back's `by` (who took it back) is shown to the source and the server only; its
  `reason` goes with the taken-back mark wherever the mark is shown: the info and index a channel
  serves (so a mirroring kista's administrators, 6b) and other tenants' administrators here
  *(owner, 2026-12-09)*, as the catalogue's build answers' and the release answers'
  `withdrawn_reason`, for every source and every reader *(coordinator, review of 5b-1)*.
- **The tenant's answer** (`GET /api/v1/tenants/{t}`) carries `tenant_keys`, the server's
  `publishers.tenant_keys`, so the console hides what the tenant's principals may not do
  *(coordinator, review of 5b-1)*. An upstream's answer carries its `id`: the server's routes name a
  live upstream `upstream:<name>`, its name unique among live upstreams, and a removed one by its
  id, `upstream-id:<id>` (5b-5; they named it `upstream:<id>` before).
- **The server's**: `/api/v1/catalogue…`, `/upstreams…`, `/credentials…`.
- **Statistics**: per tenant as today. One read by source for server administrators only, over the
  API only: `GET /api/v1/stats/downloads?source=`, aggregated in SQL by the asked dimensions before
  the row bound, `source` omitted (grouped by source) or repeated, `tenant` a dimension; its day and
  row bounds are the API's on one answer *(owner, 2026-12-10)*. Enterest applies its own anonymity
  floor before a developer sees anything.
- **Events.** A source's events (runs, publications, metadata, take-backs) are server events;
  a publishing tenant also sees its own source's in its own stream. A tenant gets one event per
  effect in its channels (one `catalogue.withdrawn` per affected tenant), naming no other
  tenant or principal. A server administrator's write into a tenant (a licence, visibility) is
  an event in that tenant.
- **CLI**: `kista admin upstream`, `credential` and the server's `catalogue` commands (`meta`,
  `take-back`, `take-backs`, `lift`, `purge`) take no tenant; `catalogue list|sources|show|add
  <tenant>` are the tenant's view and keep it *(coordinator, review of the plan of 5c)*; `publisher`
  becomes `tenant publisher-key`.

### Serving

Per channel, unchanged for DuckDB. The index per view: a token view's parts carry the licences
the tenant serves, its infos the documents the tenant sees. `-/licenses/<name>` stays;
`-/licenses` (the list a downstream read), `-/usage` (daily), `-/names`, `-/revocations` go.

### Bundles (spec 0014)

An import fills the catalogue: a server administrator's. Its licences are server rows; its
documents are seen by every tenant, as an upstream's. An export of a channel carries what the
channel's index shows its tenant. A plan's DuckDB versions are the server's. The manifest keeps
`tenant` for the exported channel. The rework lands in phase 4.

### Hosted Enterest and an own kista

| | Hosted | An organisation's own kista |
| --- | --- | --- |
| A developer's builds | the developer organisation's tenant publishes | an upstream of the organisation's Enterest channel |
| Metadata | that tenant, once | from the index |
| Take-back | that tenant, or the server | this kista's own; the remote's only marked from the index (6b), never applied *(owner, 2026-12-09)* |
| Reports | Enterest posts once, naming the source | from the index |
| Licences, report visibility | Enterest writes per tenant | from the index, for every tenant |
| Into a channel | the tenant's rule | the tenant's rule |

### What goes

| What | Where | Replaced by |
| --- | --- | --- |
| Reserved names, tenant shadows (`shadows`) | spec 0052 | nothing |
| The distributor layer: the mark, distribution admins, `distribute`, `publisher-id:`, `removed_distributor_publishers`, `distributor-hold`, `distributors-entry`, `publisher-taken`, signed catalogue reads | `internal/store/distributors.go`, `internal/release/distributors.go`, `internal/tenants/publishers.go:43-85`, `:239-287`, `:333-421`; `api.go:563-600`, `:888-892` | a tenant publishing |
| Publishers as rows; `publish` grants; holds on publishers and upstreams; `purge_held` | `api.go:876-886`, `:918`; `internal/store/holds.go:38-62` | the tenant's keys; the channel's delay; take-back |
| Distributor statistics and their settings | `internal/store/distributorstats.go`, `internal/stats/distributor.go`, `api.go:873` | the read by source |
| Licence managers; the expected holder; the licence-key mark; the distributor's-entry lock; `older` across entries; public-serving warnings | `api.go:563`, `:686`, `:882`; `internal/tenants/holder.go`; `internal/release/licensekeys.go:25-58`; `internal/licenses/licenses.go:39-58`, `:452-589`; `internal/store/publicwarnings.go` | `older` within an entry |
| The licence relay, `license_syncs`, `…/upstreams/{name}/licenses…`, `-/licenses` as a list | `internal/licenses/relay.go`, `api.go:940-941`, `internal/serve/licenses.go` | server licence rows; the index |
| Usage forwarding, `-/usage` (daily) | `internal/usage/forward.go`, `api.go:919`, `usage_received`, `usage_forwards` | nothing |
| Feeds, the relay, `feed`, attestation keys, statements; spec 0050's document issuers and push route | spec 0050's "What is removed"; `internal/statement`; `api.go:722-745` | a source's documents |
| `-/names`, `-/revocations`; `upstream_names`, `upstream_revocations`; blocks and yanks per upstream | `internal/serve/names.go`, `revocations.go`; `upstream_blocks`, `upstream_yanks` | the index for names; nothing for revocations: a remote's are not applied *(owner, 2026-12-09)* |
| The home channel; the rule without a mode; publication and add into a channel; promotion; `follow_skips` | `upstreams.channel_id`; `internal/store/rules.go:36-37`; `api.go:834-837`, `:842-844` | rules, placement |
| Upstreams and credentials per tenant; `client_keys`; `tenant:<name>` | `api.go:729-738`, `:906-929` | the server's |
| Limits `bytes`, `upstreams`, `publishers`; `storage_domains` and a tenant's domain; `NarrowBuild`; `catalogue.max_entries`; the constants `KeepLanded`, `pull*`, `maxNegative` and the host gates (2 a host, 1 a lazy host and tenant) | `internal/store/limits.go`; `internal/config/catalogue.go:6`; `internal/release/entries.go:28`; `internal/upstream/pull.go:27-30` | settings |
| A tenant's auditor reading publishers and upstreams (spec 0040) | `api.go:876-909` | publisher keys; the server's routes |
| Bootstrap: `upstreams` with a channel, publishers, publish grants | `internal/config/bootstrap.go:31-33`, `:439-587` | rules, follows, the tenant's keys |
| Deploy: every directory of `deploy/` (`helm` and its kind run, `azure`, `azure-marketplace`, `azure-container-apps`, `aws`, `aws-ecs`, `gcp`, `gcp-gke`, `docker`, `air-gapped`) | `deploy/` | the same, as rules |
| CLI: `publisher`, `publisher key`, `publisher hold`, `license-keys`, `distributor`, `tenant holder`, `tenant distributor-hold`, `feed`, `attestation-key`, `client-key`, `upstream usage`, `upstream licenses`, `catalogue withdraw` per tenant, `release promote`, `bundle … -feed` | `cmd/kista/admin.go` | `tenant publisher-key`, `catalogue take-back`, `release place` |
| Console: `Publishers.tsx`, `Holds.tsx` but the channel's, `Feeds.tsx`, `ClientKeys.tsx`, `AddBuild.tsx` into a channel, `Promote.tsx` as a copy; `Sources.tsx`, `Pipeline.tsx`, `Limits.tsx`, `Licenses.tsx`, `Upstreams.tsx` reworked; their tests; e2e `distribution.spec.ts`, `pipeline.spec.ts` | `web/console` | Upstreams and Credentials at the server; the keys a section of their own (`publisher-keys`), listed only while `publishers.tenant_keys` is on or the tenant holds a key *(owner, 2026-12-10)* |
| Wire fixtures: `feed-*.json`, `attestation-keys.json`, `names.json`, `revocations.json`; `plan.json` and `bundle.kbundle` made again | `testdata/wire/1` | the index's |
| E2E: `distributors_test.go`, `relay_test.go`, `names_test.go`, `revocations_test.go`, `licensesources_test.go`, `reserved_test.go`; `holds_test.go` and `publish_test.go` rewritten | `e2e/` | cases in Testing |
| Docs: `getting-started.md`, `publishing.md`, `upstreams.md`, `catalogue.md`, `licensing.md`, `attachments.md`, `access.md`, `concepts.md`, `configuration.md`, `api.md`, `console.md`, `security.md`, `storage.md`, `observability.md`, `administration/commands.md`, `tenants-and-channels.md`, `upgrading.md`, `backup-restore.md`, `deployment/*` | `website/docs` | rewritten in the phase that changes them |

### What stays

Signed requests (0023). Mirrors: eager, lazy, pull-through, passthrough, bundles. Entries,
metadata, icons. Rules, follows, placement, decisions, retention, the order. Licences per entry
and `-/licenses/<name>`. SDK usage reports per tenant. Blocks. Statistics, events. Tenant
lifecycle. Issuers, grants, groups. Egress hosts. The index. The mount contract.

### Data model and migration

New migrations, three dialects, `min_reader` raised where a migration changes meaning. Each
change is tagged with its phase.

- **New**:
  - `sources (id, kind, name, removed_at)` (5a), with `tenant_id` (nullable) from 5a to 5b: the
    tenant an upstream's builds stay attributed to until 5b *(coordinator, review)*;
  - `taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by,
    reason, taken_at, fanned_at)`, unique on the six members after `id` (5b-1; no writer column:
    every row is the server's to lift *(coordinator, review of 5b-1)*);
  - `tenant_documents (tenant_id, package_type, source, name)` (5b). A source is a text label with
    its id (`upstream:<id>`, `tenant:<id>`) in every table, without a foreign key *(coordinator,
    review)*.
  - `upstream_duckdb_versions (upstream_id, duckdb_version)`: an upstream's own matrix (4b).
- **Become the server's**, losing `tenant_id` (`TestReapCompleteness` lists them as not a
  tenant's):
  - 5a: `builds`, `build_license_keys`, `entry_meta`, `blob_claims`, `icon_claims` (the catalogue
    itself; the claims hold no tenant, one domain);
  - 5b, with their services *(coordinator, 2026-12-08: the Plan's Q1)*: `upstreams`,
    `upstream_entries`, `upstream_cells`, `upstream_keys`, `upstream_platforms`,
    `upstream_versions`, `upstream_asks`, `upstream_duckdb_versions`, `bundle_imports`,
    `bundle_uploads`, `bundle_upload_chunks`, `credentials` (from `tenant_credentials`),
    `attachments`.
- **`deployment`** gains the blob store's pin (5a): the one domain's kind and store id, which
  `storage_domains` held *(coordinator: the Plan's Q7)*.
- **`licenses.tenant_id` becomes nullable** (5b): null is a server row.
- **`attachments`** (5b) drops `tenant_id`, `issuer`, `issuer_id`, `key_fp`, `statement`,
  `signature`, `seq`, `feedable`, `narrowed`, `source_origin`, `issued_at`, `valid_until`,
  `removed_at`, `withdrawn_at`, `origin`; keeps `supersedes` (P13, amended); gains `source`,
  `package_type`, `name`, `written_by` (5b-2: made again empty).
- **Dropped**:
  - phase 1: the reserved-name tables, `shadows`;
  - phase 2: `removed_distributor_publishers`, `distributor_weeks`, `distributor_weeks_done`,
    `usage_received`, `usage_forwards`, `tenants.holder_id`,
    `tenants.distributor_hold_seconds`, `publishers.distributor`, `publishers.license_keys`,
    `upstreams.usage`;
  - phase 3: the feed and statement tables, `attestation_keys`;
  - phase 4, last PR: `upstreams.channel_id`, `upstreams.hold_seconds`,
    `publishers.hold_seconds`, `follow_skips`;
  - 5a: `publishers` (keys bind the tenant), `storage_domains`, `tenants.storage_domain`, the
    limits' columns but `channels`;
  - 5b: `client_keys` *(coordinator: with the credentials' service)*, `withdrawn_versions`,
    `upstream_blocks`, `upstream_yanks`, `sources.tenant_id`; and in 5b-1 `upstream_revocations`,
    `upstreams.revocations` and `upstreams.revocations_etag` *(owner, 2026-12-09)*;
  - 6b: `license_syncs`, `upstream_names`.
- **Stay per tenant** (the reaper's): `channels` and their keys, versions and order,
  `releases`, `purged_slots` (a channel's), `channel_sources`, `channel_follows`, `decisions`,
  `retention_pins`, `blocks`, `licenses` with a tenant, `tenant_documents`, `publisher_keys`,
  issuers, audiences, grants, extension groups, statistics, events.

**Clean stores only.** Phases 1 to 3 only drop. The first migration that changes meaning (4a)
refuses a store that holds any upstream, publisher or build; so does every migration of phase 5
that changes meaning *(coordinator, 2026-12-08: the Plan's Q3 and Q4)*, which also refuses any row
naming a source (`liftClean`), and 5a's domain migration a store using another domain. A freshly
bootstrapped store with its tenants passes. Each says "start from a fresh store". No conversion.
One test each.

### Delivery

Each phase is pull requests with their reviews, docs and end-to-end case; `main` builds and
works after each pull request. **How the counts were made**: removed lines are `wc -l` of the
files that go plus the lines naming the mechanism in shared files (the inventory of
2026-12-07); written lines are estimates; tests are included in both. Phases 4 and 5 are the
least certain: `tenant_id` is in 419 Go lines outside tests and 617 in tests, and the upstream
tests (11,700 lines) are built on a tenant's upstream with a home channel.

| Phase | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | Spec 0052 | 500 | 5,500 |
| 2 | The distributor layer, distributor statistics, licence managers, the expected holder, the licence-key mark, the entry lock, `older` narrowed, public-serving warnings, usage forwarding | 400 | 9,500 |
| 3 | Feeds, the relay of documents, statements, attestation keys. `statement.Timestamp` and `MemberNames` move to `internal/info` | 500 | 13,000 |
| 4a | Additive, on today's per-tenant model: the clean-store check; a follow's mode, precedence, placement by hand as the manual rule and by `promote`; the one delay; passthrough as a follow; the source `tenant` catalogue-only (the precursor of `tenant:<id>`: no gap for an upload by hand); the public rule for releases | 3,000 | 500 |
| 4b | Additive: upstream runs, lazy and pull-through fetches and bundle imports fill the catalogue; the matrix; the bootstrap's upstream `channel:` kept as sugar for "an upstream and a follow in that channel"; upstream tests moved onto rules | 5,000 | 4,500 |
| 4c | Additive: API, CLI, console for the above; the developer kit's route | 2,000 | 500 |
| 4d | The removal, last: the home channel, the rule without a mode, `Add` and `Promote` with their routes, CLI and screens, source holds, `follow_skips`; the console's **Promote…** becomes the one control for a promote holder's placement from the previous channel (4c review). Lands only after the ci-tools and extension template switch to the catalogue's route is merged | 300 | 6,500 |
| 5a | The lift of the catalogue, in four pull requests (Plan (phase 5a)): the settings (the pull-through and lazy shares, the host gates, `upstreams.negative_max`, `catalogue.keep_landed`; `catalogue.max_entries` removed); one domain and the limits (0067, with a domain check); the publishers become the tenant's keys, with the keys' smallest surface (`followLimit`'s grants check goes: spec 0033's, a follow of a publisher takes only the names it holds `publish` on); `sources`, `tenant_id` dropped from the catalogue's tables, the collector, the reaper, the deletion fence; 0068 and 0069 with the clean-store check | 3,100 | 5,100 |
| 5b | Services: upstreams and credentials at the server, with their tables' `tenant_id` (the upstream family, bundles, credentials, `client_keys`; attachments with documents) and a clean-store check; a tenant as a source, `taken_back`, documents and visibility, server licence rows, the build's lifetime (the trim's scope), events; the `publishers.tenant_keys` setting; the `publish` verb removed for tenant principals; `sources.tenant_id` dropped. The relay is reworked onto server rows; the revocations read goes *(owner, 2026-12-09)* | 5,500 | 4,500 |
| 5c | API, CLI, console, docs; the read by source; the bootstrap rewritten once; Helm, Bicep, the Marketplace form, Terraform, the recipes and every deploy directory in one pass with spec 0051's PRs 3 and 6, and the docs' history in its PR 6 *(owner, 2026-12-10)*; nine pull requests, tests, console and docs counted, recalibrated to 5b's record (Plan (phase 5c), *(coordinator, review)*), besides about 2,250 written and 2,200 removed in 0051's PRs 3 and 6 | 20,800 | 6,700 |
| 6a | The index per view: licences in parts, documents in infos (token views) | 1,500 | 0 |
| 6b | The index pass in every mode: names, metadata, icons, documents, licences, and the marks of a remote's take-backs with their reasons, shown to the mirror's administrators and never applied *(owner, 2026-12-09)*. `-/names`, `-/revocations`, the licence relay and their tables go. E2E: a kista mirroring a kista | 3,500 | 3,000 |
| 6c | Bundles carry the index; fixtures made again. E2E: an own kista, a bundle, a site | 1,200 | 600 |
| 6d | Derived metadata for community and core | 1,200 | 0 |
| 6e | The skew test | 600 | 100 |
| 7 | The docs sweep; the amendments below | 800 | 800 |

About 49,900 written and 60,800 removed (5c's row from its plan).

- **Gaps, accepted.**
  - From phase 3 to 6b a mirror of a kista brings no documents, and a bundle carries none.
  - Until 6b a mirror's licences come through the relay; 6b replaces it. A remote's take-backs
    are never applied; from 6b the index brings them as marks only *(owner, 2026-12-09)*.
- **In flight.**
  - PR #203 merges now.
  - Spec 0050's phase 2 serving lands now without documents (root, parts with metadata, icon,
    revoked rows and builds, infos without documents, icon artifacts) and is re-keyed in 5.
  - Spec 0051's PRs 1 (DuckDB v2.0.1), 2 (the short form) and 5 (the host repository) are
    independent and may land before; PRs 3, 4 and 6 after phase 5. *(Owner, 2026-12-10: one pass)*:
    its PR 2 lands before 5c's bootstrap pull requests, and its PRs 3 and 6 carry 5c's deploy and
    the docs' history (Plan (phase 5c)).
  - Spec 0049's PR 3 is not built; its screens are 5c's.
  - Spec 0047 lands after 5c: it freezes the final menu's ids.
- **Enterest stays pinned** to the kista commit before phase 1 until phase 5 lands, then moves
  in one step, spec 0052's items included.

**For Enterest** (its repository; a list, not a design):

- Before the pin move *(5a-2)*: the plans drop `quotas.kista.bytes`, `upstreams` and `publishers`
  (`internal/config/orgplans.go`): kista refuses those limits (`400`), so the plan's
  `PUT …/limits` (`internal/worker/orgplans.go`) would fail; `channels` stays.
- A developer organisation publishes through its own tenant, but only by Enterest's pipeline:
  Enterest runs kista with `publishers.tenant_keys` off, makes each developer organisation's
  signing key in its own key store and registers it in that tenant, and publishes a build after
  its review. An organisation adds no key of its own. No Enterest publisher, no publisher hold,
  no fan-out per customer tenant (`internal/worker/distribution.go`,
  `internal/kista/publishers.go`, `catalogue.go`, `meta.go`).
- The organisation console gets "add an extension from a repository" (Enterest's spec 0003,
  "Registering an extension": repository and read access, name, description, terms, licence key,
  release tags; an operator approves before the first build), today an operator's command only,
  with the extension's builds, review state and reports. It is the one way into the shared
  catalogue in the hosted service (the owner, 2026-12-07). Registration names the package type,
  and the pipeline is per type (DuckDB extensions now, ADBC drivers later).
- A new version is submitted as in an app store: the developer picks a tag in the console, or
  its CI calls Enterest's API after pushing the tag (the host's webhook and the poll of tags stay).
  Enterest builds, reviews and reports, then the version is approved and published into the
  shared catalogue with the organisation's key. Approval (the owner, 2026-12-07): every version by
  an operator to start with; an operator may set, per organisation, automatic approval after a
  clean build, or automatic unless the review finds something that needs an operator.
- Reports: `POST /api/v1/catalogue/{source}/extensions/{ext}/attachments` once, with the
  server token; visibility per entitled tenant and entry.
- A customer's choice is its tenant's rule: "add to my organisation" writes the rule.
- Provisioning: no holder, no reserved names (`ReservedNames`), limits `channels`. Plans lose
  the bytes, upstreams and publishers levers.
- Licences: written per tenant with the server token. No licence manager.
- Install counts: the read by source in place of `DistributorDownloads`.
- Deleting an organisation: its tenant's versions stay, as the owner decided.
- The tenant watch reads issuers, audiences, grants, groups and publisher keys.
- The event watcher drops `usage.*` and `tenant.read` from its exclusions: since phase 2 a `kind`
  filter naming a removed kind or family is `400`.
- Egress terms for customers' hosts are moot: a tenant adds no upstream.
- "Connect your own kista": a server credential and one upstream.
- Drop `catalogue.max_entries` from Enterest's kista configuration (`deploy/kind/kista.yaml`) in the
  one-step pin move: kista refuses a file that sets it since phase 5a *(coordinator, review of
  phase 5a-1)*.

**For the developer kit**: ci-tools' `kista_publish.py` and the extension template publish into
the catalogue as the tenant, and drop the channel route.

### As built (phase 4a)

On today's per-tenant model, additive: no route, table or mechanism of 4d's goes. The decisions
after the three reviews (the coordinator's, drafting within this spec) are marked *(review)*.

- **The clean-store check**: a migration may carry a Go check run in its transaction before its
  statements (`prechecks` in `internal/store/migrate.go`, by number). `0064_rules_and_follows`
  (`min_reader` 64) refuses a store holding any upstream, publisher or build, naming the first and
  ending "start from a fresh store", and applies nothing; tenants, channels, keys, issuers and
  grants pass. A store below 63 is migrated to 63, then refused. The upgrade notes give the
  fresh-store procedure (the same signer references keep DuckDB clients' pinned keys valid).
- **A follow's mode**: `channel_follows.mode` (`auto` by default, or `manual`); a follow's rules act
  as it while the channel follows the source (the placement pass, a mirror's run, the `waiting`
  read), `manual` after. Changing it keeps the follow's place in the order and makes it and its
  rules due. `follow.set` carries `mode` (and `before`). *(review)* A follow is made due by
  `channel_follows.due_at` (0064), as a rule by its `due_at`: set by a mode change, a DuckDB version
  added to the channel and a C API maximum added to a version it serves, cleared by the follow's
  next look unless set after that look began; the pass's non-sweep read takes a due follow besides
  one whose source brought a build since its last look. The API, the CLI and the console set no mode
  before 4c: a follow made through them is `auto`.
- **Precedence** *(review: no takeover)*: a follow takes any name; the limits "the tenant uses it
  from another source" and `contested` go (a publisher's grants check stays, 5a's). A rule of a name
  stays, whoever wrote it: a follow whose source it names leaves it as it is (a first release's rule
  of its source becomes the follow's; an administrator's `auto` or `manual` rule stays as it is, no
  loss); a follow whose source it does not name loses the name ("a rule of the channel names another
  source"), never switching the served source. "Between two follows the first set wins" applies to a
  name with no rule only: among the follows offering it the first set (by `set_at`, then source)
  writes the follow rule. *(review)* Offering is having a build of the name the channel can serve
  (it fits one of the channel's DuckDB versions, or its C API; checked, neither withdrawn nor
  revoked, its body blocked neither in the tenant nor by the build's upstream, not purged for good),
  the grants check passing: a follow offering nothing of it neither takes it nor stands in the way
  of a later one. The offers of a look are read in one query (each followed source's names, ABIs,
  DuckDB versions and C APIs), matched against the channel in memory. A loss stays a skip row until 4d and is told as `follow.skip` (`source`,
  `name`, `reason`, `winner`) once per build of the name the follow's source brought since its last
  look.
- **Placing by hand**: anyone placing where the name has no rule writes the `manual` rule, with the
  release in the insert's transaction (`source.set` with `arrival` false). A promote holder who does
  not administer the channel places the builds of the version live (active or deprecated) in the
  channel's previous channel of the order *(review)*: only where that channel serves the name from the
  source, as a promotion takes it, with the release there's visibility (public where it is public
  there, a tenant's own build too, private where it is private; a mirror's never wider than its
  upstream now); nothing without a previous channel (`404`). The promotion route is 4d's.
- **The one delay**, read as the automatic placements': the placement pass, a mirror's run into its
  home channel and the insert of an automatic placement wait for the channel's delay alone
  (`Build.DelayedIn`); a source's hold still holds an entry from a placement by hand (`early`) and a
  promotion until 4d removes source holds. `waiting` under an automatic rule counts a source-held
  version; under a manual rule it does not. *(review)* Revoking a key with `purge_held` purges every
  build published with it that no release holds, whatever its hold; one already placed stays,
  revoked and still served, its body to be blocked. *(review)* Removing a publisher purges every
  build of it that no release holds, the same way, and answers what it purged and kept (`200`
  `{"purged","kept"}`, as a key's removal with `purge_held`; the CLI prints it).
- **The source `tenant` catalogue-only**: `Add` for the tenant's own source (`release add`, a tenant
  principal's publication on a channel's route) lands the build (`catalogue.arrival`, kept landed)
  and places it by hand (the `manual` rule where none); the checks before the upload still refuse
  before anything is stored. A publisher's publication on a channel's route is unchanged (4d).
- **Passthrough as a follow**: an upstream can only be made with a home channel before 4b, so the
  checks "at the channel's creation" are made when the upstream is made in the passthrough channel:
  a public `duckdb-core` mirror (eager) or bundle-mode upstream, the channel taking no delay, which
  writes its one follow; a second upstream there (the bootstrap's check too), another follow,
  removing the follow or a rule naming another source are refused. Removing the upstream (a tenant
  administrator's before 5b) proceeds: the snapshot keeps only the follow's source, so the channel
  serves nothing. `follow.clear` with a `reason` is written for every channel that followed a removed
  upstream, and *(review)* a removed publisher.
- **The public rule**: the tenant is the build's source when it is `tenant` or a publisher (5a makes
  the publishers its keys). *(review)* A mirrored build's visibility is its upstream's current setting
  (a removed upstream's: private), read in the public rule, in placements and in promotions; a
  credential's or bundle's `allow_public` is a ceiling only: public iff (the build or its upstream is
  public, or the tenant is its source) and the credential allows. `NarrowBuild` goes. *(review)*
  The upstream's visibility is one column read once per source within a call (a placement by hand,
  a rule's look, a promotion), and read again in the insert's transaction under the tenant's
  upstream lock its change takes (a public item narrowed to private if the upstream is no longer
  public). A promote holder's placement takes the previous channel's release's visibility, as a
  promotion does. The catalogue's answer shows a build's stored visibility, as its arrival gave it.
- *(review)* Accepted as built: `set_at` from the replica's clock, a follow's mode read outside the
  channel lock, a build told twice in `follow.skip` within the look's skew, and the migration tests
  of earlier levels pinned at level 63 (to be deleted with 5a's check).

### As built (phase 4b)

On today's per-tenant model, additive: the home channel (`upstreams.channel_id`) and the routes stay
until 4d. The decisions after the three reviews (the coordinator's, drafting within this spec) are
marked *(review)*.

- **Sources fill the catalogue.** An upstream's run, its lazy and pull-through fetches and a bundle
  import land a cell's build in the tenant's catalogue as the upstream's (`release.Ingest`, without a
  channel): the checks of the file, the tenant's block and the upstream's, the source's slot (another
  body of a version is a `conflict`) and room, then `catalogue.arrival` with the upstream's facts
  (`upstream`, `url`, `key`, `trigger`, `bundle`; `upstream.release` is no longer written, and
  `?kind=upstream.release` is `400`). *(review)* One intake (`release.intake`) serves a publication
  into the catalogue and an upstream's cell. A cell's outcome is the catalogue's: `landed`,
  `unchanged`, `conflict`, `missing`, `rejected`, `blocked`, `failed`; a dry run's `would_land`.
  Spec 0033's `landed` changes meaning: it was a build placed nowhere (a manual rule); it is a new
  build of the upstream in the catalogue, whatever the channels did. *(review)* `released`,
  `yanked`, `retired`, `held`, `shadowed` and `other_source` go with their constants: migration 0065
  records a cell that said one of the first four as `unchanged` and deletes one that said one of the
  last two (fetched again into the catalogue; the channel's rule decides).
- **Placed at arrival, by the rules.** What lands is placed by the channels that take the source
  (`release.PlaceArrivals`): a channel's rule of the name with a mode naming it places by that rule,
  a channel following it takes a name with no rule by the follow, as the pass's look would (the
  same code), under each channel's lock and without the pass's lease, the pass keeping its records
  at its next look. *(review)* Arrivals look at the arriving names only (their rules, their offers,
  their builds), not the source's whole catalogue, the rules and channels filtered by name in SQL
  (*(post-PR review)*). A run and an import place what they landed when they end; a lazy or
  pull-through fetch places its cell (landed, `unchanged`, or a `304`) in the asking channel, at
  once, so the caller's retry after `503` is served. *(phase 5b-6, P22)* Those placements are made
  in the passthrough channels that follow the upstream and the asking channel only; every other
  channel, of any tenant, is the pass's, which the arrival starts at once *(coordinator, review of
  5b-6)*. A lazy run places a cell asked for in no signed channel (no request is its): the request's
  retry finds the cell's record holding its body, is answered `503`, and its offer places the cell
  in the asking channel from the catalogue, asking the source nothing (*(coordinator, reviews of
  5b-6)*: an unreachable upstream keeps no tenant from a build the server holds), so a first
  install answers `200` or `503`, never `404`, while its build is coming or already landed.
  *(review)* Those placements honour the run's cancellation (a stopped run's are the pass's). The
  pass places into passthrough channels too, never while the channel's upstream does not fit it
  (P25, *(coordinator, review of 5b-6)*).
- **The order of an upstream's versions** *(review)*: core and community versions are commit hashes,
  so an upstream source's versions are not ordered by their strings (`release.orderOf`).
  *(post-PR review)* The order is per channel cell (DuckDB version, platform): there, the version
  whose body the upstream's own cell of that DuckDB version and platform holds is the newer (an LTS
  line's patch beside a newer line's version; a repository upstream's development build ids), the
  cells read by (DuckDB version, platform) (`store.CellBodies`). Across cells, and as the fallback:
  one a cell of the upstream holds now is newer than one none holds; of two held, the one held for
  the newer DuckDB version; then the later arrival (`builds.created_at`), then the strings.
  The pass, the arrivals, the waits and the sources view use it; a publisher's and the tenant's
  versions keep `CompareVersions`. A run fetches the newest DuckDB version first, so a build made
  for several (a `C_STRUCT` one) is held for its newest. A version yanked, retired or purged in a
  channel is still never placed there again.
- **The home channel is sugar**: an upstream made in a channel (the API's route, the CLI, the
  bootstrap's `channel:`) is an upstream and that channel's `auto` follow (`follow.set`); migration
  `0065_upstream_matrix` (`min_reader` 65) makes the home channel of an upstream made before follow
  it. The rule without a mode is no longer written for an upstream (the follow takes over one written
  before, of the same upstream, at its next look), and the pass's home path goes (`homeOf`,
  `HeldAtArrival`, the mirror's rule without a mode in `DueRules`). The delay is a channel's: an
  automatic placement into a channel waits for that channel's delay alone, the home channel's
  follow's too. An upstream paused, narrowed or made lazy stops fetching, and no longer keeps what
  landed from the channels. A bootstrap applied again does not make a home channel follow its
  upstream again once the follow was removed (it makes nothing that exists).
- **The matrix**: the DuckDB versions registered on the server (`duckdb_versions`; a `dev` version
  only for a `repository` upstream, as the bundle plan had it), or the upstream's own list
  (`upstream_duckdb_versions`, each registered). *(review)* The own list has its routes now: the
  API's `duckdb_versions` on add and in the answer, `POST …/upstreams/{name}/duckdb-versions`
  (`If-Match`; `[]` for the server's), the CLI's `upstream add -duckdb-versions` and `upstream
  duckdb-versions`, the bootstrap's field; set by the upstream's administrators, the tenant's until
  5b makes them the server's *(coordinator, review of 5a: was 5a)*. Runs, lazy fetches, imports, the cells API's `not_asked`, bundle plans
  and the cells caps (`TenantCells`, `DiscoveryRoom`, the bootstrap's static count from the versions
  the section names) read it. Registering a version makes the mirrors without a list of their own
  due (*(post-PR review)* a development build, the repository ones only); adding one to a channel
  does not. *(review)* Registering a version is refused (`400`, naming them) when it takes an
  upstream without a list of its own past `upstream_cells`, or a tenant past `tenant_cells`.
  *(post-PR review)* The own list takes a development build for a repository upstream only (on add,
  when set, and in the bootstrap's check and the configuration's).
- **Lazy and pull-through, per asking channel** *(review)*: a channel's snapshot offers a miss to the
  lazy or pull-through upstream its rule of the name names, when the rule has a mode (a rule without
  one asks nothing); without a rule, to the first upstream it follows (the follows' order) that lists
  the name for the cell, lazy or not: when that one does not ask (an eager mirror, paused), nothing is
  offered. A followed upstream's `*` takes a name no followed upstream lists, never an alias. The
  snapshot's offer carries the upstream's matrix (`MatrixVersions`), and a version outside it is never
  offered; a fetch of a cell outside it records a lazy cell `failed`. `release.Miss` names the asking
  channel, which the worker checks again by the same rule (*(post-PR review)* `channelTakes`: the
  first followed lister for the cell, its DuckDB version in that upstream's matrix; its rule naming
  another source, or a tenant not the upstream's: nothing fetched). A follow's set and removal renew the channel's snapshot at once.
  Admission stays per asking tenant (the tenant is the upstream's until 5b *(coordinator, review of
  5a: was 5a)*); the shares stay constants until 5a's settings.
- **Succession** (spec 0031), *(review)* until 5a: an upstream added in a channel takes the channel's
  rules of the names it lists that name a removed upstream, their mode kept, with the removed one's
  releases (`TakeReleases`), when it is added, when an entry adds a name, and when its `*` discovers
  one, under the tenant's upstream lock and the channel's; its run then finds the body `unchanged`,
  or another body a `conflict`.
- **Discovery** *(review)*: a mirror's `*` keeps a name another source of the tenant holds (the
  filter of spec 0039 PR 2 goes): its builds land, and each channel's rule decides. The check of names
  another upstream of the home channel lists stays until 4d.
- **An upstream's yank** *(review)* (spec 0039, decision C) applies in every channel of the tenant,
  under every channel's lock, as its blocks do. *(post-PR review)* It reaches later placements: a
  build with an applied yank not lifted is never placed (`store.NeverPlaced` in a rule's look and in a
  follow's offers; `insert` refuses it), so a channel whose delay had not passed, or that follows
  later, does not take it; a lift makes the tenant's rules of the name and follows of the upstream
  due, and the pass places it.
- **Passthrough**: a passthrough channel may be created following an existing `duckdb-core` upstream
  (`tenants.CreatePassthrough`: an eager mirror or a bundle-mode one, public, *(review)* without a
  hold; the new channel has no delay), its routes 4c's; an upstream made in a passthrough channel is
  its follow as in 4a. A tenant-side change of an upstream a passthrough channel follows (private,
  lazy, a hold) is refused, whichever channel it was made in.
- **Retention of a mirror's builds**: a landed build of an upstream is kept while a cell holds its
  body, or until the longest delay of the channels taking the upstream (following it, or with a rule
  naming it) has passed since it landed, then collected unless a release holds it.
- *(review)* Accepted as built: the pull shares stay constants until 5a (in 5a's scope above).
- **Left for later**:
  - 4d *(done, phase 4d)*: the home channel with the collision check of names listed by two
    upstreams made in one channel (`collisions`, discovery's `ChannelNames`), an upstream made in a
    passthrough channel (`CheckSource`'s block), the rule without a mode, source holds;
  - 5a: succession (a removed upstream's rules taken by its successor) *(removed in phase 4d, the
    owner's)*, the shares as settings, the own list as the server administrator's;
  - 6b: an upstream's revocations and `-/names` onto the index;
  - 6c: a bundle export from upstreams reads their home channels' releases (`exporter.upstream`): a
    build its home channel unfollowed, holds back or never placed is not exported from that
    upstream *(phase 4d, the owner's: it reads the catalogue)*; bundles carry the index.

### As built (phase 4c)

On today's per-tenant model, additive: nothing of 4d's goes (the home channel, the rule without a
mode, `Add` and `Promote` with their routes, source holds, `follow_skips` stay). Choices this spec
does not settle are marked *(drafting)*; the decisions after the three reviews (the coordinator's,
drafting within this spec) *(review)*, and after the pull request's review *(post-PR review)*.

**The inventory**: what 4a and 4b added, what each surface lacked, and what 4c did.

| Mechanism | API | CLI | Console | Docs |
| --- | --- | --- | --- | --- |
| A follow's mode (4a) | `PUT …/follows/{source}` set none: an optional body `{"mode": "auto"\|"manual"}` now (none, or `{}`: a new follow `auto`, an existing one keeps its mode; anything else `400`); the follows' answers carry `mode` | `channel follow … -mode`; `MODE` in its table | the Follows card's **Follow mode** (default: keep an existing follow's mode, `auto` for a new one), **Make manual…** / **Make auto…** in a row, the mode shown; stage cards, the matrix's headers and every rule badge mark a `manual` follow (`follow (manual)`); the queue reads a follow's rules as its mode (`followMode`, `actsManual`, `actsAuto`) and names it | `upstreams.md`, `catalogue.md`, `api.md`, `console.md`, `commands.md`, `upgrading.md` |
| A passthrough channel following an existing `duckdb-core` upstream (`tenants.CreatePassthrough`, 4b) | none: `POST …/channels` takes `upstream` with `kind: passthrough` (echoed); on another kind or type `400` | `channel create … -kind passthrough -upstream <name>` (`-type duckdb_extension` taken; `-upstream` is `create`'s only) | **New channel**'s **Follows upstream** (the upstreams that fit; when none does, why, each with its reason); a passthrough channel's Sources tab shows its one follow, unchangeable | `upstreams.md`, `tenants-and-channels.md`, `api.md`, `console.md`, `commands.md` |
| A passthrough channel with no follow (none chosen at its creation, or its upstream removed) *(review)* | only an upstream made in it could become its follow: `PUT …/follows/{source}` on it now follows a fit upstream, a tenant administrator's | `channel follow` likewise | the Sources tab offers it only then, once its follows are read | the same pages |
| Placement by hand as the manual rule (4a) | existed | existed (`release place`) | existed for administrators (Catalogue, Sources, Decisions) | — |
| A promote holder's placement from the previous channel (4a) | existed (the place route decides by the caller) | not the CLI's (its actor administers everything) | none in 4c *(review)*: 4d makes **Promote…** that control | — |
| An upstream's own DuckDB versions (4b) | existed | existed | shown only: chosen on **New upstream**, and a card on its page that changes them (`If-Match`; none chosen: the server's) | `upstreams.md`, `console.md` |
| Cell outcomes (4b) | `?outcome=` answered an empty list for an outcome no cell records: `400` now, naming them (`upstream.CellOutcome`) | `upstream cells` printed any error in its table, exit 0: an unknown `-outcome` is refused before it (exit 2), and *(post-PR review)* a first page that fails (an unknown upstream, a refused caller) fails the command (exit 1) | existed (4b) | `upstreams.md`, `api.md`, `commands.md`, `upgrading.md` |
| Event kinds (`catalogue.arrival`, `follow.skip`, `follow.set` with `mode`, `follow.clear`) | existed: in the catalogue (`/event-kinds`), `?kind=` takes them | existed (`events list -kind`) | existed: the Events card reads the kinds and families from `/event-kinds` | `observability.md`: a publication's placements |
| The developer kit's route | existed since spec 0033: `POST …/catalogue/extensions/{ext}/builds`; placed nothing (the pass did, within a minute); now a publisher's build is placed at its arrival, and the answer names its `source` and where it is `placed` | — | none needed | `publishing.md` (the route, its answer, moving a publisher, the CI example on it), `development.md`, `api.md`, `upgrading.md` |

- **The developer kit's route** *(drafting)*: the route spec 0033 made, not a new one. It is the
  catalogue upload's landing (`AddToCatalogue`, `release.intake`) behind the channel route's
  signed-request verification (`publishers: true`, `identifySigned`), with its checks and answers
  where they apply (the footer, the prefix, the format and entry point; a block; another body in the
  source's slot, `409`; a withdrawn version, `409`; the upload slots and `429` types; a key or
  publisher removed in flight, `401`); the DuckDB version must be registered on the server rather
  than served by a channel. It takes `publish` on the name without a channel, as spec 0033 had it (a
  grant on a channel does not reach it), until 5a's keys hold no grant; until 4d, such a grant also
  reaches every channel's publication route.
- **Placement at arrival** *(review)*: `release.PlaceBuild` places a publisher's build once it
  landed (`PlaceArrivals` for its one name, as 4b places an upstream's arrivals): each of the
  tenant's channels whose rule of the name names the publisher, or that follows it, under its lock,
  as the placement pass's actor, after the channel's delay; a `manual` rule or follow places no new
  version. A tenant principal's build (source `tenant`) is placed by hand only, as 4a has it: nothing
  places it at its arrival, and `catalogue add` places nothing. The upload slot is released when the
  build has landed, before placing. A failed placement is logged and leaves the build to the pass,
  which finishes it; the publication answers `201` or `200` all the same.
- **The answer** *(review)*: the build, with `source` as answers name it (`publisher:<name>`, the
  entry the kit writes metadata to; `tenant`), and `placed`, every channel the build is released in
  (`store.PlacementsOf`), present only when every placement completed and the read succeeded (`[]`:
  no channel takes it now), absent otherwise.
- **Two arrivals racing** *(review)*: a look chooses a version, and before its insert a newer version
  of the same source is placed (another publication's arrival, the pass): the insert would make the
  older version current for good (the pass never repairs it: it places only newer versions). `insert`
  now checks every automatic placement it would make current under the channel's lock: when a
  version of its source newer than its own (in the source's order; an upstream's read again in the
  transaction, `Tx.SourceBuilds`, `Tx.CellBodies`) is live in one of its cells, it makes nothing
  (`errSuperseded`), and the rule is looked at again shortly (a held version it completed is then
  placed, not current). It holds for every placer: the pass, arrivals, lazy fetches.
- **A passthrough channel with no follow** (none chosen at its creation, or its upstream removed)
  *(review)*: `SetFollow` on it applies `CreatePassthrough`'s checks (`store.PassthroughUpstream`:
  `duckdb-core`, an eager mirror or a bundle-mode one, public, no hold) under the tenant's upstream
  lock and the channel's, and makes its one follow, `auto` (`manual` is `400`); *(post-PR review)* it
  is a tenant administrator's, as `CreatePassthrough`'s choice of upstream is, never a channel
  administrator's alone. Its rules of names the upstream lists that name a removed upstream become
  the new one's, mode `follow`, with the removed one's releases (`TakeReleases`), as an upstream made
  in the channel takes them over. With a follow present it stays `400`. *(post-PR review)* A name the
  upstream lists later (an entry added; a bundle) is taken over too: in a passthrough channel the
  follow, when it takes a name whose rule names a removed upstream (`followName`, `takeRemoved`),
  makes that rule its own with the releases, under the same locks, then places by it. (Discovery
  cannot reach a passthrough channel's upstream: a `duckdb-core` upstream takes no `*`.) `SetSource`
  on a passthrough channel keeps mode `follow` (the follow places it), never `manual`.
- **The console** *(review)*: no **Place…** on an extension's page (a holder of `promote` alone does
  not reach it: the tenant's area asks for administration; and it duplicates **Promote…**). The
  queue names an item under a manual follow ("under publisher:ci's manual follow"), links to the
  channel's follows (`?tab=sources`), and its button says what it writes ("Make geo auto in prod": a
  named `auto` rule, the follow left as it is). A follow's mode change reads the home again. An
  upstream's DuckDB versions offer a development build to a repository upstream only ("the server's
  release versions" for core and community), the card words what the upstream does with them by its
  mode, and keeps a refusal shown (it is not re-keyed on the ETag: its choice starts again when the
  own list changes). *(post-PR review)* A passthrough channel's Sources tab reads its follows once its
  kind is known, and offers to follow only when that read is done and found none.
- *(drafting)* **The bootstrap** gets no new field: its passthrough channel stays an upstream made in
  it (`upstreams[].channel:`, its follow since 4a), and a follow's mode or a passthrough channel
  following an upstream made elsewhere are 5c's, when the bootstrap is rewritten as rules and
  follows.
- *(drafting)* A cells filter naming `would_land` (a dry run's count, never recorded) is `400` too.
- **Tests**: API (`internal/api/surfaces_test.go`: the follow's mode, the catalogue route's
  placements, events, answer, a failing channel and its grant, the tenant's own build left to a
  placement by hand (*(post-PR review)* a version placed by hand, then the same version for another
  DuckDB version not completed at its arrival), the passthrough route and its recovery, a tenant
  administrator's, the cells filter), the race (`internal/release/arrivalrace_test.go`, on the three
  dialects, a hook between a look and its inserts; *(post-PR review)* an upstream source ordered by its
  cells, read in the transaction, and a completion raced, placed not current by the pass after), the
  recovery in `internal/upstream` (*(post-PR review)* names added to the upstream later, a rule set by
  hand), the CLI (`TestAdminCLI`), the audit registry, the console's unit tests and end to end
  (`e2e/surfaces.spec.ts`), and DuckDB at the pin (`TestKitCatalogueRoute`: a publisher publishes into
  the catalogue, the channel following it places the build at its arrival, DuckDB installs it, a
  channel taking nothing serves nothing of it; `TestPublishRecipe` runs the page's CI recipe against
  the catalogue's route).
- **For extension-ci-tools and the extension template** (follow-ups there, not this repository's;
  4d lands only after they are merged), *done 2026-12-08*: hugr-lab/extension-ci-tools#13 (`9ce3966`):
  `kista_publish.py` and `_kista_publish.yml` publish into the catalogue by default (`--channel`,
  `channel` deprecated; removed with `--catalogue` and `catalogue` in `0f64905`, phase 5a-3), write the entry's metadata as `publisher:<name>` (the answer's `source`, or
  whoami's), send back the links and the licence text as read, check the summary and icon against
  the `limits` the metadata read answers, and print each build's `placed`; hugr-lab/extension-template#5:
  the kit at `9ce3966`, no `KISTA_CHANNEL`, a grant without a channel and a follow in its READMEs and
  `scripts/test-kista.sh` (kista at `fe6e841`), and DuckDB v2.0.1.
- **Left for later**: 4d removes the channel's publication route, Promote's route and screens (the
  console's **Promote…** then places from the previous channel) *(done, phase 4d)*; 5a the publisher's grants check
  (keys bind the tenant); 5b: with the shared catalogue, a publication places at its arrival only in
  the publishing tenant's channels, and `placed` lists only those; other tenants' channels take it by
  the pass; 5c the bootstrap's rules and follows.

### As built (phase 4d)

The removal. A build reaches a channel by a rule (each with a mode: `auto`, `manual` or `follow`) or
a follow, or by a placement by hand, which writes the name's `manual` rule where it has none; every
source lands in the catalogue, and the channel's delay is the one delay. The inventory is what went,
where it was, and what takes its place. *(drafting)* marks a choice the spec leaves open, made the
simplest way for the owner's review.

| Removed | Where it was | In its place |
|---|---|---|
| The home channel (`upstreams.channel_id`, its index and foreign key) | migration 0066; `upstream.Spec.Channel`, `store.Upstream.ChannelID`; the upstream's `channel` member (refused at its creation as an unknown field); `upstream add -channel`; `upstream.add`'s `channel`; the console's Home channel (New upstream, the list, the page) | a follow (`channel follow <t>/<c> upstream:<name>`, `PUT …/follows/upstream:<name>`, the channel's Sources tab). The bootstrap's `channel:` stays as sugar: the upstream and a follow there (`Spec.FollowIn`; a passthrough channel's one follow, `followPassthrough`) |
| Collisions: a name two upstreams of one channel list, two `*` in a channel (`collisions`), discovery's `ChannelNames` | `internal/upstream` (add, entries, discovery), the bootstrap's check (`config`) | none: each upstream is its own source; in a channel that follows both, the first follow set takes the name (the precedence) |
| `CheckSource`'s block of an upstream made in a passthrough channel | `internal/upstream` | the follow's checks (`store.PassthroughUpstream`): at a passthrough channel's creation, its follow again, the bootstrap's sugar |
| Succession (spec 0031; 4b: at an upstream's add, an entry, a discovered name; 4c: a passthrough channel's follow; the copies of a removed upstream's builds, `TakeReleases`, `Build.Copied`, `Build.Legacy`) | `internal/upstream`, `internal/release` (`checkSource`, `followName`), `internal/store` | none *(owner)*: a rule naming a removed source counts as none: in precedence (the first follow set that offers the name takes it, set order; the pass's due follows in set order), in serving's pull-through (`PullThroughFor`, `channelTakes`: a lazy or pull-through follow is asked) and in placement (a follow writes its rule when it takes the name; a placement by hand the manual rule); a rule naming a removed source places nothing *(review)*: `placeRule` leaves its leftovers (a version within the delay, the rest of a held version) and `insert` refuses a rule's placement of one under the lock. Nothing is transferred: *(review)* the rule records the removed source it replaced (`channel_sources.replaced`, `replacedBy`), whose releases alone the channel serves (`Snapshot.Serving`, `store.Served`) while the rule's source has never had a current release of the name (one with a sequence number, in any state, or a purged one), its delay included; the source's first current release clears it for good (`ClearReplaced` in `insert`; a not-current placement does not, a private or one platform's does: per name) *(review)*, so a later yank, purge or withdrawal never brings the old source back; a rule replacing a source that never had one passes on the one it replaced, so only one removed source is ever served; a passthrough channel records none *(review)*. A follow taking a name renews the channel's snapshot *(review)*. The release list's `selected`, the withdrawn and purged rows, the info index and the sources view (`SourceView.Serving`, the API's `serving`, the CLI's last column `SERVING`, the console's Sources tab; `Current` the served source's) *(review)* follow the served source; licences stay the rule's source's, so none is served during a replacement (a removed source's keys count for nothing). The console's **Promote…** is disabled, saying why, for a removed source's releases *(review)*. A passthrough channel following again takes the names once its new upstream brings them |
| `exporter.upstream`'s home channel | `internal/upstream/export.go` | the catalogue *(owner)*, until 6c reads the index: each cell from the upstream's own build its cell record holds (its original bytes and signature), no channel involved; a `conflict` cell's from the build the catalogue kept for the cell *(review, as before 4d)*: the newest of those that may leave (the cell record names no version; its error text is not read); rejected when private without `-private` (checked first *(review)*: a private upstream's cell with a record, then a private build, so nothing else of them is told), withdrawn, its body blocked in the tenant, or covered by an applied upstream revocation not lifted, each with its own words *(review)*; the bundle's revocations are those (blocks and applied upstream revocations of its builds), not a channel's yanks |
| The rule without a mode (an arrival's) | `channel_sources.mode = ''`; `SetChannelSource`, `SourceTenant`; `waiting` and the tell skipping it; `source.set`'s `arrival` member | every rule has a mode. Migration 0066 *(review)*: `manual` where the rule names a removed source, or where the channel's releases of the name from its source all came by promotion or a placement by hand (a promotion gate stays a gate); else `follow` where the channel follows the rule's source, `auto` for a publisher's or an upstream's (the channel served what landed), `manual` for the tenant's. A new rule set without one is `manual` (a passthrough channel's `follow`); `RuleNone` stays only as "keep the mode" |
| `release.Add` (an upload into a channel), `AddOptions.Unchecked` and `NotCurrent`; `release add` and `-unchecked`; the channel's publication route `POST …/channels/{c}/extensions/{ext}/releases` (`405` now) and its `current`; the events `release.add` and `release.publish` | `internal/release`, `internal/api` (`publishRelease`), `cmd/kista` | `AddToCatalogue` (`catalogue add`, `POST …/catalogue/extensions/{ext}/builds`, the kit's route), every build checked; then a rule, a follow, or a placement by hand (`release place`, the place route) |
| `release.Promote` and `PromoteOptions`; `release promote`; `POST …/releases/promote`; the event `release.promote`; a promotion's `from_channel` provenance | `internal/release/publish.go`, `internal/api`, `cmd/kista` | the place route: a promote holder places what the channel's previous channel of the order serves (4a), a channel administrator any version; the console's **Promote…** (an extension's page in a channel, the entry's rules, the pipeline) is that control, with the source the channel serves the name from |
| A publisher's signed request kept on releases (`releases.publisher_statement`, `publisher_signature`, spec 0023) | migration 0066 (the columns), `store.Release`, the release's answer members, the console's Signed request card | none *(review: the owner's "statements removed, trust the source")*: the build records the key (its provenance, `KeyID`), a placement who placed it |
| Source holds: `upstreams.hold_seconds`, `publishers.hold_seconds`, `builds.available_at` (the build's copy of its source's hold) *(drafting: dropped with them)* | migration 0066; `SetHold`, `SetPublisherHold`, `HeldVersions`; `upstream hold`, `publisher hold`; `…/upstreams/{u}/hold`, `…/publishers/{p}/hold`; the `hold` members; a catalogue entry's `held` and `held_until`, a build's `held` state and `available_at`; `catalogue.arrival`'s `available_at`, `catalogue.hold`'s `source` and `held`; the console's Hold cards, the publisher list's column, held chips, the queue's source holds; a passthrough upstream's "no hold" check | the channel's hold, the one delay (automatic placements only) |
| `early` | `PlaceOptions.Early`; `release place -early`; the place body's `early` (refused: an unknown field); `release.place`'s `early`; the console's early checkbox and **Place early…** | none: a placement by hand never waits. A revoked build is placed by no one *(drafting: before, a channel administrator's `early` placed one)*: a placement by hand skips the version's revoked builds and refuses only when none is left *(review)*, `ErrRevoked`, the problem type `revoked` (was `held`); an automatic placement within the delay is the pass's `errDelayed` |
| `follow_skips` | migration 0066 (the table); `FollowSkips`, `FollowView.Skips`; the follows' `skips`; the console's Skipped column, the queue's **Names a follow skips**, the matrix's skipped cell | `follow.skip`, told once per new build (4a). A name a publisher's follow does not take for its grants is told too, without a winner *(drafting)* |
| A channel's dismissal (of a follow's skip) | `decisions` (a `dismiss` with a channel: migration 0066 deletes them); `PUT …/decisions` (refused, `400`) | none: the tenant's dismissal (the channels taking a name) and the skips stay |

- **The gate**: the kit and the template publish into the catalogue by default (4c's follow-ups,
  done: extension-ci-tools#13, extension-template#5), so the channel's route can go.
- **Migration `0066_remove_home_channel_and_holds`** (SQLite, PostgreSQL, SQL Server; `min_reader`
  66): converts the rules without a mode, adds `channel_sources.replaced` *(review)*, deletes the
  channel dismissals, drops `follow_skips` and the columns above. SQLite drops `ix_upstreams_channel` before its column; SQL Server finds the unnamed
  foreign key by `sys.foreign_keys` (none found: it stops) and drops the default constraints of the
  hold columns first. An upstream made in a channel has been followed there since 4a, so a former
  home channel keeps following it. `TestMigrationRemoveHomeChannel` (three dialects) seeds a level-65
  store and checks the drops, the conversions, reads and writes without the columns, and that a
  level-65 binary stops.
- **What the removal needed besides**: a publisher's documents (spec 0011) attach to a body it
  published into the catalogue (`PublishedBy` reads builds, and releases a channel's publication
  made before) and *(review)* that no other source of the tenant that still exists holds; the API and CLI tests build
  checked files (`symtest.ELF`), as the catalogue checks every build. The release package's own
  tests keep a test-only `AddPlaced` (`export_test.go`) *(review, not done)*: those tests check a
  release's mechanics on bodies for platforms the checks cannot build (an ELF of x86-64 only) and
  verify signatures over the bytes they wrote; rebuilding their bodies as checked ones broke nine of
  them for no gain.
- **Licence keys** *(review)*: a publisher's build's keys count once the build is released in a
  channel of the tenant (`countedBuild`'s `releasedBuild`: its build in the catalogue alone makes no
  key live, so a channel's delay covers a stolen publisher key, as a source's hold did); an
  upstream's once it has landed in the catalogue (`upstreamAvailable`: its bytes verified by its
  source's signature), until its upstream yanks it (an applied revocation) or blocks its body, or it
  is purged for good and released nowhere (`neverPlaced`) *(review)*, in `LiveLicenseKeys` and the
  keys listing. `SuppliedBy` takes an upstream's
  build in the catalogue too, so the relay keeps a licence while the build waits for a delay or
  after a yank, and a bundle's licences are taken at import whatever the site channel's delay
  (the import still places its arrivals first).
- **The review's other changes** *(review)*: the promotion route answers `405`; the console's
  **Promote…** offers a target the caller administers or whose previous channel in the order is
  this one (every target with promote when the order cannot be read), with the version's selected
  source, live (active or deprecated) versions, and a 404 worded; a channel's Follow form suggests
  the tenant's upstreams and publishers, and an upstream's page names the channels that follow it;
  the bootstrap plans and makes an existing upstream's missing follow in the section's channel
  (one that exists or one it makes in the same run), checked at plan time as `SetFollow` checks it
  (`followRefusal`: the package type, a passthrough channel's one follow, `PassthroughUpstream`);
  a removed CLI command or flag prints its replacement before the usage (a flag: an argument that
  starts with `-`); removing a publisher renews the tenant's channels' snapshots, as an upstream's
  removal does; dead code (the promotion
  origin, a single release's answer, `FirstFollower`, `UpstreamRemoved`, a queue situation's
  string form) and stale texts go.
- **Tests moved, not dropped**: onto `catalogue add`/`AddToCatalogue` and `release place`/`Place`
  (the CLI, the API, the release, upstream and serve packages, DuckDB at the pin), onto `FollowIn` and
  `channel follow` for an upstream's channel, onto `follow.skip` events for a follow's losses, onto
  the place route for a promotion (`TestPlacementAndBlocks`, `TestSignedReplayPromotionAttachment`,
  the console's), onto the channel's delay for a hold (`TestChannelDelay` at the pin, `TestHoldRoutes`).
  Deleted with their mechanism: the store's `TestMigrationHolds` (migration 0040's columns),
  `TestHoldReadLocked` and `TestHeldUntil` (source holds); the release package's `TestPromote`
  (`Promote`; the promote holder's placement is 4a's tests'), `TestPlaceEarly` (`early`),
  `TestReleaseAfterRevocation` and `TestBuildCollectedDuringIntake` (a release written after its
  build on the channel's route; the catalogue's route answers `401` for a key removed in flight, and
  keeps a landed build from the collector), `TestTenantBytesLimitInFlight` (`Add`'s build in flight
  before its release; an intake counts at its insert) and `TestNoTellWithoutMode`; the bootstrap's
  refusal of two upstreams of one channel listing one name (now planned as made, and accepted by
  `config`); the console's `promoteFrom` (the queue places), `MirrorHold` and the follow skip's
  dismissal; *(owner)* succession's tests (`TestSuccessorCopy`, and in `internal/upstream`
  `TestUpstreamSuccessionOtherBody`), the others turned to the new expectations
  (`TestUpstreamAddedAgain`, `TestNoSuccessionByEntry`, `TestNoSuccessionByDiscovery`,
  `TestUpstreamWithoutChannel`, the passthrough recovery), with the reviewers' probes as
  `TestRemovedSourceFirstFollowWins` and `TestRemovedSourceLazyFollowAsked`, and the post-PR
  review's as `TestRemovedSourcePlacesNothing`, `TestReplacedSourceServedOnce`,
  `TestOneRemovedSourceServed`, `TestExportConflictKeptBody`, `TestBundleLicenceWithinDelay`,
  `TestRelayKeepsLicenceAfterYank` and `TestRemovedCommandValues`, and the second post-PR review's
  as `TestTakeNameRenewsSnapshot`, `TestNotCurrentKeepsReplacement`, `TestReplacedBy` and the
  upstream revocations in `TestLiveKeysPerEntry`.

### Plan (phase 5a)

*(drafting, 2026-12-08, checked at `97077a1`.)* The questions it raised (Q1 to Q14) were decided by
the coordinator, drafting within this spec (Decisions, at the end, *(coordinator)*); the plan's review
brought more, marked *(coordinator, review)*. Both go to the owner.

**What 5a lifts, and what waits for 5b** (Q1). The Data model dropped `tenant_id` in 5a from
`upstreams` and its children, `bundle_*`, `attachments` and `tenant_credentials`, and dropped
`client_keys`; but an upstream's tenant is read by the services 5b moves: the upstream routes'
grants, its events and its run's actor (`upstream:<tenant>/<name>`), the tenant's upstream lock, its
credential (`tenant:<name>`, signed with that tenant's `client_keys` row; the configuration's
`credentials[].tenants`, `bundle_keys`, `bundle_sources`), the licence relay writing into that tenant
(`license_syncs.tenant_id`), its revocations applied as that tenant's blocks and yanks, the cells caps
(`tenant_cells`). Without the tenant and without those services there is no tenant to authorize, to
relay licences into or to apply a revocation in, and no key to sign a credential's assertion. **5a
lifts the catalogue itself (`builds`, `build_license_keys`, `entry_meta`) and `sources`; the upstream
family, bundles, credentials with `client_keys`, and attachments lift in 5b with their services.** In
5a nothing changes in who sees or does what but the publishers: every per-tenant service reads the
server's rows through the tenant's sources.

**The publishers** (Q2). 5a drops `publishers` ("keys bind the tenant"); 5b's "a tenant as a source"
(the take-back, the catalogue routes under `tenants/{t}`) and the `publishers.tenant_keys` setting are additions
on top. The drop needs the keys' smallest surface in 5a, since the publisher routes, `kista admin
publisher`, the console's Publishers screen, whoami's answer to a signed request, the `publisher:`
grants and `followLimit` all read `publishers`; deferring it would need a clean-store check in 5b too
(`publisher:<id>` builds cannot be merged into one tenant source without guessing). So 5a-3 carries
`…/tenants/{t}/publisher-keys`, `kista admin tenant publisher-key`, the console's keys list and
whoami's `{"tenant","source","key"}`.

**Pull requests.** Four, in this order, each with its migration where the schema changes
(`min_reader` its number), its three reviews and its docs; `main` builds and works after each, and
the DuckDB cases at the pin run after each (5a-3 moves the publisher cases; the others change nothing
DuckDB sees). Every migration of 5a that changes meaning carries the same precheck, `liftClean` (Q3,
Q4): the 4a check (any upstream, publisher or build) and any row naming a source (`channel_sources`,
`channel_follows`, `decisions`, `purged_slots`, `entry_meta`, `licenses`, `withdrawn_versions`,
`download_counts` and `download_installers` with a source; those of these tables that exist at its
level), naming the first, "start from a fresh store"; a freshly bootstrapped store, its tenants,
channels, keys, issuers, grants and groups, passes. Migration tests seed with raw SQL at the level
below the migration they test *(coordinator, review)*.

1. **5a-1, the settings** (no migration): *implemented, 2026-12-08*. No hardcoded limits: the
   constants are settings with the values they had as defaults (Q5, Q6), their names final before
   v0.2.0 *(coordinator, review)*: `upstreams.max_per_host` (2, `PerHost`, 1..32), `pull_queue` (256, at most
   65,536: allocated at start, about 120 bytes a slot), `pull_tenant_share` (32), `pull_caller_share`
   (8; a share above the queue is the queue), `pull_max_per_tenant` (4; at most `concurrency` − 1, at
   least 1), `pull_tenant_per_minute` (60, at most 100,000), `pull_max_per_host` (1, 1..32, a lazy
   mirror's first requests a host and tenant) and `negative_max` (10,000; eviction down to nine
   tenths, never all unless it holds one); `catalogue.keep_landed` (3; lowering it is one-way) replaces `KeepLanded`;
   `catalogue.max_entries` goes, so `catalogue.max_bytes`, a source's backlog as before, bounds it
   alone (a file that sets `max_entries` is refused: the upgrade notes say delete it first). Each
   share is bound alone by a test (a fresh `Puller` per limit, `admit` internally); the byte tests set
   `max_bytes` to the backlog's bodies, so the backlog counts, and the administrator's add is tested on
   the bounded service.
2. **5a-2, one storage domain and the limits** (migration `0067_one_storage_domain`): *implemented,
   2026-12-08*. Precheck: a
   tenant with `deleted_at` null (live, suspended or being deleted) whose domain is not `default`,
   the error naming it and its domain *(coordinator, review: a deleted tenant's leftovers of another
   domain in `blobs`, `blob_claims`, `blob_tombstones`, `icon_claims` and `icon_tombstones` are
   deleted by the migration, their objects left in a store kista no longer uses, which the upgrade
   notes tell the operator to delete — its prefix, or its whole bucket only if no other domain uses it; a tenant being deleted is waited for, not a fresh store)*. It copies the `default` domain's pin (kind, store id) into
   `deployment` *(review: the row is always there, made before any domain was pinned, so no insert)*,
   then drops `storage_domains`, `tenants.storage_domain`, `limit_bytes`, `limit_upstreams`,
   `limit_publishers` (SQL Server: the domain column's default constraint first). The blob tables keep `domain`,
   always `default`; `blob.domains` holds exactly one domain, named `default` (every `deploy/` recipe
   names it so). Gone: the tenant's domain (store, `CreateTenant`, the bootstrap's `tenant.domain`, the
   API's `storage_domain`, `tenant create -domain`, `blob verify|gc -domain`, the console's field and
   column, `tenant.create`'s field); the limits `bytes`, `upstreams`, `publishers` (store, `limits:` and
   the bootstrap's, the API, `tenant limits`, `Limits.tsx`; `TenantBytes`, the bytes locks and room);
   an upstream's and a publisher's count meets its ceiling until 5b and 5a-3. The collector's domain
   joins through `tenants` go. Tests: the bytes limit's go (`TestTenantBytesLimit`,
   `TestTenantBytesLimitIcons`, `TestTenantBytesLimitFoundAgain`, `TestTenantBytes`,
   `TestTenantLimitPublication`, `TestTenantLimitsIconWithFirstBuild`, the tenant-limit rows of
   `TestTooManyTypes` and `TestUsageErr`; `TestTenantLimits`, `TestTenantLimitsConcurrent` and
   `TestTenantLimitsAPI` keep `channels`); `TestLazyAskAtTenantLimit`, `TestPullAtTenantLimit`,
   `TestRunAtLimitKeepsBodies`, `TestRunAtTenantLimit` and `TestRunMeetsTenantLimit` are converted to
   `catalogue.max_bytes` *(coordinator, review)*. The
   upgrade notes: removing `tenant.domain` and the limits changes an applied bootstrap section's
   digest (`kista admin bootstrap -accept`). Docs: `storage.md`, `configuration.md`,
   `tenants-and-channels.md`, `commands.md`, `api.md`, `console.md`, `security.md` (storage isolation
   goes), `backup-restore.md`, `upgrading.md`.
   *As built* *(drafting)*: the blob package keeps its domain argument, always `default`
   (`store.DefaultDomain`); its service takes one domain, named `default`, its pin read and written in
   `deployment` (`GetBlobPin`, `PinBlob`); the configuration's overlap checks between domains, the
   missing-domain report (`MissingDomains`, `blob check`'s tenant lines) and the tenant's domain in
   serving go, serving refusing a body only while the domain is found public. The collector's reads of
   builds, icons, attachments and upload chunks name no domain. With the bytes limit go its locks,
   its room checks on every intake and icon, the `tenant-limit` branches of the publication and
   metadata answers, and the start-up fill of builds' lengths (`FillBodyLen` stays the collector's
   until 5a-4). The limits' ETag is `"l<channels>"`. A bootstrap section's digest moves with this
   version (`Defaulted` filled the domain in): every applied one takes `-accept`. The converted tests
   are `TestLazyAskAtFullCatalogue`, `TestPullAtFullCatalogue` and `TestRunAtLimitKeepsBodies` (with
   `TestRevocationRemote`'s run at a full catalogue), a full catalogue made by an entry's icon where no
   build is placed nowhere; *(review)* `TestRunAtFullCatalogueStart` (`TestRunAtTenantLimit`'s: the
   catalogue full when the run starts, so the cells holding no body are `skipped_at_limit` without a
   request, in a dry run too, their records untouched, a yank kept, the run not failed, and the next
   run with room lands them) and `TestRunMeetsFullCatalogue` (`TestRunMeetsTenantLimit`'s, the
   upstream followed by no channel so what it lands stays in its backlog: one cell lands, the first
   refusal fails its cell and stops new downloads, a cell holding a body runs and keeps it, the run
   ends failed and its next run comes on time); the SQL Server sum of icons past 2 GiB moved to
   `TestEntryMeta`. New: `TestMigrationOneStorageDomain` (three dialects: the pin moved, the columns
   gone, `channels` kept, a deleted tenant of another domain passing with its five tables' rows of
   that domain deleted and the default domain's kept, a live, a suspended and a deleting tenant on
   another domain refused with nothing applied), `TestDeploymentAndBlobPin` and *(review)*
   `TestUpstreamPublisherCeilings` (ceilings of 1: the second upstream and publisher refused `400`).
   *(Review)* the bundle import no longer marks its ingest `WithoutLimits` (no limit it would lift),
   the collector's queries name the one domain, the CLI's message for a removed limit names
   `catalogue.max_bytes` and `limits.ceilings.upstreams|publishers`, and the upgrade notes say how to
   check a store before upgrading and how the Azure template's bootstrap job takes `-accept`. No
   `deploy/` recipe, chart value, template or form names another domain or a removed limit.
3. **5a-3, the publishers become the tenant's keys** (migration `0068_tenant_keys`): *implemented,
   2026-12-08*. Precheck
   `liftClean` (a bootstrapped store with `bootstrap.upstreams` is refused: the upgrade notes say so).
   Schema: drops `publishers`; `publisher_keys` made again without `publisher_id` (the tenant;
   fingerprint unique per tenant); `grants` and `package_group_grants` lose `publisher_id`, its foreign
   key and checks and the kind `publisher` (`issuer_id` not null; SQLite rebuilds both with their rows,
   `foreign_keys_off`; PostgreSQL drops the column and replaces the kind check; SQL Server drops the
   constraints by name or by `sys.check_constraints`/`sys.foreign_keys`, as 0066), a three-dialect test
   showing issuer and group grants kept *(coordinator, review)*; `ux_builds_slot` covers the tenant's
   source (a second body of a version is `409`, in any channel: the upgrade notes say so);
   `build_license_keys.source_kind` is `tenant` or `upstream`.
   - **The tenant's source** is `tenant:<id>` from here, shown `tenant:<name>`, and not relabelled in
     5a-4 *(coordinator, review)*: a key's build and an administrator's upload are one source (Q9),
     followable, with `auto` rules, placed at its arrival (`PlaceBuild`); `followLimit` and its
     `follow.skip` without a winner go; `Withdraw` and `VersionWithdrawn` name it; the `catalogue-full`
     text loses "a new publisher is the way out".
   - **Licensable** *(coordinator, review)*: its key rows are `('tenant', <tenant id>)`; every build's
     key block is recorded, an administrator's upload's too (the tenant is one trusted source);
     `countedBuild` counts its builds as a publisher's were, once released; `sourceExists` is the tenant
     not deleting; the licences service, CLI and console take it as an entry. Specs 0021 and 0035 get
     their notes.
   - **A key** holds no grant and only publishes (Q8): the actor of its request is `publisher:<tenant>`,
     the same for every key, the key's id (`key`) and `fingerprint` in the events of what it did
     *(coordinator, review)*; it reaches
     `POST …/catalogue/extensions/{ext}/builds`, the metadata's `GET` and `PUT`, the icon's `GET`,
     `POST …/extensions/{ext}/attachments` and whoami; the release reads and the place route drop
     `publishers: true` (no `promote`). A document supersedes and attaches within the tenant's source,
     whatever key wrote it. Every build of the tenant's own source takes the tenant's auth lock
     (`buildLocks`, which a key's removal and a withdrawal take too), and `PublicationLive` checks
     the signing key by its id. `purge_held` on a key's removal stays until 5b's `take_back_since`.
   - **Surfaces**: `…/tenants/{t}/publisher-keys` and `kista admin tenant publisher-key add|list|remove`
     (the removed `publisher` commands print it); the event kinds `publisher.add` and
     `publisher.remove` go, the keys' events target the tenant; the auditor reads the keys; the
     console's keys list (it adds a key), and the console unit and Playwright tests that name
     publishers; the grants API and console refuse a `publisher:` principal; the ceiling `publishers`
     goes, `publisher_keys` (per tenant) stays.
   - E2E: `TestKitCatalogueRoute`, `TestPublishRecipe` and the other publisher cases onto a tenant key
     and a follow of the tenant. Docs: `publishing.md` (its CI recipe), `access.md`, `security.md`,
     `concepts.md`, `catalogue.md`, `licensing.md`, `attachments.md`, `observability.md`, `api.md`,
     `commands.md`, `console.md`, `configuration.md`, `development.md`, `tenants-and-channels.md`,
     `upgrading.md`, and *(coordinator, review)* `upstreams.md` (the `publisher:<name>` source row, "never
     `tenant`" for follows, the tenant source's rule per channel), `administration/index.md`,
     `deployment/azure.md`, `deployment/air-gapped.md`, `backup-restore.md`, `storage.md`, `state.md`,
     `index.md`. Follow-ups, not a gate (both pin kista): extension-ci-tools' `kista_publish.py`
     (whoami's `source`; `--check` checks the key only) and the extension template's READMEs and test
     script, *done 2026-12-09*: hugr-lab/extension-ci-tools#15 (`0f64905`) works with tenant keys and
     with an older kista and removes `--channel`/`--catalogue` and the workflow's `channel`/`catalogue`
     inputs; hugr-lab/extension-template#7 moves its kit pins to it (its kista pin moves once 5a-3 is
     on main). The docs say to use the kit from `0f64905` or later (an older kit's `--check` fails
     against this kista, its `--entry-summary`/`--icon` stop before the upload). Speed *(coordinator, review)*: no new test waits out a real timeout (the store's clock or
     a short setting instead); the `internal/upstream` shard is at its CI limit.
   *As built*: `store.TenantSource(id)` (`tenant:<id>`) replaces `SourceTenant` and
   `publisher:<id>`; `ValidSource` takes `tenant:<id>` and `upstream:<id>` only, the bare `tenant`
   refused; `SourceLabels`, `SourceLabel` and `ResolveSource` name the tenant's own source
   `tenant:<its name>` (another tenant's name is no source); `InsertRelease` defaults a release's
   source to its tenant's. The key surface: `store.PublisherKey` without `PublisherID`,
   `PublisherKeys(ctx, tenant)`, `DeletePublisherKey(ctx, tenant, id)`, `PublisherKeyByFingerprint`
   answering the key alone, `MaxPublisherKeys` per tenant; `PurgeHeld(ctx, tenant, key)` purges one
   key's entries of the tenant's source (an administrator's entry, no key, is never a key's);
   `PublicationLive(ctx, key)`. `buildLocks` takes the tenant's auth lock for every build of its own
   source: a withdrawal of the tenant's own source takes it too, so an administrator's
   upload racing a withdrawal is seen as a key's is. The actor `authz.Actor{Kind: ActorPublisher, ID:
   <tenant>, Tenant: <tenant>}` holds no principal; `Grants.Allow` lets it `publish` any name of its
   tenant and nothing else (no `promote`, no reads, nothing on a channel). `auth.Publication` is the key alone
   (`KeyID`, `Fingerprint`). `release.Publication` loses `KeySources`; `tenantKeys` records a key
   block for every build of the tenant's own source (`KeySourceTenant`), refusing a malformed one
   whoever adds it. `followLimit` and the follow's grants check go; `PlaceBuild` places every source's
   arrival, and `kista admin catalogue add` calls it too, logging each placement. The
   CLI: `tenant publisher-key add|list|remove`; every `publisher …` command exits `2` naming it.
   `liftClean(migration)` drops `publishers` from its list after 0068. Migrations 0064's and 0066's
   tests stay pinned below 68 (`TestMigrationCleanStore` at 63, `TestMigrationRemoveHomeChannel`
   and `TestMigrationUpstreamFollows` at 66, their reads through today's code dropped); the 4a
   tests pinned at 63 go, with `GetUpstreamAt63`; `TestMigrationEntryMetaLinks` stops at 67. New:
   `TestMigrationTenantKeys` (three dialects: the issuer and group grants kept as they were, the
   publisher kind, a grant without an issuer and a publisher's key record refused by the schema, a
   second body of a tenant-source version refused by `ux_builds_slot`, `min_reader` 68),
   `TestMigrationLiftClean` (each refusal, named; download statistics without a source pass),
   `TestTenantKeyRecords`, `TestGrantsIssuerOnly`, `TestPublisherKeyActor` (authz: a key publishes
   any name of any type in its tenant, nothing else), `TestTenantKeysRecorded` (a key's publication
   and an administrator's upload record the key block, a malformed one refused for both, counted once
   released). `catalogue.arrival` names the key's id (`key`) for a key's publication. The tests that
   named a publisher move onto the tenant's keys and source: `TestSignedPublishing` (the routes a
   key reaches and the `401`s elsewhere, whoami, every key `publisher:acme`, the key's id in the
   events, `/publishers` `404`, a `publisher:` grant `400`), the auditor's reads of the keys, the
   ceilings (`upstreams` and `publisher_keys` of 1). Where a test set the tenant against a publisher
   (two own sources), an upstream is the second source; the cases with no meaning left go (a
   publisher's grants narrowing a follow and its `follow.skip` without a winner, the tenant's source
   refused a follow or an `auto` rule, a publisher's removal, a copycat publisher's licence entry), and
   the inverted ones assert the new behaviour (the tenant's source followed and `auto`, placed at its
   arrival, `source.waiting` told for it, a second body of its version `409`). The DuckDB cases
   publish with a tenant key and follow `tenant:acme`; the console's Publishers screen is
   **Publisher keys** (`PublisherKeys.tsx`) and its Playwright setup registers one key. No test
   added waits out a real timeout (`internal/upstream`: 75 s on SQLite, 345 s on three engines).
   The review's fixes *(coordinator, review)*: a key's attachment checks the key live in its
   transaction (`PublicationLive` under the tenant's auth lock: a key removed in flight is `401`);
   each key has its own upload slots and metadata write rate (keyed `publisher:<tenant>/<key id>`,
   the actor unchanged); the event member `key` is a publisher key's id wherever a key acted, with
   `fingerprint` (`catalogue.arrival`, `catalogue.meta`, `attachment.add`; `catalogue.purge`'s is
   the removed key's), and an upstream's arrival names the key that verified its file
   `upstream_key`; `Grants.Allow` denies a key any channel-scoped resource;
   `limits.ceilings.publisher_keys` is 100 by default and counts unexpired keys only, so a rotation
   never waits for a removal; the licence entry form `tenant-id:<id>` goes (it only aliased
   `tenant:<name>`); the placement pass asks no authorizer; a bare `kista admin publisher` and a
   `publisher:` principal name `tenant publisher-key add`; the cloud and kind recipes place from
   `tenant:acme`. Tests: `TestKeyAttachmentRemovedInFlight`, `TestKeysUploadSlots` (and the
   metadata rate per key in `TestEntryMetaRoutes`), `TestPublisherPrincipalRefused`, the flipped
   channel row of `TestPublisherKeyActor`, the unexpired count in `TestTenantKeyRecords`;
   `TestUpstreamPublisherCeilings` is `TestUpstreamAndKeyCeilings`. The post-PR review's
   *(coordinator, post-PR review)*: the default in force is `store.DefaultCeilings()`'s (100: the
   configuration's ceilings replace `MaxPublisherKeys` at start), tested with the ceilings in force
   before any is set (`TestCeilingsInForceAreTheDefaults`, `TestCeilings`); every key a tenant
   holds, expired ones included, is at most twice the ceiling, an add past it refused naming the
   expired keys to remove (no automatic deletion); a key's `authz.refused` and `request.failed` name
   the key (`key`), and the event writer coalesces refusals per key, the actor written unchanged
   (`TestRefusalPerPublisherKey`). `Attach` keeps the tenant's auth lock: no test shows the key
   row's lock alone ordering the insert against the key's removal on all three engines.
4. **5a-4, the sources and the catalogue lifted** (migration `0069_sources`): *implemented,
   2026-12-09*. Precheck `liftClean`.
   Schema, three dialects, made again empty where the precheck guarantees it (no copy):
   - `sources (id, kind, name, removed_at, tenant_id)`: `kind` `upstream` or `tenant`;
     `ux_sources_live` unique on `(kind, name)` where `removed_at` is null (partial on SQLite and
     PostgreSQL, filtered on SQL Server). A source's id is its tenant's or upstream's id (Q10).
     `tenant_id`, nullable, until 5b drops it *(coordinator, review)*: an upstream's row carries its
     tenant, a tenant's row its own id, so a removed upstream's builds stay attributed to its tenant
     (listing, purge, attachments): **the tenant's sources** are the rows with its id, removed ones
     included. The migration writes one row per tenant, `removed_at` the tenant's `deleting_at` for one
     deleting or deleted (a migration test seeds both); a tenant's creation and an upstream's add write
     theirs (upstream names unique among live sources, server-wide; *(coordinator, review)*: until 5b
     an upstream's name is unique among its tenant's live upstreams, 5b making it server-wide; a
     tenant source's name is its tenant's, unique for good by `tenants.name`, which keeps a deleted
     tenant's; no squatting of another tenant's names, no cross-tenant `409`); an upstream's removal
     marks its
     row and deletes the upstream as today. `tenants.name` stays unique for good (Q14: spec 0019's
     rule, the owner's): no index change.
   - `builds`: no `tenant_id`, `legacy_duplicate`, `UNIQUE (id, tenant_id)`, `ix_builds_tenant_body`;
     `ux_builds_source` on `(package_type, source, name, body_hash)`, `ux_builds_slot` on
     `(package_type, source, name, package_version, platform, slot)`, the other indexes without
     `tenant_id`.
   - `build_license_keys` and `entry_meta` (key `(package_type, source, name)`): no `tenant_id`.
   - `releases` keeps `tenant_id` (the channel's), its foreign key to `builds` by `build_id` alone,
     `source` without its default `'tenant'`; `release_signatures` made again with it.
   - Stored labels stay text, `upstream:<id>` and `tenant:<id>`, without a foreign key (Q12); the one
     exception is `build_license_keys`, which keeps its pair `(source_kind, source_id)`.
   **Every statement touching builds** *(coordinator, review)*: a build's tenant in a predicate becomes
   the reading tenant, a parameter (`b.tenant_id = c.tenant_id` in `DueRules` and `DueFollows`,
   `bl.tenant_id = b.tenant_id` in `FollowOffers` and the live licence keys, `c.tenant_id = b.tenant_id`
   with purged slots, `o.tenant_id = b.tenant_id` in `CrowdedLanded`, the blocks list's join); a read by
   hash or id filters `b.source IN (the tenant's sources)` (`BuildOf`, `DeleteEntry`, `PublishedBy`,
   the withdrawal's and the revocations' builds, the build reads of the purge, the attachments and the
   licence keys); a server-wide read (the collector, the trim) names no tenant. None is just dropped.
   Each class is tested with two tenants whose sources hold one body. `Build.TenantID`,
   `EntryMeta.TenantID` and `LandedBuild.TenantID` go: the intake's tenant (the publishing tenant, or
   the upstream's, `sources.tenant_id`) is passed to `catalogue.arrival` and `PlaceBuild`.
   **The deletion fence**: when a tenant's deletion starts, its source and its upstreams' sources are
   marked removed (Q11), and an arrival from a removed source is refused under the lock.
   The API, the CLI and the console keep showing a removed source as `upstream:(removed)` until 5c
   (Q13). The collector is server-wide (no `tenants` join; `DeleteBuild` drops the entry's decisions in
   every tenant once no build of it is left; `FillUsedAt` and `FillBodyLen` go: no replica below 69
   runs); the trim groups by source. The reaper: `builds`, `build_license_keys` and `entry_meta` leave
   `reapSteps`; its source rows stay (`TestReapCompleteness`: `builds`, `build_license_keys`,
   `entry_meta`, `sources` global). Docs: `catalogue.md`, `upstreams.md`, `tenants-and-channels.md`,
   `storage.md`, `api.md`, `commands.md`, `console.md`, `upgrading.md`.
   *As built*: the three dialects make `sources` (primary key `(kind, id)`; an upstream's name unique
   among its tenant's live upstreams until 5b by a partial or filtered index; a tenant source's name
   is its tenant's, unique for good by `tenants.name`; `ix_sources_tenant`), write one row per tenant (`removed_at` its
   `deleting_at`, else its `deleted_at`), and drop and make again empty `builds`, `build_license_keys`,
   `entry_meta`, `releases` and `release_signatures` (SQLite with its foreign keys off), `min_reader`
   69; `ix_builds_body` takes the columns `ix_builds_tenant_body` included (PostgreSQL and SQL
   Server). A tenant's sources are SQL of their own, `sources.tenant_id` read through a dialect's
   concatenation (`sourcesOf`: `kind:id` of the rows with the tenant's id, removed ones included):
   every read naming a tenant filters `b.source IN` them (`BuildOf`, `SourceBuilds`, `NeverPlaced`,
   `SourceVersions`, `EntryVersions`, `EntryExists`, `EntryMeta(s)`, `SourceUsage`, `DeleteEntry`,
   `PublishedBy`, `TouchBuild`, the attachments' reads, `Withdraw`, `UpstreamBuilds`, `BodyUses`,
   `BlockedBuilds`, the licence keys); the reading tenant is a parameter where a build's tenant was
   (`DueRules` and `DueFollows` by the channel's tenant, `FollowOffers`' blocks, `neverPlacedIn`'s
   purged slots, `releasedBuild`'s release and block, `upstreamAvailable`'s block; the licence-key
   reads name it once, `(SELECT CAST(? AS varchar(36)) AS tid) rt`). `SourceLive` reads a source's
   row with a shared lock and answers its tenant: `FindOrInsertBuild` takes the source's tenant from
   it for the withdrawn versions and the purged slots (`SlotTaken(tenant, b)`), and refuses a removed
   source (the fence; `WritableTenant` there goes). `CreateTenant` and `InsertUpstream` write the
   rows, `DeleteUpstream` and `StartDeletion` mark them removed. The release service's item carries
   its tenant (the intake's; a placement uses the channel's), passed to `catalogue.arrival`,
   `PlaceBuild(ctx, tenant, b)` (the API's, the CLI's `catalogue add`) and the intake's reads;
   `BuildFrom` takes no tenant. A withdrawal bumps every channel holding a release of what it
   withdrew; `dropEntryDecisions` drops in every tenant. The reaper's four tables are `GlobalTables`.
   Tests: `TestMigrationSources` (three dialects: the rows of a live, a deleting and a deleted tenant,
   the columns gone, a release's source required, the live names' uniqueness, `min_reader` 69),
   `TestMigrationLiftClean` at levels 67 and 68 (0068's and 0069's refusals), `TestTwoTenantsOneBody`
   (two tenants' sources holding one body: every class above, the collector over both, a removed
   upstream's builds still its tenant's, an arrival from it refused, its name free again in its
   tenant; mutation-checked per filter), `TestReapTenant` (the fence, the
   sources removed at the start, the catalogue's rows kept), `TestReapCompleteness`. Tests that
   created tenants or upstreams at an older level seed raw rows (`oldFixture`, `rawSource`);
   `TestMigrationEntryMetaLinks` reads 0056's columns by raw SQL at 67; seeded upstreams of two
   tenants share a name (unique per tenant until 5b).
   The review's fixes *(coordinator, review)*: a write names its tenant and the store checks it
   against the source's row (`OfTenant`): `FindOrInsertBuild(ctx, tenant, b)` refuses a source of
   another tenant (`ErrInvalid`), `InsertRelease` a build whose source is not one of the channel's
   tenant's (the composite foreign key's place) and the release service checks every item under the
   channel's lock, hand placements too; `PutEntryMeta` updates only the tenant's sources' rows and
   inserts none of another's. "The reading tenant's own source" compares with `TenantSource(the
   channel's tenant)` (`publicOf`, a release's visibility, `Place`, `buildLocks(tenant, b)`); no tenant
   is read off a label (the CLI's `catalogue add` reads the tenant). The deletion fence answers as
   the closed tenant (spec 0019): `SourceLive` answers `ErrDeleting` for a removed source whose tenant
   is being deleted (the API's `404`, a bundle import stopping), `ErrSourceGone` for a removed upstream
   of a live tenant. Lock order: an arrival reads its source's row first, so `RecordLicenseKeys`
   checks that row (`removed_at IS NULL`), not `tenants` or `upstreams`, and `DeleteUpstream` marks
   its source removed first; `LiveSource` and the key records' `sourceExists` read
   `sources.removed_at`. Indexes: `ix_builds_source_created` and `ix_builds_source_name` lead with
   `source`, `ix_entry_meta_source`, SQLite's `ix_builds_body` covering `(body_hash, body_len, source,
   landed, withdrawn_at, id)` (SQL Server's plans for `SourceUsage`, `UpstreamBuilds` and `PurgeHeld` seek,
   about 190 logical reads over 200,000 builds). Upstream names are unique in their tenant until 5b
   (`ux_sources_upstream (tenant_id, name)`, live rows; *(post-PR review)* no index on tenant
   sources' names: `tenants.name` keeps every tenant's, a deleted one's too). One set of kinds
   (`KeySourceTenant`, `KeySourceUpstream`, `splitKeySource`); `Store.SourceTenant` and
   `TenantOwnSource` go. Tests: `TestTwoTenantsOneBody` gains the writes (a build arriving in another
   tenant, a cross-tenant release, another tenant's metadata), `TestDeletionFence` (PostgreSQL and SQL
   Server: a build in flight lands and the deletion waits; a build reading its source during an
   uncommitted deletion waits and is refused as the closed tenant; a key record after the source's
   read never deadlocks), `TestTrimPerSource` and the release's `TestTrimLandedPerSource` (two
   tenants' sources sharing a name, platform and slot keep their own versions; an entry's last build
   takes its own source's decisions only). The post-PR review's *(coordinator, post-PR review)*: the
   reaper deletes the `entry_meta` rows of the tenant's upstreams' sources (removed ones included),
   only its own source's metadata staying (the owner's "a deleted tenant's versions stay";
   `TestReapTenant` seeds both); the CLI's `catalogue add` reads the tenant before the build lands;
   `TestDeletionFence` sees each wait in the database's lock waits (`pg_stat_activity`,
   `sys.dm_exec_requests`) and the deletion's writes by a channel closed after `StartDeletion`,
   never assumed from a delay (stable with a 350 ms delay before the deletion, and with `-race
   -count=20`); comments say "the catalogue" and "the tenant's sources", never "the tenant's
   catalogue".

**What a tenant's deletion removes after 5a**: every per-tenant table of the Data model, and until 5b
also its upstreams with their children, revocations, blocks, yanks and licence syncs, its bundle
uploads and imports, credentials and client keys, attachments, withdrawals; its own licences (after
5b too: a tenant's licences are its rows); never a build or
a source's row (marked removed at the deletion's start), nor a build's licence keys or an entry's
metadata. What the tenant's own source published that the catalogue keeps stays *(the owner,
2026-12-09: "a deleted tenant's versions stay")*: its landed builds (within `keep_landed`) and
withdrawn builds, their bodies and licence keys, its entries' metadata and icons, with the actor
identifiers they record (`created_by`, `provenance`, `set_by`, `withdrawn_reason`); from 5c a server
administrator reaches and purges them through the server's catalogue routes. A build that was only
released (the reap deletes its releases) is collected a grace after its last use, and a removed
upstream's landed builds go with the collector and the trim.

**Between 5a and 5b.** The server's rows are `sources`, `builds`, `build_license_keys` and
`entry_meta`. Every route stays under `tenants/{t}/…` with the tenant's grants; a tenant names, reads
and acts on its own sources only, so no row of another tenant is reachable. Upstream names are unique
per tenant until 5b *(coordinator, review)*; 5b makes them server-wide, so a tenant may then be
refused a name another tenant's upstream holds: the Security section accepts every source's name as
seen. What stops working: a key's `promote`, `publisher:` sources and
principals, and an older developer kit's whoami-based steps (the kit from extension-ci-tools
`0f64905` works with both).

**Tests that move.** The 4a migration tests pinned at `LastBeforeClean` (63) go with 5a's check, as
4a said: `TestMigration20KeepsUpstreamChildren`, `TestMigrationLicenseEntries`,
`TestMigrationTenantLimits`, `TestMigrationPackageNames`, `TestMigrationPackageTypes`,
`TestMigrationPublisherKeys`, `TestMigrationRemoveReserved`, `TestMigrationRemoveDistributors`,
`TestMigrationRetired`, `TestMigrationChannelSources`, `TestMigrationBuildSources`,
`TestMigrationRuleModes`, `TestMigrationCatalogueSlots` (about 1,130 lines), with `GetUpstreamAt63`.
`TestMigrationUpstreamFollows` and `TestMigrationRemoveHomeChannel` are pinned at 66, dropping only
their reads through today's code *(coordinator, review)*; `TestMigrationCleanStore` stays (0064's
check); the other migration tests that reach the latest level are run against `liftClean` and pinned
or kept. New: `TestMigrationLiftClean` (each of 0068's and 0069's refusals, a bootstrapped store
passing with its tenants' sources, a deleting and a deleted tenant's removed), the domain refusal and
pin, 0068's grants, sources' names among live rows, the statement classes with two tenants holding one body, the
deletion fence, the reaper's kept rows, the collector server-wide. Of the 185 test lines naming
`tenant_id` (the spec's 617 were counted at `2de5c59`), about 95 are in the deleted migration tests,
42 in the reaper's, 46 elsewhere (12 on builds, metadata and releases); `TenantID` on build literals
and helpers (about 30) goes; the 1,200 test lines naming a publisher move onto tenant keys in 5a-3.

**5b grows by**: the upstream family (`upstreams`, its children, `upstream_duckdb_versions`, the own
list as the server administrator's: 4b's "5a" item), `bundle_*`, `tenant_credentials` into
`credentials` with `client_keys` dropped, `attachments`, and `sources.tenant_id`; the `publish` verb
for tenant principals goes (Q8); the lazy gate's key and the pull's `u.TenantID != m.TenantID` check
move to the asking tenant; `catalogue.keep_landed`'s scope flips to upstream sources with its docs;
its migration carries `liftClean` too (upstream and credential names per tenant cannot be merged
server-wide without guessing) *(coordinator, review)*.

**Decisions** *(coordinator, 2026-12-08)*, numbered as the questions (Q1 to Q14):

1. 5a lifts the catalogue itself (`builds`, `build_license_keys`, `entry_meta`) and `sources`; the
   upstream family, bundles, credentials with `client_keys`, and attachments lift in 5b with their
   services, its migration with the same clean-store check. The Data model and the Delivery rows say
   so; `attachments` is 5b's.
2. 5a drops `publishers` with the keys' smallest surface; a key holds no grant and only publishes.
3. Four pull requests, each migration that changes meaning with its "start from a fresh store"
   check (kista is unreleased).
4. Refused: clean stores only (the owner's decision), no conversion.
5. No hardcoded limits: the shares, `maxNegative` and the host gates are settings (5a-1's names).
6. `catalogue.max_bytes` stays a source's backlog in 5a; the trim's scope is 5b's.
7. `storage_domains` goes as the Data model says; the one domain's pin of its store's kind and id
   stays, as columns of `deployment`: the safety check stays.
8. `publish` stays for tenant principals until 5b, which removes it.
9. One source: the tenant's own covers an administrator's upload and a key's build (the owner's "one
   publisher per tenant; source = the tenant"); following it is allowed and places both. The spec and
   the docs say so.
10. A source's id is its tenant's or upstream's id.
11. A tenant's source is removed when its deletion starts, its upstreams' with it *(coordinator,
    review)*.
12. Text `source` labels with the id everywhere, without a foreign key; 5b's tables (`taken_back`,
    `tenant_documents`, `attachments`) carry `source` labels too *(coordinator, review: the Data model
    amended)*.
13. `upstream:(removed)` until 5c.
14. A tenant's name is never reused: spec 0019's rule stays (the owner, 2026-12-08: DuckDB clients
    pin keys by the prefix `https://host/<tenant>/<channel>`); sources still differ by id.

### Plan (phase 5b)

*(drafting, 2026-12-09, checked at `99646df4`, phase 5a-4's head.)* The choices it makes are P1 to P28
at its end, for the coordinator; one question is the owner's.

**What 5b does.** Every service still bound to a tenant's upstream becomes the server's, and every
tenant reads the whole catalogue. In order: the take-back with the build's lifetime (a tenant as a
source), documents and their visibility, server licence rows, credentials with one client key, the
reads opened, then upstreams and bundles at the server with `sources.tenant_id` dropped. The relay
stays until 6b, moved onto server rows; the revocations read goes in 5b-1 *(owner, 2026-12-09)*. Each service lands
with its smallest surface where it now lives (P2): the routes a server administrator needs for it,
the CLI the tests and operators already use, the console's existing screens re-pointed. 5c reworks
the surfaces and the deployment once.

**Every pull request**: its migration where the schema changes, `min_reader` its number, prechecked
by `liftClean(n)` with the tables it drops or converts added to the list (a freshly bootstrapped
store, its tenants, channels, keys, issuers, grants and groups, passes; one with `bootstrap.upstreams`
is refused, as in 5a); three reviews; its docs and `upgrading.md`; the DuckDB cases at the pin;
`TestReapCompleteness` with the tables moved between `reapSteps` and `GlobalTables`; `main` builds
and works after it, in the interim written with it. No new test waits out a real timeout.

1. **5b-1, a tenant as a source: take-backs, the build's lifetime, the keys setting, the `publish`
   verb** (migration `0070_taken_back`; about 2,200 lines written, 1,600 removed). The plan's review
   changed it *(coordinator, review, 2026-12-09)*.
   - Schema: `taken_back (id, source, package_type, name, package_version, platform, body_hash,
     taken_by, reason, taken_at, fanned_at)` (`by` and `at` are SQL keywords), unique on the six
     after `id`, indexed on `(source, package_type, name, package_version)`; `fanned_at` says that
     the other tenants' events are written (P4). No writer column: every row is the server's to
     lift *(coordinator, review of 5b-1: `written_by` dropped, migration 0070 edited)*. A
     version's take-back writes a row per build (each platform and body) and one
     version row with an empty platform and body hash, so no later build of the version arrives,
     whether or not a build of it is left. `builds.purged_at` marks a purged build, a tombstone.
     Dropped: `withdrawn_versions`, `upstream_blocks`, `upstream_yanks`, `builds.withdrawn_reason`,
     `builds.revoked_at`; `builds.withdrawn_at` stays, the build's mark of a row (P3). `publish` is
     stripped from `grants` and `package_group_grants`, empty and duplicate grants deleted, as 0063
     did `feed` (P12).
   - **The take-back** (`release.TakeBack`): the source's tenant administrators take back its own
     source (`POST …/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back?type=`, with
     `publishers.tenant_keys` on or off, *(owner, 2026-12-09)*); a server administrator any source
     (`POST /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back`). A key does not
     take back: a key only publishes (5a's Q8), and `take_back_since` on its removal covers a stolen
     one *(coordinator, review)*. Until 5b-5 the server's routes name a source `tenant:<name>` or
     `upstream:<id>`, then by name too *(coordinator, review)*. One transaction, under the source's
     lock, the one every intake of the source takes *(coordinator, review)*: a tenant source's auth
     lock (`buildLocks`), an upstream's own lock `kista/upstream/<id>` (new; 5b-6 makes it the
     upstream's one lock). It writes the rows, marks the builds, bumps every channel holding a
     release of them, whatever its tenant (one being deleted is skipped), and writes the act's
     `catalogue.withdrawn` (`by`, `reason`) in the source's tenant and at the server. A version taken
     back already writes no row: the rows' reason and `taken_by` are replaced and the holding
     channels bumped (their snapshots carry the reason), answering `already` *(coordinator, review
     of 5b-1)*. On the tenant's route the version needs a build in the source, a tombstone counting
     (`404` otherwise); the server's route may take back a version not arrived yet *(coordinator,
     review of 5b-1: what bounds the rows, Security)*. Only the other tenants' events are written
     after the commit, one `catalogue.withdrawn` per tenant (actor `system:take-back`, with the
     `reason`, never `by`), the row then marked fanned; the placement pass's sweep writes those of
     rows left unfanned, so a tenant is told at least once *(coordinator, review: the bump in the
     transaction; review of 5b-1: at least once)*. A take-back binds one source: the same bytes
     from another source are not taken back (a tenant blocks a body for that) *(coordinator, review
     of 5b-1)*.
   - **The intake**: `FindOrInsertBuild` refuses, for every source, a build whose version has a
     version row or whose (platform, body) has a row (`409`, the problem `withdrawn` kept); a
     mirror's cell records the refusal, so a taken-back version is not downloaded every run
     *(coordinator, review)*. A marked build is served and placed nowhere, its releases kept and never
     activated, as a withdrawal's are today (P5).
   - **The lift** is per version and a server administrator's alone *(coordinator, review)*:
     `DELETE /api/v1/catalogue/take-backs?source=&type=&name=&version=` (every row of the version)
     and the CLI's `catalogue lift <source> <name> <version>`. It deletes the rows, clears the
     marks, bumps the channels again (the releases are served again) and makes the source's rules
     and follows due, so the pass places what they never placed; for an upstream source it clears
     the ETags of that upstream's cells of the name (taken back, or holding a lifted row's body)
     and makes its rules and follows due, so the next run lands the version *(coordinator, review of
     5b-1)*. *(Coordinator, review of 5b-1: the tenant's lift route, `written_by` and the server's
     rewrite of the source's rows are dropped; the Decisions' "only a server administrator lifts
     it" stands, the owner's.)* `GET /api/v1/catalogue/take-backs?source=&name=` and `GET
     …/tenants/{t}/catalogue/take-backs` (its own source's rows) list them, paged. The `withdraw`
     route and `Service.Withdraw` go.
   - **Who reads `by` and `reason`**: `by`, the actor, the source's own tenant and the server only
     *(coordinator, review)*; the `reason` goes with the mark everywhere the mark is shown
     (`-/revocations`, the index API, the info index's revoked rows, a bundle's export's detail,
     the catalogue's build answers and the release answers as `withdrawn_reason`, a LEFT JOIN on
     the row as `RevokedReleases` reads it, for every source and every reader), the actor never
     *(owner, 2026-12-09)*: this replaces the review's fixed reason (*(coordinator, review of 5b-1)*:
     the answers and the export's detail).
   - **A remote's revocations go** *(owner, 2026-12-09)* (replaces the review's decision 5 and P6): a remote
     kista's channel is an upstream like any repository; its yanks, blocks, withdrawals and take-backs
     are never turned into anything here, and a version removed there is no longer synced, what
     landed staying. The import is contained, so all of it goes in 5b-1: the revocations pass (the
     `-/revocations` read, its storing and applying), the bundle import's revocations (a manifest's
     are ignored; an export writes none until 6c), `upstream_revocations`, the switch
     (`upstreams.revocations`, `revocations_etag`), `…/upstreams/{name}/revocations[/{build}]`, the
     CLI's `upstream revocations` and `upstream revocation lift`, the console's card, the events
     `upstream.revocation`, `upstream.revocations` and `upstream.revocation.lift`, with
     `UpstreamBlocks`, `UpstreamYank`, `LiftUpstream`, `ChannelUpstreamBlocks` and the
     `upstream_blocks` and `upstream_yanks` reads. Serving `-/revocations` stays until 6b, which drops
     it: a channel's taken-back releases are served as its withdrawn ones were. 6b's index pass
     brings a remote's take-backs as marks for the mirror's administrators ("taken back at the
     source", with the remote's reason), never applied *(owner, 2026-12-09)*.
   - **A key's removal** takes `?take_back_since=<time>`: every version the key published since then
     is taken back, with the reason "its publisher key was removed" (the fingerprint stays in
     `publisher.key.remove`, never in the reason every reader sees); a time in the future is `400`
     *(coordinator, review of 5b-1)*. `purge_held` is `400`, naming it; `PurgeHeld`,
     `RevokedVersions`, the catalogue's `revoked`, a build's `revoked_at` and the problem `revoked`
     go.
   - **The purge** *(coordinator, review: P8)*: a build no release holds may be purged, a
     once-released one included, by its source's tenant administrators (their sources until 5b-6, its
     own then) and a server administrator (`DELETE /api/v1/catalogue/builds/{id}`, any source, a
     deleted tenant's included; 5a's "from 5c" moves here). The purge drops the body and keeps the
     row, a tombstone (`purged_at`): `ux_builds_slot` stays taken, so the version stays immutable
     server-wide (another body is `409` for every tenant); the same body published again revives it.
     A taken-back build is purgeable (its rows survive); the server's purge may first drop the dead
     releases of a taken-back build. `entryPlaced`'s per-tenant purged-slot refusal goes (the tombstone
     replaces it). Retention purging releases thus frees bodies.
   - **The build's lifetime and the backlog** *(coordinator, review: P9)*: a release no longer
     unlands its build (`releases.go:500`). The trim takes upstream sources only: an upstream's landed
     build is unlanded when no cell holds it, no channel's delay keeps it (a delay holds a build only
     if that channel would place it) and it is not among the `keep_landed` newest versions of its
     (name, platform, slot) in the source's order (`orderOf`); a taken-back upstream build no release
     holds is collected. A removed upstream's builds, and a removed entry's or platform's, are
     unlanded whatever `keep_landed` says (`StaleMirrorLanded`'s semantics; a removed entry's or
     platform's kept while a placing channel's delay lasts, *(coordinator, post-PR review of
     5b-1)*); only a tenant's own
     source's builds stay after its deletion *(coordinator, review of 5b-1)*. A tenant source's
     builds stay landed until purged (`CrowdedLanded`'s tenant scope goes). **`catalogue.max_bytes`
     is a source's backlog** *(coordinator, review of 5b-1: the owner removed the per-tenant bytes
     limit, so a released build counts nothing)*: the stored bodies of its builds no release holds,
     landed or not, and its icons; a tombstone counts nothing. At a refusal for room the intake
     evicts only an upstream's trimmed builds (unlanded, unreleased, not taken back, not
     tombstones), least recently used first, then tries again; a dry run evicts nothing (it sums the
     evictable lengths) *(coordinator, review of 5b-1)*. A tenant's `catalogue-full` says to purge
     builds no release holds; an upstream's names a lower `keep_landed`, fewer entries or platforms
     and a higher `max_bytes`, not a purge of a build a cell holds *(coordinator, review of
     5b-1)*.
   - **`publishers.tenant_keys`** (on by default): off, a tenant's keys are added and removed by a
     server administrator only (`403` for the tenant's principals), and a tenant principal's upload
     by hand is refused; its administrators still write its own source's metadata and documents
     (`report` refused from 5b-2) and take back its versions *(owner, 2026-12-09: P10)*. The tenant's
     answer carries it as `tenant_keys`, and the console hides + Key, Remove… and Add a build… while
     it is off *(coordinator, review of 5b-1)*.
   - **The `publish` verb for principals goes**: a grant naming it is `400` and the bootstrap refuses
     it; an upload by hand is a tenant administrator's (the builds route: `admin` on the tenant, or a
     key), never an extension administrator's; CI identities use keys *(coordinator, review: P11;
     spec 0008's note and Security say so)*. `readers`, `attachmentWriters`, `statsVerbs` and the
     issuer-grant check lose it; `authz.VerbPublish` stays a key's alone.
   - **Events**: a tenant source's `catalogue.arrival`, `catalogue.meta`, `catalogue.purge` and its
     take-backs are written in its tenant and at the server (P16).
   - Surfaces: the CLI's `catalogue take-back <source> <name> <version> -reason`, `catalogue
     take-backs`, `catalogue lift <source> <name> <version>`, `catalogue purge <id>` and `tenant
     publisher-key remove … -take-back-since` (`catalogue withdraw`, `upstream revocation lift` and
     `-purge-held` print them); the console's withdrawn and revoked marks read "taken back", its lift
     and `purge_held` controls go, and `publish` leaves its grants (`Access.tsx:203-206,312`,
     `context.tsx:60-62`'s `mayPublishCatalogue`) *(coordinator, review)*; the console offers no lift
     *(coordinator, review of 5b-1)*. The server's routes name an upstream `upstream:<id>` until
     5b-5: `upstream show`, `upstream list` and the upstream's answer give its `id`, and their
     not-found hints that form *(coordinator, review of 5b-1)*. The server's event log, past
     `events.max_rows_per_tenant`, prunes the server's copies of the `catalogue.*` events first,
     keeping its own (`server.start`, administrators' acts, `audit.sink`) within retention
     *(coordinator, review of 5b-1)*. The three live recipes
     (`deploy/{aws,azure,gcp}/recipe-live.sh`) grant `admin` where they granted `publish`.
   - Docs: `catalogue.md`, `publishing.md`, `upstreams.md`, `access.md`, `configuration.md`,
     `security.md`, `observability.md`, `api.md`, `commands.md`, `console.md`, `attachments.md`
     (`:16`, `:198`), `licensing.md` (`:44`), `tenants-and-channels.md` *(coordinator, review)*.
   - Tests: `TestMigrationTakenBack` (three dialects: the table and its uniqueness, the columns and
     tables gone, `publish` stripped with empty and duplicate grants deleted), `TestTakeBack` (a row
     per build and the version row; the version refused for any platform and body, at
     `FindOrInsertBuild`; served and placed nowhere; the bump in the transaction; the other tenants'
     events resumed by the pass; a deleting tenant skipped; the source's tenant and the server told
     with `by`; the version lift by the server only; a second take-back replacing the reason and
     bumping), the reason served with the mark to every reader *(coordinator, review of 5b-1)*, a
     mirror's cell recording the refusal, a
     mirror reading no `-/revocations`, a tombstone keeping the slot and reviving, a purge of a once-released
     build, the backlog's eviction and retry, the trim on upstream sources only, a release keeping its
     build landed, `take_back_since`, `publishers.tenant_keys` both ways, a `publish` grant refused.
     Moved: the withdrawal tests, e2e `catalogue_test.go:161`, `auth_test.go`'s principal holding
     `publish` (now a tenant administrator), `internal/upstream/export.go:209`'s reason
     *(coordinator, review)*, the `-/revocations` serving tests. Deleted: the revoked builds' tests and
     every test of the revocations import (the store's, the upstream package's, the bundle's, the
     API's, the CLI's, e2e `revocations_test.go`).
   - Interim: upstreams are still a tenant's; their builds are taken back by the server (until 5b-6
     their tenant's administrators may purge them). Until 5b-6 a tenant's administrators can add a
     second upstream of a repository whose version the server took back from the first: a take-back
     binds one source *(coordinator, review of 5b-1)*.
   - *As built* (*implemented, 2026-12-09*; choices the plan left open are marked *(drafting)*;
     about 5,700 lines of Go written and 5,450 removed, 900 and 750 in the console and the docs, the
     removal of the revocations import accounting for the rest of the plan's estimate):
     - **Migration `0070_taken_back`** (three dialects, `min_reader` 70, `liftClean(70)`, which lists
       `withdrawn_versions` up to 70 and `taken_back` from 71): `taken_back` with `ux_taken_back` alone
       (an index on its first four columns would repeat it); `withdrawn_versions`,
       `upstream_revocations`, `upstream_blocks`, `upstream_yanks`, `builds.withdrawn_reason`,
       `builds.revoked_at`, `upstreams.revocations` and `revocations_etag` dropped (SQL Server: their
       default constraints first); `builds.purged_at` added; `publish` stripped from grants as 0063
       stripped `feed`. `TestMigrationTakenBack` (three dialects) checks each, and that
       `upstreams.remote_kista` stays. The review of 5b-1 edited the migration: no `written_by`
       *(coordinator)*.
     - **The take-back** (`internal/store/takenback.go`, `internal/release/takeback.go`): the rows
       have no writer, and the tenant's lift route is gone *(coordinator, review of 5b-1, reverting
       the drafted `written_by`)*. The tenant's routes are its administrators' (admin on the
       tenant; an extension administrator is
       `404`). A tenant source's take-back takes its tenant's upstream lock, then its auth lock; an
       upstream source's, its tenant's upstream lock, then `kista/upstream/<id>`, which `buildLocks`
       takes for every build of the upstream. `AddToCatalogue` checks the rows before storing a body
       (the store's check in `FindOrInsertBuild` decides). The other tenants' events are written after
       a 10 s grace, 100 rows a pass; a lift writes them in its transaction (its rows are gone after
       it). A lift answers `200` `{lifted, builds}`, `400` without a name and version, `404` when
       the version has no take-back. The server's route reaches a deleting or deleted tenant's
       source: the server's event is written, the tenant's skipped. `RevokedReleases` (`-/revocations`,
       the index) reads a taken-back build's reason from its row, and so do the catalogue's build
       answers and the release answers (`withdrawn_reason`, every source, every reader)
       *(coordinator, review of 5b-1)*. Events: `catalogue.withdrawn`
       (`source`, `name`, `version`, `package_type`, `reason`, `by`, `channels`, `builds`, `rows`;
       `by` only in the source's tenant, masked there as its other actors are, and at the server
       as written *(coordinator, post-PR review of 5b-1)*) and `catalogue.lift` (the same without a
       reason).
     - **The revocations import is gone** (the owner's): `internal/upstream/revocations.go`,
       `internal/release/upstreamrevocations.go`, `internal/api/revocations.go`, their routes, the
       CLI's `upstream revocations`, `upstream revocation lift` and `upstream add -revocations` (exit
       `2`, saying why), the events, the run's counts. Whether a remote is a kista is now read from
       the first page of its `-/names`, for a mirror with `*` only *(drafting)*; `older_than_source`
       records the api alone. A bundle export writes no revocations and a plan no longer sets
       `accepts_revocations`; the bundle package still reads and checks both members until 6c (the
       wire test lists them as removed). `internal/store/revocations.go` keeps the states,
       `RevocationRank` and `CleanReason` for `-/revocations` serving and `repoindex`.
     - **A key's removal** with `take_back_since` takes back, in the removal's transaction (the
       tenant's upstream lock, then its auth lock), every version of the tenant's own source with a
       build the key published since then (`Tx.KeyVersions`, `release.TakeBackKey`), with the
       reason "its publisher key was removed" (a future time `400`) *(coordinator, review of 5b-1)*; a
       server administrator lifts them; the answer's `package_type` is omitted for the default type,
       as elsewhere.
     - **A refused cell**: `store.CellTakenBack` (`taken_back`, an outcome of the `?outcome=` filter)
       is recorded with its ETag by a run, a lazy or pull-through fetch and a bundle import; the same
       ETag is a `304` and downloads nothing, a new one is checked again; a plan counts it as held
       (while it keeps its ETag: *(coordinator, post-PR review of 5b-1)*).
     - **The tombstone**: `Tx.PurgeBuild` keeps the row (`purged_at`, not landed); every read that
       offers, places, lists, counts, trims or collects builds leaves tombstones out, and the
       collector neither deletes the row nor keeps its body alive. The same body published again
       revives the row, its id kept, as a new arrival (its time, actor, origin, signature,
       visibility, provenance and key the new intake's; told and placed) *(drafting)*.
       `InsertRelease` reads the build with a shared row lock and refuses a tombstone
       (`ErrBuildGone`); a held build's purge is `409` (`store.ErrReleased`). `DeleteEntry` and
       `entryPlaced` go. `DELETE /api/v1/catalogue/builds/{id}?releases=drop` drops the dead releases
       of a taken-back build first (any other build `409`; a release in a deleting tenant's channel is
       left to the reaper); both purge routes answer `204`. The CLI: `catalogue purge <build-id>
       [-drop-releases]`, the OS actor's (the tenant's form exits `2`). `catalogue.purge` gains
       `source` and `releases`.
     - **The lifetime and the backlog**: `UpstreamLanded`, `PlacingDelays` and `TrimLanded` replace
       `CrowdedLanded` and `StaleMirrorLanded`; a rule in mode `follow` holds a build within the
       channel's delay only while the channel's follow is `auto`, and a follow holds no name that has
       a rule in the channel *(drafting)*; a removed upstream's builds (and a removed entry's or
       platform's, but for what a placing channel's delay still waits for: *(coordinator, post-PR
       review of 5b-1)*) are trimmed to none, as `StaleMirrorLanded` did *(coordinator, review of 5b-1,
       replacing "keeps its `keep_landed` newest")*; a taken-back upstream build is collectable, a
       tenant's is not. The retention plan shows every released body as the catalogue's.
       `SourceUsage` counts the source's backlog, the stored bodies of builds no release holds that
       are not tombstones, and icons *(coordinator, review of 5b-1)*; at a refusal
       `EvictableBuilds`/`EvictBuild` (the collector's checks without its grace) make room, then the
       intake tries again; the `catalogue-full` text depends on the source's kind, a tenant's saying
       to purge.
     - **`publishers.tenant_keys`** (`internal/config/publish.go`, in `server.start`'s digests, now
       15): off, `authz.ErrServerOnly`, `403` with the problem type `forbidden`, for a tenant
       principal adding or removing a key or uploading by hand; the tenant's answer carries
       `tenant_keys` *(coordinator, review of 5b-1)*.
     - **The `publish` verb**: refused by the store, the tenants service and the bootstrap; the
       builds route takes the tenant's administrators (`tenantWide`) or a key; `attachmentWriters`
       keeps `VerbPublish` for a key's `sbom` and `provenance` *(drafting)*. The three live recipes
       grant `admin`.
     - **Events at the server**: a tenant source's `catalogue.arrival`, `catalogue.meta`,
       `catalogue.purge` and take-backs (`sourceEvent`); a metadata write's refusal stays the tenant's.
     - **Console**: **Take back…** on the tenant's own source (no lift: a taken-back version says a
       server administrator lifts it), the taken-back mark with its reason for every source (the
       builds' `withdrawn_reason`; the release page and the channel's releases too), the tenant's own
       take-backs as a paged card, **Purge…** for any build no release holds (the Decisions purge
       dialog saying a tombstone keeps the slot), the keys' **take back what it published since**,
       + Key, Remove… and Add a build… hidden from tenant principals while `tenant_keys` is false,
       an upstream's `upstream:<id>`, no revocations card, the `taken_back` cell chip, no `publish`
       grant (`mayPublishCatalogue` is the tenant administrator's); `takeback.test.tsx` (one read of
       the take-backs, paging, `403` `forbidden`), and the Playwright specs moved, each independent
       of the others *(coordinator, review of 5b-1)*. **Docs**: the plan's
       pages and every page naming what went (`upstreams.md`'s "Take-backs", "Purging a build" and
       "A remote's revocations"; `publishing.md`'s "A stolen key"; `configuration.md`'s `publishers`;
       `upgrading.md`'s schema 70).
     - **Tests**: `TestMigrationTakenBack`, the store's `takenback_test.go` and `purge_test.go`, the
       release's `takeback_test.go`, `purge_test.go` and `trimsources_test.go`, the API's
       `takeback_test.go`, `purge_test.go` and `TestKeyRemovalTakesBack`, `TestKeyVersions`, the
       upstream package's `takenback_test.go`; the withdrawal tests moved onto take-backs; every test
       of the revocations import, `PurgeHeld` and `revoked_at` deleted. `TestTakeBackRace`
       accepts either order of a placement and a take-back racing on SQL Server (a deadlock victim
       retried sees the build taken back).
     - **The review of 5b-1** *(coordinator, 2026-12-09; the code's report may refine the details)*:
       lifts are the server's only (A); `catalogue.max_bytes` is a source's backlog, released builds
       counting nothing (B); the server's routes name an upstream by id until 5b-5, which its answer,
       `upstream show` and `upstream list` give (C); the tenant's answer's `tenant_keys` drives the
       console (D). A lift of an upstream's version clears the ETags of that upstream's cells of the
       name and makes its rules and follows due, and a cell never claims a body without a build: the
       trim's unlanding and the collector's or the eviction's deletion of an upstream build clear the
       ETag of the cells naming its body (1). A dry run never evicts (2). The server's event log
       prunes its copies of `catalogue.*` first (3). A removed upstream's builds are trimmed to none
       (4). The reason goes with the mark in every answer, never `by` (5). The key-removal reason
       names no fingerprint, and a future `take_back_since` is `400` (6). The tenant's take-back
       needs a build of the version (7). A take-back binds one source (8). A second take-back
       replaces the reason and bumps (9). The fan-out is at least once (10). Smaller (11):
       `PlacingDelays` treats a rule naming a removed source as the follow's case and skips a build
       still stored; an eviction logs a line and counts a metric; a purge racing a placement is
       tested; `UpstreamLanded` and `Unland` leave builds a release holds; `ix_builds_body` includes
       `purged_at`; `reviveBuild` starts from the current row; the CLI's removed-`purge` form is
       detected by its flags; the `-verb publish` refusal is reached by a test; the release purge
       racing a take-back retries on SQL Server. Dead code (15): `fanned` leaves the answers,
       `catalogue.purge` loses its writerless `reason` and `key`, stale comments say "taken back"; the
       bundle manifest's revocation members (`accepts_revocations`, a source's `revocations`) go, 6c
       not needing them (its bundles carry the index): the decoder ignores them in the fixtures until
       6c makes them again. As built *(drafting)*: the tenant's `DELETE …/catalogue/take-backs` is
       `405`; a second take-back with another reason or actor replaces both, writes the other
       tenants' events again (`fanned_at` cleared; since the post-PR review only for a new reason,
       below) and `catalogue.withdrawn` with `already`, the same
       one changing nothing; a key's removal leaves a version taken back already as it is (its reason
       kept); `tenant_keys` is in every tenant answer, the list's too; an eviction counts
       `kista.catalogue.evicted`; the trim's "a name or platform removed" is "no cell of the (name,
       platform) left"; `catalogue purge <build-id> -type` is a usage error (the id names the build,
       *(coordinator, review of 5b-1)*). The reviewers' probe of a second upstream of the same
       repository bringing a taken-back version in unmarked still fails, by design until 5b-6 (8).
     - **The post-PR review of 5b-1** *(coordinator, post-PR review of 5b-1, 2026-12-09)*:
       (1) A fetch's cell record is a compare-and-set on its ETag (`Tx.PutCellOver`, the run's,
       a pull-through or lazy fetch's and a bundle import's; `PutCell` stays for a lazy mirror's
       failed record, which carries no ETag): written only while the stored ETag is still the one
       the fetch started from (NULL-safe by building `etag IS NULL` or `etag = ?` in Go rather than
       `IS NOT DISTINCT FROM`, which SQL Server before 2022 lacks), a record where there was none
       only while there still is none; otherwise the newer record stays and nothing is written (no
       event either), so a lift's, the trim's, the collector's, an eviction's or a purge's cleared
       ETag is never restored by a `304` in flight. A body refused as taken back at a download is
       checked again when its record is written (`recordCell`), under `kista/upstream/<id>`, the
       lock a lift takes, with the version its file names (`Ingested.Version`): lifted meanwhile, it
       is recorded without its ETag *(drafting: the compare-and-set alone misses a lift that came
       between the intake's check and a record whose ETag the lift did not hold)*. (2) `Ingest`
       checks the take-back rows before the slot, the room and the commit, as `AddToCatalogue`
       does: a dry run reports `taken_back`, and a taken-back arrival evicts nothing and commits no
       body. `NewBodyRoom`, the check before a download, now counts what the intake may evict
       without evicting (its `dry` parameter gone) *(drafting: the run's start evicted for a
       body it had not fetched, which the probe of a full backlog showed)*. (3) `by` is masked for
       the source's tenant: the API's rows through `createdBy` (a server administrator reads it as
       written), the tenant's copies of `catalogue.withdrawn` and `catalogue.lift` through
       `audit.MaskActor`, the server's copies as written; the console shows what the API answers
       (its fixture's server rows read `server`). (4) A take-back the server wrote stays the
       server's: on the tenant's route a version whose version row's `taken_by` is a server or OS
       actor (`server:` or `os:`, the actor kinds, read from the stored actor: no column) is
       answered `already` with the server's reason, nothing changed or told. (5) A second take-back
       sets `taken_at` to its time (who, why and when go together; no column): the sweep's grace
       counts from it, so the sweep does not race the take-back's own telling. The other tenants
       are told again only for a new reason (the same reason by another actor keeps `fanned_at`),
       and at most once per `fanOutGrace`: `TakeBackResult.LastTold` (the rows' last telling, or
       their due time while untold) within the grace leaves the telling to the sweep;
       `MarkTakeBacksFanned` marks only rows of the reason it told, so a fan-out of the old reason
       never marks a newer one told. (6) `forgetCells` clears only cells that hold the body
       (`landed`, `unchanged`, `failed`): a refusal's record keeps its ETag, so a taken-back body is
       downloaded once more at most (when the trim lets its landed build go); a lift's clause for
       `taken_back` cells leaves those whose body is the source's build (a tombstone included) of
       another version, and clears a refused body of no build, a download spent *(accepted: the
       record names no version)*. (7) `TestForgetCells` (the trim's unland, the collector's
       deletion past its cutoff, an eviction, a purge; each outcome), `TestPutCellOver`. (8) Docs: a
       removed entry's or platform's builds are kept while a placing channel's delay lasts
       (`upstreams.md`, `configuration.md`); `publishing.md`'s `catalogue-full` row (placing a build
       also clears room); `commands.md`'s `catalogue take-back` lines; the CLI's line for a second
       take-back reads "again, its rows taking this reason". (9) The server's `pruned_through` is
       left as it moves (past the catalogue copies pruned); `observability.md` says that in the
       server's log it stands for those copies only. Besides the list *(drafting: found while
       fixing (1))*: a bundle plan holds a `taken_back` cell only while it keeps its ETag, so after a
       lift the exporter sends the body again and the import lands it (before, the plan's
       `body_hash` made it `unchanged` and the refusal stayed); `TestBundleLiftRefetches`. Tests:
       `TestLiftDuringRun`, `TestTakenBackBeforeIntake`, `TestTakenBackNotRefetched`,
       `TestRefusalRecordedAfterLift` (the upstream package), the release's `TestTakeBack` and
       `TestTakeBackFanOut`, the store's `TestTakeBack` and `TestLiftTakeBack`, the API's
       `TestTakeBackRoutes`, the console's `takeback.test.tsx`.
2. **5b-2, documents and their visibility** (migration `0071_documents`, precheck with
   `attachments`; about 1,100 written, 800 removed).
   - Schema: `attachments` made again empty: `id`, `source`, `package_type`, `name`, `body_hash`,
     `kind`, `media_type`, `title`, `size`, `content_hash`, `summary`, `written_by` (`source` or
     `server`), `attached_by`, `visibility`, `supersedes` (P13), `version`, `created_at`, indexed on
     `(source, package_type, name, body_hash)`; `tenant_documents (tenant_id, package_type, source,
     name, set_by, set_at)`, keyed by the first four.
   - Service: a tenant writes for its own source only, any kind but `report`, on a body of its own
     builds of the name (its administrators; its keys `sbom` and `provenance`, as today); the server
     for any source, any kind. A supersession stays within (source, type, name, body, kind, writer),
     so a tenant never removes, supersedes or changes the visibility of the server's document. A
     tenant sees a document by the three rules (it is the source; its visibility row; written by an
     upstream source, which only 6b brings). The ceiling counts per writing source (P15); the lock is
     per source. *(coordinator, review)* A document's visibility is its writer's: `readers` or
     `administrators`, set by the source for its own and by the server for the server's; a tenant
     that reaches a document by any rule shows its `readers` heads to its install holders and every
     head to its administrators. The rule that a blocked body's report survives the collector goes:
     a document goes with the last build of its body.
   - Routes: the tenant's `tenants/{t}/extensions/{ext}/attachments…` list and read what it sees
     (`?source=`) and write its own; the index API's attachment routes and `kindSummary` answer a
     token view only, the public view none (today they list documents to anyone); `POST
     /api/v1/catalogue/{source}/extensions/{ext}/attachments` with its `GET` and `DELETE …/{id}`;
     `GET /api/v1/tenants/{t}/documents` (server administrators and the tenant's auditors, P14),
     `PUT` and `DELETE /api/v1/tenants/{t}/documents/{source}/extensions/{ext}?type=` (server
     administrators; an event in the tenant). The block routes list the tenant's own source's
     documents only.
   - The collector deletes a document once no build of its (source, type, name, body) is left; the
     reaper no longer reaps `attachments` (global) and reaps `tenant_documents`. The console's Reports
     card names the writer; the report page is unchanged.
   - Docs: `attachments.md`, `api.md`, `security.md`, `console.md`, `commands.md`.
   - Tests: `TestMigrationDocuments`; the three rules with two tenants (a second tenant sees nothing
     without its row, the source sees the server's report on its build); a tenant never writes a
     `report` or over the server's document; no document in a public view; the visibility event.
     Moved: the store's `TestAttachments` and `TestAttachmentsOfAVersion`, the API's attachment and
     report tests (reports posted by the server), the attachment package's, the console's Reports
     tests and `report-frame.spec.ts`.
   - *As built* (*implemented, 2026-12-09*; choices the plan left open are marked *(drafting)*; about
     1,000 lines of Go written and 360 removed, 880 and 300 in tests, 200 and 70 in the console, 220
     and 100 in the docs):
     - **Migration `0071_documents`** (three dialects, `min_reader` 71, `liftClean(71)`, which refuses
       any attachment from 71 on and a visibility row after it): `attachments` made again, empty,
       with the plan's columns (`written_by` checked `source` or `server`, `visibility` checked, the
       kind the code's, spec 0046); its indexes: `(source, package_type, name, body_hash)` (chains,
       the collector), `(package_type, name)` (a tenant's read of a name across the sources it sees)
       *(drafting)*, `(source, written_by)` (the ceiling's count: its key covers the count, so no
       `INCLUDE`), and the filtered unique `ux_attachments_supersedes` (one successor per document;
       a removal deletes before it relinks); `ix_builds_name (package_type, name, body_hash)` for the
       reads' build check *(coordinator, review of 5b-2: 9)*; `tenant_documents` keyed by its first
       four columns, its tenant a foreign key to `tenants`. `TestMigrationDocuments` (three dialects:
       a level-70 store holding a document refused with nothing applied, the columns gone and kept,
       the checks, the key, a row of no tenant refused, each index and `ix_attachments_body` gone, a
       second successor refused, `min_reader` 71). The migration tests that read attachments at the
       latest level stop at 70 with raw reads (`TestMigration54KeepsAttachments`,
       `TestMigrationRemoveFeeds`).
     - **The store** (`internal/store/attachments.go`): `Documents(DocumentFilter)` reads an entry's
       documents (narrowed to a source or a version's builds) of bodies a build of their source still
       holds (a tombstone holds none), by the three rules for a tenant (`a.source` its own; a
       `tenant_documents` row, which shows the server's documents and the source's own `readers`
       heads only *(coordinator, review of 5b-2: 2)*; `written_by = 'source'` and an upstream source,
       which nothing writes before 6b) or every one for the server. Chains, the heads limit and the
       collector stay within (source, type, name, body); `MaxSourceAttachments`
       (`limits.ceilings.attachments`) counts a source's own documents only (P15). A purged build's
       tombstone keeps the server's documents (read again once the body revives), and the collector's
       removal of a server's document is `attachment.remove` at the server by `system:gc`
       *(coordinator, review of 5b-2: 6)*. A purge deletes the source's own documents of the body in
       its transaction, so a quick revival does not bring them back; the server's view lists the
       server's documents a tombstone keeps, marked `build_purged`, and the server's routes read and
       remove them (they stay, for good, unless the server removes them) *(coordinator, post-PR
       review of 5b-2: 2, 8)*. `PublishedBy` is a build of the source the actor
       published: 4d's "no other source of the tenant holds the body" goes, a document being bound to
       its source *(drafting)*. `AttachmentLock(source)` replaces the tenant's lock. `attachments` is
       a global table; `tenant_documents` is reaped, and its rows page by a keyset on (type, source,
       name) *(coordinator, review of 5b-2: 10)*.
     - **The service** (`internal/attachment`) takes one `Scope`: a tenant's routes (`Tenant`) or the
       server's (`Source`, named as the take-back route names it). A server administrator or the OS
       writes as the server on either route (`written_by: server`; the CLI's `attachment` commands
       too), any kind, and changes and removes any document (moderation) *(coordinator, review of
       5b-2: 3, 5)*. A tenant's principals and keys write its own source's documents (a `report` is
       `ErrReport`, a change of another writer's document `ErrNotWriter`, both `403` `forbidden`
       *(coordinator, review of 5b-2: 14)*; a body not of its own source's build of the name
       `ErrNoBody`, `400`; a supersession of another writer's `400`); its list is what the tenant
       sees, the chains its own source wrote and the heads of the others *(drafting: "every head to
       its administrators")*; `?source=` names one of its own sources until 5b-5. `attached_by` goes
       to the server's routes, and to a tenant for its own source's documents and the server's, the
       server's writer masked as `server` as its events show the actor; never another source's
       principal *(coordinator, review of 5b-2: 12)*. Labels: a tenant names its own source and
       upstreams by name (a removed one `upstream:(removed)`), another tenant's source by its name and
       another tenant's upstream `upstream:<id>` (until 5b-5), each source read once per answer; the
       server's routes name an upstream `upstream:<id>` *(coordinator, review of 5b-2: 11)*. A server
       administrator's change on a tenant's route about another source's document is told as on the
       server's routes (at the server and in that source's tenant), the source in the server's naming
       *(coordinator, post-PR review of 5b-2: 1)*. A change of the server's is moderation, not a lock:
       the source may change its own document's visibility again; the lasting tools are removal and
       take-back *(coordinator, post-PR review of 5b-2: 4)*. A key's `report` is `400` (the key's kind
       check), a tenant principal's `403` *(coordinator, post-PR review of 5b-2: 6)*.
     - **Visibility rows**: `PUT /api/v1/tenants/{t}/documents/{source}/extensions/{ext}?type=` answers
       the row, `201` when new and `200` when it was there (unchanged); `DELETE` `204`, `404` without
       one; `GET /api/v1/tenants/{t}/documents` pages them (server administrators, the tenant's
       administrators and auditors). The source is any existing one, a removed one too (its rows stay
       bound to its id); the entry need not exist yet (an entitlement may come before the build); no
       ceiling: the server's operator writes them *(drafting)*. A row of the tenant's own source is
       taken and changes nothing. The rows and the `PUT`'s answer name a source in the server's naming
       to a server administrator (a removed upstream's row clears by its id), in the tenant's to its
       principals; the rows' cursor carries the last row's stored source, which grants nothing
       *(coordinator, post-PR review of 5b-2: 3, 9)*.
     - **The index**: the attachment routes and the rows' `attachments` answer a caller whose install
       grant covers the name in the channel, or a server administrator; the public view, a grantless
       token and a server token that is no administrator's get none (an empty list, a document `404`,
       no per-kind summary) *(coordinator, review of 5b-2: 1)*; a row shows the documents of its
       release's source and body *(drafting: a document about another source's build of the same
       body is that source's)*. Answers carry `source` and `written_by` in place of `origin`. The
       management lists take `?written_by=`, and `?origin=` there is `400` *(coordinator, review of
       5b-2: 7)*; the index routes take neither *(coordinator, post-PR review of 5b-2: 5)*.
     - **Events**: a tenant's own act (`attachment.*`) is written in its tenant only; the server's (a
       server administrator's or the OS's, on either route) at the server and, for a tenant's own
       source while that tenant is writable, in it (the developer sees Enterest's report arrive); an
       upstream's at the server only *(coordinator, review of 5b-2: 4; P16 is about catalogue
       events)*. `documents.set` and `documents.clear` (`source`, `name`, `package_type`) in the
       tenant, at the server and in the source's tenant while it is writable, these two naming the
       tenant (`tenant`): a source learns who sees its documents. The `attachment.*` kinds gain
       `source`, `written_by` and `package_type` and lose `origin`.
     - **Removed** *(coordinator, review of 5b-2: 8)*: the block routes of documents (`GET …/blocks/{hash}/attachments`,
       `DELETE …/{id}`), `BlockedDocuments`, `RemoveBlockedDocument` and `SourceBodyDocuments`: a
       document goes with its body's last build. `DocumentFilter.BodyHash` goes (unused).
     - **Upload slots**: the server's routes' uploads share one bucket, `server`, under
       `publish.max_per_tenant` *(coordinator, review of 5b-2: 13)*.
     - **CLI**: the `attachment` commands act on a tenant's routes as the OS, so their documents are
       the server's (a report too) and they change any (`SOURCE` and `WRITTEN BY` listed); documents
       about another source's builds and the visibility rows stay the API's, the CLI's forms being
       5c's ("the CLI for the server's documents, visibility and credentials"; the licence rows' landed
       in 5b-3).
     - **Console**: the Reports card names the writer ("the server", or "`<source>` itself" with who
       attached it; the server's masked writer not repeated), offers **Show to readers**, **Hide** and
       **Remove** on the tenant's own source's documents only (a server administrator any, and a
       report among the kinds it attaches), attaches only on a release of the tenant's own source,
       and a release's card shows its source's documents only *(drafting)*; a report's lines and its
       page's border name the writer ("The server's report"), the page itself unchanged. Tests: the
       card's render tests (a tenant administrator, a server administrator) and the writer's texts
       (`report.test.tsx`, `reports.test.ts`), and the Playwright `documents.spec.ts` (a server
       administrator posts a report about the tenant's build of hello_acme; the tenant's
       administrator reads it on the release's card, views its page, and can neither hide nor remove
       it, nor attach a report). `report-frame.spec.ts` is standalone and unchanged.
     - **Tests**: the store's `TestDocumentRules` (two tenants: each rule, a row of another name, type
       or tenant showing nothing, a row showing the server's documents and the source's readers heads
       only, the server's view), `TestTenantDocuments` (the keyset pages), `TestAttachments` (per
       writer; a tombstone keeping the server's document, read again at the revival, the collector's
       event) and `TestAttachmentsOfAVersion` (the quota per writing source, the server's uncounted),
       `TestReapTenant` (a document kept, a visibility row reaped), `TestTwoTenantsOneBody`; the
       attachment package's `TestAttachRules` (the server writing on a tenant's route, moderation, the
       events) and `TestDocumentVisibility` (two tenants: the rules, the labels, `documents.set` in
       three streams); the API's `TestAttachmentRoutes` (the index to install holders and server
       administrators only, `?origin=` `400`), `TestReportRoutes` (reports posted by the server, a
       tenant's `403`), `TestDocumentRoutes` (two tenants: the server's report on one tenant's build
       seen by it alone until a row, a row hiding the source's administrators' documents, the probes
       of a tenant writing a report, about another source's body, over or removing the server's
       document, moderation, the rows' routes, paging and events, the block routes gone) and
       `TestDocumentProbes` (the review's security probes: two tenants' sources holding one body, none
       reading or changing the other's documents, a supersession answering as for a document that does
       not exist, no event naming the other's); the blob collector's `TestCollectAttachments` (a
       blocked body's documents go); the audit registry. The post-PR review's: the attachment
       package's `TestServerModerationStreams` (an upstream's document moderated on acme's route told
       at the server only; acme's notes moderated on beta's route told at the server and in acme,
       source `tenant:acme`) and the rows' naming by caller in `TestDocumentVisibility`; the store's
       `TestPurgeDocuments`; the API's `TestIndexDocumentReaders` (each grant shape: list, row
       summary, download) and `TestPurgedBuildDocuments`.
     - **Interim, until 5b-6** *(coordinator, review of 5b-3: "until 5b-5" read "until 5b-6")*: a
       tenant reads another tenant's source's documents through a row, in its management list, but its
       channels hold none of that source's builds (another tenant's own source's from 5b-5, an
       upstream's from 5b-6), so its index shows none of them; `?source=` names only its own sources.
3. **5b-3, server licence rows** (migration `0072_server_licences`; about 700 written, 250 removed).
   - Schema: `licenses` made again empty with an `id` key, `tenant_id` nullable (null: a server row),
     unique on `(tenant_id, package_type, name, entry_source)` where it has a tenant and on
     `(package_type, name, entry_source)` where it has none (P17).
   - Service: server rows come from the relay and a bundle's import only; every tenant whose channel
     serves the entry serves them, and a tenant's own row of the entry wins there (`Serve`,
     `Served.List`, `Exportable`); `older` holds within an entry and level; server rows take the
     server's lock and events; `ExpireOnce` covers them.
   - Routes: a tenant's `licenses` list its rows and the server rows it serves (`level`), and write
     its rows only; `GET /api/v1/licenses`, `DELETE /api/v1/licenses/{name}?type=&source=` and `POST
     …/{name}/public|private` are a server administrator's.
   - Docs: `licensing.md`, `upstreams.md`, `api.md`.
   - Tests: `TestMigrationServerLicences`; a tenant's row winning; `older` per level. Moved: the
     upstream package's licence, bundle-licence and licence-source tests, the serve package's, e2e
     `relay_test.go` and `licensebundle_test.go`.
   - Interim: the relay of a tenant's upstream writes server rows, which only that tenant serves until
     5b-6 *(coordinator, 5b-3: 5b-5's interim keeps another tenant's upstream out of a tenant's
     channels until the lift, so "until 5b-5" read "until 5b-6")*.
   - *As built* (*implemented, 2026-12-09*; choices the plan left open are marked *(drafting)*, the
     review's decisions *(coordinator, review)*; about 640 lines of Go written and 230 removed, 1,000
     and 90 in tests, 260 and 30 in the console, 230 and 80 in the docs):
     - **Migration `0072_server_licences`** (three dialects, `min_reader` 72, `liftClean(72)`, whose
       list already holds `licenses`, and `tenant_documents` from 72): `licenses` made again, empty,
       with an `id` key, `tenant_id` nullable (a foreign key to `tenants`), `ux_licenses_tenant` on
       `(tenant_id, package_type, name, entry_source)` where it has a tenant and `ux_licenses_server`
       on `(entry_source, package_type, name)` where it has none (an upstream's rows are read by their
       entry). `source`, `upstream_id` and `ix_licenses_upstream` go: how a row arrived is its level
       (`License.Source()`: an import or an upstream's) and its upstream is its entry
       (`License.Upstream()`) *(coordinator, review: 0072 edited in place, unreleased)*.
       `TestMigrationServerLicences` (three dialects: a level-71 store holding a licence refused with
       nothing applied, a tenant's row and the server row of one entry both stored, a second of either
       refused, a row of no tenant refused, the indexes and the columns gone, `min_reader` 72).
     - **The store** (`internal/store/licenses.go`): `License.TenantID` `""` is a server row
       (`Level()`: `tenant` or `server`); every read and write names its level (`tenant_id = ?` or
       `IS NULL`), `SetLicenseVisibility` and `DeleteLicense` by the row's id, and `PutLicense` sets the
       row's id on a replacement too. A tenant's **candidates** (`candidates`, two reads joined by
       `UNION ALL`, each by its level's index): its own rows, and the server rows of its sources'
       entries (`sourcesOf`, the interim's: an upstream is a tenant's until 5b-6), by name and entry, its
       own row of an entry first; `ListLicenses`, `NameLicenses` and `EntryLicenses` read them for a
       tenant; `ServerLicenses` reads the server rows, of one entry by `tenant_id IS NULL AND
       entry_source = ?`, by entry and name as `ux_licenses_server` orders them.
       On PostgreSQL with 300 tenants of 5 upstreams of 30 names
       (45,000 server rows, 9,000 tenants' rows) a tenant's list of 180 candidates is an index scan of
       each level (`ux_licenses_tenant`; `ix_sources_tenant`, then `ux_licenses_server` by entry):
       0.08 ms to execute, 0.7 ms a read from Go *(coordinator, review: the reviewers measured 25 to
       43 ms before; the probe and its plan kept outside the repository, `r5b3-explain`)*.
       `LaterLicenses` is per level, so `older` holds within an entry and level. `UpstreamLicenses(upstream)` reads the server rows
       of its entry. `UpstreamNames` reads upstream sources' names and tenants, 500 ids a query.
     - **Precedence** *(coordinator, review: spec 0021's "a licence whose key counts nowhere holds the
       entry for nobody")*: a tenant's own row of the entry wins **while it counts**, within its grace,
       its key not refused and live; otherwise the entry's server row is served. The DuckDB routes take
       the first candidate in force (`Serve`, `Served.List`) whose key a live build of the entry in the
       channel declares (`choose`, the snapshot's `LiveKey`), then decide the caller by that one alone:
       never a fallback on visibility or grants, which stay the tenant's choice. `Exportable`, `Get` and
       `Token` take the first that counts in the tenant (`counts`: in force, its key among the entry's
       live keys there), `Get` and `Token` else the first: its own, or the server row when it has none.
     - **Locks** *(coordinator, review)*: a tenant's rows take `LicenseLock(tenant)`; an entry's server
       rows `ServerLicenseLock(entry)`, `kista/licenses/server/<entry>` (every server-row write touches
       one entry; a relay is one upstream's, a bundle takes its targets' sorted). An upstream's removal
       takes its tenant's upstream lock, `LicenseLock(tenant)` and its entry's server lock, in that
       order everywhere, so `recheck` (an import's or a visibility change's entry read again) holds.
     - **The service** (`internal/licenses`): a tenant's `Import` writes its own row (by its
       administrators, or a server administrator with the server token: Enterest's per-tenant
       licences); `List` shows its candidates, an entry's two side by side, each with `level`; a
       tenant's `Remove` and `SetVisibility` act on its own rows, a server row it serves being
       `ErrServerRow` (`403` `forbidden`) only when the entry is one of its sources, live or removed
       (`OfTenant`): another tenant's write naming the entry by id gets the not-found answer, so no
       tenant learns of another's server rows *(coordinator, review: no oracle)*. **The relay** writes
       the server row of its upstream's entry under the entry's lock, still in the upstream's tenant's
       transaction (a deleting tenant's upstream relays nothing), verifying against the keys live for
       the entry in that tenant (the interim); it never replaces or removes a tenant's import, so its
       `license.change` over an import goes, and `replaces` loses its cross-upstream and import cases
       (only the entry's upstream writes its server row); its `superseded` reason names no source.
       **A bundle's import** writes server rows the same way; its `superseded` refusal over an
       administrator's import goes. The relay's and a bundle's counts are of server rows (no count of
       rows a tenant's own shadows) *(coordinator, review)*. `ExpireOnce` takes both levels, each under
       its level's lock. The server's methods, `ServerList`, `ServerRemove` and `ServerSetVisibility`,
       are a server administrator's (P17's minimal routes; no server administrator writes a server row),
       reach a removed upstream's entry by its id, and name each row's upstream and its tenant
       (`upstream_tenant`) from one read, as a tenant's answers name the upstream from its labels (no
       read per row) *(coordinator, review)*.
     - **Removal** *(coordinator, review: the owner's "removing a source keeps its licences", lines 88,
       225 and 268)*: an upstream's removal and its tenant's deletion leave the licences of its entry,
       bound to its id: a tenant's imports (listed under the id form) and the server rows, served
       nowhere (its keys count for nothing), ended by the expiry pass, removable by a server
       administrator (the server's routes take the removed upstream's id). The reaper deletes the
       tenant's own rows only (`TestReapTenant` checks the server row stays, by its id).
     - **Events** *(coordinator, review: "a tenant gets one event per effect in its channels")*: a
       server row's `license.remove` (the relay's revocation, the expiry pass, a server
       administrator's) and `license.change` are told at the server, `source` the entry as the server's
       routes name it (`upstream:<id>`), and in the tenant whose sources hold the entry while it is
       writable (until 5b-6 the upstream's tenant), `source` as its licence routes name it
       (`upstream:<name>`, or `upstream-id:<id>`) (`tellServerRow`); a tenant's own row's stay its
       tenant's; `license.sync` stays the upstream's tenant's until 5b-6 *(drafting)*. An upstream's
       removal tells no `license.remove` (the reason `upstream removed` goes).
     - **ETags** *(coordinator, review)*: a server row's is `"s<N>"`, a tenant's row's `"v<N>"`, in
       every answer. A tenant's `DELETE`, `…/public` or `…/private` with an `s` tag is `403`
       `ErrServerRow`, so a server row's tag never matches the tenant's own row (the reviewers' probe: a
       `DELETE` with the server row's tag whose number is the tenant row's version); an import with one
       acts as a create. The server's routes take `"s<N>"` or `*` (`412` for a tenant row's tag).
     - **Routes**: `GET /api/v1/licenses[?source=&type=]`, `DELETE /api/v1/licenses/{name}?source=` and
       `POST …/{name}/public|private?source=`, a server administrator's (a tenant's token `404`), the
       entry named `upstream:<id>` until 5b-5 (`ServerSource`), `If-Match` required on the writes as on
       the tenant's routes; no `GET` of one row, so the old `/api/v1/licenses/keys` answers `405`, not
       `404` *(coordinator, review: accepted)*. The licence answers carry `level`.
     - **Serving**: `-/licenses/<name>` and `-/licenses` serve, per channel, the licence the tenant
       serves of the entry the channel serves the name from (Precedence, above), under the unchanged
       key check, so a server row reaches every tenant whose channel serves its entry; until 5b-6 that
       is its upstream's tenant alone.
     - **CLI** *(drafting: the plan put the server rows' CLI in 5c; the coordinator asked for it
       here)*: `license list -server [-source upstream:<id>] [-type <t>]`, `license
       remove|public|private -server <name> -source upstream:<id> [-type <t>]`; `license list` gains
       `LEVEL`, `license show` a `level:` line.
     - **Console** *(coordinator: the server's Licences screen is pulled forward from 5c)*: the
       tenant's Licences list an entry's own row and server row side by side (keyed by level), mark the
       server's (`server`, with its upstream), offer no change of it, and an import over one says it
       takes precedence in the tenant while it counts (only the tenant's own row is replaced, with
       `If-Match`); the server scope gains **Licences**: the server rows of a **Package type**, keyed by
       type and entry, each with its upstream and tenant, **Make public**, **Make private** and
       **Remove…** (the confirmation naming the entry) with the row's `"s<N>"` (`server-licenses.test.tsx`).
     - **Tests**: the store's `TestMigrationServerLicences` and `TestServerLicences` (two tenants on
       one licensed entry, an upstream's of the first: the candidates, its own row first, the second
       tenant's none of the other's upstream, the list and a name's read agreeing, a second row and
       `older` per level, a replacement keeping its id, expiry over both levels), `TestReapTenant` (the
       server row of a deleted tenant's upstream kept, by id; its own rows gone); the relay's
       `TestLicenseRelay` (server rows; an import beside them, never replaced; a licence of the same iat
       ending earlier refused `superseded`, the row unchanged; a shorter licence over a stored row of a
       key no live build declares; the upstream's removal keeping the row, removed by the server, every
       `license.remove` told at the server and in the tenant) and `TestLicenseSources` (a removed
       upstream's server row kept, `403` to the tenant, reached by the server by its id),
       `TestServerRowExpiry` (the expiry pass: the server row told at the server and in the tenant, the
       tenant's row in the tenant), the bundle's `TestBundleLicenses` (server rows beside the site's
       import; `superseded` and the dead key's replacement per target); the serve package's
       `TestServerLicenceServed` (through the DuckDB routes: a server row served on both, the tenant's
       own row winning while it counts, the server row served for the tenant's row of an undeclared
       key, of a refused key and past its grace before the expiry pass, no fallback on visibility, the
       key check) and `TestServerLicenceTwoTenants`; the API's `TestServerLicenceRoutes` (the tenant's
       `level` and tags, both rows listed, `403` on its writes of a server row and with an `s` tag, the
       probe, the server's routes, `If-Match`, the events in both streams, another tenant listing none
       and answered as for no entry) and `TestLicenseRoutes` (an import with an `s` tag a create); the
       CLI's `TestAdminLicense` (`LEVEL`, the `-server` forms), `TestReplaces`, the audit registry and
       coverage, the console's unit and render tests. The DuckDB cases at the pin: `relay_test.go` and
       `licensebundle_test.go` see server rows (`level` server) the upstreams' tenant serves, and
       DuckDB is licensed from them; `sdk_test.go` is unchanged and covers the tenant's own rows.
     - **The review of the fix round** *(coordinator, review)*: `TestServedChoice` (the upstream package:
       an entry's two rows; both counting, `Get`, `Token` and `Exportable` choose the tenant's own; its
       own of an undeclared key, a refused key or past its grace, the server row; its own counting but of
       another holder than the export's, nothing exported, never the server row), which kills the
       reviewers' mutations of `served` (`cands[:1]`) and of `Exportable` choosing per row;
       `TestServerRowExpiry` with its tenant being deleted (the server's event alone);
       `TestServerLicencePerChannel` (the serve package: the tenant's own row's key live in prod and not
       in nightly, prod serving it and nightly the server row). `carry` sorts stably, a tie broken by
       level (the tenant's own first) and the licence's id, so the export's per-name choice is the same
       every time; the tie-breaks are defensive: `Exportable` hands it one licence an entry. `ServerList ?source=` reads one entry's rows (`ServerLicenses`), not every row.
       `Tx.NameLicenses` loses its dead server branch. A removed upstream's server row in a tenant's
       answers names its upstream from its source's row, read once per answer, as the server's answers
       do. Wording: a read answers "else the first: its own, or the server row when it has none"; the
       tenant's `403` is "on an entry where it has no row of its own"; the console says "while it
       counts" wherever a tenant's own wins.
     - **The post-PR review** *(coordinator, post-PR review of 5b-3)*: an entry's licence on its
       catalogue page (`SourceLicence`, also in Decisions and Pipeline) lists both rows keyed by level,
       the server's marked `server` and, where there are two, the one served (`servedRow`: the first
       valid or in grace whose key the entry's live keys hold); a removed upstream's server row names
       it "<name> (removed)" without a link (its name may be another upstream's now); the remove
       confirmations say the server row is served where it counts, and that a tenant's own counts
       there; `TestServedChoice` gains both rows counting for nothing (`Get` and `Token` answer the
       tenant's own, nothing exported), which kills the reviewers' `cands[len(cands)-1]`;
       `ListLicenses` loses its server branch (`ServerLicenses` reads the server rows). The server's
       routes name an upstream `upstream:<id>` until 5b-5 makes upstream names unique server-wide (the
       routes, `server.go` and `api.md` agree). **Licence answers naming a removed upstream are a
       deliberate exception to Q13** (5c's removed source's name in place of `upstream:(removed)`): a
       tenant's licence routes name its entry by the id form, `upstream-id:<id>`, which a write needs to
       reach it, and its upstream by the name its source's row keeps.
4. **5b-4, credentials at the server** (migration `0073_server_credentials`, precheck with
   `tenant_credentials`; about 700 written, 1,300 removed).
   - Schema: `credentials (id, name unique, token_url, client_id, scope, audience, prefix,
     allow_public, version, created_at, created_by, changed_at, changed_by)`; `tenant_credentials`
     and `client_keys` dropped, a client key's row with it (P18).
   - Service: `/api/v1/credentials` `GET` (the file's entries and the rows), `POST`, `{name}` `GET`,
     `PUT` and `DELETE`, `{name}/check`, a server administrator's, no restart. One name space: a row
     is refused when a file entry has its name, and kista refuses to start while a name is both a
     file entry and a row (P19, *(coordinator, review)*). One client key, `upstreams.client_key` (a signer reference; its public key at
     `GET /api/v1/credentials/client-key`), signs every row's `private_key_jwt`; without it such a
     row is refused. `upstreams.tenant_credentials_public` becomes the row's `allow_public`, and
     `tenant_token_max_size|life` become `upstreams.token_max_size|life` (P21). `tenant:<name>` goes.
   - Gone: `tenants/{t}/client-keys…`, `tenants/{t}/credentials…`, `tenant-credentials`, `kista admin
     client-key` (exits `2` naming the setting), the bootstrap's `client_key`, `ClientKeys.tsx`. The
     server's Credentials list shows the rows too.
   - Docs: `upstreams.md`, `configuration.md`, `security.md`, `signing-keys.md`,
     `administration/key-rotation.md`, `api.md`, `commands.md`, `console.md`,
     `deployment/kubernetes.md`, `deployment/aws.md` (`:94`), `gcp.md` (`:48`), `azure.md` (`:83`)
     *(coordinator, review)*.
   - Tests: `TestMigrationServerCredentials`; the store's, the credential package's and the API's
     credential tests onto rows signed with the server's client key; the upstream package's tenant
     credential test onto a row. Deleted: the client keys' tests (store, API, `keys`, the console's).
   - Interim, until 5b-6: a tenant administrator's upstream names a file entry its `tenants` allow, as
     today, and a row only on a server administrator's request (P20).
   - *As built* (*implemented, 2026-12-09*; choices the plan left open are marked *(drafting)*; about
     900 lines of Go written and 1,330 removed, 1,650 and 2,220 in tests, 140 and 290 in the console,
     340 and 360 in the docs):
     - **Migration `0073_server_credentials`** (three dialects, `min_reader` 73, `liftClean(73)`, which
       refuses a tenant's credential at 73 only, the migration dropping the table): `tenant_credentials`
       and `client_keys` dropped, a client key's row with them (P18); `credentials` made with the plan's
       columns, its name unique (`uq_credentials_name`). A client key's fingerprint stays in
       `key_fingerprints`, marked a client key's (`client-key`, `store.ClientKeyMark`; migration 0073
       edited in place, unreleased *(coordinator, review)*), so a tenant's former client key may become
       the server's and never a channel key. `TestMigrationServerCredentials` (three dialects: a
       level-72 store holding a tenant's credential refused with nothing applied; one holding a
       tenant's client key migrated, its fingerprint marked and claimable; the tables gone; a name twice
       refused; `min_reader` 73).
     - **The client key** (`internal/keys/client.go`): `upstreams.client_key`, a signer reference, held
       by `keys.ServerClientKey`, which the keys service's copies share. `app.StartCredentials` opens it
       at `kista serve`'s start (`Service.OpenClientKey`) for the purpose `client-assertion`, checks it
       (`extfile.CheckKey`), probes it and claims its fingerprint in `key_fingerprints` as the client
       key's (`store.ClaimClientKey`: insert-if-absent, a mark of a former tenant client key taken, any
       other key's, a channel or an attestation key's current or former, `ErrKeyTaken`) *(coordinator,
       review: 2)*. kista refuses to start only on what another try does not change (`ErrSigner`: a
       reference not allowed, a key its source does not have, any failure of a file key, the wrong
       purpose, a failed check, another key's fingerprint); a key source that fails (`ErrSource`:
       unreachable, a timeout, access denied, which may be IAM still propagating) is a warning, the key
       opened at its first use with the same checks, the rows answering `key` / `missing` until then,
       so a KMS outage stops their token requests, not serving *(coordinator, review: 1)*. A key that
       does not exist is `keysource.ErrKey` in every backend (AWS KMS's `NotFoundException`, a `404`
       from Cloud KMS, Key Vault or Vault), so a typo'd reference refuses the start; a `403` stays the
       source's *(coordinator, post-PR review: 2)*. A late open (the start's failed) that meets what
       another try does not change is the key's too: `SignAssertion` answers a `SignerError` for an
       `ErrSigner` as for an `ErrSource`, the rows `key` / `missing`, never a failed read (a database
       error stays itself) *(coordinator, post-PR review: 1)*; it is given back for `keys.FailFor`, the
       one 30 seconds the token pacing uses too (`credential.failFor` is it), before the source is asked
       again; a caller waits for another's open with its own context; the open that succeeds late logs
       the fingerprint at INFO (`ServerClientKey.Log`, the server's log from `StartCredentials`)
       *(coordinator, post-PR review: 7, 8)*. A channel key's registration from any process meets the claim (`Keys.Add` says
       "is a client key", the bootstrap's plan refuses it, `InsertKey`'s registry insert refuses it);
       the configuration refuses a bootstrap channel's `key` equal to `upstreams.client_key` (the
       `once` set) *(coordinator, review: 2)*. `server.start` carries the key's fingerprint
       (`client_key`) when the start opened it *(coordinator, review: 2)*. Each assertion opens it
       again and compares the public key with the one opened first: another is `ErrMismatch`
       (`key_state` `changed`), none configured `ErrNoClientKey` and a signer that cannot open or sign,
       or a key not opened yet whose source still fails, a `SignerError` (`missing`).
       `GET /api/v1/credentials/client-key` answers `public_key` (one PKIX PEM block), `fingerprint` and
       `protection`, `404` without one, `503` when a key not opened yet cannot be; never the reference.
     - **The rows** (`internal/store/credentials.go`, `internal/credential/service.go`): a server
       administrator's (`authz.Server`), every write and the reads that guard it under
       `store.CredentialLock()`, `kista/credentials` *(drafting: one lock for the rows, which are few)*.
       A row needs the client key (`400` naming the setting) and a name no file entry has
       (`ErrFileEntry`, `409`); `client-key` is no name, a row's or a file entry's (refused at load),
       since the route takes it *(drafting)*. `limits.ceilings.credentials` counts the server's rows,
       100 by default; a start warns when the rows are more *(coordinator, review: 8)*. A `PUT` states
       every member, `allow_public` among them (left out: false), the name and prefix fixed; one that
       changes nothing writes nothing; one that changes `allow_public` alone needs no client key
       *(coordinator, review: 9)*, and `egress.hosts` is checked on a `PUT` only when `token_url`
       changes (the prefix never does) *(coordinator, post-PR review: 9)*. **No adoption** *(coordinator, review: 3)*: an add reads
       `UpstreamsNaming` in its transaction and is `409` (`ErrInUse`) naming the upstreams
       (`<tenant>/<upstream>`) that name the name already, the fix being to clear their credential
       first; a start warns about upstreams whose credential names neither a file entry nor a row
       (`Store.UpstreamsNamingNone`). A removal is `409` naming the upstreams that name the row, a
       tenant in deletion left out *(drafting)*. Events at the server: `credential.add|change|remove`,
       `allow_public` in place of `key` and `fingerprint`; a change also in each distinct tenant whose
       upstreams name the row, in the same transaction, with `name`, `changed` and `allow_public` only
       (a removal proceeds only when no live tenant's upstream names the row, so it has none to tell)
       *(coordinator, review: 4)*; `client_key.*` go (a `kind` filter naming them is `400`).
     - **One name space (P19)**: `StartCredentials` reads the rows and refuses to start naming those a
       file entry has, saying to rename the entry or remove the row with a kista whose file lacks it.
     - **The resolver** (`credential.Resolver{Configured, Bundles, Rows}`): a file entry first (its
       `tenants` still checked, the interim), else a row by its bare name, with no tenant check, its
       prefix covering the upstream's; `IsConfigured` tells the two. `MayPublish(ctx, tx, tenant, name,
       arrived)` reads a row's own `allow_public`, through the caller's transaction where it holds one
       (`Apply`; the release service's and the upstream service's callers pass theirs or none)
       *(drafting: the signature takes a context and a transaction)*; a removed row and a failed read
       are false, private. `arrived` is the build's arrival (`Apply` and a placement pass it; a run's
       intake and an upstream's write pass none: now): a row made after it allows nothing of it, the
       build having come through another credential of the name *(coordinator, review: 3, the
       simplest close: across replicas a skewed clock can only make such a release private)*. So a row
       removed and added again (a prefix change is one) strands the builds that arrived before it;
       `Apply` says so, "the release came through credential X before its row was made: a row made
       after the build arrived allows nothing of it" (`409`), where the row allows public now; a file
       entry has no such bound *(coordinator, post-PR review: 5)*.
       `credential.Rows` (was `Tenants`) keeps one token source per row and paces per name, the names
       remembered bounded by max(the ceiling, the rows the store held at the last reconcile)
       *(coordinator, review: 8)*. A holder with a valid token cached takes its own source; with none,
       `rowToken` reads its row again before asking (gone, or another id than its own, as just read:
       `ErrUnknown`, which a run's cell says as "not configured", evicting nothing; changed: its newest
       members) *(coordinator, review: 9)*. No id order is compared, so no clock across replicas: a
       row of the name made again on a replica whose clock is behind is still the current one
       *(coordinator, post-PR review: 6)*. The resolve hands the row it read to the first token, which
       does not read it again; a read again that fails is a `ReadError`, which the relay's result says
       as a cell does, `credential: the credential could not be read` *(coordinator, post-PR review:
       10)*. A row's refused client (`client`, `clock`, `denied`: `Failure.Refused`) logs at ERROR,
       `the identity provider refuses kista's own client; check the credential row`, as a file entry's
       does; any other outcome at WARN, `a credential row brought no token`, once a run *(coordinator,
       review: 7)*; a run says it the same before a download and after its `401` (`tokenFailed`)
       *(coordinator, post-PR review: 11)*.
     - **The interim rule (P20)**: `upstream.Service.mayName`, before any read: an add (and
       `CheckAddAll`) or a credential change naming a row needs `Allow(VerbAdmin, authz.Server)`, else
       `400` "credential X is not one this upstream may use", the answer for an unknown name. Such a
       write takes `store.CredentialLock()` after the tenant's upstream lock (and a channel's), and an
       add reads the row again inside its transaction, so a removal cannot pass between the check and
       the insert. Making an upstream public re-checks the row's `allow_public`, whoever asks.
     - **Routes**: `GET /api/v1/credentials` lists the file's entries (`origin: file` and the members they had) and the
       rows (`origin: row`, `kind: client_credentials`, every member, `used_by: [{tenant, upstream}]`,
       the ETag) by name, not paged (bounded by the file and the ceiling) *(drafting: `origin`, the
       shape of `used_by`)*; `POST`; `{name}` `GET` (a row with its ETag, or a file entry), `PUT` and
       `DELETE` (`If-Match`; a file entry `409`); `{name}/check` (a file entry `409`); `client-key`
       routed before `{name}`. Gone, `404`: `tenants/{t}/client-keys…`, `tenants/{t}/credentials…`,
       `tenant-credentials`.
     - **Configuration**: `upstreams.client_key`, `upstreams.token_max_size` and `token_max_life`
       (P21); `tenant_credentials_public`, `tenant_token_max_size|life` and `bootstrap.client_key` are
       refused as unknown keys. **Bootstrap**: `client_key` gone; a channel key registered as a client
       key's is refused in the plan; `changedFields` compares over both sections' members, so a dropped
       `client_key` is named *(coordinator, review: 10)*. **Recipes** *(coordinator, review: 6)*: an
       optional `client_key` variable in `deploy/aws-ecs` and `deploy/gcp-gke` and a `clientKey`
       parameter in `deploy/azure-container-apps` (default empty) give `upstreams: { client_key }`; the
       Marketplace package stays valid (built). **CLI**: `client-key` exits `2` naming
       `upstreams.client_key`; `upstream credentials` prints the rows in a second table (`ROW`,
       `PREFIX`, `TOKEN HOST`, `PUBLIC`, `USED BY`); `upstream credential` may name a row (the CLI is
       the OS). A deletion record lists channel keys only.
     - **Console**: the tenant's **Client keys** card (`ClientKeys.tsx`) is gone; the server's
       **Credentials** page lists the rows beside the file's entries (**Defined in**, **Used by**) and
       a **Client key** card with the public key to copy, or that none is set *(drafting: the card
       replaces the copy ClientKeys offered)*. `k4.test.tsx` (rows and entries, no setting shown; the
       key copied; none set); the Playwright `k4.spec.ts` reads the card, `e2e/run.sh` setting
       `upstreams.client_key`.
     - **Tests**: the store's `TestMigrationServerCredentials` and `TestCredentials` (three dialects:
       uniqueness, compare-and-set, the ceiling, the in-use reads across tenants, a channel key's
       fingerprint); the keys' `TestOpenClientKey` and `TestSignAssertion`; the credential package's
       `TestResolver`, `TestMayPublish`, `TestRowToken`, `TestRowTokenBounds`, `TestRowTokenSources`,
       `TestCheckOutcomes`, `TestCheckFromMemory`, `TestBudgetByName`, `TestCredentialService`,
       `TestCredentialNameSpace`, `TestCredentialGrammar`, `TestCredentialCeiling`,
       `TestRemoveRacesNaming`, `TestCredentialEgress`, and the review's `TestNoAdoption`,
       `TestAllowPublicWithoutClientKey`, `TestStaleHolders`, `TestRoomOverCeiling`, and the post-PR
       review's `TestStaleHolderNoClock`, `TestResolveHandsItsRow`, `TestLateOpenRefused`; the keys'
       `TestClientKeyLateOpen` and each backend's missing-key test (`TestAWSMissingKey`,
       `TestGCPMissingKey`, `TestMissingKey`, `TestFakeMissingKey`); the upstream package's
       `credentialrow_test.go` (moved from `tenantcredential_test.go`): `TestCredentialRowUpstream`,
       `TestCredentialRowInterim` (P20 both ways), `TestUpstreamAddRacesCredentialRemoval`, the run's,
       the lazy cell's and the relay's outcomes (a refused client at ERROR, any other at WARN), and the
       review's `TestCredentialLockThroughServices` (the rows' lock held keeps a credential change and
       an add waiting; a removal raced against a credential change and an add leaves no upstream naming
       a removed row, three engines); the post-PR review's arrival bound through `Apply(SetPublic)` and
       a follow's automatic placement of an earlier build, after the row was removed and added again,
       the ERROR line after a `401`, and the relay's read again; the API's `TestCredentialRoutes`,
       `TestCredentialRowNamedByServer` and `TestCredentialJourneyAsDocumented`; the app's
       `TestServicesWithAuthzKeepCredentials` (the arrival bound), `TestStartCredentials` (definitive
       and transient failures, the warnings) and `TestServerStartClientKey`; the bootstrap's refusal of
       the client key as a channel key and `TestChangedFields`; the config's refusal of a bootstrap
       channel's key equal to the client key; the CLI's `client-key` exit and the rows' table; the
       audit registry. Deleted: the client keys' tests (store, keys, API, CLI, bootstrap, console),
       `TestTenantName`, the operator's list. Not done *(coordinator, review)*: a DuckDB e2e case with a
       credential row: the e2e has no identity provider.
     - **The review of 5b-4** *(coordinator, review, 2026-12-09)*: the decisions above, numbered as
       the review's (1 to 9); besides, the pages say what is enforced (`security.md`, `signing-keys.md`)
       and keep history out (`signing-keys.md`, `console.md`, `commands.md`'s removed commands,
       `configuration.md`, `security.md`, `access.md`) (11); `upgrading.md` gives the bootstrap's
       `-accept`, the log line, the start's refusals, the configuration changed with the binary, the
       client keys to note first, and the tenant credentials to remove with the old binary rather than
       start fresh (10); spec 0051 noted, this table's rows for 0026, 0044 and 0051, the README's status
       (12); `api.md`'s nits (13).
     - **The post-PR review of 5b-4** *(coordinator, post-PR review, 2026-12-09)*: the entries above
       marked so (1, 2, 5 to 11), and the tests that kill its mutations (the arrival in `Apply` and in a
       placement, an add without the rows' lock); `signing-keys.md`, `api.md`, `aws.md` and
       `commands.md` keep history out (the removed commands' sentence names no phase), and
       `security.md` and `signing-keys.md` name what exists now: a fingerprint registered to another
       key (12); `security.md`, `signing-keys.md`, `configuration.md` and `upstreams.md` say a key not
       opened yet opens once its source is back, with no restart, and one refused at its first use is
       refused (13); `azure.md`'s Marketplace section says how a managed application's customer sets
       `upstreams.client_key`, with no field in the package's UI (14).
     - **Enterest**: see "Enterest's one-step move" below (5b-4's sentence).
5. **5b-5, every tenant reads every source** (migration `0074_upstream_names`: an upstream's name
   unique among live upstreams server-wide; about 900 written, 400 removed).
   - The reads take any source (the `sourcesOf` filter leaves them): `SourceVersions`,
     `versionsWhere`, `EntryMeta(s)`, `EntryExists`, `EntryVersions`, `SourceNames`,
     `SourceNamesSince`, `FollowOffers`, `sourceBuilds`, `ChannelRuleReads`, `NeverPlaced`, `BuildOf`,
     `BodyUses`, `BlockedBuilds`, the licence keys' reads, `DueRules` and `DueFollows` (`b.source =
     cs.source` alone); the reading tenant's channels, blocks and releases stay their parameter.
     Writes stay on the tenant's sources until 5b-6 (`PutEntryMeta`, `TouchBuild`, `PublishedBy`, the
     take-back, `SourceUsage`).
   - `OfTenant` goes: a channel takes any live source's build (the public rule unchanged).
     `ResolveSource`, `LiveSource` and `LicenseEntrySource` resolve server-wide (`tenant:<any
     tenant's name>`, `upstream:<name>` among live upstreams, a removed one by id); labels are read
     for the sources an answer names (`SourceLabelsOf`), never every source.
   - `GET /api/v1/tenants/{t}/catalogue/sources` (the catalogue's readers): every source, removed ones
     included, its label and kind, and an upstream's kind, fetch mode and visibility (P24). The
     console's Follow form, its passthrough choice and `channel create -upstream` read it.
   - Another tenant's build shows what the list below allows. A release whose build's source is not
     its channel's tenant, and a release of an upstream's build, keeps only who placed it and when
     (`placed_by`, `placed`): no upstream URL, credential, key or key fingerprint *(coordinator,
     review)*.
   - Tests: `TestTwoTenantsOneBody` becomes one catalogue read by two tenants (every read class sees
     both sources, every write class refuses another tenant's; mutation-checked per filter); a tenant
     follows another tenant's source and the pass places it; names resolved server-wide.
   - Interim, until 5b-6 *(coordinator, review)*: a follow or a rule may take another tenant's own
     source only, never another tenant's upstream (`400`): an upstream's credential, its privacy, its
     licence relay, the passthrough guards and the delays it is held by stay its tenant's until the
     lift.
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*; about
     1,020 lines of Go and SQL written and 590 removed, 800 and 280 in tests, 100 and 50 in the
     console):
     - **Migration `0074_upstream_names`** (three dialects, `min_reader` 74): `ux_sources_upstream`
       made again on `(name)` where `kind = 'upstream' AND removed_at IS NULL` (it was on
       `(tenant_id, name)`); `upstreams`' own `UNIQUE (tenant_id, name)` stays until 5b-6 drops its
       `tenant_id`. Its precheck is `liftClean(74)` *(coordinator, review: the drafting's
       `upstreamNames`, which let a store with upstreams through, goes)*: a store holding an upstream,
       a build or a row naming a source is refused, "start from a fresh store", nothing applied, so
       "Clean stores only" above holds for every migration of phase 5 that changes meaning.
       `TestMigrationUpstreamNamesServerWide` (three dialects: a level-73 store with an upstream
       refused, `ErrNotClean`; a fresh one migrated, `min_reader` 74; a second live upstream of a name
       refused whatever its tenant, a removed row keeping its name and freeing it, a tenant source
       bearing an upstream's name). `TestMigrationSources` stops at 69.
     - **Resolution and naming** (`internal/store/sources.go`): `ResolveSource(label)` reads
       `tenant:<name>` (any tenant's but a deleted one's, which answers as an unknown name: the
       post-PR review below; `ResolveAnySource` resolves it too, `tenants.name` never reused),
       `upstream:<name>` (a live upstream, by `ux_sources_upstream`) and `upstream-id:<id>` (any
       upstream's source row, a removed one's too) *(drafting: the id form the tenant's licence routes
       took since 5b-3, everywhere: a name may look like an id, so `upstream:<id>` is no form)*;
       `SourceForm` checks the forms (a name by the name rule), so the server's routes answer `400`
       for a malformed one and `404` for none. `ServerSource` is `ResolveSource` with the source's
       tenant. `LiveSource(source)` and `LicenseEntrySource(source)` read the source's row
       (`removed_at`), any tenant's. `SourceLabelsOf(sources...)` (store and transaction) labels the
       live sources an answer names, a read per kind and 500 sources; `SourceLabels(tenant)` goes, and
       every answer collects its sources first (the catalogue, a channel's sources view and releases,
       follows, decisions, blocks, the retention plan, statistics, the snapshot's live check, a
       follow's look). `SourceLabel` names an upstream from its source row (live: its name; removed:
       `upstream:(removed)`, its name may be another's) and a tenant by name. `ServerLabel` names as
       the server's routes do: a removed upstream `upstream-id:<id>`. `OfTenant` goes:
       `ForeignUpstream` (the interim, below) and `SourceTenantOf` (the writes) replace it.
     - **The reads** take any source, the plan's list; `SourceNames` (no caller) goes. Where the plan's
       reads would now read every source, they read by the sources and names they need *(drafting,
       for the reads to stay indexed)*: `SourceVersions`, `WithdrawnVersions` and `EntryMetas` take
       sources and names (none: every one); a follow's look reads its own source's names only, and the
       labels of the follows' and the rules' sources; a channel's sources view the versions of its
       rules' sources of its names; an index build the metadata of the sources it serves its names
       from. `SuppliedBy`'s filter named its own upstream, so its removal changes nothing.
     - **Writes stay on the tenant's sources** (until 5b-6): `PutEntryMeta` refuses another tenant's
       source by `SourceTenantOf` (`ErrInvalid`), its update by `sourcesOf`; `PurgeBuild`,
       `SourceUsage` and the take-back keep their filters. The metadata route answers a write of
       another tenant's source `403` `forbidden` (`authz.ErrServerOnly`: "its metadata is its own to
       write"); its reads show no `set_by` of another tenant's source (`EntryMetaView.Own`). The
       catalogue's build answers name no `created_by`, provenance or key (as before).
     - **The interim** (`ForeignUpstream`, `Service.takesSource`): `SetSource`, `SetFollow`, a
       passthrough channel's follow and `Place` (a promote holder's answer stays `404`) refuse another
       tenant's upstream (`400`, "… is another tenant's upstream: a channel takes another tenant's own
       source, not its upstreams, until upstreams are the server's"), and so does the release service's
       insert under the channel's lock, and the store's `InsertRelease` *(drafting: every placement
       path, the store's the last word, as `OfTenant` was)*; `CreatePassthrough` reads the tenant's own
       upstream of the name, and answers another tenant's `400` "upstream <name> is another tenant's: a
       passthrough channel follows its tenant's own duckdb-core upstream until upstreams are the
       server's" (one of no tenant's: "is not one of the tenant's"). `channel create -upstream` does
       not read the sources list: it sends the name, and `CreatePassthrough` decides. `SetFollow`
       checks the source live before the interim (a removed upstream, whosever, answers `400` "… was
       removed"; a deleted tenant is no source) and again under the channel's lock (`upstream-id:<id>`
       resolves now). A licence import naming another tenant's upstream entry is `400` too (below).
     - **`GET /api/v1/tenants/{t}/catalogue/sources`** (P24; `tenant admin`, the catalogue's readers):
       `{"sources": [{"source", "kind", "name", "removed", "own", "upstream": {"kind", "mode", "fetch",
       "visibility"}}]}` by kind and name, `source` as routes name it (a removed upstream
       `upstream-id:<id>`), `upstream` a live upstream's only. It lists the sources with a build in the
       catalogue (a purged build's tombstone is none) and the caller's own (its own source and its
       upstreams, removed ones too), `"own": true` on those *(owner, 2026-12-10)*; a source not listed
       (another tenant's with no build yet) is still followed or ruled by typing its name.
       `release.Service.CatalogueSources`, read-only in the audit registry; `kista admin catalogue
       sources <tenant>` prints it (below).
     - **Release detail**: `provenanceView` keeps only `placed_by` and `placed` of a release whose
       source is not the channel's tenant's own (`tenant:<its id>`): another tenant's, or any
       upstream's, the tenant's own upstreams included; omitted when neither is there. The stored
       provenance is unchanged *(drafting: a release's credential stays there, read by `SetPublic`'s
       check)*. The release lists, a release's answer, a placement's answer and the index API's rows.
     - **The server's routes and answers** name an upstream `upstream:<name>`, a removed one
       `upstream-id:<id>` (`ServerLabel`): the take-back, lift and take-backs list, the licence rows
       (`serverViews`; a server row's events at the server and in its tenant, both one label), the
       server's documents and the visibility rows (the attachment service's `labeler`), and their
       not-found hint. A tenant's answers name another tenant's upstream by name too (5b-2's
       `upstream:<id>` goes) and a removed one `upstream:(removed)` (Q13); a tenant's licence answers
       keep `upstream-id:<id>` for a removed upstream, and name a deleted tenant's entry by its name
       (a licence of another tenant's entry outlives it); its removal takes that name. `?source=` on a
       tenant's attachment routes names any source (the three rules decide what it shows; 5b-2's
       "until 5b-5"). The upstream's answer, `upstream show` and `upstream list` keep its `id`, now
       what names its source once it is removed.
     - **Licences**: an entry is any tenant's source or a repository upstream (`entry`), verified
       against its live keys in the importing tenant (a tenant source's build counts once the
       importing tenant releases it, as before); the candidates a tenant serves stay its rows and its
       sources' server rows (`sourcesOf`, until 5b-6); `serverRow` asks `SourceTenantOf`, so another
       tenant's write naming an entry with a server row answers as for one without (no oracle).
     - **Console** (the owner's `own`, 2026-12-10): `lib/sources.ts` reads the sources list
       (the home's reads carry the own sources' labels, `reads.own`, for the matrix and the entry page:
       see the post-PR review below). The Follow form offers the live tenants and the
       tenant's own upstreams, a passthrough channel's its own fitting DuckDB core upstreams, and New
       channel's passthrough choice its own ("…, and the tenant has none"); another tenant's upstream
       is offered nowhere until 5b-6. On an entry's page and the matrix, `anotherTenant(source, own)`
       is any live source not among the own (another tenant's own source, or an upstream not the
       tenant's) and gets no **Edit…** nor **Purge…**; `foreignUpstream` (an upstream not the
       tenant's) gets no **Place…**, no **+ Rule**, no rule source and no licence panel. The Purge
       dialog says a release in another tenant's channel refuses it, and the `409`'s text shows. The
       home (`readHome`) reads the catalogue of the tenant's own sources and those its signed
       channels rule or follow (`homeSources`, repeated `?source=`), so "In no channel" covers only
       those, until 5c *(coordinator, review)*; an upstream's page shows `upstream-id:<id>`; the
       server's Licences name an entry `upstream:<name>`. `surfaces.test.tsx`,
       `catalogue-meta.test.tsx`, `home.test.tsx`, `server-licenses.test.tsx`.
     - **CLI**: help texts (`channel source`, `channel follow`, `catalogue list`, `catalogue take-back`,
       `license … -server -source upstream:<name>`, `license keys`); one new command, `kista admin
       catalogue sources <tenant>` (`SOURCE KIND NAME OWN REMOVED UPSTREAM`, no flag) *(coordinator,
       review: small enough; the CLI's other surfaces wait for 5c)*; `catalogue list -source` matches
       the stored source (below).
     - **Tests**: the store's `TestTwoTenantsOneBody` (two tenants whose own sources and upstreams hold
       one body: every read class above sees both tenants' sources whoever reads, the reading tenant a
       parameter for rules, follows, blocks, purged slots and live keys; every write class keeps to
       the writer's sources; a release of another tenant's own source's build taken, of its upstream's
       refused; names resolved and labelled server-wide, an upstream's name unique among live ones and
       freed by its removal), mutation-checked per filter: each of the 23 reads with the tenant's
       filter put back and each of the 6 writes without it fails an assertion (SQLite; the probe kept
       outside the repository), `TestServerSource`, `TestChannelSources`; the release's
       `TestFollowAnotherTenant` (beta follows `tenant:acme`, the pass places 1.0 and then 1.1, beta's
       catalogue and versions, a rule and a placement by hand of it; acme's upstreams refused to beta's
       follow, rule and placement) and `TestSources`; the API's `TestCatalogueSources` (the list to
       each reader, a removed upstream, no prefix or credential; a follow of another tenant's own
       source, its upstream `400`; a placed release's provenance `placed` and `placed_by` only;
       another source's metadata read without `set_by`, its write `403`). Moved onto upstream names:
       the take-back, licence, document and audit tests naming `upstream:<id>`; fixtures of two
       tenants' upstreams of one name renamed.
     - **Performance** *(coordinator's request)*: on PostgreSQL with 300 tenants and 600 upstreams (900
       sources), 162,000 builds (30 names, 3 versions, 2 platforms each), 27,000 entries' metadata,
       16,200 licence-key rows and 18,000 rules, `EXPLAIN (ANALYZE, BUFFERS)` of the per-source and
       per-name reads: `SourceVersions` by source (index scan, `ux_builds_slot`, 0.13 ms), by the
       rules' sources and names (0.15 ms), `WithdrawnVersions` by sources and names (0.06 ms),
       `SourceBuilds`, `BuildOf` (`ix_builds_name`), `EntryExists` (0.01 to 0.03 ms),
       `SourceNamesSince` (`ix_builds_source_created`, 0.05 ms), `EntryMeta` and `EntryMetas` by
       sources and names (`entry_meta_pkey`, 0.04 ms), `FollowOffers` (0.3 ms), `ChannelRuleReads` (0.3
       ms), `BlockedBuilds` (`ix_builds_body`, 0.04 ms), `LiveLicenseKeys` (0.2 ms), `ResolveSource`
       (`ux_sources_upstream`, `tenants_name_key`) and `SourceLabelsOf` (`sources_pkey`), each under
       0.1 ms; `DueRules` 110 to 120 ms (an indexed `EXISTS` per rule, as before the filter went) and
       `DueFollows` 28 ms. The reads of everything stay sequential by design: the catalogue unfiltered
       (83 ms), the licence keys of every entry (`TenantLicenseKeys` with no source, 65 ms; narrowed
       since, below) and the sources list (1 ms). Before the narrowing, `SourceVersions` by names alone
       read a third of `builds` there (41 ms, a sequential scan: the probe's names are every source's).
       The probe and its plans are kept outside the repository.
     - **The reviews' decisions** (three reviews, no blocker; applied 2026-12-10):
       - The sources list and the console's `own` *(owner, 2026-12-10)*: above.
       - `0074` is `liftClean` *(coordinator, review)*: above.
       - An upstream's name shaped as an id (a UUID) is refused *(coordinator, review)*:
         `store.ValidUpstreamName`, in the upstream service's checks and the store's insert, `400`
         "an upstream's name "<n>" is shaped as an id (a UUID): choose another", so `upstream:<x>`
         never names what `upstream-id:<x>` names.
       - A name another tenant's live upstream holds *(coordinator, review)*: the upstream add's `409`
         says "an upstream of the name exists on the server: names are unique across tenants"
         (`store.ErrUpstreamName`), and the bootstrap's plan refuses its upstream with that text
         (`ResolveSource`), nothing written.
       - A removed source brings no new release *(coordinator, review; the owner's "no new
         versions")*: a placement by hand of a removed source's build is `400` ("… was removed: it
         brings no new release"), but for the channel's tenant's own removed upstream (its leftovers,
         phase 4d), checked in `Place` and again under the channel's lock in the insert (`leftover`);
         a rule's or a follow's placement of one is never made (phase 4d, unchanged).
       - A deleted tenant's source *(coordinator, review; the owner's: a deleted organisation's
         versions stay)*: `StartDeletion` drops the other tenants' follows of it and their decisions
         (`dropFollows`, after its sources are marked, as an upstream's removal does); its licence
         keys keep counting wherever a reading tenant still releases its build (`sourceCounts`: a
         tenant's key rows count whatever its state, a removed upstream's for nothing; the snapshot's
         `BuildKids` too), so a paid extension keeps working there; a licence import into its entry is
         taken where the importing tenant still releases a build of it (`ReleasesEntry`, the
         condition its keys count under: a renewal), and is `400` "is removed" elsewhere
         *(coordinator, review)*.
       - A take-back's and a lift's events told in the source's tenant count its own channels
         holding the version (`channels`); the server's copy keeps the total *(coordinator, review)*.
       - An entry's metadata or icon write marks the name in every signed channel of the type, of any
         tenant, whose rule of the name or release of the name from it names the source
         (`TouchInfoName(type, source, name)`, the channels read first, then updated one by one in id
         order; no follow clause: the post-PR review below) *(coordinator, review)*.
       - `placed_by` is masked as `created_by` is (`provenanceView`) *(coordinator, review)*.
       - `?source=` on the catalogue may repeat, and a source a form resolves is matched by its stored
         form (`upstream-id:<id>` of a live upstream finds it); one no form resolves
         (`upstream:(removed)`) by the label answers give it, every source then read. `catalogue list
         -source` too *(coordinator, review)*.
       - A purge held only by another tenant's release is `409` "a release holds the build, in another
         tenant's channel: take the version back, after which a server administrator drops its
         releases"; the tenant's own release's "… yank and purge its releases first"
         (`store.ErrReleased`: "a release holds the build") *(coordinator, review)*.
       - The console's home and decision queue read the catalogue of the tenant's own sources and
         those its channels rule or follow, until 5c *(coordinator, review)*: above.
       - `TenantLicenseKeys` of every entry reads the entries the tenant has to do with: its own
         sources, the entries its licences name and the sources its channels take (rules, follows,
         releases), read first, then the keys by those sources (500 a statement) *(coordinator,
         review)*; below.
       - A licence import naming another tenant's upstream's entry is `400` ("?source= … is another
         tenant's upstream: …"), the interim *(coordinator, review)*.
       - A channel's sources view reads the versions of the removed source a rule replaced too
         (`replaced[n]` among the rules' sources), so it orders them as they arrived *(coordinator,
         review)*.
       - A deleted tenant's source is `tenant:(removed)` in a list (`SourceLabelsOf` labels live
         sources) and `tenant:<name>` in a one-source answer and an event (`SourceLabel`): both forms
         are accepted until 5c settles one *(coordinator, review)*.
       - Kept *(coordinator, review)*: provenance hidden for the tenant's own upstreams too;
         `upstream-id:<id>` the one id form; one new command only.
       - **Tests**: the store's `TestReapTenant` (another tenant's follow and decision of the deleting
         tenant's source gone, its own kept), `TestLiveKeysPerEntry` (another tenant releasing the
         tenant's build: its keys live there, in `TenantLicenseKeys` and `BuildKids`, before and after
         the deletion starts; a tenant taking nothing lists no upstream's key), `TestInfoVersion`
         (another tenant's channel following the source marked, one taking nothing not); the release's
         `TestFollowAnotherTenant` (the take-back's and the lift's channels per tenant and at the
         server, a purge beta's release holds and one acme's staging holds, a follow of a removed
         upstream by id `400` "was removed" and of a deleted tenant by name `400` "is no source" from
         either tenant, a hand placement of a deleted tenant's build "is no source", of acme's removed
         upstream by beta `400` as another tenant's upstream and by acme placed, the catalogue by `upstream-id:<id>` of a live upstream and by two sources) and
         `TestReplacedArrivalOrder`; the API's `TestCatalogueSources` (the list's build filter and
         `own` per reader; a build carrying an actor, a publisher key, a credential and an upstream
         URL: stripped to `placed` and `placed_by` for another tenant in the list, a release, a
         placement's answer and an index row, all of it for the own tenant, `placed_by` masked as
         `created_by`), `TestLicenseRoutes` (another tenant's upstream entry `400`),
         `TestLicenseDeletedTenantEntry` (a deleted tenant's entry: imported where the tenant releases
         its build, `400` "is removed" elsewhere),
         `TestPullThroughOffers` (another tenant's name `409` with the text, the tenant's own too, an
         id-shaped name `400`), `TestPurgeRoutes`; the bootstrap's `TestBootstrapUpstreamNameTaken`;
         the CLI's `catalogue sources`; the console's `home.test.tsx` (`homeSources` and the read),
         `catalogue-meta.test.tsx` (`anotherTenant`, `foreignUpstream`), `surfaces.test.tsx` (another
         tenant's upstream offered nowhere); the DuckDB end to end `TestFollowAnotherTenant` (beta's
         prod follows `tenant:acme`, the pass places `kista_demo` an acme key published, DuckDB at the
         pin installs and loads it from beta's prod with beta's token, and the licence beta imported
         into acme's entry is served: `valid`, its plan and holder). Mutation-checked (SQLite): 21 of
         22 changes undone fail an assertion; the one that does not is the insert's own removed-source
         check, a race guard behind the pass's look, which checks first.
       - **Performance** of `TenantLicenseKeys` of every entry, through the store's call on PostgreSQL
         with JIT on (the probe above, one tenant with 4 sources of its own, licences and rules):
         one statement with the sources as a subquery planned at a cost above `jit_above_cost`, 33 ms
         a call, 29 ms of it JIT compilation; with the sources read first and named by value, 5.2 ms
         (median of 7), the per-source call 2 ms.
     - **The post-PR review** (no blocker; applied 2026-12-10, each *(coordinator, review)*):
       - A tenant's deletion tells: `StartDeletion` reads the other tenants' channels that follow its
         source and those whose rules name it before `dropFollows`, writes `follow.clear` in each
         follower's tenant ("its tenant was deleted", the source `tenant:<name>`), and bumps those
         channels' `release_version` in id order, so `Snapshot.Gone` refreshes, as an upstream's
         removal does.
       - The renewal path is one rule: an import, `…/public` and `…/private` (`importable`, under the
         licence lock) and `GET …/license-keys?source=` take a deleted tenant's entry where the tenant
         releases a build of the name (`ReleasesEntry`, the name optional for the keys' read);
         otherwise `400` "is removed". `recheck` goes.
       - Tenant names: `ResolveSource` resolves no deleted tenant, which answers every tenant's
         route as an unknown name ("is no source"); `ResolveAnySource` resolves it, for the server's
         routes (`ServerSource`) and the licence entry of a tenant that releases a build of it or holds
         a licence of it (`hasToDo`). A tenant's name stays readable by typing it (the owner accepted
         following a tenant not listed by name); its deletion history does not.
       - `TouchInfoName` takes no follow clause (an index serves `snap.Serving`: a follow serves a
         name through its rule) and bumps one channel per statement in id order, as
         `bumpBuildChannels` does, so the rows lock in one order on every engine.
       - `Place`'s pre-check reads the source with the unlocked `Store.LiveSource` and runs `leftover`
         (now a pure check of the source's owner) only when it is not live; no write transaction for
         a read. Errors under the channel's lock name the source by `SourceLabel` (the insert's
         interim and leftover checks, the store's `InsertRelease` guard), never the stored form.
         `leftover`'s refusal of another tenant's removed upstream becomes reachable in 5b-6: until
         then the interim refuses it first ("… is another tenant's upstream"), and a deleted tenant
         is no source.
       - An empty `?source=` value on the catalogue names no source: every entry.
       - Console: `useOwnSources` goes (it fell back to the tenant's own source alone); the matrix
         and the entry page read `reads.own` from the home (`lib/sources.ts`'s `Owns`: unknown while
         read or failed, the gated actions hidden and the home's failure shown; `null` for a caller
         who reads no home, the API deciding), `mayTake` gating Place, + Rule, the rule sources and
         the licence panel.
       - Tests: `TestReapTenant` (the follower's `follow.clear` with its reason, a third tenant's
         ruled channel bumped and told nothing), `TestLicenseDeletedTenantEntry` (the keys' read and
         `…/public` of the renewal; another tenant's answers byte for byte as an unknown name; once
         nothing is released, the import, the keys' read and `…/private` `400` "is removed"),
         `TestInfoVersion` (another tenant's channels by a manual rule alone and by a release alone,
         each marked), `TestCatalogueSources` (a source holding tombstones only is not listed),
         `TestFollowAnotherTenant` (a deleted tenant "is no source", another tenant's removed upstream
         refused with its text, an empty `?source=`), the console's `home.test.tsx` (the sources'
         read failing: no Edit, Place or licence, the failure shown) and `mayTake`. Mutation-checked:
         each of the review's mutations (the rule and the release clauses, the tombstones'
         `purged_at`, `dropFollows`, `sourceCounts`, `importable`) and the new ones (the event, each
         bump, the deleted-tenant filter, `hasToDo`, the keys' and the visibility's renewal check,
         the empty value) fail an assertion.
6. **5b-6, upstreams and bundles at the server** (migration `0075_server_upstreams`, precheck with
   `bundle_imports` and `bundle_uploads`; about 1,800 written, 1,400 removed, the moved tests mostly
   edits).
   - Schema: `upstreams` without `tenant_id` (its name unique), its children unchanged;
     `bundle_imports` and `bundle_uploads` without `tenant_id`; `sources` without `tenant_id` and
     `ix_sources_tenant`; `upstream_revocations` and `license_syncs` without `tenant_id` (6b drops
     them).
   - Writes: a tenant writes its own source only; an upstream's intake names no tenant
     (`FindOrInsertBuild`, `Ingest`); `sourcesOf` goes.
   - 5b-3's interims end *(coordinator, review of 5b-3)*: the relay's, a bundle's and `deadKey`'s key
     check (a server row's live keys, read in the upstream's tenant until then) move to a server-wide
     key read (an upstream's build in the catalogue, not taken back); a tenant's licence candidates
     take every server row (`candidates` loses `sourcesOf`); a server row's events are told in every
     tenant whose channels serve its entry.
   - **The upstream service** is a server administrator's (`authz.Server`): `/api/v1/upstreams…`
     replaces every `tenants/{t}/upstreams…` route (`404` there), and `PUT
     /api/v1/catalogue/{source}/extensions/{ext}/meta` writes an upstream's metadata. No server-wide
     lock *(coordinator, review)*: the upstream's own lock `kista/upstream/<id>` (5b-1's) replaces
     the tenant's upstream lock, taken by that upstream's changes (its visibility and the rest) and by
     the inserts of its builds into channels (sorted, before channel locks); an operation over every
     upstream takes them one by one. A run's actor is
     `system:upstream:<name>`; its events, a bundle's and the relay's are the server's; a change
     bumps every channel that takes the upstream.
   - **Arrivals** (P22, *(coordinator, review)*): an upstream's are placed at once only in the
     passthrough channels following it and, for a lazy fetch, the asking channel; every other channel
     by the pass, which skips suspended and deleting tenants; a publication in its tenant's channels
     only (`placed` lists those), the others by the pass (4c's).
   - **Admission** is the asking tenant's: the lazy gate is keyed `ask <asking tenant> <host>`;
     `u.TenantID != m.TenantID` and the tenant in `channelTakes`' `LiveSource` go. Caps:
     `limits.ceilings.upstreams` counts the server's upstreams, `upstream_cells` stays per upstream,
     `tenant_cells` and `MatrixOver`'s tenant groups go (P23).
   - **Passthrough** (P25, *(coordinator, review)*): a server administrator's change that leaves a
     followed `duckdb-core` upstream unfit (private, lazy, removed) proceeds; the follows stay, and
     while `PassthroughUpstream` fails for it the channel serves nothing and each tenant gets an event;
     the channel recovers by itself once the upstream fits again (Design, "A tenant").
   - Credentials: `credentials[].tenants` goes (a file setting it is refused), and the interim rule
     with it.
   - **Bundles**: uploads and imports are the server's (`/api/v1/bundle-uploads…`,
     `/api/v1/bundle-imports…`; `bundle import|list|show|reset|plan` without a tenant); an import's
     targets are the server's bundle-mode upstreams; a plan's `tenant` is empty or omitted and the
     manifest's informs only (`Validate` adjusted; `ErrBundleTenant` and `AnyTenant` go)
     *(coordinator, review)*; `bundle_keys` and `bundle_sources` lose `tenants`; an
     export reads the server's upstreams and the channels its plan's prefixes name
     (`<public_url>/<tenant>/<channel>`), with no tenant argument (P26).
   - Deleting a tenant marks its own source removed, nothing else; the reaper's upstream, bundle and
     upstream-metadata steps go.
   - The bootstrap's tenant `upstreams` stay sugar until 5c: a server upstream (made when none of its
     name exists; one with another spec is refused at plan time) and its follow in `channel:` (P27);
     `credential` names a server credential.
   - Console: Upstreams (list, page, New upstream) and Bundle uploads move to the server area, the
     tenant's Upstreams tab goes, and the upstream page's followers list goes until 5c (P28). CLI:
     `upstream …` without a tenant (the tenant's form exits `2`, naming it); `catalogue add` keeps
     its tenant (the tenant's own source). Also `Licenses.tsx`'s `LicenseView` Source fact (its link to
     the tenant's upstream page) and `Relays` (the tenant's relaying upstreams and their sync), and
     `web/console/e2e/run.sh:156` *(coordinator, review; symbols for the line numbers: post-PR review of
     5b-3)*.
   - Docs: `upstreams.md`, `catalogue.md`, `concepts.md`, `tenants-and-channels.md`,
     `configuration.md`, `access.md`, `security.md`, `api.md`, `commands.md`, `console.md`,
     `deployment/air-gapped.md` (its `ci=` blocks, which `deploy/air-gapped/test.sh` runs),
     `backup-restore.md`, `getting-started.md:218`, `duckdb.md:330`, `storage.md:458`,
     `deployment/kubernetes.md:579` *(coordinator, review)*.
   - Tests: `TestMigrationServerUpstreams`; `TestUpstreamServerWide` (two tenants follow one
     upstream: one fetch, one build, placed in both, events in each, lazy asks admitted and gated per
     asking tenant); upstream names server-wide; the passthrough's follow cleared. Moved: the
     `internal/upstream` tests (31 files; 174 calls `Add(…, "acme", …)`) onto a server upstream and a
     follow, through their helpers (`newEnv`, `addUp`, `bundleUpstream`, `upstreamOf`,
     `landUpstream`); the API's upstream, upload and manage tests; the CLI's admin, bundle and skew
     tests; the bootstrap's; `TestAdmitPerTenant` (the asking tenant); e2e `upstream`, `lazy`,
     `bundle`, `catalogue`, `follow`, `byhost`, `relay`, `revocations`, `names_test.go:40`,
     `licensebundle_test.go:68-94`; the console's unit tests and `bundles.spec.ts`,
     `catalogue.spec.ts`, `surfaces.spec.ts`.
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*; about
     2,220 lines of Go and SQL written and 2,010 removed, 3,630 and 1,950 in tests, 360 and 370 in the
     console, 700 and 540 in the docs, the review's decisions included; merged with 5b-5's post-PR
     review, below):
     - **Migration `0075_server_upstreams`** (three dialects, `min_reader` 75, `liftClean(75)`, which
       lists a bundle's upload and a bundle's import from 75 on): `upstreams.tenant_id` goes and an
       upstream's name is unique (`ux_upstreams_name`; a removed upstream's row is deleted, its
       source's row kept, so the index never meets a tombstone); `bundle_imports.tenant_id`
       (re-indexed `ix_bundle_imports_started`), `bundle_uploads.tenant_id` (`ix_bundle_uploads_state`
       on `state`), `license_syncs.tenant_id` and `sources.tenant_id` with `ix_sources_tenant` go.
       SQLite drops no column under a foreign key or a unique constraint, so the four tables, empty by
       the precheck, are made again there; PostgreSQL drops the columns; SQL Server drops the
       generated foreign keys to `tenants` and the generated unique key of `upstreams` by name from
       `sys.foreign_keys` and `sys.key_constraints`, listed once in a table variable, counted, and
       joined by `STRING_AGG` (five, else the migration throws; no variable assigned across rows)
       *(coordinator, review)*, then the columns. `upstream_revocations` was dropped in 5b-1 already.
       `TestMigrationServerUpstreams` (three dialects: a level-74 store holding an upstream, a
       bundle's upload or a bundle's import refused, `ErrNotClean`, nothing applied; a fresh one
       migrated, the tenants' sources kept, the five columns gone, a second upstream of a name
       refused, the children still cascading, `min_reader` 75). `TestMigrationUpstreamNamesServerWide`
       stops at 74.
     - **A source's tenant** (`store.SourceTenant`): a tenant's own source is its tenant, by its id;
       an upstream's is no tenant's. `sourcesOf`, `ForeignUpstream` and `SourceOwner` go;
       `SourceLive`, `SourceTenantOf` and `ServerSource` answer by `SourceTenant`. A tenant writes its
       own source only: `FindOrInsertBuild` with a tenant refuses another source (an upstream's intake
       passes none: `Ingest` takes no tenant), `PutEntryMeta` and `PurgeBuild` with a tenant its own
       source only (the server, `""`, any), `SourceUsage` takes the source alone. Deleting a tenant
       marks its own source removed, nothing else; the reaper's upstream, bundle, `license_syncs` and
       upstream-metadata steps go, those tables joining `GlobalTables`; a deletion record's run leases
       are its channels' re-signers'.
     - **The upstream service** is a server administrator's (`authz.Server`): `List`, `Get`, `Add`,
       `Remove`, `Set`, `SetCredential`, `SetFetchMode`, `SetDuckDBVersions`, the allowlist,
       platforms, keys, `Sync` and `Cells` take no tenant; `Read`, `ReadAll` (spec 0040's auditors)
       and `Spec.FollowIn` go. Routes `/api/v1/upstreams…` (every one the tenant's had, the relay's
       `…/{name}/licenses[/sync]` included), `serverAdmin`; `tenants/{t}/upstreams…` `404`. **Locks**:
       a change reads the upstream's id, takes `kista/upstream/<id>` (and the credential rows' lock
       after it when a row is named), and reads the upstream again by name under it (another of the
       name, removed and added again meanwhile, is `409`); an add takes the add-only lock
       `kista/upstreams-add` (`store.UpstreamsAddLock`) before a credential row's, in `Add` and
       `CheckAddAll` (the bootstrap's apply adds through `Add`), so `limits.ceilings.upstreams`,
       counted in the add's transaction, holds under concurrent adds *(coordinator, review)*. The
       upstream's lock is taken shared (`store.Shared`: `pg_advisory_xact_lock_shared`,
       `sp_getapplock` `Shared`; SQLite's locks are no-ops) by what inserts its builds or reads it to
       follow (an intake, an insert into a channel, sorted, before the channel's:
       `release.upstreamLocks`; a passthrough channel's follow and creation (a signed channel's follow
       takes no upstream lock); a taken-back cell's record) and exclusive by its changes, a take-back,
       a lift, its removal, its metadata and its discovered names *(coordinator, review: one
       upstream's arrival placed into many channels at once)*; a take-back of a tenant's source takes
       the tenant's auth lock (the tenant's upstream lock goes everywhere, a channel's creation
       included). **Events**: `upstream.add|change|remove`, `upstream.run` (actor
       `system:upstream:<name>`, `runActor`), `upstream.rejected`, an upstream build's
       `catalogue.arrival`, `bundle.*` and `license.sync` are the server's; a change bumps every
       channel that takes the upstream, of any tenant, whose tenant is not being deleted (a follow, a
       rule, a release: `Tx.ChannelsTaking`) *(drafting: the snapshots that read the upstream)*.
     - **Arrivals (P22)**: `release.PlaceArrivals(source, names, only)` and `Tx.SourceChannels`: a
       tenant's own source's publication is placed at once in its tenant's channels; an upstream's
       arrival in the passthrough channels that follow it and, for a lazy or pull-through fetch, the
       asking channel; every other channel by the placement pass, which skips suspended and deleting
       tenants. A lazy run places its asked cells in no signed channel; a first install answers `200`
       or `503`, never `404`, while its build is coming or already landed *(coordinator, review)*:
       `Puller.Ask` answers coming on the plain path when the cell's record holds a body (landed,
       unchanged, or failed keeping it: `AskState.BodyHash`) that the asking channel can still take by
       itself (`store.TakesLanded`, plain reads on the serve path: its rule of the name auto, or
       follow under an auto follow, or no rule and an auto follow; the build with no release in the
       channel in any state, not withdrawn, not purged for good, its body not blocked), so a build the
       channel will never place (a yanked release, say) is `404` at once *(coordinator, post-PR
       review)*; the request's offer places it: `fetch` places a cell whose record holds a body from
       the catalogue first, before any network I/O, and a lazy mirror's then fetches nothing (its run
       keeps it current), so an unreachable upstream keeps no tenant from it and no tenant's request
       costs a conditional `GET`; no fetch that cannot start records such a cell `failed` (it keeps
       its body, as a run's failure does) *(coordinator, post-PR review)*; a cell placed so is
       remembered for its asking channel only (`flightKey`), so another tenant's first request is
       offered and placed, not refused for `upstreams.negative_ttl`.
     - **Admission (P23)**: the lazy gate is keyed `ask <asking tenant> <host>`; `u.TenantID !=
       m.TenantID` goes. `limits.ceilings.upstreams` counts the server's upstreams ("the server holds
       at most N upstreams"); `upstream_cells` stays per upstream (`Tx.UpstreamCells`); `tenant_cells`
       goes (a configuration that sets it is refused), with `TenantCells`, a mirror's discovery room
       left by other upstreams and `MatrixOver`'s tenant groups (a DuckDB version's add names the
       upstreams it would take past `upstream_cells`).
     - **Passthrough (P25)**: a server administrator's `Set` private and `SetFetchMode` lazy of an
       upstream a passthrough channel follows proceed; the follow stays; the channel's snapshot serves
       nothing while `store.PassthroughUpstream` fails for its upstream (`Snapshots.passthroughFits`),
       and serves again once it fits; each such channel's tenant (not being deleted) gets
       `follow.unfit` (`source`, `reason`) and `follow.fit` when the change flips it (`renew`). A
       removal still drops every follow of the upstream, `follow.clear` in each tenant (the Design's
       "rules and follows of it go"; a removed upstream never fits again) *(drafting)*. A tenant-side
       follow of an unfit upstream is still refused (`followPassthrough`, `CreatePassthrough`).
       Nothing is placed into a passthrough channel while its upstream does not fit it *(coordinator,
       review)*: `insert` checks it under the shared upstream lock (`errUnfit`), and `PlaceArrivals`,
       `PlaceFollow` and `placeRule` skip the channel, the pass recording no look; fit again, `renew`
       makes the channel's follow and rules looked at afresh (`Tx.LookAgain`), and the pass places
       what arrived meanwhile with the upstream's visibility then.
     - **Credentials**: `credentials[].tenants` goes (a file that sets it is refused), with
       `Registry.For`'s tenant, the resolver's and `MayPublish`'s, the interim rule `mayName` and
       `upstream add`'s credential-row request check; `bundle_keys[].tenants` and
       `bundle_sources[].tenants` go too (`Config.BundleKeys`, `BundleSources.AllowPublic(prefix)`). A
       row's change is a server event only; `used_by` names upstreams (`[{upstream}]`); a start's
       warning lists bare upstream names.
     - **Licences** (5b-3's interims end): a server row's keys are read server-wide
       (`Tx.ServerLicenseKeys`, `SuppliedBy`: its upstream's builds in the catalogue, not taken back,
       not tombstones; a tenant's block is its own), in the relay, a bundle and `deadKey`; a tenant's
       candidates take every server row (`candidates` loses `sourcesOf`); a server row's
       `license.remove` and `license.change` are told at the server and in every tenant whose channels
       serve the entry (`Tx.TenantsServing`: a follow of the source, a rule of the name naming it, a
       release of it; a tenant being deleted left out); a tenant's write of a server row is `403`
       whatever the entry (`serverRow` asks no owner: every tenant lists every server row);
       `Exportable` with no tenant is the server's view (server rows, counted server-wide); the
       relay's `Sync`/`LastSync` are a server administrator's; the server rows' answers lose
       `upstream_tenant`.
     - **5b-5's interims end**: `takesSource`, the store's `ForeignUpstream` check in `InsertRelease`,
       the licence import's `400` and `CreatePassthrough`'s "another tenant's" answer go: any tenant's
       channel follows, rules, places and licenses any upstream. A placement by hand of a removed
       source's build is refused for every tenant (`leftover`: a removed upstream is no tenant's)
       *(owner: "no new ones")*. The sources list names the sources with builds, the caller's own
       tenant and every live server upstream, `own` true on the tenant's own source only *(owner,
       2026-12-10)*. A tenant's principal writes an upstream's entry's metadata nowhere (`403`
       `forbidden`, "an upstream, the server's"); `GET` and `PUT
       /api/v1/catalogue/{source}/extensions/{ext}/meta` are a server administrator's, any source's
       entry, a deleted tenant's too (`ResolveAnySource`), and `kista admin catalogue meta <source>
       <name>` without a tenant takes that route *(coordinator, review)*; a server administrator's (or
       the operating system's) write on a tenant's route of a source not the tenant's own stays the
       server's write, as a document's is (5b-2) *(coordinator, review)*; under the source's lock,
       told at the server and, for a tenant's source, in its tenant while it is writable.
     - **The intake consults no tenant's block** (Design, Sources): `Ingest` loses the tenant's block
       check, so no intake records a cell `blocked` any more; the outcome stays in the cells filter's
       list *(drafting: 5c's console and API rework drops it)*; a block acts at placement and serving.
     - **Bundles (P26)**: uploads and imports are the server's (`/api/v1/bundle-uploads…`,
       `/api/v1/bundle-imports…`, `serverAdmin`; the tenant's routes `404`); `bundles.max_uploads`
       counts the server's uploads not yet imported, and one upload imports at a time on the server
       (`kista/bundle-upload-import`, as one a tenant before) *(coordinator, review: accepted)*; an
       import's targets are the server's active bundle-mode upstreams; a plan names no tenant and the
       manifest's plan tenant informs only (`ImportOptions.AnyTenant`, `UploadOptions.AnyTenant`,
       `ErrBundleTenant` and the refusal go; `bundle.Plan.Validate` takes an empty tenant); an export
       reads the server's upstreams and, for a repository source whose prefix is
       `<public_url>/<tenant>/<channel>` on this server, that tenant's channel; a channel's source
       carries the licences its tenant serves, an upstream's the server rows only (P26) *(coordinator,
       review: accepted)*; an export no longer refuses a body some tenant blocked. `bundle.*` events
       are the server's, their subjects `import:<id>`, `upload:<id>`, `manifest:<id>`.
     - **Bootstrap sugar (P27)**: a section's upstream is a server upstream made when none of its name
       exists, reused when one has exactly the section's spec (`Same`: its keys, platforms and
       allowlist equal, not a part of them *(coordinator, review)*), refused at plan time when its
       spec differs ("an upstream of the name exists on the server"); its follow in the section's
       channel is a plan item of its own, checked as `SetFollow` checks it and made after the
       upstream; an upstream whose DuckDB versions the same section registers is checked without them
       (`CheckSource`, the versions planned), as `CheckAddAll` would refuse versions not registered
       yet; every upstream the section would make, that one included, counts against
       `limits.ceilings.upstreams` at plan time *(coordinator, review)*; `credential` names a file
       entry (checked at load) or a credential row (checked at plan time) *(drafting)*.
     - **CLI**: `kista admin upstream …` and `bundle plan|import|export|list|show|reset` take no
       tenant; the tenant's form (one positional more) and `bundle import -any-tenant` exit `2`,
       naming the form (`tenantForm`); `upstream credentials` lists no file entry's tenants; `bundle
       inspect` names a plan's tenant only when it has one. A start's egress warning counts no tenant
       for an upstream's host.
     - **Console (P28)**: the server area gains **Upstreams** (`upstreams`, `upstreams/:name`;
       `Upstreams.tsx` on its own `UpstreamsAreaProvider` and `/upstreams…`) and **Bundle uploads**
       (`BundleUploads.tsx` takes a client: `/bundle-uploads`, `/bundle-imports/{id}`;
       `lib/upload.ts`'s resume key is the server's, `any_tenant` gone); the tenant's Upstreams tab,
       the upstream page's followers (`followersOf`, "Followed by") and its embedded uploads go (5c);
       the upstream page carries the **Licence relay** card (`…/licenses`, **Sync licences**) for a
       repository with a credential not in bundle mode (`relays()`), and the tenant's **Relay from
       upstreams** card and `upstream_tenant` go (a server row's source names its upstream, no link);
       credentials' `used_by` is `[{upstream}]` and the file entries' tenants go (`ServerLists.tsx`);
       `foreignUpstream` and `mayTake` go (the home's `reads.own`, `Owns`, from 5b-5's post-PR review,
       gates Edit and Purge only), so Rule, Place…, the licence panel, the rules' sources, **Follow a
       source** and a passthrough channel's upstream choice offer every live (fitting) upstream; the
       confirmations say what a passthrough channel following an upstream does when it is made lazy or
       private (serves nothing until it fits, its tenant told) or removed. `e2e/run.sh`'s credential
       names no tenants.
     - **Docs**: `upstreams.md`, `api.md`, `administration/commands.md`, `configuration.md`,
       `licensing.md` (an upstream source's export carries the server rows only), `console.md`,
       `security.md`, `observability.md` (`follow.unfit`, `follow.fit`), `catalogue.md`, `access.md`,
       `concepts.md`, `administration/tenants-and-channels.md`, `administration/index.md`,
       `administration/backup-restore.md`, `deployment/air-gapped.md` (its `ci=` blocks without a
       tenant), `deployment/kubernetes.md`, `getting-started.md`, `duckdb.md`, `storage.md`,
       `publishing.md`, `index.md` and `administration/upgrading.md` (schema 75: the precheck, the
       configuration keys refused, the routes and commands moved, what changes).
     - **Tests**: the store's `TestMigrationServerUpstreams` (above) and its tests of a source's
       tenant (`FindOrInsertBuild` by `SourceTenant`, every server row a candidate, `SuppliedBy` and
       `TenantLicenseKeys` server-wide); the release's `TestPassthroughUnfit` (P25: the snapshot
       serves nothing while unfit, again once fit) and `TestEntryMetaAccess` (the server's route, a
       server administrator on a tenant's); `internal/upstream`'s 31 files moved through `en.add`,
       `en.addIn`, `en.addTo`, `en.tenant`, `en.sync` (the run, then a placement pass) and
       `en.syncAlone`, with `TestUpstreamServerWide` (two tenants following one upstream: one fetch,
       one build, placed in both by the pass, the run and the arrival at the server; lazy asks gated
       per asking tenant and placed in the asking channel), `TestAdmitPerTenant` over one upstream
       asked by two tenants, P25 in `TestCreatePassthrough`, `TestPassthrough` and `TestFetchModes`,
       and `TestCredentialRowServerOnly`; the API's (`/api/v1/upstreams…` and the bundle routes, the
       tenant's `404`; the server's metadata route; `TestPassthroughRoute`'s `follow.unfit` and
       `follow.fit`; `TestServerLicenceRoutes`' events in the serving tenant; `TestWireFixtures`' plan
       `.tenant` and manifest `.plan.tenant` listed as removed members); the CLI's
       `TestTenantFormRemoved`; the bootstrap's `TestBootstrapUpstreamsShared`; the app's egress
       warning; e2e `upstream`, `lazy`, `bundle`, `catalogue`, `follow`, `relay`, `names` and
       `licensebundle` (helpers `addUpstream`, `place`, `syncUpstream`); the console's unit tests and
       the Playwright specs `bundles`, `distribution`, `surfaces`, `k4` and `licenses`.
     - **Interims closed**: every "until 5b-6" of 5b-1 (a tenant's upstream purge, a second upstream
       of a taken-back repository), 5b-2 (another tenant's upstream's documents), 5b-3 (the relay's
       tenant, `license.sync`'s tenant, the candidates), 5b-4 (`tenants`, P20), 5b-5 (the `400`s,
       `sourcesOf` writes) ends here, in the code, the docs, this spec's Security and the earlier
       specs' notes. The merge of 5b-5's post-PR review keeps its deletion (followers told,
       `follow.clear`; a deleted tenant's name "is no source" but on the licence routes of a tenant
       that has to do with it) and ends its leftover rule: no tenant places a removed upstream's
       leftover, its own or another's.
     - **The review's decisions** *(coordinator, review of 5b-6, 2026-12-10: three reviews, no
       blocker; applied, each marked above where it changed what is built)*:
       - **The fan-out** *(coordinator, review)*: the upstream's lock shared for its inserts (above);
         `Placer.Once` looks at `catalogue.placement_workers` channels at once (default 4, `1..256`, a
         setting: `release.DefaultPlacementWorkers`), each under its own placement lease; an arrival
         kicks the pass with its source (`Service.SetKick`, `Placer.Kick`: `PlaceArrivals` calls it
         once it placed where it places at once; kicks while one waits are one pass), which then looks
         at that source's follows and rules only, at once rather than at its minute *(coordinator,
         post-PR review)*; `DueFollows` and `DueRules` look at a follow or a rule again only for
         builds since its last look that the channel serves (a DuckDB version of the channel's, or a C
         API one of them accepts) and has no release of, so a pass with nothing new, or after an
         arrival for a DuckDB version no channel serves, is cheap (the look still records its start
         less `placeSkew`, which a late commit needs); `PlaceFollow` checks a passthrough channel's
         fit before its look reads anything. Measured on PostgreSQL (a local container): 300 tenants,
         a signed channel each following one repository upstream of 10 names (301 channels, 3,010
         releases): a new version of every name is in every channel 28 s after the run (0.25 s) with 4
         workers, 89 s with 1, 26 s with 8; an idle pass takes 0.1 s; a sweep 10 s with 4 workers.
         After the post-PR review's changes *(coordinator, post-PR review)*: 35 s with 4 workers, an
         idle pass 0.13 s, an arrival for a DuckDB version no channel serves makes no follow due (its
         passes 0.13 s), a sweep 13 s.
       - **Lazy serving** (P22), **passthrough** (P25), **the add lock** (P23), **the bootstrap**
         (P27), **the metadata route** and **SQL Server's 0075**: above.
       - **`Remove`** *(coordinator, review)*: it marks the source removed first
         (`Tx.RemoveUpstreamSource`), then reads the followers and the channels taking it; its leases'
         rows (`kista/upstream/<id>` and its cells', `kista/licenses/upstream/<id>`) are deleted in
         its transaction, held or not, and a run renews its lease with `RenewLease` (as an import
         does), so a run overlapping the removal ends at its next renewal instead of re-inserting the
         row *(coordinator, post-PR review)*; the reaper's dead branch of `DeleteExpiredLeases` (an
         upstream's cell leases) and `RunLeases`' tenant go. `UpstreamChanged` (renew's snapshots,
         events and `LookAgain`) moves into `internal/release`, which its test reaches.
       - **Tests** *(coordinator, review)*: `TestUpstreamCeilingConcurrent` (eight concurrent adds, a
         ceiling of two, on every engine), `TestSharedLocks` (PostgreSQL and SQL Server: two shared
         holders at once, the exclusive waiting for both), `TestPassLooksAndKick` (no follow due once
         placed, nor for a build of a DuckDB version the channel does not serve; a kicked pass places
         before its hour, its source's only), `TestLazyFirstInstall` (an install retried until served,
         as DuckDB retries: deterministic under `-race`, 20 runs) and `TestLazyTenantsServed` (in
         place of `TestLazyRunLeavesPlacementToPass`: a run-held lease, then a retry served; three
         tenants asking one cell, each served on its retry), `TestLazyAsk` (a recorded body coming
         where the channel can still take it; a release of it there, yanked too, a manual rule or a
         block not), `TestLazyServedWhileUpstreamDown` (the repository closed: two tenants served from
         the catalogue, the cell keeping its body), `TestLazyAskPlacesFromCatalogue` and
         `TestLazyFetchRetired` (the source asked nothing), `TestPassthrough` (a build landed while
         the upstream is private, served once it is public), `TestPassthroughRecovery` (the clock past
         the look's skew: a pass while private records no look; a look the change to private comes
         within places nothing; public again, looked at afresh and served: it kills the post-PR
         review's M1, M3 and M4), `TestRemoveDeletesLeases`, `TestBootstrapUpstreamCeiling` and
         `TestUpstreamDiff` (an equal spec only), the API's server metadata `GET` and a deleted
         tenant's, the CLI's `catalogue meta` without a tenant; and the reviews' probes made tests:
         `TestChannelsTakingServing` (every branch, a deleting tenant),
         `TestArrivalSkipsSuspendedAndDeleting`, `TestPassSkipsSuspended`, `TestUpstreamLocks`,
         `TestPassthroughFollowRefusals` (a repository and a pull-through core upstream refused by
         `SetFollow`), `TestImportPlanTenantInforms`; the relay's `Sync` and `LastSync` refused to a
         tenant's principals, `TestEntryMetaAccess` asserting `authz.ErrDenied`, `serverWideLazy` with
         `TenantPerMinute: 1`, `TestCredentialRowServerOnly` re-reading the upstream, no token in the
         upstream's answers, and `TestEgressHostsAPI`'s count restored. Each kills the reviews' mutant
         of it (M2, M3, M11, M14, M15 and the store branches').
       - **Accepted, no change** *(coordinator, review)*: `leftover` always refuses *(owner: "no new
         ones")*; one bundle upload imports at a time on the server; an export carries an upstream
         source's server rows (P26); server rows come from the relay or a bundle only (P17).

About 7,400 lines written and 5,750 removed: above the Delivery row's, since each service's server
routes land with it (P2).

**What a tenant reads (from 5b-5).**

- Every source, removed ones included, by label and kind (P24; as built, the list names those with a
  build, the caller's own tenant, marked `own`, and every live server upstream *(owner, 2026-12-10;
  the upstreams from 5b-6)*, any other named by typing it);
  every entry's names, summary,
  icon and links, its versions; every build's facts: version, platform, ABI, DuckDB version or C
  API, body hash and length, visibility, arrival, and whether it is taken back.
- Of its own: its channels' rules and follows, delays, placements ("where released"), decisions,
  blocks, licences (its rows, and every server row: listed in every tenant from 5b-6, one it serves
  marked so), its visibility rows, statistics and events.
- Hidden: another tenant's channels, rules, delays, releases and placements, blocks, decisions,
  licences, visibility rows, keys, grants, principals, statistics and events; who posted another
  source's build or metadata (`created_by`, `provenance`, `publisher_key_id`, `set_by`); a
  take-back's `by` (the source's and the server's; its `reason` shows with the mark); an
  upstream's prefix, credential,
  keys, platforms, entries, cells and runs; a document, but by the three rules.
- Who reads stays (the catalogue: the tenant's administrators; metadata and icons: the tenant's
  administrators, any source's, and a publisher key, its own source's); 5c adds spec 0041's channel
  administrators, their channels.

**What 5c then does**: the server's builds route
(`POST /api/v1/catalogue/{source}/extensions/{ext}/builds`; *(owner, 2026-12-10: not built: the
server token publishes on the tenant's route, Plan (phase 5c), P32)*); the CLI for the server's documents, visibility and credentials (the licence rows' landed in 5b-3); the read by
source (`GET /api/v1/stats/downloads?source=`); the catalogue's reads for channel administrators; a
removed source's name in place of `upstream:(removed)` (Q13); the console: the server's credentials
forms (its Upstreams and Bundle uploads moved in 5b-6), take-backs, documents and visibility, the
upstream page's followers, the keys list as
`publishers.tenant_keys` allows, Sources, Pipeline, Licenses and Limits reworked; the docs of these
surfaces; the bootstrap rewritten (server sections for upstreams and credentials; a tenant's rules
and follows with their modes, its keys, a passthrough channel following an upstream made elsewhere),
and Helm, Bicep, the Marketplace form, Terraform, the recipes and every `deploy/` directory once.

**The bootstrap, Helm and the recipes in 5b**: only what keeps them working. The bootstrap refuses
`publish` (5b-1) and `client_key` (5b-4), and keeps a tenant's `upstreams` as sugar (5b-6); the
configuration refuses `credentials[].tenants`, `bundle_keys[].tenants`, `bundle_sources[].tenants`
and `tenant_credentials_public` (5b-4, 5b-6); the three live recipes grant `admin` for publishing
(5b-1). No chart value, template or form names any of these today.

**The developer kit**: nothing changes for `kista_publish.py` at extension-ci-tools `0f64905`: its
routes (the builds route, whoami, the `{source}` metadata route with `tenant:<name>`, the icon) and
answers stay; the build answer's `revoked_at`, which it reads after a `200`, is gone, and a version
taken back is `409`. A follow-up there, not a gate: drop its `revoked_at` branch.

**Enterest's one-step move, from 5b** (adds to "For Enterest"; its repository's, not a design):
`publishers.tenant_keys: false`, and the configuration's removed members gone; each developer
organisation's key registered with the server token (`POST …/tenants/{t}/publisher-keys`), removed
with `take_back_since` (the reason "its publisher key was removed"; a future time `400`);
take-backs at `POST /api/v1/catalogue/{source}/…/take-back` (a second one replacing the reason) and
lifts at `DELETE /api/v1/catalogue/take-backs?source=&type=&name=&version=` in place of
`…/withdraw`, listed at `GET /api/v1/catalogue/take-backs`; no tenant lifts, so an organisation
asks Enterest to lift; catalogue answers without `revoked_at`, `withdrawn_reason` now the
take-back's reason; `403` `forbidden` for a tenant principal's key or upload by hand, and the
tenant's answer's `tenant_keys: false`; a taken-back build purgeable *(coordinator, review of
5b-1)*; reports at `POST
/api/v1/catalogue/{source}/extensions/{ext}/attachments`, visibility at `PUT
/api/v1/tenants/{t}/documents/{source}/extensions/{ext}?type=` (`201` new, `200` there; `DELETE` to
end it), documents with `written_by` and `source` in place of `origin` (`?written_by=` in place of
`?origin=`), `attached_by` only to their writer, none in an index's public view, a tenant's report
`403` `forbidden`, the server's documents' visibility set on `POST
/api/v1/catalogue/{source}/extensions/{ext}/attachments/{id}/readers`; the order: post the report
once the build has landed in the catalogue (`400` before), then `POST …/{id}/readers`, then a row per
entitled customer tenant; `documents.set` and `documents.clear` in the tenant, at the server and in
the developer's tenant *(5b-2)*; no `publish` in grants; licences as today, written per tenant with
the server token on the tenant's route (`POST /api/v1/tenants/{t}/licenses?source=`), each answer
with `level` (`tenant` for these), a tenant's own row winning over the entry's server row while it
counts (within its grace, its key not refused and live); a server
row's changes (`license.remove`, `license.change`) server events, a tenant's write of a server row
`403` `forbidden`, the server rows at `GET /api/v1/licenses` *(5b-3)*; no tenant client keys and no
tenant credentials (`tenants/{t}/client-keys…`, `tenants/{t}/credentials…` and `tenant-credentials`
are `404`): a hosted tenant registers no client key (moot: it adds no upstream); "Connect your own
kista" pastes the public key the own kista's server administrator reads at `GET
/api/v1/credentials/client-key` (its server's one client key, `upstreams.client_key`), and prints the
block (prefix, fingerprint, `token_url`, `client_id`) that administrator writes as a credential row
(`POST /api/v1/credentials`, no `key_id`, an `allow_public`) and names by its bare name in an upstream,
not `tenant:<name>`; `bootstrap.client_key` is moot, none of Enterest's kista configurations naming it
*(5b-4)*;
the event watcher without `client_key.*` (a `kind` filter naming them is `400`; `credential.*` are server
events, with `allow_public` in place of `key` and `fingerprint` *(5b-4)*),
`upstream.*`, `bundle.*` and `license.sync` now server events; a take-back is a
`catalogue.withdrawn` by `system:take-back` in each customer tenant whose channels hold it, at
least once *(coordinator, review)*, and the act's `catalogue.withdrawn` and `catalogue.lift` are
server events too, so a server watcher sees every take-back and lift *(coordinator, review of
5b-1)*; a customer's "add to my organisation" writes its tenant's rule or follow of the developer
organisation's own source (`PUT …/channels/{c}/sources/{name}` with `tenant:<the developer
organisation>`, or `PUT …/channels/{c}/follows/tenant:<the developer organisation>`), which the
placement pass then places into the customer's channel; every tenant reads every source's entries
(`GET …/tenants/{t}/catalogue`, by source and name) and the sources (`GET
…/tenants/{t}/catalogue/sources`: those with a build, their own tenant and, from 5b-6, every live
server upstream); a customer's own licence names the developer organisation's entry
(`?source=tenant:<the developer organisation>`), verified against the keys of the builds its channels
released; an upstream's name is unique on the server (`409`), and the server's routes name an upstream
`upstream:<name>`, a removed one `upstream-id:<id>` (they took `upstream:<id>` before); a release of
another tenant's build shows only `placed_by` and `placed` in its provenance; another tenant's
upstream was refused to a customer's rule or follow (`400`) until 5b-6 *(5b-5)*; a developer
organisation's purge is `409` while a customer's channel holds a release of the build: Enterest takes
the version back, after which a server administrator drops its releases *(5b-5, coordinator,
review)*. For Enterest to decide *(coordinator, review of 5b-5)*: its organisation-wide `admin` and
`promote` grants let an organisation's administrator follow, rule or place any developer
organisation's source in kista directly, around Enterest's flow (a licence gates a paid build only),
so Enterest decides which grants it gives; and until 5b-6 an organisation's administrator with
upstream rights took an upstream's name server-wide (names are unique across tenants). Deleting a
developer organisation's tenant, for its customers *(5b-5, coordinator, post-PR review)*: their
follows of its source are cleared, each told (`follow.clear`, "its tenant was deleted"), their
channels' snapshots read again; their releases of its builds and its licence keys stay, so what they
were served keeps working; a renewal (a licence import, `…/public`, `…/private`) into its entry is
taken only where the customer still releases a build of it, and the organisation's name answers as
an unknown one elsewhere. *(5b-6)*: upstreams and bundles are the server's: every upstream route is
at `/api/v1/upstreams…` with the server token (`tenants/{t}/upstreams…` `404`; `kista admin upstream
…` takes no tenant), an organisation adds no upstream, and any customer tenant follows, rules,
places and licenses any upstream (the `400` goes); an upstream's entry's metadata is written by a
server administrator (`PUT /api/v1/catalogue/{source}/extensions/{ext}/meta`, or a tenant's route as
the server's write); an upstream's run is `system:upstream:<name>`, and `upstream.*`, `bundle.*`
(subjects `import:<id>`, `upload:<id>`, `manifest:<id>`) and `license.sync` are server events; a
customer's watcher may meet `follow.unfit` and `follow.fit` (a passthrough channel's upstream made
unfit by the server, then fit again); bundles at `/api/v1/bundle-uploads…` and
`/api/v1/bundle-imports…` (no `any_tenant`), a plan naming no tenant; the server licence rows reach
every tenant (a tenant lists them, `level` server) and their changes are told in every tenant whose
channels serve the entry; a credential row's `used_by` names upstreams only; kista refuses
`upstreams.credentials[].tenants`, `upstreams.bundle_keys[].tenants`,
`upstreams.bundle_sources[].tenants` and `limits.ceilings.tenant_cells`, so Enterest's kista
configuration (`deploy/kind/kista.yaml`) drops any of them in the one-step pin move. In Enterest's
repository *(coordinator, review of 5b-6)*: `internal/kista/watch.go:186` (`TenantInventory` reads
`tenants/{t}/upstreams`, now `404`, which breaks the tenant watch: read `/api/v1/upstreams` with the
server token, or the catalogue's sources), `e2e/orgplans_test.go:98` and `acts_test.go:265` (an
organisation's upstream on the tenant's route) move to the server's routes.

**Points for the coordinator** *(drafting)*: the simplest choice consistent with the spec, then the
alternative. *(coordinator, review, 2026-12-09)*: the plan's review decided P4 (the bump in the
take-back's transaction, only the other tenants' events resumable),
P7 (a version row and exact rows), P8 (a purge keeps a tombstone), P9 (the backlog), P11 (tenant
administrators only), P19 (refuse to start), P22 (passthrough and asking channels at once), P25
(follows kept) and P26 (an empty plan tenant) as the items above now say; the owner P10.

1. **P1** Six pull requests, the lift last. Alternative: five, 5b-5 inside 5b-6 (one review fewer;
   one pull request of about 2,700 written lines).
2. **P2** A service's server routes land with it (take-back, lift, purge, documents, visibility,
   licence rows, credentials, upstreams, bundles, an upstream's metadata); 5c adds the rest.
   Alternative: every server route in 5c, leaving these reachable by the CLI's OS actor only (no
   route for Enterest's reports, lifts and visibility until 5c).
3. **P3** `builds.withdrawn_at` stays the mark of a take-back row (set with it, cleared by its lift),
   so every `withdrawn_at IS NULL` read stays. Alternative: no mark, every read joining `taken_back`
   on its six members.
4. **P4** `taken_back.fanned_at`, a member the Data model lacks, makes the fan-out resumable.
   Alternative: the fan-out in the take-back's transaction only, as a withdrawal's bump today.
5. **P5** A taken-back build's releases stay, never served or activated; a lift serves them again
   ("placements then return"). Alternative: the take-back yanks them, the lift leaves them yanked
   (and 4b's "yanked is never placed again" keeps the rules from returning them).
6. **P6** *(Owner, 2026-12-09: replaced)* A remote's revocations are neither read nor applied;
   the revocations import goes in 5b-1.
7. **P7** A taken-back version is refused at intake on every platform and body, a later platform's
   build included ("versions are immutable"). Alternative: refused per (platform, body) only.
8. **P8** Taken-back builds are purgeable (their rows survive), still refused under a release or a
   purged slot; the server's purge route in 5b-1, moving 5a's "from 5c". Alternative: the route in
   5c, a deleted tenant's builds unpurgeable until then.
9. **P9** A release never unlands its build; the trim takes upstream sources only (no cell, no delay,
   beyond `keep_landed`, and least recently used first while over `max_bytes`); `max_bytes` stays a
   source's backlog, refusing at intake. Alternative: evicting at intake, or one server-wide total.
10. **P10** `publishers.tenant_keys` off also refuses a tenant principal's upload by hand ("nothing
    reaches the shared catalogue but what the operator's pipeline signs"); its metadata, documents and
    take-backs stay its administrators'. Alternative: off governs the keys only. *(Owner,
    2026-12-09: as chosen; a tenant takes back its own versions in either mode.)*
11. **P11** An upload by hand needs `admin` on the name (the tenant's or the extension's
    administrators). Alternative: the tenant's administrators only.
12. **P12** `publish` is stripped from stored grants, as 0063 stripped `feed`. Alternative:
    `liftClean` refuses a store with a grant naming it (a freshly bootstrapped one too).
13. **P13** Documents keep `supersedes`, the Documents section's "cannot supersede a server-written
    document" (the Data model lists it among the dropped: amended), chained per (source, type, name,
    body, kind, writer); `origin` becomes `written_by`. Alternative: drop it, the newest document of a
    kind per writer being the head.
14. **P14** A tenant's auditors read its own visibility rows. Alternative: server administrators
    only.
15. **P15** The document ceiling counts per writing source; the server's documents are bounded by
    its operator only. Alternative: a server ceiling as well.
16. **P16** A tenant source's events are written twice: in its tenant and at the server.
    Alternative: once in the tenant, the server's read joining every tenant's source events.
17. **P17** Licence rows get an `id` key and two filtered unique indexes; server rows come only from
    the relay and bundles; minimal server routes (list, remove, public or private). Alternative: a
    server administrator imports server rows by hand too.
18. **P18** The migration drops client keys' rows (signer references, nothing lost: the upgrade notes
    name `upstreams.client_key`) but refuses tenant credentials (names cannot be merged).
    Alternative: refuse a store with client keys, a freshly bootstrapped one with `client_key`
    included.
19. **P19** A file entry added after a row of its name wins; the row is listed `shadowed`.
    Alternative: kista refuses to start.
20. **P20** Credentials go before the lift, with one interim rule (a row named only on a server
    administrator's request). Alternative: credentials inside 5b-6.
21. **P21** `tenant_token_max_size|life` become `upstreams.token_max_size|life`; the client key is
    `upstreams.client_key` (names final before v0.2.0). Alternative: keep the names.
22. **P22** An upstream's arrivals are placed at once in every tenant's channels; a publication's in
    its tenant's only (4c). Alternative: other tenants' channels by the pass for both.
23. **P23** `tenant_cells` goes; `limits.ceilings.upstreams` counts the server's upstreams.
    Alternative: a renamed server-wide cells ceiling.
24. **P24** A tenant reads every source with an upstream's kind, fetch mode and visibility (what a
    follow and a passthrough channel depend on), not its entries or cells. Alternative: labels only
    (the console cannot tell a fitting passthrough upstream).
25. **P25** A server administrator's change unfitting a passthrough upstream clears its follows
    (fail closed, then 4c's recovery). Alternative: keep the follow, serving nothing.
26. **P26** A bundle export takes no tenant (the plan's prefixes name the channels); an import
    ignores the manifest's tenant. Alternative: an export per tenant.
27. **P27** The bootstrap's tenant `upstreams` stay sugar until 5c, an existing upstream of the name
    reused only when its spec matches. Alternative: refused from 5b-6 (examples and recipes broken
    until 5c).
28. **P28** The upstream page's followers list goes until 5c. Alternative: a server-wide followers
    read in 5b-6.

**For the owner**: with `publishers.tenant_keys` off (Enterest), is a developer organisation's
administrator refused an upload by hand, its keys being the operator's, while it still writes its
entries' metadata and documents and takes back its versions (P10)? *Answered (owner, 2026-12-09)*:
yes; with the setting off a tenant's administrator does everything with its own source but upload
builds by hand: its metadata, its documents (never `report`, which the server writes), its
take-backs.

### Plan (phase 5c)

*(drafting, 2026-12-10, checked at `1845e6fc`, phase 5b-6's merge; revised the same day after three
reviews and the owner's decisions, marked *(owner, 2026-12-10)* and *(coordinator, review)*.)* Its
points are P29 to P54 at its end, each decided and marked.

**What 5c does.** The surfaces over what 5b moved. No service moves and no migration: the read by
source has its indexes since migration 0045 (`ix_download_counts_source` and
`ix_download_installers_source`, on `(source, day)`), and the bootstrap's record takes a section
without a tenant (`bootstrap.tenant` is `NOT NULL` text: `''` passes). **Spec 0051 is done in the same
pass** *(owner, 2026-12-10)*: its PR 2 (the single-tenant core and the bootstrap's tenant rule) lands
before 5c's bootstrap pull requests, and its recipe and docs pull requests (its PR 3 and PR 6) carry
5c's deploy and the docs' history, so the deploy files and the docs' history and form are each
rewritten in one pass. What is left for 5c, each item where it was left:

- the read by source (Design, "API and what a tenant reads"; "For Enterest", install counts); the
  server's builds route is not built *(owner, 2026-12-10, P32)*: Design, "Sources", is amended;
- the catalogue's reads for a channel's administrators ("What a tenant reads"; spec 0041's row in
  "Changes to earlier specs");
- Q13, with the two forms of a deleted tenant's label 5b-5 accepted "until 5c settles one", and a
  deleted tenant's builds, which a server administrator cannot yet reach by its name (the reviews'
  blocker);
- the CLI for the server's documents, visibility and credentials (5b-2's CLI paragraph);
- the console: the server's credential forms and spec 0049's PR 3 ("In flight"), take-backs (a
  server administrator's lift: 5b-1's console offers none), documents and visibility, the upstream
  page's followers (P28), Sources, Pipeline, Licences and Limits, the home's catalogue read (5b-5's
  `homeSources`), the cells filter's `blocked` (5b-6, *(drafting)*);
- the bootstrap: rules and follows with their modes and a passthrough channel following an upstream
  made elsewhere (4c), the end of a section's `upstreams` sugar (P27), the tenant's keys, server
  sections for upstreams and credentials (the owner's);
- Helm, Bicep, the Marketplace form, Terraform, the recipes and every `deploy/` directory, in spec
  0051's PRs 3 and 6; the docs' history, in its PR 6 *(owner, 2026-12-10)*;
- the docs of these surfaces, and a tenant's final sections, whose ids spec 0047 freezes after 5c.

**Checked done before 5c** (no work in 5c): the keys list as `publishers.tenant_keys` allows (5b-1:
`useTenantKeys` in `web/console/src/lib/context.tsx`, `PublisherKeys.tsx` offering **+ Key** only
where it may); the server's Licences screen (5b-3); Upstreams and Bundle uploads at the server
(5b-6); `Holds.tsx` as the channel's delay, `AddBuild.tsx` into the catalogue and `Promote.tsx` as a
placement from the previous channel (4d); the members "What goes" named in `Sources.tsx`,
`Pipeline.tsx`, `Licenses.tsx` and `Limits.tsx` (no `held`, `skips`, `revoked_at`, expected holder,
licence manager or byte limit is read in `web/console/src`; the licence relay is the server's
upstream page's, until 6b); e2e `distribution.spec.ts`, `pipeline.spec.ts`, `holds_test.go` and
`publish_test.go` on the catalogue (4d to 5b-6); the live recipes' `admin` grants (5b-1) and the
client key's recipe variables (5b-4). No `deploy/` file, docs page or console text defaults to our
own domains, accounts or zones (only `enterest.example`, in `upstreams.md`).

**Every pull request**: no migration; its docs pages, history in `upgrading.md` only (the owner's);
its tests, and the DuckDB cases at the pin where it changes what DuckDB or a mirror sees (5c-5's
`TestUpstreamBootstrap`, 5c-6's credential row); CI's chart, Terraform, Bicep (with arm-ttk), kind,
image smoke and air-gapped jobs green after it; three reviews. No new test waits out a real timeout.
A tenant has channels, rules, follows, licences, grants and keys, never "a catalogue": the pages and
texts say "the catalogue, as the tenant reads it". Sizes are recalibrated to 5b's record, about three
to four times the first estimates *(coordinator, review)*.

1. **5c-1, one label for a source; a deleted tenant's builds; what kista says** (about 1,600 lines
   written, 1,300 removed).
   - **Q13 settled (P30)** *(coordinator, review)*. Every answer and event names a source by the
     form that reaches it: a live upstream `upstream:<name>`, a removed one `upstream-id:<id>`, a
     tenant's source `tenant:<name>`, a deleted tenant's too (a tenant's name is never reused).
     `store.Label` and `sourceLabel` (`internal/store/sources.go:447`, `:484`) lose
     `upstream:(removed)` and `tenant:(removed)`; `SourceLabel` and `ServerLabel` are one
     (`SourceLabel`). `SourceLabelsOf` (`:398`) reads removed rows too (`sources.name` keeps their
     names) and returns `map[string]store.SourceName{Label, Removed}`: a new type, so the compiler
     finds every caller, and every site that read liveness from the map's membership reads `Removed`,
     each mutation-tested: `internal/release/resolve.go:388`, `internal/store/sources.go:111`,
     `internal/release/follows.go:356` and `:449`, `internal/release/sources.go:191`,
     `internal/release/takeback.go:543`, `internal/licenses/licenses.go:150` and `:172`. The
     catalogue's match of a label no form resolves (`internal/release/catalogue.go:50`) goes: every
     label an answer gives resolves. 5b-3's "deliberate exception to Q13" (a tenant's licence
     answers' `upstream-id:<id>`) is the rule.
   - **Events' `source`** is labelled from the resolved source, never the stored or the typed form:
     the install event (`internal/serve/handler.go:597`), `release.place`
     (`internal/release/place.go:174`) and the decisions' (`internal/release/decisions.go:119`). An
     event's label is written when the event is: a later removal does not relabel it
     (`observability.md` says so) *(coordinator, review)*.
   - **A deleted tenant's builds** *(coordinator, review: the reviews' blocker)*. For a server
     administrator, `CatalogueVersions` (`internal/release/catalogue.go:156`), the metadata and
     icon read (`internal/release/meta.go:294`) and the documents' `?source=`
     (`internal/attachment/service.go:183`) resolve with `ResolveAnySource`, so a deleted tenant's
     entry page reads in the server's view of any tenant and its builds are purged from there
     (`DELETE /api/v1/catalogue/builds/{id}`). For a tenant's principals a deleted tenant resolves on
     the catalogue's reads only while the sources list names it (it has a build). This amends 5b-5's
     post-PR rule ("`ResolveSource` resolves no deleted tenant, which answers every tenant's route as
     an unknown name"): the follow, rule and placement routes keep it ("is no source").
   - **What kista says names no history (P31)** *(coordinator, review)*. `serverForms`, `tenantForm`
     and `removedCommand` (`cmd/kista/admin.go:412-523`) go with their call in `dispatch`: a removed
     command or flag is an unknown one (usage, exit `2`). `internal/auth/server.go:111` (a
     `publisher:` principal) names the principal kinds there are; `internal/config/publish.go:37`
     (`publish.providers`) goes, an unknown key refused as any is. `purge_held`'s own refusal goes
     (`internal/api/holds.go:64-72`): the route's generic "the parameter is take_back_since, once"
     answers it. `?origin=` keeps its refusal (`internal/api/attachments.go:265`), worded as what is
     ("`written_by` (`source` or `server`) names a document's writer").
   - **`blocked` leaves the cells** (5b-6's *(drafting)*): `store.CellBlocked`
     (`internal/store/upstreams.go:43`), the outcomes' list (`internal/upstream/upstream.go:840`) and
     the run's `refusal` (`internal/upstream/run.go:623`); `?outcome=blocked` is `400`, naming the
     outcomes.
   - **Routes**: none added or removed. Changed: every `source` of a removed upstream or a deleted
     tenant in the catalogue's entries, rules, follows and a rule's `serving`, releases, decisions,
     blocks' builds, the retention plan, statistics grouped by `source`, documents, take-backs and the
     events; a deleted tenant's entry, metadata and documents read as above; the cells filter.
   - **CLI**: the labels as answers give them; no removed-command hints.
   - **Console**: `removedSource` (`web/console/src/screens/Catalogue.tsx:258`), `Promote.tsx:60-63`,
     `sourceChoices` and the known sources (`Sources.tsx:57`, `:149`), `homeSources`' filter
     (`lib/home.tsx:39`) and `removedEntry` (`Licenses.tsx:122`) read the form (`upstream-id:`) or the
     sources list's `removed`; a removed source is shown as "`<name>` (removed)" by `lib/sources.ts`'
     new `sourceName` (from `GET …/catalogue/sources`; the form itself where the list has none); a
     removed source's entry has a page now, so the Catalogue's "listed without a page" note goes;
     `Upstreams.tsx:98`'s `outcomes` lose `blocked`.
   - **Bootstrap, deploy**: none (no recipe or script names a removed command: checked).
   - **Docs**: `api.md` (a source's forms, in one table), `catalogue.md#the-sources-a-tenant-reads`,
     `upstreams.md` (a removed upstream; take-backs), `licensing.md`, `attachments.md:306-319`,
     `observability.md` (an event's `source`, written when the event is), `publishing.md` (`:761`,
     `publish.providers` an unknown key; an upload with the server token or by `kista admin catalogue
     add` carries no key fingerprint, so a key's `take_back_since` never takes it back: the server
     takes such a version back by name, P32), `security.md:592` and
     `administration/tenants-and-channels.md:186` (a deleted tenant's builds reached and purged by a
     server administrator now; no "come with phase 5c"), `administration/commands.md` (no removed
     commands), `upgrading.md` (the labels; the removed commands named there only).
   - **Tests**: the store's `TestSourceLabels` (three dialects: each form, a removed upstream whose
     name a live one took, a deleted tenant, `Removed`); a mutant per liveness site above; every
     test asserting `(removed)` (`internal/store/sources_test.go`, `takenback_test.go`,
     `internal/attachment/service_test.go`, `internal/api/types_test.go`, `credentials_test.go`,
     `internal/upstream/removedsource_test.go`, and 14 console assertions); the events' labels (an
     install, a placement, a decision); a deleted tenant's entry, metadata, documents and purge
     through a server administrator's view, and a tenant principal's read of a deleted tenant listed
     and not; `TestRemovedCommandValues` and `TestTenantFormRemoved` deleted with the removed hints'
     cases (`cmd/kista/admin_test.go:473`, `:505`, `admin_bundle_test.go:89`, `:124`, `:127`), one
     case that a removed command is a usage error; `internal/config/auth_test.go:134-135`
     (`publish.providers` an unknown key); `internal/store/cells_test.go:25` and the cells filter's
     `400`.
   - **Enterest**: a removed upstream is `upstream-id:<id>` and a deleted organisation's source
     `tenant:<name>` in every answer and event; `?outcome=blocked` is `400`; the removed-command hints
     go (its e2e still runs `release add`, `publisher …` and `tenant distributor-hold`:
     `upgrading.md` maps each). *(coordinator, review)*: `release.place`'s `source` is the resolved
     label, never the typed form (`internal/worker/watch.go:723` compares it), as are `follow.*`'s and
     `source.set`'s; the `install` event's label is moot for its watch (it keys nothing on it); a
     `publisher:` principal is an unknown kind (`400`).
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*, the
     three reviews' decisions *(coordinator, review)*; about 350 lines of Go written and 520 removed,
     650 and 260 in tests, 280 and 110 in the console, 160 and 70 in the docs, the reviews' included:
     under the plan's estimate, the hints' removal the largest part):
     - **One label (P30)**: `store.SourceName{Label, Removed}`; `SourceLabelsOf` reads every row of
       the sources an answer names, removed ones too (`sources.name` keeps a removed upstream's name
       and a tenant's), a removed upstream labelled `upstream-id:<id>`, every other `kind:<name>`, so
       a deleted tenant is `tenant:<name>`; `CatalogueSource.Label()` names a listed source the same
       way (`sourceName`). `store.Label` has one branch: a source with no row (none is stored without
       one) has no label; only the `install` event, labelled from the channel's snapshot, omits
       `source` then (a label read in a transaction that fails fails the act, as any read there)
       *(coordinator, post-PR review: the simpler of the two wordings)*; `store.Removed` counts a
       source the labels do not name as removed (defensive) *(coordinator, review)*. `SourceLabel` is `SourceLabelsOf` of one source, in a transaction or
       not; `ServerLabel` goes. The liveness sites read `store.Removed`: the snapshot's `Gone`
       (`internal/release/resolve.go`), `store.Served`, a follow's look of a removed source and its
       rule of a removed source (`internal/release/follows.go`), the sources view's waits
       (`internal/release/sources.go`), the licences' `labels.upstream`. The take-backs list labels
       its rows with one `SourceLabelsOf` read, and a take-back's and a lift's events use the scope's
       label *(coordinator, review)*; the licences' `deletedTenants` goes and `labels.of` is
       `store.Label`; the attachment service's `labeler` goes (`Labels(ctx, docs)` answers
       `SourceLabelsOf`), and a visibility row's `label` and `named` are one. *As built*: the new
       type makes the compiler find each use of the value, not a membership test (`_, live :=
       labels[src]` compiles with any map), so the five such tests were found by reading every caller
       of `SourceLabelsOf`; each is mutation-tested (below).
     - **Events** name the source resolved, labelled when written, never the stored or the typed
       form: a placement by hand's `release.place` (the resolved source labelled before the insert;
       the pass's were labelled already); `decision.set` with the decision's answer, `follow.set` (a
       signed channel's and a passthrough channel's), `follow.clear` and `source.set`, each labelled
       in its transaction (`tx.SourceLabel`) *(coordinator, review: the reviews' first blocker)*; the
       collector's `attachment.remove`, every source's (it named an upstream by its stored form)
       *(coordinator, review)*; an upstream's removal writes each follower's `follow.clear` with
       `upstream-id:<id>`, the form that reaches it from then on, and `upstream.remove` carries its
       `id` *(coordinator, review)*. The install event takes its label from the channel's snapshot,
       no read on the serve path: `release.Snapshot.Labels` keeps the labels of the selected and the
       replaced sources it reads (every served release's source among them), the resolution carries
       the candidate's, and an install whose source the snapshot has no label of omits `source`
       *(coordinator, review)*. Kept *(drafting)*: a refusal's event (`catalogue.meta` refused,
       `license.refused`) names the source as the request did, resolved or not.
     - **The daily statistics** *(coordinator, review: the reviews' second blocker)*: the install
       event's label split installers from downloads (a download counts under the release's stored
       source) and a label over 64 characters (a 63-character upstream name) failed the whole day on
       PostgreSQL. The pass keys a day's installers by the release's stored source, read by the
       release's id (`ReleaseSources`), as its downloads are; a release purged since, by its purged
       slot (`PurgedReleaseSources`: `purged_slots` keeps its `release_id` and `source`, read by the
       tenant's channel ids, the key's prefix, and the release ids) *(coordinator, post-PR review)*;
       only for a release gone from both is the event's label resolved back (`ResolveAnySource`),
       `""` when the event names none or it resolves to none.
     - **A deleted tenant's builds** *(coordinator, review: one resolution on a tenant's routes)*:
       `store.ResolveListedSource` resolves a deleted tenant's name while a build of it, not purged,
       is in the catalogue (the sources list's condition). On a tenant's routes every caller, a
       server administrator's token too, resolves the catalogue's reads with it: the catalogue's
       `?source=`, `CatalogueVersions`, `metaTarget` (metadata and icon) and the documents'
       `?source=`; only the server's routes use `ResolveAnySource`. The plan's `readSource` (a server
       administrator by `ResolveAnySource` there) went: on those reads the two answered alike. A
       `?source=` that names no source the caller reads matches nothing: the catalogue's answer, and
       now the documents' list, is empty, never a `400` *(coordinator, review: no oracle for the
       lower roles)*. The follow, rule, placement and decision routes keep `ResolveSource` ("is no
       source"), and the licence routes their renewal rule (5b-5's `hasToDo`, by `ResolveAnySource`:
       a tenant holding a licence of a deleted tenant's entry with no build left still names it).
       `Follow()` resolves the source and matches it, so `GET` and `PUT …/follows/upstream-id:<id>`
       of a live upstream answer `200` with its label; the entry's answer (`GET
       …/catalogue/{source}/extensions/{ext}`) names its `source` by its label, whichever form the
       path named *(coordinator, review)*.
     - **What kista says (P31)**: `serverForms`, `tenantForm`, `removedCommand`, `positionals`
       and the value-flag lists go with their call in `dispatch` (each removed form is a usage
       error: `flags` refuses an unknown flag, `dispatch` an unknown command or a positional more);
       `config.Publish.Providers` goes (`publish.providers` an unknown key), and so does
       `config.Licenses.Keys` with its start warning (`licenses.keys` an unknown key)
       *(coordinator, review: kista is unreleased)*; `ParsePrincipalKey`'s `publisher` case goes, an
       unknown kind answered "a principal is <kind>:<issuer>|<value> (subject, role, group or
       client), or issuer:<name>" *(coordinator, review)*; `takeBackSinceParam`'s `purge_held` case
       goes; `?origin=` answers "written_by (source or server) names a document's writer".
     - **`blocked`**: `store.CellBlocked`, the outcomes' list and the run's `refusal` entry go;
       `?outcome=blocked` is `400` naming the outcomes; the console's filter drops it.
     - **Console**: `lib/sources.ts`' `isRemoved` (true for the form `upstream-id:` and for a source
       the sources list says removed, a deleted tenant's `tenant:<name>` among them; undefined while
       the list is unknown, being read or failed; false for a caller who reads no list) and
       `sourceName` ("`<name>` (removed)" from the list, the label where the list names none); the
       home keeps the list it reads (`HomeReads.sources`). `Catalogue.tsx`'s `removedSource` goes:
       every entry has its page and icon, the source shown by `sourceName` in the matrix, the source
       filter, the entry page and the rules' choices; no rule and no **Place…** on a removed source;
       `anotherTenant` is "not the tenant's own" (a removed source's too). While the sources list is
       unknown the entry page offers no **Place…**, no licence panel and no purge of a removed
       source's build, as 5b-5's `Owns` gates Edit and the tenant's purge *(coordinator, review)*, and
       neither Promote nor a rule's source choices (`sourceChoices`, `changeTo`, a follow's known
       sources) offer anything *(coordinator, post-PR review)*.
       **Purge…** is offered on the tenant's own source's builds (its administrators, on the tenant's
       route) and, to a server administrator in the server's view of a tenant, on a removed source's
       (a deleted tenant's, a removed upstream's), through `DELETE /api/v1/catalogue/builds/{id}`;
       its dialog names the CLI for a build another tenant's release holds (`kista admin catalogue
       take-back …`, then `catalogue purge <id> -drop-releases`) *(coordinator, review)*: the
       console's own Take-backs page comes in 5c-8. `Promote.tsx`, `Pipeline.tsx`, `lib/queue.ts`,
       `Sources.tsx` (`sourceChoices`, `changeTo`, the known sources, the sources shown),
       `homeSources` (a removed source a rule names is not read), `Licenses.tsx` (`removedEntry` by
       the form, the Entry fact by `sourceName`) and `SourceLicence` read them.
     - **Docs**: `api.md`'s "A source's forms" (one table: the four sources, their forms, who reaches
       each; an event's `source` written when the event is, omitted without a label), the
       catalogue's, entry's (its members), take-backs', documents' and cells' rows and the publisher
       keys' parameter; `catalogue.md` (a deleted tenant's entries, the sources list's labels);
       `upstreams.md` (a removed upstream's form everywhere; take-back rows; the outcomes without
       `blocked`); `licensing.md` (`licenses.keys` gone); `attachments.md`; `observability.md` (an
       event's `source`, written when the event is; `install` from the snapshot, `upstream-id:<id>`
       while a removed source's releases are served; `source.set`'s `before`, statistics);
       `publishing.md` (a build without a key's fingerprint, P32); `configuration.md`
       (`publish.providers` and `licenses.keys` rows gone); `security.md`,
       `administration/tenants-and-channels.md` (a deleted tenant's builds read and purged);
       `administration/commands.md` (no removed commands); `console.md` (a removed source's entry
       page, the gated actions, the server's **Purge…**); `administration/upgrading.md` (the section
       of 5c-1; the earlier sections' hints made usage errors). The pages carry no phase tags for
       5c-1 *(coordinator, review)*. Specs 0010, 0011, 0019, 0023, 0031, 0033 and 0036 have their
       "Changed by 0053 (phase 5c-1)" lines.
     - **Tests**: the store's `TestSourceLabels` (every engine: each form, a removed upstream whose
       name a live one took, a deleted tenant, `Removed`, in a transaction and not, each label
       resolving back, a source without a row unlabelled and removed, `ResolveListedSource` before
       and after the purge, `ResolveSource` never), `TestChannelSources`, `TestServerSource` and the
       collector's `attachment.remove` by its label; the stats' `TestDailySources` (every engine: an
       upstream's labelled install with a 63-character name and its download one source, grouped
       one row; a release present or purged since counting under its own source when its label names
       another upstream now, a removed upstream's name taken since; a release gone by the event's
       label resolved, `""` unresolved or unnamed); the API's
       `TestDeletedTenantBuilds` (every caller of a tenant's route reads a deleted tenant's entry,
       its exact label, metadata, documents and their bodies and the catalogue by `tenant:<name>`
       while listed; the follow, rule, placement and decision "is no source"; the server's purge;
       then nothing on a tenant's routes, the documents an empty list, the server's routes reading
       them), `TestDeletedTenantAsUnknownName` (the reviews' probe: a deleted tenant with no build,
       or with its builds purged, answers 18 tenant routes byte for byte as an unknown name, to four
       principals), `TestEventSourcesLabelled` (a placement, a decision, a follow set, read and
       cleared, a rule and the entry by `upstream-id:<id>` of a live upstream told and answered
       `upstream:<name>`), `TestCatalogueSources`, `TestCellsOutcomeFilter` (`blocked` `400`),
       `TestKeyRemovalTakesBack` (`purge_held` the generic refusal), `TestReportRoutes` (a `?source=`
       naming none an empty list); the serve's `TestDownloadsAndInstalls`
       (the install's `source` `tenant:acme`, from the snapshot); the upstream's
       `TestReplacedSourceServedOnce`, `TestRemovedSourcePlacesNothing`,
       `TestRemovedFollowTakesNothing` and `TestPassthroughFollow` (the removal's `follow.clear` by
       `upstream-id:<id>`, `upstream.remove`'s `id`); the CLI's `TestRemovedCommandsUsage` (31 old
       forms, the destructive ones among them, each exit `2` naming no history) in place of
       `TestRemovedCommandValues` and `TestTenantFormRemoved`; `TestPublishConfig`, `TestLicenses`
       (`licenses.keys` an unknown key), `TestPublisherPrincipalRefused`; the console's
       `lib.test.ts` (`isRemoved` known, unknown and unread; `sourceName`), `home.test.tsx` (a
       removed upstream's and a deleted tenant's entries named "… (removed)", with pages, no rule;
       no **Place…** and no licence panel while the sources list failed; a tenant administrator's
       purge on the tenant's route), `takeback.test.tsx` (the server's purge of a removed source's
       build on the server's route, the CLI named, none on a live source of another, no **Place…**
       on a removed source), `home.test.tsx`'s server purge of a deleted tenant's build (`tenant:gone`
       removed by the list), `sources.test.ts` and `catalogue.test.ts` (no choice while the list is
       unknown) and the 14 assertions of `upstream:(removed)` moved to the forms.
     - **Mutation-checked** (SQLite; the store, stats, release, upstream, API, licences, attachment
       and serve suites): each liveness site put back to the membership test it replaced, or its
       `store.Removed` dropped, fails an assertion: the snapshot's `Gone`
       (`TestRemovedSourcePlacesNothing`'s miss), `store.Served` (five tests), a follow's rule of a
       removed source (six), a follow's look of a removed source (`TestRemovedFollowTakesNothing`),
       the sources view's waits (`TestRemovedSourcePlacesNothing`), the licences' `upstream` and `of`
       (`TestLicenseSources`, `TestLicenseDeletedTenantEntry`), and `store.Removed` counting a source
       without a row as live (`TestSourceLabels`); so do `SourceLabelsOf` without removed rows or
       without the id form (many), `ResolveListedSource` counting tombstones (`TestSourceLabels`,
       `TestDeletedTenantBuilds`), the take-backs' labels and their events' (`TestTakeBackAccess`,
       `TestTakeBackRoutes`, `TestTakeBack`), each event labelled from the stored or typed form (the
       install without the snapshot's labels, `release.place`, `decision.set` and its answer,
       `follow.set` signed and passthrough, `follow.clear`, `source.set`, the collector's
       `attachment.remove`, the removal's `follow.clear` and `upstream.remove`'s `id`), the daily
       pass keyed by the event's label or not resolving a gone release's (`TestDailySources`),
       `Follow()` matching the typed form, the entry's answer echoing it, and the documents' `?source=`
       answering `400` again. Equivalent, as expected *(coordinator, review)*: resolving the
       catalogue's reads or the documents' `?source=` on a tenant's routes with `ResolveAnySource` in
       place of `ResolveListedSource` (four mutants) answers alike, since a deleted tenant nothing
       lists has no build there to read and the documents a tenant sees need one;
       `TestDeletedTenantAsUnknownName` holds both, byte for byte.
2. **5c-2, the server's reads: downloads by source, an upstream's followers** (about 1,900 written,
   250 removed).
   - **Routes added**:
     - `GET /api/v1/stats/downloads?source=&from=&to=&type=&group=` *(owner, 2026-12-10, P33)*:
       server administrators only, over the API only. `source` in any form (`ResolveAnySource`),
       repeated for several, or omitted for every source, grouped by `source`; `tenant` is a
       dimension (`group`: `day`, `tenant`, `channel` (with its `tenant`), `source`, `extension`,
       `version`, `platform`, `duckdb_version`). Aggregated in SQL by the asked dimensions before the
       row bound: a new `store.SourceDownloads(ctx, q)` groups `download_counts` and
       `download_installers` by their `(source, day)` indexes (installers summed over tenants and
       days, never distinct people); `maxStatsDays` and `maxStatsRows` are the API's bounds on one
       answer, not limits on what is stored *(owner, 2026-12-10)*; a deleting tenant's rows are left
       out; `takesType` takes the route. The tenant's own read is unchanged. Enterest applies its own
       anonymity floor before a developer sees anything *(owner, 2026-12-10)*.
     - `GET /api/v1/upstreams/{name}/followers?cursor=&limit=` (P35) *(coordinator, review)*:
       `serverAdmin`; `{name}` a live upstream's name, or a removed one's `upstream-id:<id>` (its
       rules and releases outlive it; its follows went with it); no `?type=` (`takesType` leaves the
       route out); `{"followers": [{"tenant", "channel", "follow": "auto"|"manual" (omitted without a
       follow), "rules", "releases"}], "next"}` by channel id, the counts of the channel's rules naming
       the upstream and of its releases of it: `Tx.ChannelsTaking`'s three clauses
       (`internal/store/upstreams.go:1155`) with names and counts, a deleting tenant's left out
       (`store.UpstreamFollowers`).
   - **CLI**: `upstream followers <name|upstream-id:<id>>` (`TENANT CHANNEL FOLLOW RULES RELEASES`).
     No statistics command (P33).
   - **Console, bootstrap, deploy**: none (5c-8 reads the followers).
   - **Docs**: `api.md`, `observability.md` (downloads by source; the bounds as the API's),
     `upstreams.md` (who follows an upstream), `administration/commands.md`, `upgrading.md`.
   - **Tests**: the API's `TestDownloadsBySource` (two tenants' downloads of two sources; `source`
     omitted, once and repeated, each form; grouped by `tenant`; more stored rows than `maxStatsRows`
     answered aggregated under it; a tenant's token `404`; the day bound), the store's
     `TestSourceDownloads` (three dialects: the `GROUP BY` per dimension), `TestUpstreamFollowers`
     (each clause, a removed upstream by its id, a deleting tenant, the pages, `?type=` `400`); the
     CLI's `upstream followers`; the audit registry (two reads, read-only).
   - **Enterest**: `internal/worker/counts.go` and `internal/kista/distributorstats.go` are
     rewritten on this read in place of `DistributorDownloads`: days summed to ISO weeks, public as
     `count − authenticated`, its own anonymity floor *(owner, 2026-12-10)*.
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*, the
     three reviews' decisions *(coordinator, review)*; about 520 lines of Go written and 80 removed,
     860 in tests, 110 in the docs, the reviews' included: under the plan's estimate, no console):
     - **Downloads by source (P33)**: `GET /api/v1/stats/downloads`, `serverAdmin` over the API
       only (no command, no console page). It takes `source`, `from`, `to`, `type` and `group`, any
       other parameter `400` (a filter is never ignored) *(coordinator, review)*. `source` resolves by
       `ResolveAnySource`; an empty value is none, as the take-backs list reads it, and the labels are
       deduplicated before they resolve; one no form resolves is `404`, its detail naming it (quoted,
       at most 80 bytes, cut at a rune's start *(coordinator, post-PR review)*) and the forms
       *(coordinator, review)*; repeated sources are summed unless
       `group` holds `source`. Omitted, every source is read and `source` joins `group`; `channel`
       brings `tenant` (the answer's `group` lists both), `version` brings `extension`, as the
       tenant's read; a dimension named twice is read once, in both reads *(coordinator, review)*.
       The answer is the tenant's read's shape, `{from, to, group, rows}`, a row gaining `tenant` (a
       name); `source` a label; `installers` absent by `duckdb_version` *(drafting: the tenant's
       read's members, so one reader parses both)*. `from`, `to` and `type` are read as the tenant's
       (`statsRange`, `statsGroup`: one parser now); `stats/downloads` joins `takesType`, its rows
       those of the type's channels.
     - **No `unknown`** *(coordinator, review)*: the legacy `''` → `unknown` label goes from both
       reads (and from the every-source list): since 4a a clean store holds no count without its
       source.
     - **`too-many-rows`** *(coordinator, review)*: the three statistics reads (a tenant's downloads
       and usage, the server's) answer the row bound with a problem type of their own, `400`
       `too-many-rows`, the detail "more than 100,000 rows: narrow the range" (the server's: "…, the
       sources or the group"), the bound written with thousands separators (`thousands`).
     - **`store.SourceDownloads`**: per chunk of at most `sourceStatsChunk` (`MaxNamesIn`) sources,
       one `GROUP BY` read of `download_counts` (`SUM(count)`, `SUM(CASE WHEN authenticated = ?
       THEN count ELSE 0 END)`) and one of `download_installers` (none by `duckdb_version`), joined to
       `channels` (the type, a channel's name) and `tenants` (`deleting_at IS NULL`, a tenant's
       name), merged in Go by the row's dimensions (a key two chunks bring is summed, saturating at
       `MaxCount`; the sources compacted first, so one named twice across a chunk's end is read once).
       The bound counts the merged rows: the first row past it is `ErrInvalid`. **Every source**: the
       sources' rows (removed ones too; every stored source has one, 5c-1) are named when they fit
       one chunk, so the read takes the `(source, day)` index too; past one chunk, one read without a
       source condition, the planner choosing *(coordinator, review: one statement, not hundreds;
       the first build named them in as many chunks as it took)*, which leaves out a count without
       its source (`d.source <> ''`), as the named read does *(coordinator, post-PR review)*.
     - **The bounds** *(owner, 2026-12-10)*: `maxStatsDays` (366) and `maxStatsRows` (100,000) stay
       constants, the API's bounds on one answer; the rows' bound is read through a handler field
       (`statsRows`) a test lowers (`SetStatsRows`).
     - **EXPLAIN on PostgreSQL 17** (300 tenants with a channel each, 90 days; 4,320,000 count rows
       and 2,160,000 installer rows; 20 upstreams and 10 tenants' own sources, every tenant
       downloading from five upstreams and the ten): one tenant's source over 90 days by `day`,
       `tenant`, `source`, `extension`: a Bitmap Index Scan on `ix_download_counts_source` with the
       source and both days in its condition, 108,000 rows into 54,000 groups, 142 ms; its installers
       on `ix_download_installers_source`, 104 ms; two upstreams over 30 days by `day`, 26 ms. Every
       source over 30 days by `day` and `source`: without a source condition, a parallel sequential
       scan (356 ms; 207 ms for 7 days): no index leads with the day, so its cost follows the table
       (the retention), not the range; named (321 sources), the Bitmap Index Scan again (228 ms; 51 ms
       for 7 days). So every source is named while it fits one chunk (500); past that the read is the
       sequential one, which a server of more than 500 sources accepts *(coordinator, review)*.
       `channels` and `tenants` are hashed (300 rows each).
     - **The channels taking an upstream (P35)**, renamed from "followers" *(coordinator, review:
       the list is of channels, which take an upstream by a follow, a rule or a release)*: `GET
       /api/v1/upstreams/{name}/channels?cursor=&limit=`, `serverAdmin`, `{"channels": [{"tenant",
       "channel", "follow"?, "rules", "releases"}], "next"}`; the cursor the last channel id, `limit`
       the lists' (1..500, 100). `upstream.Service.Channels` resolves `{name}` by `ResolveAnySource`
       (`upstream-id:<id>` as given, any other as `upstream:<name>`), an unresolved one `404` as every
       upstream route's unknown name; `store.UpstreamChannels` is `ChannelsTaking`'s three clauses
       (now one constant, `takingSource`, for both) with the follow's mode and two counts: `rules`,
       the channel's rules naming the source that are its own (`mode <> 'follow'`: not the rules a
       follow wrote) *(coordinator, review)*, and a follow's once the channel no longer follows the
       source (`OR NOT EXISTS` its follow: `RemoveFollow` keeps them, acting as `manual`)
       *(coordinator, post-PR review)*, and `releases`, its release rows of the source in any state
       *(drafting)*; a deleting tenant's channels left out. `takesType` answers `false`
       for the route before the upstream routes' prefix: `?type=` is `400`.
     - **Cursors** *(coordinator, review)*: `page()` refuses a cursor that does not decode to valid
       UTF-8 without NUL, on every paged route, `400` "the cursor is not one this server returned";
       the four cursors that joined their parts with NUL join them with `\n`: an upstream's cells
       (`listCells`), a group's members of several types (`\n` sorts below every character of a name,
       as NUL did), a channel's pins (`store.PinKey`) and its retention plan (`planKey`). A principal's
       value is valid UTF-8 (`cleanValue`, which a grant's principal and a claim's values pass), so the
       principals' list never answers a cursor a request could not send back *(coordinator, post-PR
       review)*.
     - **CLI**: `upstream channels <name|upstream-id:<id>>` (`TENANT CHANNEL FOLLOW RULES RELEASES`,
       `-` for no follow), paged by 500 as `upstream cells`, the first page before the table (an
       unknown upstream exits `1`); the usage lists it.
     - **Docs**: `api.md` (the two routes; a source's forms reaching statistics and the channels; the
       `?type=` list; the bounds; `too-many-rows` in the errors' table; the cursors), `observability.md`
       ("Downloads by source", the tenant's read without `unknown`), `upstreams.md` ("Who takes an
       upstream", the table's row, the removal's pointer), `administration/commands.md`,
       `upgrading.md` (the section of 5c-2: the removed distributor statistics mapped to the read, a
       tenant's statistics and the cursors as they change). Specs 0009, 0010 and 0036 have their
       "Changed by 0053 (phase 5c-2)" lines.
     - **Tests**: the store's `TestSourceDownloads` (every engine: every source by `source`; one
       source by `tenant`; a channel with its tenant; two sources by `day`; `version`, `platform`,
       `duckdb_version` without installers; every type and another type; a source with no rows;
       2,102 sources in chunks (past SQL Server's 2,100 parameters), a key of two chunks summed,
       downloads and installers; chunks of two: a source named twice across a chunk's end read once,
       every source past one chunk read without a source condition; more stored rows than the bound
       answered under it, one more row past it, an unknown dimension and none `ErrInvalid`; a
       deleting tenant and a day out of range left out; a count without its source left out of the
       read of every source, named or not) and `TestUpstreamChannels` (every engine: each clause
       alone and together with the counts, a follow's rules not counted while it follows, counted
       once it is unfollowed and with no follow, a channel
       taking another source or none unlisted, a deleting tenant, pages of three, the pages capped);
       the upstream service's `TestUpstreamReaders` (the channels read by its name and its id: a
       tenant's auditor, administrator and anyone else `ErrDenied`, a server administrator
       `ErrNotFound`) *(coordinator, review)*; the API's `TestDownloadsBySource` (two tenants'
       downloads of two sources and a channel of another package type; `source` omitted, empty, once
       and repeated, each form, the id form's answer byte for byte the name's, a source twice read
       once; by `tenant`, `channel` with its tenant, `version`, `duckdb_version`, a dimension twice;
       the package type's channels only; a range with nothing; the bound at two on five stored rows
       answered, three rows `too-many-rows`, the tenant's read too; a removed upstream by its id, its
       name and three more unresolved forms `404` naming each beside a source that resolves; a
       deleting tenant; the day bounds and the grammar `400`; six parameters it does not take `400`;
       six callers refused; the tenant's read, its group deduplicated), `TestUpstreamChannels` (a
       follow and a placement, a rule, a manual follow, another upstream's follow unlisted; pages of
       one, two and a hundred, each line once, the pages capped; the id form's answer the name's;
       `?type=`, the limits and a bad cursor `400`; four unknown names `404`; five callers refused;
       a deleting tenant; a removed upstream by its id, its follow gone), `TestCursorsHoldNoNUL`
       (three cursors with NUL or invalid UTF-8 `400` on six paged routes; a lazy upstream's eight
       cells by three as at once; a group's members of two types by one), `TestRetentionRoutes`
       (the plan's next page by its cursor), `TestUsageStatistics` (`too-many-rows`),
       `TestTooManyRows` (the separators, the problem), `TestAuditReads` (the two reads `404` to an
       auditor and a tenant administrator), a long label's detail cut at a rune's start; the auth's
       `TestPrincipalValueUTF8` (three principals not UTF-8 refused, a claim's value dropped); the CLI's `upstream channels` in `TestAdminCLI` (the
       table, a rule and a follow, the id form, a removed upstream's rule, the usage errors); the
       audit registry lists `upstream.Service.Channels` as a read *(drafting: the statistics read is
       the store's, as the tenant's, so the registry has one method)*.
     - **Mutation-checked** (SQLite; the store, API, upstream and CLI suites): each fails an
       assertion: the `deleting_at` filter dropped (either read), `channel` without its tenant (store
       or API), `authenticated` summing every count, the chunks' merge overwriting (downloads,
       installers), the bound one row later, the type filter dropped (the store) or the API passing no
       type *(coordinator, review: M7)*, the sources' `IN` matching any, the every-source list of bare
       ids, the chunks dropped (on SQL Server: one query past its parameters), the sources not
       compacted (chunks of two), a repeated `source` read once, the every-source case not grouped by
       `source`, installers answered by `duckdb_version`, `ResolveSource` in place of
       `ResolveAnySource` (a deleting tenant's source `404`), the id form read as a name, `takesType`
       taking the channels' `?type=` or refusing the statistics', each count matching another source,
       a follow's rules counted, the cursor taken inclusively or the next one from the page's first
       channel (pages of two) *(coordinator, review: M8)*, the service's server check dropped (the
       service test) *(coordinator, review: M1)*, `page()` without its UTF-8 check or its NUL check,
       each of the four lists' cursors joined by NUL again (cells, members, pins, the plan), and the
       route admitting any server token for the statistics (a server token that is no administrator's
       reads them); after the post-PR review, a follow's rules never counted once unfollowed, the
       unnamed read with the count without a source, `cleanValue` without its UTF-8 check and the
       detail cut mid-rune. Equivalent, as expected: the channels'
       route admitting any server token (M2), its service refusing such a caller all the same; every
       source named past one chunk, or never named (the same rows: the choice is the read's cost).
     - **Enterest** (its repository's, after this pull request): `internal/worker/counts.go` and
       `internal/kista/distributorstats.go` read `GET /api/v1/stats/downloads?source=tenant:<organisation>`
       with its server token, whose principal is a kista server administrator (the route is `404` to
       anyone else), in place of `DistributorDownloads`. *(coordinator, review)*: the read is live, not
       frozen weekly snapshots: there is no `not-computed`, a tenant whose deletion starts drops out
       of a week already answered, and `statistics.retention` prunes old days; the organisations are
       read one at a time or in batches (repeated `source`, `group=source,…`), a URL's length bounding
       a request; one request per ISO week (`from` its Monday, `to` its Sunday) with
       `group=tenant,extension` keeps an answer small, under its 4 MiB `MaxAnswer`. It reads
       `count − authenticated` as the anonymous downloads and `installers` as the daily installers
       summed over every row the group merges: channels, extensions, versions, platforms, tenants
       and days; never distinct people. The old `public` (the public tenants' part) is the sum over
       the rows whose `tenant` is a public tenant; Enterest decides its label. It applies its
       anonymity floor by the `tenant` dimension before a developer sees anything. At most 366 days
       and 100,000 rows an answer (`400` `too-many-rows` beyond).
3. **5c-3, the catalogue for a channel's administrators** (about 1,700 written, 250 removed).
   - **Routes changed** (P34) *(coordinator, review)*: `GET tenants/{t}/catalogue`,
     `…/catalogue/sources` and `…/catalogue/{source}/extensions/{ext}` admit a channel's
     administrators (`{access: pathVerbs, verbs: [admin], channelAdmins: true}`, as
     `tenants/{t}/events`); `GET …/catalogue/{source}/extensions/{ext}/meta` and `…/icon` stay
     `tenantCaller` with `manage: true`, their service's read (`mayAdminTenant` in
     `internal/release/meta.go:291`) admitting a channel's administrator beside a tenant
     administrator. `release.Service.Catalogue` (`internal/release/catalogue.go:52`),
     `CatalogueSources` (`:140`) and the entry's read take the channels the actor administers
     (`authz.Allow(admin, Resource{Tenant, Channel})` per channel, every channel for a tenant
     administrator) in place of their `Allow(VerbAdmin, Resource{Tenant})`: every entry, source and
     build, and `rules` and "where released" of those channels only. A caller administering no whole
     channel is `404`: an install-only principal, an extension's administrator. The other catalogue
     routes (take-backs, the purge, the uploads) stay a tenant administrator's.
   - **CLI, console, bootstrap, deploy**: none (5c-9 gives a channel's administrators their choices).
   - **Docs**: `catalogue.md` (who reads it), `access.md` (a channel's administrators), `api.md`,
     `upgrading.md`.
   - **Tests**: the API's `TestCatalogueChannelAdmins` (a channel's administrator reads every entry
     with its channels' rules only, an entry's placements narrowed, the sources list, an entry's
     metadata and icon; mutation-checked on the narrowing), and the `404` of each of the five reads
     for an install-only principal and for an extension's administrator, each mutation-tested.
   - **Enterest**: none (its owners and administrators are tenant-wide administrators; it grants no
     channel administrator) *(coordinator, review)*.
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*, the
     coordinator's brief *(coordinator, brief)*, the three reviews' decisions *(coordinator,
     review)*; about 180 lines of Go written and 60 removed, 280 in tests, 35 and 20 in the console,
     50 in its tests, 75 and 30 in the docs: far under the plan's estimate, the store untouched):
     - **The routes** *(coordinator, review)*: `GET tenants/{t}/catalogue`, `…/catalogue/sources` and
       `…/catalogue/{source}/extensions/{ext}` are `{access: tenantPrincipal, manage: true}`
       (`catalogueRead`, `internal/api/api.go`): any principal of the tenant reaches them with a fresh
       token (a server administrator too; a publisher key's request no), and the service is the only
       gate, every refusal the same `404`; `…/meta` and `…/icon` keep `tenantCaller` with `manage:
       true`. A stale token is `401` on them, as on the events' route *(coordinator, review)*:
       `access.md` and `upgrading.md` say "with a fresh token".
     - **The check (P34)**: `release.Service.mayReadCatalogue` admits a tenant administrator (a server
       administrator, the OS) with every channel, by one `Allow`; anyone else by what it holds, read
       once (`Held`, through the `holder` interface, as `tenants.ListPackageGroups` reads it), each of
       the tenant's channels (`store.KnownChannels`) tested in memory with `authz.Covers(held, admin,
       Resource{Tenant, Channel, PackageType: the channel's})`, so a channel's grants of its type
       count and a tenant-wide `admin` grant of one type covers that type's channels; `ErrDenied`
       (`404`) at once when the principal holds no `admin` grant (a group's grant covers no channel),
       and when it administers no channel *(coordinator, review: no N+1)*. Measured as the review did
       (400 channels, the authorizer's calls counted): one call for a tenant administrator, two
       (`Allow`, `Held`) for anyone else, on each of the five reads, whatever the channels. An
       authorizer without `Held` admits tenant administrators only: `app.APIAuthorizer` builds the
       API's (`authz.Grants`, used by `serve`), the CLI's `authz.ServerAdmin` needs none (it admits
       the OS, a tenant administrator, and nobody else). `Catalogue` keeps the rules of the reader's
       channels, `CatalogueVersions` their placements (`placed`), `CatalogueSources` answers the list
       unchanged; `metaTarget` reads through it, stopping at the first channel admitted, and writes
       through `mayAdminTenant`, so a channel's administrator's write is `404`. The entry's read is
       one check: `CatalogueEntryPage` answers its versions, its source's label and its metadata
       *(coordinator, review)*.
     - **No package-type rule** *(coordinator, review: simpler; the first build's was *(drafting)*)*:
       a channel's administrator of any type reads the catalogue, every type's, its entries,
       metadata, icons and the sources list; the rules and placements stay its channels' (a channel
       of another type has none of this type's).
     - **`set_by`** *(drafting, kept by the review)*: a channel's administrator reads the metadata of
       the tenant's own source with `set_by`, as its administrators (the writer is the tenant's: an
       administrator, or one of its keys as `publisher:<tenant>`; a server identity masked as for
       any tenant reader); another source's stays without it. `entryMetaJSON.SetBy`'s comment,
       `publishing.md` and spec 0036's line say so.
     - **Console** *(coordinator, brief; coordinator, review)*: the Follow choices, which the plan put
       in 5c-9, came here with the read they need: a signed channel's **Follow a source** suggestions
       are read for its administrators (`perms.channelAdmin(channel)`, as the catalogue's **+
       Rule…**); a passthrough channel's Follow form, and its choices, are a tenant administrator's
       only (its upstream is a tenant administrator's choice, `followPassthrough`). An entry's page
       read without the home (a channel's administrator's, by its URL) reads the sources list itself
       (`CatalogueNamePage` passes it to `SourceSection`), so a source it says removed (a deleted
       tenant's, which no form tells) offers no **Place…**, nor anything it gates while the list is
       read. The Catalogue section's message to a caller without the home and `lib/sources.ts`' `Owns`
       and `isRemoved` say what is. A channel's administrator's home stays **Channels** (spec 0041;
       `home.test.tsx` holds it, `tenantSections`' comment says why); **+ Rule** for a channel's
       administrator stays 5c-9's.
     - **CLI, bootstrap, deploy**: none (the CLI acts as the OS, a tenant administrator).
     - **Post-PR review** *(coordinator, post-PR review)*: `security.md` names the channels'
       administrators among the catalogue's readers; an entry's page read without the home shows the
       sources list's failure; `console.md`'s Entry page row says a channel's administrator reaches it
       by its URL; a passthrough channel's note tells a caller who is no tenant administrator that its
       upstream is a tenant administrator's choice; the API's test harness and the e2e's serve build
       their authorizer with `app.APIAuthorizer`; the console's `Perms.tenantAdmin` counts no
       tenant-wide grant of one type (`package_type`, which `whoami` answers for it: the API answers
       its tenant reads `404`; it counted before), `lib.test.ts` holding it. A typed grant's
       channels are not told to the console's `channelAdmin` (it does not know a channel's type): the
       API decides.
     - **Docs**: `catalogue.md` (who reads it, the sources list, the console), `access.md` (a channel's
       administrator's reads with a fresh token, the `404`s; "Package types": an `admin` grant of one
       type), `api.md` (the three rows, the metadata's), `console.md` (the home, the Follow
       suggestions), `publishing.md` (`set_by`), `upstreams.md` (the catalogue's readers),
       `upgrading.md` (the section of 5c-3), without phase tags. Specs 0033, 0036 and 0041 have their
       "Changed by 0053 (phase 5c-3)" lines, and the changes table its 0033 and 0036 rows.
     - **Tests**: the API's `TestCatalogueChannelAdmins` (a tenant administrator, a server
       administrator, a tenant-wide `admin` grant of the default type, prod's administrator by a
       subject and by a role, staging's, two channels' and another type's channel's: acl's rules and
       placements in prod, staging and nightly, tresor's in prod, each reader's channels only; every
       entry of every source, another tenant's too, each version of an entry, the sources list, an
       entry's metadata with `set_by`, the entry's answer carrying it and its label, the icon's bytes,
       another tenant's entry and its metadata, the other type's catalogue; a channel's
       administrator's metadata write `404`; each read (and an entry without metadata) `404` byte for
       byte as to a caller without a grant, for an install-only principal, an extension's
       administrator in a channel and in every channel, a group's administrator in a channel and in
       every channel, an auditor, a promote holder in prod, and one holding all of those in prod but
       its administration), `TestChannelAccess` and `TestCatalogueSources` (a channel's administrator
       reads them); the app's `TestAPIAuthorizerHolds` (a channel's administrator reads through
       `WithAuthz(APIAuthorizer(…))`; an authorizer forwarding `Allow` only refuses it); the audit
       registry lists `CatalogueEntryPage` as a read; the console's `surfaces.test.tsx` (a signed
       channel's administrator offered every live source; another channel's administrator and a
       channel's extension administrator reading no list; a passthrough channel's administrator
       offered no Follow form) and `takeback.test.tsx` (a channel's administrator's entry page: no
       **Place…** while the list is read, then on the live source and not on a deleted tenant's the
       list says removed; one read of the list; no purge, take-back or edit).
     - **Mutation-checked** (SQLite, the API and app suites; vitest): each fails an assertion: the
       rules unfiltered, the placements unfiltered or leaking a channel's yanked ones, the reader of
       two channels reading every channel, a caller administering no channel admitted, the early
       refusal always taken, the channels tested by `install` or by `promote` too, the channel's
       resource naming an extension (`tresor`, `acl`) or a group (`grp`), the resource without its
       type, the tenant's check by `audit`, the entry's page without its metadata, the metadata read
       admitting any principal of the tenant or a tenant administrator only, the route by `pathAdmin`
       or without `manage`, `APIAuthorizer` or `WithAuthz` wrapping the authorizer without `Held`; in
       the console, the suggestions a tenant administrator's or anyone's, the passthrough form
       offered to anyone, an entry's page without its own read of the list. Equivalent, as expected,
       and so not kept: a `promote` grant passing the early refusal (each channel is still tested by
       `admin`), and the metadata's read testing every channel (its first stop is the cost's only).
4. **5c-4, the CLI for the server's credentials, documents and visibility** (about 2,700 written,
   1,000 removed). The OS acts as the server (P36) *(coordinator, review)*.
   - **CLI**:
     - `credential list` (the file's entries, then the rows with their upstreams: today's `upstream
       credentials`, `cmd/kista/admin.go:1908`, which goes), `credential show <name>`, `credential add
       <name> -prefix <https://…> -token-url <url> -client-id <id> [-scope s] [-audience a]
       [-allow-public]`, `credential set <name> [-token-url …] [-client-id …] [-scope …] [-audience …]
       [-allow-public=true|false]` (the row read first, a flag left out keeping its value, `-scope ''`
       and `-audience ''` clearing them, then `PUT` with the version read; the name and prefix fixed,
       as the route has them) *(drafting)*, `credential remove <name>`, `credential check <name>` (the
       outcome's members as the API answers them), `credential client-key` (its public key,
       fingerprint and protection, or that none is set): `credential.Service`'s `List`, `Get`, `Add`,
       `Put`, `Remove` and `Check`, `keys.Service.ClientKeyConfigured` and `OpenClientKey`.
       `upstream credential <name> <credential|->`, an upstream's, stays.
     - `attachment add|list|show|readers|administrators|remove <source> <extension> …`: the server's
       scope (`attachment.Scope{Source}`), any source by its form; the tenant's form goes (what the CLI
       writes is the server's already, 5b-2).
     - `documents list <tenant>`, `documents set <tenant> <source> <extension> [-type t]`, `documents
       clear <tenant> <source> <extension> [-type t]`: the visibility rows, as their routes and events
       (`documents.set`, `documents.clear`). The tenant is a positional until spec 0051's PR 3 makes
       it `-tenant`, as its grammar table now lists *(coordinator, review)*.
     - `catalogue meta <source> <name>`: the server's route only; the tenant's form goes (a write there
       was the server's already, 5b-6).
   - **Routes, console, bootstrap, deploy**: none (no recipe, air-gapped `ci=` block or console e2e
     setup names a changed form: checked).
   - **Docs**: `administration/commands.md`, `upstreams.md#credential-rows`, `attachments.md` (the
     CLI), `signing-keys.md#the-client-key`, `catalogue.md:354-359` (`catalogue meta tenant:acme
     maps`), `administration/backup-restore.md:130` (`attachment show <source> …`),
     `deployment/air-gapped.md:283-285` (the CLI's server form now, `documents set`), `upgrading.md`.
   - **Tests**: the CLI's `TestAdminCredential` (each command against the service; a file entry's
     name `409`; no client key; a `set` that changes nothing; a flag left out kept), the attachment
     cases on sources (a tenant's, an upstream's, a removed upstream's form), `TestAdminDocuments`,
     `catalogue meta` without a tenant; the `upstream credentials` table's test moved to `credential
     list`.
   - **Enterest**: none (it uses the API).
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*, the
     coordinator's brief *(coordinator, brief)*, the two reviews' decisions *(coordinator, review)*:
     one grammar, frozen at the release; about 430 lines of Go written and 80 removed, 740 and 60 in
     tests, 180 and 80 in the docs: far under the plan's estimate, no service changed):
     - **`credential`** (P36; `cmd/kista/admin_credential.go`), over `credential.Service` as
       `/api/v1/credentials` is: `list` (`upstream credentials`' two tables, the rows read first, so a
       refusal prints no table); `show <name>` (a row: its members by the API's names, `-` for an
       empty `scope` or `audience`, `used_by`, `created: <when> by <actor>`, `changed: …`, `version:`;
       a file entry: `name`, `origin: file`, `kind`, `prefixes`, `allow_public`, read first, as `GET
       …/credentials/{name}` reads it); `add` (`-prefix`, `-token-url` and `-client-id` required, a
       usage error without them; it prints the row); `set` (*(coordinator, brief)*: **a flag left out
       keeps its value**: the row is read, the flags given change it, `-scope ''` and `-audience ''`
       clear theirs, `-allow-public=false` clears `allow_public`, and `Put` writes the whole row with
       the version read, so a change made in between is `conflict`, never overwritten; no flag, or
       `-prefix`, is a usage error; a set that changes nothing writes nothing, as `Put`, and says
       "nothing changed" with no log line); `remove`; `check` (the answer's members by the API's
       names; exit `1` unless `ok`, as `key check` fails a key *(coordinator, review)*);
       `client-key` (*(coordinator, review)*: `OpenClientKey`, so a key not opened yet is opened with
       every check and its fingerprint claimed, as at a start, and the docs say to run it with the
       server's configuration; the PKIX PEM block alone on standard output, so `> client.pub` keeps
       it, `fingerprint:` and `protection:` (when the key source tells one) on standard error; exit
       `1` naming `upstreams.client_key` without one). `upstream credentials` goes. A flag a command
       does not take, or an argument more, is a usage error.
     - **One file-entry check** *(coordinator, review)*: `adminCmd.fileEntry` (the file's entries, as
       the API's `fileEntry` reads them) serves `show` and refuses `set` of a file entry's name before
       its read (`credential.ErrFileEntry`, the words `Put` uses); `credential.Service` is unchanged
       (the first build exported its `fileEntry` for this, and listed it in the audit registry: both
       gone).
     - **One grammar for a source** *(coordinator, review)*: a `<source>` argument or a `-source` flag
       in a form `store.SourceForm` does not read is a usage error (exit `2`), before anything is
       read, in every command that takes one: `catalogue meta`, `take-back`, `lift`, `show`, `list
       -source` and `take-backs -source`, `channel follow`, `unfollow` and `source -set`, `release
       place -source`, `license … -source`, `attachment` and `documents` (`sourceArg` in
       `cmd/kista/admin.go`). So the old tenant forms (`attachment list acme geo`) are unknown ones,
       never a tenant taken for a source. `attachment` checks its subcommand first: an unknown one is
       a usage error that names no source. `-source` on a subcommand that takes none (`catalogue
       add` and `show`, `license verify`) is a flag another subcommand takes, a usage error, as it
       was on the catalogue's others *(coordinator, post-PR review)*.
     - **`attachment … <source> …`**: the server's scope (`attachment.Scope{Source}`), any source by
       its form, as the server's routes do. `list` shows every document of the source's entry,
       whoever wrote it, with `BUILD PURGED` (the server's documents a purged build's tombstone
       keeps), and `show` says so *(drafting)*.
     - **`documents`** (`cmd/kista/admin_documents.go`): `list <tenant>` (`SOURCE` by its form, `NAME`,
       `TYPE`, `SET BY`, `SET AT`; every type, `-type` a usage error even empty *(coordinator,
       review)*; paged by 500 on the stored row's keyset, the first page before the table, as
       `upstream channels`); `set|clear <tenant> <source> <extension> [-type t]`
       (`SetTenantDocuments`, `ClearTenantDocuments`; a row there already says "the tenant sees the
       entry's documents already", no log line; a clear of none exits `1`). The tenant stays a
       positional until spec 0051's PR 3; that spec's grammar table names `documents list/set/clear`
       *(coordinator, brief)*.
     - **Paged lists** *(coordinator, review)*: `documents list`, `upstream cells` and `upstream
       channels` stop with `errNoProgress` when a later page ends where its cursor stood, compared
       before any of its rows is written, so a repeated page is never printed *(coordinator, post-PR
       review)*; that, or a later page's failure, exits `1` after the rows read before it (`upstream
       cells` and `upstream channels` printed an `error:` line and exited `0`).
     - **`catalogue meta <source> <name>`**: the server's route only; the tenant's form is a
       positional more, a usage error.
     - **A check's budget** *(coordinator, review)*: a token request's pacing is a process's, so each
       `credential check` asks the endpoint whatever the replicas asked; `security.md` says so.
     - **Routes, console, bootstrap, deploy**: none; no recipe, air-gapped `ci=` block or console e2e
       setup names a changed form, nor a malformed source (checked again).
     - **Docs**: `administration/commands.md` (the `<source>` convention for every command, a
       Credentials section, the Attachments section on sources with the `documents` rows, `catalogue
       meta`, the paged lists' exit), `upstreams.md` (credential rows written with the CLI, the API's
       the same; `credential set` beside the `PUT`; a check's exit and budget), `attachments.md` (the
       CLI on sources and `documents`; a removed upstream's id as `upstream list` showed it and as the
       sources list names it; the rule of a visibility row names its commands), `security.md` (a
       check's budget per process), `signing-keys.md#the-client-key`, `catalogue.md` (the metadata's
       examples), `administration/backup-restore.md`, `deployment/air-gapped.md` (the documents
       bullet; its `ci=` blocks untouched), `getting-started.md`, `deployment/kubernetes.md`,
       `administration/key-rotation.md`, `configuration.md` (`upstreams.credentials`' row; a
       bootstrap's upstream naming a row the CLI wrote before the first start), `console.md`,
       `administration/index.md` (the task table), `upgrading.md` (the section of 5c-4). Specs 0009,
       0011, 0036, 0049 and 0051 have their "Changed by 0053 (phase 5c-4)" lines; 0051's table names
       `documents list/set/clear`.
     - **Tests**: the CLI's `TestAdminCredential` (without a client key, `client-key` and `add`
       refused and a row's `check` `key` / `missing` with no request; the client key's PEM block
       alone on standard output, the key file's, and its fingerprint and `protection: file` on
       standard error; a row added and shown, its name taken, a file entry's name, a flag missing, an
       `http` prefix; a row added with `-audience` and `-allow-public`, then `-audience ''` clearing
       it; a file entry shown; the list beside the file's entry; `set` keeping what its flags leave
       out, `allow_public` among them, `-scope ''`, `-allow-public` both ways, a set that changes
       nothing writing nothing, four `credential.change` events with their `changed`; `-prefix`, no
       flag, an unknown row, a file entry, an `http` token URL; `check` `ok` against a loopback
       token endpoint, then `client`, then `clock` with `clock_skew_seconds` (an answer's `Date` two
       minutes behind), each exit `1`; a file entry's and an unknown check; **a `set` over a change
       made between its read and its write** (`credentialSetRead`, a test hook) refused, the other
       change kept *(coordinator, review: the reviews' seam)*; `used_by`, `remove` refused while
       named, then done; eleven usage errors), `TestAdminAttachmentSources` (a tenant's own source,
       an upstream's and, once removed, its `upstream-id:<id>`: `add`, `list`, `show`, `readers`,
       `administrators`, `remove`; a body not of the source's build, a name the source lacks, an
       unknown source; a live upstream's id form labelled by its name; another source's document not
       found; the events at the server and in acme; a document the source wrote, kept to its
       administrators, listed with its writer; a purged build's document `BUILD PURGED`, a live
       one's not; four arguments of no source's form a usage error), `TestAdminDocuments` (`set`,
       again, the default type named, the list's columns, another tenant's none, `documents.set` in
       three streams, a removed upstream's row listed and cleared by its id, `documents.clear`, 502
       rows past a page, each once; `-type` and `-type ''` on `list`; usage errors and refusals),
       `TestAdminCatalogueMeta` (an upstream's entry read and written; a deleted tenant's, after its
       reap, read and written on the server's route, which alone reaches it), `TestSourceArguments`
       (sixteen commands given a malformed source, each a usage error naming it; an unknown
       `attachment` command naming none; seven subcommands given a well-formed `-source` they do not
       take, each a usage error); `TestAdminCLI`'s attachment and `catalogue meta` cases on
       the server's forms, `credential list` in place of `upstream credentials`, and its malformed
       `channel follow` and `catalogue take-back` usage errors (`TestAdminLicense`'s `-source tenant`
       too); `TestRemovedCommandsUsage` with ten forms more (`upstream credentials`, the six
       attachment commands given a tenant, `catalogue meta` given one three ways);
       `TestAdminPackageTypes` on `tenant:acme`.
     - **Mutation-checked** (SQLite, the CLI's suite): each fails an assertion: `set` taking every
       flag's value (left out ones too), or `-allow-public`'s whether given or not; `set` writing
       with any version (the seam); `-prefix` taken by `set`; `set` without the file entry's refusal
       before its read; "nothing changed" never said; `add` without `-allow-public` or
       `-audience`; `check` exiting `0` on any outcome, or without `clock_skew_seconds` or
       `key_state`; `client-key` without its `protection:` line; `list` without the rows' table; the
       attachment commands on a tenant's scope; `attachment list` showing the server's documents
       only; `catalogue meta` on a tenant's route for a tenant's source, or its tenant form kept;
       `documents set` silent on a row there already; `documents list` taking `-type ''`; `BUILD
       PURGED` always false, and `show` without its line; `sourceArg` taking any argument, and each
       of its call sites dropped (the catalogue's arguments, its `-source`, `channel follow`, `source
       -set`, `release place`, `license`, `attachment`, `documents`), and the attachment's
       subcommand check; `-source` taken by `catalogue add`, `show` or `license verify`; the keyset by a
       row's label in place of its stored source (the paging guard ends it, exit `1`; without the
       guard it never ended). Equivalent with the store, as expected: the guard dropped alone (the
       store's keyset always advances). Not tested *(coordinator, review)*: a later page's failure,
       which no store gives.
5. **5c-5, the bootstrap: what a channel takes** (about 3,400 written, 2,000 removed; after spec
   0051's PR 2). The section is rewritten once, in two pull requests (P29): this one a tenant's rules
   and follows, 5c-6 the rest. The shape (P37, P40):

   ```yaml
   bootstrap:
     versions: [ { version: v2.0.1, kind: release } ]                       # the server's, as before
     upstreams:                                                             # the server's: upstream add's fields, no channel
       - { name: core, kind: duckdb-core, platforms: [linux_amd64], extensions: [ { name: httpfs } ], visibility: public }
     tenant: { name: acme, display_name: Acme, audiences: [api://kista-acme] }
     channels:
       - { name: core, kind: passthrough, upstream: core }                  # its one follow: the section's upstream or the server's
       - name: prod
         kind: signed
         versions: [v2.0.1]
         key: azure:kista-channel/<version>
         hold: 24h                                                          # the channel's delay
         follows: [ { source: "tenant:acme", mode: auto } ]                 # auto (the default) or manual
         rules: [ { name: httpfs, source: "upstream:core", mode: auto } ]   # auto or manual (the default)
     issuer: { … }
     grants: [ … ]
   ```

   - **Configuration** (`internal/config/bootstrap.go`): `BootstrapUpstream` loses `Channel`, and its
     visibility defaults to `private` whatever follows it (`Defaulted`'s passthrough default goes).
     `BootstrapChannel` gains `Upstream`, `Hold`, `Follows []BootstrapFollow{Source, Mode}` and
     `Rules []BootstrapRule{Name, Source, Mode}`, each `omitempty`. Checked at load: `upstream` a
     passthrough channel's only, naming one of the section's upstreams (a public eager `duckdb-core`
     mirror: `validateBootstrapUpstreams`' passthrough check, `:547-563`, moved to the channel; a
     private one refused "a passthrough channel's upstream is public: add `visibility: public` to
     upstream <name>" *(coordinator, review)*) or a name the plan reads; `follows` and `rules` a
     signed channel's only, each source `tenant:<name>` or `upstream:<name>` (`store.SourceForm`;
     `upstream-id:` refused, a removed source bringing nothing), a source once in a channel's
     follows, a name once in its rules, a mode `auto` or `manual`; `hold` as `channel hold` takes it
     (`0`: none). `Defaulted` fills a follow's mode (`auto`) and a rule's (`manual`), as the API does.
   - **The digest** *(coordinator, review)*: the new members are `omitempty`, so a section that does
     not use them keeps its digest; only a section with `upstreams` changes (its `channel` gone, its
     visibility's default), and `upgrading.md` says so (`kista admin bootstrap -accept`, or a fresh
     store).
   - **The plan and the apply** (`internal/bootstrap/bootstrap.go`): `checkUpstreams` (`:963`) plans
     the server's upstreams alone (5b-6's reuse, `upstreamDiff`, `CheckAddAll` and the ceiling
     unchanged; its `follow` closure, `followKey` and the channel in `classify`'s words go). A new
     `checkTakes` plans per channel: `passthrough <channel> upstream:<name>` (made by
     `tenants.Service.CreatePassthrough` when the channel is new, by `SetFollow` when it exists
     without a follow; refused when it follows another or `store.PassthroughUpstream` refuses:
     `followRefusal`, `planned`), `hold <channel>`, `follow <channel> <source>` and `rule <channel>
     <name>` (`SetSource`'s checks; the source resolves, the section's tenant and upstreams counting
     as made). One that exists the same is `same`; another mode, source or duration is `refused`
     ("its mode differs"), as every difference is (P37). `apply` makes the server's upstreams before
     the channels (a passthrough channel is made following its upstream); after the grants, the holds
     first, then the follows and the rules, so a follow's first placements wait for the channel's
     delay *(coordinator, review)*, through `release.Service.SetChannelHold`, `SetFollow` and
     `SetSource`; `Deps` gains `Releases` (today reached as `d.Upstreams.Releases`), which
     `app.BootstrapDeps` (`internal/app/app.go:521`) passes. The lease, `-adopt`, `-accept`,
     `-rearm` and the other items are unchanged.
   - **Routes, CLI, console**: none (`kista admin bootstrap -dry-run` prints the new items).
   - **Deploy**: none touched. The Bicep template and the Marketplace form write `versions`,
     `tenant`, `channels` (one signed, the template's key), `issuer` and `grants` only, all unchanged
     (`deploy/azure-container-apps/main.bicep:344-355`,
     `deploy/azure-marketplace/createUiDefinition.json:363`), and so does
     `deploy/azure/managed-app-live.sh` (a tenant, one channel); no chart value or Terraform recipe has
     a bootstrap (spec 0051's PR 6 gives Terraform one).
   - **Docs**: `configuration.md#bootstrap` (the example, the checks, "Upstreams"),
     `upstreams.md#from-the-bootstrap`, `administration/tenants-and-channels.md` (a passthrough
     channel from the bootstrap), `deployment/kubernetes.md:128`, `upgrading.md`.
   - **Tests**: the configuration's (`internal/config/bootstrap_test.go`: each new field's refusals,
     the defaults, the digest of a section without upstreams unchanged;
     `internal/config/egress_test.go:91-98`, its upstreams' `channel: prod` becoming prod's follows); `internal/bootstrap/upstreams_test.go`
     rewritten as `takes_test.go` (an upstream with no channel; a follow of the section's upstream and
     of the server's; a passthrough channel following an upstream an administrator made before the
     section, and each refusal; a follow and a rule of each mode, of the tenant's own source and of
     another tenant's; another mode, source or hold refused with nothing written; the hold applied
     before the follow, the follow's first placement waiting for it; the plan's items; the apply done
     twice making nothing more; `-adopt`); `bootstrap_test.go`, `diff_test.go` and
     `egresshosts_test.go` adjusted, `internal/app/bootstrap_test.go`; `TestTemplateBootstraps`
     (`internal/config`, *(coordinator, review)*): the section the Marketplace form writes for fixed
     answers (its expression at `createUiDefinition.json:363`, read by the test's evaluator of the
     functions it uses: `parse`, `concat`, `first`, `skip`, `split`, `if`, `or`, `equals`, `empty`),
     Bicep's `bootstrapSection` over it (`main.bicep:345-355`: the channel's kind and key added) and
     `configuration.md`'s example, each loaded through `config.Load` with the template's `serve`
     settings; e2e `TestUpstreamBootstrap` (`e2e/upstream_test.go:111`: prod's follow named in the
     channel).
   - **Enterest**: none.
   - *As built* (*implemented, 2026-12-10*; choices the plan left open are marked *(drafting)*, the
     coordinator's brief *(coordinator, brief)*, the two reviews' decisions *(coordinator, review)*: no
     blocker; about 590 lines of Go written and 160 removed, 1,680 and 570 in tests, 160 and 60 in the
     docs: under the plan's estimate, the services being reused):
     - **Configuration** (`internal/config/bootstrap.go`): `BootstrapUpstream` has no `Channel` (a
       file naming one is refused, an unknown key); `BootstrapChannel` gains `Upstream`, `Hold`,
       `Follows []BootstrapFollow{Source, Mode}` and `Rules []BootstrapRule{Name, Source, Mode}`, each
       `omitempty`. `Defaulted` fills a follow's mode (`auto`) and a rule's (`manual`) on copies, and
       an upstream's visibility is `private` whatever takes it. **`hold` is a Go duration**, as every
       other duration of the configuration and as the API takes a hold (`24h`, `0` for none; the
       CLI's `2d` is its own dialect, `channel hold`'s parser unchanged): a string parsed by
       `time.ParseDuration`, so an unquoted `0` loads, which YAML's duration would refuse, and
       `Defaulted` writes it as Go prints it (`24h0m0s`), so a cosmetic rewrite keeps the digest
       *(coordinator, review)*. `validateBootstrapTakes` checks at load: `upstream` a passthrough
       channel's only; naming one of the section's upstreams, that one a `duckdb-core` mirror, not
       lazy, public (the private one, the default, refused `a passthrough channel's upstream is public:
       add "visibility: public" to upstream <name>`: quotes in place of the plan's backticks, the text
       being a log line *(drafting)*); another name the plan's. `hold`, `follows` and `rules` a signed
       channel's only; **a hold up to the configuration's `limits.ceilings.max_hold`**
       (`store.ValidHoldUnder` with `c.Limits.Ceilings.Settings().MaxHold`, as the issuer's lifetime is
       checked) *(coordinator, review)*; a source in `store.SourceForm`'s `tenant:` or `upstream:` form,
       `upstream-id:` refused ("names a removed upstream, which brings nothing"); a mode `auto` or
       `manual`; a rule's name `release.ValidName`'s; a source once in a channel's follows, a name once
       in its rules. `validateBootstrapUpstreams` loses the channel's check and the passthrough block,
       which the channel's check replaces. A multi-tenant server's refusal of a section naming a
       tenant's parts without a tenant says a server's section is "(versions and upstreams)".
     - **The digest** *(coordinator, brief)*: the new members are `omitempty` and a section that
       names none of them has the JSON it had (pinned: `TestBootstrapDigestPackageTypes`' digest is
       unchanged; `TestBootstrapTakesConfig` compares a channel's JSON); a section with `upstreams`
       changes (its upstreams lose `channel`, its channels gain their takes), and `upgrading.md`
       says that only such a section needs `-accept`, with the move written out.
     - **The plan** (`internal/bootstrap/bootstrap.go`): `checkUpstreams` plans the server's upstreams
       alone (`serverUpstream` reads one by name; the reuse, `upstreamDiff`, `CheckAddAll` and the
       ceiling unchanged; the `follow` closure, `followKey` and the channel in `classify`'s and the
       `-adopt` item's words go). `checkTakes` plans per channel, after it: `passthrough <channel>
       upstream:<name>`, `hold <channel>`, `rule <channel> <name>` and `follow <channel> <source>`
       (`takes.source` resolves a source as `SetFollow` and `SetSource` do, the section's tenant and
       upstreams counting as made, then `LiveSource`; one that is none is "… is no source: neither the
       section's nor one the server has", **a deleted tenant "… was removed"**, `ResolveAnySource`
       telling it *(coordinator, review)*). A passthrough channel's upstream is the section's (its row
       when the server has it, else `planned`) or the server's by name; `followRefusal` checks it;
       one that follows another is refused, naming it ("the channel follows upstream:<name>: a
       passthrough channel's one follow is never changed"). **A source of another package type** than
       a channel that exists is refused, as `sourceOfType` refuses it: the type `Store.SourceType`
       reads for a source that exists, DuckDB extensions for the section's upstream to make
       *(coordinator, review)*. **A hold past the ceiling in force** (`store.ValidHold`) is a refused
       item, so the apply never meets one *(coordinator, review)*. **What is absent is made, what
       differs is refused** (P37): a follow or a rule the channel has not is `create`; one there the
       same is `same` (its mode, `<source> <mode>` or the duration in the detail); another mode,
       source or hold is `refused` ("its mode differs (it is manual, not auto)", "its source differs
       (it is tenant:beta, not tenant:acme)", "its hold differs (it is 24h0m0s, not 0s)"). So `-rearm`
       then `-adopt` makes again a follow or a rule removed since, as it does a revoked grant
       *(drafting)*. **A hold of 0 counts as none** *(coordinator, review)*: the store does not tell
       a hold an administrator cleared from none ever set, so a channel holding none takes the
       section's (`create`; the one change of an administrator's setting the bootstrap makes, and
       `configuration.md` says so), a channel holding one and a section saying `0` is refused, and a
       new channel's `0` plans nothing (no `hold … same 0s` line). **A rule naming a removed
       source counts as absent** (spec 0053 phase 4d: it counts as none) and is made, the section's
       rule taking it over through `SetSource` ("in place of a rule of the removed upstream-id:<id>")
       *(coordinator, review)*. **A rule a follow wrote** (mode `follow`) is taken over only when it
       names the section's source, a change of its mode alone ("in place of the follow's rule of the
       source"); naming another live source it differs, refused naming the follow's source ("its
       source differs (it is tenant:beta, a follow's rule, not tenant:acme)"), since taking it over
       would stop serving the name *(coordinator, post-PR review: decision 5 refined)*. A channel
       that exists of another kind plans no takes: its own refusal answers *(drafting)*.
     - **The apply**: the server's upstreams after the audiences, before the channels; a new
       passthrough channel with its upstream made by `tenants.Service.CreatePassthrough`, one that
       exists without a follow given it by `release.Service.SetFollow`; after the grants, every
       channel's hold (`SetChannelHold`, P40), **then every rule (`SetSource`, its mode), then every
       follow (`SetFollow`, its mode)**, so the placement pass never lets a follow take a name a
       section's rule gives another source *(coordinator, review)*: an apply that stopped between the
       two, with a server's placement pass in between, would otherwise find on its next start the
       follow's rule of the name. `Deps.Releases`, which `app.BootstrapDeps` passes (`svc.Releases`,
       the service its upstreams' service shares). The record's `created` names the new kinds
       (`passthrough`, `hold`, `rule`, `follow`).
     - **A section of `upstreams` alone** (with `versions` or not) is the server's, as spec 0051's
       rule reads it: its upstreams are planned (their sources read) and made, the section recorded
       without a tenant, applied and re-armed at the server (P37); without this, such a section, which
       loads now that an upstream names no channel, would be recorded with nothing made. Accepted in
       5c-5, its events' subject staying `server`, as spec 0051's PR 2 documented; 5c-6's plan line is
       amended so *(coordinator, review)*. `-adopt` for a server's section, and a tenant's section's
       upstreams in a tenant that exists (still `-adopt`, as in 5b-6), are 5c-6's.
     - **Routes, CLI, console, deploy**: none; `kista admin bootstrap -dry-run` prints the new items.
       The Bicep template, the Marketplace form and `managed-app-live.sh` write no member that
       changed.
     - **Docs**: `configuration.md#bootstrap` (the example: a signed channel's hold, as the API's (a
       Go duration, not the CLI's `2d`), follows and rules, the upstream it follows an eager mirror,
       since a channel with a hold asks no lazy mirror nor a pull-through upstream *(coordinator,
       review; post-PR review)*, a passthrough channel naming its upstream, the upstreams without
       `channel`; the checks; "What a channel takes": the order, a hold of 0, a removed source's rule
       taken over, a follow's rule taken over only of the section's source, a deleted tenant; the
       digest normalising a hold; the validation: a hold a duration up to `limits.ceilings.max_hold`;
       "Upstreams": a follow, a rule or a hold added later), `upstreams.md` ("From the bootstrap": a
       bundle-mode upstream fits a passthrough channel, the refusals, the three made over what
       exists; a passthrough channel's follow), `administration/tenants-and-channels.md` (a
       passthrough channel from the bootstrap; its paragraph wrapped), `upgrading.md` (the section of
       5c-5, first of the release's: the move, written out, the digest, the order, a hold's form, the
       rules taken over). `deployment/kubernetes.md:128` and `azure.md` are unchanged: what they say
       of the bootstrap still holds. Specs 0009, 0020, 0024 and 0051 have their "Changed by 0053
       (phase 5c-5)" lines (0024's names its defaults and its tenant rule superseded), and the
       changes table its 0009, 0013/0020/0024 and 0051 rows.
     - **Tests**: `internal/config`: `TestBootstrapTakesConfig` (the shape loaded; the defaults, not
       written into the configuration's section; `24h`, `48h`, `0`, written as Go prints them; a
       default written out, and `1440m` for `24h`, the same JSON; nineteen refusals, `2d` among them;
       a lowered `max_hold` refusing `24h`, a raised one taking `2280h`; a channel without takes
       keeping its JSON), `TestBootstrapUpstreamsConfig` (an upstream's `channel` refused; a
       passthrough's upstream refused as repository, as private and by default, as lazy; a section of
       upstreams alone the server's on both flavours), `TestBootstrapUpstreamsLimits`,
       `TestEgressHostsBootstrap` (`egress_test.go`: its upstreams prod's follows);
       **`TestTemplateBootstraps`** *(coordinator, brief; review)*: the Marketplace form's `bootstrap`,
       `serverIssuers`, `serverAudiences`, `serverAdmins` and `serverConsoleClients` outputs
       evaluated once per DuckDB version the form's dropdown offers (its `allowedValues`), each text
       box at its literal `defaultValue` and the rest at fixed answers, for two directories (the
       server's, no console; another, a console, and a tenant name typed over `main`, `acme`
       *(coordinator, post-PR review)*), by the test's evaluator of `parse`, `concat` (of
       strings only), `first`, `skip`, `split`, `if`, `or`, `equals`, `empty` and `steps()` (a member
       the answers lack is an error: `TestEvalARMRefuses`), Bicep's `bootstrapSection` applied over it
       in Go (the channel's kind and a `channelSigner`-shaped key added) with the template's `serve`
       settings (`public_url`, `shutdown_timeout`, `default_tenant` the section's tenant), each loaded
       by `config.Load`; `checkBicep` holds `main.bicep`'s `channelSigner`, `bootstrapChannel`,
       `bootstrapSection` and `default_tenant` expressions (whitespace normalised) to what the test
       applies, so a change there fails until it is carried in; `configuration.md`'s first `yaml`
       block under `## bootstrap`, its placeholders filled, loaded too. `internal/bootstrap`:
       `upstreams_test.go` became `takes_test.go`: `TestBootstrapUpstreams` (the follows in prod; a
       follow removed since made again, one there `same`), `TestBootstrapServerUpstreams` (a server's
       section with a source lacking the pinned key refused, no version written, no record
       *(coordinator, review)*; a section of upstreams alone: made, recorded without a tenant,
       `bootstrap.apply` and `bootstrap.rearm` at the server; then a tenant's channel following an
       upstream the server has, not the section, and one of the section's, in each mode; one no
       channel takes followed by none), `TestBootstrapPassthrough` (four refusals with nothing
       written: none, repository, private, lazy; made with the channel from an administrator's
       upstream and from the section's; one existing without a follow given it; the same one `same`;
       one following another refused), `TestBootstrapFollowsAndRules` (a hold, a follow and a rule of
       each mode, of the tenant's own source, another tenant's and an upstream; the plan's items; a new
       channel's `0` planning nothing; **the hold's event, then the rules', then the follows'**; done
       twice, then re-armed with nothing written; nine refusals with nothing written: a follow's mode,
       a rule's source (one that exists, and the section's upstream to make), a rule's mode, the hold,
       `0` on a channel holding `24h`, a tenant and an upstream that are no source, a deleted tenant;
       without `-adopt`; a hold cleared, a follow and a rule removed since made again; a rule naming a
       removed upstream taken over, the upstream made again), `TestBootstrapFollowRuleTakeover`
       *(coordinator, post-PR review)* (a follow's rule naming another source refused, naming the
       follow's, the name still served; one naming the section's source taken over, its mode the
       section's, the name served, and served after a `Placer.Once`, with no `follow.skip`),
       **`TestBootstrapHoldBeforeFollow`** (another tenant's build in the catalogue before the apply;
       prod's follow of it places nothing within the 24h hold, and places it after),
       `TestBootstrapHoldCeiling` (a lowered ceiling: refused at plan time, nothing written; a raised
       one: `2280h` made) *(coordinator, review)*, `TestBootstrapTakesPackageType` (in a channel that
       exists of another package type, an upstream's follow and rule refused, a tenant's follow not),
       and the rest moved (`TestBootstrapUpstreamsExisting`: the second core's follow planned;
       `TestBootstrapUpstreamsShared`); `bootstrap_test.go` (the env's `Releases`; the digest's section
       without a channel), `diff_test.go`; `internal/app`: `TestBootstrapDepsTakes` (the release
       service the server's; a section's hold and follow made through it); e2e `TestUpstreamBootstrap`
       (prod's follow named in the channel; `Deps.Releases`).
     - **Mutation-checked** (SQLite): each fails a test: the follows set before the rules (the
       events' order); a rule's default mode `auto`, a follow's `manual`; an upstream's default
       visibility `public`; the passthrough's visibility check dropped; `upstream-id:` taken; a
       passthrough channel's hold taken; a hold of `0` refused in place of made; a new channel's `0`
       planned `same`; a hold not normalised; the load's ceiling the default's, the plan's dropped; a
       follow's mode, a rule's source or a rule's mode not compared; a rule naming a removed source not
       taken as absent; a follow's rule of the section's source not taken over, or one of another
       source taken over; the refusal not naming a follow's rule; a passthrough channel's same follow planned as made; a new
       passthrough channel made by `CreateChannel`; an existing one's follow not made; a server's
       section planning no upstreams, or planning them without reading their sources; a source that is
       none taken; a deleted tenant "no source"; `checkTakes` dropped; the package type's check
       dropped; `BootstrapDeps` without `Releases`; the evaluator's `concat` taking no string.
       Equivalent, as expected: the type read by `SourceType` in place of an `upstream:` label's
       (every upstream brings DuckDB extensions today).
6. **5c-6, the bootstrap: server credentials, the tenant's keys, a section without a tenant** (about
   2,800 written, 400 removed). The shape's rest (P39, P41):

   ```yaml
   bootstrap:
     credentials:                     # the server's credential rows, signed by upstreams.client_key
       - { name: vendor, prefix: https://repo.example/acme/, token_url: https://id.example/oauth2/token, client_id: kista-mirror, allow_public: false }
     upstreams:
       - { name: vendor, kind: repository, prefix: https://repo.example/acme/prod, keys: ["sha256:…"], credential: vendor, platforms: [linux_amd64], extensions: [ { name: acl } ] }
     publisher_keys:                  # the tenant's
       - { public_key: "ssh-ed25519 AAAA… ci", expires: 365d }   # superseded in 5c-6: lifetime, a Go duration (8760h)
   ```

   - **A section without a tenant** *(owner, 2026-12-10; replaces P38 and P51)*. On a single-tenant
     server (spec 0051), a section without a tenant is `T`'s when it names `channels`, `issuer`,
     `grants` or `publisher_keys`, and otherwise the server's. On a multi-tenant server it is the
     server's, and one that names any of those without a tenant is refused at load. A server's
     section (`versions`, `upstreams`, `credentials` alone) records the tenant `''`; `-adopt` changes
     nothing for it; its `bootstrap.apply`, and `Accept`'s and `Rearm`'s events (`tenantID`), are
     written at the server, the subject `server`, as spec 0051's PR 2 documented *(coordinator,
     review of 5c-5)*. Its `upstreams` part landed in 5c-5 (planned, their sources read, made and
     recorded without a tenant); 5c-6 adds `credentials` and makes `-adopt` a no-op for it
     *(coordinator, post-PR review of 5c-5)*.
   - **Credentials** (P39) *(coordinator, review)*: `BootstrapCredential` (a row's members: `name`,
     `prefix`, `token_url`, `client_id`, `scope`, `audience`, `allow_public`), checked at load as
     `credential.Service.Add` checks a row (the name's grammar, not `client-key`, no file entry's
     name; `token_url` and `prefix` https; `egress.hosts`), refused without `upstreams.client_key`; a
     section's upstream may name it, its prefix and `allow_public` checked as a file entry's. Planned
     `credential <name>` (create; `same` when a row has the section's members; refused when a row
     differs, or the name is a file entry's) and made first (an upstream may name it). **The trap**,
     documented in `configuration.md#bootstrap`: a section is applied once, so changing its
     credential later changes no row; `serve` only logs that the section changed, and the row stays
     as made until the API or the console changes it.
   - **Keys** (P41) *(coordinator, review; superseded in 5c-6: `lifetime`, a Go duration, an expired
     key `same`, a key removed as stolen never added again: the As built below)*:
     `BootstrapPublisherKey{PublicKey, Expires}`, checked as
     `tenant publisher-key add` checks a key (`ssh-ed25519` or `ecdsa-sha2-nistp256`; `expires` the
     CLI's `<days>d` form, `365d`, counted from the apply, not a duration, or an RFC 3339 time, one in
     the past refused at load), a fingerprint once. Planned `publisher-key <fingerprint>` (create;
     `same` when the tenant holds it unexpired; refused when it holds it expired), made by
     `tenants.AuthAdmin.AddPublisherKey` after the tenant, whatever `publishers.tenant_keys` says (the
     bootstrap is the server's act). `-rearm` then `-adopt` adds again a key removed since, as it
     restores a revoked grant: `configuration.md` says so.
   - `Deps` gains `Credentials *credential.Service`, which `app.BootstrapDeps` passes.
   - **Routes, CLI, console**: none. **Deploy**: none touched (spec 0051's PRs 3 and 6).
   - **Docs**: `configuration.md#bootstrap` (the rule, the trap, `-rearm`),
     `upstreams.md#credential-rows`, `publishing.md` (a key from the bootstrap),
     `signing-keys.md#the-client-key`, `upgrading.md`.
   - **Tests**: the configuration's (rows without `upstreams.client_key`, a file entry's name,
     `client-key`, a key malformed, twice or expired, the section without a tenant on both kinds of
     server); the bootstrap's `credentials_test.go` (create, same, different, a file entry's name, the
     section's upstream naming its row planned and made after it), `keys_test.go` (create, same,
     expired, the apply with `tenant_keys` off, `-rearm` and `-adopt` adding a removed key again),
     `TestBootstrapServerOnly` (applied, recorded, accepted and rearmed, the events at the server;
     a single-tenant server's section naming a channel without a tenant applied as `T`'s); e2e
     `TestUpstreamCredentialRow` (P52, hermetic *(coordinator, review)*: a bench token endpoint in the
     harness takes `private_key_jwt`; the section's row signed by the client key; an upstream of
     another kista naming it; the run's token; DuckDB at the pin installing from the mirror).
   - **Enterest**: "Connect your own kista" may print a bootstrap section (`credentials`,
     `upstreams`, a channel's `follows`) for an own kista's first start beside the paste block (5c-7).
   - *As built* (*implemented, 2026-12-11*; choices the plan left open are marked *(drafting)*, the
     coordinator's brief *(coordinator, brief)*, the two reviews' decisions *(coordinator, review)*:
     no blocker; about 630 lines of Go written and 180 removed (150 of them the grammar moved to
     `credspec`), 1,170 in tests, 180 and 40 in the docs: under the plan's estimate, the services
     being reused):
     - **Configuration** (`internal/config/bootstrap.go`): `Bootstrap` gains `Credentials
       []BootstrapCredential` (`name`, `prefix`, `token_url`, `client_id`, `scope`, `audience`,
       `allow_public`) and `PublisherKeys []BootstrapPublisherKey{PublicKey, Lifetime}`, both
       `omitempty`, so a section that names neither keeps its digest. **A row is the API's row**, one
       `prefix` and no `kind`, not a file entry of `upstreams.credentials` (`prefixes`, `kind`), and
       `configuration.md` says so *(coordinator, review)*. **One grammar for a row**: the member
       checks of `credential.Service` moved to a package of their own, `internal/credential/credspec`
       (`Check`, `Name`, `Reserved`), as `upspec` holds an upstream's, so the configuration checks a
       section's row with the service's own code; `credential.Spec` is `credspec.Spec`, and
       `config.ReservedCredentialName` went: `credspec.Reserved` is used *(coordinator, review)*.
       `validateBootstrapCredentials` refuses a section with `credentials` without
       `upstreams.client_key`, a row of an entry's name of `upstreams.credentials` (one name space),
       `client-key`, a member `credspec.Check` refuses (`token_url` `http` to loopback only with the
       dev profile's `egress.allow_loopback_http`, as the service's `AllowHTTP`; `prefix` https), a
       name twice, a token endpoint or a prefix off `egress.hosts` when enforced, and more rows than
       `limits.ceilings.credentials`; a section's upstream naming one of its rows is checked as one
       naming a file entry (the prefix covered, `allow_public` for a public upstream).
       `validateBootstrapKeys` refuses a line `auth.ParsePublicKey` refuses (`ssh-ed25519` or
       `ecdsa-sha2-nistp256` only), a fingerprint twice, a `lifetime` that is no positive Go
       duration, one past `limits.ceilings.publisher_key_lifetime`, and more keys than
       `limits.ceilings.publisher_keys`. The checks at load run against the configuration's own
       settings, so a lowered ceiling, a narrowed `egress.hosts` or a removed `upstreams.client_key`
       can refuse a later start of a section applied long ago; `configuration.md` says so, and that
       the section is edited to recover *(coordinator, review)*.
     - **`lifetime`, a Go duration counted from the apply** *(coordinator, review: the format
       freezes at the release; the first build's `expires`, *(drafting)*, read as an absolute time)*:
       `8760h`, a year, as every duration of the configuration and as
       `limits.ceilings.publisher_key_lifetime` bounds it; the CLI's `-expires 365d|RFC 3339` and the
       API's `expires_at` stay theirs; a member `expires` is an unknown key. A time is refused because
       the section stays in the file: once it passed, every later start would refuse the
       configuration (the plan's "one in the past refused at load" would turn into a server that does
       not start a year later). A lifetime of `0` or less is refused; none is a key that never
       expires. `Defaulted` writes it as Go prints it (`8760h0m0s`), so `525600m` is no change of the
       digest. P41 and the plan's example above are amended so.
     - **The tenant's parts** (`tenantParts`) count `publisher_keys`; `Set` counts `credentials`. So on
       a single-tenant server a section naming keys without a tenant is `T`'s, on a multi-tenant one
       it needs `tenant.name` (the refusal names "publisher keys" and the server's section "(versions,
       upstreams and credentials)"), and a section of `credentials` alone is the server's on either.
     - **The plan's order** *(coordinator, review)*: the server's rows and upstreams are planned before
       the channels, as the apply makes them, which is what `upgrading.md` says. The rest is not the
       writes' order item for item *(coordinator, post-PR review: the claim narrowed)*: the plan
       lists what each channel takes channel by channel, while the apply sets every hold, then every
       rule, then every follow; and a passthrough channel's upstream is made with its channel.
     - **Rows** (`checkCredentials`): `credential <name>`, in a server's section and a tenant's: a row
       of the name with the section's members is `same`; one that differs is refused, naming the
       member (`its scope differs: a credential row of the name exists on the server`;
       `credentialDiff`: prefix, token_url, client_id, scope, audience, allow_public); an absent one is
       checked by `credential.Service.CheckAdd` (new: `Add`'s own checks of the row, writing nothing:
       the grammar, a file entry's name, the client key, `egress.hosts`, a host off it refused, not
       an error), refused while an upstream names its name already (`the upstreams <names> name it
       already: clear their credential first`, as `Add`'s no adoption), else `create`; every row it
       would make counts with the server's against `limits.ceilings.credentials` (`credential *`: `the
       server would hold N credential rows (at most M)`; at the ceiling exactly, made). It answers the
       rows it makes: **`checkUpstreams` checks a section's upstream naming one of them without its
       credential** (`CheckSource` and `CheckAddAll` read a row that does not exist yet), the
       configuration having checked it as a file entry's, and `Upstreams.Add` checks it again once
       the row is made; an upstream naming a row the server has is checked with it (another prefix,
       or no `allow_public` for a public upstream, refused).
     - **Keys** (`checkKeys`): `publisher-key <fingerprint>`, after the grants. A key the tenant holds
       is `same`; **an expired one too** (`expired <time>: not renewed; rotate it (a new key in the
       section)`), so an expired key never blocks a re-apply or a `serve` after `-rearm`
       *(coordinator, review: the first build refused it)*. An absent one is `create` (`<title>, a
       lifetime of 8760h0m0s from the apply`, or `never expires`), one past the lifetime ceiling in
       force refused, and the keys it would add counted with the tenant's against
       `limits.ceilings.publisher_keys` (its unexpired keys) and twice it (all of them), as
       `InsertPublisherKey` counts them (`publisher-key *`), so the apply never meets a refusal.
       **A lifetime under a minute** (`config.MinKeyLifetime`) is refused at load and in the plan
       (`LifetimeDuration`): a key that expires before it is added is no key, and the apply never
       meets `AddPublisherKey`'s refusal of an expiry already past *(coordinator, post-PR review)*.
       **A key removed as stolen is never added again** *(coordinator, review)*: for a key absent
       from a tenant that exists, `keyRemovals` reads the tenant's `publisher.key.add` and
       `publisher.key.remove` events in one pass, newest first, page by page (500); one removed with
       `take_back_since` is refused (`removed as stolen at <time>: take it out of the section`), and
       `-rearm` then `-adopt` (or `serve` after `-rearm`) refuses the section until it is. **A
       deliberate re-add clears the mark** *(coordinator, post-PR review)*: a key an administrator
       added after its removal as stolen is no longer marked, so its later plain removal is `create`
       too. One removed without `take_back_since` is `create`, naming the newest removal and how
       long the key lasts (`removed <time> by <actor>; added again, a lifetime of 8760h0m0s from the
       apply` or `…, never expires`) *(coordinator, post-PR review)*, as a revoked grant is made
       again. **The guard's window is `events.retention` only** *(coordinator, post-PR review: the
       first build's events could go with `events.max_rows_per_tenant`)*: `PruneTenantOverflow`
       never deletes a tenant's `publisher.key.remove` events (`deleteOldestOf`, as it keeps the
       server's own events), which are few and count against the cap all the same; past retention
       the removal's event is gone and the key would be added again, so `security.md` says to take a
       stolen key out of the section, and `observability.md` that those events outlive the cap.
     - **The apply**: the rows after the audiences and before the upstreams, through
       `credential.Service.Add` (`credential.add`, a server event); the keys after the grants,
       through `tenants.AuthAdmin.AddPublisherKey`, the expiry the store's clock plus the lifetime,
       whatever `publishers.tenant_keys` says (its refusal is a tenant principal's only), each as the
       bootstrap's actor: `system:bootstrap` in `serve`, the OS user in `kista admin bootstrap`, as
       the docs and spec 0023's line say *(coordinator, review)*. The record's `created` names
       `credential` and `publisher-key`. `Deps.Credentials` is the server's `credential.Service`,
       which `app.BootstrapDeps` passes.
     - **`-adopt`**: rows and keys, like upstreams (5b-6), are creates a tenant's section needs
       `-adopt` for in a tenant the bootstrap did not make *(coordinator, review: accepted)*. A
       server's section plans its versions, rows and upstreams and has no tenant, so `-adopt` changes
       nothing for it (the plan with and without it the same), and after `-rearm` its next apply,
       `serve`'s too, makes what is absent without it. Its `bootstrap.apply`, `bootstrap.accept` and
       `bootstrap.rearm` are server events with the subject `server`.
     - **The trap** (P39): a section is applied once, so a credential changed in it later changes no
       row. `serve`'s warning: `bootstrap: the section changed after it was applied: it is not
       applied again; change what it made through the API (or kista admin bootstrap -accept)` (the
       command named in full, *(coordinator, post-PR review)*), with `changed=<fields>`
       (`changedFields`, as the CLI's error names them), and `tenant=` only for a tenant's section
       *(coordinator, review)*; the CLI's error says "change what it made through the API, or kista
       admin bootstrap -accept" (it said "the tenant", wrong for a server's section). A row's prefix
       never changes: the docs say to remove the row and add another.
     - **Routes, CLI, console, deploy**: none; `kista admin bootstrap -dry-run` prints the new items.
       The Bicep template, the Marketplace form and `managed-app-live.sh` write no member that changed.
     - **Enterest** *(coordinator, review)*: none in this pull request. 5c-7's "Connect your own
       kista" may print a section's `credentials` (`name`, `prefix`, `token_url`, `client_id`) and
       name the setting `upstreams.client_key` the operator sets.
     - **Docs**: `configuration.md#bootstrap` (whose section it is, with `publisher_keys` and
       `credentials`; the example's rows and keys, its upstream naming the row; the refusals, a key
       removed as stolen among them; "Credential rows": the API's shape, not a file entry's, the
       trap, a prefix never changed; "Publisher keys": `lifetime`, an expired key `same`, `-rearm`
       re-adding a removed key but not a stolen one, within `events.retention`; the bootstrap's
       actor; a server's section and `-adopt`; the digest's `lifetime`; the validation against the
       current settings, `token_url` and `prefix` apart; no secret), the `upstreams.credentials`
       (no "a bootstrap's upstream") and `upstreams.client_key` rows; `upstreams.md` ("The file's
       credentials" without "a bootstrap's upstream"; "From the bootstrap" and "Credential rows": a
       row from the section, made once, the prefix, an example whose tenant-less `channels` load on a
       single-tenant server); `publishing.md` (a key from the bootstrap: `lifetime`, an expired key,
       a stolen key; the expiry's three forms); `signing-keys.md#the-client-key` (the section's rows;
       refused without the key); `security.md` (a stolen key not added again while its event is
       kept; rows from the configuration); `administration/commands.md` (`-adopt` and `-rearm` for a
       server's section); `upgrading.md` (the section of 5c-6, first of the release's). Specs 0020,
       0023, 0024, 0049 and 0051 have their "Changed by 0053 (phase 5c-6)" lines, and the changes
       table its 0013/0020/0024, 0023, 0049 and 0051 rows.
     - **Tests**: `internal/config`: `TestBootstrapCredentialsConfig` (rows loaded with every member, a
       section of them alone the server's on both flavours, an upstream naming one and public with
       `allow_public`; an `http` token endpoint on loopback in the dev profile; seventeen refusals:
       no client key, a file entry's name, `client-key`, the name's grammar, twice, an `http`
       endpoint, an `http://127.0.0.1` endpoint outside the dev profile, a query, an `http` prefix,
       no client id, a scope, an unknown `kind`, the endpoint's and the prefix's host off
       `egress.hosts`, the ceiling, an upstream at another prefix, a public upstream without
       `allow_public`; the JSON of a section without them), `TestBootstrapPublisherKeysConfig` (two
       keys, `T`'s on a single-tenant server; `8760h` written `8760h0m0s`, `525600m` the same digest;
       twelve refusals: malformed, RSA, a fingerprint twice, `365d`, a time, `-1h`, `0`, a member
       `expires`, past the default ceiling, past a lowered one, too many, no tenant on a multi-tenant
       server; a raised ceiling taking `17520h`); `TestTemplateBootstraps` loads `configuration.md`'s
       example with a client key and a generated key in place of its placeholder.
       `internal/bootstrap`: `credentials_test.go`: `TestBootstrapCredentials` (every engine: the row
       planned before the upstream naming it, made first with its server event before
       `upstream.add`, the upstream naming it, `created`; re-armed and adopted, `same`; a row changed
       over the API since refused, nothing written), `TestBootstrapCredentialChangedLater` (the trap:
       the warning naming `credentials` and no tenant, the row unchanged, the CLI's `ErrChanged`),
       `TestBootstrapCredentialsRefused` (a file entry's name, no client key, a member, a host off
       `egress.hosts`, an upstream naming the name already, the ceiling: each refused with no tenant
       and no record; at the ceiling exactly, made), `TestBootstrapCredentialDiff` (each of the six
       members refused by its name; the same row `same`), `TestBootstrapServerRowChecked` (an
       upstream naming a row the server has at another prefix, and a public one naming a row
       without `allow_public`: refused, nothing written), `TestBootstrapPlanOrder` (the row, then
       the upstream, then the channel), `TestBootstrapServerOnly` (every engine: the plan the same
       with `-adopt`; applied, recorded without a tenant, `bootstrap.apply` and `credential.add` at
       the server; accepted and re-armed there; a second row made by the re-armed apply without
       `-adopt`; and on SQLite a single-tenant server's section of a channel and a key without a
       tenant, loaded by `config.Load`, applied as `main`'s); `keys_test.go`:
       `TestBootstrapPublisherKeys` (every engine, `tenant_keys` off: two keys made, one expiring a
       year after the apply, the other never, `publisher.key.add` as `system:bootstrap`, both in
       `created`; re-armed, `same`; one removed by an administrator refused without `-adopt` and added
       again with it, the plan naming the removal's time and actor; a year later the expired one
       `same`, not renewed, the apply going on), `TestBootstrapStolenKey` (every engine: a key removed
       with `take_back_since`, its event behind 500 later removals, refused by `-adopt` and by
       `serve` with nothing written; taken out of the section, applied) and
       `TestBootstrapPublisherKeyCeilings` (a lowered lifetime and count refused at plan time,
       nothing written; a tenant holding two expired keys and one that never expires: one key added
       at the ceiling, two past it, refused; with a third expired one, one added past twice the
       ceiling, refused). `internal/app`: `TestBootstrapDepsCredentials` (the server's credential
       service; a section's row made through it). e2e **`TestUpstreamCredentialRow`** (P52,
       hermetic: a bench token endpoint on loopback TLS taking `private_key_jwt` for
       `client_credentials`, verifying the RS256 assertion, its `iss`, `sub`, `aud` and `exp`; the
       section's row, allowing public releases, and its upstream at another kista's private channel,
       whose tenant grants `install` to the principal the endpoint's token names; the bootstrap asks
       no token; **a negative control** *(coordinator, review)*: another key registered at the
       endpoint, the first run's client refused, no cell, the run's reason saying so; then the client
       key's public key, read from its file (`signer.Resolver.Open(…).Public()`), not from kista,
       registered, the rows' clock moved past a failure's 30 seconds (no real wait), the next run's
       token landing the cell; the mirrored release public, re-signed; DuckDB at the pin installs and
       loads it from the mirror).
     - **Mutation-checked** (SQLite; the configuration, bootstrap and app suites, and the e2e case):
       each fails a test: the plan's upstream check with the row's credential (not stripped), or
       without it always (the reviews' `if true`); the rows made after the upstreams; each of the six
       members of `credentialDiff` dropped; `UpstreamsNaming` not read; the rows' ceiling dropped or
       at `>=`; `CheckAdd` not called; a host off `egress.hosts` not classified as a refusal; an
       expired key refused again; a stolen key not refused, or every removal taken as stolen; the
       removals read one page only; a removal without its detail; the lifetime or either count not
       checked at plan time, or the unexpired count taken over every key; the keys made with no
       expiry, or not made, or not planned, or not in `created`; a server's section planning no
       rows; the warning without `changed`, or naming an empty tenant; `BootstrapDeps` without
       `Credentials`; `tenantParts` without keys; `Set` without rows; `lifetime` not normalised; the
       load without the client key's check, the file entry's, the section's rows for its upstreams,
       `egress.hosts`, `credspec.Check`, its loopback rule (`http` always taken), the key's parse,
       its lifetime ceiling, or taking `0`; the bench endpoint giving no token (the e2e case).
       Equivalent, as expected: `checkKeys` without its own refusal of a deleting tenant (the tenant
       is refused already).
     - **Post-PR review** *(coordinator, post-PR review: no blocker)*: the overflow prune keeps a
       tenant's `publisher.key.remove` events; a re-add clears the stolen mark; a lifetime under a
       minute refused; the plan's order narrowed in this As built; the plan's Keys bullet, P41 and
       the 0023 row amended; the warning names the command in full and the tenant of a tenant's
       section; `serve`'s "bootstrap applied" line and `kista admin bootstrap`'s name no tenant for a
       server's section (`serve: bootstrap applied: the server's section`, `admin bootstrap by
       <actor>`); a re-added key's plan line says how long it lasts; the guard's window
       (`events.retention` only) in `configuration.md`, `publishing.md`, `security.md`,
       `observability.md` and `upgrading.md`; the paragraphs with the bootstrap's actor rewrapped.
       Tests: the store's `TestOverflowKeepsKeyRemovals` (every engine: the cap's prune keeps the
       removal, retention deletes it); `TestBootstrapStolenKey` with an overflow prune after the
       removal, the key still refused; `TestBootstrapKeyReadded` (every engine: removed as stolen by
       one actor, added again, removed by another: `create`, naming the newest removal, `never
       expires`); `TestBootstrapPublisherKeyCeilings` and `TestBootstrapPublisherKeysConfig` (`30s`
       refused, `1m` taken); `TestBootstrapCredentialChangedLater` (`tenant=acme changed=grants` for a
       tenant's section); the CLI's `TestAdminBootstrapServerSection` (`admin bootstrap by os:`).
       Mutation-checked (SQLite), each failing a test: the overflow prune deleting removals (the
       store's test and the bootstrap's), a re-add not clearing the mark, the add events not read,
       the oldest removal named, no floor (at load, in the plan), the warning without the tenant, the
       CLI's line with an empty name, the re-added line without its lifetime. Not tested: `serve`'s
       "bootstrap applied" line, a log line.
7. **5c-7, the console: credentials and the paste (spec 0049's PR 3)** (about 2,600 written, 400
   removed).
   - **Credentials** (`ServerLists.tsx`' `Credentials`, `:49`, moved to `Credentials.tsx`; its
     import in `k4.test.tsx:13` moves with it): **+ Credential** (`POST /api/v1/credentials`: name,
     prefix, token URL, client id, scope, audience, **Allow public releases**; without a client key
     the card says so and offers none), a row's **Change…** (`PUT …/{name}`, `If-Match`),
     **Remove…** (`DELETE`; a `409`'s upstreams named), **Check now** (`POST …/{name}/check`: the
     outcome in words, with `checked_at`, `retry_after_seconds`, `clock_skew_seconds`, `key_state`
     and `host`); a file entry offers none. The card shows this session's check only: a stored last
     check and `state.md`'s per-replica token sources are out of 5c (P53, *(coordinator)*). The **Client key** card
     (`ServerClientKey`, `:81`) is unchanged.
   - **The paste block** *(coordinator, P54)*, the syntax a source prints and kista parses: a JSON object,
     `{"prefix": "https://…/<tenant>/<channel>", "keys": ["sha256:…"], "token_url": "https://…",
     "client_id": "…"}`; `prefix` and `keys` (one or more fingerprints: the channel's active and
     trusted keys) required, `token_url` and `client_id` both or neither; any other member ignored,
     so a later one may be added. *(coordinator, review of 5c-7)*: an optional `v`, the block's major
     version (spec 0046): left out it is 1, and any other is refused ("upgrade this kista, or ask the
     source for a v1 block"); a printer writes none. A member that is `null` counts as left out; values
     are trimmed; `prefix` and `token_url` are `https`, each key `sha256:` and 64 lowercase hex digits
     *(coordinator, post-PR review)*; the prefix may be a
     single-tenant source's short form, `https://…/<channel>`. Spec 0049's and 0050's paste-block
     sections are amended to it (this revision), so Enterest's "Connect your own kista" prints what
     kista parses; kista's own printers (a signed channel's card and `kista admin channel show`) are
     spec 0051's PR 5's.
   - **New upstream** (`Upstreams.tsx`' `NewUpstream`, `:245`) takes a pasted block (P42): its prefix
     and keys fill the form. With `token_url` and `client_id`: a row covering the prefix is named and
     none made; otherwise one submit makes the row, the upstream naming it and a check, each outcome
     shown. The row's name is the upstream's when it fits a credential's (`[a-z][a-z0-9-]{0,31}`)
     and no row or file entry has it (`GET /api/v1/credentials` read first); otherwise the form asks
     for one. `POST /api/v1/credentials`' `409` (a file entry's name, a row of the name, or
     `ErrInUse`: upstreams naming the name already, listed) is shown and the form asks for another
     name, nothing else made; the upstream's call failing leaves the row, and the form says so.
     Which channels follow the upstream is theirs (a channel's Sources tab), not this form's.
   - **An upstream's last run** (`LastRun`, `Upstreams.tsx:396`) and its cells: a text per outcome
     (the client refused, the clock, denied, the key, an egress host, no token), where the run's
     reason and the cells' details carry the outcome in brackets (spec 0049's PR 3).
   - **Routes, CLI, bootstrap, deploy**: none.
   - **Docs**: `console.md` (the server's Credentials, the paste), `upstreams.md` (the journey through
     the console; the paste block's syntax; "its forms for rows are to come" goes),
     `signing-keys.md`, `upgrading.md`.
   - **Tests**: unit `credentials.test.tsx` (the bodies, `If-Match`, each outcome's words),
     `paste.test.tsx` (the block parsed, a member unknown ignored, one missing refused; the three
     calls; a name that does not fit, taken by a row or a file entry, `ErrInUse`; the second call
     failing), `lastrun.test.tsx`; Playwright `k4.spec.ts` (a row added, checked, its outcome shown,
     changed and removed, with `web/console/e2e/run.sh`'s client key).
   - **Enterest**: its "Connect your own kista" prints the block in this syntax. *(coordinator, review
     of 5c-7)*: exactly one JSON object per channel, alone (no fence around it): `prefix` (the
     channel's `https` address); `keys`, each `sha256:` and the 64 lowercase hex digits of the SHA-256
     of the key's DER SubjectPublicKeyInfo; `token_url` (`https`), exactly the `aud` its token service
     accepts; `client_id`, the service account registered with this kista's client key; no `null`
     member and no `v` *(the digits' case and `https`: coordinator, post-PR review)*.
   - *As built* (*implemented, 2026-12-11*; choices the plan left open are marked *(drafting)*, the two
     reviews' decisions *(coordinator, review)*: no blocker; about 720 lines of TypeScript written and
     130 removed (105 of them the Credentials page moved), 745 in tests, 100 and 15 in the docs: under
     the plan's estimate, the routes being 5b-4's):
     - **Credentials** (`web/console/src/screens/Credentials.tsx`, new: `Credentials`,
       `ServerClientKey` and their types moved from `ServerLists.tsx`, which keeps the server's
       licences; `Server.tsx` and `k4.test.tsx` import it there). The list is a **Credentials** card
       whose **+ Credential** opens the form (name, prefix, token URL, client id, scope, audience,
       **Allow public releases**); the client key is read once for the page, and its `404` alone hides
       the button, a note saying why (a `503` keeps it), while the **Client key** card reads the same
       answer (otherwise unchanged). `rowBody` states every member, trimmed, as a `PUT` states them
       (one left empty is cleared). A row's **Change…** fixes its name and prefix (not in the form;
       another prefix is another credential), the focus on its first field *(coordinator, review)*,
       and sends `PUT …/{name}` with `If-Match`; the row changed is read from the list by name and the
       form keyed by its ETag, so a `412` reads it again and the form shows it as it is now, saying
       "your changes were not saved; the form shows the row as it is now" *(coordinator, review)*.
       **Remove…** reads the row (its ETag, `used_by`) from the list at the confirmation, as Change…
       does *(coordinator, review: the k4 flake, a removal after a change sending the old ETag)*; the
       confirmation names the upstreams `used_by` lists; `DELETE` with `If-Match`; a `409`'s detail,
       which names them, shown; a removed row's check forgotten. **Check now**: `POST …/{name}/check`
       (the row's actions disabled while it runs), its outcome (`outcomeText`: a sentence per outcome
       with what to do, the endpoint's status and code, the skew ahead or behind, `key_state` (a
       missing key: "otherwise the server's operator sets or restores the key, and restarts"
       *(coordinator, review)*), `host`) and its time (`checkedText`: "Checked …", or with
       `retry_after_seconds` "Not asked now: the answer of the request of …; a check asks the endpoint
       again after N seconds"), `role="status"` *(coordinator, review)*, in a **Check** column: this
       page's checks only (P53), kept in a `Map` by name, so a row named `constructor` reads no
       object's own member *(coordinator, post-PR review)*; **one status per row that stays**, empty
       until a check, its content the outcome, or "The check could not be made: …" for a failed call
       *(coordinator, post-PR review)*. **A saved row is checked at once**, after **+ Credential** and
       **Change…**, as spec 0049's "Check now" has the console do *(drafting)*. A file entry offers no
       action. A row's actions are a group named "<name> actions" *(coordinator, review)*.
     - **Every list table's first column heads its row** (`components/ui.tsx`' `Table`: a `th
       scope="row"`) *(coordinator, review)*, so a control in a row is read with the row's name and the
       buttons keep their visible names; the Playwright suite and `retention.test.tsx` look for a
       first-column value by the role `rowheader` (`access`, `catalogue`, `decisions`, `distribution`,
       `k4`, `licenses`, `retention`); `upgrading.md` says so, for the list tables only: the
       catalogue's matrix and the pipeline, tables of their own, keep `td` *(coordinator, post-PR
       review)*.
     - **The paste block** (`web/console/src/lib/paste.ts`, new): `parseBlock`: JSON; an object; an
       optional `v`, 1 when left out, any other refused *(coordinator, review: spec 0046, the block
       frozen at the release)*: an integer above 1 as "a later version … upgrade this kista, or ask the
       source for a v1 block", any other value as "`v` is 1 or left out" *(coordinator, post-PR
       review)*; `prefix` text and
       `https`; `keys` a list of one or more texts, each `sha256:` and 64 lowercase hex digits;
       `token_url` and `client_id` both or neither, each text, `token_url` `https` *(coordinator,
       review)*; a `null` member counted as left out *(drafting; kept, coordinator, review)*; any
       other member ignored; values trimmed; each refusal a sentence. The textarea takes at most 64 KiB
       (`maxBlock`) *(coordinator, review)*. `covers`, `upspec.Covers`' rule (`https` on both, the same
       host and port, the path the row's or under it). `coveringRow`, **the block's row**: the block's
       `token_url` and `client_id`, its prefix covering the upstream's, the longest, then the first by
       name *(coordinator, review)*; file entries not looked at (the block's endpoint is a row's)
       *(drafting)*. `clientElsewhere` *(coordinator, review: a confused deputy)*: the rows of **the
       block's client at that endpoint's host** (its `client_id`, and a `token_url` whose host, as the
       URL standard reads it, lowercase and without `:443`, a trailing dot stripped, is the block's,
       whatever its path), when they **all** have their prefix on another host than the upstream's (a
       row of that client on this host already sends its tokens here) *(coordinator, post-PR review:
       a `token_url` with a trailing slash or an upper-case host slipped past an exact match)*; the
       block's row stays an exact match (the server signs `aud` byte for byte). `rowName`
       (the upstream's name when it fits `[a-z][a-z0-9-]{0,31}`, is not `client-key` *(coordinator,
       review)* and no row or file entry has it; otherwise none, and why); `credentialGrammar`, the
       grammar in words, which the name's hint always states *(coordinator, review)*.
     - **New upstream** (`Upstreams.tsx`' `NewUpstream`): **Paste block** and **Fill**: the block
       parsed, then, when it names a token endpoint, `GET /api/v1/credentials` through `useAction` (the
       form busy meanwhile), the form written with a functional update *(coordinator, post-PR review)*;
       a refusal or a failed read shown by the block and nothing filled; otherwise the source `repository`, the prefix and the keys
       (joined by commas). With `token_url` and `client_id`, for a repository not in bundle mode:
       - **the block's row** covering the prefix is named, a note saying so, and none made; when the
         upstream's new releases are public and the row does not allow public releases, the note says
         the server refuses the upstream *(coordinator, review)*; one call, the upstream's, then the
         row's check, as for a row made *(coordinator, review)*. A row of another client covering the
         prefix is not named: a new row is made, as when none covers *(coordinator, review)*;
       - **a row of the block's client for another host**: no row is made from the paste, an alert
         saying why (the block would send that client's tokens to this prefix's host too) and that
         **+ Credential** on the Credentials page makes one if that is meant; **Add** disabled
         *(coordinator, review)*;
       - otherwise **a row is made**: the free **Credential** field gives way to **Credential name**,
         the upstream's name while it fits and is free and nothing typed, else empty with the reason as
         its hint, **Add** disabled until a name fits; **Allow public releases**, the row's, off until
         checked, a public upstream with it off told to check it or make its releases private, **Add**
         disabled *(coordinator, review: nothing derived)*. One **Add**: `POST /api/v1/credentials`
         (the block's endpoint and client, the upstream's prefix, the box), `POST /api/v1/upstreams`
         naming it, `POST …/{name}/check`.
       The upstream added, the list is read again and the card shows the row (made, or named), a link
       to the upstream, which takes the focus, and the check, "Checking the row…" while it runs, so no
       **Add** is pressed meanwhile *(coordinator, review)*, then its outcome and, unless `ok`, what to
       do; a failed check shown as such. The row's `409`: its detail shown, the name cleared, nothing
       else made; any other refusal keeps the name. The upstream's failure: the row kept, the form
       saying so, and **the prefix and the visibility it was made for fixed** (read-only, a hint
       naming the row), its name and box too, the note showing its `allow_public` *(coordinator,
       review)*; the next **Add** names it without a second `POST /api/v1/credentials`. **Fill** again,
       or another source kind or mode, **starts over**, saying once that the made row stays, by name
       *(coordinator, review)*; another kind or mode counts the made row among the credentials, so it
       is the block's row from then on *(drafting)*, and the note is not shown while it is; the chip
       already pressed starts nothing over *(coordinator, post-PR review)*.
     - **An upstream's last run** (`LastRun`, now exported) and its cells: `authWords` finds
       `upstream.auth: the client is refused (<outcome>)`, `upstream.auth: no token (<outcome>)` and
       `egress-host: <host>` anywhere in a text (a run's reason carries `the run failed: ` before it)
       and says each of `client`, `clock`, `denied`, `key`, `no-token` (a request over the budget
       among them *(coordinator, review)*), `unreachable` and the host with what to do, from a `Map`
       (no object's own member read, `constructor` among them) *(coordinator, review)*; a note under
       the run's reason, and beside a problem's and a cell's detail (`Why`). A file entry's texts and
       any other carry none.
     - **Routes, CLI, bootstrap, deploy**: none. `web/console/e2e/run.sh` says which settings the k4
       case relies on (`profile: dev`, `egress.allow_loopback_http`, the Keycloak port in
       `egress.allow`) *(coordinator, review)*.
     - **Docs**: `console.md` (Upstreams: the paste and the outcomes' words; Credentials: the forms,
       the check, the page's own checks, a `412`), `upstreams.md` ("Credential rows": written on the
       page; the outcomes in words on an upstream's page; **"The paste block"**, `#the-paste-block`: its
       syntax with `v`, the single-tenant prefix, the fingerprints' form, values trimmed, and the
       journey through the console: the block's row, another host's, a row made, `allow_public`
       checked, the locked fields, starting over), `signing-keys.md#the-client-key` (a row from the
       page or the paste), `getting-started.md`, `deployment/kubernetes.md` and `configuration.md` (a
       row on the Credentials page) *(coordinator, review)*, `upgrading.md` (the section of 5c-7, first
       of the release's: the row headers too). Specs 0015, 0049 and 0050 have their "Changed by 0053
       (phase 5c-7)" lines, and the changes table its 0015 (new), 0049 and 0050 rows.
     - **Tests**: unit `credentials.test.tsx` (the body trimmed; **+ Credential**'s `POST` and its
       check; a `503` keeping the button, a `404` hiding it; **Change…**'s focus, its `PUT` with
       `If-Match`, the name and prefix fixed, then its check; a `412` saying so, the form showing the
       row's new members and its next `PUT` the new ETag, no check; **Remove…**'s `DELETE` with the
       ETag the row has at the confirmation, the dialog and the `409` naming the upstreams; a removed
       row's check forgotten; **Check now** with the skew and its time in a status, the actions
       disabled while it runs; the actions' group; a file entry without actions; each outcome's words
       and the three forms of the time), `paste.test.tsx` (the block parsed and trimmed, `v` 1; an
       unknown and a `null` member ignored; `v` 2 and `"1"` refused; sixteen other refusals; `covers`,
       an `http` upstream among them; the block's row, the longest, by name on a tie, another client's
       not; a row of the client elsewhere; `rowName`, `client-key` among the names taken; the form: a
       block without a token endpoint, one upstream call, the textarea's bound; a refused block
       filling nothing; the three calls in order after the credentials' read, the card at once with
       the check pending and no **Add**, the focus on the link, the list read again; a public upstream
       refused until the box is checked; four names asked for; the block's row named, none made, and
       checked; its public warning; another client's covering row and a new row made; the client
       elsewhere, nothing made; the `409` clearing the name, a `400` keeping it; the second call
       failing, the fields locked, the row named at the next Add; starting over at another Fill and at
       another mode, the made row then the block's; the name taken again after another Fill; a failed
       check shown; a bundle-mode upstream without a credential), `lastrun.test.tsx` (each outcome's
       words; none for nine other texts, `constructor` among them; the run's reason and a problem; a
       cell on the upstream's page); `retention.test.tsx`'s row header; `k4.test.tsx`'s import moved.
       Playwright `k4.spec.ts`: a row added on the page with `run.sh`'s client key, its token endpoint
       Keycloak's (where no such client is registered), its check at once refusing the client, **Check
       now** within 30 seconds answering from memory and saying so, changed and removed. **Mutation-
       checked** (the reviews' runner, extended): 52 mutants of `paste.ts`, `NewUpstream`,
       `authWords` and `Credentials`, each failing a test but one, equivalent as expected: the
       block's row looked for while a made row is held (the prefix is fixed and the credentials
       unchanged until a start over).
     - **Post-PR review** *(coordinator, post-PR review: no blocker)*: the confused-deputy guard
       matching the block's client at that endpoint's host, and refusing only when none of its rows is
       on this host; the checks in a `Map`; one persistent status in the done card ("Checking the row…",
       then the outcome) and in each row's Check cell; the chip already pressed starting nothing
       over (a start over only when the kind changes); the "stays" note not shown while the made row is
       the block's row; **Fill** through `useAction`; the `v` wording; `https()` without its redundant
       host test (an `https` URL always has one); the alert and `upstreams.md` saying "the block's
       client at that endpoint's host"; the spec's three places on the digits and `https`;
       `upgrading.md` on the list tables only. Tests: `paste.test.tsx` (the guard at the endpoint's
       host, five ways of writing it refused, another port and another client's case not, the block's
       row still exact; a row of the client on this host lifting the refusal; a trailing slash refused
       in the form; six values of `v` "1 or left out"; a start over at another kind and back, the chip
       already pressed fixing nothing anew; a public made row still public after a start over; a typed
       name forgotten at a start over; the box off after another Fill; another Fill with the server's
       list holding the made row, its name then asked for; busy while the credentials are read; a
       failed read said by the block; the done card's one status), `credentials.test.tsx` (a row
       named `constructor`, its status empty until checked; a failed check's call in the row's
       status). Mutation-checked (the review's runners, extended to 31 mutants of the changes: each
       fails a test): the start over on a kind change, at the chip already pressed, its `allow_public`
       and its `typed`; the box at Fill; the "stays" note while covering; **Fill** outside
       `useAction`; the guard's endpoint exact, any endpoint, any client, ignoring a row on this host,
       its host without the port or with the trailing dot; the block's row by host; `v` loose, "later"
       for any value or a non-integer; the checks a plain object; the status only once checked; a
       removed row's check kept.
8. **5c-8, the console: take-backs, the channels taking an upstream and the server's reports**
   (about 1,700 written, 300 removed). The server's menu (`web/console/src/screens/Server.tsx:56-63`): Tenants, DuckDB
   versions, Upstreams, Bundle uploads, Credentials, **Take-backs**, Licences, Server events (spec
   0047 covers a tenant's sections only).
   - **Take-backs** (`TakeBacks.tsx`, new): `GET /api/v1/catalogue/take-backs` by page, `?source=`
     and `?name=`, a version's rows as one; **Lift…** (`DELETE
     /api/v1/catalogue/take-backs?source=&type=&name=&version=`; the confirmation says the builds are
     served again, placed by the rules that never placed them, an upstream's version fetched again);
     **Take back…** (source, name, version, reason: `POST
     /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back`, a second one's reason
     replacing the first).
   - **An upstream's page** (`UpstreamView`, `:313`): **Channels** (`GET …/channels`, as 5c-2 built
     it *(coordinator, review of 5c-2)*: tenant, channel, follow mode, rules and releases, each
     linking to the channel's Sources tab in the server's view of its tenant); the confirmations of its removal and of making it private or lazy
     count them (`Upstreams.tsx:15`'s "not read here until 5c" goes). Its embedded uploads stay gone
     (Bundle uploads is the server's page).
   - **The server's reports** (P42) *(coordinator, review)*: in the server's view of a tenant, the
     Reports card (`Reports.tsx`' `ReportsBlock`) lets a server administrator attach on any source's
     release, a report among the kinds: the tenant's own source's on the tenant's route, another
     source's on the server's (`POST /api/v1/catalogue/{source}/extensions/{ext}/attachments`, 5b-2)
     *(coordinator, review of 5c-8: a correction of this plan, which named the tenant's route for both;
     a tenant's route writes its own source's documents only)*.
   - **Routes, CLI, bootstrap, deploy**: none.
   - **Docs**: `console.md` (Take-backs, Channels, a server administrator's reports),
     `upstreams.md#take-backs`, `attachments.md`, `upgrading.md`.
   - **Tests**: unit `takebacks.test.tsx` (beside the tenant's `takeback.test.tsx`: the pages, a
     lift, a take-back), `channels.test.tsx`, `reports.test.ts` (a server administrator attaching on
     another source's release); Playwright `takebacks.spec.ts` on a fixture of its own that
     `web/console/e2e/run.sh` makes (a version no other spec reads: a server administrator takes it
     back and lifts it, the tenant's mark coming and going), `distribution.spec.ts` (the channels
     card).
   - **Enterest**: none (its console mounts a tenant's scope).
   - *As built* (*implemented, 2026-12-11*; choices the plan left open are marked *(drafting)*, the
     two reviews' decisions *(coordinator, review)*: no blocker; about 470 lines of TypeScript written
     and 35 removed, 800 in tests, 80 and 45 in the docs, the reviews' included: under the plan's
     estimate, the routes being 5b-1's, 5b-2's and 5c-2's):
     - **The menu** (`Server.tsx`): Tenants, DuckDB versions, Upstreams, Bundle uploads, Credentials,
       **Take-backs** (`take-backs`), Licences, Server events.
     - **Take-backs** (`web/console/src/screens/TakeBacks.tsx`, new): `GET /api/v1/catalogue/take-backs`
       page by page (`usePaged`), filtered by **Source** (any of its forms; an unknown one is the API's
       `404`, shown) and **Extension** (the API's `name`, a whole name) with **Show**, as the server's
       Licences filter *(drafting: no type filter; the rows name their type)*; the empty text says which
       filter found nothing *(coordinator, review)*. `takenVersions` makes a page's rows one line per
       version, keyed in a `Map` by source, type, name and version, its builds the rows with a platform
       or a body, who, why and when the latest take-back's (by time, not text); a version whose rows
       straddle a page's end is on both pages, and the pager counts rows *(drafting: the API pages rows
       by id; a take-back's rows, written together with UUIDv7 ids, are together)*. A line: the name (its
       type when not the default), the version, the source, its builds' platforms ("none: the version's
       row keeps them out" without one), the reason (`bdi`), when and who took it back (as written: the
       server reads `by` unmasked), and a group "`<source> <name> <version>[ <type>]` actions" with
       **Lift…**. **Lift…**: `DELETE /api/v1/catalogue/take-backs?source=&name=&version=[&type=]`, the
       dialog saying, as `store.Tx.LiftTakeBack` does it *(coordinator, review)*, that every row of the
       version goes and its builds are served again wherever their releases are, in every tenant; then
       by the source's form (`liftArrives`): a live source's rules and follows place them where they
       never did, an upstream fetching the version again at its next run (a bundle-mode upstream: from
       its next bundle), a tenant able to publish it again (a deleted tenant's source places and brings
       nothing), and a removed upstream placing and bringing nothing; and that every tenant holding its
       builds is told; its button `danger` *(drafting)*. A lift that empties a later page goes back a
       page *(coordinator, review)*. **Take back…**: source, extension, version, **Package type** (free
       text, empty: the default; *(drafting: the CLI's `-type`)*, kept *(coordinator, review)*) and a
       reason (1 to `maxTakeBackReason`, 400 bytes of UTF-8, now shared with the tenant's dialog; its
       printable check stays the server's, its `400` shown *(coordinator, review)*), trimmed; `POST
       /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back[?type=]` (the source with its
       colon and the version with its `+` as they are); the dialog starts from the filter shown
       *(drafting)*, stays open while its call runs (`Confirm`'s new `busy`: **Cancel** disabled, Escape
       ignored, a close the browser forces shown again) *(coordinator, review)* and keeps what was typed
       when the server refuses, the refusal in it, forgotten at the next opening. What each did is said
       in one `role="status"` line that stays (`takenText`: the builds marked, none in the catalogue,
       taken back again with the reason, or nothing changed; `liftedText`: the builds served again;
       each naming a type that is not the default, from the answers' `package_type` *(coordinator,
       review)*), cleared when the next starts; after a lift the focus moves to it, the line it was on
       going. No **Lift…** on an entry's page: the plan has none *(coordinator, review)*.
     - **An upstream's channels** (`Upstreams.tsx`' `Channels`, after the facts card): `GET
       …/upstreams/{name}/channels` page by page, a line per channel headed by `tenant/channel` (a
       channel's name alone is not unique) *(coordinator, review)*, a link to
       `<root>/tenants/<t>/channels/<c>?tab=sources` (`channelSourcesPath`), the follow's mode or
       "none", rules and releases, **Refresh**; empty, it says how a channel takes it. **The
       confirmations count them** (`countsChannels`: removal, private, lazy; no other): every page read
       when the dialog opens, 500 a page (the route's largest), `every` stopping when another opening
       replaced the count (its new `stop`) and at a cursor it was given already *(coordinator, review)*;
       one `role="status"` line in the dialog says "Counting the channels that take it…", then
       `takingText` ("Taken by N channels of T tenants: F follow it, R have rules naming it, H hold its
       releases", the parts with none left out) or why the count failed *(coordinator, review)*, the
       confirm button disabled while it counts. A count that failed does not block the change: the
       count only informs, and the server allows it *(coordinator, review)*. A count answered after
       another confirmation opened is dropped (a sequence number), and each opening counts again. The
       removal's text adds that the rules naming it stay in their channels (the rules counting as none).
       `Upstreams.tsx:15`'s "not read here until 5c" goes.
     - **The server's reports (P42)**, as the plan corrected *(coordinator, review)*: `attachRoute`
       decides where the Reports card attaches: the tenant's own source's body on the tenant's route
       (its administrators as the source, a server administrator as the server), another source's for a
       server administrator alone on the server's route, `POST
       /api/v1/catalogue/{source}/extensions/{ext}/attachments`, a report among the kinds (a tenant's
       route writes its own source's documents only, 5b-2's `resolve`; no route changes). The form's
       note and the card's status say who sees such a document *(coordinator, review)* (`seenBy`): it is
       on that source's entry for the whole server, seen by the source's own tenant (a tenant's source)
       and by every tenant shown that source's documents of the name; this tenant sees it only through
       its own visibility row. The card lists what the tenant sees, so once the read after the attach (a
       new list, not the one attached over) does not hold it, a `role="status"` line says so, naming
       `kista admin documents set <tenant> <source> <extension>` (the console's switch is 5c-9's, P43);
       the line is rendered only from such an attach on, until the next **Attach** *(coordinator,
       review)*.
     - **Routes, CLI, bootstrap, deploy**: none. `web/console/e2e/run.sh` adds compass 1.0, the
       tenant's, which no other spec reads.
     - **Docs**: `console.md` (the Take-backs row; the Upstreams row's Channels and counting
       confirmations; the Reports paragraph, in the server's view of a tenant), `upstreams.md` (the
       console beside the take-back, list and lift routes; "Who takes an upstream"), `attachments.md`
       (the console's attach on any source's release, who sees the document), `catalogue.md` (its one
       "the console offers no lift" now the Take-backs page, and its lift paragraph naming the page)
       *(drafting: a page the plan did not list, wrong otherwise)*, `administration/index.md` (the
       Lift and Take back rows on the Take-backs page; the Credentials row, which writes rows since
       5c-7) *(coordinator, review)*, `upgrading.md` (the section of 5c-8). Spec 0015 has its "Changed by
       0053 (phase 5c-8)" line, and the changes table its 0015 row.
     - **Tests**: unit `takebacks.test.tsx` (two pages of four and one rows, a version's three rows one
       line with two builds, a version with none, `by` as written, the second page by its cursor; the
       filter trimmed into `?source=&name=`, each filter's empty text; **Lift…** of an ADBC driver's
       version with its type, the dialog's words by the source's form (removed upstream, upstream,
       tenant), the status naming the type, the focus, the list read again; a lift emptying page two
       going back to page one; a refused lift clearing the earlier line; **Take back…** asking for
       each field (source, extension, version, reason cleared in turn), the 401-byte reason refused,
       the reason trimmed, the version's `+` kept, the status, the list read again; the type and the
       filter's start; a refusal keeping the dialog and what was typed, the earlier status cleared, the
       refusal gone at the next opening; the dialog busy (**Cancel** disabled, Escape's `cancel`
       prevented, a forced close shown again, the refusal then in it); `takenVersions` keyed by every
       part, a row differing by name only, `constructor` and `toString` among the names, the latest by
       time; the routes; the texts), `channels.test.tsx` (the card's two pages, its `tenant/channel`
       row headers and links, no count read by the card; the empty card; the removal counting two
       pages of 500 in one status line with **Remove** waiting, then its `DELETE` with `If-Match`;
       private and lazy counted, pause, sync and dry run not; a failed count said and confirmable; a
       stale count's result and failure each dropped, flushed in `act` without a fixed wait, and a new
       opening counting again; a replaced count reading no further page; a repeated cursor read once;
       `takingText`, `countsChannels`, `channelSourcesPath`), `reports.test.ts` (`attachRoute` for each
       caller and source) and `report.test.tsx` (a server administrator attaching a report on
       `upstream:core`'s release: the server's route, the kind, the note's words, the status's words
       when not listed and gone at the next **Attach**, no status before, and none at all, through a
       `MutationObserver`, when it is listed; the tenant's own source's attach on the tenant's route
       with its own note and no status; `seenBy` for a tenant's source and an upstream's). Playwright
       `takebacks.spec.ts` (root takes compass 1.0 back on the page, filters to its line, tom reads the
       mark with the reason on the entry's page in a session of his own, root lifts it, tom reads it
       available again), `distribution.spec.ts` (an upstream in bundle mode followed by acme's own
       channel epsilon: the card lists `acme/epsilon` with `auto`, its link opening epsilon's Sources
       tab, the removal's status counting it), `surfaces.spec.ts` (its "no followers" line is the card's
       empty state). **Mutation-checked** (a runner applying each mutant, the files' tests run, the file
       restored): 50 mutants of `TakeBacks.tsx`, `Upstreams.tsx` and `Reports.tsx` at the first build
       (the grouping's key parts and its Map, the latest by text or never, the builds' rows, the
       filter, the type in both routes, the version's `+`, each lift text, the trims, the dialog closed
       on a refusal, each required field and the bound, the focus, the list not read again, the status
       not cleared, each count's kind, the confirm not waiting, the stale guard, the count not reset,
       one page counted, the tab, tenants counted as channels, each part's filter, a failed count
       hidden, the card's cursor, the follow's mode, each `attachRoute` branch, the source escaped, the
       "not listed" guards, the post's route, the note), each failing a test (of the four first
       survivors, a version not required and the count not reset gained tests, an ill-made mutant was
       replaced by the status not cleared, and a redundant `!loading` went). The reviews' runner, 29
       mutants (M1 to M29), all killed after the review's tests (M4b, M5, M6, M7 and M27 among them; M17,
       another source taken for the own one, by the own-source attach test) but M16 (a build's row by
       both its platform and its body), equivalent: a row has both or neither. 19 mutants of the
       review's changes (`every`'s stop and page size, the stop never set, `Confirm`'s three guards and
       the dialog's `busy`, the page stepping back, the type in a line, an empty text, the bundle-mode
       and removed-upstream words, the status rendered for any attach, `seenBy`'s own tenant, the own
       source taken for another, the row header, the dialog's one line, the removal's words), all killed
       but the step back's `page > 0` taken as `>= 0`, equivalent: `usePaged`'s `prev` does nothing on
       the first page.
     - **Post-PR review** *(coordinator, post-PR review: no blocker)*: **Take back…** can no longer trap
       the user: while its call runs, **Cancel** (and Escape) abort it through an `AbortController`
       (`Confirm`'s new `onAbort`; `RequestOptions.signal`, which `lib/http.ts` already passed to
       `fetch`, so no `AbortSignal.timeout` was needed) *(drafting: the abort, not a timeout)*; the
       dialog stays open, keeps what was typed and says the request was cancelled and that a take-back
       the server received before the abort stands, the list read again showing it. `Confirm` without
       `busy` closes as before (a `cancel` not prevented; a `close` calling `onClose`); busy without
       `onAbort`, **Cancel** is disabled and Escape ignored; a close the browser forces while busy opens
       it again, and a close the page makes (its `open` false) closes it, busy or not. The channels'
       count also stops when its dialog closes, is confirmed or the page unmounts (`asked` counted on
       each). A page a lift emptied shows `<Loading />` while the page before is read, never the empty
       text (`emptied` without its `!loading`, which guarded nothing). `liftArrives` says a paused
       upstream fetches the version once resumed; `seenBy` the source's own tenant "while it lives".
       `api.md` and `upstreams.md` name the lift answer's `package_type`, omitted for the default.
       Tests: `confirm.test.tsx` (new: not busy, closing as any dialog by Escape, a forced close and
       **Cancel**; busy without an abort; busy with one, **Cancel** and Escape aborting; closed by the
       page while busy), `takebacks.test.tsx` (**Cancel** and Escape aborting the request's signal, the
       dialog keeping the fields and saying so, the list read again, **Cancel** closing once not busy;
       the page before held while `Loading…` shows; the paused words), `channels.test.tsx` (a count
       stopped by its dialog's **Cancel** and by an unmount, its next page unread; a failed count's line
       in `text-danger`), `report.test.tsx` (the Reports card's list read 200 a page, `every`'s default;
       `seenBy`'s "while it lives"). **Mutation-checked**: the post-PR review's runner (32 mutants: B2
       and B7 killed once its files include `confirm.test.tsx`, U2 by the failure's class, E2 by the
       default page; B1, B5, B6 and L1 rewritten for the new code, P2 gone with the guard removed) and
       21 of this round (`Confirm`'s guards and its abort, the signal, the abort's words, list and
       closing, the count's stops on close and unmount, the loading while stepping back, the paused and
       "while it lives" words, the default page, the failure's class), all killed; equivalent: the
       count's stop when a change is confirmed (the button waits for the count, so nothing is read
       after it).
9. **5c-9, the console: a tenant's area and its final sections** (about 2,400 written, 800 removed;
   after 5c-2 and 5c-3).
   - **Catalogue** (`Catalogue.tsx`' `Catalogue`, `:539`; P46, *(coordinator)*): the home keeps reading the
     sources the tenant has to do with (`homeSources`, `lib/home.tsx:36`: its own, and those its
     channels rule or follow; "until 5c" goes), so "In no channel" covers those; the source choice
     lists every source the tenant reads (`catalogueSources`), one the home did not read being read
     on demand (`GET …/catalogue?source=`), its rows offering **+ Rule**; the page's title says so.
   - **Sources** (`Sources.tsx`): the Follow form's choices searchable (`followChoices`, a
     `SearchBox`) for a server of many tenants; a channel's administrator who is not a tenant
     administrator gets **+ Rule**, with a source's names from 5c-3's read (the Follow choices,
     gated as **+ Rule** is, came with 5c-3) (spec 0041, P34) *(coordinator, review)*.
   - **Documents' visibility** (P43) *(coordinator, review)*: on an entry's page
     (`CatalogueNamePage`, `SourceSection`, `Catalogue.tsx:914`), a source not the tenant's own says
     whether its documents are shown in this tenant, with a server administrator's **Show its
     documents** and **Hide its documents** (`PUT`, `DELETE
     /api/v1/tenants/{t}/documents/{source}/extensions/{ext}?type=`).
   - **Licences** (`Licenses.tsx`' `Licenses`, `:187`): a **Package type** choice (`?type=`), as the
     server's Licences have.
   - **Limits** (`Limits.tsx`): unchanged, `channels` only (P45 dropped) *(coordinator, review)*.
   - **Pipeline** (`Pipeline.tsx`): nothing beyond 5c-1's labels (checked).
   - **The sections** (P44) *(owner, 2026-12-10)*: twelve, as `tenantSections`
     (`TenantArea.tsx:66-90`) lists them: `catalogue`, `decisions`, `channels`; `organisation`:
     `groups`, `access`, `identity`, `publisher-keys`, `blocks`, `licenses`, `limits`; `audit`:
     `events`, `stats`. `publisher-keys` is listed only while `publishers.tenant_keys` is on or the
     tenant holds a key (`useTenantKeys` and the keys' list); no id changes. Spec 0047's count and
     table are amended (this revision), and so is Design's "What goes" row of the console.
   - **Routes changed**: `tenants/{t}/documents/{source}/extensions/{ext}` gains `GET` (one entry's
     visibility row: the tenant's administrators and auditors, server administrators; `200` with the
     row, `404` without one) *(coordinator, review)*.
   - **CLI, bootstrap, deploy**: none.
   - **Docs**: `console.md`, `catalogue.md` (the home's sources), `attachments.md` (visibility in the
     console; the row's read), `licensing.md`, `api.md`, `upgrading.md`.
   - **Tests**: `home.test.tsx` (a source read on demand), `surfaces.test.tsx` (the search; a
     channel's administrator's **+ Rule**), `visibility.test.tsx`,
     `licenses.test.ts` (the type), the sections per grant and per `tenant_keys` and keys
     (`k4.test.tsx:515`, a tenant's navigation); Playwright `documents.spec.ts` (a server
     administrator shows another source's documents to acme, whose administrator reads the state, on
     a build of another tenant's own source that `web/console/e2e/run.sh` makes) and
     `catalogue.spec.ts`; the API's `TestDocumentRoutes` (the row's `GET`).
   - **Enterest**: the twelve sections its menu draws after spec 0047, `publisher-keys` absent while
     `tenant_keys` is off and the organisation holds no key; the visibility it writes shows on the
     entry's page.
   - *As built* (*implemented, 2026-12-11*; choices the plan left open are marked *(drafting)*, the
     two reviews' decisions *(coordinator, review)*: no blocker, and the post-PR review's
     *(coordinator, post-PR review)*; about 430 lines of TypeScript written and 75 removed, 50 of Go,
     1,210 in tests (1,090 of the console's, its Playwright and `run.sh` among them; 120 of Go), 90
     and 25 in the docs, the reviews' included: under the
     plan's estimate, the routes being 5b-2's, 5b-5's and 5c-3's but one):
     - **The sections (P44)**: `tenantSections` (`TenantArea.tsx`) lists the twelve with spec 0047's
       ids, `sectionIds`, and their groups', `groupIds` (`organisation`, `audit`), on `NavItem`'s new
       `id` and `sectionId`; a section's path is given beside its id, never built from it (they are
       equal today, which is no rule). Spec 0047's `menu: 'host'`, `onSections` and the rest stay its
       own pull request's *(drafting: the ids are what 5c-9 freezes)*. **`publisher-keys`** is listed
       while `useKeysListed` says so: to a tenant administrator, while the tenant's answer's
       `tenant_keys` is on, or with it off while the keys' list holds one (read only then); in a
       server administrator's view of a tenant by the same rule, P44 as written *(coordinator, review:
       the first build listed it there always, as `useTenantKeys` has a server administrator add keys
       whatever the setting; the page stays at its address, and the CLI adds keys)*; not while it is
       read, and a failed read lists it (a failure hides nothing, the page shows it) *(coordinator,
       review: both kept)*. The route stays: the page opens at its address whatever the list. A channel's administrator: Channels and Statistics; an auditor: Events and Statistics; a
       group's administrator: Channels, Groups and Statistics (unchanged).
     - **Catalogue (P46)**: the home's reads are unchanged (`homeSources`: its own source, and those
       its channels rule or follow; its comment had no "until 5c" left: checked), so the queue's "In
       no channel" covers those. The source choice offers every source the tenant reads,
       `sourceOptions` (the sources list, removed ones named "… (removed)", and any source the
       entries name besides), its first option "The sources the tenant has to do with" *(drafting: it
       read "Every source", which the home never read)*. A source the home did not read
       (`readOnDemand`: not among `homeSources`) is read when chosen, `GET …/catalogue?source=`, the
       read kept with its source so that another source's is never shown while the next is read
       (**Loading** meanwhile) *(drafting)*, its failure kept with it too *(coordinator, review)*; its
       rows are the matrix's, **+ Rule…** in each cell (none
       on a removed source, as before), and a rule set reads the home and the source again: once a
       channel's rule names it, the home reads it. **Refresh** reads both. The page's line: "The
       catalogue, as the tenant reads it: …".
     - **Sources**: the Follow form's suggestions are searched by **Find a source to follow**
       (`findSources`: a substring, whatever the case; the `SearchBox` keeping `:`), nothing listed
       until something is typed; a source found is a button that fills **Follow a source**, the focus
       then on it; none found says that a source not listed is typed *(drafting: the datalist keeps
       every suggestion)*. **+ Rule…** is a signed channel's administrators' (`perms.channelAdmin`,
       a tenant administrator among them) *(coordinator, review: kept; the plan named a channel's
       administrator who is not a tenant administrator, whose gap it fills; the API allows both, one
       gate, the catalogue's + Rule…'s)*, never a passthrough channel's, and offered once the
       channel's rules are read *(coordinator, review: a rule the channel has for the name is never
       replaced unsaid)*: `NewRuleDialog`, **Source** among the live sources (`followChoices`, read at
       the opening), **Extension** among its names in the catalogue of the channel's package type
       (`sourceNames`, `GET …/catalogue?source=&type=`, 5c-3's read, read once a source is chosen, the
       names and their failure kept with their source; another may be typed) *(coordinator, review)*,
       **Mode** (`manual` unless `auto` is chosen, as a new rule is); a rule the channel has for the
       name is said to be replaced; `PUT …/sources/{name}` (the name trimmed), `Confirm`'s `busy`, a
       refusal kept in the dialog; each opening starts afresh. A rule set, changed or cleared there
       (**+ Rule…**, **Change…**, **Clear…**, **Place…**) reads the channel's rules and the home's
       reads again *(coordinator, review)*.
     - **Documents' visibility (P43)**: `DocumentsShown` on an entry's page, for a source not the
       tenant's own (`ownSource`), to the callers who read the row (`perms.canAudit`; on the entry
       page a tenant administrator, an auditor who also administers a channel, a server administrator;
       a channel's administrator reads none and is shown none), in a group "`<source>`'s documents":
       `GET …/documents/{source}/extensions/{ext}` (`404`: not shown), the read and its failure kept
       with the path, so another entry's state is never acted on while this one's is read
       *(coordinator, review)*; one persistent `role="status"` saying the state ("Its documents are
       shown in acme: set by …, <when>." or "… not shown in acme: a tenant sees another source's
       documents once a server administrator shows them to it."), or why it could not be read. A
       server administrator's **Show its documents** asks first, a `Confirm` naming the tenant and the
       source and saying that the tenant's members read the documents and a later hide cannot take
       back what was read (`showWords`), then `PUT`; **Hide its documents** is one click, `DELETE`
       *(coordinator, review: the first build had no confirmation, as either undid the other; a show
       cannot be undone for what was read)*. Each is offered once the state is known, through
       `useAction` (the dialog `busy`), the row read again; a refusal is shown in the dialog, or in the
       group for a hide; after a change that went through the focus is on the status (the button
       pressed goes), moved in an effect that runs after the dialog's own, whose close gives the focus
       back to the button, and the page's **Reports** card is read again (`reread`) *(coordinator,
       review)*. The Reports card's line after an attach about another source names
       **Show its documents** beside the command.
     - **Licences**: a **Package type** field with **Show**, as the server's, the type trimmed when
       chosen: the list and the licence keys of that type (`typedPath`), a licence's changes naming it
       (`licensePath` adds `type` from its `package_type`), an import into it (`importPath`'s `type`),
       the cards' titles naming it *(drafting)*; the choice stays while the list is read or failed. Each
       read, and its failure, is kept with its type, **Loading** while the type shown is read (the
       import card unmounted meanwhile), so a change or an import never meets another type's rows or
       ETags *(coordinator, review)*.
     - **Limits** unchanged (P45 dropped); **Pipeline** nothing beyond 5c-1's labels (checked).
     - **The route (P43)**: `GET tenants/{t}/documents/{source}/extensions/{ext}[?type=]`, `audited`
       as the list; `attachment.Service.TenantDocumentsOf`: `Allow(audit, Resource{Tenant})` (the
       tenant's administrators and auditors, a server administrator), the tenant and the source
       resolved as a write resolves them (`resolveVisibility`, now shared with `visibilityScope`: any
       source's form, a removed one's too; an unknown source `404`, an ill-formed one `400`),
       `store.TenantDocumentsOf` (`ErrNotFound` without a row); the answer the list's member, `source`
       by its label whichever form the path named; an unknown tenant's, upstream's, removed upstream's
       id or name answers as no row does, byte for byte (no oracle). The audit registry lists it as a
       read. The plan's route, confirmed by the reviews *(coordinator, review)*.
     - **CLI, bootstrap, deploy**: none. `web/console/e2e/run.sh` makes tenant orbit, its own source
       holding lens 1.0 in no channel.
     - **Docs**: `console.md` (the twelve sections and their ids, who has which, **Publisher keys**
       listed; the Catalogue's source choice; the entry page's documents line and switch; the Sources
       tab's search and **+ Rule…**; Licences' type; the Reports paragraph), `catalogue.md` (the home's
       sources and the choice read on demand; the sources list's readers in the console; the entry page
       and the Sources tab), `attachments.md` (the row's `GET`; the console's switch and its
       confirmation; who reads the row on the entry page), `licensing.md` (the console's type),
       `api.md` (the row's `GET`, its `400`s), `configuration.md` (`publishers.tenant_keys` and the
       section) *(coordinator, review)*, `upgrading.md` (the section of 5c-9), without phase tags. Specs 0011, 0015, 0033, 0041 and 0047 have their "Changed by 0053 (phase 5c-9)"
       lines, and the changes table its 0011, 0015, 0031/0033 and 0041 rows and a 0047 row.
     - **Tests**: the API's `TestDocumentRoutes` (the row's `GET` to a tenant administrator, an
       auditor and a server administrator, `404` before the row, after its `DELETE`, another tenant's;
       an unknown name, tenant, upstream and removed upstream's id answering byte for byte as no row;
       `400` for a form that is no source's and an unknown type; the default type named; a typed row
       of a registered type, read with its type only; `404` to an install holder, a channel's and an
       extension's administrators and a server user, `401` to another tenant's administrator); the
       attachment service's `TestDocumentVisibility` (the read by a server administrator and the
       tenant's administrator, refused to another tenant's administrator and auditor and to nobody; a
       tenant's own source's row none; an unknown source; an auditor's read by the upstream's name and
       by its id; a typed row its own); the store's `TestTenantDocuments` (one row by tenant, type,
       source and name, none of another, none once cleared); the console's `k4.test.tsx` (spec 0047's
       table as a literal, ids and groups in order, the paths, the badge; each grant's ids; the keys
       listed while `tenant_keys` is on reading no keys, with it off only while a key is held, on a
       failed read, not while read, by the same rule in a server administrator's view, never to a
       channel's administrator; a tenant administrator's navigation without **Publisher keys**),
       `home.test.tsx` (every source offered; the home's one read; a source read on demand, its rows'
       **+ Rule…**, the queue unchanged, a rule set reading both again, a home source filtered and not
       read; `readOnDemand` and `sourceOptions`; a failed read; another source's read, and a failure,
       not shown while the next is read, a removed source's rows offering no rule; **Refresh** reading
       both), `surfaces.test.tsx` (`findSources`; the search filling the form and taking the focus, a
       mark refused, a colon kept; a channel's administrator's **+ Rule…**: the live sources, a
       source's names, the replaced rule said and not for a name without one, the trimmed `PUT` and
       its mode, the list read again, a fresh opening; a refusal kept; none for another channel's or an
       extension's administrator, nor on a passthrough channel; none until the rules are read; the
       names kept with their source and read of the channel's type; the home read again after a rule
       is set, changed and cleared), `visibility.test.tsx` (new: the words; a server administrator's
       show after its confirmation (Cancel sending nothing) and hide at once, the focus, the Reports
       read again, each source's own state; a tenant administrator's state without a switch; a failed
       read; a refused show kept in its dialog while the row read again says shown, a refused hide,
       the focus left; another entry's state offering no switch while this one's is read; a channel's
       administrator reading none; an auditor), the licences' (`licensePath` with a type, `typedPath`,
       `importPath`; the tenant's page by type: the reads, the titles, a change naming the type; no
       other type's rows, keys or import while a type is read; a type's failure keeping the choice; an
       import naming it), `report.test.tsx` (the line's words); Playwright `documents.spec.ts` (the
       server writes a report about orbit's lens; tom sees "not shown" and, the Reports card read, no
       report; root, in the server's view of acme, shows orbit's documents through the confirmation,
       the status taking the focus and the report listed; tom reads "shown" and the report; root hides
       them and both read them gone) and `catalogue.spec.ts` (tom chooses `tenant:orbit`, read on demand, its row's **+ Rule…**
       naming the source; prod's Sources tab: the search filling the follow form, **+ Rule…** listing
       lens among orbit's names; nothing saved).
     - **Mutation-checked** (a runner applying each mutant, the files' tests run, the file restored):
       54 mutants of `Catalogue.tsx`, `Sources.tsx`, `TenantArea.tsx`, `Licenses.tsx`, the service,
       the store and the route (never or always read on demand, the options from the entries only, the
       read not keyed by its source, Refresh or a rule set not reading the source again; the
       visibility line to tenant administrators only, on the tenant's own source, any error as "not
       shown", a switch for anyone or while the state is unknown, show and hide swapped, the focus not
       moved or moved on a failure, no read after a change; **+ Rule…** to tenant administrators only,
       to anyone or on a passthrough channel, `auto` by default, the names unsorted, a row without a
       source said replaced, the name untrimmed, the dialog kept or the list not read after a save, an
       opening keeping the name; the search by case or by prefix, no focus, a colon refused; the keys
       always listed, read by a server administrator, hidden on a failed read, read while the setting is
       on, listed while read, read for a channel's administrator; a group's id or a section's id
       changed; the type ignored in the list, the keys, a licence's path or an import, or left
       untrimmed; the row's read by a server administrator only, by anyone, by any tenant's auditor;
       the route a server administrator's; the store's read ignoring the type, the tenant or the
       source, or no row as none; the label stored), each failing a test. The first run's six
       survivors: (1) the names not filtered by their source: the filter went, the API answering
       `?source=` by that source alone; (2) a name without a rule said to be replaced: a test of such a
       name; (3) a failed read of the setting hiding the section: the test answers the keys' list, so
       only the setting's failure lists it; (4) the type not trimmed at the choice: the paths' second
       trim went, so the choice's is the one; (5) the row's read without the service's own check (the
       route's rule gates it too): `TestDocumentVisibility` reads it as each principal; (6) a section's
       path built from its id: equivalent, as expected (equal today). **The reviews' changes**
       *(coordinator, review)*: 18 mutants (a server administrator's view listing the keys always,
       **Show its documents** without its confirmation, **Hide its documents** asking too, the row not
       kept with its path, the Reports not read again, the focus moved in the call's answer before the
       dialog closes (the tests' dialog gives the focus back at its close, as a browser does), the
       dialog kept open after a show or closed on a refusal, the on-demand failure, the licences and
       the keys not kept with their source or type, **+ Rule…** before the rules are read, the names not
       kept with their source or read of the default type, a change or **+ Rule…** not reading the
       home, the channel's type not passed to its Sources tab, the row's route open to any principal of
       the tenant), each failing a test but the last, equivalent as expected: the service's own check
       answers the same `404` (`TestDocumentVisibility` holds it). A first build's mutant, the import
       card kept across types, survived as equivalent under the Loading gate, so its `key` went. The
       first set, run again on the revised code (53 mutants, the server administrator's read of the
       setting gone with decision 1), fails a test each but the path built from its id.
     - **Post-PR review** *(coordinator, post-PR review: no blocker, one regression of the review
       round)*:
       - **The keyed reads load again after a new sign-in.** The review round turned five reads'
         failures into resolved values (the catalogue's source read on demand, an entry's documents
         row, the Licences' list and keys of a type, the rule dialog's names), so `useLoad`'s error was
         never set and its epoch retry skipped them. One helper, `useKeyedLoad(key, f, deps)` in
         `lib/context.tsx`, reads through `useLoad` with the key among the dependencies, keeps a
         failure a rejection (`KeyedFailure`, its key with it) and answers the data and the error only
         while the key is the one they were read for; the five use it.
       - **A documents refusal is the dialog's and the entry's**: shown in the dialog only while it is
         open, forgotten when the dialog closes (Cancel, Escape, the close) and when the entry's path
         changes; a refused **Show** whose read again says shown closes the dialog, the focus on the
         status. A **Show** that went through closes it even when the read again fails.
       - **Tests**: `lib/keyed.test.tsx` (new: a key's data and failure for that key only, none while
         its read is on its way; a failure read again at a new sign-in, a success not); the review's
         probe as `visibility.test.tsx`'s and `server-licenses.test.tsx`'s epoch cases (a failure,
         the epoch moved, a read that succeeds); `visibility.test.tsx`'s refusals (in the dialog only,
         forgotten at Cancel and at another entry, a Show's dialog closed by a read saying shown, a
         Hide's refusal never in a new Show's dialog, the dialog held while its call runs: Cancel
         disabled, Escape prevented; a Show that went through with its read failing); the licence
         keys' failure in the keys' card and in the import's entries; `surfaces.test.tsx` (no `?type=`
         for the default type; **Place…** reading the home again); the API's `TestDocumentRoutes` (an
         administrator of `geo` itself, in every channel, answered as no row; another tenant's
         administrator's `401` its own line).
       - **Mutation-checked**: the review's mutants on this code, 35 (the helper's key, failure and
         dependencies; the five reads' keys; the keys' failure in both cards; **+ Rule…**'s gate, the
         default type, the channel's type, **Place…**, the names' type; the documents' row, the
         confirmation, the focus, the Reports read, the busy dialog, the refusal's place and its
         forgetting, the dialog closed by the read; the keys' rule; the row's route widened to the
         attachments' readers), each failing a test but the last, equivalent as expected: the
         service's own check answers the same `404`. The first set and the review round's, run again,
         fail a test each but the equivalents named above (their mutants of the five reads' keys are
         now the helper's and the keys', above).

**Into spec 0051's pull requests** *(owner, 2026-12-10)*. The `deploy/` files are rewritten in one
pass, with 0051's own changes to them, and every docs page's history goes in one pass, with 0051's
single-tenant form (its PR 6), beside the pages each 5c pull request changes for its behaviour:

- **0051's PR 2** (before 5c-5): the single-tenant core and the bootstrap's tenant rule. The CI
  configurations that use several tenants or the long form declare `serve.multi_tenant: true`: the
  kind job (`deploy/helm/kind/values.yaml`), `web/console/e2e/run.sh`'s configuration, the air-gapped
  page's (`website/docs/deployment/air-gapped.md`, whose blocks `deploy/air-gapped/test.sh` runs),
  and Terraform's `examples/trial.tfvars` (`deploy/aws-ecs`, `deploy/gcp-gke`). The Bicep template
  (which `deploy/azure/managed-app-live.sh` deploys) sets `serve.default_tenant` to its section's
  tenant, so a Marketplace install is single-tenant under the customer's name (P49, *(drafting)*);
  5c-5's `TestTemplateBootstraps` holds it from then on.
- **0051's PR 3** (its grammar, the chart's notes and the scripts), with 5c's scripts:
  - **Helm**: `deploy/helm/kista/templates/NOTES.txt`'s first administration adds `ka channel follow
    prod tenant:acme` (in 0051's grammar); no value (`config` passes a `bootstrap` through);
    `deploy/helm/tests/pass/bootstrap.yaml`, a configuration with the section, which `chartcheck`
    loads.
  - **kind** (`deploy/helm/kind/run.sh:277-300`, `values.yaml`; P48) *(coordinator, review)*: the
    DuckDB version read before `helm install`; the first administration a bootstrap section in a
    values file `run.sh` writes with it (the version, tenant acme, prod signed with
    `bao:ext-prod:v1` following `tenant:acme` with `rules: [{name: loadable_extension_demo, source:
    "tenant:acme", mode: manual}]`, the k8s issuer, alice's install grant), applied by `kista serve`
    on two replicas under the lease; `catalogue add` then places httpfs by the follow, and the private
    `loadable_extension_demo` is placed by hand under its manual rule; `release place acme/k8s …`
    stays for the k8s channel.
  - **The live recipes** (`deploy/aws/recipe-live.sh:343-352`, `:485-490`,
    `deploy/gcp/recipe-live.sh:197-201`, `deploy/azure/recipe-live.sh:203-207`; P48): prod follows
    `tenant:acme`, the `releases/place` calls go (a publication placed at its arrival), and a second
    run finds what the first made (a follow set again, the same body published again: `200`); changed
    once, with 0051's grammar, and run live once (the owner's leave for a live run is asked
    separately).
- **0051's PR 6** (the docs in the single-tenant form, the templates), with 5c's templates and the
  docs' history:
  - **Bicep** (`deploy/azure-container-apps/main.bicep:87-88`, `:344-355`; P49) *(coordinator,
    review)*: `bootstrapSection` passes `upstreams`, `credentials` and `publisher_keys` when present,
    and the channel's `follows`, `rules` and `hold` (through `union`, as now); `:351` passes `tenant`
    only when the parameter has one, and `channels` only with a `channel`: a section without a tenant
    naming the channel, the issuer and the grants is `T`'s on the single-tenant server the template
    makes (0051's rule), as the Marketplace form writes it once its tenant-name field goes (0051's
    own) *(drafting)*; the parameters' descriptions give the shape, without phases.
  - **The Marketplace package** (`deploy/azure-marketplace/createUiDefinition.json`, `build.sh`):
    unchanged by 5c; its section stays valid (`bicep build`, arm-ttk, `TestTemplateBootstraps`).
  - **Terraform** (`deploy/aws-ecs`, `deploy/gcp-gke`; P47) *(coordinator, review)*: beside 0051's
    `host_repository`, a `bootstrap` variable (YAML, empty by default) rendered into the
    configuration as `client_key` is (`main.tf`'s `config` merge), the recipe's channel key put into
    each signed channel that names none, as Bicep does (`main.bicep:345-347`); each
    `tests/plan.tftest.hcl` with and without it; `examples/trial.tfvars` showing a tenant whose prod
    follows `tenant:acme`; `deploy/aws-ecs/README.md` (`deploy/gcp-gke` has none).
  - **Docker smoke** (`deploy/docker/smoke.*`) and **air-gapped** (`deploy/air-gapped/test.sh`):
    unchanged but for 0051's own.
  - **The docs' history** (P50): about 200 lines naming spec 0053 or its phases in 22 pages outside
    `upgrading.md` (`grep -c 'spec 0053'` at `1845e6fc`: `upstreams.md` 31, `api.md` 25,
    `observability.md` 21, `security.md` 17, `administration/commands.md` 15, `catalogue.md` 13,
    `console.md` 12, `publishing.md` 10, the rest fewer), and the six split across lines
    (`publishing.md:94`, `upstreams.md:542`, `security.md:294`, `:478`, `observability.md:215`,
    `administration/tenants-and-channels.md:249`), say what is, with no phase, "since", "before" or
    "until"; `upstreams.md:755`, `:761`, `static-repository.md:16` and `duckdb.md:38` ("a later
    phase") say what is now; `publishing.md:237`'s "the tenant's catalogue" goes; the deployment
    pages and `getting-started.md` (prod following the tenant's own source; a placement by hand as
    the manual rule) with them. A link to a spec stays where a page sends the reader to the design.

**Order and CI.** 5c-1, 5c-2, 5c-3 and 5c-4; spec 0051's PR 2; 5c-5 and 5c-6; 5c-7, 5c-8 and 5c-9
(5c-8 after 5c-2, 5c-9 after 5c-2 and 5c-3); then 0051's PR 3, its PR 4 (after spec 0047's code) and
PR 5, and its PR 6 last. CI stays green after each: no 5c pull request touches `deploy/` (5c-5 and
5c-6 change no member the Bicep template, the Marketplace form or `managed-app-live.sh` writes, and
`TestTemplateBootstraps` holds them to it; no chart value or Terraform recipe has a bootstrap until
0051's PRs 3 and 6); the kind job and the live recipes run commands until 0051's PR 3, none of which
5c-1 or 5c-4 changes, and from 0051's PR 2 say `multi_tenant` (the kind job's values, the AWS and GCP
live recipes' values and tfvars) but the Azure live recipe, whose template takes a `multiTenant`
parameter in 0051's PR 6: until then it fails at its tenant (`POST tenants` of `acme`, `409`)
*(coordinator, review of 0051's PR 2)*; the air-gapped page's `ci=` blocks name no changed command, and 0051's PR 6
keeps them and `publishing.md`'s CI recipe (`TestPublishRecipe`) runnable; the docs build refuses a
broken anchor (`onBrokenAnchors: 'throw'`), so a pull request renaming a section moves its links; the
console's Playwright suite moves with each console change.

**Sizes** *(coordinator, review)*: about 20,800 lines written and 6,700 removed in 5c's nine, tests,
console and docs counted; besides, about 1,800 written and 1,300 removed for the deploy files in
0051's PRs 3 and 6, and 450 and 900 for the docs' history in its PR 6. The first estimates (7,300
and 3,200) were a third to a quarter of 5b's record (5b-1: 2,200 planned, about 7,000 built).

**What a tenant reads (from 5c)**: as from 5b-5, and a channel's administrators, of a channel of
any package type, read every entry's names, summary, icon, metadata, versions and builds, with the
rules and placements of their channels only (P34; an `admin` grant of one type: that type's
channels); a removed source is named by its form, `upstream-id:<id>` or `tenant:<name>`, and a
deleted tenant's entries are read while the sources list names it (P30, 5c-1).

**Enterest's one-step move, from 5c** (adds to 5b's; its repository's, not a design): a removed
upstream is `upstream-id:<id>` and a deleted organisation's source `tenant:<name>` in every answer
and event, so `internal/worker/watch.go:724-748`'s comparisons of `source` take those forms, and
`?outcome=blocked` is `400` *(5c-1)*; the removed-command hints go while its e2e still runs `release
add`, `publisher …` and `tenant distributor-hold` (`upgrading.md` maps each to what is) *(5c-1)*;
`internal/worker/counts.go` and `internal/kista/distributorstats.go` are rewritten on `GET
/api/v1/stats/downloads?source=…` in place of `DistributorDownloads` (days summed to ISO weeks, public
as `count − authenticated`, its own anonymity floor) *(5c-2, owner)*; a build is published with the
server token on the tenant route, `POST /api/v1/tenants/{organisation}/catalogue/extensions/{ext}/builds`,
when Enterest does not sign with the organisation's key (no second route: P32, owner), and such a
build carries no key fingerprint, so a key's `take_back_since` never takes it back; the channels
taking an upstream (those following it, ruling its names or holding its releases) at `GET
/api/v1/upstreams/{name}/channels` *(5c-2; renamed from `…/followers` in its review)*; its
"Connect your own kista" prints the paste block's syntax (5c-7) and may print a bootstrap section
*(5c-6, 5c-7)*; the twelve sections its menu draws after spec 0047, `publisher-keys` listed only while
`tenant_keys` is on or the organisation holds a key *(5c-9, owner)*. In its repository besides:
`e2e/orgplans_test.go:18`'s limits pattern (the limits' answer names `channels` only); its kista pin is
487 commits behind `1845e6fc`, so the move reads `upgrading.md` from the pin on. From spec 0051's PR 2
*(coordinator, review)*: `serve.multi_tenant: true` in its kista's configuration, in the same change
that moves the image (the older loader refuses the key), and its organisation form refusing `livez`,
`v2`, `auth`, `oauth`, `login` and `assets` as kista refuses them (`400`).

**For the developer kit**: nothing changes; `kista_publish.py`'s routes and answers stay.

**Changes to earlier specs, as each pull request lands**: 0010 (the read by source), 0013 (the
chart's notes), 0015 (the console's server pages and a tenant's sections), 0020 and 0024 (the
bootstrap's shape; Terraform's variable), 0041 (a channel's administrators read the catalogue); and,
amended in this revision: 0047 (twelve sections), 0049 (the paste block; PR 3's screens are 5c's),
0050 (the paste block's printer), 0051 (its status, its grammar table, the bootstrap's rule, its PRs 2,
3 and 6).

**The points**, each with its decision; none is open:

29. **P29** *(coordinator, review)* Nine pull requests in 5c, recalibrated to 5b's record: the server's
    reads apart from the channel administrators', the bootstrap's one rewrite in two, the server's
    console in two; the deploy files and the docs' history in spec 0051's PRs 3 and 6 *(owner,
    2026-12-10)*.
30. **P30** *(coordinator, review)* Q13 in 5c-1 as proposed: one routable label everywhere;
    `SourceLabelsOf` returns `Removed`, so the compiler finds each caller that read liveness from the
    map, each mutation-tested; events labelled from the resolved source when written; a deleted
    tenant's builds reached by a server administrator, and by a tenant's principals while listed.
31. **P31** *(coordinator, review)* The hints go; `?origin=` keeps its refusal; `purge_held`'s own
    refusal goes, the generic one answering it.
32. **P32** *(owner, 2026-12-10)* No second builds route: the server token publishes on
    `tenants/{t}/catalogue/extensions/{ext}/builds`; an upstream source gets builds only by its fetch
    or a bundle; such a build carries no key fingerprint, so `take_back_since` cannot take it back.
    Design ("Sources") and the Decisions' sentence are amended.
33. **P33** *(owner, 2026-12-10)* `GET /api/v1/stats/downloads` is the server administrators', API
    only, aggregated in SQL by the asked dimensions before the row bound; `source` omitted (grouped by
    source) or repeated; `tenant` a dimension; `maxStatsDays` and `maxStatsRows` the API's bounds;
    Enterest's own anonymity floor.
34. **P34** *(coordinator, review)* As proposed, with the metadata's `GET` and the icon opened to a
    channel's administrators (`manage: true` kept), the `404`s of an install-only principal and an
    extension's administrator mutation-tested, and the Follow choices gated as **+ Rule** is.
35. **P35** *(coordinator, review)* As proposed, a removed upstream's followers by `upstream-id:<id>`,
    no `?type=`; built as `GET /api/v1/upstreams/{name}/channels` *(coordinator, review of 5c-2)*.
36. **P36** *(coordinator, review)* As proposed; `credential set` keeps what a flag left out names;
    `documents <tenant>` in spec 0051's grammar table.
37. **P37** *(coordinator, review)* As proposed; holds before follows and rules, tested; the
    passthrough refusal says to add `visibility: public`; `omitempty` kept, so only a section with
    upstreams changes its digest; `Accept` and `Rearm` of a server's section at the server.
38. **P38** *(owner, 2026-12-10)* Replaced by spec 0051's rule for a section without a tenant (5c-6).
39. **P39** *(coordinator, review)* Rows, as proposed; the trap of changing a credential after the
    apply documented.
40. **P40** *(coordinator, review)* A channel's `hold` in the bootstrap, applied before its follows and
    rules.
41. **P41** *(coordinator, review)* As proposed; `-rearm` adding a removed key again documented; an
    `expires` in the past refused; `365d` the CLI's `<days>d` form. Superseded in 5c-6
    *(coordinator, review of 5c-6)*: `lifetime`, a Go duration counted from the apply (`8760h`), as
    `limits.ceilings.publisher_key_lifetime` is; an expired key the tenant holds is `same`; a key
    removed as stolen (`take_back_since`) is never added again while its event is kept.
42. **P42** *(coordinator, review)* As proposed, and the Reports card lets a server administrator
    attach on any source's release (5c-8).
43. **P43** *(coordinator, review)* As proposed, with a `GET` of one entry's visibility row.
44. **P44** *(owner, 2026-12-10)* Twelve sections, `publisher-keys` its own, listed only while
    `tenant_keys` is on or the tenant holds a key; no id changes; Design's row and spec 0047 amended.
45. **P45** *(coordinator, review)* Dropped: Limits stays `channels` only, no `catalogue_bytes`.
46. **P46** *(coordinator)* The home reads the sources the tenant has to do with (`homeSources`), and
    any other on demand; "In no channel" covers the former.
47. **P47** *(coordinator, review)* A `bootstrap` variable in the Terraform recipes (0051's PR 6), the
    recipe's channel key put into each signed channel that names none, as Bicep does.
48. **P48** *(coordinator, review)* The kind job through a bootstrap, its private build under a manual
    rule, `release place` kept for k8s, the version read before `helm install`; the live recipes
    changed once in 0051's PR 3, re-runs guarded, run live once.
49. **P49** *(coordinator, review)* The Marketplace form unchanged by 5c; Bicep (0051's PR 6) passes
    the new sections, and a section without a tenant as 0051's rule reads it (`:351`, *(drafting)*).
    Between 0051's PR 2 and PR 6 the Marketplace's section, whose tenant need not be `main`, stays
    valid: in 0051's PR 2 the Bicep template sets `serve.default_tenant` to the section's tenant, so a
    Marketplace install is single-tenant under the customer's name *(drafting)*.
50. **P50** *(owner, 2026-12-10)* The docs' history in spec 0051's PR 6.
51. **P51** *(owner, 2026-12-10)* Replaced: spec 0051 in the same pass (its PR 2 before 5c's
    bootstrap; 5c's scripts in its PR 3, its templates and the docs' history in its PR 6).
52. **P52** *(coordinator, review)* Spec 0049's end-to-end case in 5c-6, hermetic.
53. **P53** *(coordinator)* A credential row's stored last check and `state.md`'s per-replica token
    sources are out of 5c: the card shows this session's check. A stored last check is additive later
    (new members of the credential's answer), so the frozen API is unaffected.
54. **P54** *(coordinator)* The paste block is a JSON object (`prefix`, `keys`, optional `token_url`
    and `client_id`), unknown members ignored; Enterest prints JSON, and kista parses it. An optional
    `v`, 1 when left out, any other refused *(coordinator, review of 5c-7)*.

## Security

- **A tenant can no longer** add an upstream or a credential, put a build into a channel that
  no source brought, or lift a take-back: only a server administrator lifts one (the Decisions;
  *(coordinator, review of 5b-1)*).
- **A tenant sees** every catalogue name, summary, icon, version and **every source's name,
  tombstones included**: in the hosted kista, organisations' names. Accepted. A document only
  by the three rules. Never another tenant's channels, rules, releases, licences, visibility,
  blocks, keys, grants, people, statistics or events, nor who took a build back (`by`); a
  take-back's `reason` goes with its mark, to every tenant and to a mirror's administrators
  *(owner, 2026-12-09)*.
- **`private` is not a wall between tenants.** Any tenant can take a private build into its
  channel and serve it to its `install` holders. It cannot serve it publicly: only the build's
  source may release a private build as public. A paid build is protected by its licence; the
  threat model is the honest user (spec 0012).
- **A follow trusts its source with any name.** Accepted: a channel that follows a whole source
  serves whatever that source names, `httpfs` included.
- **A stolen publisher key.** Its builds reach other tenants' channels only through their
  rules, after their delay, and are taken back once. Its builds' licence keys count only once a
  build is released in a channel (phase 4d), so the delay covers them too. An upstream's build's
  keys count once it lands in the catalogue: its bytes are its source's, verified by the source's
  signature at intake, so no stolen publisher key is involved; they stop counting once the
  build is taken back here or its body blocked in the tenant (a remote's yank or block is not
  applied, *(owner, 2026-12-09)*). Its metadata, icons and documents reach
  every tenant's view of the catalogue at once. Accepted; a server administrator corrects them.
  A key takes nothing back (it only publishes); its removal with `take_back_since` takes back
  every version it published since a time *(coordinator, review of the plan of phase 5b)*.
- **An upload by hand** is a tenant administrator's, never an extension administrator's or a
  `publish` holder's (the verb goes in phase 5b-1); a CI identity publishes with a key, a signed
  request *(coordinator, review of the plan of phase 5b)*.
- **Residual leaks, accepted.** A lazy fetch's time tells whether another tenant asked first.
  A first install answers `200` or `503`, never `404`, while its build is coming or already in the
  catalogue (another tenant's ask or a run brought it): `503` until the request's offer places it
  in the asking channel *(coordinator, review of 5b-6)*.
- **A manual rule on a lazy upstream asks too** *(coordinator, review of 5b-6)*: a first request of
  the name fetches the cell into the catalogue though the channel places nothing (its retry is
  answered as any miss); the builds landed so count toward the upstream source's backlog, shared by
  every tenant, which the operator bounds with `catalogue.max_bytes`.
- **The server administrator holds** every upstream, credential and take-back, writes
  licences, visibility and reports, and may change a passthrough channel's upstream under it:
  the channel then fails closed.
- **Storage isolation between tenants goes** (spec 0005): one domain.
- **What bounds a source's rows** *(coordinator, 2026-12-08, review of phase 5a-1)*: with
  `catalogue.max_entries` gone, a source's builds placed nowhere are bounded by
  `catalogue.max_bytes`, so their count by `max_bytes` over the smallest body the intake accepts (a
  checked extension file of a few KiB): roughly 10^5 rows at 1 GiB and 10^7 at the 100 GiB default
  (estimates, not measured); the rate they arrive at by the upload slots (`publish.max_per_principal`,
  `publish.max_per_tenant`) and the API's rate limit (`serve.api_rate`); a mirror's by its cells'
  caps. Released builds are held by the channels' releases, which their own limits bound, and
  count nothing toward `max_bytes` (the backlog is the builds no release holds) *(coordinator,
  review of 5b-1)*. A shared upstream's backlog is shared: what one tenant's lazy asks land fills
  the backlog every tenant's channels draw from, and its least recently used trimmed builds are
  evicted first *(coordinator, review of the plan of phase 5b)*.
- **What bounds `taken_back` rows and tombstones** *(coordinator, review of 5b-1)*. A take-back
  writes a row per build of the version and one for the version; on the tenant's route the version
  needs a build in the source (a tombstone counts), so a tenant's rows are bounded by its builds,
  which the upload slots and the API's rate limit bound (as above), and a purge leaves a tombstone
  per build it purges. Only a server administrator takes back a version that has not arrived (a
  row with no build). Neither rows nor tombstones count toward `max_bytes`; they are small, and an
  operator bounds them by the same rate limits. Accepted.
- **A take-back binds one source** *(coordinator, review of 5b-1)*. It refuses the version, and the
  bodies taken back, from that source only: the same bytes published by another tenant, or brought
  by another upstream of the same repository, are that source's. Banning bytes in a tenant's
  channels whatever their source is a block, the tenant's. Since 5b-6 only a server administrator
  adds an upstream, so a second upstream of a repository is the server's own choice.
- **Fail closed.** A taken-back build is served nowhere and its version never returns. No rule,
  nothing served. A migration refuses a store that is not clean.

## Testing

- The store suite on three dialects: the two clean-store refusals; `TestReapCompleteness`; the
  trim on upstream sources only; a full catalogue refusing intake; a take-back surviving trim
  and purge; a purge refused under a release; source names among live rows.
- Go tests: a second tenant reads the catalogue and none of the first's rows; a tenant writes
  only its own source, never a `report`, never over a server-written document; a build is
  released only by a rule; a private build released public only by its source's tenant; a
  tenant's purge and deletion free no build; a take-back reaches every tenant and skips a
  deleting one; a taken-back version refused at intake; the three document rules; no documents
  in a public view; a tenant's licence winning over a server row while it counts; precedence of rules;
  passthrough's checks and its fail-closed event; licences and visibility surviving a source's
  removal.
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
| 0009 | An upstream is the server's, without a home channel; shadows go; pull shares and the host gate (`upstreams.max_per_host`) are settings (phase 5a); an upstream's name is unique among the server's live upstreams, `upstream:<name>` on every route, a removed one `upstream-id:<id>` (phase 5b-5); a server administrator's at `/api/v1/upstreams…`, its own lock, its arrivals placed at once in passthrough and asking channels only, followed by any tenant (phase 5b-6); the channels of any tenant that take it, at `GET /api/v1/upstreams/{name}/channels` and `upstream channels` (phase 5c-2); `upstream credentials` is `credential list` (phase 5c-4); the bootstrap's upstreams name no channel, a channel naming the upstreams it follows or rules, a passthrough channel its one (phase 5c-5) |
| 0010 | Source events are server events; the read by source; an upstream's, a bundle's and the relay's events are the server's, `follow.unfit` and `follow.fit` a tenant's (phase 5b-6); an event's `source` is the source resolved, by the form that reaches it, written when the event is (phase 5c-1); the daily pass keys installers by the release's stored source, and every event of a source names it as resolved, `follow.*` and `source.set` included, an upstream's removal with `upstream-id:<id>` (phase 5c-1); the read by source, a server administrator's `GET /api/v1/stats/downloads` across tenants, aggregated before the row bound (phase 5c-2) |
| 0011 | Feeds, statements, attestation keys go; documents are a source's, written by the source or the server, seen by the three rules, none in a public view (phase 5b-2); `?source=` names any source (phase 5b-5); a document's source by its form for every caller, a deleted tenant's `?source=` while listed, one naming no source the caller reads an empty list (phase 5c-1); `kista admin attachment` names a source and acts on the server's scope, `documents list/set/clear` the visibility rows (phase 5c-4); one entry's visibility row read with `GET …/documents/{source}/extensions/{ext}`, the console's **Show its documents** and **Hide its documents** on an entry's page (phase 5c-9) |
| 0012 | The relay and usage forwarding go; licences travel in the index; an upstream's licences are server rows, a tenant's own row of the entry winning in it while it counts (phase 5b-3); every tenant's candidates, verified server-wide, told in every tenant serving the entry (phase 5b-6) |
| 0013, 0020, 0024 | Chart values, recipes and bootstrap express rules, follows and the tenant's keys; until 5c a section's upstreams are sugar for a server upstream and its follow (phase 5b-6); a section's upstreams are the server's and name no channel, a channel naming what it takes: a signed channel's `hold`, `follows` and `rules`, a passthrough channel's `upstream` (phase 5c-5); the server's credential rows (`credentials`, signed by `upstreams.client_key`, made once) and the tenant's `publisher_keys` (`lifetime` a Go duration from the apply), a section of `credentials` alone the server's, `publisher_keys` a tenant's part (phase 5c-6) |
| 0014 | An import is the server's; an export carries the channel's index; feeds go; uploads, imports, a plan and an export name no tenant, and an export carries an upstream source's server rows, a channel's the licences its tenant serves (phase 5b-6) |
| 0015 | The server's Credentials page writes credential rows (**+ Credential**, **Change…**, **Remove…**, **Check now**, a saved row checked at once, this page's checks only); **New upstream** parses the paste block; an upstream's last run and cells say a credential row's outcome (phase 5c-7); the server's **Take-backs** page (every source's, a version's rows as one line, **Lift…**, **Take back…**), an upstream's **Channels** and the confirmations counting them, a server administrator attaching on any source's release (phase 5c-8); a tenant's twelve sections with spec 0047's ids, **Publisher keys** listed while `publishers.tenant_keys` is on or the tenant holds a key; the Catalogue's source choice read on demand; an entry's documents shown or hidden; a channel's **+ Rule…** and the Follow search; the Licences' **Package type** (phase 5c-9) |
| 0016 | The collector is server-wide; the trim is upstream sources' only; a build's purge is refused under a release and keeps a tombstone; `catalogue.max_bytes` bounds a source's backlog, the builds no release holds (phase 5b-1) |
| 0019 | The reaper deletes a tenant's rows only; its source stays, removed. A tenant's name is still never reused (the owner, 2026-12-08); its upstream, bundle and upstream-metadata steps go (phase 5b-6); a deleted tenant's entries read on a tenant's routes while listed, its builds purged and its documents read by a server administrator (phase 5c-1) |
| 0021 | The licence-key mark goes; the tenant's own source records every build's keys, counted once released (phase 5a); a bundle's licences are server rows (phase 5b-3); a server row verifies against its upstream's keys server-wide, and an export carries an upstream source's server rows only, never a tenant's import (phase 5b-6) |
| 0022 | The kit publishes into the catalogue |
| 0023 | One publisher per tenant: the tenant; `publish.providers` an unknown key, a `publisher:` principal an unknown kind (phase 5c-1); the bootstrap's `publisher_keys` add the tenant's keys whatever `publishers.tenant_keys` says, `lifetime` a Go duration from the apply, an expired one `same`, one removed as stolen never added again while its event is kept (phase 5c-6) |
| 0026 | `kubesecret` holds channel keys and the server's one client key (phase 5b-4) |
| 0028, 0029, 0030, 0037 | Superseded |
| 0031, 0033 | The catalogue is the server's; the rule without a mode, the source `tenant`, source holds, phase B go; succession goes (phase 4d, the owner's: a removed source's rule counts as none); `catalogue.max_entries` goes and `KeepLanded` becomes `catalogue.keep_landed` (phase 5a); every tenant reads every source, and a rule or a follow takes another tenant's own source (phase 5b-5); any upstream, a tenant writing its own source only (phase 5b-6); a removed upstream named `upstream-id:<id>` and a deleted tenant `tenant:<name>` in every answer, no `upstream:(removed)` (phase 5c-1); the catalogue's reads a channel's administrators' too, their channels' rules and placements only (phase 5c-3); the console reads any source the tenant reads on demand and gives a channel's administrator **+ Rule…** on its Sources tab (phase 5c-9) |
| 0032 | Lazy fetches fill the catalogue, admitted per asking tenant; the lazy gate (`upstreams.pull_max_per_host`) and the caller's share are settings (phase 5a); the gate per host and asking tenant (phase 5b-6) |
| 0034 | The eager matrix is the server's registered DuckDB versions, or the upstream's list |
| 0035 | Phase 2 goes; `older` within an entry; the tenant's own source is an entry (phase 5a); an entry holds a licence per level, a tenant's row and a server row (phase 5b-3); an entry is any tenant's source (phase 5b-5); any upstream's (phase 5b-6) |
| 0036 | Metadata by the entry's source; phase 2 goes; read by every tenant, written by the source's (phase 5b-5); an upstream's by a server administrator (phase 5b-6); statistics by `source` name a removed source by its form, installers keyed as downloads are (phase 5c-1); phase 2's read across tenants returns as the server's `GET /api/v1/stats/downloads`, daily, any source, `tenant` a dimension, no minimum (Enterest applies its own); the `unknown` label of a count without its source goes (phase 5c-2); the metadata and icon read by a tenant's channels' administrators too, `set_by` of the tenant's own source with them (phase 5c-3); `catalogue meta <source> <name>` the server's route only (phase 5c-4) |
| 0038 | The limit `channels` only; `limits.ceilings.attachments` counts a writing source's own documents (`MaxSourceAttachments`), the server's uncounted (phase 5b-2); `limits.ceilings.credentials` counts the server's credential rows, 100 by default, and `signing_keys` a channel's keys only (phase 5b-4); `upstreams` counts the server's upstreams, `tenant_cells` goes (phase 5b-6) |
| 0039 | A remote's revocations are no longer read or applied (phase 5b-1, *(owner, 2026-12-09)*); the dash routes go and the index marks a remote's take-backs for the mirror's administrators (6b) |
| 0040 | A tenant's auditor reads publisher keys, no upstreams; no client keys and no credentials (phase 5b-4) |
| 0041 | The catalogue read is filtered to the reader's channels; the home's sources read as before, any other on demand; a channel's administrator's **+ Rule…** on its channel's Sources tab (phase 5c-9) |
| 0042 | Retention retires and purges releases, never builds |
| 0043 | Promote is a placement from the previous channel |
| 0044 | A credential row's token endpoint and prefix, a server administrator's, are hosts `egress.hosts` checks (phase 5b-4) |
| 0045 | Superseded but the `report` kind and its page; a report is the server's to write (phase 5b-2) |
| 0046 | The rules for feeds, statements and the relay go with them |
| 0047 | Twelve sections, `upstreams` gone and `publisher-keys` its own, listed only while `publishers.tenant_keys` is on or the tenant holds a key (the plan of phase 5c, the owner's); `tenantSections` lists them with their ids and their groups' (phase 5c-9) |
| 0049 | Rows at the server; one client key as a setting; `client_keys`, `tenant:<name>`, PR 3 go (phase 5b-4); `credentials[].tenants` goes (phase 5b-6); `kista admin credential list/show/add/set/remove/check/client-key`, `set` keeping what its flags leave out (phase 5c-4); the bootstrap's `credentials` write rows at a first start, checked at load by the service's own grammar (`credspec`), never changed after; the end-to-end case with a bench token endpoint (phase 5c-6); PR 3's screens: the server's Credentials forms and checks, the paste on New upstream, a text per outcome on an upstream's last run (phase 5c-7) |
| 0050 | The index stays (root, parts, infos, artifacts), built per view with licences and documents. "Issuers, and whose word a key is", "Documents pushed by an issuer" and "Usage going back" are superseded; the paste block is a JSON object, which the console's New upstream parses (phase 5c-7) |
| 0051 | `client-key` leaves the commands; `upstream credentials` lists the file's entries and the credential rows (phase 5b-4); `upstream credentials` is `credential list` and the client key is read by `credential client-key`; the grammar table names `documents list/set/clear` (phase 5c-4); a bootstrap section of `upstreams` alone is the server's, its upstreams made, its events' subject `server` (phase 5c-5); a section of `credentials` alone is the server's too, `publisher_keys` a tenant's part, and `-adopt` changes nothing for a server's section (phase 5c-6) |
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
- A partial index `builds (source) WHERE purged_at IS NULL` for `ResolveListedSource` and
  `CatalogueSources` (5c-1's reads by a source's unpurged builds; 5c has no migration)
  *(coordinator, review of 5c-1)*.
