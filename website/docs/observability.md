---
title: Observability
---

# Observability

kista reports what happens in four ways:

- **events**: an audit record of every change, refusal and authenticated download, kept 30 days in
  the database and delivered to the organisation's log pipeline through **sinks**;
- **download statistics**: daily counts per extension, version, platform, DuckDB version and
  channel, kept for years;
- **OpenTelemetry metrics**, exported from the standard `OTEL_*` environment;
- **process logs** (JSON on stdout) and **health endpoints**.

kista is not a log store: long-term retention, search and tamper evidence belong to the pipeline
that receives the events. The design is in
[spec 0010](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0010-audit/spec.md).

## Events

Each event has these fields:

| Field | Meaning |
| --- | --- |
| `id` | a UUIDv7 |
| `tenant_id` | the tenant; server-level events use `00000000-0000-0000-0000-000000000000` (in sinks; the API reads one tenant's events and leaves it out) |
| `at` | when it happened (UTC) |
| `kind`, `v` | the kind from the catalogue below, and the catalogue's version (1) |
| `outcome` | `ok`, `refused` (a `401`, or a `404` that stands for forbidden) or `failed` (a `5xx`, a storage pass that failed or found damage, a failing sink) |
| `actor` | who: `principal:<tenant>/<issuer id>\|<sub>`, `server:<issuer>\|<sub>`, `os:<uid>:<user>` (the CLI), `publisher:<tenant>` (any of the tenant's publisher keys: the event's `key` and `fingerprint` name the key where a key acted), `system:<what>`, `anonymous`. `<sub>` is the token's bare `sub`; `client:<id>` for a token without one, and `sub:<sub>` only when the `sub` itself begins with `client:` or `sub:` |
| `actor_name` | a token's `name`, `preferred_username` or `email` claim, for display |
| `subject` | the resource as a path, such as `channel:prod/ext:acl/release:<id>` |
| `data` | the kind's fields only, at most 16 KiB (a larger one is cut and marked `"truncated": true`) |
| `client` | the client address after `serve.trusted_proxies`, reduced by `events.client_addresses` |
| `request` | the request id, logged with the request as `request_id` |

Changes write their event in the same database transaction as the change, so a change and its event
commit or roll back together. The catalogue is the server's, so what a tenant's own source does
there is also a server event (spec 0053 phase 5b-1): its `catalogue.arrival`, `catalogue.meta` and
`catalogue.purge`, and every `catalogue.withdrawn` and `catalogue.lift`, are written in the tenant
and at the server. An upstream is the server's (spec 0053 phase 5b-6): its events (`upstream.*`, a
run's `catalogue.arrival` and `upstream.rejected`), a bundle's (`bundle.*`) and the licence relay's
`license.sync` are server events only; what they bring reaches a tenant as its channels' own events
(`release.place`, `source.set`, `follow.unfit`). Refusals, authentication failures, failures and install events go
through an asynchronous writer and can be lost in a crash.

An event's `source` names a source by the form that reaches it ([a source's forms](api.md#a-sources-forms)):
a live upstream `upstream:<name>`, a removed one `upstream-id:<id>`, a tenant's source
`tenant:<name>`, a deleted tenant's too; never the stored form, nor the form a caller typed (a
follow, a rule, a placement or a decision naming a live upstream by `upstream-id:<id>` is told as
`upstream:<name>`). The label is written when the event is: a source removed later is not
relabelled in the events written before (a refusal's event names the source as the request did).
Only the `install` event, labelled from the channel's snapshot, omits `source` when it has no label
(none is stored without one).

Events never carry tokens, signed requests, signer references, credentials or private key
material. A failure carries an error class, never an error's text: for `storage.gc` and
`storage.verify`, `error` is `lease`, `implausible`, `domain`, `interrupted` or `error`, and the text
is in the server's log or the command's stderr. Validation errors and stale `If-Match` (`400`, `409`, `412`, `428`) are not events:
nothing happened.

To a tenant's readers, and to sinks unless `unmasked: true`, an actor on a tenant's event shows as
recorded only when it is a principal's, a publisher key's (`publisher:<tenant>`), kista's own
(`system:`) or `anonymous`; any
other (a server administrator's, the CLI's) shows as `server`, without name or address.

### Event kinds

The catalogue is served at `GET /api/v1/event-kinds` with each kind's subject form and fields. These
are all the kinds in `internal/audit`:

| Group | Kind | Subject | Data fields |
| --- | --- | --- | --- |
| Tenants and server | `tenant.create` | `tenant:<name>` | `name`, `display_name`; a single-tenant server's tenant made on a fresh store has the actor `system:bootstrap` |
| | `tenant.limits` | `tenant:<name>` | for the limit changed (`channels`): `old` and `new` (the stored value: a number, `unlimited` or `default`) and `limit` (the value in force); a tenant created with a limit has it in the server's events, beside `tenant.create` (spec 0038) |
| | `tenant.suspend`, `tenant.resume` | `tenant:<name>` | none |
| | `tenant.delete` | `tenant:<name>` | `channels` (a count), `suspended_at`, `keys` (the fingerprints), `min_suspended` (the minimum applied, as the configuration writes it: `168h`) |
| | `tenant.purge` | `tenant:<name>` | `rows`, `passes`, `late`, `error` |
| | `version.add` | `version:<name>` | `version`, `kind`, `c_apis` |
| | `version.c_apis` | `version:<name>` | `version`, `c_api` |
| | `server.start` | `server` | `version`, `schema`, `digests`, `changed`, `client_key` (the server's client key's fingerprint, when the start opened it) |
| | `signer.source.weak` | `source:<name>` | `source`, `kind`, `protection` |
| Channels and keys | `channel.create` | `channel:<channel>` | `name`, `kind` |
| | `channel.versions` | `channel:<channel>` | `added`, `removed` |
| | `channel.order` | `tenant:<name>` | `before`, `after` (the edges, `[{"channel", "next"}]`), `package_type` (omitted for the default): [the channels' order](administration/tenants-and-channels.md#the-channels-order) changed (spec 0043; a `PUT` that changes nothing writes none) |
| | `key.add` | `channel:<channel>/key:<id>` | `key`, `fingerprint`, `scheme`, `state`, `protection` |
| | `key.activate`, `key.retire` | `channel:<channel>/key:<id>` | `key`, `fingerprint`, `from`, `forced` |
| | `key.resign` | `channel:<channel>/key:<id>` | `key`, `fingerprint`, `signatures` |
| Identity | `issuer.add` | `issuer:<name>` | `name`, `url`, `algorithms` |
| | `issuer.remove` | `issuer:<name>` | `name`, `url` |
| | `issuer.console.set`, `issuer.console.remove` | `issuer:<name>` | `issuer`, `client_id`, `audience` |
| | `audience.add`, `audience.remove` | `tenant:<name>` | `audience` |
| | `grant.add`, `grant.remove` | `grant:<id>` | `principal`, `verbs`, `channel`, `extension`, `extension_group` |
| | `extension_group.add` | `extension-group:<name>` | `name`, `description` |
| | `extension_group.remove` | `extension-group:<name>` | `name`, `description`, `members` |
| | `extension_group.change` | `extension-group:<name>` | `description` |
| | `extension_group.members` | `extension-group:<name>` | `added`, `removed` |
| | `publisher.key.add` | `tenant:<name>` | `key`, `fingerprint`, `type`, `title`, `expires_at`: one of the tenant's publisher keys registered (a public SSH key, spec 0023) |
| | `publisher.key.remove` | `tenant:<name>` | `key`, `fingerprint`, `type`, `title`; with `take_back_since` (spec 0053 phase 5b-1), the time and `taken_back` (how many versions it took back, each a `catalogue.withdrawn`) |
| Licences | `license.refused` | `license:<name>` | `name`, `license`, `issuer`, `rule` (`older`), `source` (the entry named), `count`: an import refused as older than a licence the tenant holds (spec 0037), rate-limited as a refusal |
| | `license.import` | `license:<name>` | `name`, `license`, `issuer`, `holder`, `plan`, `expires_at`, `replaced`, `source` (the licence's catalogue entry, by its source, spec 0035) |
| | `license.change` | `license:<name>` | `name`, `license`, `visibility`, `source` |
| | `license.remove` | `license:<name>` | `name`, `license`, `reason` (`admin`, `revoked`, `expired`), `source`. A [server row](licensing.md#server-rows)'s changes and removals (spec 0053: the relay's revocation, the expiry pass, a server administrator's) are server events and events in every tenant whose channels serve the entry, `source` the entry named `upstream:<name>`, a removed upstream's `upstream-id:<id>` (spec 0053 phase 5b-5); a tenant's own row's are its tenant's alone. An upstream's removal removes no licence |
| | `license.sync` | `upstream:<name>` | `upstream`, `counts`, `error`, `refused` (the system's relay run into its upstream's own entry; a server event) |
| Releases | `catalogue.arrival` | `ext:<name>` | `build`, `name`, `version`, `platform`, `slot`, `body_hash`, `source`, `visibility`, `provenance` (the build's [provenance](#provenance): a publisher key's publication `{"actor": "publisher:<tenant>", "provider": "key", "credentials": ["key:<fingerprint>"]}`, a principal's `{"actor": …}`, none for `catalogue add`), `key` and `fingerprint` (a publisher key's publication: the key's id and fingerprint): a build of the tenant's own source, published into the catalogue or added by hand (`catalogue add`; spec 0033; spec 0053: the channels taking the tenant's source place it at once, each a `release.place` of actor `system:placement`); an upstream's build (spec 0053 phase 4b: its runs, lazy and pull-through fetches and bundle imports fill the catalogue) carries `upstream`, `url`, `upstream_key` (the fingerprint of the upstream key that verified the file), `bundle` (an import's manifest) and `trigger` (`run`; `sync`, a bundle export's `-sync` too; or `ask`: a caller's miss, pull-through or a lazy mirror's first request; none on a bundle import) instead of `provenance`, its placements being `release.place` events |
| | `catalogue.purge` | `ext:<name>` | `build`, `source`, `name`, `version`, `platform`, `slot`, `body_hash`, `releases` (the dead releases a server administrator's purge of a taken-back build dropped first, each a `release.purge` in its channel's tenant): a build's body purged, its row kept as a tombstone (spec 0053 phase 5b-1) |
| | `catalogue.hold` | `channel:<channel>` | `channel`, `hold`, `before`: a channel's hold, its delay, set (spec 0033; spec 0053 phase 4d: a source has no hold) |
| | `catalogue.withdrawn` | `ext:<name>` | `source`, `name`, `version`, `package_type`, `reason`, `by` (who took it back), `channels` (how many channels it bumped: in the source's tenant, its own channels; at the server, every tenant's; spec 0053 phase 5b-5), `builds`, `rows`: a version [taken back](upstreams.md#take-backs), served and placed nowhere (spec 0053 phase 5b-1); `already: true` when it was taken back already and the take-back replaced its reason or who took it back. Written in the source's tenant (`by` as the tenant reads actors: a server administrator's or the CLI's is `server`) and at the server (`by` as written); every other tenant whose channels hold its builds gets one without `by`, of actor `system:take-back`, its own builds and channels, at least once (after a crash the placement pass writes those left, so a tenant may get one twice), and again for a new reason, at most once in 10 seconds |
| | `catalogue.lift` | `ext:<name>` | `source`, `name`, `version`, `package_type`, `by`, `channels` (counted as a take-back's), `builds`, `rows`: a take-back lifted by a server administrator, told as a take-back is (`by` masked in the source's tenant) |
| | `catalogue.meta` | `ext:<name>` | `source`, `name`, `summary` (the new text, `""` when cleared), `icon` and `icon_before` (the icons' hashes, `""` for none), `docs`, `homepage`, `repository`, `license` (the new values, `""` for none; spec 0050; a link over 400 bytes is cut in the event and ends in `…`: the entry holds it whole), `key` and `fingerprint` (a publisher key's write: the key's id and fingerprint), `package_type`: an entry's [metadata](catalogue.md#give-an-entry-an-icon-and-a-summary) written; the same metadata again writes none (spec 0036). A write refused as `stale`, or failed after its icon was uploaded, is the same kind with the outcome `refused` or `failed`, a `reason` and a `count` (the refusals coalesced) |
| | `follow.set`, `follow.clear` | `channel:<channel>` | `source`: a channel follows a whole source, or no longer does (spec 0033); `follow.set`'s `mode` (`auto` or `manual`) and, for a follow whose mode changed, `before` (spec 0053); `follow.clear`'s `reason` when its source was removed (a passthrough channel then serves nothing, spec 0053), or "its tenant was deleted" in each other tenant that followed a tenant whose deletion started (spec 0053 phase 5b-5) |
| | `follow.unfit`, `follow.fit` | `channel:<channel>` | `source`; `follow.unfit`'s `reason`: a server administrator's change left the upstream a passthrough channel follows unfit for it (private, lazy), so the channel serves nothing and takes nothing; `follow.fit` when it fits again: the channel serves it, and the placement pass places what arrived meanwhile. Told in the channel's tenant, once per change (spec 0053 phase 5b-6) |
| | `follow.skip` | `channel:<channel>/ext:<name>` | `source`, `name`, `reason`, `winner` (the source whose rule or follow wins the name), `package_type` when not the default: a name a follow loses to another rule, told once per new build of it from the follow's source (spec 0053; phase 4d: the event alone, no longer listed on the follow), actor `system:placement` |
| | `release.place` | `channel:<channel>/ext:<name>` | `releases`, `name`, `version`, `source`, `placed` (`hand`, or the rule's mode `auto` or `manual`: the placement pass, actor `system:placement`) (spec 0033): every release a channel gets, since spec 0053 phase 4d removed `release.add`, `release.publish` and `release.promote` |
| | `source.waiting` | `channel:<channel>/ext:<name>` | `source`, `version`, `current` (the newest version the channel holds from the source), `mode` (`manual`, or `follow` once the channel no longer follows the source), `package_type` (omitted for the default): a version waiting under a manual rule, told once per version by the placement pass (actor `system:placement`; spec 0041). kista delivers it to no one itself: alert on it through a sink |
| | `index.refused` | `index:<channel>/ext:<name>` (a name's part) or `index:<channel>` (the root) | `file` (its path under the channel's prefix), `reason`: a file of the channel's [index](index-files.md) that is not served, because what its writer never leaves out (a part's revoked rows, a root's names) does not fit the format's 4 MiB; the root then says `partial` and lists the name no more. Told once per file and reason by each replica (actor `system:index`), and again after the file was served; read by the tenant's administrators and auditors. kista delivers it to no one itself: alert on it through a sink (spec 0050) |
| | `decision.set`, `decision.clear` | `channel:<channel>/ext:<name>` (a channel's decision) or `ext:<name>` (the tenant's) | `id`, `kind` (`skip`, `dismiss`), `source`, `version` (a skip's) or `situation` (a dismissal's), `package_type` (omitted for the default); `decision.set` with `before` when it replaced one: an administrator's [decision](catalogue.md#know-what-waits) on the console's queue written or removed (spec 0041) |
| | `release.yank`, `release.deprecate`, `release.activate`, `release.current`, `release.public`, `release.private`, `release.restore` | the release | `release`, `name`, `version`, `platform`; `release.restore`: a retired release back to its state before (spec 0042) |
| | `release.purge` | the release | `release`, `name`, `version`, `platform`, `slot`, `body_hash`, `reason` (`retention`: the retention pass's, actor `system:release-retention`; none for an administrator's), `pins_removed` (the ids of the pins the purge removed, when any: a pinned line's last release, spec 0042) |
| | `release.retire` | `channel:<channel>/ext:<name>` | `version`, `releases` (the ids), `lines` (the DuckDB versions), `by` (`retention`: the pass, actor `system:release-retention`; `line`: an administrator's line act): a version's releases retired in a channel, one event per (name, version) (spec 0042) |
| | `retention.set` | `tenant:<name>` or `channel:<channel>` | `before`, `after` (the rule as stored: `keep`, `grace`, each only when set), `in_force` (a channel's: each field's value and where it comes from): a retention rule changed (spec 0042) |
| | `retention.pin`, `retention.unpin` | `channel:<channel>/ext:<name>` | `id`, `version`, `duckdb_version` (`""`: every line), `reason` |
| | `retention.line` | `channel:<channel>` | `duckdb_version`, `name` (when given), `retired` (releases), `kept` (another line keeps), `withdrawn` (skipped), `pins_removed`: a line retired |
| | `retention.run` | `channel:<channel>` | `retired`, `purged`, `failed`: a retention pass that changed something in a channel, or failed (actor `system:release-retention`) |
| | `block.add` | `block:<body hash>` | `body_hash`, `reason` |
| | `block.remove` | `block:<body hash>` | `body_hash` |
| Upstreams (server events) | `upstream.add` | `upstream:<name>` | `name`, `kind`, `prefix`, `mode`, `fetch`, `visibility`, `keys`, `platforms`, `extensions`, `credential`, `duckdb_versions` (its own matrix, spec 0053 phase 4b); no `channel` (spec 0053 phase 4d: an upstream is made in no channel; a channel's follow of it is `follow.set`) |
| | `upstream.remove` | `upstream:<name>` | `name`, `id` (which names its source from then on, `upstream-id:<id>`; each follower's `follow.clear` names it so) |
| | `upstream.change` | `upstream:<name>` | `name`, `change`, `value`, `versions`, `eager`, `visibility`, `state` |
| | `upstream.rejected` | `upstream:<name>` | `upstream`, `duckdb_version`, `platform`, `name`, `outcome` |
| | `upstream.run` | `upstream:<name>` | `upstream`, `dry_run`, `counts`, `error` (a class: `paused`, `egress-host`, `keys`, `credential`, `failed`, `interrupted`, `error`), `bundle` (an import's manifest) |
| | `bundle.import` | `import:<id>` | `import`, `manifest`, `created_at`, `exporter`, `bundle_key`, `input_sha256`, `dry_run`, `state`, `targets` (counts per upstream), `licenses` (when the bundle carried licences: `counts` received, stored, replaced, unchanged, refused; `refused`, the first 20 with `name`, `id`, `rule`, `reason`; `error`) |
| | `bundle.upload`, `bundle.upload_complete`, `bundle.upload_abort`, `bundle.upload_fail`, `bundle.upload_expire` | `upload:<id>` | `upload`; created: `size`, `sha256`, `chunk_size`, `dry_run`, `upstreams`; complete: `retry`; fail (the system's): `import`, `error` (a class: `sha256`, `storage`, `interrupted`, `busy`, `bundle key not pinned`, `refused`, `not found`, `malformed`, `failed`); expire (the collector's): `state` (the one it left) |
| | `bundle.reset` | `upstream:<name>` | `upstream`, `manifest`, `created_at` (the mark it cleared) |
| | `bundle.export` | `manifest:<id>` | `plan` (its SHA-256), `manifest`, `manifest_sha256`, `bundle_key` (none when unsigned), `counts` (per outcome, `licenses` carried, and `failed_sources`) |
| | `bootstrap.apply`, `bootstrap.accept`, `bootstrap.rearm` | `tenant:<name>`, or `server` for a section without a tenant (the server's) | `tenant`, `digest`; apply: `source` (the configuration's file, `env:NAME`, or empty), `version`, `host`, `created` (what was made, by kind; last, so a long list is cut first); accept: `previous`. `serve`'s apply has the actor `system:bootstrap`, and so do the events of the objects it makes |
| | `source.set` | `channel:<channel>/ext:<name>` | `name`, `source`, `before` (`""`: none; a removed source's form, `upstream-id:<id>` or `tenant:<name>`, when a follow or a placement by hand replaced a removed source's rule), `mode` (the rule's after an administrator's switch, spec 0033; `follow` when a follow took the name, actor `system:placement`; `manual` for a placement by hand writing the name's rule with its release, spec 0053); sources as `tenant:<tenant>`, `upstream:<name>` (spec 0031) |
| | `source.clear` | `channel:<channel>/ext:<name>` | `name`, `before` |
| | `release.source` | `channel:<channel>/ext:<name>/release:<id>` | `release`, `name`, `before`, `source`: written before slots had a source (spec 0033): the name's source brought a body the slot held from another source, and took its release |
| Attachments and keys | `attachment.add` | `ext:<name>/attachment:<id>` | `source` (the entry's, by its form), `body_hash`, `kind`, `written_by` (`source` or `server`), `size`, `package_type` (another type's), and `key` and `fingerprint` (a publisher key's attachment: the key's id and fingerprint). A tenant's own act is told in the tenant only; the server's (a server administrator's or the OS's) at the server and in the source's tenant (spec 0053 phase 5b-2) |
| | `attachment.change` | `ext:<name>/attachment:<id>` | `source`, `body_hash`, `kind`, `written_by`, `package_type`, `change` |
| | `attachment.remove` | `ext:<name>/attachment:<id>` | `source`, `body_hash`, `kind`, `written_by`, `size`, `package_type`; the collector's removal of a server's document (its body's last build gone) at the server, actor `system:gc` |
| | `documents.set`, `documents.clear` | `ext:<name>` | `source`, `name`, `package_type`, `tenant`: a server administrator made an entry's documents visible to a tenant, or no longer (spec 0053 phase 5b-2); told in that tenant, at the server and in the source's tenant, these two naming the tenant (`tenant`) |
| | `credential.add` | `credential:<name>` | `name`, `token_url`, `client_id`, `scope`, `audience`, `prefix`, `allow_public`: a [credential row](upstreams.md#credential-rows), which holds no secret; a server event (spec 0053 phase 5b-4) |
| | `credential.change` | `credential:<name>` | the same, and `changed`: the names of the members that moved (`token_url`, `client_id`, `scope`, `audience`, `allow_public`); a server event only |
| | `credential.remove` | `credential:<name>` | `name` |
| Access | `auth.failure` | `route:<route>` | `reason`, `route`, `count` |
| | `authz.refused` | `route:<route>` | `route`, `verb`, `status`, `count`, `key` (a publisher key's request: the key's id); for an upstream or issuer add on a host off `egress.hosts` (spec 0044), `reason` `egress-host` and `host` (coalesced per reason: the first event names its host, a burst within a second becomes one count naming the last host; every refused host is in the WARN log) |
| | `install` | `channel:<channel>/ext:<name>/release:<id>` | `release`, `source` (the release's, by its form as the channel's snapshot read it: `upstream:<name>`, `tenant:<name>`, another tenant's too; `upstream-id:<id>` while the channel serves a removed upstream's releases; omitted when the snapshot has no label of it; spec 0036), `name`, `version`, `platform`, `duckdb_version`, `body_hash`, `user_agent` |
| | `extension.use` | `channel:<channel>/ext:<name>` | `version`, `platform`, `duckdb_version`, `license`, `status`, `events` |
| | `request.failed` | `route:<route>` | `route`, `status`, `count`, `key` (a publisher key's request) |
| Storage | `storage.gc` | `domain:<domain>` | `domain`, `builds`, `bodies`, `marked` (streams and icons), `streams`, `icons` (entries' icons deleted, spec 0036), `tmp`, `attachments`, `uploads`, `chunks` (bundle uploads' chunks), `bytes`, `claims`, `resolved`, `dry_run`, `error` |
| | `storage.verify` | `domain:<domain>` | `domain`, `full`, `mark`, `unmark`, `checked`, `ok`, `skipped`, `marked_ok`, `missing`, `short`, `long`, `corrupt`, `record`, `unreadable`, `marked`, `unmarked`, `bytes`, `error` |
| The log itself | `audit.dropped` | `server` | `counts`, `sink` |
| | `audit.sink` | `sink:<name>` | `sink`, `state`, `class`, `status` |

Notes on some kinds:

- `server.start` is recorded by every replica at start: kista's version, the schema level, a digest
  of each of the 15 security-relevant configuration sections (`profile`, `signers`, `blob`, `serve`,
  `egress`, `auth`, `publish`, `publishers`, `upstreams`, `events`, `statistics`, `telemetry`,
  `tenants`, `rotation`, `limits`), and the sections changed
  since the previous start.
- `signer.source.weak` is recorded with every `server.start`, once per `kubesecret` key source: a
  source whose keys are only as safe as the cluster's Secrets
  ([Kubernetes Secrets](signing-keys.md#kubernetes-secrets)). `key.add` carries the key's
  `protection` tier (`file`, `kubesecret`, `software` or `kms`).
- `auth.failure` is recorded for a `401` given to a request that sent a credential; `reason` is
  `malformed`, `invalid`, `issuer_host_not_allowed` (the token's issuer's discovery or JWKS host is
  off `egress.hosts`, spec 0044), `publisher_route` (a signed request on a route a publisher key does not reach), `stale_token` or
  `unnamed_writer`, or for a publisher key's signed request `signed_stale` (`signed-at` more than five minutes away), `signed_key` (not a key of
  the tenant, or expired) or `signed_signature`.
  `authz.refused` is a known caller refused. These two, `request.failed` and `license.refused`
  are rate-limited per tenant, actor and kind to one a second (an `authz.refused` that names its
  `operation` or its `reason`, spec 0037, per operation or reason too; an `auth.failure` per
  `reason`, spec 0044, so `issuer_host_not_allowed` is never counted into `invalid`; a publisher
  key's, all `publisher:<tenant>`, per key), each carrying `count`, the requests it stands for.
- `install` is an authenticated download by a principal holding `install` on it: the first per
  (principal, release, client network, day) on a replica, at most 1,000 a day per principal.
- `extension.use` is a usage report by a principal holding `install` on the extension
  ([Licensing](licensing.md#usage-reports)): the first per (principal, channel, extension, version,
  day) on a replica, with the same caps.
- `audit.dropped` counts events the asynchronous writer or the retention pass had to drop
  (`system:audit`, `system:retention`).
- **`package_type`** (spec 0034): the events that name a package without a channel, and a channel's
  creation, carry the package type when it is not the default (`duckdb_extension`; for a grant
  without a name, `*`): `channel.create`, `channel.order`, `grant.add`, `grant.remove`, `extension_group.members`,
  `catalogue.arrival`, `catalogue.purge`, `license.import`, `license.change` and `license.remove`.
  Subjects are unchanged. A group's removal lists its members in one `extension_group.members`
  event per type.
- The background actors are `system:upstream:<name>` (an upstream's runs and its lazy and
  pull-through fetches),
  `system:resign`, `system:retention` (the events pruner), `system:release-retention` (the
  [retention pass](administration/tenants-and-channels.md#retention): `release.retire`,
  `release.purge`, `retention.run`), `system:serve`, `system:sinks`, `system:audit` and
  `system:gc` (every garbage collection pass, scheduled or `kista admin blob gc`),
  and `system:tenant-delete` (the reaper of a deleted tenant).
- `tenant.delete` and `tenant.purge` are the tenant's events, like `tenant.suspend`. `tenant.delete`
  is the server administrator's delete: its `keys` are fingerprints, never signer references.
  `tenant.purge` is written when the reaper writes the tombstone (`rows` deleted over `passes`);
  with outcome `failed` and `error` a class (`lease`, `interrupted` or `error`) on the first failed
  pass and whenever the class changes, not on every pass; and with `late: true` when rows found
  under a tombstone during the week after it were removed, which should never happen. Server
  administrators still read a deleted tenant's events, with `kista admin events list <tenant>`
  or the API, until `events.retention` removes them.

### Provenance

A build's provenance, which a publication's `catalogue.arrival` carries and a release shows its administrators
([Provenance in the index](publishing.md#provenance-in-the-index)), is a JSON object:

| Build | Members |
| --- | --- |
| a publisher key's publication | `actor` (`publisher:<tenant>`), `provider` (`key`), `credentials` (`["key:<fingerprint>"]`) |
| a principal's publication | `actor` |
| an administrator's `catalogue add` | none |
| an upstream's | `upstream` (its name), `kind`, `url`, `etag`, `key` (the fingerprint of the upstream key that verified the file), `fetched_at`; a bundle import's also `bundle` and `imported_at`; `credential` when one fetched it |

A release adds who placed it and how: `placed_by` (the actor) and `placed` (`hand`, `auto` or
`manual`); a provenance that would exceed 4000 bytes keeps those two and the build's `credential`
only. A release's answers show the build's members for a release of the tenant's own source only: a
release of another tenant's build, or of an upstream's, shows `placed_by` and `placed` alone (spec
0053 phase 5b-5).

### Reading events

```bash
kista admin -config kista.yaml events list acme -kind release.yank -since 2026-10-01T00:00:00Z -limit 50
kista admin -config kista.yaml events list acme -follow -format jsonl
kista admin -config kista.yaml events list -server
```

| Flag | Meaning |
| --- | --- |
| `-server` | the server's own events instead of a tenant's |
| `-kind`, `-subject`, `-actor` | filters: `-kind` and `-actor` match exactly, `-subject` matches a prefix |
| `-since` | RFC 3339 |
| `-limit` | how many (default 100) |
| `-follow` | print new events as they settle, oldest first: each poll reads up to now minus `events.settle`, as an `order=asc` read does |
| `-format` | `table` (default) or `jsonl` |

Over the API:

```text
GET /api/v1/tenants/{t}/events[?since=&until=&kind=&actor=&subject=&outcome=&order=asc|desc&cursor=&limit=]
GET /api/v1/tenants/{t}/events/{id}
GET /api/v1/events[…], GET /api/v1/events/{id}     the server's events (server administrators)
```

A tenant's events are read with the `audit` verb on the tenant (`admin` on the tenant implies it), or
by a server administrator. Events are newest first by default. See [Access](access.md) for granting
`audit`, and the console's **Events** section in [Console](console.md).

`actor` is an exact actor. To a reader who is not a server administrator, actors show masked (see
above), and the filter does not undo it: `actor=server` matches every actor shown as `server`, and an
actor that would show as `server` named in its own form (`server:…`, `os:…`) is `400`.

A channel's administrators read their channel's events too (spec 0041), over the API, naming the
channel's subject: `subject=channel:<c>` is that subject and those under `channel:<c>/` (its rules,
releases, placements, `source.waiting`, its decisions), never another channel's such as
`channel:<c>2`, and a longer prefix (`channel:<c>/ext:<name>`) narrows it. The serving plane's kinds
(`install`, `extension.use`) are never answered them, whatever the subject: they
name the installers, of whom a channel's administrators read counts only
([statistics](#download-statistics)); and an event's actor is answered them by its id only, without
`actor_name` or `client`. Without such a subject, for another channel, or for one of those kinds, the
read is `404`.

### Following the events

A reader that follows a tenant's events (spec 0040), such as a watcher holding `audit`:

- **`kind` takes a list**, comma-separated: kinds of the catalogue (`GET /api/v1/event-kinds`) and
  families of them, `grant.*`, none twice. A list whose every entry starts with `!` leaves those out
  instead, so a kind added later is not missed:
  `kind=!install,!authz.refused,!auth.failure,!extension.*`. An unknown kind or family, an
  entry twice, a list mixing `!` and plain entries, or `kind` given twice is `400`: a kind no
  longer written is unknown (`release.add`, `release.publish` and `release.promote` since spec 0053
  phase 4d, read `catalogue.arrival` and `release.place`; `upstream.revocation`,
  `upstream.revocations` and `upstream.revocation.lift` since phase 5b-1).
- **The tail settles.** The writer commits each replica's events in batches, so an event can commit
  after a later one is already readable. With `order=asc`, a read answers only events older than
  now minus `events.settle` (default 30s), and covers the time up to there.
- **`next` is always there with `order=asc`.** A full page's `next` is its last event; a shorter
  page is the tail, and its `next` is the time the read covered (now minus `events.settle`, or
  `until` when sooner), whatever `kind` matched, so a filtered reader moves on too. Keep it, and ask
  again later with it as `cursor`. Without a cursor a read starts at the oldest retained event (at
  `since` with `since`). The cursor is opaque. An event that commits later than `events.settle`
  (the writer stalled longer) is missed by a reader at the tail: raise the window if that happens.
  `covered_at`, beside `next`, is the time `next` stands for (its event's, or the covered time); a
  cursor past the covered time (another replica's clock ahead) comes back unchanged, so `next` never
  moves back. `order=desc` gives `next` on a full page only, and no `covered_at`.
- **`pruned_through`** in the answer is the newest event time retention (`events.retention` or
  `events.max_rows_per_tenant`) has removed of the tenant's events, left out until it removed one. A
  reader whose `covered_at` is before it has missed events (a tenant's `publisher.key.remove`
  events before it may remain), and reads the tenant's structure afresh
  ([Access](access.md#who-sees-what)); a quiet or young tenant shows no false gap. In the server's
  log (`GET /api/v1/events`) a `pruned_through` that `events.max_rows_per_tenant` moved stands for
  the server's copies of the `catalogue.*` events only: those at or before it may be gone, while the
  server's own events before it (`server.start`, administrators' acts, `audit.sink`) are kept until
  `events.retention` removes them.
  `audit.dropped` counts the events the writer dropped.
- `request` ties the events one request wrote, such as a key's removal with `take_back_since` and
  the `catalogue.withdrawn` events it causes.

What a reader gets: `200`; `404` without a right on the tenant, for a suspended, deleting or
unknown tenant and for a missing object; `401` for a token not of the tenant's issuers, one whose
issuer was removed, or one older than
`auth.admin_token_max_age` (default 1h: these are management routes), after which it gets a fresh
token; `429` (`rate-limited`) past the API's rate (`serve.api_rate`, per client address).

### The buffer

Events stay in the database for `events.retention`:

- default 30 days, at least 2 days; at most
  [`limits.ceilings.events_retention`](configuration.md#limitsceilings) (365 days by default), and
  when a sink is configured at most `limits.ceilings.events_retention_with_sinks` (90 days by
  default);
- an event not yet delivered to every sink that takes it is kept up to 7 more days;
- a tenant holds at most `events.max_rows_per_tenant` events (default 1,000,000); older ones go
  first, but for its `publisher.key.remove` events, which only `events.retention` removes: the
  [bootstrap](configuration.md#bootstrap) reads them so as never to add a stolen key again. The
  server's own log is bounded the same way: past it, the server's copies of the
  catalogue events a tenant's own source writes there too (`catalogue.*`) go first, oldest first,
  and the server-level events (`server.start`, administrators' acts, `audit.sink`, …) are kept for
  `events.retention`.

An hourly pass deletes what is past these limits.

## Sinks

Sinks deliver events at least once, roughly in `at` order, to an OTLP/HTTP logs endpoint or to
JSON lines. Receivers should order by `at` and deduplicate by event id. A sink takes the tenants it
lists (`["*"]` for every tenant) and the server's own events only with `server: true`; by default a
sink takes nothing. At most 16 sinks.

```yaml title="kista.yaml"
events:                       # file-only
  retention: 720h             # 30 days
  max_rows_per_tenant: 1000000
  client_addresses: truncated # full | truncated | none
  resource:
    deployment.environment.name: prod
  sinks:
    - name: collector
      kind: otlp
      url: https://otel.internal:4318/v1/logs
      tenants: ["*"]
      server: true
      allow: [{ cidr: 10.0.0.0/8, ports: [4318] }]
      headers_file: /run/secrets/otel-headers
    - name: stdout
      kind: jsonl
      path: "-"
      tenants: ["*"]
```

| Setting | Meaning |
| --- | --- |
| `name` | `[a-z][a-z0-9-]{0,31}`, unique |
| `kind` | `otlp` or `jsonl` |
| `tenants` | tenant names, or `*` |
| `server` | also the server's events |
| `unmasked` | send actors on tenants' events as they are (masked by default, as to the tenant's readers: a server administrator's and the CLI's show as `server`) |
| `url` (otlp) | the collector's OTLP/HTTP logs URL; `https` (plain `http` to loopback only with profile `dev` and `egress.allow_loopback_http`) |
| `allow` (otlp) | addresses the sink may reach besides `egress.allow` (`cidr` and `ports`) |
| `headers_file` (otlp) | an absolute path to `Name: value` lines (`#` comments), for authentication headers. A secret file ([Files kista reads](security.md#files-kista-reads)) |
| `timeout` (otlp) | per request, 1s to 60s (default 10s) |
| `path` (jsonl) | `-` for stdout, or an absolute file path |
| `max_size`, `keep` (jsonl) | rotate at this size (default 100 MiB), keeping this many old files (0 to 100; 0 means 5) |

**otlp.** kista writes OTLP/HTTP with JSON encoding through its egress client: no redirects, no proxy
from the environment, addresses checked at every connection. It ignores the `OTEL_*` environment.
Each tenant's events are one `ResourceLogs` with `service.name=kista`, `service.version`,
`service.instance.id`, `kista.tenant.id`, `kista.tenant.name` and `events.resource`'s attributes.
Each event is a log record named `kista.<kind>`, severity INFO for `ok` and WARN otherwise, with the
event as its body and the attributes `kista.event.id`, `kista.kind`, `kista.outcome`, `kista.actor`,
`kista.subject`, `kista.request` and `client.address`. A batch the collector refuses with `400` or
`413` is split until the one refused event is found and dropped (counted in `audit.dropped`).

**jsonl.** One JSON object per line (the API's event JSON with `tenant_id` and `tenant`). A file is
created with mode 0600 and rotated by size. A file is written by whichever replica holds the sink's
lease: with several replicas use stdout or a shared volume.

A failing sink is retried with backoff (up to 5 minutes), never blocks writing or the other sinks,
and is reported as an `audit.sink` server event when it starts and stops failing. Running without a
sink is valid: the buffer is then the only record.

**Client addresses** in events are reduced by `events.client_addresses`: `truncated` (the default)
keeps IPv4 /24 and IPv6 /48, `full` keeps the address, `none` drops it.

## Download statistics

kista counts downloads of extension binaries:

- a `GET` answered `200`, or `206` for a range starting at byte 0, counts, whether or not the body
  completed;
- `HEAD`, `304` and a range not starting at byte 0 do not;
- a download from a passthrough channel counts, anonymous, in that channel's tenant.

Counts are kept per (channel, source, extension, version, platform, DuckDB version, day,
authenticated) with no principal and no address, and written to the database every minute. The
**source** is whose entry was downloaded: the release's (an upstream, or the tenant itself;
a placement keeps it), so a download is attributed to its entry exactly (spec 0036).
Once a day has ended, an hourly pass counts its distinct **installers** from that day's `install`
events, per release and its source: the release's stored source, as its downloads count under it
(read by the release's id; a release purged since, as its purged slot keeps it), and only for a
release gone from both the event's `source` resolved back to it (none when the event names none or it
resolves to none). Counts and installers are kept for `statistics.retention` (default 3 years; at least 30
days; at most [`limits.ceilings.statistics_retention`](configuration.md#limitsceilings), 10 years by
default).

```yaml title="kista.yaml"
statistics:
  retention: 26280h   # 3 years
```

Read them over the API:

```text
GET /api/v1/tenants/{t}/stats/downloads?from=&to=&channel=&extension=&group=<d>[,<d>]
    d: day | channel | source | extension | version | platform | duckdb_version
    → {from, to, group, rows: [{dimensions…, count, authenticated, installers}]}
GET /api/v1/tenants/{t}/stats/releases?channel=&extension=
    → {releases: [{channel, extension, version, platform, last_7_days, last_30_days, last_download_day}]}
```

- `from` and `to` are days (`YYYY-MM-DD`); the default is the 30 days up to today; at most 366 days.
- `group` defaults to `day`; `version` brings `extension` with it. `installers` is absent when
  grouping by `duckdb_version`. `source` is answered by its form (`upstream:<name>`,
  `tenant:<tenant>`; a removed upstream's `upstream-id:<id>`, a deleted tenant's `tenant:<name>`).
  A dimension named twice is read once.
- A query over more than 100,000 stored rows is refused (`400`, `too-many-rows`): narrow it.
- The statistics are of one [package type](concepts.md#packages-and-package-types), `?type=`
  (`duckdb_extension` by default): the rows of that type's channels; a `?channel=` of another type
  is refused (`400`).
- A principal with `audit` on the tenant reads everything; one with `admin` or `promote`
  on extensions reads those names in the channels its grants cover; anything else answers `404`.
  Server administrators read everything. The routes need a fresh token, like management.

The console's **Statistics** section shows these. Counts are not evidence: anyone may download a
public release.

Usage reports from licensed extensions' SDKs are counted the same way, with a budget of their own,
and read at `GET /api/v1/tenants/{t}/stats/usage`: see [Licensing](licensing.md#usage-reports).
`statistics.usage_accept: false` keeps none of them. Usage counts and users follow
`statistics.retention`.

### Downloads by source

A server administrator reads downloads across tenants by **source**, whose entry was downloaded,
over the API only (no command and no console page):

```text
GET /api/v1/stats/downloads?source=<s>[&source=<s>…]&from=&to=&type=&group=<d>[,<d>]
    d: day | tenant | channel | source | extension | version | platform | duckdb_version
    → {from, to, group, rows: [{dimensions…, count, authenticated, installers}]}
```

- `source` names a source in any of its [forms](api.md#a-sources-forms) (`upstream:<name>`,
  `tenant:<name>`, a removed upstream's `upstream-id:<id>`, a deleted tenant's `tenant:<name>`);
  repeated, each once, the sources' rows are summed unless `group` holds `source`; left out (or
  empty), every source is read, grouped by `source` (the answer's `group` says so). A source no form
  resolves is `404`, its detail naming it.
- `tenant` is a dimension: a tenant's name; `channel` brings `tenant` with it (the answer's `group`
  lists both). The other dimensions, `from`, `to` and `type` are the tenant's read's; any other
  parameter is `400`.
- The rows are aggregated in the database by the asked dimensions before the bound: more than
  100,000 rows **in the answer** is refused (`400`, `too-many-rows`), however many rows are stored;
  narrow the range, the sources or `group`. The bounds (366 days, 100,000 rows) are the API's on one
  answer, not limits on what is stored. Named sources are read by the `(source, day)` indexes, so a
  read's cost follows its sources and its range; every source is read by them too while the server
  holds at most 500 sources (tenants and upstreams, removed ones included), and past that in one
  read the database plans, which may scan the statistics whole.
- `installers` are the daily installers summed over every row the group merges: channels,
  extensions, versions, platforms, tenants and days; never distinct people (a principal installing
  on two days, or in two tenants, counts twice). Absent when grouping by `duckdb_version`.
- A tenant whose deletion has started counts for nothing; a deleted tenant's source, downloaded in
  other tenants, is read by `tenant:<name>`.
- No minimum number of tenants is applied: a reader that shows the figures to others (Enterest,
  to a developer) applies its own anonymity floor.

Any other caller is answered `404`.

## Metrics

kista exports OpenTelemetry metrics over OTLP/HTTP with protobuf, configured from the standard
environment. Nothing is exported unless an endpoint is set.

| Variable | Meaning |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | the collector; without either, no metrics |
| `OTEL_EXPORTER_OTLP_(METRICS_)HEADERS`, `…_TIMEOUT`, `…_CERTIFICATE`, `…_CLIENT_CERTIFICATE`, `…_CLIENT_KEY` | headers, timeout, a private CA, mutual TLS |
| `OTEL_EXPORTER_OTLP_(METRICS_)PROTOCOL` | must be `http/protobuf` if set; anything else refuses to start |
| `OTEL_METRICS_EXPORTER` | `otlp` or `none`; anything else refuses to start |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | over kista's defaults `service.name=kista`, `service.version`, `service.instance.id` |
| `OTEL_METRIC_EXPORT_INTERVAL` | export interval in milliseconds (default 60 s) |
| `OTEL_SDK_DISABLED` | `true` turns metrics off |

Export errors go to kista's log, at most once a minute.

| Metric | Type | Attributes |
| --- | --- | --- |
| `kista.downloads` | counter, `{download}` | `kista.authenticated`; for listed tenants `kista.tenant.id`, `kista.channel`, `kista.extension`, and the optional `kista.extension.version`, `kista.platform`, `kista.duckdb.version` |
| `http.server.request.duration` | histogram, seconds | `http.request.method` (`_OTHER` for unusual methods), `http.route`, `http.response.status_code` |
| `kista.downloads.active` | gauge, `{download}` | this replica's downloads in progress |
| `kista.uploads.active` | gauge, `{upload}` | this replica's uploads in progress |
| `kista.upstream.pull.queue` | gauge, `{miss}` | pull-through misses waiting on this replica |
| `kista.events.dropped` | counter, `{event}` | events this replica's writer dropped |
| `kista.catalogue.evicted` | counter, `{build}` | an upstream's trimmed builds this replica evicted to make room in its source's backlog (`catalogue.max_bytes`, spec 0053 phase 5b-1), each also logged |
| `kista.usage.dropped` | counter, `{report}` | usage reports this replica did not count: over usage's budgets, or keys lost while the database failed |
| `kista.events.pending` | gauge, `{event}` | `kista.sink`: events waiting per sink |
| `kista.upstream.cells` | gauge, `{cell}` | `kista.outcome`: upstream cells per outcome |
| `kista.upstream.asks` | counter, `{ask}` | `kista.outcome`, lazy mirrors' first requests on this replica: `recorded` (asks inserted or renewed), `answered_503` (requests answered 503, DuckDB's retries included), `fetched` (cells whose fetch landed a new build in the catalogue, spec 0053 phase 4b), `dropped` (offers a queue or a limit dropped; the next run fetches the cell) |
| `kista.tenant.limit.refusals` | counter, `{refusal}` | `kista.limit` (`channels`): growth this replica refused by a [tenant limit](administration/tenants-and-channels.md#limits) (spec 0038); no tenant label: a tenant reads its own figures from its limits |
| `kista.store.login` | counter, `{request}` | with `store.login.kind: vault`: `kista.login.kind`, `kista.outcome` (`vault`: read from Vault, `cached` (or shared with a read in progress), `error`, `rejected`: the database refused the cached password); from the first read at start; an attempt its caller abandoned is not counted |
| `kista.store.login.duration` | histogram, seconds | with `store.login.kind: vault`: the Vault reads, by `kista.login.kind` and `kista.outcome` |
| `kista.store.login.expiry` | gauge, seconds | with `store.login.kind: vault`: how long the cached password may still be used; `0` when none is cached |

`http.route` is never a path: `api`, `ui`, `cors`, `extension`, `extension-versioned`,
`well-known`, `license`, `licenses`, `usage`, `healthz`, `readyz`, `none` (no route matched) or `other`.

`kista.events.pending` and `kista.upstream.cells` are read from the database at each export and are
the same on every replica: take the maximum across `service.instance.id`, not the sum. A sink's name
appears in `kista.sink` only when metrics may name every tenant it takes (or it takes only the
server's events); the others are reported together as `_other`.

What metrics may name is kista's configuration:

```yaml title="kista.yaml"
telemetry:              # file-only; the endpoint is OTEL_EXPORTER_OTLP_(METRICS_)ENDPOINT
  metrics:
    tenants: ["*"]      # tenant names or *: whose ids, channels and extensions appear; none by default
    labels: [platform]  # kista.downloads' optional labels: version, platform, duckdb_version
    max_series: 10000   # per instrument; 100..1,000,000
```

Downloads of unlisted tenants are counted in series without tenant, channel or extension. Beyond
`max_series` series an instrument counts into the SDK's overflow series (`otel.metric.overflow`).
Metrics never carry a principal or a client address.

## Logs

`kista serve` writes JSON logs to stdout at level INFO. Every request is one line:

```json
{"time":"…","level":"INFO","msg":"request","method":"GET","path":"/acme/stable/v2.0.0/linux_amd64/httpfs.duckdb_extension.gz","status":200,"bytes":1234567,"duration":35000000,"client":"203.0.113.7","scheme":"https","listener":":8443","aborted":false,"request_id":"…"}
```

- `duration` is in nanoseconds, rounded to the millisecond.
- The request id is `X-Request-Id` from a trusted proxy (`[A-Za-z0-9._-]{1,64}`), or one kista
  makes. Events caused by the request carry the same id.
- Header values, query strings and bodies are never logged.
- API writes add an `api: write` line, and refusals of an authenticated caller an `api: refused`
  line, with the actor, route template, resource ids, status and client.
- At start, serve logs `egress: host list off`, or with `egress.hosts_enforce` (spec 0044)
  `egress: host list on` (with `entries`) and, once serving, one warning per stored host off the
  list (`host` in its normalised form, `records`, `tenants`). Each refused fetch is logged once at WARN,
  `egress: refused: the host is not on egress.hosts`, with `host` and, where the caller knows them,
  `tenant` and the record (`upstream`, `issuer`). A token of an issuer whose host is off the
  list fails with the reason `issuer host not allowed` in the token-failure line.
- A token request of a [credential row](upstreams.md#credential-rows) that brings no token is logged
  once a run, by a run (`upstream: …`) or the licence relay (`licenses: …`), with
  `upstream`, `credential`, `outcome`, the endpoint's `status` and its OAuth error `code`: at ERROR,
  `the identity provider refuses kista's own client; check the credential row`, when the client is
  refused (`client`, `clock`, `denied`: the configuration's, as for a file entry, whose line is `the
  identity provider refuses kista's own client; check the credential's configuration`); at WARN, `a
  credential row brought no token`, for any other outcome, which may pass. Nothing else of a token
  endpoint's answer is logged; a key source's own words about the client key go to the log only
  (`the server's client key could not sign`, with `credential` and `error`), never into a cell, a
  result or an answer.
- At start, serve logs the client key's `fingerprint` (`serve: the client key`), or at WARN that it
  could not be opened (a key source that failed: `error`) and is opened at its first use; at WARN,
  rows over `limits.ceilings.credentials` (`rows`, `ceiling`), and each credential name upstreams name
  that is neither a file entry nor a row (`credential`, `upstreams` by name).

The `kista admin` commands write their messages to stderr.

## Health endpoints

| Path | Answer |
| --- | --- |
| `/healthz` | `200 ok` while the process serves requests |
| `/readyz` | `200 ready` when the database is reachable and its schema readable (checked every 5 seconds); `503` otherwise, and from the start of a shutdown, while connections drain |

Both answer `GET` and `HEAD` on every listener, without a token. Use `/healthz` for liveness and
`/readyz` for readiness behind a load balancer.

A `health` listener ([Configuration](configuration.md#serve)) serves only these two paths, on a
port of its own, for the kubelet's probes and a load balancer's health check. It writes no access
log, no event and no metric, so probes do not fill the logs. Do not expose it in a Service; a
load balancer that checks it must reach the pod port directly.

## Configuration summary

| Setting | Default | Range |
| --- | --- | --- |
| `events.retention` | 720h (30 days) | at least 2 days; at most `limits.ceilings.events_retention` (365 days), with sinks `events_retention_with_sinks` (90 days) |
| `events.max_rows_per_tenant` | 1,000,000 | at least 1; at most `limits.ceilings.events_rows_per_tenant` (100,000,000) |
| `events.settle` | 30s | at least 1s: where an `order=asc` read [following the events](#following-the-events) stops, behind now |
| `events.client_addresses` | `truncated` | `full`, `truncated`, `none` |
| `events.resource` | none | attributes for OTLP exports |
| `events.sinks` | none | at most 16 |
| `statistics.retention` | 26280h (3 years) | at least 30 days; at most `limits.ceilings.statistics_retention` (10 years) |
| `statistics.usage_accept` | `true` | `false` keeps no usage reports |
| `telemetry.metrics.tenants` | none | tenant names or `*` |
| `telemetry.metrics.labels` | none | `version`, `platform`, `duckdb_version` |
| `telemetry.metrics.max_series` | 10,000 | 100 to 1,000,000 |

These blocks are file-only: they have no `KISTA_*` environment variables. See
[Configuration](configuration.md).
