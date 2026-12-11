---
title: Upgrading
---

# Upgrading

Upgrading kista is replacing the binary. The database schema moves forward with embedded
migrations; the rules below decide when a binary may start against a database and how several
replicas run through an upgrade. The design is in
[spec 0003](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0003-store-tenants-keys/spec.md)
("Migrations").

A new version is a new image `ghcr.io/hugr-lab/kista:vX.Y.Z` (deploy it by digest) or a new
release binary, both verified as [Deployment](../deployment/index.md) says; or build it with
`make build` (see [Development](../development.md)). What a kista does with a peer newer than
itself, and what a later release may change, is in [Compatibility](../compatibility.md).

## Migrations

- Each migration is an SQL file embedded in the binary, one per database engine (PostgreSQL, SQL
  Server, SQLite), numbered `0001`, `0002`, and so on. They live in
  `internal/store/migrations/<engine>/`.
- Each migration runs in its own transaction. Every run first takes the lock `kista/migrate`, so
  replicas starting together never apply one twice.
- Applied migrations are recorded in the table `schema_migrations` (`version`, `name`,
  `min_reader`, `applied_at`).
- A binary's **schema level** is the number of migrations it carries. The next release carries 76; v0.1.0 to v0.1.3 carry 28, v0.1.4 29.

### Who migrates: `store.migrate`

| Value | At start (`kista serve` and every `kista admin` command) |
| --- | --- |
| `auto` (default) | applies pending migrations, then starts |
| `check` | changes nothing; refuses to start if migrations are pending or the database needs a newer binary |

Use `check` when the runtime database identity has no DDL rights. Then a separate job with DDL
rights runs the migrations before the new binary starts:

```bash
kista admin -config /etc/kista/migrate.yaml migrate     # applies pending migrations; prints "schema ok"
kista admin -config /etc/kista/kista.yaml check         # verifies, changes nothing; prints "schema ok"
```

`kista admin migrate` and `kista admin check` ignore `store.migrate` and do what they say. Every
other `kista admin` command opens the store with the configured mode: with `auto`, running a newer
binary's `kista admin` against a database **migrates it**. Keep old and new binaries apart on
operator hosts during an upgrade.

## Compatibility: `min_reader`

A database is not refused just because it is newer than the binary. Each migration declares
`-- +min_reader N`: the oldest schema level that can still work with the database after it. The
database keeps the highest value seen, and a binary refuses it only when that value is above its
own schema level.

- An **additive** migration (new tables, nullable columns, indexes) keeps `min_reader` where it was:
  an older binary keeps working against the migrated database.
- A migration whose new rules an older binary would break raises `min_reader` to its own number:
  from then on, only binaries that carry it may run.

Readiness follows the same rule. `/readyz` is recomputed every 5 seconds and fails when:

