# Spec 0053: One catalogue: sources into the catalogue, the catalogue into channels

- **Status**: draft (the owner's decisions of 2026-12-07 applied; open questions at the end)
- **Date**: 2026-12-07
- **Author**: vgsml, Claude

## Summary

A kista server has **one catalogue**. Everything enters it from a **source**: a mirror of DuckDB's
core or community repository, of Enterest, of any repository (a static tree or another kista), or
a developer publishing with a signed request. An entry is (source, name). Sources belong to the
server and are set by its administrator.

A **tenant** is what an organisation decides and holds: its channels, the rules that fill them
from the catalogue, its licences, which reports it sees, its grants and its people. A build
reaches a channel only by the channel administrator's rule. There is no other way in.

Everything built for a second way goes: the distributor in a tenant, distribution admins, licence
managers, publishers and upstreams per tenant, publication and promotion into a channel, an
upstream's home channel, feeds, document issuers. An organisation's own kista and Enterest's
hosted kista run the same code: in the first, Enterest is an upstream with a token; in the second,
Enterest publishes once into the shared catalogue.

kista is unreleased: nothing is kept for compatibility. Applied migrations are not edited.

### Decisions (2026-12-07)

The owner's:

- "Everything must be simple: upstreams into the catalogue, from the catalogue into channels.
  Upstreams: mirrors of core, community, Enterest, any repositories; developers publish their
  extensions."
- "The catalogue is source + name (a third-party publisher is a source like any other). It gets
  into a channel by a rule the administrator sets."
- "The catalogue can be shared in a kista across all tenants, and licences and reports are per
  tenant."
- Sources are server-wide only, set by the server administrator. A tenant has no private source.
- Any tenant may take any catalogue entry into its channels. A paid extension is limited by the
  tenant's licence, nothing else.
- A report is stored once, with its build. Whether a tenant sees it is set per tenant, as a
  licence is.
- Reserved names and tenant shadows are removed (spec 0052).
- The distributor layer: "all of this is superfluous". "No need to complicate."
- Operators are one or two people. No hardcoded limits: settings.
- No private source for an organisation in the hosted kista: "that is right: if they need
  private extensions, let them run their own kista and publish there."
- Every tenant sees every catalogue name and description: "yes".
- Upstream credentials are the server's, and spec 0049 is simplified: "yes".
- Licences relayed from Enterest in an own kista with several tenants: "in an own kista, to
  every tenant."
- The per-tenant limit on catalogue bytes goes: "excellent".

Proposed here, for the owner to confirm (Open questions): statistics, usage forwarding and the
expected holder, what a tenant's administrator may still do with a version, statements, the
storage domain, an upload by hand.

## Problem

Checked in the code at `2de5c59`.

- **The catalogue is per tenant, so every source is configured, fetched and stored per tenant.**
  A build row belongs to a tenant (`Build.TenantID`, `internal/store/releases.go:69-70`), a tenant
  to a storage domain (`internal/store/entities.go:42`). Twenty tenants mirroring community are
  twenty upstreams, twenty runs and twenty copies outside a shared domain.
- **A distributor therefore publishes into every tenant.** Enterest holds a publisher in each
  customer tenant and repeats each upload, metadata write, hold and withdrawal there. kista
  carries a whole layer for it: the `distributor` mark, the distribution admin role, a tenant's
  minimum hold, withdrawals that exist only for marked publishers, limits that exempt them,
  statistics summed over tenants (`internal/store/distributors.go`,
  `internal/release/distributors.go`, `internal/store/distributorstats.go`,
  `internal/stats/distributor.go`; 722 lines naming a distributor in 52 Go files outside tests).
- **The same source is already ordinary in an own kista.** There Enterest is `upstream:<name>`:
  its licences arrive by relay (`internal/licenses/relay.go`), its take-backs as the upstream's
  blocks (`internal/release/upstreamrevocations.go`), its hold is the upstream's
  (`internal/store/holds.go:38-62`). Two code paths do one job.
- **A hosted tenant cannot use the ordinary path.** The egress client never fetches the
  deployment's own host (`internal/egress/client.go:219`).
- **Channels are filled past the catalogue.**
  - Every upstream has a home channel and ingests into it (`Upstream.ChannelID`,
    `internal/store/upstreams.go:74`; `internal/release/ingest.go:67`). Its rule there has no
    mode, a case of its own in the placement pass (`internal/store/rules.go:36-37`).
  - A publisher or an administrator puts a build straight into a channel
    (`POST …/channels/{c}/extensions/{ext}/releases`, `internal/api/api.go:834-837`;
    `Service.Add`, `internal/release/release.go:244`).
  - A release is copied from channel to channel (`…/releases/promote`, `api.go:842-844`;
    `Service.Promote`, `internal/release/publish.go:36`).
- **A delay is set in four places**: a publisher, an eager upstream, a channel, and a tenant's
  minimum for distributors' publishers (`api.go:812`, `:886`, `:888`, `:918`).
- **Licences carry rules for a writer that should not be there.** Licence managers (spec 0029),
  the expected holder (0028), the licence-key mark on a publisher (0021), the lock on a
  distributor's entry and the cross-entry `older` rule (0037), the public-serving warning (0035
  phase 2): about 950 lines of code and 1,900 of tests around Enterest writing into tenants.
- **Documents have two trust chains.** A feed with its keys, cursors and relay (5,300 lines,
  removed by spec 0050), and in its place spec 0050's document issuers with a push route, beside
  the source's own signature over its index.

## Design

### The model

```text
sources (the server's)            the catalogue (the server's)        a tenant
  upstream: core, community,  -->  entry (source, name)          -->   channel <- rules
            Enterest, any repo       builds, metadata, documents        licences
  publisher: a developer's key       take-backs                         report visibility
                                                                        grants, people
```

| Concept | Meaning |
| --- | --- |
| **Source** | An **upstream** (a mirror of DuckDB's core or community repository, of another kista, of a static tree; a bundle's) or a **publisher** (an identity with SSH keys, spec 0023). The server's: made and removed by a server administrator. Named `upstream:<name>`, `publisher:<name>`, as today. The source `tenant` goes. |
| **Catalogue entry** | (package type, source, name). Its builds, its metadata (spec 0036, 0050), the documents about its builds. One per server. A body is stored once. |
| **Rule** | A channel's decision: this name from this source, `auto` or `manual`; or every name of a source (today's follow). Set by the channel's administrators. The only way a build is released. |
| **Tenant** | Channels with their keys and DuckDB versions, their rules, blocks, licences, report visibility, issuers, grants, statistics, events. |

### Sources

- **An upstream** fills the catalogue and nothing else. It has no home channel.
  - An eager mirror fetches each listed name for the platforms it lists and the DuckDB versions
    of the channels whose rules select it. A name no rule selects is fetched for no version.
  - A lazy or pull-through upstream fetches when a channel whose rule selects it is asked
    (spec 0032), into the catalogue.
  - A passthrough channel is made with its one `duckdb-core` source and serves that source's
    bodies byte-identical, as today.
  - A bundle's upstream is filled by imports, as today (spec 0014).
- **A publisher** publishes builds, metadata and documents of any name **under its own source**,
  by signed requests. It needs no grant: its name space is its own. One route:
  `POST /api/v1/catalogue/extensions/{ext}/builds`.
- **Credentials are the server's.** A row a server administrator writes
  through the API, or an entry of the configuration file. One name space.
- **A source's visibility** (`public` or `private`) is the widest a release of its builds may be
  served with, as an entry's is today.
- **A source takes back.** A publisher withdraws a version of its own with a signed request; a
  server administrator may for any source; a mirror applies what its remote's index took back
  (spec 0050). A withdrawn build is released nowhere on the server and is never placed again.
  This is today's withdrawal (`internal/store/distributors.go:246-323`) without the distributor
  check, and it replaces spec 0039's blocks per upstream.

### The catalogue

- **Read** by every tenant's administrators (a channel's included) and by the server's:
  `GET /api/v1/catalogue`, `…/catalogue/{source}/extensions/{ext}`, the metadata and icon. Every
  name, summary and version is visible to them.
- **Metadata** is written by the entry's source: a publisher by a signed request, a mirror from
  its remote's index or from DuckDB's sources (spec 0050 phase 6); a server administrator for
  any.
- **Documents** (SBOM, vulnerabilities, report, provenance) belong to a body. A publisher
  attaches them to its own builds (the route that exists, `internal/attachment/service.go:95`,
  its kinds widened); a mirror takes them from its remote's index. One row per document.
- **Storage.** Bodies, icons and documents are in one storage domain, the server's. A tenant
  holds no bodies. `catalogue.max_bytes` bounds a source (`internal/config/catalogue.go:7`).