- the database needs a newer binary (`min_reader` above this binary's level); a replica already
  running stays up but drops out of readiness;
- migrations are pending for this binary (with `store.migrate: check`, before the migration job
  ran).

### Migrations that raise `min_reader`

| Migration | `min_reader` | Why an older binary must stop |
| --- | --- | --- |
| `0001_init` | 1 | the first schema |
| `0003_releases` | 3 | an older `kista admin` would retire a serving key or add a DuckDB version without its C API rows |
| `0005_publication` | 5 | an older binary would ignore blocks |
| `0006_publishers` | 6 | an older binary cannot read grants without an issuer (publisher grants) |
| `0008_upstreams` | 8 | an older replica would publish past the reservation of upstream names |
| `0010_events` | 10 | an older replica would change things without recording events |
| `0012_upstream_credential` | 12 | an older replica would make a credentialed upstream's releases public |
| `0013_storage_gc` | 13 | storage GC: commits must claim streams before the collector runs |
| `0014_purged_slots` | 14 | an older replica would refill the slot of a purged release |
| `0018_feeds` | 18 | an older replica would mark documents feedable without issuing their signed statements |
| `0019_tenant_deletion` | 19 | an older replica would let a deleting tenant be resumed and keep running its upstreams and feeds |
| `0020_bundles` | 20 | an older replica would fetch a bundle-mode upstream online, or give it a credential |
| `0021_bundle_feeds` | 21 | an older replica would run a bundle-mode feed online, or keep no export feed's statements |
| `0022_bundle_uploads` | 22 | an older replica would not import a completed upload, and its collector would not know `uploads/` |
| `0027_license_keys` | 27 | an older replica would let a tenant administrator change a marked publisher's credentials, and would verify licences against `licenses.keys` |
| `0028_publisher_keys` | 28 | GitHub trusted publishing and API keys are removed: an older replica would still read their tables |
| `0029_tenant_holder` | 29 | an older replica would store a licence of another holder than the tenant expects |
| `0030_reserved_names` | 30 | DuckDB's names are the server's data: an older replica would read only the lists compiled into it |
| `0031_tenant_reserved_names` | 31 | an older replica would let a wide publish grant reach a name reserved in a tenant |
| `0032_channel_sources` | 32 | an older replica would serve another source's releases of a name |
| `0033_lazy_mirrors` | 33 | an older replica would run a lazy mirror as an eager one, fetching its whole matrix |
| `0034_build_sources` | 34 | an older replica would refuse a second source's release of a version, or read another source's release as the slot's |
| `0035_rule_modes` | 35 | an older replica's mirror runs would place a manual rule's new versions, and its collector remove landed builds |
| `0036_catalogue_slots` | 36 | an older replica would take a second body of a version from a source in another channel |
| `0037_follows` | 37 | an older replica would treat a follow's rules as manual ones |
| `0038_package_names` | 38 | the schema's tables and columns are renamed (no change in behaviour): an older replica would query the old names |
| `0039_package_types` | 39 | every key that holds a name holds its package type: an older replica's upserts would fail against the new keys, and it must not read rows of a type it does not know |
| `0040_holds` | 40 | an older replica would place held entries, and take a held publisher's publications on a channel's route |
| `0041_distributors` | 41 | an older replica would serve withdrawn entries, and take a distributor's publisher's hold and keys as the tenant's |
| `0042_license_owners` | 42 | licences are per (name, source): an older replica would serve a licence through any source's build, and store and read licences by name |
| `0043_license_entries` | 43 | licences are per catalogue entry and key owners go: an older replica reads and writes `license_key_owners` and relies on the relay's exceptions |
| `0045_download_sources` | 45 | download counts and installers are kept per source: an older replica would add counts by the old key, which the new primary key no longer matches |
| `0046_distributor_holds` | 46 | tenant reservations are dropped and distributors' publishers take the tenant's minimum hold: an older replica reads the dropped table on every channel snapshot, and would ignore the minimum |
| `0047_tenant_limits` | 47 | an older replica would insert builds without their body's length, and check no tenant limit |
| `0048_upstream_revocations` | 48 | an older replica would take a body an upstream blocked from that upstream again, and run a switched-on mirror without its revocations |
| `0049_upstream_names` | 49 | an older replica would run a `*` mirror of a kista with no names, and count none of them in a tenant's cells |
| `0050_event_pruned` | 50 | an older replica's pruner would delete events without recording `pruned_through` |
| `0051_decisions` | 51 | the decisions table references channels: an older replica's tenant reaper does not know it, and would fail deleting a tenant's channels |
| `0052_channel_next` | 52 | the channels' order references channels: an older replica's tenant reaper does not know it, and would fail deleting a tenant's channels |
| `0053_retention` | 53 | an older replica does not know the `retired` release state (it would refuse or misread it), and its tenant reaper does not know `retention_pins`, which references channels |
| `0055_received_reports` | 55 | an older replica does not know a feed's `via`: it would run such a feed against its issuer's URL, which must never be contacted |
| `0057_client_keys` | 57 | an older replica that starts a tenant's deletion would not list the tenant's client keys in the deletion record, the keys its operator is told to retire in their key source |
| `0058_tenant_credentials` | 58 | an older replica retires a client key without reading the tenant's credentials: a credential would be left naming a key that signs nothing |
| `0061_remove_reserved_names` | 61 | reserved names and tenant shadows are dropped: an older replica reads `reserved_version` with every channel row and `shadows` for every passthrough snapshot, and writes `allow_reserved` with every entry |
| `0062_remove_distributor_layer` | 62 | the distributor layer, the expected holder, the licence-key mark and usage forwarding are dropped: an older replica reads the dropped columns with every tenant and publisher, and writes the dropped tables |
| `0063_remove_feeds` | 63 | feeds, issuers' statements and attestation keys are dropped: an older replica runs feeds and offers statements against the dropped tables |
| `0064_rules_and_follows` | 64 | a follow has a mode, and rules a new precedence: an older replica would place under a manual follow, by the old precedence, and with a source's hold; it refuses a store holding any upstream, publisher or build (start from a fresh store) |
| `0065_upstream_matrix` | 65 | an upstream fills the catalogue, its matrix the server's DuckDB versions or its own list: an older replica would release a run's builds straight into the upstream's home channel, by that channel's DuckDB versions |
| `0066_remove_home_channel_and_holds` | 66 | the home channel, source holds, follow skips, a release's publisher statement and the rule without a mode are dropped: an older replica reads and writes the dropped columns and table with every upstream, publisher and build (a home channel, holds, skip rows) and writes rules without a mode |
| `0067_one_storage_domain` | 67 | one storage domain: a tenant's domain, `storage_domains` and the limits `bytes`, `upstreams` and `publishers` are dropped, the domain's pin kept with the deployment: an older replica reads the dropped columns with every tenant; it refuses a store with a tenant that is not deleted on another domain (start from a fresh store), and deletes a deleted tenant's blob rows of another domain |
| `0068_tenant_keys` | 68 | the publishers become the tenant's keys: publishers, publisher grants and a key's publisher go, the tenant's own source is licensable and immutable per version: an older replica reads publishers and their grants; it refuses a store holding an upstream, a publisher, a build or a row naming a source (start from a fresh store) |
| `0069_sources` | 69 | the sources and the catalogue lifted: every source is a row of `sources`, the catalogue's builds, licence keys and entries' metadata name no tenant: an older replica reads builds by tenant; it refuses a store holding an upstream, a build or a row naming a source (start from a fresh store) |
| `0070_taken_back` | 70 | take-backs are rows of `taken_back`; `withdrawn_versions`, a build's `withdrawn_reason` and `revoked_at`, the upstream revocations' tables and switch go; a purged build is a tombstone; `publish` leaves the grants: an older replica reads the dropped tables and columns; it refuses a store holding an upstream, a build or a row naming a source (start from a fresh store) |
| `0071_documents` | 71 | a document is a source's entry's, written by the source or the server, with no tenant; a tenant's visibility of an entry's documents is a row of `tenant_documents`: an older replica reads documents by tenant; it refuses a store holding an upstream, a build, a row naming a source or a document (start from a fresh store) |
| `0072_server_licences` | 72 | a licence is a tenant's row or a server row (no tenant: relayed or brought by a bundle), keyed by an id, one per entry and level: an older replica reads a licence by its tenant alone; it refuses a store holding an upstream, a build or a row naming a source, a licence or a document's visibility among them (start from a fresh store) |
| `0073_server_credentials` | 73 | credentials are the server's rows (`credentials`), signed by one client key, a setting; `tenant_credentials` and `client_keys` go: an older replica reads the dropped tables; it refuses a store holding an upstream, a build, a row naming a source or a tenant's credential (start from a fresh store) |
| `0074_upstream_names` | 74 | an upstream's name is unique among the server's live upstreams, and every tenant reads every source: an older replica resolves `upstream:<name>` within a tenant and reads a tenant's own sources only; it refuses a store holding an upstream, a build or a row naming a source, a licence and a document among them (start from a fresh store) |
| `0075_server_upstreams` | 75 | upstreams, a bundle's uploads and imports, and the sources name no tenant: an older replica reads an upstream, an upload or an import by its tenant; it refuses a store holding an upstream, a build, a row naming a source, or a bundle's upload or import (start from a fresh store) |

Migrations 0002, 0004, 0007, 0009, 0011, 0015, 0016, 0017, 0023 (the bootstrap's record), 0024
(licences), 0025 (usage reports), 0026 (usage forwarding) and 0076 (the short-prefix mark) are
additive and keep the previous value. During a rolling
upgrade to the release with 0024, an upstream removed through an older replica leaves the licences
it relayed: they are served until their grace ends, or until an administrator removes them
(`kista admin license remove`). During one to the release with 0025, older replicas answer usage
reports `404`, a day the statistics pass counts on an older replica gets no usage users, and a
tenant deleted by an older replica's reaper leaves its usage rows until `statistics.retention`.
Usage forwarding, which 0026 added, is removed again by 0062 (spec 0053).

## Upgrading one server

1. Back up the database ([Backup and restore](backup-restore.md)).
2. Stop `kista serve`.
3. Replace the binary.
4. With `store.migrate: check`, run `kista admin migrate` with the migration identity.
5. Start `kista serve`. With `auto` it migrates first. Watch `/readyz`.

## Rolling upgrades with several replicas

With several replicas on one database, the first new replica that starts (with `auto`), or the
migration job, applies the migrations. What happens to the old replicas depends on the highest
`min_reader` among the new migrations.

**Additive migrations only** (`min_reader` unchanged): old and new replicas run side by side.
Replace replicas one at a time as usual.

**A migration that raises `min_reader` above the old binary's level** (for example `0018_feeds`
when upgrading from a binary of level 17 or lower):

- as soon as it is applied, old replicas fail `/readyz` within about 5 seconds and cannot restart
  on the old binary;
- so the upgrade requires **every** replica to run the new binary. Load balancers that follow
  `/readyz` send traffic only to new replicas; capacity is reduced until all old replicas are
  replaced;
- plan for it: with `store.migrate: check`, a new replica refuses to start until the migration job
  has run, so run the job and then replace the replicas as quickly as the platform allows; or
  upgrade all replicas in one maintenance window;
- an old replica that is still running is not stopped by kista. Replace it promptly: it still runs
  background work (re-signing, upstream runs) with the old rules.

Several upgrades at once (for example from level 12 to 18) apply every pending migration in order;
the highest `min_reader` among them decides.

### Features that wait for every replica

Some features change what every replica must do. kista cannot see which binary each replica runs,
so the operator declares it:

- **`gc.interval`** stays `0` (the default) until every replica runs a binary with migrations 0013
  and 0014. While it is `0`, there is no scheduled garbage collection, `kista admin blob gc -apply`
  needs `-force`, and purging a yanked release is refused (`release purge` needs `-force` from the
  CLI). Set `gc.interval` (for example `24h`) once the rollout is complete. See
  [Storage](../storage.md).
- **Deleting a tenant** (migration 0019) needs no setting. Only a binary with migration 0019
  records when a tenant was suspended, and the migration gives tenants that are already suspended
  the migration time. So no tenant can be deleted until `tenants.min_suspended` (at least
  `tenants.min_suspended_floor`, 24 hours by default, outside `profile: dev`) has passed since the
  upgrade. An older replica that is still running sees a deleting tenant as suspended and does
  not serve it; one still running a day after the migration is outside what kista supports. A tenant suspended by an older binary while the
  rollout ran has no suspension time: resume it and suspend it again before deleting it. The
  reaper runs only on a replica whose binary matches the database's schema level exactly. See
  [Deleting a tenant](tenants-and-channels.md#deleting-a-tenant).

## Upgrading to the next release (schema 76)

### The console: a tenant's area and its final sections (spec 0053, phase 5c-9)

No migration or command changes; one route added, the rest the console's.

- `GET /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=]` reads one entry's
  [visibility row](../attachments.md#who-sees-a-document): `200` with it, `404` without one, for the
  tenant's administrators and auditors and server administrators. `PUT` and `DELETE` there are
  unchanged.
- **A tenant has twelve sections** (spec 0047's ids: `catalogue`, `decisions`, `channels`; in
  `organisation` `groups`, `access`, `identity`, `publisher-keys`, `blocks`, `licenses`, `limits`;
  in `audit` `events`, `stats`). **Publisher keys** is listed while `publishers.tenant_keys` is on or
  the tenant holds a key, in a server administrator's view of a tenant too; before this release it
  was always listed to the tenant's administrators. A script that opened it from the navigation with
  the setting off and no key goes to its address, `…/publisher-keys`, which is unchanged (there a
  server administrator adds the first key, or `kista admin tenant publisher-key add`).
- The **Catalogue**'s source choice offers every source the tenant reads, its first entry "The
  sources the tenant has to do with" (it read "Every source" and offered the sources of the home's
  entries only); a source the home does not read is read when chosen, its rows offering **+ Rule…**.
- An entry's page says, for a source not the tenant's own, whether its documents are shown in the
  tenant; a server administrator there shows them (**Show its documents**, after a confirmation)
  and hides them (**Hide its documents**), which only `kista admin documents set` and `clear` or the
  API did before.
- A channel's **Sources** tab: **Find a source to follow** searches the Follow form's suggestions,
  and **+ Rule…** gives a name a rule from a live source (a signed channel's administrators: a
  channel's administrator added none in the console before).
- The tenant's **Licences** show the licences of a **Package type** (the default when empty), as the
  server's do.

### The console: take-backs, the channels taking an upstream, the server's reports (spec 0053, phase 5c-8)

No migration, route or command changes: the console only.

- The server's menu gains **Take-backs** (between Credentials and Licences): every source's
  [take-backs](../upstreams.md#take-backs), a version's rows as one line, filtered by source and
  name; **Lift…** and **Take back…** of any source's version. Until this release a lift was the
  CLI's or the API's alone.
- An upstream's page lists the [channels taking it](../upstreams.md#who-takes-an-upstream)
  (**Channels**, each opening the channel's Sources tab in its tenant), and the confirmations of its
  removal and of making it private or lazy count them.
- A server administrator in the server's view of a tenant attaches a document, a report among the
  kinds, on a release of any source: another source's on the server's route. A release's
  **Reports** card offered **Attach** on the tenant's own source's releases only.

### The console: credential rows and the paste block (spec 0053, phase 5c-7)

No migration, route or command changes: the console only.

- **The console's list tables' first column heads each row** (`th scope="row"`): a script that looks
  for a first-column value of a list by the role `cell` looks for the role `rowheader`. The
  catalogue's matrix and the pipeline keep `td`.
- The server's **Credentials** page writes [credential rows](../upstreams.md#credential-rows):
  **+ Credential** (not offered without `upstreams.client_key`), a row's **Change…**, **Remove…** and
  **Check now**; a saved row is checked at once, and each check's outcome is said in words. The
  checks shown are the page's own: no check is stored. A file entry offers none.
- **New upstream** takes a source's [paste block](../upstreams.md#the-paste-block), one JSON object
  (`prefix`, `keys`, and `token_url` with `client_id` or neither; an optional `v`, 1, any other
  refused; any other member ignored): its prefix and keys fill the form, and with a token endpoint and
  client one **Add** makes the credential row (public releases allowed only when checked), the
  upstream naming it and the row's check, unless the block's row (its endpoint and client) covers the
  prefix, which is named and checked. The block's client at that endpoint's host with rows for other
  hosts only makes the form make none. A source that prints a block for its readers prints this
  object, without `v`.
- An upstream's last run and its cells say a credential row's outcome in words beside the text that
  carries it (`upstream.auth: the client is refused (<outcome>)`, `upstream.auth: no token
  (<outcome>)`, `egress-host: <host>`), which is unchanged.

### The bootstrap: credential rows, the tenant's keys, the server's section (spec 0053, phase 5c-6)

No migration: the schema stays at 76. No route or command changes. A section that uses none of
the new members keeps its digest and needs nothing.

- **New in the section** ([bootstrap](../configuration.md#bootstrap)):
  - `credentials`: the server's [credential rows](../upstreams.md#credential-rows), each with the
    members `credential add` takes (`name`, `prefix`, `token_url`, `client_id`, `scope`,
    `audience`, `allow_public`), checked at load as the `POST` checks them and refused without
    `upstreams.client_key` or under a name of `upstreams.credentials`; planned `credential <name>`,
    made before the upstreams, which may name them. A row is made once: a credential changed in the
    section later changes no row.
  - `publisher_keys`: the tenant's [publisher keys](../publishing.md#publisher-keys), each
    `{public_key, lifetime}`, `lifetime` a duration from the apply (`8760h`, at least a minute; not
    the CLI's `-expires 365d`); planned `publisher-key <fingerprint>`, added after the grants
    whatever `publishers.tenant_keys` says. A key the tenant holds is `same`, expired or not;
    `-rearm` then `-adopt` adds again a key removed since, but refuses one removed as stolen
    (`take_back_since`) and not added again since, while its event is kept (`events.retention` only:
    `events.max_rows_per_tenant` no longer removes a tenant's `publisher.key.remove` events).
- **Whose section it is**: `publisher_keys` is a tenant's part, so on a single-tenant server a
  section naming it is the server's tenant's, and on a multi-tenant server it needs `tenant.name`; a
  section of `versions`, `upstreams` and `credentials` alone is the server's, and `-adopt` changes
  nothing for it (it has no tenant).
- **The plan's order** is the apply's: the credential rows and the upstreams are listed before the
  channels.
- **What kista says**: when the section changed after it was applied, `serve`'s warning is now `the
  section changed after it was applied: it is not applied again; change what it made through the API
  (or kista admin bootstrap -accept)`, with `changed=<fields>` (and `tenant=<name>` for a tenant's
  section only); `kista admin bootstrap` ends its error with `change what it made through the API,
  or kista admin bootstrap -accept`. A server's section applied says `serve: bootstrap applied: the
  server's section`, and `kista admin bootstrap` `admin bootstrap by <actor>`, naming no tenant.

### The bootstrap: what a channel takes (spec 0053, phase 5c-5)

No migration: the schema stays at 76. No route or command changes.

- **A bootstrap upstream names no channel**: `bootstrap.upstreams[].channel` is refused as an
  unknown key, and kista does not start. Change the configuration with the image: a channel names
  what it takes ([bootstrap](../configuration.md#bootstrap)). An upstream a signed channel followed
  is in that channel's `follows` (`auto`, as before); one a passthrough channel followed is that
  channel's `upstream`, and says `visibility: public`: an upstream's visibility is `private` unless
  written, whatever takes it, and the configuration is refused with `a passthrough channel's
  upstream is public: add "visibility: public" to upstream <name>`.

  ```yaml
  # before
  channels: [ { name: prod, kind: signed, key: "azure:kista-channel" }, { name: core, kind: passthrough } ]
  upstreams:
    - { name: vendor, kind: repository, prefix: "https://repo.example/vendor/prod", keys: ["sha256:…"], channel: prod, platforms: [linux_amd64], extensions: [ { name: acl } ] }
    - { name: duckdb, kind: duckdb-core, channel: core, platforms: [linux_amd64], extensions: [ { name: httpfs } ] }
  # now
  channels:
    - { name: prod, kind: signed, key: "azure:kista-channel", follows: [ { source: "upstream:vendor" } ] }
    - { name: core, kind: passthrough, upstream: duckdb }
  upstreams:
    - { name: vendor, kind: repository, prefix: "https://repo.example/vendor/prod", keys: ["sha256:…"], platforms: [linux_amd64], extensions: [ { name: acl } ] }
    - { name: duckdb, kind: duckdb-core, visibility: public, platforms: [linux_amd64], extensions: [ { name: httpfs } ] }
  ```

- **Only a section with `upstreams` changes its digest**, since its upstreams lose `channel` and its
  channels gain what they take. `kista serve` logs the change once and starts; `kista admin
  bootstrap` (`-dry-run` too) exits `1`, naming `channels` and `upstreams`, until you take the
  section with `kista admin bootstrap -accept` (or start from a fresh store). A section without
  `upstreams` keeps its digest, because the new members are left out of it while unused: it needs
  nothing. The sections the Azure template and the Marketplace application write have no upstreams.
- **New in a channel**: a signed channel's `hold`, `follows` and `rules`, and a passthrough
  channel's `upstream`, an upstream of the section's or one the server has. Each is planned (`hold
  <channel>`, `follow <channel> <source>`, `rule <channel> <name>`, `passthrough <channel>
  upstream:<name>`), checked as `channel hold`, `channel follow`, `channel source` and `channel
  create -upstream` check it, and made after the grants: the holds, then the rules, then the
  follows. One that exists with other settings is refused, nothing written; a hold cleared to none
  and a rule naming a removed source count as absent and are made, and a rule a follow wrote that
  names the section's source takes the section's mode (one naming another source is refused). A
  follow is `auto` and a rule `manual` unless the section says otherwise, as the API has them. A
  hold is a duration, as the API takes it (`24h`, `0` for none; not the CLI's `2d`), up to
  `limits.ceilings.max_hold`.
- **The plan**: an upstream's item no longer names a channel, and a follow that exists is `same`
  (it had no item). A section of `upstreams` alone, with or without `versions`, is the server's: its
  upstreams are made and the section is recorded without a tenant.

### One tenant by default (spec 0051)

A server that is told nothing is **single-tenant**: one tenant, `main` (`serve.default_tenant`
names another), whose channels answer at `https://<host>/<channel>` as well as at
`https://<host>/<tenant>/<channel>`. A server of several tenants says `serve.multi_tenant: true`
([The server's flavour](../configuration.md#the-servers-flavour)).

- **Change the configuration in the same change that moves the image to this release** (both
  settings are file-only; an older kista refuses them as unknown keys, so a rollback to an older
  image needs the line removed):
  - a store with several tenants: `serve.multi_tenant: true`;
  - a store whose one tenant is not `main` (say `acme`): `serve.default_tenant: acme`, or
    `serve.multi_tenant: true`;
  - a store whose one tenant is `main`: nothing, but the first start marks `main` as the holder
    of the host's short prefixes for good: a deployment that will add tenants sets
    `serve.multi_tenant: true` now.

  Without it the new replicas refuse to start, naming the tenants and the setting
  (`tenant acme is active or suspended, and this server is single-tenant …: set
  serve.multi_tenant: true …, or serve.default_tenant: acme`), and the old ones keep serving.
  `kista admin` runs either way.
- **A bootstrap section** whose `tenant.name` is not `main` is refused at load on a single-tenant
  server: set `serve.default_tenant` to it, or `serve.multi_tenant: true`. On a single-tenant
  server the name may be left out (the same section, the same digest); a section of `versions`
  alone is the server's, and its events have the subject `server`. On a multi-tenant server a
  section naming `channels`, an `issuer`, `grants` or the tenant's fields still needs the name.
- **Migration `0076_short_prefix_mark`** adds a nullable column to `tenants`. It keeps
  `min_reader` (75): older replicas run beside it. A single-tenant server marks its tenant's row
  where it makes the tenant, or at its first start (an upgraded store's tenant), and a later
  single-tenant start under another tenant is refused. `tenant show` and the tenant's API answer
  show it (`short_prefix_at`).
- **Before the upgrade, change what you run:**
  - `kista admin tenant create <name>` and `POST /api/v1/tenants` with any name but the server's
    tenant's, on a single-tenant server: `409` (the CLI exits `1`), naming `serve.default_tenant`.
    Scripts that make their own tenant run with a multi-tenant configuration.
  - `kista admin tenant delete` and `DELETE /api/v1/tenants/{t}` of a single-tenant server's tenant:
    `409`.
  - A new tenant or channel named `livez`, `v2`, `auth`, `oauth`, `login` or `assets`: `400` (any
    server); one that exists keeps being served. On a single-tenant server a new channel named as a
    tenant (a deleted one's too): `409`, and the bootstrap's plan refuses it. On any server a new
    tenant named as a channel of the tenant holding the short prefixes: `409`.
- **What changes:**
  - On a single-tenant server, `kista admin migrate` and the first start of `kista serve` make
    the tenant on a store that holds none, unless the bootstrap section is that tenant's
    (`tenant.create` by `system:bootstrap`); a make that fails stops the start. A store of
    deleting or deleted tenants alone, without the tenant, does not start, unless the bootstrap
    section is the tenant's: make it with `kista admin tenant create <tenant>`.
  - The short form: on a single-tenant server a path's first segment that is a tenant's name (a
    deleted one's included) is the long form, and any other is a channel of the tenant; both forms
    give the same answers. A channel named as a tenant is reachable by its long address alone, and
    `serve` logs each at start. `kista admin bundle export` takes a plan source's short prefix of
    the server's own channel as its own.
  - `GET /api/v1/console` has `default_tenant` on a single-tenant server.
  - The API's routes, a token's canonical audience (`<public_url>/<tenant>`), the console's paths and
    the events keep the tenant's name.

### The CLI's server forms (spec 0053, phase 5c-4)

No migration: the schema stays at 76. No route changes. `kista admin` gains the server's forms of
what the API had; the old forms below are usage errors (exit `2`), and scripts move:

- **Credentials** ([Commands](commands.md#credentials)): `upstream credentials` is `credential list`
  (the same two tables). New: `credential show`, `add`, `set`, `remove` and `check` write and check
  [credential rows](../upstreams.md#credential-rows) as `/api/v1/credentials` does (`check` exits
  `1` unless the outcome is `ok`), and `credential client-key` prints the server's client key's
  public key alone on standard output, its fingerprint and protection on standard error.
  `credential set` keeps every member a flag leaves out, unlike the API's `PUT`. `upstream
  credential <name> <credential>` is unchanged.
- **Attachments**: `attachment add|list|show|readers|administrators|remove` take a source in place
  of a tenant: `attachment list acme geo` is `attachment list tenant:acme geo`, and an upstream's
  entry is `upstream:<name>` (a removed one's `upstream-id:<id>`). They act as the server's routes
  do: `list` shows every document of the source's entry (it showed what the tenant saw, other sources'
  documents through its visibility rows among them; a tenant's view is read on its routes), with a
  `BUILD PURGED` column. A first argument that is no source's form is a usage error.
- **Visibility rows**: `documents list <tenant>`, `documents set <tenant> <source> <extension>` and
  `documents clear …` read and write a tenant's rows, as `GET`, `PUT` and `DELETE
  /api/v1/tenants/{t}/documents…` do, with the same events.
- **Metadata**: `catalogue meta <tenant> <source> <name>` is `catalogue meta <source> <name>`, the
  server's route, which reads and writes every source's entry, a deleted tenant's too (an entry's
  metadata is the catalogue's, not a tenant's).
- **A malformed source is a usage error** (exit `2`; it was `1`, and `catalogue list` and
  `license list -source` answered an empty table, exit `0`) in every command that takes one, as an
  argument or as `-source`: `catalogue meta`, `take-back`, `lift`, `show`, `list` and `take-backs`,
  `channel follow`, `unfollow` and `source -set`, `release place`, `license …`, `attachment` and
  `documents`. A source is `tenant:<name>`, `upstream:<name>` or `upstream-id:<id>`. `-source` on
  a subcommand that takes none (`catalogue add` and `show`, `license verify`) is a usage error too,
  as on the others it was.
- **Paged lists stop on a failure**: `upstream cells`, `upstream channels` and `documents list`
  exit `1` when a later page fails or ends where its cursor stood (the rows read before it
  printed); `upstream cells` and `upstream channels` printed an `error:` line and exited `0`.

### The catalogue for a channel's administrators (spec 0053, phase 5c-3)

No migration: the schema stays at 76. No route is added or removed.

- **A channel's administrators read the catalogue** ([The catalogue](../catalogue.md)): `GET
  /api/v1/tenants/{t}/catalogue`, `…/catalogue/sources`, `…/catalogue/{source}/extensions/{ext}`
  and that entry's `GET …/meta` and `…/icon` answer a principal holding `admin` on one of the
  tenant's channels, of any package type, with a fresh token as any management read (they were
  `404`): every entry, source and build, with the rules (`rules`) and placements (`placed`) of the
  channels it administers only, and `set_by` of the tenant's own source's metadata. A tenant
  administrator's answers do not change; an `admin` grant of one package type reads as an
  administrator of that type's channels. An extension's or a group's administrator, an auditor and a
  holder of `promote` or `install` alone stay at `404`; writing an entry's metadata, a purge, a
  take-back and an upload by hand stay the tenant's administrators'.
- **The console**: a signed channel's **Follow a source** suggestions (the sources list) are offered
  to the channel's administrators (they were a tenant administrator's); a passthrough channel's
  Follow form only to the tenant's administrators, whose choice its upstream is (the API refused its
  channel's administrators already); an entry's page reads the sources list itself for a caller
  without the home, and offers no **Place…** on a removed source; a channel's administrator's home
  stays **Channels**.

### The server's reads: downloads by source, the channels taking an upstream (spec 0053, phase 5c-2)

No migration: the schema stays at 76. Two routes are added, a server administrator's; the
statistics' and the lists' answers change as below.

- **Downloads by source** ([Observability](../observability.md#downloads-by-source)): `GET
  /api/v1/stats/downloads?source=…&from=&to=&type=&group=` reads downloads across tenants, by any of
  a source's forms (repeated, or left out for every source, grouped by `source`), `tenant` a
  dimension. It is what spec 0036's distributor statistics (`GET /api/v1/distributor-stats/downloads`,
  removed by spec 0053 phase 2) became: daily rows read live (no weekly snapshots, so no week
  "not computed yet"; a tenant whose deletion starts drops out of what was answered before, and
  `statistics.retention` prunes old days), no minimum number of tenants, no public tenants
  (`statistics.distributor_min_tenants` and `statistics.public_tenants` stay gone). A reader of the
  weekly figures asks one ISO week at a time (`from` its Monday, `to` its Sunday) with
  `group=tenant,extension`, which keeps an answer small; reads `count − authenticated` as the
  anonymous downloads; takes the old `public` part (the public tenants') as the sum of the rows whose
  `tenant` is one of its public tenants; and applies its own anonymity floor by `tenant`. Several
  sources are named in batches (a URL's length bounds a request). More than 100,000 rows in an
  answer is `400` `too-many-rows`. There is no command: the route is the API's.
- **The channels taking an upstream** ([Who takes an upstream](../upstreams.md#who-takes-an-upstream)):
  `GET /api/v1/upstreams/{name}/channels` and `kista admin upstream channels <name>` list the
  channels of any tenant that follow the upstream, rule its names or hold its releases, `rules`
  counting the channel's own rules (`auto` or `manual`, and a follow's once it no longer follows);
  a removed upstream by `upstream-id:<id>`.
- **A tenant's statistics** (`GET …/stats/downloads`, `GET …/stats/usage`): past the row bound the
  problem type is `too-many-rows` (it was `invalid`), the detail "more than 100,000 rows: narrow the
  range"; a dimension `group` names twice is read once (it was answered twice in `group`); a
  `source` is no longer answered `unknown`: a count without its source, which no store made since
  spec 0053 phase 4a holds, is left out of the read of every source and has no label.
- **Cursors**: every paged list refuses a `cursor` that does not decode to UTF-8 text without a NUL
  byte (`400`, "the cursor is not one this server returned"). The cursors of an upstream's cells, a
  group's members, a channel's pins and its retention plan changed form: one an older replica
  returned is refused the same way during a rolling upgrade, and the client starts the list again.

### One label for a source, a deleted tenant's builds, what kista says (spec 0053, phase 5c-1)

No migration: the schema stays at 76.

- **One label for a source** ([a source's forms](../api.md#a-sources-forms)): every answer and
  event names a source by the form that reaches it. A removed upstream is `upstream-id:<id>` in a
  tenant's answers too (they said `upstream:(removed)`: the catalogue's entries, a channel's
  sources and their `serving` and `available`, releases, follows, decisions, blocks' builds, the
  retention plan, statistics grouped by `source`, documents and the visibility rows, a follow's
  `follow.skip` `winner`, `source.set`'s `before`); a deleted tenant's source is `tenant:<name>`
  in lists too (they said `tenant:(removed)`). A client comparing a `source` with
  `upstream:(removed)` or `tenant:(removed)` compares with these forms, and tells a deleted tenant
  by the [sources list](../catalogue.md#the-sources-a-tenant-reads)'s `removed`.
  `?source=upstream:(removed)` on the catalogue names no source: it matches nothing.
- **Events name the source resolved, when they are written**: the `install` event's `source` was
  the stored form (`upstream:<id>`, `tenant:<id>`) and is now `upstream:<name>` or `tenant:<name>`;
  a placement by hand (`release.place`) and a decision (`decision.set`, and the decision's answer)
  named the source as the caller typed it (`upstream-id:<id>` of a live upstream, say) and now name
  it `upstream:<name>`. An event written before a source's removal keeps the label it had.
- **A deleted tenant's builds**: on a tenant's routes every caller, the server token too, reads a
  deleted tenant's entries, their metadata and icons and their documents (`?source=tenant:<name>`)
  while the sources list names it (a build of it is in the catalogue): those reads answered as for an
  unknown name before; once nothing of it is listed they answer as for an unknown name again (the
  documents' list empty, as the catalogue's). A server administrator purges its builds (the console's
  **Purge…** on the entry's page, `DELETE /api/v1/catalogue/builds/{id}`) and reads its documents on
  the server's routes always. A follow, a rule, a placement or a decision of a deleted tenant is still
  `400` "… is no source". The documents' `?source=` naming no source the caller reads answers an empty
  list, no longer `400`.
- **Event labels**: `follow.set`, `follow.clear` and `source.set` name the source resolved too; an
  upstream's removal writes each follower's `follow.clear` with `upstream-id:<id>`, and
  `upstream.remove` carries the `id`; the collector's `attachment.remove` labels every source. The
  daily statistics count an install's installers under its release's stored source, as its downloads
  (the event's label resolved back only for a release gone).
- **The entry's answer** (`GET …/catalogue/{source}/extensions/{ext}`) names its `source` by its
  form, whichever form the path named; `GET …/follows/upstream-id:<id>` of a live upstream answers
  `200`, as `PUT` does.
- **What kista says names no history**: a removed command or flag no longer prints a line naming
  its replacement; it is an unknown one, a usage error (exit `2`, the usage). This page maps each to
  what is, in the section that removed it: `release add`, `release promote`, `release place
  -early`, `upstream add -channel`, `upstream hold` and `publisher hold` (phase 4d); `publisher …`,
  `-domain`, and `tenant limits -bytes|-upstreams|-publishers` (phase 5a); `catalogue withdraw`,
  `catalogue purge <tenant> <build-id>`, `upstream revocations`, `upstream revocation lift`,
  `upstream add -revocations`, `tenant publisher-key remove -purge-held` (phase 5b-1);
  `client-key` (phase 5b-4); every `upstream …` and `bundle …` command given a tenant, and `bundle
  import -any-tenant` (phase 5b-6). `publish.providers` is an unknown key in the configuration,
  refused at start as any is (its message no longer names trusted publishing); a `publisher:`
  principal in a grant is an unknown principal kind (`400`, naming the kinds there are);
  `?purge_held=` on a key's removal is answered by the route's one refusal, "the parameter is
  take_back_since, once"; `?origin=` on the documents' lists stays `400`, its text now "written_by
  (source or server) names a document's writer". `licenses.keys` is an unknown key, refused at start as any is (it was
  ignored with a warning).
- **`blocked` leaves the cells**: no intake records a cell `blocked` (since phase 5b-6), and
  `?outcome=blocked` (`kista admin upstream cells -outcome blocked`) is now `400`, naming the
  outcomes; the console's outcome filter no longer offers it.

### Upstreams and bundles at the server (spec 0053, phase 5b-6)

An upstream is the server's: a server administrator adds and changes it at `/api/v1/upstreams…`,
and any tenant's channel follows it, takes a name from it by a rule, or places its builds
([Upstreams](../upstreams.md)). A bundle's uploads and imports are the server's too.

- **Check before the upgrade, with the old binary**: migration `0075_server_upstreams` refuses what
  `0074_upstream_names` refuses (an upstream, a build, or a row naming a source, a licence and a
  document among them) and a bundle's upload or import (`SELECT COUNT(*) FROM bundle_uploads`,
  `… FROM bundle_imports`), naming the first and ending "start from a fresh store"; it applies
  nothing. A freshly bootstrapped store passes, its tenants, channels, keys, issuers, grants and
  credential rows with it; one whose bootstrap made upstreams does not.
- **Migration `0075_server_upstreams`** drops the tenant from `upstreams` (a name unique on the
  server), `bundle_uploads`, `bundle_imports`, `license_syncs` and `sources` (a tenant's source is
  its tenant by its id, an upstream's no tenant's). It raises **`min_reader` to 75**: stop every
  older replica first.
- **Before the upgrade, change the configuration** (each is refused as an unknown key):
  - `upstreams.credentials[].tenants`: a file entry is the server's, sent to its prefixes;
  - `upstreams.bundle_keys[].tenants`: a pinned key signs for the server's bundle-mode upstreams;
  - `upstreams.bundle_sources[].tenants`: an entry covers its prefixes;
  - `limits.ceilings.tenant_cells`: `limits.ceilings.upstream_cells` bounds each upstream's matrix,
    and `limits.ceilings.upstreams` counts the server's upstreams.

  The bootstrap's tenant `upstreams` stay: each is sugar for an upstream of the server's (made when
  none of its name exists, reused when one has exactly the section's spec, its keys, platforms and
  allowlist included, refused when its spec differs, a part of it too) and its `channel`'s follow;
  its `credential` names a file entry or a credential row. Every upstream a section would make
  counts against `limits.ceilings.upstreams` when the section is planned.
- **Before the upgrade, change what you run:**
  - The upstream routes move: `/api/v1/tenants/{t}/upstreams…` is `404`, and every one of them is at
    `/api/v1/upstreams…`, a server administrator's (the relay's `…/licenses` and `…/licenses/sync`,
    `…/names`, `…/cells` included). So do a bundle's: `/api/v1/tenants/{t}/bundle-uploads…` and
    `…/bundle-imports…` are `404`, at `/api/v1/bundle-uploads…` and `/api/v1/bundle-imports…`; an
    upload's body takes no `any_tenant`.
  - Every `kista admin upstream …` and `kista admin bundle …` command takes no tenant: `upstream add
    <name> …`, `bundle import <file>`, `bundle plan`, `bundle export -plan …`. The old form, and
    `bundle import -any-tenant`, exit `2`, a usage error. A channel still follows with
    `kista admin channel follow <tenant>/<channel> upstream:<name>`.
  - An upstream's entry's metadata is read and written by a server administrator at `GET` and `PUT
    /api/v1/catalogue/{source}/extensions/{ext}/meta` (any source, a deleted tenant's too), or
    written on a tenant's route as the server's write; a tenant's administrator writing it on the
    tenant's route gets `403`. `kista admin catalogue meta <source> <name>` without a tenant takes
    the server's route.
  - A bundle plan names no tenant; one written by an older kista still imports (its tenant informs
    only). An export reads the server's upstreams, or the signed channel a plan source's prefix
    names (`<public_url>/<tenant>/<channel>`).
- **What changes:**
  - A run's actor is `system:upstream:<name>`. An upstream's events (`upstream.*`, a run's
    `catalogue.arrival`, `upstream.rejected`), a bundle's (`bundle.*`, subjects `import:<id>`,
    `upload:<id>`, `manifest:<id>`) and the relay's `license.sync` are server events. A change of an
    upstream renews the snapshots of every channel taking it.
  - An upstream's arrivals are placed at once in the passthrough channels following it and, for a
    lazy or pull-through fetch, the channel asked; every other channel, of any tenant, by the
    placement pass (it skips suspended and deleting tenants), which an arrival now starts at once
    rather than at its next minute. A tenant's publication is placed at once in its own channels, in
    the others by the pass. The pass looks at `catalogue.placement_workers` channels at once (4, a
    new setting), at a follow or rule again only for builds since its last look the channel serves
    and has no release of, and, started by an arrival, at the arriving source's follows and rules
    only.
  - A lazy mirror's first request is answered `503`, never `404`, while its build is coming or in
    the catalogue already (another tenant's ask or a run brought it) and the channel can still take
    it by itself (no release of it there in any state, not taken back, purged for good or blocked):
    the request's offer places it from the catalogue, asking the upstream nothing, reachable or not,
    and the retry is served. A lazy run places the cells it was asked for in no signed channel.
  - A lazy or pull-through fetch is admitted per asking tenant: the `upstreams.pull_*` shares and the
    lazy gate per host are the asking tenant's.
  - A server administrator making a followed `duckdb-core` upstream private or lazy proceeds: the
    passthrough channels following it keep the follow and serve and take nothing until it fits
    again, then the pass places what arrived meanwhile with the upstream's visibility then; each of
    their tenants is told (`follow.unfit`, then `follow.fit`). Removing it drops its follows
    (`follow.clear`).
  - No tenant places a removed upstream's leftovers by hand, the upstream's former tenant included:
    a removed source brings no new release in any channel.
  - Another tenant's upstream is no longer refused: any upstream may be followed, ruled, placed by
    hand, named as a passthrough channel's `upstream` and named in a licence import.
  - Licences: a relay's or a bundle's server rows are every tenant's to serve, their keys read
    server-wide; their changes are told at the server and in every tenant whose channels serve the
    entry. The server's licence views carry no `upstream_tenant`. The relay's card is on the
    server's upstream page in the console (**Sync licences**), no longer the tenant's.
  - An export carries an upstream source's server rows only, never a tenant's own licence import
    into the upstream's entry; a signed channel's source carries the licences its tenant serves. It
    no longer withholds a body a tenant blocked: a block acts where that tenant places and serves.
  - Credentials: `GET /api/v1/credentials` lists no `tenants`, and a row's `used_by` is
    `[{"upstream"}]`; `credential.change` is told at the server only.
  - `bundles.max_uploads` counts the server's uploads not yet imported, and the server imports one
    upload at a time.
  - The sources list names every live upstream; `own` marks the tenant's own source only. A
    tenant purges builds of its own source only (an upstream's `404`); a server administrator purges
    any.
  - Intake consults no tenant's block, and no cell is recorded `blocked`.
  - Deleting a tenant marks its own source removed and leaves upstreams, bundles and the upstreams'
    entries' metadata.
  - The console: **Upstreams** and **Bundle uploads** are in the server area; the tenant's
    Upstreams tab goes.

### Every tenant reads every source (spec 0053, phase 5b-5)

A tenant reads the whole catalogue: every source's entries, any tenant's own and every upstream's
([The catalogue](../catalogue.md#take-another-tenants-builds)), and a channel takes another tenant's
own source as it takes its own.

- **Check before the upgrade, with the old binary**: migration `0074_upstream_names` refuses what
  `0072_server_licences` refuses (an upstream, a build, or a row naming a source, a licence, a
  document and a document's visibility among them), naming the first and ending "start from a fresh
  store"; it applies nothing, as every migration of spec 0053's phase 5 that changes meaning. A
  freshly bootstrapped store passes, its tenants, channels, keys, issuers, grants and credential rows
  with it; one whose bootstrap made upstreams does not.
- **Migration `0074_upstream_names`** makes an upstream's name unique among the server's live
  upstreams, whatever their tenants (a removed one's name is free again). It raises **`min_reader`
  to 74**: stop every older replica first.
- **What changes:**
  - Adding an upstream whose name another tenant's live upstream holds is `409` ("an upstream of the
    name exists on the server: names are unique across tenants"), and the bootstrap refuses it the
    same way, writing nothing. A name shaped as an id (a UUID) is `400`.
  - `GET …/catalogue/sources` (and `kista admin catalogue sources <tenant>`) lists the sources with a
    build and the tenant's own, marked `"own": true`; another source is still named by typing it.
  - Sources resolve server-wide wherever a caller names one: `tenant:<a tenant's name>` (any
    tenant's, a deleted one's too), `upstream:<name>` (a live upstream), `upstream-id:<id>` (any
    upstream, a removed one too) ([The sources a tenant reads](../catalogue.md#the-sources-a-tenant-reads)).
  - The catalogue (`GET …/catalogue`, `kista admin catalogue list|show`), an entry's metadata and icon
    (another tenant's source's without `set_by`), a block's builds, the licence keys
    (`…/license-keys`), decisions and the attachment list's `?source=` take or show any source. The
    catalogue's `?source=` may repeat, each matched by the source it names. `…/license-keys` without
    `?source=` lists the entries the tenant has to do with (its own sources, its licences' entries,
    the sources its channels take).
  - A rule, a follow, a placement by hand take any tenant's own source; another tenant's upstream is
    `400` until upstreams are the server's (and as a passthrough channel's `upstream`, and as a
    licence import's entry): phase 5b-6, above, lifts it.
  - A removed source brings no new release: a follow of a removed upstream and a placement by hand
    of a removed source's build are `400` ("… was removed"), but a leftover of the channel's
    tenant's own removed upstream. A deleted tenant's name answers as an unknown one ("… is no
    source"), but on the licence routes of a tenant that releases its build or holds a licence of it.
  - A tenant's deletion drops the other tenants' follows of its source and their decisions of it,
    each follower told (`follow.clear`); the releases they took stay, its licence keys keep counting
    there, and a licence of it is renewed (imported, made public or private) where the tenant still
    releases a build of it.
  - `?source=` with an empty value on the catalogue names no source: every entry.
  - A release of another tenant's or of an upstream's build shows only `placed_by` and `placed` in
    its `provenance` (no upstream URL, credential, key or fingerprint); `placed_by` is masked as
    `created_by` is.
  - Writes stay on the tenant's sources: another tenant's metadata is `403`, its build's purge
    `404`. A purge of the tenant's build that another tenant's channel holds is `409`, "a release
    holds the build, in another tenant's channel: take the version back, after which a server
    administrator drops its releases".
  - In a take-back's or a lift's events, `channels` counts the source's tenant's own channels in that
    tenant, and every tenant's at the server.
- **Before the upgrade, change what you run:** the server's routes and commands name an upstream
  `upstream:<name>` (a removed one `upstream-id:<id>`), no longer `upstream:<id>`: the take-back,
  the lift and the take-backs list (`/api/v1/catalogue/…`, `kista admin catalogue take-back|lift|
  take-backs`), the server licence rows (`/api/v1/licenses?source=`, `kista admin license … -server
  -source`), the server's documents (`/api/v1/catalogue/{source}/…/attachments`) and the visibility
  rows (`…/tenants/{t}/documents/{source}/…`); their answers and the server's events
  (`license.change`, `license.remove`) name it so too. `upstream:<id>` names no upstream (no name is
  shaped as an id), so a script that sent it gets `404` (`400` on the licence routes): send the name,
  or `upstream-id:<id>`.

### Credentials at the server (spec 0053, phase 5b-4)

A credential is the server's: the configuration file's entries, and **credential rows** a server
administrator writes at `/api/v1/credentials` with no restart, in one name space. Every row signs
its `private_key_jwt` assertion with the server's one **client key**, the setting
`upstreams.client_key` ([Upstreams](../upstreams.md#credential-rows),
[The client key](../signing-keys.md#the-client-key)).

- **Check before the upgrade, with the old binary**: migration `0073_server_credentials` refuses what
  `0072_server_licences` refuses (an upstream, a build, or a row naming a source) and a tenant's
  credential (`SELECT COUNT(*) FROM tenant_credentials`: names cannot be merged across tenants),
  naming the first and ending "start from a fresh store"; it applies nothing. A freshly bootstrapped
  store passes, also one whose bootstrap registered a tenant's client key. A store that holds tenant
  credentials but no upstream need not start fresh: remove them with the old binary
  (`DELETE /api/v1/tenants/{t}/credentials/{name}`) and upgrade.
- **Note the tenants' client keys first**, with the old binary or in the database:
  `SELECT tenant_id, fingerprint, signer_ref FROM client_keys`. The migration drops their rows: the
  references are no longer in kista, and the keys stay in their key sources for you to keep (one may
  become `upstreams.client_key`) or retire.
- **Migration `0073_server_credentials`** drops `tenant_credentials` and `client_keys` (a client
  key's row is its signer reference: the setting names the key now; its fingerprint stays registered,
  marked a client key's, so the key may become the server's client key and never a channel key) and
  makes `credentials`, a name unique server-wide. It raises **`min_reader` to 73**: stop every older
  replica first.
- **Before the upgrade, change the configuration:**
  - `upstreams.tenant_credentials_public`, `tenant_token_max_size` and `tenant_token_max_life` are
    refused, as any unknown key: a row's own `allow_public` replaces the first, and
    `upstreams.token_max_size` and `token_max_life` the other two (the same defaults and bounds).
  - `bootstrap.client_key` is refused: name the key in `upstreams.client_key` (the same reference a
    tenant's client key had is fine). The old binary refuses `upstreams.client_key` as an unknown
    key: change the configuration together with the binary. A bootstrap section that drops
    `client_key` has another digest: `serve` notes it once, and `kista admin bootstrap` answers that it
    changed (naming `client_key`) until you take it with `kista admin bootstrap -accept`.
  - A file entry named `client-key` is refused: it is the route of the client key, and a bootstrap
    channel's `key` that is `upstreams.client_key`'s reference is refused (listed twice).
- **New refusals at start**: kista does not start while a name is both a file entry and a credential
  row (rename the entry, or remove the row with a kista whose file lacks it), nor when
  `upstreams.client_key` names a reference not allowed, a key its source does not have (AWS KMS,
  Google Cloud KMS, Azure Key Vault or Vault answering that it does not exist), a key of the wrong
  purpose, one that fails a check, or a fingerprint registered to another key (a channel key's, or an
  attestation key's of an earlier release). A key source that fails (unreachable, a timeout, access
  denied) is a warning: the key is opened at its first use once the source is back, with no restart.
- **Before the upgrade, remove from what you run:**
  - `tenants/{t}/client-keys…`, `tenants/{t}/credentials…` and `tenant-credentials` (`404`):
    a server administrator reads and writes rows at `GET`, `POST /api/v1/credentials`,
    `GET|PUT|DELETE …/credentials/{name}` and `POST …/{name}/check`, and the client key's public
    key at `GET /api/v1/credentials/client-key`.
  - `tenant:<name>` as an upstream's credential: a row is named by its bare name (an upstream is a
    server administrator's from phase 5b-6, above).
  - `kista admin client-key add|list|retire`: it exits `2`, a usage error; the client key is `upstreams.client_key`.
  - The event kinds `client_key.add` and `client_key.retire` (a `kind` filter naming them is `400`);
    `credential.add`, `credential.change` and `credential.remove` are server events, with
    `allow_public` in place of `key` and `fingerprint` (a change also in the tenants whose upstreams
    name the row).
  - Log alerts on `a tenant's credential brought no token`: the line is now `a credential row brought
    no token` (WARN), and a refused client of a row is an ERROR, `the identity provider refuses kista's
    own client; check the credential row`.
- **What changes:**
  - `GET /api/v1/credentials` lists the file's entries (`origin: file`) and the rows
    (`origin: row`, every member, `used_by` the upstreams that name each); `kista admin upstream
    credentials` prints the rows in a second table.
  - `limits.ceilings.credentials` (default 100) counts the server's rows.
  - A row is not added while an upstream names its name already (`409`): clear their credential
    first. A row made after a build arrived does not make that build's releases publishable: a row
    removed and added again (a prefix change is one) leaves the builds that arrived before it private.
  - The console: the tenant's **Client keys** card goes; the server's **Credentials** page lists the
    rows beside the file's entries and shows the client key's public key to copy.
  - A tenant's deletion record lists its channel keys only; a record written before keeps the client
    keys it listed, `kind` `client`.

### Server licence rows (spec 0053, phase 5b-3)

A licence is a tenant's own row, imported by its administrators or a server administrator, or a
**server row**: what an upstream's relay or a bundle's import brings, served by every tenant whose
channel serves the entry, a tenant's own row of the entry winning there while it counts
([Licensing](../licensing.md#server-rows)).

- **Check before the upgrade, with the old binary**: migration `0072_server_licences` refuses what
  `0071_documents` refuses (an upstream, a build, or a row naming a source, a licence and a document
  among them) and a document's visibility row (`SELECT COUNT(*) FROM tenant_documents`), naming the
  first and ending "start from a fresh store"; it applies nothing. A freshly bootstrapped store
  passes.
- **Migration `0072_server_licences`** makes `licenses` again, empty: an `id` key, `tenant_id`
  nullable (none: a server row), one row per (tenant, type, name, entry) and one server row per
  (entry, type, name); `source` and `upstream_id` go (the level says how a row arrived, its entry
  the upstream). It raises **`min_reader` to 72**: stop every older replica first.
- **Before the upgrade, remove from what you run:**
  - A tenant's removal or visibility change of a relayed licence (`DELETE` or `POST
    …/tenants/{t}/licenses/{name}/public|private?source=upstream:<name>`): `403` with the problem
    type `forbidden`. A server administrator removes a server row or changes its visibility at
    `DELETE /api/v1/licenses/{name}?source=upstream:<name>` (phase 5b-5; a removed upstream's
    `upstream-id:<id>`) and `POST …/{name}/public|private` (or
    `kista admin license remove|public|private -server`); the tenant imports a licence of its own into
    the entry, which then wins in it while it counts.
  - Expecting the relay or a bundle to replace a tenant's import, or `license.change` naming the
    import a relay replaced: a tenant's import is its own row, never replaced by them. A bundle no
    longer refuses `superseded` over an administrator's import: a bundle's licence is a server row
    too, beside it.
  - Expecting an upstream's removal (or its tenant's deletion) to remove the licences of its entry
    (`license.remove` with reason `upstream removed`): a removed source keeps its licences, bound to
    its id, served nowhere, ended by the expiry pass; a server administrator removes its server rows.
  - A tenant licence write carrying a tag read from a server row: a server row's ETag is `"s<N>"`,
    and a tenant's write with it is `403` (an import with it makes the tenant's own row).
- **What changes:**
  - **A tenant's licence answers carry `level`** (`tenant` or `server`); a tenant lists its own rows
    and the server rows of its sources' entries, an entry's two side by side; `license list` has a
    `LEVEL` column and `license show` a `level:` line.
  - **Serving**: `<prefix>/-/licenses/<name>` and `-/licenses` serve the tenant's own row of the
    entry the channel serves the name from while it counts (within its grace, its key not refused
    and declared by a live build there), else the server row; visibility and grants decide only on
    the licence chosen.
  - **`older` is per level**: a licence is compared with its entry's rows of its own level only (a
    tenant's, or the server's).
  - **Until upstreams are the server's** (phase 5b-6, above), an upstream is a tenant's, so its
    server rows are served by that tenant alone (no other tenant's channel takes its builds), and
    they verify against the keys live for its entry in that tenant.
  - **Events**: a server row's changes (`license.remove` by the relay, the expiry pass or a server
    administrator; `license.change`) are told at the server and in the tenant whose sources hold the
    entry, naming it `upstream:<name>` (phase 5b-5; a removed upstream's `upstream-id:<id>`); `license.sync`, the relay's run, stays
    the upstream's tenant's. A relay no longer writes `license.change`.
  - **The console**: a tenant's Licences mark a server row and offer no change of it; the server
    scope has **Licences**, the server rows of a package type with **Make public**, **Make private**
    and **Remove…**.

### Documents and their visibility (spec 0053, phase 5b-2)

A document ([Attachments](../attachments.md)) is about a source's build, not a tenant's: a tenant
writes its own source's documents, never a report; a server administrator writes any source's, any
kind, and says which tenants see an entry's documents.

- **Check before the upgrade, with the old binary**: migration `0071_documents` refuses what
  `0070_taken_back` refuses (an upstream, a build, or a row naming a source, a take-back included)
  and any document (`SELECT COUNT(*) FROM attachments`), naming the first and ending "start from a
  fresh store"; it applies nothing. A freshly bootstrapped store passes.
- **Migration `0071_documents`** makes `attachments` again, empty: a document names its source,
  package type, name and body hash, and its writer (`written_by`: `source` or `server`), with no
  tenant, `origin` or the feed's and statement's columns; it makes `tenant_documents` (a tenant,
  package type, source and name: the tenant sees the entry's documents). It raises **`min_reader`
  to 71**: stop every older replica first.
- **Before the upgrade, remove from what you run:**
  - A report posted on a tenant's route by a tenant's principal (`POST /api/v1/tenants/{t}/extensions/{ext}/attachments?kind=report`):
    `403` with the problem type `forbidden`. Post it with a server token (at `POST
    /api/v1/catalogue/{source}/extensions/{ext}/attachments`, the source named `tenant:<name>` or
    `upstream:<name>` (phase 5b-5), or on the tenant's route), or with `kista admin attachment add` (the CLI writes as
    the server), and make the entry's documents visible to each tenant that should read them: `PUT
    /api/v1/tenants/{t}/documents/{source}/extensions/{ext}`.
  - A tenant's document about a body of another of its sources (an upstream's build): `400`. A
    tenant writes about its own source's builds only; the server writes about an upstream's.
  - `origin` in the documents' answers and the `?origin=` filter (now `400`): read `written_by`
    (`source` or `server`) and `source`, the entry's source. `attachment list`'s `ORIGIN` column is
    `WRITTEN BY`, after a new `SOURCE`.
  - Reading documents through the index without a token that holds an install grant covering the
    name (or a server administrator's): the public view, a grantless token and a server token that is
    no administrator's list none, and their rows carry no `attachments`. An install holder's token
    sees the `readers` heads, as before.
  - The block routes of documents (`GET …/tenants/{t}/blocks/{hash}/attachments`, `DELETE
    …/attachments/{id}`): gone (`404`); a document goes with its body's last build.
- **What changes:**
  - **Who sees a document**: a tenant sees its own source's documents (the server's report on its
    build included), an entry's documents a server administrator made visible to it (the server's
    and the source's `readers` heads), and an upstream source's own (none arrive yet); its
    administrators and auditors see the chains its own source wrote, whole, and the heads of the
    others. The visibility (`readers` or `administrators`) is its writer's to set: a tenant changes,
    supersedes and removes only its own source's documents (another writer's: `403`); a server
    administrator (and the CLI) writes as the server on any route, and changes and removes any.
  - **A document goes with the last build of its body**, a blocked one's too (a blocked body's
    report no longer outlives its builds); a purge deletes the source's own documents of the body,
    and the tombstone keeps the server's (listed on the server's routes as `build_purged`, removed
    only by a server administrator).
  - **`limits.ceilings.attachments`** counts the documents a source writes of its own (the server's
    are bounded by its operator), `attachment_heads` the heads per source's entry, body, kind and
    writer.
  - **Events**: `attachment.add`, `attachment.change` and `attachment.remove` carry `source` and
    `written_by` in place of `origin` (and `package_type` for another type); a tenant's own act is
    told in the tenant only, the server's at the server and in the source's tenant, the collector's
    removal of a server's document at the server (`system:gc`). A tenant's visibility rows are told as
    `documents.set` and `documents.clear` in it, at the server and in the source's tenant (these two
    naming the tenant).
  - **The console**: the Reports block names who wrote each document and offers to change only the
    tenant's own source's; a tenant attaches no report.

### Take-backs, the build's lifetime, tenant keys and the `publish` verb (spec 0053, phase 5b-1)

A tenant is a source like any other: its administrators take back its own versions, a server
administrator takes back any source's and alone lifts a take-back, a remote's revocations are no
longer read, a build lives as long as the catalogue keeps it, and `publish` is a publisher key's
alone.

- **Check before the upgrade, with the old binary**: migration `0070_taken_back` refuses what
  `0069_sources` refuses (an upstream, a build, or a row naming a source: a channel's rule or
  follow, a decision, a purged slot, an entry's metadata, a licence, a withdrawn version, download
  statistics of a source), naming the first and ending "start from a fresh store", with the same
  check query as [phase 5a-4](#the-sources-and-the-catalogue-lifted-spec-0053-phase-5a-4); it
  applies nothing. A freshly bootstrapped store (tenants, channels, keys, issuers, grants, groups;
  no `bootstrap.upstreams`) passes. To start from a fresh store, follow
  [phase 4a](#rules-and-follows-on-the-catalogue-spec-0053-phase-4a-a-fresh-store).
- **Migration `0070_taken_back`** makes `taken_back` (a row per build of a taken-back version and
  one for the version, with its reason, who took it back and when), drops
  `withdrawn_versions`, `upstream_revocations`, `upstream_blocks`, `upstream_yanks`, the upstreams'
  `revocations` and `revocations_etag`, and the builds' `withdrawn_reason` and `revoked_at`, and
  adds `builds.purged_at` (a purged build's tombstone). It strips `publish` from every grant and
  group grant, deletes a grant left with no verb, and deletes a grant that became the same as
  another (the older stays). It raises **`min_reader` to 70**: stop every older replica first.
- **Before the upgrade, remove from what you run:**
  - `publish` in `bootstrap.grants` (the bootstrap refuses it, and kista does not start) and in
    scripts' `grant add -verb publish` (`400`). A principal that published with `publish` uploads
    by hand only as a tenant administrator (`admin` on the tenant, never on an extension); CI
    publishes with the tenant's [publisher keys](../publishing.md#publisher-keys).
  - The removed routes and members: `POST …/catalogue/{source}/extensions/{ext}/versions/{v}/withdraw`
    (now `…/catalogue/extensions/{ext}/versions/{v}/take-back` on the tenant's route, or
    `/api/v1/catalogue/{source}/…/take-back`, the server's), `…/upstreams/{name}/revocations[/{build}]`,
    an upstream's `revocations` member at creation (`400`, an unknown member), `?purge_held=true` on a
    key's removal (`400`: `take_back_since` is the one parameter); the catalogue's `revoked` list, a build's
    `revoked_at`, the problem type `revoked`; `older_than_source`'s `revocations_unknown`. A build's
    `withdrawn_reason` stays in the catalogue's answers, now read from the take-back's row, for
    every source and every reader, and a release of a taken-back build carries it too.
  - The CLI's `REVOKED` columns (`catalogue list`, `catalogue show`): gone, and `WITHDRAWN` is now
    `TAKEN BACK`; scripts reading the columns by position or name adjust.
  - The removed commands and flags, which exit `2` (a usage error), with their replacements: `catalogue withdraw`
    (`catalogue take-back <source> <name> <version> -reason <text>`, `catalogue lift <source> <name>
    <version>`), `catalogue purge <tenant> <build-id>` (`catalogue purge <build-id>`), `upstream
    revocations`, `upstream revocation lift`, `upstream add -revocations`, `tenant publisher-key
    remove -purge-held` (`-take-back-since <RFC 3339 time>`).
  - Alerts on the events `upstream.revocation`, `upstream.revocations` and
    `upstream.revocation.lift`: they are no longer written, and a `kind` filter naming them is `400`.
- **What changes:**
  - **Take-backs** ([Upstreams](../upstreams.md#take-backs)): the tenant's administrators take back
    their own source's versions that have a build (the console's **Take back…**); a server
    administrator any source's, a version not arrived yet too, by `POST
    /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back`, naming an upstream
    `upstream:<name>` (phase 5b-5; a removed one `upstream-id:<id>`, its `id` in the upstream's answer
    and in `upstream list` and `upstream show`). Only a server administrator lifts one (`DELETE /api/v1/catalogue/take-backs?source=&name=&version=`,
    `kista admin catalogue lift`); `GET /api/v1/catalogue/take-backs` lists every source's. A
    take-back reaches every tenant holding the version, and no build of it arrives again from that
    source; taking it back again replaces the reason (on the tenant's route, not over a take-back
    the server wrote). The reason goes with the mark, to every reader; who took it back only to the
    source's tenant (a server administrator's or the CLI's read as `server`) and the server. A
    take-back binds one source: block a body to keep it out of a tenant's channels from any source.
  - **Events of a take-back**: `catalogue.withdrawn` gains `by` (masked in the source's tenant as
    its other actors are) and `rows`, and its `channels` counts every channel it bumped, in any
    tenant (each other tenant's own event, without `by`, counts its own, and may come twice after a
    crash; a new reason is told again at most once in 10 seconds); `catalogue.lift` is new. A mirror's cell
    refused for a taken-back version has the new outcome `taken_back` (`upstream cells -outcome
    taken_back`): a filter or an alert on cell outcomes takes it.
  - **A remote's revocations are never read or applied** (the owner's decision): a mirror of a kista
    no longer reads `-/revocations` (a store holding an upstream does not pass the check, so none
    was applied here). A version removed at the remote is no longer synced, and what landed stays:
    block or take back here what must go. A bundle's revocations are ignored, and an export writes
    none. `-/revocations` is still served until a later phase. Whether a `repository` mirror's
    source is a kista (`remote_kista`) is now read from the first page of its `-/names`, for a
    mirror with `*` only.
  - **A stolen key** is removed with `take_back_since=<time>` (a time in the future is `400`): every
    version it published since then is taken back, served nowhere at once, with the reason `its
    publisher key was removed` (before, `purge_held` purged what no release held and left the rest
    served, revoked).
  - **The build's lifetime**: a release no longer takes its build out of the catalogue; a tenant's
    own builds stay until purged; `catalogue.keep_landed` trims upstream sources only. A purge (of a
    build no release holds, a once-released or taken-back one too, by the tenant's administrators or
    a server administrator) keeps the build's row as a tombstone: the version stays immutable for
    every tenant, and the same body published again brings it back. `catalogue.max_bytes` counts a
    source's backlog only, the stored bodies of its builds no release holds (released builds count
    nothing), evicting an upstream's trimmed builds, least recently used first, before it refuses;
    a dry run evicts nothing. A removed upstream, and an entry or a platform removed from one,
    keeps no build that no release holds.
  - **`publishers.tenant_keys`** ([configuration](../configuration.md#publishers), on by default):
    off, a server administrator adds and removes a tenant's publisher keys and no tenant principal
    uploads by hand: those are `403` with the new problem type `forbidden`. The tenant's answer
    (`GET /api/v1/tenants/{t}`) carries it as `tenant_keys`, and the console hides those controls.
    `server.start` digests the `publishers` section too (15 sections).
  - **Events**: a tenant source's `catalogue.arrival`, `catalogue.meta`, `catalogue.purge`,
    `catalogue.withdrawn` and `catalogue.lift` are also server events (past
    `events.max_rows_per_tenant` at the server, these copies go first and the server's own events
    stay); `catalogue.purge` gains `source` and `releases`, and loses `key` and `reason`; `publisher.key.remove` carries
    `take_back_since` and `taken_back` instead of `purge_held`, `purged` and `kept`.
  - **The developer kit**: extension-ci-tools `0f64905` or later still works unchanged (it publishes
    with a key).

### The sources and the catalogue lifted (spec 0053, phase 5a-4)

The catalogue is the server's: a build, its licence keys and an entry's metadata belong to their
source, not to a tenant, and every source is a row of its own (`sources`), a tenant reading the
builds of its sources.

- **Check before the upgrade, with the old binary**: migration `0069_sources` refuses what
  `0068_tenant_keys` refuses (below: an upstream, a build, or a row naming a source), with the same
  check query (its `publishers` line gone at level 68), and applies nothing. A store that passed
  0068 and holds no upstream, no build and no row naming a source since passes.
- **Migration `0069_sources`** makes `sources` with one row for each tenant (its own source, removed
  for a tenant being deleted or deleted, at its deletion's start), and makes `builds`,
  `build_license_keys`, `entry_meta`, `releases` and `release_signatures` again, empty, without a
  tenant's id (a release keeps its channel's tenant; its source has no default). It raises
  **`min_reader` to 69**: stop every older replica first; a level-68 binary no longer starts here.
- **A tenant's deletion** removes its sources (its own and its upstreams') at the delete: a
  publication or a fetch in flight then gets the closed tenant's answer (`404`), and a bundle import
  stops, as any write to a deleting tenant does. The reaper no longer deletes the tenant's builds,
  their licence keys or its entries' metadata and icons: what its own source published and the
  catalogue keeps (its landed builds, within `catalogue.keep_landed`, and its withdrawn builds), with
  their bodies and the identifiers they record (`created_by`, `provenance`, `set_by`,
  `withdrawn_reason`), stays; a build that was only released is collected a grace after its last
  use ([Deleting a tenant](tenants-and-channels.md#deleting-a-tenant)).
- **A removed upstream's builds** stay its tenant's: it lists and purges them until the collector or
  the trim takes them; nothing arrives from it.
- **The collector** looks at every source's builds, server-wide; it no longer fills `used_at` and
  `body_len` of rows an older replica wrote (none runs at level 69).

### The publishers become the tenant's keys (spec 0053, phase 5a-3)

A tenant publishes as itself: what its CI publishes, what its principals holding `publish` publish
and what its administrators add by hand are one source, the tenant's own, `tenant:<tenant>`, and CI
signs with the tenant's **publisher keys** ([Publishing](../publishing.md#publisher-keys)).

- **Check before the upgrade, with the old binary**: migration `0068_tenant_keys` refuses a store
  that holds an upstream, a publisher, a build, or a row naming a source (a channel's rule or
  follow, a decision, a purged slot, an entry's metadata, a licence, a withdrawn version, download
  statistics of a source), naming the first and ending "start from a fresh store"; it applies
  nothing. A store bootstrapped with `bootstrap.upstreams` is refused (its upstreams); a
  bootstrapped store without upstreams (tenants, channels, keys, issuers, grants, groups) passes.
  For each tenant, `kista admin upstream list <tenant>`, `publisher list <tenant>`, `catalogue list
  <tenant>` (its builds, and its `WITHDRAWN` versions), `license list <tenant>`, and for each of its
  channels `channel source <tenant>/<channel>` (rules) and `channel follow <tenant>/<channel>`
  (follows) must list nothing. The whole check, decisions, purged slots, entries' metadata and
  download statistics included, is one query with the database's own client (`sqlite3 <file>`,
  `psql`, `sqlcmd -d <database> -Q "<query>"`): every row must be `0`. It is for a store at level
  51 or later; below it, drop the lines of what the store does not have yet, which holds nothing
  (`decisions` from level 51, `entry_meta` 44, `withdrawn_versions` 41, `channel_follows` 37,
  `channel_sources` 32; the two download lines from 45, when they gained `source`).

  ```sql
  SELECT 'upstreams' AS what, COUNT(*) AS n FROM upstreams
  UNION ALL SELECT 'publishers', COUNT(*) FROM publishers
  UNION ALL SELECT 'builds', COUNT(*) FROM builds
  UNION ALL SELECT 'channel_sources', COUNT(*) FROM channel_sources
  UNION ALL SELECT 'channel_follows', COUNT(*) FROM channel_follows
  UNION ALL SELECT 'decisions', COUNT(*) FROM decisions
  UNION ALL SELECT 'purged_slots', COUNT(*) FROM purged_slots
  UNION ALL SELECT 'entry_meta', COUNT(*) FROM entry_meta
  UNION ALL SELECT 'licenses', COUNT(*) FROM licenses
  UNION ALL SELECT 'withdrawn_versions', COUNT(*) FROM withdrawn_versions
  UNION ALL SELECT 'download_counts', COUNT(*) FROM download_counts WHERE source <> ''
  UNION ALL SELECT 'download_installers', COUNT(*) FROM download_installers WHERE source <> '';
  ```

  A store below level 67 is migrated to 67 first, then refused: restore the backup taken before
  the upgrade to go back to the old binary.
- **Starting from a fresh store**, when the migration refuses yours: follow "Starting from a fresh
  store" in [phase 4a](#rules-and-follows-on-the-catalogue-spec-0053-phase-4a-a-fresh-store), with
  what the old store's publishers held mapped so: each publisher's keys are registered on the
  tenant (`tenant publisher-key add`); a rule or a follow of `publisher:<name>` becomes one of
  `tenant:<tenant>`; a grant to `publisher:<name>` is not made again (a key needs none); a licence
  in `publisher:<name>`'s entry is imported into `tenant:<tenant>`'s. The publishers' builds are one
  source now, so two publishers' bodies of one version cannot both come back: the second is refused
  (`409`); publish a new version instead.
- **Migration `0068_tenant_keys`** drops `publishers`, makes `publisher_keys` again without
  `publisher_id` (a key is the tenant's; a fingerprint unique in the tenant), takes the kind
  `publisher` and `publisher_id` from `grants` and `package_group_grants` (an issuer's grants and
  the grants on extension groups are kept as they were; `issuer_id` is required), makes
  `build_license_keys` again for the sources `tenant` and `upstream`, and makes `ux_builds_slot`
  cover the tenant's own source. It raises **`min_reader` to 68**: stop every older replica first.
- **Before the upgrade, remove from what you run:** `limits.ceilings.publishers` (an unknown key:
  kista does not start), and every `publisher …` command and `/publishers` route from your
  scripts. `limits.ceilings.publisher_keys` now bounds a tenant's keys: 100 by default, expired keys
  not counted (before: 10 a publisher, expired ones counted), and every key it holds, expired ones
  included, at most twice it (remove expired keys to add more); a value of your own is per tenant
  now.
- **After the upgrade**, register CI's keys on the tenant (`kista admin tenant publisher-key add
  <tenant> <file.pub>`, `POST …/publisher-keys`, or the console's **Publisher keys**), and make the
  channels that should take CI's builds follow the tenant's own source (`channel follow
  <tenant>/<channel> tenant:<tenant>`) or name it in their rules.
- **What changes:**
  - **The source label.** The tenant's own source is `tenant:<tenant>` everywhere a source is named
    or answered (rules, follows, placements, the catalogue, metadata, withdrawals, statistics,
    licences: the entry `tenant:<tenant>`); the bare `tenant`, `publisher:<name>` and the licence
    entry form `publisher-id:<id>` are refused (`400`).
  - **A version is immutable in the tenant's own source**, as in every source: a second body of a
    version is `409`, whichever channel the first one went to (before, the tenant's own source kept
    its versions per channel).
  - **The tenant's own source is a source as any other**: a channel follows it and takes its names
    by `auto` rules (before, never), and what arrives from it, `catalogue add` included, is placed
    at once by the channels that take it. What a principal holding `publish` publishes is that
    source too, so it is placed by those follows and `auto` rules without `promote` (before, a
    tenant principal's publication was placed by hand only).
  - **Licence keys**: every build of the tenant's own source records its key block, an
    administrator's upload too, and a malformed one is refused (`400`, `license_keys`).
  - **A key holds no grant** and publishes any name of the tenant: the actor of every key's request
    is `publisher:<tenant>`; `whoami` answers `{"tenant", "source", "key"}`; a key no longer reads
    releases or places, nor reaches anything on a channel (`401`). A grant naming `publisher:<name>`
    is refused (`400`). The publication's answer has no `publisher_id`. Each key has its own upload
    slots (`publish.max_per_principal`) and its own metadata write rate. A key removed while its
    attachment is in flight fails it (`401`), as a publication and a metadata write already did.
  - **Events**: `publisher.add` and `publisher.remove` go; `publisher.key.add` and
    `publisher.key.remove` are the tenant's (subject `tenant:<name>`, no `publisher` member). A
    `kind` filter naming a kind that went is `400`. The member `key` is a publisher key's id
    wherever a key acted, with `fingerprint` beside it: `catalogue.arrival` and `attachment.add`
    gain them for a key's publication and attachment, and `catalogue.meta`'s `key` is the key's id
    (before: its fingerprint); `catalogue.purge`'s `key` is the removed key's. An upstream's
    `catalogue.arrival` names the key that verified its file `upstream_key` (before: `key`). Alerts
    that read these members change with them.
  - **The developer kit**: move the `_kista_publish.yml` pin (and an extension's
    `extension-ci-tools`) to extension-ci-tools `0f64905` or later, which works with a tenant's
    keys and with an older kista. An older kit's `kista_publish.py --check` fails against this
    kista (it looks in `whoami` for a publisher's grants, which a key's `whoami` does not answer), so
    its `_kista_publish.yml` publishes nothing, and its `--entry-summary` and `--icon` stop before
    the upload. From `0f64905` the kit has no `--channel` and `--catalogue` (nor the workflow's
    `channel` and `catalogue` inputs): it publishes into the catalogue, the one route; drop them
    from your workflows.

### One storage domain and the channels limit (spec 0053, phase 5a-2)

- **Check before the upgrade, with the old binary**: `kista admin tenant list` shows each tenant's
  `DOMAIN`. A tenant that is not deleted (live, suspended or being deleted) on a domain other than
  `default` stops the upgrade: a store below level 66 is migrated to 66 first, then
  `0067_one_storage_domain` refuses it, naming the tenant and its domain, and applies nothing more.
  - A tenant **being deleted** only needs waiting: upgrade once `tenant list` shows it deleted (the
    old binary's reaper finishes it); the migration then deletes its leftovers.
  - Any other such tenant means a fresh store (the refusal ends "start from a fresh store"): restore
    the backup taken before the upgrade to go back to the old binary, and follow "Starting from a
    fresh store" in [phase 4a](#rules-and-follows-on-the-catalogue-spec-0053-phase-4a-a-fresh-store).
- **Migration `0067_one_storage_domain`** keeps every body, icon, document and upload chunk in one
  storage domain, `default`: it copies that domain's pin of its store (kind and id) into
  `deployment`, and drops the table `storage_domains`, the column `tenants.storage_domain` and the
  limits' columns `tenants.limit_bytes`, `limit_upstreams` and `limit_publishers`; the limit
  `channels` stays. A deleted tenant's leftovers on another domain (rows of `blobs`, `blob_claims`,
  `blob_tombstones`, `icon_claims` and `icon_tombstones`) are deleted; their objects stay in that
  domain's store, which kista no longer uses: **delete that domain's objects after the upgrade**
  (its prefix; its whole bucket, container or directory only if no other domain, `default`
  included, uses it: two domains could share a bucket under different prefixes). It raises **`min_reader` to 67**: stop every older replica first.
- **Before the upgrade, remove from what you run:**
  - every `blob.domains` entry but `default`: the configuration holds one domain, named `default`,
    and kista does not start with another;
  - `bootstrap.tenant.domain` and the limits `bytes`, `upstreams` and `publishers` (in `limits:` and
    in `bootstrap.tenant.limits`): refused as unknown keys, and kista does not start. Removing
    `bootstrap.tenant.domain` (or a limit) changes the section's digest, and so does this version
    itself for a section that named no domain (its digest included the default one): `kista serve`
    logs the change once, and `kista admin bootstrap` (`-dry-run` too) exits `1` until `-accept`
    ([bootstrap](../configuration.md#bootstrap));
  - `-domain` in `tenant create`, `blob verify` and `blob gc`, and `-bytes`, `-upstreams` and
    `-publishers` in `tenant limits`: refused (exit `2`, a usage error);
  - `storage_domain` in `POST /api/v1/tenants`, and `bytes`, `upstreams` and `publishers` in a
    tenant's limits (`PUT …/limits`, `POST /api/v1/tenants`'s `limits`): refused (`400`). A client
    that sends every limit drops these three first.
- **On Azure Container Apps and the Marketplace**, the `<prefix>-bootstrap` job runs `bootstrap
  -dry-run` and exits `1` once the digest moved. Take the section once with `-accept`: change the
  job's arguments, start it, and put them back (the next deployment of the template does too). The
  arguments start with `-`, which `az containerapp job update --args` takes for options of its own,
  so set them as a JSON array on the resource:

  ```sh
  az resource update -g kista -n kista-bootstrap --resource-type Microsoft.App/jobs \
    --set 'properties.template.containers[0].args=["admin","-config","env:KISTA_CONFIG","bootstrap","-accept"]'
  az containerapp job start -g kista -n kista-bootstrap
  az resource update -g kista -n kista-bootstrap --resource-type Microsoft.App/jobs \
    --set 'properties.template.containers[0].args=["admin","-config","env:KISTA_CONFIG","bootstrap","-dry-run"]'
  ```

  On the Marketplace the job is in the application's managed resource group.
- **What replaces them.** Nothing bounds the bytes of a tenant's placed builds any more:
  `catalogue.max_bytes` bounds each source's backlog (its builds placed nowhere and its entries'
  icons) only. A tenant's upstreams and publishers are bounded by `limits.ceilings.upstreams` (100)
  and `limits.ceilings.publishers` (200; removed with publishers in phase 5a-3, above): the 101st
  upstream and the 201st publisher are refused with `400` again, as before spec 0038, not `429
  tenant-limit`, which is now the channels limit's only. The tenant record, the console's Tenants list and `tenant list` no longer show a domain,
  and the console's Limits page shows channels only. The metric `kista.tenant.limit.refusals`
  counts `channels` only.

### The catalogue's and pull-through's settings (spec 0053, phase 5a)

No migration. Limits that were fixed in the code are settings, with the values they had as defaults
([Configuration](../configuration.md)):

- **Delete `catalogue.max_entries` from the configuration before upgrading**: it is removed, and
  `kista serve` and every `kista admin` command refuse a file that sets it, as any unknown key. A
  source's builds placed nowhere are bounded by `catalogue.max_bytes` alone; to keep a source's
  backlog small, lower `max_bytes`.
- `catalogue.keep_landed` (3) is how many versions of a name a publisher or the tenant keeps
  landed in the catalogue. Lowering it is one-way: the next sweep unlands the older versions.
- What a replica fetches at once and keeps waiting: `upstreams.max_per_host` (2),
  `upstreams.pull_queue` (256), `upstreams.pull_tenant_share` (32), `upstreams.pull_caller_share`
  (8), `upstreams.pull_max_per_tenant` (4), `upstreams.pull_tenant_per_minute` (60),
  `upstreams.pull_max_per_host` (1), and `upstreams.negative_max` (10,000 cells remembered as not to
  fetch again).

### The removal (spec 0053, phase 4d)

- **Migration `0066_remove_home_channel_and_holds`** drops the columns `upstreams.channel_id` (with
  its index and foreign key), `upstreams.hold_seconds`, `publishers.hold_seconds`,
  `builds.available_at`, `releases.publisher_statement` and `releases.publisher_signature`, and the
  table `follow_skips`, and adds `channel_sources.replaced` (the removed source a rule replaced,
  below). It gives every rule without a mode one: `manual` where the rule names a removed source, or
  where the channel's releases of the name from its source all came by promotion or a placement by
  hand (a promotion gate stays a gate); otherwise `follow` where the channel follows the rule's source, `auto` for a
  publisher or an upstream (what "the channel serves what lands" meant), and `manual` for the
  tenant's own source (`tenant`). The first placement pass after
  the upgrade looks at every converted rule: expect a burst of `source.waiting` events, one for each
  version waiting under a `manual` rule. A converted rule naming a lazy or pull-through upstream
  offers it the channel's misses of the name, which a rule without a mode never did. It deletes every
  channel's dismissal (a `dismiss` decision naming a channel, keyed to a follow's skip). It **raises
  `min_reader` to 66**: stop every older replica first. An older binary would write the dropped
  columns and table: a home channel, holds, skip rows, rules without a mode. The follows of
  upstreams made at an upstream's creation in its home channel (since phase 4a) stay, so a former
  home channel keeps following its upstream.
- **What changes.** A build reaches a channel only by the channel's rules and follows, or by a
  placement by hand; every build lands in the tenant's catalogue first (an upstream's run, a
  publication, an administrator's `catalogue add`). A placement by hand writes the name's `manual`
  rule where it has none, or where its rule names a removed source. A channel's hold, its delay, is
  the one delay, for automatic placements only.
  - **An upstream is made in no channel.** `kista admin upstream add … -channel <c>` is refused
    (exit 2, a usage error): add the upstream, then `kista admin channel
    follow <tenant>/<channel> upstream:<name>` (or `PUT /api/v1/tenants/{t}/channels/{c}/follows/upstream:<name>`, or the
    channel's Sources tab in the console). `POST /api/v1/tenants/{t}/upstreams` refuses a `channel`
    member (`400`, an unknown member), and an upstream's answer has no `channel` (nor `hold`). The
    bootstrap's `upstreams[].channel` stays, as sugar for the upstream and that channel's follow of
    it (in a passthrough channel, its one follow).
  - **Two upstreams may list the same name**: each is its own source, and in a channel that follows
    both the follow set first takes the name. The bootstrap no longer refuses a name listed by two
    upstreams of a channel, nor two `*` entries in one channel, and a repository mirror's `*` takes
    every name its source serves.
  - **Succession is gone** (spec 0031's): a rule naming a removed source (an upstream or a
    publisher removed) counts as no rule, and places nothing (a version of the removed source
    waiting for the channel's delay stays out). A miss of the name is offered to the channel's lazy
    and pull-through follows, and the name goes to the first follow set that offers it (has a build
    of it the channel can serve), whose rule (mode `follow`) replaces the removed one's when it
    takes the name. Nothing is transferred: the removed source's releases keep their source. The
    rule records the removed source it replaced, and the channel serves that one source's releases
    (the sources listing's `serving`, the CLI's last column `SERVING`) while the rule's new source
    has never had a current release of the name (also during the channel's delay); the new source's
    first current release ends it for good, whatever happens to that release later (a not-current
    placement does not end it; a private one, or one platform's, does). No licence is served
    meanwhile: licences follow the rule's source. A passthrough channel serves no replaced source.
    A placement by hand of the name writes its `manual` rule, as where it had none. A new upstream,
    or one removed and added again (a new source), takes nothing when it is added or lists a name
    later: its run lands its own builds (`landed`, not `unchanged`), and the channels following it
    take the names then; it carries none of the removed one's yanks or purges (block a body to keep
    it out). A passthrough channel whose upstream was removed and that follows another one takes
    the names once the new upstream brings their builds, and serves nothing of them until then.
    Removing a publisher renews every channel's snapshot of the tenant, as removing an upstream
    does.
  - **A bundle export from upstreams reads the catalogue** (until spec 0053 phase 6c), no channel
    involved: each cell from the upstream's own build its cell record holds (a `conflict` cell's: the
    newest build the catalogue kept for the cell that may leave), with the
    original bytes and signature from the source, whether a channel places it or not. A private
    upstream's cells and private builds leave only with `-private` (checked first, so nothing else of
    them is told: a private upstream's missing cell is `rejected` "private" too); a cell is
    `rejected` when the build is withdrawn ("withdrawn on the exporting kista"), its body blocked in
    the tenant ("blocked on the exporting kista"), or an applied (not lifted) revocation of the
    upstream's source covers it ("revoked by its source, applied on the exporting kista"). The
    bundle's revocations for an upstream source are the withdrawals, the tenant's blocks of its
    builds' bodies and the applied upstream revocations, not a channel's yanks. The outcomes "no
    channel on the exporting kista follows the upstream" and "not this source's build" are gone.
    What a site importing such a bundle gets differently: a plan's pinned `versions` export only the
    cell's current body (an older release the gateway's channel still serves is no longer exported:
    `missing`, "no release of the plan's versions"); a channel's yank on the gateway no longer keeps a
    body out of the bundle (only a block, a withdrawal or an applied upstream revocation does); and
    cells waiting for a gateway channel's delay, or under a `manual` rule there, now leave with the
    bundle (the site's own channels' rules and delay decide what it serves).
  - **Add and Promote are gone.** `kista admin release add` is gone: `kista admin catalogue add
    <tenant> <file> -name <name>`, then `kista admin release place <tenant>/<channel> -name <name>
    -source tenant -version <v>` (or let a rule or a follow take it). `-unchecked` is gone: the
    catalogue checks every build (spec 0008). `kista admin release promote` is gone: `release place`,
    with the same `-private` and `-not-current`.
  - **The channel's publication route answers `405`**: `POST
    /api/v1/tenants/{t}/channels/{c}/extensions/{ext}/releases?version=&platform=` (its `GET`, the
    channel's releases of the name, stays). Publish with `POST
    /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds?version=&platform=[&visibility=][&type=]`,
    the developer kit's route: it takes `publish` on the name tenant-wide (a grant without a
    channel) and no `current`. The developer kit and the extension template publish there by
    default.
  - **The promotion route answers `405`**: `POST …/channels/{c}/extensions/{ext}/releases/promote`.
    Use `POST …/channels/{c}/extensions/{ext}/releases/place` with `{"source": "…", "version": "…"}`
    and, as wanted, `"visibility": "private"`, `"current": false`, `"package_type"`. A placement
    takes `promote` on (channel, name), which `admin` does not imply, and nothing in the channel it
    comes from: a channel administrator who holds `promote` places any checked build of the
    catalogue the channel serves; a holder of `promote` alone places only builds live (active or
    deprecated) in the channel's previous channel of the [order](tenants-and-channels.md#the-channels-order),
    whose rule there names the same source, with that release's visibility. A revoked build (its
    publisher key revoked with `purge_held`, or its publisher removed, after it was released) is
    placed by no one: a placement by hand skips the version's revoked builds, and is refused only
    when nothing else of the version is left (`409`, problem type `…/revoked`, renamed from
    `…/held`: a script matching the type moves over).
  - **Events**: `release.add`, `release.publish` and `release.promote` are no longer written nor in
    `GET /api/v1/event-kinds`, so a `kind` filter naming them is `400`: read `catalogue.arrival`
    and `release.place`. `release.place` has no `early`, `catalogue.arrival` no `available_at`,
    `upstream.add` no `channel`, `source.set` no `arrival`; `catalogue.hold` is a channel's only,
    with no `source` and no `held`. Those already recorded stay until retention removes them.
  - **Signed requests and documents**: a publisher's signed request is kept on no release (the
    source is trusted): the migration drops the statements and signatures releases kept, and a
    release's answer has no `publisher_statement` or `publisher_signature`. The build records the
    key in its provenance, and a placement records who placed it. A publisher attaches documents
    (spec 0011) only to a body it published and that no other source of the tenant holds (a removed
    source's leftovers aside).
  - **A publisher's licence keys count from released builds only.** A key a publisher's build
    declares is live for its entry only while the build is released (active or deprecated) in a
    signed channel of the tenant serving the publisher for the name: a publisher's build in the
    catalogue alone no longer makes its key live, so the channel's delay covers a stolen publisher
    key, as the publisher's hold did. An upstream's build counts once it has landed in the catalogue
    (its bytes are its source's, by the source's signature), as before, until its upstream yanks it
    or blocks its body (or it is purged for good and released nowhere). This applies to the licence
    keys listing (`GET …/license-keys`, `license keys`) and to an import verified against an
    entry's keys (a licence of a publisher's version no channel released yet is `kid_untrusted`
    until one does). An upstream supplies a name to the licence relay while a build of it is in the
    catalogue (not withdrawn, revoked, blocked, or yanked or blocked by the upstream), whatever a
    channel's delay or yank, so the relay
    keeps its licence meanwhile; a bundle's licences are taken at import whatever the site channel's
    delay.
  - **Source holds are gone.** `kista admin publisher hold` and `kista admin upstream hold` are gone,
    and so are `PUT …/publishers/{p}/hold` and `PUT …/upstreams/{u}/hold` (`404`) and the `hold`
    member of a publisher and an upstream. `publisher list` has no `HOLD` column (its last),
    `publisher show` and `upstream show` no hold line; `catalogue list` has no `HELD` column and
    `catalogue show` no `HELD UNTIL` column (a script reading their columns by position moves
    over). The catalogue answers no `held` or `held_until` on its entries, and no `held` state nor
    `available_at` on its builds: a build is `available` or `withdrawn`, with `revoked_at` when
    revoked. `release place -early` and the place body's `early` are gone (`400`, an unknown
    member): a placement by hand never waits. The channel's hold stays (`kista admin channel hold`,
    `GET`, `PUT …/channels/{c}/hold`): automatic placements wait for it after each build's arrival.
    A passthrough channel's upstream is no longer checked for "no hold".
  - **Every rule has a mode.** A new rule set without one (`channel source … -set` without
    `-mode`, or `PUT …/sources/{name}` without `mode`) is `manual` (in a passthrough channel,
    `follow`); the migration converted the existing ones (above).
  - **A follow's skips are events only.** The follows' answers have no `skips` member and `channel
    follow`'s table no `SKIPPED` column (its last): a name a follow loses (another rule names another
    source) or does not take (its publisher may not publish it there) is told once as the event
    `follow.skip` (`source`, `name`, `reason`, `winner` when another source wins), when its source
    brings a new build of it. A channel's dismissal is gone: `PUT …/decisions` refuses a `dismiss`
    naming a `channel` (`400`); the tenant's dismissal (no channel, its `situation` the channels
    taking the name) and skips stay.
  - **The console.** **Promote…** (an extension's page in a channel, the catalogue entry's rule
    rows, the pipeline's Report & licence panel) is the place route: it places, in a signed channel
    where the caller holds `promote`, a version this channel serves (active or deprecated), from the
    source of the selected release, and no longer needs `publish` in the channel it promotes from.
    It offers a target the caller administers, or whose previous channel in the order is this one;
    a caller who cannot read the order (neither an auditor nor a channel administrator) is offered
    every signed channel where it holds `promote`, and kista decides (its `404` is worded: the
    target places only what its previous channel in the order serves). A channel's Sources tab
    suggests the tenant's upstreams and publishers to follow (to a tenant administrator), and an
    upstream's page shows the channels that follow it (**Followed by**). The decision queue's
    "Promote…" is "Place…". Gone: "Place early…" and the early checkbox, "Names a follow skips",
    held versions (chips, "until …", the catalogue's holds in "Holds ending within a day": only a
    channel's delay remains there), the publisher's and the upstream's Hold cards and the publisher
    list's Hold column, the upstream's Home channel field, column and row, the follows' Skipped
    column, and the release page's signed request. **New upstream** has no channel field: a channel
    follows the upstream from its Sources tab.
- **Before the upgrade**: move every script and CI job off what is gone: `upstream add -channel`
  (add, then `channel follow`), `release add` and `release promote` (`catalogue add`, `release
  place`), a publication on a channel's route (the catalogue's route, with `publish` granted
  without a channel and the channels following the publisher), `-early`, `-unchecked`, the hold
  commands and routes, event filters naming the removed kinds, and a match on the problem type
  `…/held`. A removed command or flag (`release add`, `release promote`, `upstream hold`,
  `publisher hold`, `release place -early`, `upstream add -channel`) exits `2`, a usage error.

### Follow modes, passthrough channels and the developer kit's route (spec 0053, phase 4c)

No migration. Phases 4a and 4b's mechanisms get their API, CLI and console; nothing goes yet.

- **A follow's mode over the API.** `PUT …/channels/{c}/follows/{source}` takes an optional body,
  `{"mode": "auto"}` or `{"mode": "manual"}`; without one (as before) a new follow is `auto` and an
  existing one keeps its mode. The follows' answers carry `mode`. The CLI's `channel follow … -mode auto|manual`
  sets it, and its table has a `MODE` column after `SOURCE`: a script reading its columns by
  position moves one over.
- **A passthrough channel following an existing upstream.** `POST …/channels` takes `upstream` with
  `kind: passthrough` (the CLI's `channel create … -kind passthrough -upstream <name>`): the
  `duckdb-core` upstream, made in another channel, is its one follow (removed in phase 4d: an
  upstream is made in no channel). `upstream` on a signed
  channel is `400`. A passthrough channel with no follow (none chosen at its creation, or its
  upstream removed) may follow a fit upstream (`PUT …/follows/{source}`, `channel follow`; a tenant
  administrator's), and its follow takes over a removed upstream's rules and releases of each name it
  takes, then or later (removed in phase 4d: a rule naming a removed source counts as none, and
  nothing is taken over); with a follow, `PUT` on it stays `400`.
- **The cells filter** refuses an outcome no cell records (`400`, naming the outcomes), where it
  answered an empty list: a script still asking for `released`, `yanked`, `retired`, `held`,
  `shadowed`, `other_source` or a dry run's `would_land` fails loudly now. `upstream cells -outcome`
  refuses it before its table (exit 2).
- **The catalogue's publication places at once.** `POST …/catalogue/extensions/{ext}/builds` lands
  a publisher's build, then the tenant's channels whose rules or follows take the publisher place
  it, as an upstream's arrivals are (each after its delay; a `manual` rule or follow leaves the
  version waiting); a tenant principal's build is placed by hand only, as before. The answer comes
  after those placements (the upload slot is released first) and adds `source` (`publisher:<name>`,
  the entry its metadata is written to) and `placed`, every channel the build is released in (it
  was always `[]`), now **left out** when a placement failed or could not be read (the placement
  pass finishes it). A script that placed by hand after publishing into a following channel finds
  the version placed (`200`).
- **Move publishers to the catalogue's route now**: spec 0053 phase 4d removes the channel's
  publication route. For each publisher: grant `publish` on its names without a channel (a grant on
  a channel does not reach the catalogue's route), make the channels that took its builds follow it
  (or give them rules naming it), and publish with `kista_publish.py` from extension-ci-tools
  `9ce3966` or later, which publishes into the catalogue by default (the extension template's
  `distribution.yml` pins it, without `channel`). A channel with a delay places the build when the delay ends. Until phase
  4d, a grant without a channel also reaches every channel's publication route.
- **The console** sets a follow's mode, creates a passthrough channel following a chosen upstream
  (and lets one whose upstream is gone follow another), and sets an upstream's own DuckDB versions; a
  `manual` follow's rules are in **Needs a decision** like a `manual` rule's, named so.

### Upstreams fill the catalogue (spec 0053, phase 4b)

- **Migration `0065_upstream_matrix`** adds an upstream's own list of DuckDB versions
  (`upstream_duckdb_versions`) and **raises `min_reader` to 65**: stop every older replica first.
- **An upstream fills the catalogue.** Its runs, lazy and pull-through fetches and bundle imports
  land builds in the catalogue as the upstream's, never straight into a channel; the channel an
  upstream is added in follows it (`follow.set`), and every channel whose rule names the upstream, or
  that follows it, places what arrives at once, as the placement pass would. Unfollowing the home
  channel leaves the upstream filling the catalogue for the channels that do take it. A lazy or
  pull-through upstream is asked from any such channel, not its home channel only. The migration
  makes the channel each upstream was made in follow it (`auto`), as adding it does now (removed in
  phase 4d: an upstream is added in no channel; a channel follows it with `channel follow`).
- **A cell's outcome** is the catalogue's: `landed` (a new build) or `unchanged` (a body the
  catalogue has), besides `conflict`, `missing`, `rejected`, `blocked` and `failed`; a dry run counts
  `would_land` (was `would_release`). The migration records a cell that said `released`, `yanked`,
  `retired` or `held` as `unchanged`, and removes one that said `shadowed` or `other_source` (the
  next run fetches it into the catalogue); a script or an alert reading those outcomes reads
  `landed` and `unchanged` now. `?outcome=` takes the new outcomes only (an older one is `400` from
  phase 4c, above). The event of a build an
  upstream brings is `catalogue.arrival` (with `upstream`, `url`, `key`, `trigger`, `bundle`);
  `upstream.release` is no longer written, its placements being `release.place`, and
  `?kind=upstream.release` on the events route is now `400` (an unknown kind): read
  `catalogue.arrival` and `release.place` instead.
- **Nothing an upstream does holds back what landed.** Pausing an upstream, narrowing an entry's
  `versions` or making a mirror lazy stops fetching, but a build in the catalogue stays the
  channels' to take: a version waiting for a channel's delay is placed when the delay ends. To keep
  one out, give the channel a `manual` rule of the name, yank it, or block it.
- **The matrix** is the server's DuckDB versions (a `dev` version only for a `repository`
  upstream), or the upstream's own list (`upstream add -duckdb-versions`, `upstream
  duckdb-versions`, the bootstrap's `duckdb_versions`): an eager mirror whose home channel served
  fewer versions than the server registers fetches the others too, into the catalogue, after the
  upgrade. Registering a version grows every matrix without a list of its own and makes those
  mirrors due; it is refused (`400`, naming the upstreams) when it would take one past the cells
  limits (`upstream_cells`, `tenant_cells`): give those upstreams their own list first. Adding a
  version to a channel changes no matrix.
- **Asks follow the channel.** A lazy or pull-through upstream is asked by the channel whose rule
  of the name (with a mode) names it, or which has no rule of the name and follows it as the first
  upstream listing the name; a channel's follow of a lazy or pull-through upstream lets its
  `install` holders drive its fetches.
- **An upstream's yank** (spec 0039, revocations on) yanks the build's releases in every channel,
  not its home channel only, and no channel places the build afterwards (a delayed channel, a later
  follow) until the yank is lifted.
- **A removed upstream's successor** takes the rules naming the removed one, for the names it lists,
  when it is added, when an entry is added to it and when its `*` discovers a name (spec 0031, until
  spec 0053 phase 5a), with their releases (removed in phase 4d: a rule naming a removed source
  counts as none, and nothing passes to a new upstream). A mirror's `*` now keeps a name another
  source of the tenant holds: the channel's rule of the name decides.
- **Until spec 0053 phase 6c**, a bundle export from upstreams still reads each upstream's home
  channel: a build its home channel unfollowed, holds back or never placed is not exported from that
  upstream (`missing`), though other channels serve it. Keep the home channel following an exporting
  upstream (removed in phase 4d: an export from an upstream reads its builds in the catalogue, no
  channel involved).

### Rules and follows on the catalogue (spec 0053, phase 4a): a fresh store

- **Migration `0064_rules_and_follows`** is the first of spec 0053's migrations that changes what
  the store means, and kista converts nothing: it **refuses a store that holds any upstream,
  publisher or build**, with `store: migration 0064_rules_and_follows: the store holds an upstream,
  which this migration does not convert (spec 0053: clean stores only): start from a fresh store`,
  and applies nothing. A store below level 63 is migrated to 63 first, then refused: restore the
  backup taken before the upgrade to go back to the old binary. A store holding only tenants,
  channels, keys, issuers and grants passes. It adds a follow's mode (`channel_follows.mode`, `auto`
  by default) and **raises `min_reader` to 64**: stop every older replica first. An older replica
  would place under a manual follow, by the old precedence, and with a source's hold. Spec 0053's
  phase 5a will refuse a store that is not clean again.
- **Starting from a fresh store**, when the migration refuses yours. Nothing is converted: what the
  old store held is made again, in this order.
  1. Stop every replica, and take a backup of the database and of each blob domain's store
     ([Backup and restore](backup-restore.md)).
  2. With the old binary, against the old database (restore the backup taken before the upgrade
     first if the new binary migrated it past the old binary's level), write down what the new one
     needs and the bootstrap does not carry: each tenant's blocks (`block list`) and withdrawn versions
     (`catalogue list`, `WITHDRAWN`), its licences (`license list`, `license show`, or the licence
     files you imported), its tenant credentials (`GET …/credentials`) and client keys
     (`client-key list`: their signer references), the server's DuckDB versions with their C API
     maxima (`version list`) and each channel's (`channel versions`), the channels' order
     (`channel order`), retention rules and pins (`tenant retention`, `channel retention`), each
     channel's hold, rules and follows (`channel hold`, `channel source`, `channel follow`), the
     upstreams (`upstream list`, `upstream show`), the publishers with their keys and grants
     (`publisher list`, `publisher key list`, `grant list`), and every channel's signing keys
     (`key list`: their signer references).
  3. Empty each blob domain's store, or point the domain at a new prefix: the store's marker,
     `kista-domain.json`, names the old deployment, and a new database refuses it.
  4. Create a new, empty database, point `store` at it, and start the new binary: the bootstrap
     makes its tenants, channels, keys, issuers and grants again.
  5. Register the server's DuckDB versions and C API maxima (`version add`, `version c-api`), then
     each channel's (`channel versions`), the channels' order and the retention settings.
  6. Register every channel key the bootstrap does not carry by the same signer reference (`key add
     … -signer <the same reference> -active`): the key pair is the same, so the keys DuckDB clients
     pinned stay valid. Register the client keys by their references and the tenant credentials
     again.
  7. Make the upstreams, the grants the bootstrap does not carry, the rules, follows and channel
     delays again, and register CI's keys: from schema 68 every publisher's keys are the tenant's
     (`tenant publisher-key add`), a rule or a follow of `publisher:<name>` is one of
     `tenant:<tenant>`, and no grant names `publisher:<name>`
     ([schema 68](#the-publishers-become-the-tenants-keys-spec-0053-phase-5a-3)); below it, the
     publishers with their keys.
  8. Apply the blocks and the withdrawals again (`block add`, `catalogue withdraw`: a version is
     withdrawn whether its builds have come back or not), before any build returns.
  9. Bring the builds back: the mirrors' runs fetch theirs; CI publishes again (from schema 68 into
     the tenant's one source: a second body of a version is `409`); the tenant's own uploads (`release add`, `catalogue add`; `release add` removed in phase 4d:
     `catalogue add`, then `release place`) and bundle imports are uploaded again.
  10. Import the licences again (`license import`).
- **What changes.**
  - **A follow has a mode** as a rule has: `auto` (the default) or `manual`, which takes the
    source's names and leaves their versions to an administrator. The API, the CLI and the console
    set it from spec 0053 phase 4c on; until then a follow is `auto`.
  - **Precedence.** A follow takes any name of its source: the skips "the tenant uses it from
    another source" and "contested" go. A rule of the name stays, whoever wrote it (an
    administrator, a placement by hand, an arrival, another follow): a follow whose source it does
    not name loses the name, and between two follows of a channel the one set first wins only a
    name with no rule. A name a follow loses is a skip, and the event `follow.skip` once per new
    build. A follow of a publisher still takes only the names the publisher may publish in the
    channel.
  - **Placing by hand is the manual rule**: a placement where the name has no rule writes its
    `manual` rule, whoever places (`source.set` with `arrival` false). A holder of `promote` who does
    not administer the channel places a version live in the channel's previous channel of the
    [order](tenants-and-channels.md#the-channels-order), which must serve the name from that source,
    private where it is private there (no longer one live where it may publish), and nothing without
    a previous channel.
  - **The one delay is the channel's.** An automatic placement (a rule's, a follow's, a mirror's run
    into its channel) waits for the channel's hold only: a publisher's or an upstream's hold delays
    none of them any more. A source's hold still holds its versions from a placement by hand
    (`early`) and a promotion, until spec 0053 phase 4d removes source holds. Give a channel the
    delay its source's hold gave it before.
  - **Revoking a stolen key** with `purge_held` purges every build published with it that no
    release holds, whatever its hold, and removing a publisher every build of it; a build already
    placed stays, revoked and still served: block its body.
  - **The tenant's own source arrives in the catalogue only.** `release add` and a tenant
    principal's publication on a channel's route land the build in the catalogue
    (`catalogue.arrival`) and place it by hand: the name's rule is `manual`, no longer one without a
    mode (removed in phase 4d: `release add` and the channel's route; `catalogue add` or the
    catalogue's route, then `release place`).
  - **A passthrough channel is one follow of its `duckdb-core` upstream** (a mirror, or a
    bundle-mode upstream): the upstream made in it is its follow; a second upstream, another follow,
    removing the follow or a rule naming another source are refused. Removing the upstream makes
    the channel serve nothing until a `duckdb-core` upstream is made in it again (`follow.clear`
    says so, as it does for every channel that followed a removed upstream or publisher).
  - **A release is public only if its build is**, unless the build's source is the tenant itself
    (its own source, its publishers). A mirror's build is as its upstream is now (private while the
    upstream is private or removed), the credential or bundle it came through a ceiling besides
    (`allow_public`); making a release private no longer makes its build private.

### Feeds, statements and attestation keys are removed (spec 0053, phase 3)

- **Migration `0063_remove_feeds`** drops the tables `feeds`, `feed_keys`, `feed_channels`,
  `feed_cursors`, `feed_refusals`, `feed_kept`, `statements`, `statement_counters` and
  `attestation_keys`, and deletes the documents feeds brought (their objects go with the
  collector's next pass). It strips the verb `feed` from every grant: a grant left with no verb is
  deleted, and so is one that became the same as an older grant. A feed run's lease goes. Every
  bundle upload not yet imported (uploading, queued, importing or failed) that names `feeds` is
  aborted, its `error` `feeds are removed (spec 0053): upload again`: feeds are gone, and one that
  names only `feeds` would import into every bundle-mode upstream. An aborted upload cannot be
  completed or imported again: upload the bundle again, without `feeds`.
  An attestation key's fingerprint stays registered, so the key never becomes a channel or client
  key. It **raises `min_reader` to 63**: stop every older replica first. An older replica runs
  feeds and offers statements against the dropped tables.
- **What changes.**
  - A document is the tenant's own or a publisher's, taken on its source's word: kista issues and
    verifies no signed statement, serves no feed and subscribes to none. A mirror of a kista brings
    no documents, and a bundle carries none.
  - A document is no longer offered (`feedable`); removing one removes its record (no tombstone).
- **Before the upgrade, list the attestation keys** with the old binary,
  `kista admin attestation-key list <tenant>` for each tenant: the new one no longer lists them.
  Retire them in their key sources after the upgrade.
- **Before the upgrade, remove from what you run:**
  - the configuration's `attachments.feed_interval`, `attachments.feed_answer_max`,
    `limits.ceilings.feeds`, `limits.ceilings.feed_keys`, `limits.ceilings.feed_kept` and
    `bootstrap.attestation_key`: refused as unknown keys, and kista does not start;
  - the verb `feed` in a bootstrap grant: refused, and kista does not start. Removing
    `bootstrap.attestation_key`, or `feed` from a grant, changes the section's digest: `kista serve`
    logs the change once, and `kista admin bootstrap` exits `1` until `-accept`
    ([bootstrap](../configuration.md#bootstrap));
  - the Azure template's and the Marketplace form's `attestationKey`, which are gone; a cloud key
    tagged `kista-purpose=attestation-signing` opens for no role;
  - `feeds` in `POST …/bundle-uploads`: refused as an unknown member (`400`);
  - `-feed` on `kista admin bundle plan`, `bundle import` and `bundle reset`: unknown flags.
- **After the upgrade, delete in the cloud** what an earlier recipe made for the attestation key: on
  Azure the Key Vault key `<prefix>-attestation` and its role assignment (an incremental redeploy of
  the template keeps both), on Google Cloud the development stack's key `ext-attestation`
  (`deploy/gcp/up.sh`) and its `kistaSigner` binding.
- **Gone** (`404`, or an unknown command): `GET`, `POST /api/v1/tenants/{t}/attestation-keys`,
  `GET …/attestation-keys/{id}`, `POST …/{id}/activate`, `/retire`; `POST …/tenants/{t}/feed`,
  `GET …/feed/documents/{id}`; `…/tenants/{t}/feeds` and below; `POST …/attachments/{id}/feedable`,
  `/unfeedable`; `kista admin feed`, `attestation-key`, `attachment feedable|unfeedable`. The verb
  `feed` is refused in a grant (`400`). Answers lose a document's `issuer`, `valid_until`,
  `expired`, `feedable`, `withdrawn`, `source_origin`, `key` and `audience`, an index row's
  `expired`, a plan's and a manifest's `feeds`, an export's `feeds`, and an import's `feeds` and
  `gaps`. The events `feed.*` and `attestation_key.*` are no longer written, and `attachment.change`
  and `attachment.remove` carry no `statement`; a `kind` filter naming them is `400`. Those already
  recorded stay until retention removes them.

### The distributor layer, licence managers, the expected holder and usage forwarding are removed (spec 0053, phase 2)

- **Migration `0062_remove_distributor_layer`** drops the tables `removed_distributor_publishers`,
  `distributor_weeks`, `distributor_weeks_done`, `usage_received` and `usage_forwards`, and the
  columns `tenants.holder_id`, `tenants.distributor_hold_seconds`, `publishers.distributor`,
  `publishers.license_keys` and `upstreams.usage`. It **raises `min_reader` to 62**: stop every
  older replica first. An older replica reads the dropped columns with every tenant, publisher and
  upstream, and writes the dropped tables: it would fail on each.
- **What changes.**
  - A distributor's publisher is an ordinary publisher: it publishes into the catalogue with
    `publish` on the name, as any publisher does, and its keys, hold and builds are the tenant
    administrators'. A tenant's minimum hold for distributors' publishers is gone: a publisher's
    own [hold](../upstreams.md#holds) and a channel's hold remain (a publisher's hold removed in
    phase 4d: a channel's delay is the one delay).
  - Every publisher's publication records its build's licence keys (the publisher holding
    `publish` on the name), and a malformed key block refuses every publication (`400`,
    `license_keys`). A publisher's keys count for its own entry only. A build an unmarked
    publisher published before the upgrade has no keys recorded: a licence signed with a key only
    it carries is refused (`kid_untrusted`) until the publisher publishes again.
  - The licence routes are the tenant administrators' and the server administrators'; no entry is
    read-only to a tenant administrator. No licence is refused for its holder (a bundle plan's
    `-license-holder` stays). A licence older (by `iat`) than the one its entry holds from the same
    issuer for the same holder is refused; licences in other entries are not compared.
  - No licence warnings: write answers carry no `warnings`, and `kista admin` prints no
    `kista admin: warning:` lines.
  - No usage is forwarded upstream or received from downstream: `/stats/usage` answers no
    `received` status. SDK usage reports are counted as before.
  - The catalogue's reads and purge are the tenant administrators'; a version is
    [withdrawn](../upstreams.md#take-backs) by a server administrator only, naming a live
    publisher (`publisher:<name>`). `GET /api/v1/tenants/{t}` is the tenant administrators' and the
    server administrators'.
- **Before the upgrade, remove from what you run:**
  - the configuration's `auth.server_license_admins`, `auth.server_distribution_admins`,
    `statistics.distributor_min_tenants`, `statistics.public_tenants` and
    `limits.ceilings.distributor_publishers`: refused as unknown keys, and kista does not start;
    the cloud recipes' `server_license_admins` and `server_distribution_admins` (Azure:
    `serverLicenseAdmins`, `serverDistributionAdmins`) are gone too;
  - `holder_id` in `POST /api/v1/tenants`, and `distributor` in `POST …/publishers`: refused as
    unknown members (`400`);
  - `-holder-id` on `kista admin tenant create`, and `-distributor` on `kista admin publisher add`:
    unknown flags.
- **Gone** (`404`, or an unknown command): `PUT`, `DELETE /api/v1/tenants/{t}/holder`;
  `GET`, `PUT …/tenants/{t}/distributor-hold`; `PUT …/publishers/{name}/distributor`; `POST`,
  `DELETE …/publishers/{name}/license-keys`; `GET`, `POST …/upstreams/{name}/usage`;
  `GET /api/v1/distributor-stats/downloads`; `POST <prefix>/-/usage`; `kista admin tenant holder`,
  `tenant distributor-hold`, `publisher distributor`, `publisher license-keys` and
  `upstream usage`. Answers lose `license_manager` and `distribution_admin` (`GET /api/v1/whoami`),
  `holder_id` (a tenant), `license_keys`, `distributor` and `effective_hold` (a publisher),
  `publisher_id` and `distributor` (a catalogue entry), `distributor` (a publication, an entry's
  metadata, a licence, a licence key's sources, a publisher's `whoami`), `usage` (an upstream) and
  `forwards_usage` (the credentials' lists). The problem types `distributors-entry`,
  `publisher-taken` and `not-computed` go. The events `tenant.holder`, `tenant.read`,
  `publisher.change`, `license.public_warning`, `usage.forward` and `usage.receive` are no longer
  written, `tenant.create` carries no `holder_id`, `publisher.add` no `distributor`, and
  `authz.refused` no `name`, `source`, `entry` or `operation`; those already recorded stay until
  retention removes them. A `kind` filter naming one of them, or the family `usage.*`, is `400`
  (not an event kind): a reader that leaves them out, such as `kind=!install,!tenant.read,!usage.*`,
  drops them from its list. Their actors recorded by licence managers and distribution admins show
  as `server` to the tenant's readers and to masked sinks, as a server administrator's do.
- **After the upgrade**, for each former distributor's publisher:
  - grant it `publish` on the names it publishes: without the grant it publishes none, and a
    channel's follow of it takes none (a follow takes the names its publisher holds `publish` on);
  - its publisher and its builds now count toward the tenant's `limits.publishers` and
    `limits.bytes`: raise them first where a tenant is near them. (Spec 0053 phase 5a-2 removes
    both: a publisher counts toward `limits.ceilings.publishers`, and a build placed nowhere toward
    its source's `catalogue.max_bytes`.)

### Reserved names and tenant shadows are removed (spec 0052)

- **Migration `0061_remove_reserved_names`** drops the tables `reserved_names`,
  `reserved_name_sources`, `reserved_version` and `shadows`, and the columns
  `upstream_entries.allow_reserved` and `tenants.shadows_backfilled`. It **raises `min_reader` to
  61**: stop every older replica first. An older replica reads `reserved_version` with every channel
  row and `shadows` for every passthrough snapshot, and writes `allow_reserved` with every
  upstream entry: it would fail on each.
- **What changes.**
  - No name is reserved. `publish` and `promote` on a tenant, a channel or an extension group
    reach every name in their scope, the names DuckDB's core and community repositories have
    among them. What holds a name in a channel is the channel's rule for it: a release from another
    source than the rule's is refused (`409`), whatever the caller's grants. A channel that must
    never take a name from a publisher gets a rule for it beforehand.
  - A follow takes any name of its source the channel has no rule for. That includes a name a lazy
    or pull-through upstream of the channel lists but has not fetched yet, which a publisher with
    `publish` takes too. `*` takes any name no other upstream of the channel lists when its fetch
    starts; a name listed after that is settled by the channel's rule. An alias is never taken. An
    entry `httpfs` on a `repository` upstream is an entry like any other, and `*` is accepted on a
    pull-through `duckdb-core` upstream.
  - A passthrough channel serves every name its upstreams brought, whatever the tenant's signed
    channels hold: a client names the repository it installs from.
  - A DuckDB version is registered with its name, kind and C APIs only.
- **Before the upgrade, remove from what you run:**
  - the configuration's `reserved.community_sync` block: it is refused as an unknown key, and
    kista does not start;
  - `core_extensions` and `core_extensions_commit` on the bootstrap's versions, and
    `allow_reserved` on its upstreams' entries: refused as unknown keys. Removing them changes
    the section's digest: `kista serve` logs the change once, and `kista admin bootstrap` exits
    `1` until `-accept` ([bootstrap](../configuration.md#bootstrap));
  - `core_extensions`, `core_extensions_commit` and `force` in `POST /api/v1/duckdb-versions`, and
    `allow_reserved` in an upstream's entries: refused as unknown members (`400`);
  - `-core-extensions` and `-force` on `kista admin version add`, and `-allow-reserved` on
    `kista admin upstream extension add`: unknown flags.
- **Gone** (`404`, or an unknown command): `GET`, `POST /api/v1/reserved-names` and
  `DELETE /api/v1/reserved-names/{name}`; `POST /api/v1/duckdb-versions/{v}/core-extensions`;
  `GET /api/v1/tenants/{t}/shadows` and `DELETE …/shadows/{name}`; `kista duckdb`,
  `kista admin reserved`, `kista admin shadow` and `kista admin version core-extensions`. A release
  row and the events `release.add`, `release.publish` and `release.promote` carry no `shadows`;
  the answer of a version's registration no `core_extensions_added`; `upstream.change` no
  `allow_reserved`. The events `reserved.add`, `reserved.sync`, `reserved.remove`, `shadow.add` and
  `shadow.remove` are no longer written; those already recorded stay until retention removes them.

### The index a channel serves (spec 0050 phase 2)

- **Migration `0060_info_version`** adds `channels.info_version` and the table
  `channel_info_names`: what moves a channel's [index](../index-files.md) without a release (an
  entry's metadata or icon) counts there and marks its name. It is additive and does not raise
  `min_reader`.
- **What changes.**
  - A signed channel answers four new kinds of path, `GET` and `HEAD`:
    `<prefix>/-/index.info.json`, `-/index/<name>.info.json`, `-/artifacts/<name>/<sha256>` and
    `<name>.info.json` beside a build's file. They were `404` (or `401`) before.
  - An entry's summary, links, licence text and icon are public for a name with a public build or
    a public revoked row, in the name's part.
  - New settings: [`info.root_age`, `info.root_cache`,
    `info.index_cache`](../configuration.md#info). A new event, `index.refused`.
  - A metadata write now locks, for its transaction, the rows of the tenant's signed channels of
    the package's type (it counts the change there).
  - An info names its build and lists nothing: documents are not served by the index yet.
  - The index answer of an extension (`GET …/channels/{c}/extensions/{name}`) gains `meta` and
    `icon`.
  - During a rolling upgrade an older replica answers the new paths as missing, and its writes
    mark no name: a replica at the new level shows such a change at the next release in the
    channel, or once it restarts.

### Client keys (spec 0049)

- **Migration `0057_client_keys`** creates `client_keys`: a tenant's
  client keys (spec 0053 phase 5b-4 replaced them with [one, the server's](../signing-keys.md#the-client-key)), each with its fingerprint in `key_fingerprints`. It
  raises `min_reader` to 57: stop every older replica first. An older replica that starts a tenant's
  deletion (`DELETE tenants/{t}`, `tenant delete`) would not list the tenant's client keys among the
  keys to retire, while a current replica's reaper deletes their rows. (The reaper itself runs only
  on a binary at the database's schema level, so it is not the reason.)
- **What changes.**
  - A third key purpose, `client-assertion`, beside `channel-signing` and `attestation-signing`
    (the latter removed again by spec 0053). A
    cloud key registered as a client key carries `kista-purpose=client-assertion`. The AWS recipe's
    task role allows the value (`deploy/aws-ecs/main.tf`): apply the recipe again before
    registering such a key. On Azure the identity needs the signer's role on the new key; on
    Google Cloud the recipe's grant on the key ring covers it.
  - A `kubesecret` source opens client keys as well as channel keys.
  - Three routes, `GET` and `POST tenants/{t}/client-keys` and `POST …/client-keys/{id}/retire`;
    `kista admin client-key add|list|retire`; `bootstrap.client_key`; the events `client_key.add`
    and `client_key.retire`; the console's **Client keys** card on the Upstreams screen.
  - `limits.ceilings.signing_keys` applies to a third set, a tenant's live client keys.
  - A tenant's deletion lists its client keys among the keys to retire (`kind: client`).
  - A tenant's credentials sign with a client key: the next entry.

### A tenant's credentials (spec 0049, part 2)

- **Migration `0058_tenant_credentials`** creates `tenant_credentials` and **raises `min_reader` to
  58**. The reason: a client key that a credential names is not retired, and the retire reads this
  table under the tenant's upstream lock. A replica at schema level 57 retires a client key without
  that read, and would leave a credential naming a key that signs nothing. (Fetching is not the
  reason: an older replica does not find `tenant:<name>` and fails closed.)
- **Migration `0059_upstream_credential_width`** widens `upstreams.credential` from 32 to 64
  characters (PostgreSQL and SQL Server; SQLite's text has no length) for `tenant:<name>`. It is
  additive and keeps `min_reader`.
- **PostgreSQL, replicas running through the migration.** Widening `upstreams.credential` changes
  the column's type, and a connection that prepared a read of `upstreams` before it answers its next
  such read with `cached plan must not change result type`: one failed request per connection,
  after which the statement is prepared again (seen once per connection in a test against
  PostgreSQL 17). It can only meet replicas that keep running while 0059 is applied, and `0057` and
  `0058` already require every older replica to be stopped first.
- **What changes.**
  - A tenant's credentials (spec 0053 phase 5b-4 made them [the server's rows](../upstreams.md#credential-rows)): six routes under
    `tenants/{t}/credentials` (with `POST …/{name}/check`), written by the tenant's administrators
    and read by its auditors; the events `credential.add`, `credential.change` and
    `credential.remove`. An upstream names one as `tenant:<name>`; the configured credentials keep
    their bare names and are unchanged.
  - Three file-only settings: `upstreams.tenant_credentials_public` (default `false`),
    `upstreams.tenant_token_max_size` (16 KiB) and `upstreams.tenant_token_max_life` (1 h); and a
    ceiling, `limits.ceilings.credentials` (20).
  - A client key's answer lists the credentials that name it, and its retire is `409` while one
    does.
  - A new route for server administrators, `GET /api/v1/tenant-credentials` (in pages, `?tenant=`),
    and a second table of `kista admin upstream credentials`: every tenant's credentials, with the
    upstreams that name each and their usage forwarding and licence relay.
  - A tenant at `limits.ceilings.signing_keys` live client keys is answered `400`, as every other
    ceiling is (it was `409`).
  - A tenant's administrator alone now starts a licence relay from, and usage forwarding to, any
    host egress allows, by adding a credential and an upstream. Where that is not wanted, enforce
    [`egress.hosts`](../upstreams.md#the-host-list).

### Entry metadata: links, licence text and settings (spec 0050 phase 1)

- **Migration `0056_entry_meta_links`** adds `entry_meta.docs`, `homepage`, `repository` and
  `license`, and widens `entry_meta.summary` to the largest `metadata.summary_max` (PostgreSQL and
  SQL Server; SQLite's text has no length). It is additive and does not raise `min_reader`: during
  a rolling upgrade an older replica's metadata write keeps the new members as they are instead of
  clearing them.
- **PostgreSQL, replicas running through the migration.** Widening `summary` changes the column's
  type, and a connection that prepared a read of `entry_meta` before it may answer its next such
  read with `cached plan must not change result type`: possibly one failed request per connection,
  after which the statement is prepared again. This is from PostgreSQL's and the driver's
  documented behaviour, not observed here. It can only meet replicas of a build at schema 44 to 55
  that keep running while 0056 is applied; restarting them after the migration avoids it.
- **What changes.**
  - An entry's metadata gains three links (`docs`, `homepage`, `repository`) and a licence text
    (`license`), written through the same route (`PUT …/meta`), `kista admin catalogue meta` and the
    console's **Edit…**, and answered by the catalogue's reads. See
    [The catalogue](../catalogue.md#give-an-entry-an-icon-and-a-summary).
  - **The route replaces the whole metadata**, so a client that sends the summary and the icon
    only now clears the links and the licence text: a client that edits one member reads the
    metadata and sends the others back.
  - The summary's length and the icon's bounds are [settings](../configuration.md#metadata)
    (`metadata.summary_max`, `icon_max_size`, `icon_min_side`, `icon_max_side`; `license_max` and
    `url_max` for the new members), with the former constants as defaults. The metadata answer
    carries them as `limits`.
  - The metadata route's body limit follows `metadata.icon_max_size`: about 405 KiB by default,
    where it was 384 KiB.
  - The event `catalogue.meta` gains `docs`, `homepage`, `repository` and `license`.

### Received reports (spec 0045)

- **Migration `0055_received_reports`** adds `feeds.via` (the relaying tenant's URL of a feed taken
  through a relay), `feeds.relay_stopped_at` (when a relayed answer last ended
  early) and `feed_refusals.issuer_id` with an index (a kept refusal replaces the earlier
  kept row of the same document; a row kept before has none and is replaced by none). It raises
  `min_reader` to 55: stop every older replica first. An older replica would run a `via` feed
  against its issuer's URL.
- **What changes.**
  - A sixth kind of document, `report`, with its media type `application/vnd.kista.report+json`;
    a feed that names no kinds takes it. The reader level rises, so such a feed takes again, by
    itself, the reports an older binary left waiting as an unknown kind.
  - **A feed whose `kinds` are set refuses `report` for good** (`kind`) until `report` is added to
    them (`feed set -kinds …,report`): its cursor moves past each report it refuses. Reports that
    arrived before the kind was added do not come back by themselves: reset the feed's cursors
    (remove the feed keeping its documents and add it again, or switch its `export` on; a
    bundle-mode feed: `bundle reset -feed`), and it reads its source's history again.
  - **The default offer changes** (`offer: upstreams`): a feed and a bundle's plan now name the
    bodies of the catalogue builds that came from outside (an upstream's, a distributor's
    publisher's), released or not, where they named the bodies released from upstreams. A source
    learns the hashes of builds that still wait for a decision.
  - **`export` hands documents on online too**: every holder of `feed` on a channel of the tenant
    may now ask for the documents of a source whose feed has `export` set, by naming the issuer.
    Review which feeds have it set and who holds `feed`.
  - **The document quota holds, it does not refuse**: a feed's document that does not fit holds its
    body's cursor and the run ends `failing` (`limits`), where it was refused for good.
  - In a vulnerabilities summary computed from now on, `info` and `none` are `informational`,
    outside `findings`, and a CycloneDX document counts its components and those marked checked.
    Summaries are computed once, at intake: documents held already keep theirs.
  - The console's policy gains `frame-src 'none'`. A host that embeds the console sets it in its own
    policy and allows kista's origin in `style-src` ([Console](../console.md#a-reports-page)).
  - A new setting, `attachments.feed_answer_max` (1 MiB by default).

### Forward compatibility (spec 0046)

- **Migration `0054_forward_compat`** adds four columns to `feed_cursors` (`waiting_from`,
  `waiting`, `waiting_why`, `reader_level`: what a feed passed over because this kista was too old
  to read it), drops the check on an attachment's kind (SQLite rebuilds the `attachments` table,
  keeping its rows and index): kinds are validated in the code only, so a later release that adds
  one needs no migration; and adds `attachments.narrowed`, set when a statement in a newer format
  says a held document is not for readers. It is additive: `min_reader` stays 53, and old and new replicas run side
  by side.
- **What changes.** From this release a kista reads what a newer peer sends by the rules of
  [Compatibility](../compatibility.md): members it does not know are ignored in statements, plans,
  manifests and batches; a statement it cannot read waits and is taken again after an upgrade (the
  count `waiting` in a feed's run, the feed's `waiting` in the API, a line in the console and
  `feed show`); a revocation in a state it does not know is a yank (`revocations_unknown`); a
  licence in a newer format keeps the stored one (`newer` in the relay's run); `-/names` and
  `-/revocations` answering an `api` above 1 fail the run; an SDK report's unknown `status` is
  counted under `other` instead of `400`; a bundle's source of an unknown package type is left out
  (`left_out` in the import's result) and a higher `format` is refused whole.
- **Stricter.** A statement whose field names are not `[a-z0-9_]{1,64}`, each once in its object,
  no longer verifies. kista never wrote such a statement.
- **Rolling upgrade.** A replica of the previous release ignores the new columns. While both run,
  the older one still holds a body on a statement with an unknown field and refuses an unknown kind
  for good, as before, and does not know a narrowed document's mark (an administrator could widen
  such a document through it): finish the rollout before relying on either.

### Version retention in channels (spec 0042)

- **Migration `0053_retention`** widens the releases' state to `retired` (SQLite rebuilds the
  `releases` table, keeping its rows, signatures and indexes; PostgreSQL and SQL Server replace the
  state's check), adds `retired_from` and `retired_at`, the rule's columns on tenants and channels
  (`retention_keep`, `retention_grace_seconds`, and a channel's `retention_checked_at`), and the
  table `retention_pins`. It raises `min_reader` to 53: stop every older replica first.
- **What changes.** Nothing by default: kista has no retention until a tenant administrator sets a
  default or a channel administrator a channel's own rule. New: the release state `retired` (served
  nowhere, the index's status `retired`, `?state=retired`, `restore`), `409 retired` for an insert
  into a retired release's slot and the cell outcome `retired`, the retention routes, the events
  `release.retire`, `release.restore`, `retention.set`, `retention.pin`, `retention.unpin`,
  `retention.line`, `retention.run` (and `release.purge`'s `reason`), the CLI's retention commands,
  the configuration's `retention.interval` (the pass, `24h` by default) and
  `limits.ceilings.retention_grace` (`2160h`), and the console's Retention tab.

### The channels' order (spec 0043)

- **Migration `0052_channel_next`** adds the table `channel_next` (a channel's next channel). It
  raises `min_reader` to 52: stop every older replica first (its tenant reaper does not know the
  table, which references channels).
- **What changes.** New: the routes `GET` and `PUT …/channel-order`, the event `channel.order`, `kista
  admin channel order`, the console's pipeline, and in a name's index (`GET
  …/channels/{c}/extensions/{name}`) the member `purged` for the name's administrators (what the
  channel purged of it). The order is for display only: nothing placed, promoted or served changes.

### The catalogue as the console's home, and decisions (spec 0041)

- **Migration `0051_decisions`** adds `channel_sources.told_version` (the version a rule's last
  `source.waiting` named) and the table `decisions`. It raises `min_reader` to 51: stop every older
  replica first (its tenant reaper does not know the table, which references channels).
- **What changes.** New: `held_until` in the catalogue's list, `waiting` and `waits_until` on a
  channel's rules, `builds` on the blocks' reads, the event `source.waiting` (the placement pass,
  once per version waiting under a manual rule), the decision routes and their `decision.set` and
  `decision.clear` events, and a channel's administrators reading their channel's events. A tenant
  administrator's console opens on the catalogue's matrix, with the decision queue under it. Nothing
  served changes.
- **After the upgrade.** The first look at each manual rule with a version waiting writes one
  `source.waiting`: a sink alerting on it sees a burst once.

### Configured ceilings (spec 0038, amended)

- No tenant ceiling is fixed in code any more (the bounds of one request or document still are): the ceilings (channels, upstreams, publishers, keys, issuers,
  grants, groups, feeds, blocks, attachments, an upstream's matrix, the longest hold, a publisher
  key's lifetime) are [`limits.ceilings`](../configuration.md#limitsceilings). A server that sets
  none keeps today's values. A ceiling lowered below a tenant's stored limit caps it. No migration.
- The upper bounds of the server's own settings are
  [`limits.ceilings`](../configuration.md#limitsceilings) too: `events_retention` (365 days),
  `events_retention_with_sinks` (90 days), `statistics_retention` (10 years),
  `admin_token_max_age` (24h) and `events_rows_per_tenant` (100,000,000). The floors outside
  `profile: dev` are settings beside what they bound:
  [`tenants.min_suspended_floor`](../configuration.md#tenants) and
  [`rotation.min_floor`](../configuration.md#rotation) (24 hours each). Leaving them out keeps
  today's behaviour.
- `auth.admin_token_max_age` must now be below `limits.ceilings.issuer_token_lifetime` (168h by
  default); the default 1h is. A floor below 24h or a max age above 24h logs a warning at every
  start. `server.start` digests two more sections, `rotation` and `limits`; a section new to the
  digests is not reported as changed.

### `*` on a mirror of a kista (spec 0039, PR 2)

- **Migration `0049_upstream_names`** adds the table `upstream_names`: the names a mirror's `*`
  took from its kista remote. It raises `min_reader` to 49: stop every older replica first (one
  would run a `*` mirror with no names).
- **What changes.** Nothing until an upstream takes `*`. New: the route `<prefix>/-/names`, `*` on a
  repository mirror whose remote is a kista (its runs read the remote's names after the revocation
  pass; a `names` problem when that fails), the upstream's `discovered`, `…/upstreams/{name}/names`
  and the CLI's `upstream names` ([`*` on a mirror of a kista](../upstreams.md#on-a-mirror-of-a-kista)).

### Revocations from a kista (spec 0039, PR 1)

- **Migration `0048_upstream_revocations`** adds `upstreams.remote_kista`, `revocations` (both
  false) and `revocations_etag`, and the tables `upstream_revocations` (a remote's revocations
  matched to an upstream's builds, `unlisted_at` once the remote stops listing one something was
  applied of), `upstream_blocks` (an upstream's blocks of bodies, indexed by tenant) and
  `upstream_yanks` (what an upstream yanked, with each release's prior state). It raises
  `min_reader` to 48: stop every older replica first.
- **What changes.** Nothing is applied until a tenant administrator switches an upstream on. New:
  the route `<prefix>/-/revocations`, every repository mirror's runs reading it first (a
  `revocations` problem when it fails; an older remote is simply not a kista), the upstream's
  `remote_kista` and `revocations`, `…/upstreams/{name}/revocations` and the CLI's
  `upstream revocations` and `upstream revocation lift`, the events `upstream.revocations`,
  `upstream.revocation` and `upstream.revocation.lift`, and the index's `withdrawn` rows. A plan
  accepts revocations (`accepts_revocations`), and a bundle carrying them is `kista-bundle/v2`; a
  plan written by an older site gets a `v1` bundle without them, so the gateway and the site upgrade
  in either order
  ([Revocations from a kista](../upstreams.md#revocations-from-a-kista)).

### Tenant limits (spec 0038)

- **Migration `0047_tenant_limits`** adds `tenants.limit_bytes`, `limit_channels`,
  `limit_upstreams` and `limit_publishers` (all `NULL`: the configuration's defaults), and
  `builds.body_len`, filled from `blobs`, with an index `ix_builds_tenant_body`. It raises
  `min_reader` to 47: stop every older replica first. A build an older replica still inserts during
  the rollout keeps no length until the collector (`gc`) or the next `kista serve` start fills it;
  it counts as `0` until then.
- **What changes.** A server that sets nothing keeps today's bounds, with two visible changes: a
  tenant holds at most 1,000 channels (a new ceiling), and the 101st upstream and the 201st publisher
  of a tenant are refused with `429 tenant-limit` where they got `400` (`400` again since spec 0053
  phase 5a-2, which removes the limits `bytes`, `upstreams` and `publishers`). New: the configuration's
  [`limits:`](../configuration.md#limits), `GET|PUT /api/v1/tenants/{t}/limits`, `limits` in
  `POST /api/v1/tenants` and the bootstrap's tenant, `kista admin tenant limits`, the event
  `tenant.limits`, the problem type `tenant-limit` and the metric `kista.tenant.limit.refusals`
  ([Limits](tenants-and-channels.md#limits)). On SQL Server, a source's icons are summed as `bigint`.

### The distributor in a tenant (spec 0037)

- **Migration `0046_distributor_holds`** drops `tenant_reserved_names` (spec 0030's names reserved
  in a tenant: they are lost) and adds `tenants.distributor_hold_seconds`, `NOT NULL DEFAULT 86400`.
  It raises `min_reader` to 46: stop every older replica first.
- **Tenant reservations are removed.** `GET|PUT|DELETE /api/v1/tenants/{t}/reserved-names[/{name}]`,
  `kista admin tenant-reserved`, the `reserved.tenant.add` and `reserved.tenant.remove` events and the
  console's "Names reserved for a distributor" card go. A tenant's own grants reach every name kista
  does not reserve server-wide and no upstream of the tenant lists; an upstream's `allow_reserved`
  concerns DuckDB's names only.
- **A narrower distribution admin.** It no longer creates ordinary publishers, writes or reads
  grants, or reads the tenant's own publishers (`404`); a name one of them holds answers
  `publisher-taken` (`409`). Grants and publishers a distribution admin made before stay, the
  tenant administrators' to manage. An existing publisher is never marked a distributor's any more,
  by anyone.
- **The minimum hold for distributors' publishers** is one day in every tenant from the upgrade on:
  a distributor's builds reach the tenant's channels a day after publication unless its
  administrators lower it (`kista admin tenant distributor-hold <tenant> 0`; spec 0053 removes the
  minimum again). Entries held
  already keep their hold; lowering the minimum releases none of them.

### A distributor's download statistics (spec 0036, phase 2)

- **Migration `0045_download_sources`** adds `source` to the keys of `download_counts` and
  `download_installers`, with an index `(source, day)`: in place on PostgreSQL and SQL Server, by
  rebuilding both tables on SQLite. Rows already there get the source `''`: they count for no
  distributor, and the tenant's statistics answer them as `unknown`. It adds `distributor_weeks` and
  `distributor_weeks_done`, the weekly snapshots. It raises `min_reader` to 45: stop every older
  replica first.
- **What changes.** A download counts under its release's source, and `install` events carry
  `source`; `GET …/stats/downloads` groups by `source`; `GET /api/v1/distributor-stats/downloads`
  answers a distributor's statistics (removed again by spec 0053) to distribution
  admins and server administrators, from the weekly snapshots the daily pass computes (its first
  pass computes the complete weeks the retention holds, at most 106). New settings:
  `statistics.distributor_min_tenants` (default 3, at least 2) and `statistics.public_tenants` (none
  by default), applied when a week is computed. A used distributor's publisher's distributor is no
  longer renamed (`409`). The route answers from the first computed week on (`400` before), and
  the week of the upgrade holds only the downloads counted after it (those before have no source).
- **Statistics' row limit.** Counts are now kept per source too, so a tenant's statistics query
  over a long range reaches the 100,000 stored rows it reads (`400`, narrow the range) sooner when a
  name has several sources.

### An entry's icon and summary (spec 0036, phase 1)

- **Migration `0044_entry_meta`** adds `entry_meta` (an entry's summary and icon, who set them, and
  the last signed write's mark) and `icon_claims` and `icon_tombstones`. It does not raise
  `min_reader`: an older replica ignores the tables, and the metadata routes answer `404` there.
- **What changes.** `PUT` and `GET …/catalogue/{source}/extensions/{ext}/meta` and `GET …/icon`
  ([An entry's icon and summary](../publishing.md#an-entrys-icon-and-summary)); the catalogue's reads
  answer `summary`, `icon` and `distributor`; the event `catalogue.meta`; the problem type `stale`;
  `kista admin catalogue meta`. A storage domain holds `icons/<sha256>` objects, which the collector
  marks and deletes as it does streams (`storage.gc` counts `icons`; `blob gc` prints `ICONS`). An
  icon counts toward its source's `catalogue.max_bytes`. The console's content security policy takes
  `blob:` images.

### Licences per catalogue entry (spec 0035, phase 1)

- **Before upgrading.** Licences of source `unknown` (imports whose key had no owner after migration
  0042, served nowhere already) are deleted by the migration: export them first, with the older
  binary, `kista admin license token <tenant> <name> -source unknown`, and import them again after
  the upgrade into the entry they belong to. A licence manager's client (Enterest's reconciler) must
  send `?source=` on every licence write before kista is upgraded: the older kista ignores it on an
  import, so the order is safe.
- **Migration `0043_license_entries`** raises `min_reader` to 43: stop every older replica first. In
  the three databases it:
  - keeps a relayed licence that is in its relaying upstream's entry (`upstream:<id>`) as it is;
  - deletes a relayed licence that is in **another relaying upstream's** own entry (a `repository`
    upstream with a credential, not in bundle mode, a paused one included): that upstream's relay,
    requested below, stores its own copy there and governs it, where an import would never be
    revoked by it;
  - turns a relayed licence that is in any other entry (a publisher's, a bundle-mode or
    credential-less upstream's: migration 0042 gave it its key's owner, or an administrator's
    `license owner` moved it there), or whose relaying upstream is gone, into an **import** in that
    same entry (`source` `import`, no upstream), its visibility kept: the channels
    serving it keep serving it, and it shows as imported from then on (its relay no longer governs
    it; remove it when the relay's own copy is back, or leave it to its grace). The relaying
    upstream's own entry gets its copy at its next relay run, requested below: until then that
    entry's channels serve no licence for the name;
  - moves a relayed licence of source `unknown` into its relaying upstream's entry, when that upstream
    exists and its entry holds no licence of the name (a source holds at most one licence of a name,
    so no two rows meet there); otherwise, and for every import of source `unknown`, it is deleted;
    other imports keep their source as their entry;
  - requests a relay run for every relaying upstream (a `repository` upstream with a credential, not
    in bundle mode; a paused one's runs once it is resumed);
  - renames `licenses.owner_source` to `entry_source`, still in the primary key;
  - drops `license_key_owners` and the index `ix_build_license_keys_kid`.
- **What changes.** A licence belongs to a catalogue entry, and every write names it: an import,
  `DELETE`, `…/public` and `…/private` require `?source=` (`-source`), `400` without it. An import
  verifies against that entry's live keys only; a relay stores into its own upstream's entry; a
  channel serves the licence of the entry it serves the name from. Key owners go: no first recorder,
  no `license owner`, no `PUT …/license-keys/{name}/{kid}/owner`, no `key_owner` refusal, no
  `license.key_owner` or `license.key_conflict` events. A licence answers `entry` instead of `owner`;
  `GET …/license-keys` answers per key the entries it is live for, each with its `builds` (no
  `owner`, no top-level `builds`), and takes `?source=`. A licence manager names only the entries of
  distributors' publishers (any other `?source=` answers `404`, recorded as `authz.refused`). A bundle's licence goes into every supplying, verifying
  bundle-mode upstream, counted per target. See [Licensing](../licensing.md#a-licences-entry).

### The console's catalogue and a channel's rules (spec 0033, phase C)

- No migration. The console gains a **Catalogue** section for tenant administrators, and a channel's
  **Sources** tab shows each rule's mode, the current and newest versions and the last outcome, with
  the channel's hold and follows beside it. Its **Switch…** is now **Change…**, which sets the mode
  too ([Administration console](../console.md#screens)).
- A mirror's cells keep the outcomes `other_source` and `shadowed`: a mirror still releases into
  its home channel, where they are decided.
- Small changes: a rule's `newest` skips revoked versions, as the placement pass does;
  `kista admin catalogue show` ends with an `ID` column (the build's, for `catalogue purge`); placing
  by hand takes `publisher-id:<id>` from a server administrator, as its catalogue names a
  distributor's publisher whose name another one had.

### Licences per source, and a key's owner (spec 0033, phase B part 2)

Key owners are removed by spec 0035 ([Licences per catalogue entry](#licences-per-catalogue-entry-spec-0035-phase-1),
above): an upgrade from a release before 0042 runs both migrations, and only 0043's result counts.
As 0042 recorded it:

- **Migration `0042_license_owners`** adds `license_key_owners` (each key's owner for a name in a
  tenant) and gives licences their source (`owner_source`, part of their primary key; SQLite
  rebuilds the table), and raises `min_reader` to 42: stop every older replica first.
- **What it records.** Each key's owner, as kista computed it then, by the database's clock; a key another source
  recorded first on a build still held gets none yet. Each stored licence gets its key's owner, or
  the source `unknown` where the key has none: kept, listed and removable (`?source=unknown`,
  `-source unknown`), served nowhere until imported again or relayed again by its upstream, or
  until its grace ends.
- **What changes.** A channel serves the licence of the source it serves the extension from. The
  relay stores a licence when its upstream owns the key, or when it is the very licence the key's
  owner holds (another upstream of the product, in another channel, stores it as its own at its next
  run); otherwise it refuses it with `key_owner`. Usage goes to the source a channel serves the
  extension from. An import is accepted as soon as the key's owner has the extension available in
  the catalogue, before any placement.
- **API and CLI.** A licence answers `owner` (its source); `source` stays how it arrived. The routes
  of one licence take `?source=` and answer `409` without it where the extension has licences of
  several sources; an import's `Location` names the source. `GET …/license-keys` answers each key's
  `owner`, and lists the keys of a source's newest available version too. New: `PUT
  …/license-keys/{name}/{kid}/owner` and `kista admin license owner`; `-source` on `license list|show|
  token|remove|public|private`; `license list` gains `OWNER`, `license keys` `OWNER`. Events:
  `license.key_owner`, `license.key_conflict`; `license.import`, `license.change` and
  `license.remove` gain `source`. The relay's refusals gain `key_owner`.

### Distributors' publishers and withdrawals (spec 0033, phase B part 1)

- **Migration `0041_distributors`** gives publishers a `distributor` (none for every existing one),
  builds a withdrawn marker (`withdrawn_at`, `withdrawn_reason`; none is withdrawn), a table of
  withdrawn versions (`withdrawn_versions`, empty) and a table remembering removed distributors'
  publishers; it raises `min_reader` to 41: stop every older replica first.
- Nothing changes until a distribution admin or a server administrator marks a publisher a
  distributor's (spec 0053 removes the mark again): such a publisher publishes into the
  catalogue only, without grants, and its keys and hold are the distributor's, no longer a tenant
  administrator's (`404`). A server administrator creates one marked (`POST …/publishers` with
  `distributor`, `publisher add … -distributor`); an existing publisher is marked only when a
  distribution admin created it and it is fresh (spec 0037: never; a distributor's publisher is
  created marked only).
- New routes: `PUT …/publishers/{name}/distributor` (and `distributor` in `POST …/publishers`), `POST …/catalogue/{source}/extensions/{ext}/versions/{v}/withdraw`
  ([withdrawals](../upstreams.md#take-backs)); the publisher hold route, the catalogue's read
  routes and its purge admit distribution admins (for distributors' publishers). New in answers: a
  publisher's `distributor`, a catalogue entry's `withdrawn` versions, a catalogue build's
  `withdrawn` state with `withdrawn_at` and `withdrawn_reason`, a release's `withdrawn`; the problem
  type `…/withdrawn` (`409`). Events: `catalogue.withdrawn`, `publisher.change` gains `distributor`
  and `before`, `publisher.add` gains `distributor` (the event catalogue's version stays 1). A source may be named `publisher-id:<id>`
  on the withdrawal and the distribution admins' reads. A problem's detail no longer starts with `store: `.
- `purge_held=true` on a key's removal is a distribution admin's too, for a distributor's
  publisher; purging a catalogue build now waits for the releases in flight into the tenant's
  channels (the tenant's upstream lock).

### Holds (spec 0033, phase A2)

- **Migration `0040_holds`** gives upstreams, publishers and channels a hold (`hold_seconds`, `0`
  for none) and builds when a held one becomes available, the publisher key that published it and
  when a purge kept it revoked, and raises `min_reader` to 40: stop every older replica first.
- Nothing is held until an administrator sets a hold ([Holds](../upstreams.md#holds)): every
  existing build is available, and every channel, publisher and upstream has none.
- A publisher with a hold is refused on a channel's publication route (`409`, problem type
  `…/held`) and publishes into the catalogue; a CI that publishes into a channel keeps working until
  its publisher is given a hold.
- New in answers: an upstream's and a publisher's `hold`, a catalogue entry's `held` and `revoked`
  versions, and a catalogue build's `state`, `available_at` and `revoked_at`; a mirror's cell may
  be `held`. `DELETE …/publishers/{name}/keys/{id}` takes `?purge_held=true` (answered `200` with
  what it purged and kept). Events: `catalogue.hold`, and new fields on `catalogue.arrival`,
  `catalogue.purge`, `release.place`, `publisher.key.remove` and `publisher.remove` (the event
  catalogue's version stays 1).
- A publication whose publisher or signing key is removed while its upload is in flight is refused
  (`401`), and a mirror's arrival from an upstream removed meanwhile fails its cell.

### Package types (spec 0034, phase 2)

- **Migration `0039_package_types`** gives every key that holds a name its
  [package type](../concepts.md#packages-and-package-types): channels, builds (their identity and
  slot), grants, extension groups' members, the server's and the tenants' reserved names, and
  licences get a `package_type` column, and their keys and indexes take it. Every existing row is
  `duckdb_extension`, the one type there is; a grant without an extension is `*` (every type), so it
  keeps meaning what it says. It raises `min_reader` to 39: stop every older replica first. On
  SQLite the tables whose keys change are rebuilt, with foreign keys off and checked before the
  commit.
- Nothing a DuckDB client or an existing API caller reads changes: `package_type` and `?type=`
  default to `duckdb_extension` and are left out of answers for it. A request that names a type the
  server does not know is `400`; the event catalogue (`GET /api/v1/event-kinds`) lists
  `package_type` among the fields of the events that may carry it.

### Package names in the schema (spec 0034, phase 1)

- **Migration `0038_package_names`** renames the schema to say package where the thing is general:
  `extension_groups`, `extension_group_members` and `extension_group_grants` become
  `package_groups`, `package_group_members` and `package_group_grants`; the name column of a
  group member and of a grant, `extension`, becomes `package`; `ext_version` becomes
  `package_version` in every table that has it. It raises `min_reader` to 38: stop every older
  replica first.
- Nothing else changes: every row keeps what it held, and the API, the CLI, events, bundles and
  configuration keep their names. Only a query that reads kista's database directly (a report, a
  dashboard) needs the new names.

### A channel follows a whole source (spec 0033, phase A1 part 4)

- **Migration `0037_follows`** adds the channels' follows and the names they skip, and raises
  `min_reader` to 37: stop every older replica first. Nothing is followed until an administrator
  says so.

### A version is immutable within its source in the whole tenant (spec 0033, phase A1 part 3)

- **Migration `0036_catalogue_slots`** gives builds their slot and makes a source's version unique
  in the tenant, and raises `min_reader` to 36: stop every older replica first.
- Two bodies of one version a source released in two channels before are both kept, the released
  one (else the oldest) holding the unique key and the others legacy duplicates; a new arrival of
  another body is refused. The tenant's own source keeps the rule per channel.
- `catalogue.max_entries` (20,000) and `catalogue.max_bytes` (100 GiB) bound each source's builds
  placed nowhere; released builds do not count. (`catalogue.max_entries` is removed since spec 0053
  phase 5a: `max_bytes` alone bounds them.)
- Builds landed by A1 part 2 (a mirror under a manual rule) are kept while their cell holds them;
  the first hourly sweep leaves the others to the collector.

### A channel's rules take from the catalogue (spec 0033, phase A1 part 2)

Every build stays in the tenant's catalogue, and a channel takes from it by its rule for each name,
`auto` or `manual` ([The catalogue and a channel's rules](../upstreams.md#the-catalogue-and-a-channels-rules)).

- **Migration `0035_rule_modes`** gives rules an optional mode and builds the visibility and
  provenance of their first release and a `landed` flag, and raises `min_reader` to 35: stop every
  older replica first.
- Every existing rule has no mode: channels serve what lands in them, as before, and nothing changes
  until an administrator gives a rule a mode (`channel source … -mode auto|manual`).
- A mirror whose name's rule is set `manual` fetches new versions into the catalogue only (cell
  outcome `landed`); place them with `release place`.

### A slot is its source's (spec 0033, phase A1 part 1)

Two sources may release the same version of a name in one channel; the channel serves the one whose
source it selected ([A name's source in a channel](../upstreams.md#a-names-source-in-a-channel)).

- **Migration `0034_build_sources`** gives each build its source and makes releases' slots and
  purged slots per source, and raises `min_reader` to 34: stop every older replica first. On SQLite
  it rebuilds the `builds`, `releases` and `purged_slots` tables, with foreign keys off on its
  connection and checked before it commits.
- A build whose releases named two sources (the same body released by one source and then by
  another) becomes one build per source, each with the licence-key records its source made.
- A licence key counts as live, and an upstream's licences and usage are relayed and forwarded,
  only through releases a channel serves: of the source the channel selected for the name.
- A slot purged before the upgrade stays taken for every source; one purged after it, for its own.
- Publishing a body another source released in the channel now makes a release of the publisher's
  own (`201`) where it took the existing one (`200`).

### A name's source in a channel (spec 0031)

A channel serves each extension name from one source, which its administrator selects
([A name's source in a channel](../upstreams.md#a-names-source-in-a-channel)).

- **Migration `0032_channel_sources`** records each release's source and each channel's selections,
  and raises `min_reader` to 32: stop every older replica first.
- Each release gets the source it came from: the upstream whose cell holds its body (else one of
  its channel's upstreams listing the name; a removed upstream's otherwise), the publisher whose
  key published it, the source of the release a promotion copied, or the tenant.
- Each channel selects, for each name with a release that is not yanked, the source of the release
  it served: a replacement before a mirror (the old rule), the newest current one first. A channel
  that held releases of one name from several non-mirror sources (an administrator's `release add`
  and a publisher's CI, say) serves only the newest's from now on: check `kista admin channel
  source <tenant>/<channel>` after the upgrade, and switch where needed.
- From now on, a publication under a name a mirror holds is refused (`409`) until the channel's
  administrator switches the source, where before it replaced the mirror.

### Reserved names as data, and a distributor's names in a tenant (spec 0030)

- **Migration `0030_reserved_names`** makes DuckDB's names the server's data (`kista admin
  reserved`), seeded with the lists kista compiled in until now; a new DuckDB version is added with
  its core names (`version add -core-extensions`). It raises `min_reader` to 30.
- **Migration `0031_tenant_reserved_names`** adds names reserved in a tenant and raises `min_reader`
  to 31 (migration `0046` drops them again, spec 0037).

### An expected holder per tenant (spec 0028)

A server administrator may set the holder a tenant's licences must name (spec 0053 removes the
expected holder again).

- **Migration `0029_tenant_holder`** adds the nullable column `tenants.holder_id` and raises
  `min_reader` to 29: stop every older replica first, since one would store licences without the
  check.
- Nothing changes until a holder is set: every tenant starts with none.

## Upgrading to v0.1.0 (schema 28)

### Publishers sign their requests (spec 0023)

A publisher authenticates by requests signed with one of its developers' SSH keys. GitHub trusted
publishing and API keys are removed. See [Publisher keys](../publishing.md#publisher-keys).

- **Migration `0028_publisher_keys`** drops the tables `publisher_github` and `api_keys`, adds
  `publisher_keys` and two release columns, and raises `min_reader` to 28: stop every older replica
  first. Publishers and their grants stay.
- **Each publisher needs a key** (`kista admin publisher key add`) before it publishes again. A
  `kista_…` API key is an invalid token on the API (`401`); on the DuckDB routes it is taken as no
  token, so public installs keep working.
- **`publish.providers` is refused** at start: remove it from the configuration.

### Licence keys in the builds (spec 0021)

Licences no longer verify against `licenses.keys`. They verify against the keys an extension's live
builds declare in their key blocks, recorded when a trusted source brought the build: a publisher a
server administrator marked, or a `repository` upstream. See
[Licensing](../licensing.md#the-keys-a-licence-verifies-against).

- **Migration `0027_license_keys`** adds the table `build_license_keys` and the column
  `publishers.license_keys`, and raises `min_reader` to 27: stop every older replica first.
- **`licenses.keys` is refused** at start, an unknown key: remove it.
  The routes it fed are gone: `GET /api/v1/licenses/keys` and `kista admin license keys` without
  a tenant. `kista admin license verify` now needs `-key`.
- **Existing builds carry no keys.** Builds published or mirrored before this release have none
  recorded, and builds made with an earlier SDK have no key block. A stored licence is accepted and
  served again only once its extension is rebuilt with this SDK and published by a marked publisher
  or mirrored again. No issuer publishes keys yet, so this concerns test deployments only.
- **Licensing is on by default.** A deployment that ran without keys, so with licensing off, now has
  the licence routes and relays licences from its credentialed upstreams. `licenses.enabled: false`
  keeps it off.
- **A leaked key** is taken out with `licenses.refuse_keys`.

### Files kista reads

Every file the configuration names now follows one rule
([Files kista reads](../security.md#files-kista-reads)). Check the files before the upgrade: a
file that breaks its rule stops `kista serve` at start, or fails the read that needs it, with an
error naming the file and the rule.

**Files that had no check before** and now have one:

- secrets: `store.login.password_file`, the listener `tls.key_file`, the OTLP `headers_file`, and
  the upstream credential `client_secret_file` and `key_file`;
- tokens: the upstream credential `token_file` and `assertion_file`;
- public files: `egress.ca_file`, the Vault `ca_file`, the S3 `ca_file` and the listener
  `tls.cert_file`.

**What may now be refused:**

- **Owners of public files and tokens.** A public file or a token must be owned by root or by
  the user kista runs as. A CA bundle on the host owned by another user is refused; so is a token
  file written by another user.
- **Readable directories.** A secret or a token is opened inside its directory, which kista must
  be able to read (the `r` bit, not only `x`). `/etc/ssl/private` at `0710 root:ssl-cert` is not
  readable, for example.
- **Links.** A secret's or a token's link must be relative and stay inside the file's directory;
  an absolute link is refused even when it points inside. certbot's `live/privkey.pem` leaves its
  directory: point `tls.key_file` at the real file or a copy.
- **Hard links.** A secret or a token must have exactly one.
- **Sizes.** An S3 or Azure Blob key file over 4 KiB used to be cut at 4 KiB; it is now refused.
  A Vault token file over 64 KiB likewise.

**What is now accepted:**

- A Vault `kubernetes` or `jwt` token file no longer needs mode `0600` or narrower: like every
  token, any read bits on a file owned by root or kista's user.
- The AWS static key files (`identity.access_key_file`, `identity.secret_key_file`) may be
  relative links inside their directory; any link used to be refused.
- Secrets may be root-owned with kista's group and mode `0440` or narrower: a Kubernetes Secret
  volume under `fsGroup`.

## Downgrading

A binary runs against a newer database only while the database's `min_reader` is at most the
binary's schema level. Migrations have no down steps. To go back past a migration that raised
`min_reader`, restore the database backup taken before the upgrade
([Backup and restore](backup-restore.md)), with the consequences described there.

## Checklist

- Read the release's migrations: which ones raise `min_reader`.
- Back up the database.
- Check the files the configuration names against
  [Files kista reads](../security.md#files-kista-reads) (what changed: [above](#files-kista-reads)).
- Decide who migrates (`auto` on the first replica, or a `kista admin migrate` job).
- Run `kista admin check` with the new binary afterwards: `schema ok`.
- Watch `/readyz` on every replica, and the server events
  (`kista admin events list -server`).
- After the rollout, set or keep `gc.interval` as described above.