### A tenant

- **Channels** as today: a key, DuckDB versions, a kind, an order (spec 0043).
- **Rules.**
  - `PUT …/channels/{c}/sources/{name}` `{source, mode}`: a name from a source.
  - `PUT …/channels/{c}/follows/{source}`: every name of a source the channel has no rule for.
    It is a rule; the code and the route are today's (`internal/release/follows.go`), without
    their distributor branches.
  - `POST …/releases/place`: a version by hand, under a rule (`internal/release/place.go:64`).
    The console's Promote places, in the next channel, the version the previous one serves.
- **One delay**: the channel's (`…/channels/{c}/hold`, exists). An automatic placement waits
  for it after the build's arrival. A source has none.
- **A block** is the tenant administrator's: a body hash, never served in the tenant (spec
  0008). A yank and a manual rule are theirs too. They cannot lift a source's take-back.
- **Licences** per (tenant, entry), as spec 0035. An upstream's relay stores its licences, and
  the report visibility its index carries, in every tenant of the server. Every build's key block is recorded; no
  publisher is marked. A tenant's administrators and server administrators write. A licence
  with an earlier `iat` never replaces a later one in the same entry; no other rule.
- **Report visibility** per (tenant, entry): a row says the tenant sees the source's documents
  about that entry's builds. Written by a server administrator (`PUT
  /api/v1/tenants/{t}/documents/{source}/{ext}`, `DELETE`). Where it is set, whoever may install
  the build in the tenant reads its documents (spec 0050's rule). A tenant's administrators'
  own documents stay the tenant's, as today.
- **Grants**: `install`, `admin`, `promote`, `audit`. `publish`, `feed`, `license` and
  `distribute` go.
- **Limits**: `channels` only (`internal/store/limits.go:19-26`).

### Serving

Unchanged per channel: the paths DuckDB asks, `.well-known`, `-/licenses`, and spec 0050's index
(root, parts, infos) for mirrors. A channel's index carries the documents its tenant sees.

### Hosted Enterest and an own kista

| | Hosted (Enterest operates the server) | An organisation's own kista |
| --- | --- | --- |
| Enterest's builds | one publisher, each build published once | an upstream of the organisation's Enterest channel, with a token |
| Metadata, documents | written once, by that publisher | from the index |
| Take-back | the publisher withdraws once | from the index |
| Licences | Enterest imports per tenant | relayed by the upstream |
| Report visibility | Enterest sets per tenant | what the index carries |
| Into a channel | the tenant's rule | the tenant's rule |

Provisioning makes a tenant with its issuer, channels, keys and grants. Nothing else is written
into a tenant but licences and report visibility.

### What goes

| What | Where | Replaced by |
| --- | --- | --- |
| Reserved names, tenant shadows | spec 0052 | nothing |
| Distributor's publisher, distribution admins, `distribute`, `publisher-id:` labels, `removed_distributor_publishers`, `distributor-hold`, `distributors-entry`, `publisher-taken` | `internal/store/distributors.go`, `internal/release/distributors.go`, `internal/tenants/publishers.go:43-85`, `:239-287`, `:333-421`; `api.go:563-600`, `:888-892`; `auth.server_distribution_admins` | a publisher |
| Distributor statistics, `statistics.public_tenants`, `distributor_min_tenants` | `internal/store/distributorstats.go`, `internal/stats/distributor.go`, `api.go:873` | per-tenant statistics, which name the source |
| Licence managers, `auth.server_license_admins` | `api.go:563`, `internal/authz/authz.go:29-30` | a server administrator |
| Expected holder | `api.go:686`, `internal/tenants/holder.go`, `internal/store/licenses.go:136-208` | nothing (Open question (b)) |
| Licence-key mark | `api.go:882`, `internal/release/licensekeys.go:25-58` | every build's keys recorded |
| The distributor's-entry lock; `older` across entries | `internal/licenses/licenses.go:39-58`, `:452-589` | `older` within an entry |
| Public-serving warnings | `internal/store/publicwarnings.go` and its hooks | nothing |
| Feeds, the relay, the `feed` verb, attestation keys, statements, document issuers and the push route | spec 0050's "What is removed"; `internal/statement`; `api.go:722-745` | a source's documents, per-tenant visibility (Open question (d)) |
| `-/names`, `-/revocations`, blocks and yanks per upstream | spec 0050 phase 4; `internal/release/upstreamrevocations.go`, `upstream_blocks`, `upstream_yanks` | the index; a source's take-back |
| An upstream's home channel; the rule without a mode | `upstreams.channel_id`; `internal/store/rules.go:36-37`, `:60-65` | rules |
| Publication and an administrator's add into a channel; the source `tenant` | `api.go:834-837`, `internal/release/release.go:244`; console `AddBuild.tsx` | publication into the catalogue |
| Promotion | `api.go:842-844`, `internal/release/publish.go:36` | a placement |
| Holds on publishers and upstreams | `api.go:886`, `:918`; `internal/store/holds.go:38-62` | the channel's delay |
| Upstreams, publishers and credentials per tenant; `tenant:<name>`; `upstreams.tenant_credentials_public` | `api.go:729-738`, `:876-926` | the server's |
| Tenant limits `bytes`, `upstreams`, `publishers`; a tenant's storage domain | `internal/store/limits.go`; `tenants.storage_domain` | `catalogue.max_bytes`; one domain |
| Usage forwarding | `internal/usage/forward.go`, `api.go:919`, `usage_received`, `usage_forwards` | nothing (Open question (b)) |
| A tenant's auditor reading publishers and upstreams | `api.go:876-909` | the server's routes |

### What stays

Signed requests and publisher keys (0023). Mirrors: eager, lazy, pull-through, passthrough,
bundles (0009, 0014, 0032). The catalogue's entries, metadata and icons (0033, 0036). Rules,
follows, placement, decisions (0031, 0033, 0041). Retention and the channels' order (0042,
0043). Licences per entry, their relay and `-/licenses`, licences in bundles (0012, 0021, 0035).
Usage reports from the SDK, kept per tenant (0012 phase 1b). Blocks. Download statistics and
events (0010). Tenant lifecycle (0019). Issuers, grants, extension groups (0006, 0017). Egress
hosts (0044). The index (0050). The console's mount contract (0015, 0047).

### Data model and migration

New migrations only, for the three dialects. Each raises `min_reader` to its own number: no
older binary reads the result.

- `upstreams`, `publishers`, `publisher_keys`, `upstream_*`: `tenant_id` dropped; names unique on
  the server. `upstreams.channel_id` dropped.
- `builds`, `build_license_keys`, `entry_meta`, `withdrawn_versions`: `tenant_id` dropped. A
  build's key is (package type, source, name, body hash).
- `attachments`: `tenant_id` nullable (set for a tenant's own document). New
  `tenant_documents (tenant_id, package_type, source, name)`.
- `blobs`, icons: one domain. `tenants.storage_domain` dropped.
- `tenant_credentials` becomes `credentials`, `client_keys` loses `tenant_id` (what spec 0049's
  PRs 1 and 2 built stays: the row, `private_key_jwt`, the key in a key source, "check now").
- Dropped: `removed_distributor_publishers`, `distributor_weeks`, `distributor_weeks_done`,
  `channel_sources` rows without a mode, `upstream_blocks`, `upstream_yanks`,
  `usage_received`, `usage_forwards`, the feed and statement tables, `attestation_keys`,
  `tenants.holder_id`, `tenants.distributor_hold_seconds`, `publishers.distributor`,
  `publishers.license_keys`, `publishers.hold_seconds`, `upstreams.hold_seconds`, the limits'
  columns but `channels`.
- Kept per tenant, their source now the server's: `releases`, `channel_sources`,
  `channel_follows`, `decisions`, `blocks`, `licenses`, `download_counts`, `usage_counts`.

**Existing databases** are development and bench deployments. One way, checked before anything
is written (`kista admin migrate` and the start):

- An upstream or publisher name held in two tenants: refused, the names listed. The operator
  removes one and starts again.
- Builds of the source `tenant` in tenant T become the builds of a publisher named after T,
  made by the migration without keys.
- A rule without a mode becomes `auto`.
- Bodies in another domain than the server's: refused. A deployment with one domain passes.
- Two tenants' mirrors of the same repository stay two sources. The operator removes one.

### API, CLI, console

- `/api/v1/upstreams…`, `/api/v1/publishers…`, `/api/v1/credentials…`, `/api/v1/client-keys…`,
  `/api/v1/catalogue…`: the routes under `tenants/{t}` today, a server administrator's (the
  catalogue's reads as above).
- `kista admin upstream`, `publisher`, `credential`, `client-key`, `catalogue` take no tenant.
- The console: Catalogue is shared and read-only for a tenant; Upstreams, Publishers and
  Credentials are the server's sections; a tenant keeps Channels, Rules and decisions,
  Licences, Blocks, Access, Statistics, Events.

### Delivery

Each phase is one or a few pull requests with their reviews, docs pages and end-to-end case.
`main` is green after each. Counts are rough, tests included.

| Phase | Content | Written | Removed |
| --- | --- | --- | --- |
| 1 | Spec 0052 as written | 500 | 5,500 |
| 2 | The distributor layer, distributor statistics, licence managers, the expected holder, the licence-key mark, the distributor's-entry lock, `older` narrowed, public-serving warnings, usage forwarding | 400 | 9,500 |
| 3 | Feeds, the relay, statements, attestation keys (spec 0050 phase 3 without document issuers and the push route). A publisher attaches every kind | 500 | 13,000 |
| 4 | The server-wide catalogue: the migrations and their check; sources, credentials and client keys at the server; storage in one domain; the catalogue's reads; limits; report visibility | 4,500 | 4,000 |
| 5 | Channels by rules only: the home channel, publication and add into a channel, promotion, source holds go; the mirror's matrix from rules; a source's take-back | 2,000 | 5,000 |
| 6 | Spec 0050 phases 2 and 4 to 7 on this model: serving the index, the index pass, bundles, derived metadata, the skew test | 8,000 | 2,500 |
| 7 | The console and docs sweep left over; the amendments below | 800 | 800 |

- Phases 1 to 3 remove only and need nothing of the new model.
- **Spec 0051** (single tenant) lands after phase 4: its `kista admin` grammar is then written
  once, and a server told nothing has the tenant `main` and the server's sources.
- **Spec 0049 PR 3** is not built as written: its console and docs are phase 4's, at the server.
- **Spec 0047** lands after phase 5: the section ids it freezes are those of the final menu.
- The tag `v0.2.0` follows phase 7.

**For Enterest** (its repository, after phase 5; a list, not a design):

- One publisher on the server; `worker/distribution.go` publishes, writes metadata and withdraws
  once. `AddDistributorPublisher`, `MarkLicenceKeys`, `SetPublisherHold`, `PurgeBuild` per
  tenant, `TenantState` and the `publisher-id:` labels go (`internal/kista/publishers.go`,
  `catalogue.go`, `meta.go`).
- Provisioning: no holder, no reserved names, limits `channels` only.
- Licences: the reconciler imports per tenant as a server administrator, naming
  `publisher:<name>`.
- Reports: attached once to the build; visibility set per entitled tenant and entry. No feed,
  no issuer, no push.
- Statistics: `DistributorDownloads` goes; the storefront sums `tenants/{t}/stats/downloads`.
- The tenant watch reads issuers, audiences, grants and groups; publishers and upstreams are
  the server's.
- An organisation's own extensions are published through Enterest.
- "Connect your own kista" is unchanged: the organisation's server credential and one upstream.

## Security

- **What a tenant can no longer do.** Add a source, a credential or a publisher key; publish;
  put a build into a channel that no source brought; lower a delay a source set (there is none);
  touch another source's licence entry rules (there are none). A hosted organisation has no
  private source.
- **What a tenant now sees.** Every catalogue name, summary, icon, version and source of the
  server. Not another tenant's channels, rules, releases, licences, report visibility, blocks,
  grants, people, statistics or events: those rows keep `tenant_id` and their routes their
  checks.
- **A paid build's bytes** are reachable by a tenant only through its own channel, by its own
  rule, to callers holding `install` there. A source's `private` visibility keeps every release
  of it private. Running it needs the tenant's licence; the threat model is the honest user
  (spec 0012).
- **Documents** are served to a tenant only with its visibility row. A tenant's own documents
  never leave it.
- **What the server administrator holds.** Every source, its credential and its keys; every
  take-back. A source is trusted as today: DuckDB's and a kista's signature verified at intake,
  a publisher's signed request. A compromised publisher key reaches a channel only through a
  rule, after the channel's delay, and its version is withdrawn once for every tenant.
- **Storage isolation between tenants goes**: bodies are the server's. A deployment that kept
  tenants in separate stores (spec 0005) has one store.
- **Fail closed.** A withdrawn build is served nowhere. A channel without a rule for a name
  serves nothing of it. The migration refuses what it cannot place.

## Testing

- The shared store suite on the three dialects: the migrations from a per-tenant fixture, each
  refusal, `min_reader`.
- Go tests: a second tenant reads the catalogue and none of the first's rows; a publisher
  cannot write another source's entry; a build is released only by a rule; a take-back reaches
  every tenant's channels; report visibility per tenant; the mirror's matrix follows the rules.
- End to end with the pinned DuckDB: two tenants take one entry into their channels, one with a
  licence; `INSTALL … FROM` both; an own kista mirrors a channel and serves it.
- `TestWireFixtures` at every phase.

## Changes to earlier specs

| Spec | Change |
| --- | --- |
| 0001 | The model: one catalogue per server; a tenant holds channels, rules, licences, report visibility |
| 0005 | One storage domain for bodies; a tenant's domain goes |
| 0006 | The verbs `publish` and `feed` go |
| 0008 | Publication into the catalogue only; promotion goes |
| 0009 | An upstream is the server's and has no home channel; tenant shadows go (0052) |
| 0010 | Statistics per tenant unchanged; a tenant's auditor reads no sources (0040) |
| 0011 | Feeds, statements and attestation keys go; documents are a source's, visible per tenant |
| 0012 | Usage forwarding goes; a relay stores in every tenant of the server |
| 0021 | The licence-key mark goes |
| 0023 | A publisher is the server's and needs no grant |
| 0028, 0029, 0030, 0037 | Superseded |
| 0031, 0033 | The catalogue is the server's; the rule without a mode, the source `tenant`, holds on sources, phase B go |
| 0035 | Phase 2 goes; `older` within an entry |
| 0036 | Metadata is written by the entry's source; phase 2 goes |
| 0038 | The limit `channels` only |
| 0039 | Blocks and yanks per upstream become the source's take-back |
| 0043 | Promote is a placement |
| 0045 | Superseded but the `report` kind and its page |
| 0049 | Credentials and client keys are the server's; `tenant:<name>` and PR 3 go |
| 0050 | Phase 3 is "remove feeds"; no document issuers, no push, no statements in an info |
| 0052 | Absorbed as phase 1 |

## Alternatives considered

- **A hosted tenant mirrors Enterest's tenant on the same server** (the own-kista path
  everywhere): needs the own-host refusal lifted, a credential and a run per tenant, and a copy
  per storage domain. A shared catalogue removes all three.
- **Server sources and tenant sources side by side**: two kinds of everything again. The owner
  chose server-wide only.
- **Report visibility per document**: a write per build and tenant. Per entry is one write, as a
  licence.
- **A delay per rule**: a new column and form for what the channel's delay does.
- **Keeping the follow apart from rules in name only**: it is kept as code and called a rule.
- **Converting every per-tenant database**: merging sources across tenants is guesswork. The
  migration refuses instead.

## Open questions for the owner

Each with a recommendation.

- **(a) Statistics.** Downloads stay per tenant, per source and name; Enterest sums them on the
  hosted server. An own kista's downloads do not reach Enterest, as today. *Recommend: accept.*
- **(b) Usage forwarding and the expected holder.** No reader of forwarded usage was found in
  Enterest's client. The holder guards Enterest against its own mistake. *Recommend: remove
  both*; SDK usage stays per tenant.
- **(c) A version in a tenant.** A tenant's administrator blocks a body, yanks a release, or
  sets a manual rule, in their tenant only. A source's take-back is server-wide and only a
  server administrator lifts it. *Recommend: yes.*
- **(d) Statements go entirely.** A document is trusted on its source's word: a publisher's
  signed request, or the remote's signed root. Spec 0050 kept the issuer's statement in each
  info. *Recommend: remove*; it is the second trust chain.
- **(e) One storage domain.** *Recommend: yes*, or the shared catalogue stores a body per
  domain.
- **(f) An administrator's upload by hand** (the console's Add build) becomes a publication by
  a publisher the server administrator keeps. *Recommend: yes*; no upload in a tenant.
- **(g) Who sets report visibility.** A server administrator only (Enterest, by entitlement),
  or a tenant's administrators too. *Recommend: a server administrator*; in an own kista the
  index decides.
- **(h) Credentials in the file.** They stay beside the rows, one name space; `allow_public` is
  per credential. *Recommend: yes.*

## Follow-ups

- Federation at the source in place of a client key (spec 0049's).
- Popularity in the catalogue (spec 0050's).
