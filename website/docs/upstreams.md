---
title: Upstreams
---

# Upstreams

An **upstream** is a source of the server's: it brings builds into the [catalogue](catalogue.md) from another DuckDB
repository: DuckDB's core repository, DuckDB's community repository, or any other DuckDB repository
(another kista). kista fetches the binaries its allowlist names, verifies the upstream's signature over
the exact bytes it stores, checks the file as a [publication](publishing.md) is checked, and keeps it
in the catalogue as a build of the upstream (spec 0053 phase 4b). The channels of any tenant take its
builds by their [rules and follows](#the-catalogue-and-a-channels-rules), at the placement pass's next
look (a passthrough channel, and the channel a lazy or pull-through fetch was asked from, at once):

- into a **signed** channel, re-signed with the channel's key: the signature then means "checked
  and allowed by the channel's tenant";
- into a **passthrough** channel, with DuckDB's own core signature, so DuckDB can autoload it from
  the tenant.

Upstreams are managed by server administrators (spec 0053 phase 5b-6): every route is under
`/api/v1/upstreams`, and the CLI's `upstream` commands take no tenant. No tenant adds an upstream; a
tenant's administrators follow one, rule its names, place its builds and import a licence into its
entry. Runs happen in `kista serve`; the CLI only records a request. The design reasoning is in
[spec 0009](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0009-upstreams/spec.md).

## Kinds and modes

| Kind | Source | Keys checked at intake |
| --- | --- | --- |
| `duckdb-core` | `https://extensions.duckdb.org` | DuckDB's core keys, carried by kista from the pinned DuckDB |
| `duckdb-community` | `https://community-extensions.duckdb.org` | DuckDB's community keys, from the pin |
| `repository` | a `prefix` you give: `https://host[:port]/<tenant>/<channel>` | the fingerprints you pin (`keys`) |

| Mode | Behaviour |
| --- | --- |
| `mirror` (default) | runs on a schedule and on demand, fetching every cell of its matrix; a [lazy](#lazy-mirrors) mirror fetches only the cells asked for and its eager entries |
| `pull-through` | never runs; a granted caller's miss on a DuckDB route fetches that one binary in the background |
| `bundle` | never contacts its source: only bundle imports fill it, on an air-gapped site ([Bundle mode](#bundle-mode)) |

An upstream is made in no channel (spec 0053 phase 4d). Its runs, its lazy and pull-through fetches
and its bundle imports land builds in the catalogue as its own source, never straight into a
channel; every channel, of any tenant, whose rule names the upstream, or that follows it, takes them
as the rule says. A channel follows an upstream with `kista admin channel follow <tenant>/<channel>
upstream:<name>`, `PUT …/channels/{c}/follows/upstream:<name>` or the channel's Sources tab in the
console. A lazy or pull-through upstream is asked from any channel whose rule of the name names it,
or that follows it. Bodies are stored once. Two upstreams may list the same name:
each is its own source, and a channel's rules decide
([precedence](catalogue.md#take-the-tenants-own-builds): in a channel that follows both, the follow set
first takes the name).

## What is fetched

A repository has no listing, so the **allowlist** names what to fetch. The work is a matrix:

```text
DuckDB versions  x  upstream platforms  x  allowlisted names
-> <prefix>/<duckdb version>/<platform>/<name>.duckdb_extension.gz
```

The **DuckDB versions** are the server's (spec 0053 phase 4b): every version registered on the
server (`kista admin version add`; a `dev` version only for a `repository` upstream, since DuckDB
publishes nothing for a development build), or the upstream's own list, its `duckdb_versions`, each
registered (a development build only for a `repository` upstream):
`upstream add -duckdb-versions v2.0.0,v2.0.1`, then
`upstream duckdb-versions <name> <v,...|->` (`-`: the server's again) or
`POST /api/v1/upstreams/{name}/duckdb-versions` with `{"duckdb_versions": [...]}` (`[]`: the server's),
or in the console, the new upstream's **DuckDB versions** and its page's card of that name, set by a
server administrator. No channel drives the matrix: a channel serves
what its DuckDB versions take of the catalogue, and adding a version to a channel changes no
matrix. Registering a DuckDB version grows the matrix of every upstream without a list of its own
and makes those mirrors due at once; it is refused (`400`, naming them) when it would take one of
them past its cells limit: give those upstreams their own list first. A run
fetches the newest DuckDB version first, so a build made for several lands from its newest cell.

Each element is a **cell**. The path serves the upstream's current build, so a version older than
the upstream's current one cannot be mirrored. An allowlist entry's `versions` filters what is
accepted: empty means any extension version, otherwise only the exact versions listed.

Limits, by default ([`limits.ceilings`](configuration.md#limitsceilings)): 20,000 cells an upstream
(`upstream_cells`: adding an entry, a platform or a DuckDB version that would exceed it is `400`, as
is registering one on the server; a run whose matrix grew past it fails without fetching), 100
upstreams on the server (`upstreams`), 1,000 entries an upstream, 100 versions an entry, 10 pinned
keys.

**Names.** An entry is a canonical name: an alias (`postgres`) is refused with its canonical name
(`postgres_scanner`). No name is reserved: `httpfs` on a `repository` upstream is an entry like any
other, and listing a name does not hold it for the upstream before its first build lands
([A name's source in a channel](#a-names-source-in-a-channel)).

## Intake verification

A cell's binary is taken into the catalogue only if every step passes:

1. **Fetch** through the egress client (below): no redirects, the compressed answer at most
   `blob.max_body` + 1 MiB, at no less than `upstreams.min_rate` after 30 seconds, within
   `upstreams.fetch_timeout`. The answer is spooled to a temporary file first, so a slow upstream
   never holds a storage ingest slot. `If-None-Match` is sent with the cell's last ETag when its last
   outcome was `landed`, `unchanged`, `conflict` or `taken_back`. The cell's record is written over
   the one its fetch started from only while the stored ETag is still that one: an ETag a lift, the
   trim, the collector, an eviction or a purge cleared meanwhile stays cleared (a `304` in flight
   does not write it back), and a record another fetch wrote meanwhile stays.
2. **Decompress** a gzip answer, under `blob.max_body` + 256 bytes.
3. **Signature**: the last 256 bytes must verify over the body with the upstream's keys. The key that
   verified is recorded.
4. **Footer**: the platform is the cell's; a `cpp` or `C_STRUCT_UNSTABLE` build's DuckDB version is
   the cell's; the extension version is on the entry's `versions` when given.
5. **File**: the format matches the platform and the binary exports the name's entry point, as for a
   publication. A signed binary of one extension is never served under another name.
6. The upstream's slot in the catalogue (no tenant's block is read: a block acts at placement and
   serving, in its tenant): a build of the same body is `unchanged` (kept again), whatever the
   channels did with it, so an
   administrator's yank, visibility or current choice, and a channel's
   [retention](administration/tenants-and-channels.md#retention), survive every run. A slot holding
   another body (among the upstream's builds, or a slot purged in a channel) is a `conflict`: versions
   are immutable within a source, so the version stays as it is.
7. The body is committed and kept in the catalogue (`landed`), with origin `upstream`, a
   `catalogue.arrival` event at the server naming the upstream, URL, verifying key (`upstream_key`,
   its fingerprint) and what made the fetch. The
   upstream's original signature is kept with it (a passthrough channel serves that one; a signed
   channel serves its own), and the provenance records the upstream, kind, URL, ETag, verifying key,
   fetch time and credential.
8. **Placed** by the channels that take it: at once in the passthrough channels that follow the
   upstream (when the run or the import ends) and, for a lazy or pull-through fetch, in the channel
   that asked; in every other channel, of any tenant, by the placement pass, which looks at once when
   something arrives and skips suspended and deleting tenants. Each channel whose rule of the name (with a mode) names the
   upstream places by that rule, and each channel that follows the upstream takes a name with no
   rule by the follow ([placement pass](#the-catalogue-and-a-channels-rules)); within a channel's
   delay it waits for the pass. A new release placed `auto` becomes
   **current** for its name and platform: core and community versions are often commit hashes, so
   kista does not order them by their strings. An upstream's versions are ordered per channel cell
   (DuckDB version, platform): the version whose body the upstream's own cell of that DuckDB version
   and platform holds now is the newer there, so each DuckDB line takes its own builds (an LTS line's
   patch, a development build's id) whatever the other lines hold. Otherwise a version a cell holds is
   newer than one none holds (of two held, the one held for the newer DuckDB version), and then the
   later arrival is: a build that arrives after the one served replaces it, whatever its hash says. A
   version yanked, retired or purged in a channel is never placed there again.

A refused cell is logged and counted; it never stops the run. A cell that turns `rejected`,
`conflict` or `taken_back` (from another outcome) is recorded as an `upstream.rejected` event at the
server.

## Adding an upstream

```bash
# DuckDB core extensions, private by default
kista admin -config /etc/kista/kista.yaml upstream add core \
  -kind duckdb-core \
  -platforms linux_amd64,linux_arm64,osx_arm64 \
  -extensions httpfs,spatial,postgres_scanner

# a few community extensions, public
kista admin -config /etc/kista/kista.yaml upstream add community \
  -kind duckdb-community -platforms linux_amd64 -extensions h3,prql -public

# another kista's channel, its signing key pinned by fingerprint
kista admin -config /etc/kista/kista.yaml upstream add hugr \
  -kind repository -prefix https://kista.hugr.example/hugr/prod \
  -keys sha256:3f9a… -platforms linux_amd64 -extensions tresor,hugr_node

# a tenant's signed channel takes their builds by following them
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:core
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:community
```

An upstream's name is unique on the server (`409` otherwise, "an upstream of the name exists on the
server"; the [bootstrap](#from-the-bootstrap) reuses one of the same spec and refuses another):
`upstream:<name>` names one source for every tenant. A name shaped as an id (a UUID) is refused
(`400`, "… is shaped as an id (a UUID): choose another"), so `upstream:<…>` never reads as an id. A
removed one's name is free again, its source then named by its id, `upstream-id:<id>`, in every
answer and event from then on ([a source's forms](api.md#a-sources-forms)); its entries keep their
pages, by that form, and the console shows the source as "`<name>` (removed)".

| Flag | Field | Meaning |
| --- | --- | --- |
| `-kind` | `kind` | `duckdb-core`, `duckdb-community` or `repository` (fixed at creation) |
| `-platforms` | `platforms` | at least one, in DuckDB's platform grammar |
| `-extensions` | `extensions` | the allowlist; `*` for any name (pull-through), or every name a kista channel serves (a repository mirror of a kista: [`*` on a mirror of a kista](#on-a-mirror-of-a-kista)) |
| `-prefix` | `prefix` | `repository` only: an `https://` URL with an optional port and path (fixed) |
| `-keys` | `keys` | `repository` only, at least one: `sha256:<64 lowercase hex>` |
| `-public` | `visibility` | the releases of its builds placed from now on are public; default `private` |
| `-duckdb-versions` | `duckdb_versions` | its own DuckDB versions, each registered; default the server's ([What is fetched](#what-is-fetched)); changed later with `upstream duckdb-versions` |
| `-mode` | `mode` | `mirror` (default), `pull-through` or `bundle` (fixed) |
| `-fetch` | `fetch` | a mirror's: `eager` (default) or `lazy` ([Lazy mirrors](#lazy-mirrors)); changed later with `upstream fetch` |
| `-credential` | `credential` | `repository` only: a server credential's name, a file entry or a credential row (see [Private upstreams](#private-upstreams)) |

Over the API, the same record is `POST /api/v1/upstreams` (a server administrator) with a JSON body:

```json
{
  "name": "core",
  "kind": "duckdb-core",
  "platforms": ["linux_amd64", "osx_arm64"],
  "extensions": [{"name": "httpfs"}, {"name": "spatial", "versions": []}],
  "visibility": "private"
}
```

The body takes no `channel` or tenant (`400`, an unknown member): a tenant's channel follows the
upstream afterwards (`PUT /api/v1/tenants/{t}/channels/{c}/follows/upstream:core`).

For a `repository` upstream, kista reads the upstream's `.well-known/duckdb-extension-repo.json` when
the upstream is added and at the start of every run (not in [bundle mode](#bundle-mode), which reads
the file a bundle carries); only keys whose fingerprints are pinned are
used. Adding an upstream whose file lists none of its pinned keys is `400`. A rotation at the
upstream is followed by pinning the new fingerprint, never automatically. On the upstream kista,
`kista admin key list <tenant>/<channel>` shows each key's fingerprint.

Adding an upstream or an entry whose name another source holds in a channel is allowed: its cells
are fetched into the catalogue all the same, and the channel's rule of the name keeps it from the
follow until the channel's administrator switches the name's source to the upstream
([A name's source in a channel](#a-names-source-in-a-channel)). A new upstream takes nothing
from a removed one, when it is added or when it lists a name later: its runs land its own builds,
and a channel that follows it takes a name whose rule names a removed source as a name without a
rule (below); a channel's yanks and purges of the removed one's releases do not pass to it either
(block a body to keep it out).

### From the bootstrap

An install made from a template can make the server's upstreams on its first start, and its
channels' follows of them: the `bootstrap` section's `upstreams` take the fields of `upstream add`,
and are checked, made and recorded once, with the rest of the section
([configuration](configuration.md#bootstrap), spec 0024). An upstream there names no channel
(`duckdb_versions:` its own list; `visibility:` `private` unless written): a channel names what it
takes, `follows: [ { source: "upstream:<name>", mode: auto } ]` and `rules: [ { name: <ext>, source:
"upstream:<name>" } ]` in a signed channel, `upstream: <name>` in a passthrough channel (its one
follow, a public `duckdb-core` upstream, an eager mirror or a bundle-mode one), each checked as
`channel follow`, `channel source` and `channel create -upstream` check it, and made after the
upstream (planned as `follow <channel> upstream:<name>`, `rule <channel> <ext>` and `passthrough
<channel> upstream:<name>`). A follow, a rule or a passthrough channel may name an upstream an
administrator made before the section, as well as one of the section's. An upstream of the name that
exists already is reused only when its spec is the section's (its keys, platforms and allowlist
exactly, not a part of them), whichever section made it, and refused at plan time when it differs
(`its <field> differs: an upstream of the name exists on the server`); every upstream a section
would make counts against `limits.ceilings.upstreams` when it is planned; `credential:` names a
server credential: a file entry or one of the section's `credentials`, checked at load, or a row the
server has, checked at plan time. The section's `credentials` are [credential rows](#credential-rows)
made before its upstreams, so an upstream of the section may name one. A follow
that exists in another mode, a rule naming another source or in another mode, another hold, and a
passthrough channel following another upstream are refused, nothing written. Three are made over
what exists: the section's hold on a channel holding none, the section's rule in place of one naming
a removed source, and the section's mode on a rule a follow wrote that names the section's source
(one naming another source is refused). A new mirror is due at once. Upstreams wanted later are
added here, as above: the bootstrap is not a reconciler, and a restart does not make a channel
follow its upstream again once the follow was removed (only an apply does, after `-rearm` and with
`-adopt`).

## Changing an upstream

Every route is a server administrator's, and no command names a tenant.

| Route (under `/api/v1/upstreams`) | CLI |
| --- | --- |
| `GET /`, `GET /{name}` | `upstream list`, `upstream show <name>` |
| `DELETE /{name}` (`If-Match`) | `upstream remove <name>` |
| `POST /{name}/public`, `/private`, `/pause`, `/resume` (`If-Match`) | `upstream public\|private\|pause\|resume <name>` |
| `GET, POST /{name}/extensions`; `DELETE /{name}/extensions/{ext}` | `upstream extension add <name> <ext> [-versions v1,v2] [-eager]`, `upstream extension remove …` |
| `GET, POST /{name}/platforms`; `DELETE /{name}/platforms/{platform}` | `upstream platform add\|remove <name> <platform>` |
| `GET, POST /{name}/keys`; `DELETE /{name}/keys/{fingerprint}` | `upstream key add\|remove <name> <fingerprint>` |
| `POST /{name}/sync[?dry_run=true]` | `upstream sync <name> [-dry-run]` |
| `GET /{name}/cells[?outcome=…]` | `upstream cells <name> [-outcome <outcome>]` |
| `GET /{name}/channels[?cursor=&limit=]` | `upstream channels <name>` ([Who takes an upstream](#who-takes-an-upstream)) |
| `POST /{name}/credential {"credential": name or ""}` (`If-Match`) | `upstream credential <name> <credential>\|-` |
| `POST /{name}/duckdb-versions {"duckdb_versions": [...]}` (`If-Match`; `[]` for the server's) | `upstream duckdb-versions <name> <v,...>\|-` ([What is fetched](#what-is-fetched)) |
| `POST /{name}/fetch {"fetch": "eager" or "lazy"}` (`If-Match`) | `upstream fetch <name> eager\|lazy` ([Lazy mirrors](#lazy-mirrors)) |

`POST /{name}/extensions` on an existing name replaces its `versions` and `eager` (`200`). An
upstream's answer, and `upstream list` and `upstream show`, carry its `id`, which names its source
once it is removed (`upstream-id:<id>`). Every route and answer, a tenant's and the server's (the
catalogue, [take-backs](#take-backs), the [licences](licensing.md#server-rows), documents, events),
names a live upstream `upstream:<name>` and a removed one `upstream-id:<id>`, and takes either for
a live one; a source the server's routes do not find is `404`, the detail naming the forms.
The upstream's `ETag` moves with every change to it or its lists; a sync does not move it. A change
takes the upstream's own lock (`kista/upstream/<id>`, which its intake and the inserts of its builds
into channels take too; no lock spans the server's upstreams), is an `upstream.change` event at the
server, and renews the snapshots of every channel that takes the upstream, of any tenant.

An upstream's entry's **metadata** (summary, icon, links) is a server administrator's to write:
`PUT /api/v1/catalogue/upstream:<name>/extensions/{ext}/meta[?type=]`, the body of the tenant's route
([The catalogue](catalogue.md)); a tenant's write of it is `403` (`forbidden`).

**Removing** an upstream keeps the releases its builds were placed as (they belong to the channels;
yank them if you want them gone; [who still holds them](#who-takes-an-upstream):
`upstream channels upstream-id:<id>`); the channels that follow it stop following it (`follow.clear`);
and it removes its cells and the licence keys it brought. The licences of its entry stay, bound to
its id (spec 0053: removing a source keeps its licences): a tenant's import, under the entry's id
form, and the [server rows](licensing.md#server-rows) its relay or a bundle wrote, served nowhere,
ended by the expiry pass, removable by a server administrator
(see [Licensing](licensing.md#a-licences-entry)). Its source stays, removed: nothing arrives from it, a fetch in
flight included, and a server administrator still lists and purges its builds until the collector or
the trim takes them. It brings no new release: no channel follows it again (`400`, "… was removed"),
and a placement by hand of its build is `400` in every channel. An upstream added again, under the
same name or another, is another source and another
entry: it takes none of the removed one's rules or releases, and its relay supplies a name only once
a build of it the upstream fetched itself is in the catalogue.

**Pausing** an upstream stops runs after the cell in progress, so nothing new arrives from it;
narrowing an entry's `versions`, or making a mirror lazy, stops fetching what they leave out. None of
them holds back what landed (spec 0053 phase 4b): what is in the catalogue stays the channels' to
take by their rules, and a version waiting for a channel's delay is placed when the delay ends. To
keep one out, a channel's `manual` rule, a yank, or a block.

**Visibility** applies to the releases its builds are placed as from now on. Existing releases keep
theirs; change them per release (see [Publishing](publishing.md#changing-a-release)).

### Who takes an upstream

`GET /api/v1/upstreams/{name}/channels` (`kista admin upstream channels <name>`; the **Channels**
card of the upstream's page in the [console](console.md), each channel opening its Sources tab)
lists the channels of any tenant that take the upstream, by channel id, paged: each with its tenant,
whether it follows the upstream and in which mode (`follow`: `auto` or `manual`; absent, and `-` in
the table, without a follow), the number of its rules naming the upstream that are its own (`rules`:
`auto` or `manual`; the rules a follow wrote for the names it takes count once the channel no longer
follows the upstream, as they then act as `manual`) and of its releases of it, of any state
(`releases`). A channel is listed when it follows the upstream, has a rule naming it (a follow's
too) or holds a release of it; a channel of a tenant whose deletion has started is not. These are
the channels whose snapshots an upstream's change renews. `{name}` is the upstream's name, or
`upstream-id:<id>`; a removed upstream is read by its id only, its rules and releases listed (they
outlive it), no follow (its removal ended them). The route takes no `?type=` (`400`). The console's
confirmations of a removal, of making the upstream private and of making it lazy count them (every
page, read when the dialog opens).

```text
$ kista admin -config /etc/kista/kista.yaml upstream channels core
TENANT  CHANNEL  FOLLOW  RULES  RELEASES
acme    prod     auto    3      12
acme    staging  -       1      0
beta    stable   manual  0      4
```

## Runs and schedule

- **Scheduled**: an active `mirror` upstream is due `upstreams.interval` (default 6h, within
  15m..168h) after its last run ends, with up to 10% jitter; a mirror never run is due at once.
  Registering a DuckDB version on the server (for a mirror without a list of its own), adding a
  platform, adding or changing an entry, resuming the upstream or turning it eager makes it due at
  once. A run interrupted by an error or a lost lease is due again after
  5 minutes.
- **On demand**: `sync` sets a request; a running `kista serve` takes it within 30 seconds. A request
  that arrives during a run is served by another run right after it. A sync of a paused,
  pull-through or bundle-mode upstream is `409`. A lazy mirror's sync fetches its whole matrix.
- **Dry run** (`?dry_run=true`, `-dry-run`): fetches and checks every cell (a lazy mirror's: the
  cells a scheduled run would fetch, not its whole matrix) without taking anything into the
  catalogue, placing, or touching the cells and the schedule. Its counts (`would_land` for a cell
  whose build would land, `unchanged` for one the catalogue holds) and first 20 problems go to
  `last_run`.
- Every replica polls every 30 seconds. One run at a time per upstream (a lease,
  `kista/upstream/<id>`, renewed every 30 seconds). A run's actor is `system:upstream:<name>`, and its
  events (`upstream.run`, `upstream.rejected`, a build's `catalogue.arrival`) are the server's. A
  tenant's suspension or deletion does not stop a run: the upstream is the server's. A replica runs at most
  `upstreams.concurrency` upstreams and fetches at most that many cells at once (default 4), and
  at most `upstreams.max_per_host` at once per upstream host (default 2).
- A run follows the record as it is: pausing or removing the upstream stops it after the cell in
  progress; a removed entry, platform or key applies to the next cell.
- A cell the upstream answers `503` or `429` with a `Retry-After` of at most 30 seconds is asked
  again after that delay, at most ten times, before it is `failed`; the host's slot is free while
  it waits. A lazy kista answers a cell it is fetching this way ([The first
  request](#the-first-request)), so a kista mirroring it usually gets the build within its run. Runs,
  pull-through and bundle exports' syncs alike.

### A run at a full catalogue

An upstream's [full catalogue](#the-catalogue-and-a-channels-rules) (`catalogue.max_bytes`) is not
the file's fault, and does not clear within a run (spec 0038). A run reads the catalogue's use once
when it starts. Without room (the catalogue is full at the start, or a cell was refused by it
since):

- **a cell whose record holds no body** (never fetched, `missing`, or refused: a refusal took
  none, nor did a conflict) is skipped without a request, its record left as it is, and counted
  `skipped_at_limit`;
- **a cell that holds a body** runs as ever: conditionally with its ETag (a `304` costs nothing),
  or unconditionally without one; a body the source has passes (a yank kept, a changed ETag), and a
  new body is refused after its download;
- **a refused cell** is `failed` (not `rejected`, so no `upstream.rejected` event), its detail naming
  the cap, among the run's problems; a failed cell keeps the body and the ETag it held.

A run in which a cell was refused ends with `error` "the run failed: …": failed, not interrupted,
so it is not retried after 5 minutes, and its next run comes at its usual time. A run that only
skipped cells did not fail. A dry run skips and decides the same way, and evicts nothing. The cells
come once there is room: an arrival first evicts the upstream's trimmed builds, least recently used
first ([Room](#the-catalogue-and-a-channels-rules)); otherwise lower `catalogue.keep_landed`, remove
entries or platforms the upstream no longer needs (their builds are then trimmed), or raise
`catalogue.max_bytes`. Purging a build a cell holds makes no room for long: the next run fetches it
again.

A pull-through fetch and a lazy mirror's first request check the same before the download; a cell
skipped or refused so is answered as a failed fetch and not fetched again within
`upstreams.negative_ttl` (a pull-through install keeps failing that long after room is made). A
lazy mirror's cell never fetched, skipped so by a first request, is recorded `failed`, so the
request is answered `404`, not `503` while nothing comes.

```yaml title="kista.yaml"
upstreams:                   # file-only
  concurrency: 4             # runs, and cells fetched, at once per replica; 1..32
  fetch_timeout: 10m         # one file's download; 1m..2h
  min_rate: 64KiB            # a download's least rate after 30s; at least 1KiB
  interval: 6h               # between a mirror's scheduled runs; 15m..168h
  negative_ttl: 1h           # pull-through and lazy asks: a refused, missing or limited cell is not fetched again within it; 1m..24h
  negative_max: 10000        # cells a replica remembers so; 1..10000000
  max_per_host: 2            # cells fetched at once per upstream host (runs, pull-through); 1..32
  pull_queue: 256            # pull-through misses and lazy first requests waiting on a replica; 1..65536 (about 120 bytes a slot, allocated at start)
  pull_tenant_share: 32      # of them, one asking tenant's; a share above the queue is the queue; 1..65536
  pull_caller_share: 8       # of them, one caller's; 1..65536
  pull_max_per_tenant: 4     # an asking tenant's fetches at once; at most concurrency - 1, at least 1; 1..32
  pull_tenant_per_minute: 60 # an asking tenant's fetches started a minute; 1..100000
  pull_max_per_host: 1       # a lazy mirror's first requests at once per host and asking tenant; 1..32
  credentials: []            # the file's credentials for private upstreams, below
  client_key: ""             # the server's client key: a signer reference; it signs every credential row's assertion
  token_max_size: 16KiB      # a credential row's token endpoint: a longer access_token is no token; 64B..1MiB
  token_max_life: 1h         # and a token is cached no longer, whatever expires_in says; 1m..24h
```

## Statuses

**Upstream** `state`: `active` or `paused`. **Run state** (`run` in the API): `idle`, `requested`,
`dry_run_requested` or `running`. `last_run_at` and `last_run` record the last run:

```json
{
  "started": "2026-10-12T06:00:00Z",
  "ended": "2026-10-12T06:02:41Z",
  "counts": {"landed": 3, "unchanged": 41, "missing": 4},
  "problems": [
    {"duckdb_version": "v1.4.1", "platform": "linux_arm64", "name": "spatial", "outcome": "missing"}
  ]
}
```

`error` is set when the run failed before its cells, or when a cell met a [full catalogue](#a-run-at-a-full-catalogue). `problems` holds the first 20 cells that were
neither landed nor unchanged. A lazy mirror's run also counts `not_asked` (cells of its matrix it
did not fetch and never fetched, as the cells API lists them) and `busy` (cells another fetch held,
skipped). A run without room counts `skipped_at_limit` ([A run at a full catalogue](#a-run-at-a-full-catalogue)).

**Cell outcomes** (`upstream cells`, `GET …/cells?outcome=`; another outcome is `400`, naming these:
no intake consults a tenant's block, which acts at placement and serving):

| Outcome | Meaning |
| --- | --- |
| `landed` | a new build of the upstream is in the catalogue; the channels that take it place it (at the placement pass's next look, or wait for their delay, or a manual rule) |
| `unchanged` | the catalogue holds this body of the upstream already: a channel's yank, retirement or choice stays as it is |
| `conflict` | the upstream's slot holds another body; the version is immutable within its source |
| `missing` | the upstream answered `404` (also a private upstream without the grant) |
| `rejected` | a check failed: signature, footer, format or entry point |
| `taken_back` | the version, or this body, is [taken back](#take-backs) from the upstream's source here: nothing of it lands; recorded with the source's ETag, so the next run asks conditionally and downloads nothing while the source answers the same |
| `failed` | the fetch failed (network, size, rate, the upstream's `401`/`403`), the catalogue's use could not be read, or the source's [full catalogue](#a-run-at-a-full-catalogue) refused it; retried by the next run |
| `not_asked` | a lazy mirror's cell nobody asked for, of no eager entry, never fetched: listed only with `?outcome=not_asked`, never stored |

The filter takes the outcomes above only: another (an older one, or a dry run's `would_land`) is
`400`, naming them (spec 0053 phase 4c), and so is `-outcome` before `upstream cells` prints.

Cells that leave the matrix are removed by the next run; removing an entry or a platform removes
its cells at once. A build of the upstream that no cell holds any more stays in the catalogue while
a release holds it, or until the longest delay of the channels taking the upstream's builds has
passed since it landed (so they can still place it); then the collector takes it. Its releases stay.

## Names an upstream lists

No name is reserved, in the server or in a tenant: a name an upstream lists is not held for it.
Which source a channel serves a name from is the name's source in the channel (below): the first
rule written for the name (a follow's, a placement's, an administrator's) decides, and a release
from another source is refused from then on. So another follow, or a placement by hand of another
source, can take a name an upstream lists but has not fetched yet (a lazy mirror's or a
pull-through upstream's); the upstream still fetches it into the catalogue, and the channel serves it
once an administrator switches the rule. A channel that must take a name from its upstream gets a
rule for it beforehand. In the index, an upstream release
carries `origin: "upstream"` and the upstream's name.

## A name's source in a channel

A channel serves each extension name from one **source** (spec 0031):

| Source | Its releases |
| --- | --- |
| `upstream:<name>` | mirrored by that upstream (a run, a lazy or pull-through fetch, a bundle import) and placed by the channel's rule |
| `tenant:<tenant>` | a tenant's own (spec 0053 phase 5a-3): published into the catalogue with one of its publisher keys, or uploaded by hand by a tenant administrator (the builds route, `catalogue add`); the channel's tenant's, or another tenant's (spec 0053 phase 5b-5) |

A placement keeps the source of the build it places: a build the tenant published into the
catalogue, placed in `incoming` and then in `prod`, is the tenant's own in `prod` too.

- **The first rule of a name sets its source** in the channel: a follow's (mode `follow`, a
  `source.set` event of actor `system:placement`), a placement by hand's (`manual`) or an
  administrator's.
- **Another source's release does not land:** a placement by hand of another source is refused
  with `409` (problem type `…/source`, naming the source); a mirror still fetches the name into the
  catalogue, and the channel's follow of it loses the name; a channel never asks a lazy or
  pull-through upstream for it.
- **Only the selected source's releases are served:** the index, the DuckDB routes, licences and
  usage. The others stay stored, in their state, listed to administrators with `selected: false`.
- **A channel administrator switches it** (admin on the channel, or a tenant administrator):
  `kista admin channel source <tenant>/<channel> <name> -set <source>`, or `PUT
  /api/v1/tenants/{t}/channels/{c}/sources/{name}` with `{"source": "…"}`. Any tenant's own source
  (`tenant:<tenant>`, the channel's tenant's or another's) or any upstream, whether it has releases
  there yet or not. The new
  source's releases are served at once; with a mode, the rule places what the catalogue holds of it
  at the placement pass's next look, and a lazy or pull-through upstream is asked from then on. Switching back serves the first source's releases again. `-clear` (`DELETE`) removes the
  source: nothing serves the name until a rule names a source again (a follow takes it, an
  administrator sets one, or a placement by hand writes the `manual` rule).
- **A slot is its source's:** two sources may release the same version of a name in one channel,
  even the same body; each release is its source's, and a switch serves the selected one's.
- **A rule naming a removed source counts as none** (an upstream removed): a miss
  of the name is offered to the channel's lazy and pull-through follows, and the name goes to the
  first follow set that offers it (one whose source has a build of it the channel can serve), whose
  rule (mode `follow`) replaces the removed one's when it takes the name. A rule naming a removed
  source places nothing: its leftover builds (a version waiting for the channel's delay, the rest of
  a version the channel holds) stay in the catalogue. Nothing is transferred: the removed source's
  releases keep their source. The new rule records the removed source it replaced, and the channel
  serves that one source's releases (listed as `selected`; the sources listing names it as
  `serving`, with its current version) while the rule's new source has never had a current release
  of the name, also while its build waits for the channel's delay; the new source's first current
  release ends that for good: a later yank, purge or take-back of it never brings the removed
  source back. A not-current placement (`-not-current`) does not end it, and is not served
  meanwhile; a private placement, or one platform's, does: the replacement is per name, not per
  platform or visibility. Only one removed source is ever served: a rule replacing a source that
  never had a current release passes on the one it replaced. A passthrough channel serves no
  replaced source: it serves nothing of the names until its new upstream places them. No licence is
  served during a replacement: licences follow the rule's source, and are served once it has a
  release (a removed source's keys count for nothing). A placement by hand of the name writes its
  `manual` rule, as where it had none. A new upstream, or one removed and added again (another
  source), takes nothing when it is added or lists a name later: its run lands its own builds
  (`landed`, not `unchanged`), and the channels that follow it take the names then. It carries none
  of the removed one's yanks or purges either: a version a channel yanked or purged from the removed
  upstream is placed again from the new one by its rules; block the body to keep it out. Nothing
  else falls back by itself: a yanked or blocked release of the selected source leaves the name
  unserved until it is active again or the source is switched.
- **Listing:** `kista admin channel source <tenant>/<channel>` (or `GET …/sources`) shows each name,
  its source, its rule's mode, the newest version of the served source the channel holds and the
  newest in the catalogue, who set it and when, the sources that have releases of it in the
  channel, the placement pass's last outcome, and (`SERVING`, its last column; `serving`) the
  removed source the rule replaced while its releases are served.

## The catalogue and a channel's rules

Every build that arrives, mirrored or published, is a build of its source in the **catalogue** (spec
0033), and channels may take it from there ([The catalogue](catalogue.md) walks through the common
tasks and the console's screens). A version is immutable within its source, a tenant's own
included: another body of a version a source has, or had (a purged build keeps its slot, below),
is refused (`409`, for every tenant; a mirror's cell is `conflict`).

**A build's lifetime is the catalogue's** (spec 0053 phase 5b-1): releases do not change it. A
tenant's own builds stay until they are [purged](#purging-a-build), after the tenant's deletion too.
An upstream's build no release holds is kept while a cell of the upstream holds its body, a channel
that would place it waits out its delay, or it is among the `catalogue.keep_landed` newest versions
of its name, platform and slot (3 by default); a removed upstream's builds are kept by none of
these, only by a release; those of an entry or a platform removed from it have no cell and are not
among the newest kept, but a channel that would place one still waits out its delay. The placement
pass's hourly sweep leaves the others to the collector (spec 0016), which also takes a
[taken-back](#take-backs) upstream build no release holds. The trim is the upstreams' only: their
bodies can be fetched again. A body that leaves (the trim, the collector, an eviction or a purge)
clears the ETag of the upstream's cells that held it, so their next run fetches it again; a cell
that refused it (`taken_back`, `conflict`, `rejected`) keeps its ETag, so a taken-back
body is downloaded once more at most, when the trim lets its landed build go.

**Room.** `catalogue.max_bytes` bounds each source's backlog
([configuration](configuration.md#catalogue)): the stored bodies of its builds that no release
holds, landed or not, and its entries' icons. A build a release holds counts nothing, nor does a
purged build's tombstone. An arrival that does not fit first evicts the upstream's trimmed builds
(neither landed, released nor taken back), least recently used first, then is refused (`429`,
`catalogue-full`). A tenant's own source makes room by purging builds no release holds; an
upstream's as [a run at a full catalogue](#a-run-at-a-full-catalogue) says. An administrator's
`catalogue add` is not bounded.

A channel takes from the catalogue by its **rule** for each name: the source above, and a **mode**
an administrator gives it.

| Mode | What the channel takes |
| --- | --- |
| `auto` | each new version of the source, per DuckDB version and platform it serves: the newest the cell has not had (a version yanked or purged there is not placed again, nor one older than what the cell had) |
| `manual` | no new version by itself; the versions it holds are completed: a build of one for another DuckDB version or platform the channel serves, made later, is placed too |
| `follow` | a rule a follow wrote (below): as the follow's mode (`auto` or `manual`) while the channel follows the source, as `manual` once it no longer does |

Every rule has a mode.

- **Choosing**: `kista admin channel source <tenant>/<channel> <name> -set <source> -mode auto`
  (or `-mode` alone to change the mode), or `PUT …/sources/{name}` with `{"source": "…", "mode":
  "auto"}`. A new rule set without a mode is `manual` (in a passthrough channel, `follow`). The
  tenant's own source (`tenant:<tenant>`) takes `auto` rules as any source: a channel taking it
  automatically places whatever the tenant's publisher keys publish and its administrators upload,
  after its delay. A passthrough channel's rules name its one upstream; its follow writes them.
- **Visibility**: a placement serves a build as its source gives it now, never wider: a mirror's as
  its upstream is now (private while the upstream is private or removed), a publication's as it
  arrived; and a version private in a channel stays private in the slots a `manual` rule completes. A
  release is public only if its build is, unless the build's source is the tenant itself (spec
  0053: another tenant's private build is released private); the credential or bundle a mirror's build came through is a
  ceiling besides (`allow_public`). Making a release private no longer makes its build private.
- **The placement pass** runs every minute on one replica per channel for the follows and rules
  whose source has builds since its last look that the channel serves (a DuckDB version of the
  channel's) and has no release of, at once for the arriving source's follows and rules when
  something arrives (a run, an import or a fetch placed what it places at once, a publication), and
  every hour for all of them; adding a DuckDB version to a channel makes it look again. It looks
  at [`catalogue.placement_workers`](configuration.md#catalogue) channels at once (4). A failure (a
  slot holding another body, a block) is the rule's last outcome. A passthrough channel's one follow
  is placed by it too, but never while its upstream does not fit it (private, lazy): what arrived
  meanwhile is placed once it fits again, with the upstream's visibility then. It skips suspended
  and deleting tenants. What an upstream brings is placed at once besides, by the same rules, in the
  passthrough channels that follow it (when its run or import ends) and in the channel a lazy or
  pull-through fetch was asked from; the pass places it everywhere else, its next look keeping its
  records. A tenant's own publication is placed at once in that tenant's channels, in the others by
  the pass.
- **A mirror under a `manual` rule** fetches a new version into the catalogue without placing it:
  the build waits there, kept as [its lifetime](#the-catalogue-and-a-channels-rules) says, for a
  placement by hand. A lazy or pull-through fetch under such a rule lands too, and the request
  misses.
- **Placing by hand**: `kista admin release place <tenant>/<channel> -name <name> -source <source>
  -version <v>`, or `POST …/channels/{c}/extensions/{ext}/releases/place` with `{"source": "…",
  "version": "…"}` (see [Publishing](publishing.md#placing-from-the-catalogue)). A placement by hand
  is the manual rule (spec 0053): where the name has none, or one naming a removed source, its
  release writes it. A [taken-back](#take-backs) version is placed by no one (`409`, problem type
  `…/withdrawn`). A holder of
  `promote` who does not administer the channel places only a version live in the channel's previous
  channel of the [order](administration/tenants-and-channels.md#the-channels-order), which must serve
  the name from that source, private where it is private there.
- **Following a whole source**: `kista admin channel follow <tenant>/<channel> <source> [-mode
  auto|manual]`, or `PUT …/channels/{c}/follows/{source}` with an optional `{"mode": "auto"}` or
  `{"mode": "manual"}` (a channel administrator; any upstream, or any tenant's own source,
  `tenant:<tenant>`, its own or another's; a passthrough channel's one follow is its upstream's). An
  upstream is in no channel (spec 0053 phase 4d): any channel of any tenant may follow it, each
  taking its builds as its own rules say. A follow has a
  mode as a rule has
  (spec 0053): `auto` (a new follow's default) places each new version, `manual` takes the names and
  leaves their versions to be placed by hand. The same command or `PUT` with another mode changes it
  (without one, a follow keeps its mode); the follow keeps its place in the order, and the placement
  pass looks at it and its rules again at once (`follow.set` with `mode` and `before`). The follows'
  answers, `channel follow`'s table and the console show each follow's mode. Every name of the
  source the channel has no rule for is taken, its rule written with
  mode `follow`, and placed as the follow's mode says. Which source serves a name ([precedence](catalogue.md#take-the-tenants-own-builds)): a
  name with a rule stays with the source its rule names, whoever wrote the rule (an administrator, a
  placement by hand, a follow): a follow of another source loses it, and no follow takes
  it over. A name with no rule, or whose rule names a removed source, goes to the follow **set
  first** among those offering it: whose
  source has a build of it the channel can serve (it fits the channel's DuckDB versions, or its C
  API; checked, not taken back, blocked or purged); a follow offering nothing of it does not
  stand in the way of a later one.
  A name a follow loses (another rule names another source) is told once as the event
  `follow.skip` (`source`, `name`, `reason`, and the `winner`), when its source brings a new build
  of it; it is not listed (the follows' answers have no
  `skips`, and `channel follow`'s table no `SKIPPED`). A rule naming the follow's
  source takes it. A name whose rule is cleared is taken again at the follow's next look: a rule
  naming another source keeps it out. `channel unfollow` (`DELETE`) places nothing more; what it
  placed stays, its rules completing the versions they hold. Removing the source removes its
  follows, each told as `follow.clear` with the reason.
- **Reading the catalogue**: `kista admin catalogue list <tenant>` and `catalogue show <tenant>
  <source> <name>`, or `GET /api/v1/tenants/{t}/catalogue` and `…/catalogue/{source}/extensions/{ext}`
  (the catalogue's readers: the tenant's administrators, and its channels' administrators with
  their channels' rules and placements only).
- **Publishing into the catalogue only**: `POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/builds`
  (a publisher key's signed request, or a tenant administrator's upload by hand; see
  [Publishing](publishing.md#publishing-into-the-catalogue)), or `kista admin catalogue add`.
  The build, the tenant's own source's, is placed at once by the tenant's channels whose rules or
  follows take that source (spec 0053 phase 4c), another tenant's at the placement pass's next look;
  the answer's `placed` lists the tenant's channels (`catalogue add` prints it).
- **Purging a build**: [below](#purging-a-build).

### Holds

A channel's **hold** is its delay, the one delay (spec 0053): time to look at a build, or to remove
a stolen key, before an automatic placement serves it. A source has no hold, and a placement by
hand never waits.

- **A channel's hold**, set by its administrators (`kista admin channel hold <tenant>/<channel>
  <duration>`, `GET|PUT …/channels/{c}/hold` with `{"hold": "24h"}`; `0` for none): an automatic
  placement into the channel (a rule's or a follow's, an upstream's or a publication's arrival's too)
  waits until each build's arrival plus the channel's hold. Changing it applies at once, to the
  entries waiting too: lowering it lets them in sooner (the channel's own choice). A channel with a
  hold asks no lazy mirror or pull-through upstream (what they fetch would wait). A passthrough
  channel takes none.
- **What waits**: the placement pass places nothing within the channel's delay, and looks at a rule
  again when the first delay it waits for ends; then only a version newer than what the channel
  had, so an older version whose delay ends later does not overtake a newer one. A mirror's new
  version waits in the catalogue (its cell `landed`) with the rule the channel's follow wrote, and
  the pass places it when the delay ends, whatever the cell holds by then (each version after its own
  delay, older first). A placement by hand takes it at once.
- **A stolen key**: removing it with `-take-back-since <time>` (`DELETE
  …/publisher-keys/{id}?take_back_since=<RFC 3339>`) takes back every version of the tenant's own
  source it published at or after that time ([Publishing](publishing.md#a-stolen-key)); a channel's
  delay is the time to do so before an automatic placement serves its builds.
- **Reading**: a rule's `waits_until` says when its next automatic placement can happen while it
  waits for the channel's delay.

### Take-backs

A **take-back** (spec 0053 phase 5b-1) takes a version of a source out of the catalogue, with a
reason: from then on every build of it is served nowhere and placed nowhere, in any channel of any
tenant, and no build of the version arrives again from that source, for any platform or body, until
a server administrator lifts it. Versions are immutable: a fix is a new version. An upstream's
versions are the server's to take back.

| Who | Which source | Route | CLI |
| --- | --- | --- | --- |
| the tenant's administrators | its own, `tenant:<tenant>` | `POST /api/v1/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back[?type=]` | the console's **Take back…** |
| a server administrator | any: `tenant:<tenant>`, `upstream:<name>`, a removed upstream's `upstream-id:<id>` | `POST /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back[?type=]` | `kista admin catalogue take-back <source> <name> <version> -reason <text>`; the server's **Take-backs** page's **Take back…** |

```bash
kista admin -config /etc/kista/kista.yaml \
  catalogue take-back tenant:acme geo_tools 1.4.0 -reason "CVE-2026-0001"
```

```text
POST /api/v1/tenants/acme/catalogue/extensions/geo_tools/versions/1.4.0/take-back
{"reason": "CVE-2026-0001"}
```

The body is `{"reason": …}`, 1 to 400 bytes of printable text. A publisher key never takes back
(`401`): a stolen key is removed with `take_back_since` ([Holds](#holds)). On the tenant's route
the version needs a build in the source, a purged build's tombstone included (`404` otherwise); the
server's route also takes back a version that has not arrived yet, so it never arrives. An
upstream's version is the server's to take back, the upstream named by its name (`upstream:<name>`),
or by its id once removed (`upstream-id:<id>`, the `id` `upstream show` prints). A server
administrator on a tenant's route acts as its administrators.

**A take-back binds one source.** The same bytes brought by another source (another upstream of the
same repository, or another tenant publishing them) are that source's and are not taken back. To
keep a body out of a tenant's channels whatever brings it, the tenant's administrators
[block](publishing.md#blocking-a-body) it.

- **Rows.** A take-back writes one row per build of the version (its platform and body hash) and
  one for the version (platform and body hash empty), so no later build of it arrives, whether or
  not a build of it is left (purged, collected, or not arrived yet). A row has no link to a build:
  it survives the trim and a purge. Taking back a taken-back version again writes no row
  (`"already": true`): it replaces the rows' reason, who took it back and `taken_at`, and bumps
  the channels holding its releases, so they serve the new reason. A take-back the server wrote (a
  server administrator's or the CLI's) stays the server's: the tenant's route answers it
  `"already": true` with the server's reason, and changes nothing.
- **Immediate.** In one transaction, under the lock every intake of the source takes (an upstream's
  own, `kista/upstream/<id>`; a tenant's own source's, its keys' lock), every build
  of the version is marked (`state` `withdrawn`, with `withdrawn_at`) and every channel holding a
  release of one, in any tenant not being deleted, gets its release version bumped: the next
  request serves it nowhere (DuckDB's `INSTALL` of it fails); bundles leave its body out, and the
  index lists its releases as `"withdrawn": true` rows with the reason (`withdrawn_reason`).
- **Intake.** A build of a taken-back version, or a taken-back body, is refused at every intake of
  the source (`409`, problem type `…/withdrawn`), before its slot, its room and its storage: it
  evicts nothing and stores no body; a mirror's cell is `taken_back`, a dry run's too.
- **Final until lifted.** A taken-back build is placed by no rule, follow or hand (`409`,
  `…/withdrawn`); its releases stay listed, `"withdrawn": true`, are never made active, current or
  public again (`409`), and complete nothing.
- **No automatic downgrade** (the owner's decision): an `auto` rule or a follow does not go back to
  an older version by itself; the next newer version is placed as usual, or an administrator places
  an older one by hand.
- **Who is told**: a `catalogue.withdrawn` event (the source, name, version, reason, who took it
  back, the builds, the rows and how many channels it bumped) at the server and, for a tenant's own
  source, in that tenant; every other tenant whose channels hold its builds gets one without who took it back
  (actor `system:take-back`), written after the commit, at least once: the placement pass finishes
  what a crash interrupted, so a tenant may get it twice. Taken back again, the other tenants are
  told again only when the reason changed, and at most once in 10 seconds: a new reason told (or
  due) less than 10 seconds before is told by the placement pass's next sweep, once the rows have
  been quiet for 10 seconds.
- **Who reads what**: the reason goes with the mark wherever it is shown, to every reader: a
  catalogue build's and a release's `withdrawn_reason`, the index, `-/revocations`, a bundle's
  export. `by`, who took it back (or lifted it), is shown only to the source's tenant and the
  server: the server reads it as written; the tenant (its take-backs' rows, its events' `by`) reads
  its own principals' names, and a server administrator's or the CLI's as `server`.
- **Answer**: `{"source", "name", "version", "package_type" (omitted for the default), "reason",
  "rows": [...], "builds": [ids], "already"}`.

**Lists.** `GET /api/v1/tenants/{t}/catalogue/take-backs[?name=&version=&type=&cursor=&limit=]` (the
tenant's administrators: its own source's rows) and `GET
/api/v1/catalogue/take-backs[?source=&name=&version=&type=&cursor=&limit=]` (server administrators;
`kista admin catalogue take-backs [-source s] [-name n]`; the server's **Take-backs** page in the
[console](console.md), a version's rows as one line), paged by `next`. A row: `id`, `source` (by
[its form](api.md#a-sources-forms): a removed upstream's `upstream-id:<id>`, a deleted tenant's
`tenant:<name>`, so a row lifts by the source it names), `package_type` (omitted for the default),
`name`, `version`, `platform`, `body_hash`, `by`, `reason`, `taken_at` (the latest take-back's: who,
why and when go together).

**Lifting** is a server administrator's alone, per version, whoever took it back: `DELETE
/api/v1/catalogue/take-backs?source=&name=&version=[&type=]` (`kista admin catalogue lift <source>
<name> <version>`, or **Lift…** on the server's **Take-backs** page) deletes every row of the
version. A lift clears the builds' marks, bumps the channels holding their releases (served again),
and makes the source's rules and follows due, so the placement pass places what they never placed;
an upstream's cells of the name that refused the version, or held a lifted build's body, are fetched
again at its next run, so what the take-back kept out arrives (a cell that refused a body of the
source's build of another version keeps its ETag; a refused body of no build is fetched once more),
and a run's request in flight does not undo it. It is a `catalogue.lift` event, told as a take-back
is. The answer: `{"source", "name", "version", "package_type" (omitted for the default), "lifted":
[rows], "builds": [ids]}`; `400` without a name and a version, `404` when the version has no
take-back.

### Purging a build

A build no release holds may be purged, a once-released or taken-back one too: by a tenant's
administrators, its own source's (`DELETE /api/v1/tenants/{t}/catalogue/builds/{id}`; another
source's build, an upstream's included, is `404`) or a server administrator, any source's, a deleted
tenant's included
(`DELETE /api/v1/catalogue/builds/{id}`, `kista admin catalogue purge <build-id>`). A build a
release holds is `409`: "a release holds the build: yank and purge its releases first"; a tenant's
build held only by another tenant's channel (spec 0053 phase 5b-5) is "a release holds the build,
in another tenant's channel: take the version back, after which a server administrator drops its
releases". For a taken-back build the server's `?releases=drop` (`-drop-releases`) purges its dead
releases first, their slots kept. The purge
deletes the body and keeps the build's row as a tombstone, so the version stays immutable: another
body of it is refused for every tenant (`409`), and the same body published again, or fetched again
by the mirror that brought it, brings the build back. A take-back's rows survive it. Each purge is a
`catalogue.purge` event at the server and, for a tenant's own source, in that tenant.

## A remote's revocations {#revocations-from-a-kista}

A remote's removals are **never read or applied** (spec 0053 phase 5b-1, the owner's decision). A
remote kista's channel is an upstream like any repository: its yanks, blocks and take-backs are
never turned into anything here. A version removed there is simply no longer synced; what landed
from it stays (its cells may still hold it, and channels keep what they placed). To stop it here, a
tenant blocks its body or yanks its releases in its channels, and a server administrator
[takes it back](#take-backs) (an upstream's versions are the server's to take back). A later phase shows a remote's take-backs to the
mirror's administrators as marks ("taken back at the source", with the remote's reason), never
applied.

A kista still answers `GET <prefix>/-/revocations` under each signed channel's prefix (its
taken-back, blocked and yanked releases, a taken-back one with its reason;
[DuckDB's routes](duckdb.md#url-layout)) until that later phase drops it; no kista reads it. A
bundle's revocations are ignored at import, and an export writes none.

A `repository` mirror whose source answers `GET <prefix>/-/names` is a **kista remote**: the
upstream's record shows `remote_kista` (probed for a mirror with `*`). `"api": 1` is frozen on
`-/names` for its first wire major, and a next major is a new route: a source answering a higher
one **fails the run** with its reason, and nothing is read or forgotten
([Compatibility](compatibility.md)). Such a source is not taken as a kista of this wire major
either: adding `*` to the upstream is refused (`400`) with the same reason, and its record says so
(`older_than_source`: `api`).

## Passthrough channels

A passthrough channel serves DuckDB's own core files with DuckDB's own core signature, so DuckDB can
**autoload** from the tenant. Every repository DuckDB is given by URL is core-typed, and autoloading
and a bare `LOAD` trust DuckDB's core keys only; a re-signed file would not autoload.

```bash
kista admin -config /etc/kista/kista.yaml version add v1.4.1 -kind release   # once per server
kista admin -config /etc/kista/kista.yaml upstream add duckdb \
  -kind duckdb-core -platforms linux_amd64 -extensions httpfs,spatial,iceberg -public
kista admin -config /etc/kista/kista.yaml channel create acme/core -kind passthrough -upstream duckdb
kista admin -config /etc/kista/kista.yaml channel versions acme/core -add v1.4.1
```

Another channel may follow the same upstream, a passthrough one or a signed one, of any tenant: the
upstream fills the catalogue once for all of them.

```bash
kista admin -config /etc/kista/kista.yaml channel create acme/autoload -kind passthrough -upstream duckdb
kista admin -config /etc/kista/kista.yaml channel versions acme/autoload -add v1.4.1
```

Over the API, `POST /api/v1/tenants/{t}/channels {"name": "autoload", "kind": "passthrough",
"upstream": "duckdb"}` (a tenant administrator); the console's **New channel** offers the server's
upstreams that fit, from the [sources list](catalogue.md#the-sources-a-tenant-reads) (`channel create -upstream`
names one without reading it). The upstream is checked there: `duckdb-core`, an eager mirror or a
bundle-mode one, public (`400` otherwise, and for `upstream` on a signed channel; one of no such name
is "none of the server's").

```sql
SET autoinstall_extension_repository = 'http://kista.example.com/acme/core';
```

- It is at most one follow, of a `duckdb-core` upstream (spec 0053): the mirror or bundle-mode
  upstream named at its creation (or in the bootstrap, the channel's `upstream:`) is its
  follow (`follow.set`, mode `auto`, never changed); the upstream's builds land
  in the catalogue and
  the follow places them there, as any channel's (spec 0053 phase 4b), with DuckDB's signature, at
  once (it takes no delay). Community and repository binaries would never
  load from it; pull-through and a lazy mirror are refused (its callers carry no token), and so is
  another follow, removing its follow, or a rule naming another source.
  A server administrator's change of the upstream proceeds: made private or lazy, the upstream no
  longer fits, the follow stays and the channel serves nothing (fail closed) and takes nothing while
  it does not fit, each tenant whose passthrough channel follows it told `follow.unfit` (with the
  reason); made public or eager again, the channel serves again by itself, told `follow.fit`, and the
  placement pass places what the upstream brought meanwhile, public as the upstream is then. Removing its upstream
  proceeds too: the channel then follows nothing and serves nothing; the event `follow.clear` in the
  tenant says so. A passthrough channel with no follow
  (none chosen at its creation, or its upstream removed) serves once it follows a `duckdb-core`
  upstream (spec 0053 phase 4c: `channel follow <tenant>/<channel> upstream:<name>`, `PUT
  …/follows/{source}`, or its Sources tab in the console, with the checks of its creation; a tenant
  administrator's). A rule naming the removed upstream counts as none: the follow takes each name
  once its new upstream brings a build of it, and the channel serves nothing of the name until then.
  A rule an administrator points at the followed upstream keeps mode `follow`: the follow places it.
- Its releases are public and served without tokens, over `http` and `https`, `GET` and `HEAD`. A
  token is never looked at, and a miss is `404`. It has no keys and no `.well-known` file. Setting a
  release of it private is refused.
- Nothing is placed into it by hand: its one follow fills it.
- DuckDB's built-in client speaks plain `http` only and follows no redirects, so an offline autoload
  starts from an `http://` repository; the listener must accept plain http (see
  [Configuration](configuration.md)).

A passthrough channel serves every name its upstream brought, whatever the tenant's signed
channels hold. A client names the repository it installs from: the tenant's own `httpfs` in a
signed channel is installed by `INSTALL httpfs FROM <that channel>`, and autoloading takes DuckDB's
from the passthrough channel.

## `*` on a mirror of a kista {#on-a-mirror-of-a-kista}

A kista answers, under each signed channel's prefix, `GET <prefix>/-/names`: the extension names the
channel serves (a release active or deprecated, its body not blocked) in the caller's view,
anonymous callers the names with a public release, a token those it may install too
([DuckDB's routes](duckdb.md#url-layout)); a suspended tenant answers nobody.

A `repository` mirror whose source is a [kista remote](#revocations-from-a-kista), eager or lazy,
takes the entry `*` (without versions), alone or beside explicit entries: it
mirrors **everything the source channel serves to it**. A customer's own kista mirroring its
Enterest channel this way gets every extension its organisation chooses with no change of its own.
`*` on a mirror of anything else is refused (`400`, naming why).

A mirror of a kista brings no documents (reports, SBOMs) with the builds: feeds and issuers'
statements were removed (spec 0053).

**Discovery.** Each run reads `-/names`,
every page, with the upstream's credential, and keeps a name when:

- it is one a pull-through `*` would take: the name grammar, no alias;
- it is not one of the upstream's own entries.

Every name the source serves is taken (spec 0053 phase 4d): one another upstream lists, or another
source holds (a tenant's own publications), is kept too: it lands in the
catalogue, and each channel's rule of the name decides what the channel serves (a rule naming a
removed source counts as none: [A name's source in a channel](#a-names-source-in-a-channel)).

The names kept fit a room: at most 1,000 by default (`limits.ceilings.discovered_names`), and no more
than the upstream's [cells limit](#what-is-fetched) holds beside its explicit entries. The names
already kept stay, new ones fill what is left by name, and the rest are a `names` problem. The room
is decided when the names are read, and the run, the asks and the upstream's count of cells follow
it. Discovered names take room first come and keep it: while they fill the cap, an explicit entry or
a platform added to the upstream is refused for the room. When the room shrinks (a DuckDB version added to
the upstream's matrix, say), the names last by name are forgotten, and their cells and asks deleted. Only a complete
listing removes a name absent from it: a listing that failed or was cut keeps the names there are.
A name that leaves the source keeps its releases, as a removed entry's do, and its cells go. A
discovered name listed explicitly becomes that entry's, counted once. `GET /api/v1/upstreams/{name}/names` and `kista admin upstream names <name>` list them; the
upstream's record shows their number (`discovered`), and its `last_run` counts them `discovered`.

**A discovered name is a listed name**: its cells join the matrix, a lazy mirror takes asks for it,
its builds land in the catalogue and are placed by the channels' rules and follows, and its
licences are supplied as any upstream's are.
Removing `*` forgets the discovered names (their releases stay).

```bash
kista admin -config /etc/kista/kista.yaml upstream add enterest \
  -kind repository -prefix https://kista.example.com/acme-corp/prod -keys sha256:... \
  -platforms linux_amd64,osx_arm64 -extensions '*' -credential enterest
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:enterest
kista admin -config /etc/kista/kista.yaml upstream names enterest
```

## Pull-through

A `pull-through` upstream is not run. When a request on a DuckDB route of a signed channel misses,
kista offers the cell to an in-memory queue, after the answer is decided, when (spec 0053 phase 4b)
the channel's rule of the name, with a mode, names the upstream; or the channel has no rule of it
(or one naming a removed source) and the upstream is the first it follows that lists the name for
the cell, or, when none lists it, the
first whose `*` takes it (the first that lists it decides: when it does not ask, an eager mirror, a
paused upstream, nothing is offered); and:

- the caller holds a valid token with `install` on (channel, name). Anonymous callers and callers
  without the grant never cause a fetch, and every caller gets the answer it would get without
  pull-through;
- the cell is in the upstream's matrix: the request's DuckDB version (the server's registered ones,
  or its own list) and platform, and an allowlisted name or `*`. The versioned path never triggers
  a fetch;
- the cell is not in the replica's negative cache: every outcome but `landed` keeps it from being
  fetched again for `upstreams.negative_ttl` (default 1h), a failure for a minute. A cell refused by
  a [full catalogue](#a-run-at-a-full-catalogue) is remembered as a refusal: its installs keep
  failing for up to `upstreams.negative_ttl` after room is made.

The fetch lands the build in the catalogue (or finds it there: `304`, or a body already held), and
the asking channel places it at once; the other channels that take it place it at the placement
pass's next look. The client's request still misses; a later `INSTALL` finds the release. `*` on a
pull-through upstream (a mirror's is [another](#on-a-mirror-of-a-kista)) is allowed without
versions, on an upstream of any kind. It never matches an alias, a name an upstream the channel
follows lists, or a name the channel has a rule of, unless that rule names this upstream; a name
taken meanwhile is settled by the channel's rule, which the first follow to take it writes.
Limits per replica, each a [setting](configuration.md#upstreams): `upstreams.pull_queue` queued
misses (256), of them `upstreams.pull_tenant_share` an asking tenant's (32) and `upstreams.pull_caller_share`
a caller's (8); `upstreams.pull_max_per_tenant` fetches at once per asking tenant (4, never all of
`upstreams.concurrency`: at most one less, at least 1) and `upstreams.pull_tenant_per_minute` started
a minute (60); `upstreams.concurrency` fetches at once, `upstreams.max_per_host` a host;
`upstreams.negative_max` cells in the negative cache (10,000).

```bash
kista admin -config /etc/kista/kista.yaml upstream add community-pt \
  -kind duckdb-community -platforms linux_amd64 -extensions '*' -mode pull-through
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:community-pt
```

## Lazy mirrors

A mirror's matrix grows with every name, platform and DuckDB version: fifty of DuckDB's extensions on
nine platforms and three DuckDB versions are over a thousand bodies, most of which nobody installs. A
**lazy** mirror (`fetch: lazy`) lists what it may take as any mirror does, but its runs fetch only:

- the cells someone **asked** for ([The first request](#the-first-request)): a cell is (DuckDB
  version, platform, name), so a node asks for the build its own DuckDB version and platform need,
  and nothing else;
- every cell of an **eager** entry (`-eager`, `"eager": true`), fetched before anyone asks, as an
  eager mirror fetches it.

Each run keeps those cells current, conditionally (the ETag kept), as any mirror does. The other
cells are neither fetched nor recorded: `GET …/cells?outcome=not_asked` lists them, and `last_run`
counts them `not_asked`. **Sync** fetches the whole matrix once, the administrator's "fetch now",
without asking for anything, so later runs stay lazy and leave the cells only a sync fetched as they
are. A dry run, `sync -dry-run` included, covers what a scheduled run would: the asked cells and the
eager entries. A bundle export's `-sync` fetches the plan's cells besides them; a plan's cell another
fetch holds at the time fails the export, to be run again.

```bash
# DuckDB core extensions everyone may install, fetched when asked for; httpfs ahead of time
kista admin -config /etc/kista/kista.yaml upstream add core -kind duckdb-core \
  -platforms linux_amd64,linux_arm64,osx_arm64,windows_amd64 -extensions httpfs,spatial,postgres_scanner -fetch lazy
kista admin -config /etc/kista/kista.yaml upstream extension add core httpfs -eager
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:core
```

- **Switching.** `upstream fetch <name> lazy` keeps the releases there are and records an
  ask for each cell it fetched and found (a run in progress asks for its cells when it ends), so
  they stay current; `eager` makes the upstream due at once (its whole matrix).
- **Asks go** with their entry, platform, or a DuckDB version leaving the upstream's matrix.
- **One fetch of a cell at a time.** A lazy mirror's run takes each cell's lease
  (`kista/upstream/<id>/<version>/<platform>/<name>`) and skips, counting it `busy`, a cell another
  fetch holds.
- A channel with a [hold](#holds) asks nothing of its lazy mirrors: what they fetch would wait.
- Only a mirror takes a fetch mode, and a passthrough channel takes no lazy mirror at its creation
  or its follow (its requests carry no token, so no one could ask; a server administrator's turning
  a followed mirror lazy proceeds, the channel serving nothing until it is eager again:
  [Passthrough channels](#passthrough-channels)); a lazy mirror lists its names, or takes those its kista remote serves (`*`, as any mirror of a kista). The
  matrix limits count the whole matrix, lazy or not. Everything else is a mirror's: intake into the
  catalogue, licence keys, the name's source in the channel, visibility, credentials, usage and
  events.

**Compared with pull-through.** Both fetch on demand. Pull-through answers the first request `404`
and is never run, so a cell it took is never refreshed, and `*` may take any name. A lazy mirror
answers the first request `503` while it fetches, which DuckDB and kista retry; it runs on a
schedule and keeps every cell asked for current; it takes eager entries and **Fetch now**; and it
lists its names.

### The first request

When a caller holding `install` on (channel, name) misses on a DuckDB route of a signed channel, and
an active lazy mirror the channel takes the name from (its rule of the name, with a mode, names it;
or it has no rule of the name, or one naming a removed source, and the mirror is the first upstream
it follows that lists the name for the cell: spec 0053 phase 4b) lists the name for that platform and a DuckDB version of its matrix, kista records the ask (inserted when absent; its time renewed only when older than an hour, so retries
cost a read) and reads the cell's record and lease from the database, so every replica answers
alike:

| The cell | Answer on the plain path |
| --- | --- |
| a fetch holds its lease, or it was never fetched | `503` with `Retry-After: 5`: the build is coming |
| its record holds a body (another tenant's ask or a run brought it: `landed`, `unchanged`, or `failed` keeping its body) that the asking channel can still take by itself: its rule of the name `auto`, or `follow` under an `auto` follow (or no rule of the name and an `auto` follow of the mirror), and the build has no release in the channel in any state (a yanked or retired one is not placed again), is not taken back or purged for good, and the tenant has not blocked its body | `503` with `Retry-After: 5`: the request's offer places it |
| fetched, and answered something else (the upstream has no such cell, it was rejected or taken back, the fetch failed or could not start), or its build is one the channel will not take by itself (its rule of the name, or its follow, `manual`; a release of it there, yanked or retired; purged for good; blocked) | `404`, as without the mirror, at once |

So a first `INSTALL` is answered `200` or `503`, never `404`, while its build is coming or already
in the catalogue, the upstream reachable or not. The cell is then offered to the same worker
pull-through uses: a cell whose record holds a body is placed from the catalogue in the asking
channel, asking the upstream nothing (the mirror's runs keep the cell current); any other is fetched
in the background under the cell's lease into the catalogue and placed in the asking channel at
once, so the retry is served (a channel with a delay asks nothing); the other channels taking it, of
any tenant, place it at the placement pass's look, which an arrival starts at once. A lazy run that
fetches a cell because it was asked for places it in no signed channel: the asking request's retry
is answered `503` and its offer places it. A cell placed from the catalogue is not offered again
for the asking channel for `upstreams.negative_ttl`; another channel's first request of it, another
tenant's too, is offered and placed. A fetch that cannot start never records a cell that holds a
body `failed`: it keeps its body. DuckDB 2.0 retries a `503` by itself after its `Retry-After`
(eight times at most, each answer awaited 30 seconds), so the first `INSTALL` usually succeeds
within about 40 seconds ([Using kista from DuckDB](duckdb.md#install-and-load)). A failed fetch is
tried again by the next run, or by an ask after a minute; a refused or missing one, or one a
[full catalogue](#a-run-at-a-full-catalogue) refused, by an ask after `upstreams.negative_ttl`. A
cell never fetched is answered `503` for two minutes after its ask; a plain request after them opens
them again and is offered again, so a dropped offer or a stopped replica costs a client its retries,
never more. A fetch that cannot start (the repository's keys
unreadable, kista's own client refused) records the cell `failed`. The versioned path records the ask but fetches nothing (a
repository serves its current build only) and answers as before. Anonymous callers and callers
without the grant ask nothing and get the answer they would get without the mirror.

Limits: first requests share pull-through's (the queue, `upstreams.pull_queue`;
`upstreams.pull_tenant_share` waiting misses an asking tenant; `upstreams.pull_max_per_tenant`
fetches at once, never every worker; and `upstreams.pull_tenant_per_minute` a minute per asking
tenant) and its caller's share, `upstreams.pull_caller_share` waiting misses a caller
([settings](configuration.md#upstreams)), so one downstream kista's run cannot starve the tenant's
other callers, and a host gate of their own on each replica, `upstreams.pull_max_per_host` fetches a
host per asking tenant (1): one tenant's asks never hold another's back, the upstream being shared,
and a run holding the
host's slots does not hold them back (the intake's slots are shared). An offer dropped by a limit
keeps its ask: the next run fetches the cell.

**Mirroring a lazy channel.** Another kista mirroring a lazy channel, with a credential whose
principal holds `install` there, asks for each cell its run fetches: the first answer is `503`, and
its fetcher asks again after the `Retry-After`, ten times at most ([Runs and
schedule](#runs-and-schedule)), so it gets the build within its run when the fetch ends within about
50 seconds, and otherwise at its next run. Without a credential (a public lazy channel) it asks nothing, and gets only
what others asked for. A downstream kista of a lazy channel is best lazy too, or narrow in its
platforms: an eager mirror of a lazy channel asks for every cell of its matrix at every run.

## Bundle mode

A `bundle` upstream is for an air-gapped site. It is the same record as a mirror's (kind, prefix,
pinned keys, platforms, allowlist, visibility, state), but kista never contacts its source:

- it is never run, and `sync` is `409`;
- a `repository` prefix is only the source's identity: its port is not checked against egress, and
  the source's `.well-known` file is not fetched when it is added (the pinned keys are checked when
  a bundle is imported, against the file the bundle carries);
- it takes no credential (`400`, at creation and on the credential route);
- a passthrough channel takes a `duckdb-core` one.

An import fills the catalogue (spec 0053 phase 4b): each cell's build lands as the upstream's, and
when the import ends the passthrough channels that follow the upstream place what it brought; every
other channel whose rule names the upstream, or that follows it, of any tenant, at the placement
pass's next look.

Bundles are the server's: a plan names no tenant, an import fills the server's bundle-mode
upstreams, and an export takes no tenant. The site writes a plan (`kista admin bundle plan`): its
bundle-mode upstreams' cells. A bundle
carries no documents (spec 0053). A connected kista exports a bundle answering it
([Exporting a bundle](#exporting-a-bundle)), and the site imports it with
`kista admin bundle import`. [Air-gapped sites](deployment/air-gapped.md) walks through the whole
cycle, with bringing kista itself in. The upstream's record shows its mode and the last bundle
imported (`bundle_id`, `bundle_created_at`), over the API, in the console and in
`kista admin upstream show`.

```bash
kista admin -config /etc/kista/kista.yaml upstream add core -mode bundle \
  -kind duckdb-core -platforms linux_amd64 -extensions httpfs,spatial
kista admin -config /etc/kista/kista.yaml channel follow acme/core upstream:core
```

### Exporting a bundle

A bundle is made on the connected side by a kista that mirrors the plan's sources: a gateway kista
of the organisation, or a provider exporting for its subscribers. It exports what its mirrors
already fetched and verified: it fetches no extension of its own (`-sync` runs its mirrors first).

```bash
# at the site: what its bundle-mode upstreams ask for, and what they hold
kista admin -config /etc/kista/kista.yaml bundle plan -o plan.json
# on the gateway: unsigned, then signed on a machine that holds the bundle key (recommended)
kista admin -config /etc/kista/kista.yaml bundle export -plan plan.json -unsigned -o site.unsigned -sync
kista bundle sign -key bundle-key.pem -plan plan.json -in site.unsigned -o site.kbundle
# or signed as it is written, the key on the gateway
kista admin -config /etc/kista/kista.yaml bundle export -plan plan.json -key bundle-key.pem -o site.kbundle
```

The plan is validated first, and `-key` must be among its bundle keys, before anything is read. A
plan names no tenant (one that does, written by an older kista, is read, and its tenant informs
only). For each of the plan's sources:

- **Where the files come from**: the gateway's active `mirror` or `pull-through` upstreams of the
  same source (the same kind and, for a repository, the same normalised prefix), the first by name
  whose build for a cell may leave; or, when none matches, for a repository prefix
  `<serve.public_url>/<tenant>/<channel>` (an https `public_url`), that tenant's signed channel on
  the gateway. A source with neither fails as a whole ("not mirrored here"), and so does one
  whose `.well-known` file lists none of the plan's pinned keys (fetched through egress as a
  mirror's key check fetches it; an own channel's is its own). A passthrough channel is never a
  source.
- **From an upstream, the catalogue decides** (until spec 0053 phase 6c makes a bundle carry the
  index), no channel involved: each cell takes the upstream's own build of the body its cell record
  holds, with the original bytes and the signature its source made, whether a channel places it or
  not; a `conflict` cell (the source rebuilt a version the catalogue holds) takes the newest build
  the catalogue kept for the cell that may leave. A private upstream's cells, and a private build, leave only with `-private`, and nothing else
  of them is told without it; a build is not exported when it is taken back (no tenant's block
  applies: the upstream is the server's).
- **From an own channel, the release decides**: each cell takes the release DuckDB would install
  from the channel now, among the plan's versions for the cell.

| On the gateway | In the bundle |
| --- | --- |
| an upstream's build of the cell's body (an own channel: a servable release) | its file: the stored body with the signature its source made (an own channel: a signature by a key the plan pins, the serving key first) |
| that build or release, whose body the site already holds (`body_hash` in the plan: a cell that took it, or refused it as [taken back](#take-backs) while it keeps its ETag, so a lifted version's body is asked for again) | `unchanged`, no file |
| a private upstream's cell that has a record, or a private build, without `-private <prefix>` (checked first: nothing else of it is told) | `rejected`, "private on the exporting kista" |
| an upstream's build taken back, or an own channel's release of a taken-back build | `rejected`, "taken back on the exporting kista: " and the take-back's reason |
| an own channel's release yanked (a block too) or deprecated | `rejected`, "withdrawn on the exporting kista" |
| the mirror refused the cell (rejected, taken back) | `rejected`, with the mirror's reason |
| a `conflict` cell (the source rebuilt a version the catalogue holds) | the newest build the catalogue kept for the cell that may leave, as above |
| the cell missing, or never asked by a pull-through upstream; its last fetch failed with no body held | `missing` |
| a build of none of the plan's versions for the cell (an own channel: releases, but none of them) | `missing`, "no release of the plan's versions on the exporting kista" |
| the cell's body not in the catalogue as the upstream's build | `missing`, "the body is not available on the exporting kista" |
| a stored body that cannot be read (missing, or marked corrupt) | `rejected`, "the body is not available on the exporting kista" |
| an upstream's build without the signature its source made | `rejected`, "no original signature on the exporting kista" |
| an own channel's release without a signature by a key the plan pins | `rejected`, "no signature by a key the plan pins" |
| outside every exporting upstream's DuckDB versions (its own list, or the server's), platforms or allowlist; an own channel's DuckDB versions | `missing`, "outside the exporting matrix" |

Each file is checked as the import will check it (the signature with the plan's keys, the footer,
the versions); a failure is `rejected`. Nothing is re-signed. A cell carries `fetched_at`, when the
source last confirmed that body (the cell record's, kept fresh by unchanged runs; an own channel's
release time), its ETag, and `authenticated` when its build came through a credential or is
private on the gateway, so a build `-private` let out stays private at the site.

**No revocations** (spec 0053 phase 5b-1). An export writes none, whatever the plan accepts, so
a bundle is `kista-bundle/v1`; an import checks a `v2` bundle's revocations as part of its format
and never applies them.

`-private <prefix>` (repeatable) names a repository source of the plan whose private builds and
releases may leave: a credentialed or private mirror's, or an own channel's. DuckDB's kinds take no
`-private`: their private builds stay. `-sync` first runs the gateway's matching mirror-mode upstreams (a lazy
one over the cells the plan asks of its source) and waits for them; a run that fails or an upstream paused meanwhile stops the export, with no bundle. The bundle is written to a temporary file beside `-o` and linked into
place when complete, never over an existing file, readable by its owner only (`0600`: it is as
sensitive as the plan; the directory's file system must support hard links), so an interrupted export leaves nothing; it streams the stored files, read once to hash
and once to write, and needs no other disk. The command prints each source's counts, bytes, the
fingerprints its `.well-known` file lists (compare them with the site's pins to notice a rotation),
the first 20 cells not exported, and the bundle's SHA-256 as the import computes it. It exits `1`
when a source failed as a whole, after writing the bundle of the others. Exporting is a server
administrator's act, recorded as `bundle.export`. A plan discloses the site's configuration to the
gateway: its sources, allowlists, platforms, DuckDB versions and the bodies it holds.

**Licences** (spec 0021). A bundle carries licences only when the site's plan asks
(`bundle plan -licenses`, optionally `-license-holder <sub>`) and the exporter agrees
(`bundle export -licenses`). Without the flag none go, and the command says so; a plan that asks
for none gets none, with the flag or without. For each repository source the bundle carries:

- the licences for the names whose files are in the bundle (`fetched` cells) or that the site holds
  already (`unchanged`): from an upstream's source the [server rows](licensing.md#server-rows) whose
  keys are live for the entry; from a channel's source, those the channel's tenant serves, of each
  entry its own row while it counts, else the server row; a private release's name only under
  `-private`, as for its file;
- only those in force (valid, or in grace) whose key the server does not refuse
  (`licenses.refuse_keys`);
- only those of the holder the plan names, when it names one;
- at most 1,000, by name (the command says how many it left out).

The token goes as stored, and the manifest's signature covers it, with the plan's request. The
command prints each licence's name, holder and expiry: what leaves is the exporter's to see. When it carries
none although both asked, it says so (none in force for the bundle's names, of the plan's holder). A plan
that asks for licences, and a bundle that carries them, need a kista of the release that brought
licences in bundles, or a later one, on both sides:
a trial release (`v0.1.x`) refuses them, decoding plans and manifests strictly. From `v0.2.0` a plan,
a manifest and a batch may carry members a reader does not know, which it ignores; a higher `format`
is refused whole, saying which side to upgrade ([Compatibility](compatibility.md)). A bundle without
licences is the same document as before.

A plan's and a manifest's sources have a [package type](concepts.md#packages-and-package-types)
(`package_type`, spec 0034), left out for `duckdb_extension`, the type of every source today: an
extension bundle or plan is the document it was, and an older kista reads it. A source that names
`duckdb_extension` is refused. A source of a type the importer, or the exporter reading a plan, does
not know is left out by itself, with a problem: nothing of it is read and the rest is taken
([Compatibility](compatibility.md)).

### Importing a bundle

```bash
kista admin -config /etc/kista/kista.yaml bundle import site.kbundle [-upstream core] [-dry-run]
# from standard input, in a pod without a shell:
kubectl exec -i deploy/kista -- /kista admin -config /etc/kista/kista.yaml bundle import - < site.kbundle
# from the object store, after uploading with the store's own tools (they resume a broken upload):
kista admin -config /etc/kista/kista.yaml bundle import blob:default/imports/site-2026-10-16.kbundle
```

A bundle is read once, front to back, and never extracted. The import:

1. **Checks the head.** The bundle's key must be pinned in `upstreams.bundle_keys`, the manifest's
   signature must verify and the manifest must be valid. Its plan's tenant, if any, informs only.
   Any failure refuses the bundle before anything is taken in, and leaves no record.
2. **Selects the targets**: the server's active bundle-mode upstreams, or the `-upstream` ones,
   each matched to a source of the bundle by kind or by prefix. Naming an upstream that is paused,
   not in bundle mode or without a source in the bundle refuses the import, and so does a bundle
   that serves none of the upstreams. A bundle written before spec 0053 may carry
   statements: they are read through, and nothing of them is taken. A target another import or run is
   holding is `busy`. A target refuses as `stale` a bundle ordered (by `created_at`, then id)
   before the last one it imported, the same id with another manifest, and a bundle whose plan is
   older than the upstream. The last bundle is recorded on the target before its first build lands.
3. **Takes in each file** once: inflated into the spool, its size and hash checked against the
   manifest, then, for each target cell it fills, the intake of a fetched file above: the signature
   with the target's keys (DuckDB's for core and community; for a repository, those of the bundle's
   copy of the source's `.well-known` file whose fingerprints the target pinned), the footer, the
   file checks, the slot. The build lands in the catalogue (`landed`, or `unchanged`), as in a run;
   when the files are in, the passthrough channels following the target place what landed, the other
   channels taking its builds at the placement pass's next look, and a release placed `auto` becomes
   current.
4. **Records the cells without a file**: `missing`, `rejected` (with the exporter's reason after
   `bundle:`), `unchanged` (kept only when the site holds that body; otherwise `missing`), and a
   file that never came, `failed`. A cell in an outcome this kista does not know (a newer
   exporter's) is `failed` too, saying so: what the cell holds stays. Cells the bundle does not
   mention keep their records.

**No downgrade.** A cell that held a body takes another only if the bundle's copy was fetched at
its source later than the cell's (`fetched_at`); otherwise it is counted `stale` and keeps what it
holds. The cell's record keeps the newest body it held through `missing`, `rejected` and `failed`
outcomes, and a gzip entry or file that does not match the signed manifest (damaged media) is
`failed`, leaving the record as it was. Repeating an import lands nothing new (its cells are
`unchanged`), and importing the same bundle after an interruption resumes it.

**Stalls and limits.** An input that sends nothing for 5 minutes, or less than `upstreams.min_rate`
once 30 seconds of waiting have passed, ends the import; what completed stays (each build is
atomic, and what landed is placed). One file is spooled at a time: the spool (`blob.spool_dir`) needs about `blob.max_body`
free, beside what `kista serve` uses. The import ends at the tar's end-of-archive blocks. It reads
at most `bundles.max_size` of its input, from a file, standard input or `imports/` as from an
upload: a bundle past that stops, as a truncated one does.

**`imports/`.** `blob:default/imports/<name>` reads an object under the storage domain's `imports/`
prefix, `<name>` matching `[a-z0-9][a-z0-9._-]{0,127}`. kista only reads there: it never writes,
lists or deletes `imports/`, and the storage collector never touches it. Remove the object after
the import. A broken read is resumed at its offset up to 5 times.

**Dry run.** `-dry-run` runs every check, spool included, and changes no build, release, cell or
mark. It records the targets' last run (counted `would_land`) and the import record.

**Records.** Each import, dry runs included, is recorded with its manifest, bundle key, input
SHA-256 (of every byte through the tar's end) and counts per target; a `running` record whose lease
expired shows as `failed (interrupted)`. Each target's run is recorded as a run's, with `bundle`
naming the manifest; the command prints a line per target and exits `1` when a target failed, was
busy or stale, or the import stopped early (the bundle truncated, malformed or stalled; a lost
lease). Importing and `bundle reset` are a server administrator's acts, and their events
(`bundle.import`, `bundle.reset`, the targets' `upstream.run`) are the server's.

```bash
kista admin -config /etc/kista/kista.yaml bundle list
kista admin -config /etc/kista/kista.yaml bundle show <import id>
kista admin -config /etc/kista/kista.yaml bundle reset core   # clears the last-bundle mark
```

`bundle reset` lets a target take bundles older than the last one it imported again: the recovery
when a bundle carried a wrong `created_at`. It is audited (`bundle.reset`).

**Licences** (spec 0021). After the files, once the channels taking the targets' builds have placed
what landed, and when the bundle was read whole, the import takes each licence the bundle carries,
reading it once (one carried by two sources is one licence, for the targets of both). A source the import takes no target of (`-upstream`) is passed over. For
each licence:

- **The targets** (spec 0035): every bundle-mode upstream the licence's sources fill in this import
  (those that took the bundle: not `busy`, `stale` or failed) that supplies the name, as a relaying
  upstream must ([Licensing](licensing.md#licences-in-a-tenant)); the licence goes into each one's
  own entry. None: refused, `not_supplied` or `no_target`.
- **The checks**: the licence is in force (`not_in_force`), of the name it is carried for
  (`ext_mismatch`), of the holder the plan named, when it is set (`holder_mismatch`), and signed with
  a key live for the target's entry: declared by a build of it in the catalogue, as this import
  lands them, whatever the site channels' delay (`kid_untrusted`)
  ([The keys a licence verifies against](licensing.md#the-keys-a-licence-verifies-against)).
  Each target is checked on its own: one may take the licence while another refuses it.
  Licensing off at the site refuses each (`off`).
- **Replacing**: the relay's rules ([Licensing](licensing.md#licences-in-a-tenant)). It is stored
  as a [server row](licensing.md#server-rows) with source `upstream`, naming the target, and keeps
  the stored server row's visibility; every tenant whose channels serve the entry serves it. An
  administrator's import at the site is a tenant's own row: a bundle never replaces it, and it wins
  in its tenant while it counts.
- **No revocation.** A bundle may be partial: a licence it leaves out stays, and ends at its `exp`
  plus grace through the expiry pass. A bundle-mode upstream has no relay. Removing the upstream
  keeps its server rows, served nowhere.
- **A dry run** stores nothing and counts what it would: it verifies against the keys live before
  it (it places nothing), so a first import's licences need the real import.

The command prints the licences' counts (`stored`, `replaced`, `unchanged`, `refused`, per target:
a licence two targets take counts twice) and each refusal with its rule and reason, and exits `1` when the licences could not be stored at all. The
import record's counts and the `bundle.import` event carry
them under `licenses`, and the console shows them with the import.

**Provenance and visibility.** A release from a bundle records its source's URL, the manifest's
ETag and fetch time, the verifying key, `bundle` (the manifest's id) and `imported_at`. A cell the
exporting side needed a credential for (`authenticated` in the manifest) is private, whatever the
upstream's visibility, and its provenance records `credential: "bundle:<prefix>"`: it can be made
public, or placed as public, only while the upstream is public now **and** `upstreams.bundle_sources`
allows that source ([Configuration](configuration.md); spec 0053: a mirror's build is as its
upstream is now, and the bundle source's setting is a ceiling besides).

### Uploading a bundle

A server administrator who cannot run `kista admin` beside the server, nor write to its object
store, uploads a bundle over the API (or from the console: the server scope's **Bundle uploads**,
see [Console](console.md#screens)), and the server imports it. The upload comes in chunks, each
its own request, so an ingress's body limit and a broken connection are no obstacle; a broken
upload resumes with the chunks the server lacks.

```bash
T=https://kista.example.com/api/v1
F=site.kbundle
# create: the size, optionally the SHA-256 the export printed, and the import's options
ID=$(curl -sSf -X POST "$T/bundle-uploads" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "{\"size\": $(wc -c < "$F"), \"sha256\": \"<hex>\", \"upstreams\": [\"core\"]}" | jq -r .id)
# cut the chunks by the chunk size the server answered (here the default 16 MiB), each sent with
# its SHA-256 as an RFC 9530 Content-Digest; a chunk sent again after a failure is no harm
CS=16777216
N=$(curl -sSf "$T/bundle-uploads/$ID" -H "Authorization: Bearer $TOKEN" | jq -r .chunks)
for n in $(seq 0 $((N - 1))); do
  dd if="$F" of=chunk bs=$CS skip=$n count=1 2>/dev/null
  curl -sSf --retry 5 -X PUT "$T/bundle-uploads/$ID/chunks/$n" -H "Authorization: Bearer $TOKEN" \
    -H "Content-Digest: sha-256=:$(openssl dgst -sha256 -binary chunk | base64):" --data-binary @chunk
done
# when every chunk is there
curl -sSf -X POST "$T/bundle-uploads/$ID/complete" -H "Authorization: Bearer $TOKEN"
curl -sSf "$T/bundle-uploads/$ID" -H "Authorization: Bearer $TOKEN"     # state, chunks received, import_id
curl -sSf "$T/bundle-imports/<import_id>" -H "Authorization: Bearer $TOKEN"
```

- **Creating** answers the upload's `id`, the chunk size it took (`bundles.chunk_size`, 16 MiB by
  default, or less if the request asks with `chunk_size`, from 1 MiB), the number of chunks and
  when it expires. Chunk `n` (from 0) is the bundle's bytes from `n × chunk_size`. `size` is at most
  `bundles.max_size`. The server has at most `bundles.max_uploads` uploads not yet imported, and
  `bundles.max_bytes` of uploads whose chunks it keeps (`409` past either).
- **A chunk** is exactly its bytes (`Content-Length` its size), with its `Content-Digest`. It is
  spooled, checked and stored once: the same chunk sent again is a no-op, another one for the same
  number is `409`. A replica takes at most 4 chunks of one upload at once, sharing the replica's
  `blob.max_ingests` (`429` past that, with `Retry-After: 1`: send it again; the problem type says
  which, `chunks-busy` for the upload's own chunks, `ingest-busy` for the replica's ingest slots). `GET` on the upload lists
  the chunks received, so a broken upload resumes with the ones missing. A long upload outlives a
  token: refresh it as the upload goes.
- **Complete** queues the import (`202`) once every chunk is there; a second call changes nothing.
  The administrator who completes it is the import's actor. A replica imports it, as
  `kista admin bundle import` does, with the pinned bundle keys, one upload at a time on the server;
  the record is at
  `bundle-imports/<import_id>` (`import_id` shows once the record exists). Given a `sha256`, the
  chunks are checked against it first, and a mismatch imports nothing. An import stopped by a
  shutdown, by a chunk the store could not read for now, or whose targets were all busy, is queued
  again, three times at most (then it fails, `interrupted` or `busy`); `complete` on a `failed`
  upload queues it again.
- **Expiry**: an upload sending no chunk for `bundles.upload_ttl` (24 h) expires, at the latest
  `bundles.upload_max_age` (7 days) after its creation, and a failed one `upload_ttl` after its
  failure. `DELETE` aborts one not importing. The collector expires them, deletes the chunks of
  uploads imported, aborted or expired, and the objects under `uploads/` no chunk names.
- Each act is audited at the server (subject `upload:<id>`): `bundle.upload`,
  `bundle.upload_complete`, `bundle.upload_abort`, and the system's `bundle.upload_fail` and
  `bundle.upload_expire`; chunks are not.

## Private upstreams

A `repository` upstream whose channel serves private releases (another kista's private channel) needs
a token that the remote channel's tenant accepts: a JWT from one of its issuers, with its audience, for a
principal it grants `install` (see [Access](access.md)). kista obtains it without static secrets where
the platform has an identity.

The credential also reads the upstream's licences for this kista, at `<prefix>/-/licenses`, when
licensing is on: the relay stores them as [server rows](licensing.md#server-rows), served by every
tenant whose channel serves the upstream's entry ([Licensing](licensing.md)). The relay's state is
at `GET /api/v1/upstreams/{name}/licenses` and a run is asked with `POST …/licenses/sync`
(`kista admin upstream licenses <name> [-sync]`); its `license.sync` event is the server's.

A credential is **the server's**, one of two kinds in **one name space**: an upstream's `credential`
is a bare name, `[a-z][a-z0-9-]{0,31}`, and names either.

| Kind | Where it is | Who writes it |
| --- | --- | --- |
| [a file entry](#the-files-credentials) | `upstreams.credentials`, in the server's file | the operator; read at start |
| [a credential row](#credential-rows) | the database, at `/api/v1/credentials` | a server administrator; no restart |

A row is refused a file entry's name (`409`), and kista refuses to start while a name is both (a file
entry added after a row of its name): rename the entry, or remove the row with a kista whose file does
not have it. `client-key` is no credential's name: it is the route of the server's client key.

### The file's credentials {#the-files-credentials}

They are for what only the server's file can hold: the platform's identity, files mounted into the
pod, a client secret. The operator names them in `upstreams.credentials`; a
server administrator's upstream picks one by name. The database and the API hold the name only. An
entry names no tenants (a `tenants` member is refused, an unknown key): every upstream is the
server's.

```yaml title="kista.yaml"
upstreams:
  credentials:
    - name: hugr                           # [a-z][a-z0-9-]{0,31}, unique
      prefixes: ["https://kista.hugr.example/hugr/"]   # https upstream prefixes it is sent to; required
      allow_public: false                  # releases it brings may be made public
      kind: client_credentials             # client_credentials | token_file
      token_url: https://login.microsoftonline.com/<tenant-id>/oauth2/v2.0/token
      client_id: 00000000-0000-0000-0000-000000000000
      scope: api://kista-hugr/.default     # or audience: …, as the IdP wants
      client_auth: azure                   # azure | file | key_file | secret
    - name: cluster-b
      prefixes: ["https://kista-b.internal.example/acme/"]
      kind: token_file
      token_file: /var/run/secrets/kista-b/token   # read at each fetch (a projected ServiceAccount token)
```

| Field | Meaning |
| --- | --- |
| `kind: token_file` | `token_file`: an absolute path, read at every fetch. A token file: owned by root or kista's user, any read bits; nobody but the owner may write it ([Files kista reads](security.md#files-kista-reads)) |
| `kind: client_credentials` | `token_url` (https), `client_id`, `scope` or `audience`, and `client_auth` |
| `client_auth: azure` | kista's own managed or workload identity (`azure.identity`) as the client assertion |
| `client_auth: file` | `assertion_file`: a projected token read at each request; a token file, as `token_file` |
| `client_auth: key_file` | `private_key_jwt` with `key_file` (ZITADEL's JSON, or PEM with `key_id`); `assertion_audience` the JWT's `aud` (default `token_url`). The key file is a secret file |
| `client_auth: secret` | `client_secret_file` or `client_secret_env`: the last resort. The file is a secret file |
| `allow` | CIDRs with ports where the token endpoint lives, beside `egress.allow` (`client_credentials` only) |

```bash
kista admin -config /etc/kista/kista.yaml credential list            # the file's entries, then the rows
kista admin -config /etc/kista/kista.yaml upstream add hugr -kind repository \
  -prefix https://kista.hugr.example/hugr/prod -keys sha256:3f9a… \
  -platforms linux_amd64 -extensions tresor -credential hugr
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:hugr
```

- An upstream may name a file entry only when its prefix starts with one of the entry's prefixes.
  `duckdb-core` and `duckdb-community` upstreams refuse a credential.
- The token is sent in `Authorization: Bearer` to that prefix only, never on a redirect, never in a
  log line, a cell, an event or an answer.
- A token is cached until a minute before it expires (or half its life when that is shorter), and
  fetched again once on a `401`; a refused token younger than 30 seconds is kept, so an upstream
  refusing every token costs one token request in 30 seconds.
- **Visibility**: a public upstream takes a credential only when the credential sets `allow_public`
  (`400` otherwise), a file entry or a row alike. Releases a credentialed upstream brings are private
  unless the credential, as it is at the time, sets `allow_public`. Making such a release public, or
  placing it as public, is refused unless the upstream is public now **and** the credential, as it is
  now, allows it (spec 0053: a mirror's build is as its upstream is now; `allow_public` is a ceiling).
  A credential removed since allows nothing, and a row made after a build arrived allows nothing of
  that build: it came through another credential of the name. So a row removed and added again (a
  prefix change is one) strands the builds that arrived before it: they stay private, and making
  one public is refused, `409`, `the release came through credential <name> before its row was made`.
  A file entry has no such bound: an entry of the name allows what arrived before it.
- **Failures**: the upstream's `401` or `403` is a `failed` cell with the detail
  `upstream.auth: the upstream answered <status>`; a removed credential gives
  `upstream.auth: the credential is not configured for this upstream` until an administrator picks another. The IdP refusing kista's own client
  (`invalid_client`) is logged as an error and fails the run.

### Credential rows {#credential-rows}

A server administrator connects a private upstream without the server's file and without a restart:
a **credential row**. It is an OAuth 2.0
`client_credentials` login with one client authentication, `private_key_jwt`, and it holds **no
secret**: its assertion is signed by the server's one [client key](signing-keys.md#the-client-key),
the setting `upstreams.client_key`, whose public key the token endpoint registers for the client.
Without a client key no row is written (`400`), nor changed but for its `allow_public`. Write a row
on the console's server **Credentials** page (**+ Credential**, and a row's **Change…**, **Remove…**
and **Check now**; the page shows the client key's public key too), over the API, with the CLI, or in
the bootstrap section; **New upstream** makes one from a source's [paste block](#the-paste-block).

```bash
# the public key the token endpoint registers for the client
kista admin -config /etc/kista/kista.yaml credential client-key
kista admin -config /etc/kista/kista.yaml credential add enterest \
  -token-url https://enterest.example/oauth2/token -client-id sa-0b6f... \
  -prefix https://enterest.example/acme
kista admin -config /etc/kista/kista.yaml credential check enterest     # one token request, now
kista admin -config /etc/kista/kista.yaml upstream add hugr -kind repository \
  -prefix https://enterest.example/acme/prod -keys sha256:3f9a… \
  -platforms linux_amd64 -extensions tresor -credential enterest
kista admin -config /etc/kista/kista.yaml channel follow acme/prod upstream:hugr
```

The same over the API:

```bash
A=https://kista.example.com/api/v1
curl -H "Authorization: Bearer $TOKEN" $A/credentials/client-key | jq -r .public_key
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' $A/credentials -d '{
  "name": "enterest",
  "token_url": "https://enterest.example/oauth2/token",
  "client_id": "sa-0b6f...",
  "prefix": "https://enterest.example/acme"
}'
curl -X POST -H "Authorization: Bearer $TOKEN" $A/credentials/enterest/check
```

| Member | Rule |
| --- | --- |
| `name` | `[a-z][a-z0-9-]{0,31}`, unique, no file entry's (`409`) and not `client-key`; an upstream names it by it |
| `token_url` | an `https` URL with a host: no user info, **no query, no fragment**, no `..`; no percent-encoding in the host; at most 1,024 bytes. Write it in the form the provider itself gives (the assertion's `aud` is this text, byte for byte). `http` to a loopback address or `localhost` only in the dev profile with `egress.allow_loopback_http` |
| `client_id` | printable ASCII without a space, 1 to 255 bytes |
| `scope` | optional: scope tokens (RFC 6749) separated by single spaces, at most 1,024 bytes |
| `audience` | optional: printable ASCII without a space, at most 255 bytes |
| `prefix` | the one `https` prefix its token is sent under: no user info, query, fragment or `..`, at most 1,024 bytes. Set at creation and never changed: another prefix is another credential |
| `allow_public` | whether what it brings may be made public (see Visibility above); `false` by default |

There is no `kind`, no `client_auth`, no file, no `tenants` and no `assertion_audience`: an unknown
member is refused. The server holds at most `limits.ceilings.credentials` rows (100 by default); a
start warns when it holds more (a ceiling lowered under them).

**From the bootstrap.** A first start can write rows: the [bootstrap](configuration.md#bootstrap)
section's `credentials` take the members above, are checked when the configuration loads as the
`POST` checks them (a file entry's name, and a section without `upstreams.client_key`, are refused
there), and are made as the bootstrap's actor (`system:bootstrap` in `serve`, the OS user in `kista
admin bootstrap`) before the section's upstreams, which may name them; a row of the name with the
same members is left alone, one with others is refused. **A row is made once**: a credential changed
in the section afterwards changes no row (`serve` logs that the section changed,
`changed=credentials`); change the row with `credential set` or the `PUT` (a prefix does not change:
remove the row and add another), then `kista admin bootstrap -accept`. The section below names no
tenant: on a single-tenant server (the default) its `channels` are the server's tenant's; a
multi-tenant server's section names `tenant.name`.

```yaml
upstreams: { client_key: "azure:kista-client/<version>" }
bootstrap:
  credentials:
    - { name: enterest, prefix: "https://enterest.example/acme", token_url: "https://enterest.example/oauth2/token", client_id: "sa-0b6f…" }
  upstreams:
    - { name: hugr, kind: repository, prefix: "https://enterest.example/acme/prod", keys: ["sha256:3f9a…"], credential: enterest,
        platforms: [linux_amd64], extensions: [ { name: tresor } ] }
  channels:
    - { name: prod, kind: signed, key: "azure:kista-channel/<version>", follows: [ { source: "upstream:hugr" } ] }
```

- **No adoption.** A row is not added while an upstream names its name already (a file entry, or a
  row, removed since): `409` naming the upstreams. Clear their credential first, then name the row;
  a start warns about upstreams whose credential names neither a file entry nor a row.
- **The assertion** is RS256, `iss` and `sub` the client id, a minute's life, a fresh `jti`, `kid`
  the 64 hex digits of the client key's fingerprint. **`aud` is always `token_url`**: one key signs
  for every row, so an endpoint that receives an assertion cannot use it at another.
- **Which identity providers fit.** The rule: the provider takes `private_key_jwt` (RFC 7523) for
  the `client_credentials` grant with an RS256 key, accepts `aud` equal to its token endpoint's URL,
  and finds the key either by a `kid` the client chooses (register the public key under the
  fingerprint's 64 hex digits) or by trying every key registered for the client. A kista source's
  own token service, and providers that let a client upload a public key or a JWKS under its own
  `kid` (Keycloak, Okta, Auth0 and Microsoft Entra ID with an uploaded public key are of this
  kind; check `aud` against the provider's documentation), fit. A provider does not fit when it
  assigns the key id itself and requires it as `kid` (ZITADEL's service-account keys), when it
  wants its issuer or another value as `aud`, or when it identifies the key by a certificate
  thumbprint (`x5t`) and not by `kid`: such a provider takes a
  [file entry](#the-files-credentials) with `key_file`, which has `key_id` and
  `assertion_audience`.
- **Where the token goes**: only to an upstream whose prefix is under the row's `prefix`, never on
  a redirect.
- **Where the request goes**: the token endpoint is reached through the tenants' egress client, as
  an upstream is: its [address rules](#egress), port 443 or a port of `egress.allow`, never the
  deployment's own host, no redirect, and [`egress.hosts`](#the-host-list) when enforced. A
  `token_url` or a `prefix` on a host off the list is `400` `egress-host` at the write; at a token
  request the dial decides again. An identity provider on a private address needs `egress.allow` in
  the server's file: a row has no `allow` of its own.
- **The answer is bounded.** An `access_token` over `upstreams.token_max_size` (16 KiB) is no
  token; a token is cached no longer than `upstreams.token_max_life` (1 h), whatever `expires_in`
  says. Nothing of the answer is kept but the token, the status and an OAuth error code of
  lowercase letters and underscores, at most 64 bytes.
- **Tokens** are cached per replica, one source per row: until a minute before the end, one request
  at a time, a failure given back for 30 seconds. A changed row asks for a new token with its new
  members, but the 30 seconds of a failure hold through any change. The budget belongs to the
  credential's **name**, not only to the row: a row rewritten in a loop, or removed and added again,
  costs one token request in that while, and a new row does not start its back-off anew. A replica
  remembers at most `limits.ceilings.credentials` names, each until 30 seconds after its last
  request. A token request, once started, ends by itself: a caller that goes away does not erase its
  record. A holder of a row (a run that resolved it) reads it again before it asks for a token: a row
  changed since asks with its new members, and one removed, or removed and added again, brings it
  none.
- **A change** (`PUT`, with `If-Match`) states every member the `POST` takes (`token_url`,
  `client_id`, `prefix`, and `scope`, `audience` and `allow_public` when they are to stay; one left
  out is cleared, `allow_public` false). What a `GET` adds (`origin`, `kind`, `used_by`, the
  `created_*` and `changed_*` members, `etag`) is not sent back. **`kista admin credential set`**
  differs: it reads the row and keeps every member a flag leaves out (`-scope ''` and `-audience ''`
  clear theirs, `-allow-public=false` clears `allow_public`), then writes the whole row with the
  version it read. A change of `allow_public` alone needs no client key. **A removal** is refused,
  `409` naming them, while an upstream names the row. A file entry's name is read at
  `GET …/credentials/{name}` (and by `credential show`); a `PUT`, a `DELETE` or a check of it is
  `409`: it is the file's.
- Each write is a server event: `credential.add`, `credential.change` (with `changed`, the members
  that moved) and `credential.remove` ([Observability](observability.md)); no tenant is told: the
  upstreams that name a row are the server's.

**Check now.** `POST /api/v1/credentials/{name}/check` answers what a token request for a row
brought, `200` whatever the outcome; a token it obtains is cached for use. It asks the endpoint now,
unless the endpoint was asked for this credential's name within the last 30 seconds (or a failure's
30 seconds still run): then it answers that request's outcome from memory, **and says so**. A failed
check does not drop a cached token that is still valid. `kista admin credential check <name>` prints
the same members and exits `1` unless the outcome is `ok`; it runs in a process of its own, which
remembers no earlier request, so it asks the endpoint.

| Member | |
| --- | --- |
| `outcome` | below |
| `status`, `error` | the endpoint's status and its OAuth error code, when there was an answer |
| `checked_at` | when the endpoint was asked (RFC 3339). Absent only when it never was |
| `retry_after_seconds` | present when **no request was made for this check**: the answer is the one of `checked_at`, whatever was written to the row since, and a check asks again after this many seconds. Absent: the endpoint was asked now |
| `clock_skew_seconds` | only with the outcome `clock`: positive when this server's clock is ahead |
| `key_state` | only with the outcome `key`: `missing` or `changed` |
| `host` | only with the outcome `egress-host` |

So after a failure, a correction (`PUT`) and a second check within 30 seconds, the answer is still
the failure, with `retry_after_seconds`: the corrected row is tried when they have passed.

```json
{ "outcome": "clock", "status": 401, "error": "invalid_client", "clock_skew_seconds": 42 }
```

| `outcome` | When | What to do |
| --- | --- | --- |
| `ok` | a token came | - |
| `client` | `invalid_client` or `unauthorized_client` | register the client key's public key at the token endpoint, or correct the client id |
| `clock` | the same, and the answer's `Date` is more than 30 seconds from this server's clock (`clock_skew_seconds`, positive when this server is ahead) | set this server's clock |
| `denied` | `access_denied`, or a `403` | the client is known and may not have a token: at the source, give it the channels |
| `egress-host` | the endpoint's host is off `egress.hosts` (`host`) | the server's operator lists the host |
| `unreachable` | no connection, TLS, a timeout, an address egress refuses, the deployment's own host | the address, or `egress.allow` |
| `no-token` | any other answer, a token over the size (`status`, `error`); without `checked_at`: the names are over the budget and nothing was asked | the endpoint's answer, or wait `retry_after_seconds` |
| `key` | the client key is `missing` (no `upstreams.client_key`; the key gone from its source or refused by it; or not opened yet, its key source failing since the start) or `changed` there since it was opened (`key_state`) | a key not opened yet opens once its source is back, with no restart (a refused one is asked for again 30 seconds later); otherwise the server's operator sets or restores the key, and restarts |

**In use**, the same outcomes are what a run, a lazy mirror's cell and the licence relay's result
say:

| Outcome | A run | A lazy cell, the licence relay |
| --- | --- | --- |
| no credential of the name, or a prefix it does not cover | cells fail with `upstream.auth: the credential is not configured for this upstream` | the same |
| `client`, `clock`, `denied` | the run fails with the class `credential`; its reason is `upstream.auth: the client is refused (<outcome>)` | `upstream.auth: the client is refused (<outcome>)` |
| `key`, `no-token`, `unreachable` | cells fail with `upstream.auth: no token (<outcome>)` | `upstream.auth: no token (<outcome>)` |
| `egress-host` | cells fail with `egress-host: <host>` | `egress-host: <host>` |

The console's upstream page says each outcome in words, with what to do, under the last run's reason
and beside a cell's detail.

A row whose client is refused (`client`, `clock`, `denied`) is the configuration's, logged as an
error once a run, as a file entry's is; any other outcome may pass, and is a warning once a run. A
failed read of the database behind a credential is none of these: the cell, or the relay's result, says `credential: the
credential could not be read` and the cause is in the server's log.

**What the operator sees.** `GET /api/v1/credentials`, for server administrators, lists the file's
entries (their name, kind, prefixes and `allow_public`, never their settings; `origin: file`) and
the rows (every member, none a secret, and `used_by`, the upstreams that name each, `[{"upstream":
"<name>"}]`; `origin: row`), by name. `kista admin credential list` prints the same in two
tables, each row with its prefix, its token endpoint's host, `allow_public` and the upstreams that
name it; `credential show <name>` prints one. The console's **Check now** shows a check's outcome in
words; the checks it shows are the page's own, as no check is stored.

### The paste block {#the-paste-block}

A source prints, for one of its channels, a block to paste into the console's **New upstream**: one
JSON object.

```json
{"prefix": "https://repo.example/acme/prod", "keys": ["sha256:3f9a…"], "token_url": "https://repo.example/oauth2/token", "client_id": "sa-0b6f…"}
```

| Member | |
| --- | --- |
| `prefix` | required: the channel's `https` address, `https://…/<tenant>/<channel>` (a single-tenant source's short form, `https://…/<channel>`, too), the upstream's prefix |
| `keys` | required: one or more key fingerprints, `sha256:` and 64 lowercase hex digits each, the channel's active and trusted keys, which the upstream pins |
| `token_url`, `client_id` | both or neither: the source's `https` token endpoint and the client it registered for this kista's client key, when the source is its readers' identity provider too |
| `v` | optional: the block's version. Left out, it is 1; a later one (an integer above 1) is refused ("upgrade this kista, or ask the source for a v1 block"), and any other value too ("`v` is 1 or left out"). A source prints none |

Any other member is ignored, so a source may print more; a member that is `null` counts as left out.
Each value is trimmed of spaces around it. The form takes at most 64 KiB. The block never names a
credential: the name is this kista's own.

**Through the console**, for a source's private channel:

1. On the server's **Credentials** page, copy the client key's public key; the source registers it
   for a client, and prints the block with that client.
2. In the server's **Upstreams**, **New upstream**: paste the block under **Paste block** and
   **Fill**: the source becomes another repository, its prefix and pinned keys the block's. Name the
   upstream and choose the rest. With `token_url` and `client_id` in the block, the form reads the
   server's credentials and:
   - names **the block's row**: a credential row with the block's `token_url` and `client_id` whose
     prefix covers the upstream's (the same host and port, the upstream's path the row's or under it;
     of several, the longest). No row is made. When the upstream's new releases are public and the row
     does not allow public releases, the form says the server will refuse it;
   - makes **no row** when the rows of the block's client at that endpoint's host (the block's
     `client_id`, and a `token_url` on the same host, whatever its path or the way the host is
     written) all have their prefix on another host: a row made from the block would send that
     client's tokens to this prefix's host too. The form says so and adds nothing; if that is meant,
     make the row with **+ Credential** on the **Credentials** page, then **Fill** again. A row of
     that client already on this prefix's host sends its tokens here: then a row is made. The block's
     row above is matched exactly, since the token endpoint signs its `aud` byte for byte;
   - otherwise **makes a row** (`POST /api/v1/credentials`: the block's `token_url` and `client_id`,
     the upstream's prefix). It is named as the upstream when that name is a credential's
     (`[a-z][a-z0-9-]{0,31}`), not `client-key`, and no row or file entry has it; otherwise the form
     asks for a name. **Allow public releases** is the row's, off unless checked: a public upstream
     needs it checked, or its releases made private.
3. **Add** shows each step: the row made (or named), the upstream naming it, and the row's check (the
   card is shown at once, the check pending in it). A `409` for the row (a file entry's name, a row's,
   or upstreams naming the name already, listed) is shown, nothing else is made, and the form asks for
   another name. An upstream that fails leaves the row, and the form says so: the prefix and the
   visibility it was made for are then fixed, and the next Add names it and makes no other. **Fill**
   again, or another source kind or mode, starts over and says once that the row stays (unless it is
   then the block's row, named). A row no upstream names does nothing; remove it on the
   **Credentials** page if it is not wanted.
4. Until the check says a token came, the upstream's runs get none (the outcomes above). Which
   channels follow the upstream is theirs: a channel's Sources tab.

A block without `token_url` and `client_id` fills the prefix and the keys alone: name a credential in
the form's **Credential** field when the channel is private. A bundle-mode upstream takes no
credential.

## Egress

Every outbound request kista makes for its upstreams and tenants (upstream fetches, issuer discovery and JWKS,
token endpoints) goes through one client with an SSRF guard:

- Only global unicast addresses are dialed, checked on the connection actually made, so DNS
  rebinding cannot slip past. Private, loopback, CGNAT, link-local, multicast, documentation and other
  special-purpose ranges are refused, including IPv4 embedded in IPv6 forms. Cloud metadata addresses
  (`169.254.0.0/16`, `fe80::/10`, `168.63.129.16`, `100.100.100.200`, `fd00:ec2::/112`) are refused
  even when allowlisted.
- `https` only, port 443 unless an allowlist entry names other ports; no user info in URLs; no
  redirects; the deployment's own `serve.public_url` host is refused.
- No proxy from the environment.

```yaml title="kista.yaml"
egress:                      # file-only
  allow:                     # private networks that may be reached: CIDRs, never host names
    - cidr: 10.20.0.0/16
      ports: [443, 8443]     # empty: 443
  proxy: http://proxy.internal:3128   # optional; kista resolves and checks the target itself
  ca_file: /etc/kista/internal-ca.pem # optional: trust only this CA bundle
  timeout: 10s               # per request for JSON fetches; 1s..60s
  allow_loopback_http: false # plain http to loopback; profile dev only
```

Through `proxy`, kista asks the proxy to `CONNECT` to the address it checked, so the proxy cannot be
used to reach a refused address. Errors are one message per class (refused, cannot connect, status,
too large) with the host only, so adding an upstream or an issuer is not a port scanner. Upstream
file downloads use `upstreams.fetch_timeout` and `upstreams.min_rate` instead of `egress.timeout`.

### The host list

With `egress.hosts_enforce: true`, the tenants' client fetches only from hosts on `egress.hosts`
(spec 0044; see [Configuration](configuration.md#egress)). Both rules apply: the host's name is
checked first, before DNS, any connection or a request to the proxy; a listed host then meets every
address rule above, on every address it resolves to. Ports stay with `egress.allow`: a listed host
on a public address is still dialed on 443 only. A `duckdb-core` upstream is fetched from
`extensions.duckdb.org` and a `duckdb-community` one from `community-extensions.duckdb.org`, which
are not listed implicitly: an operator who turns the list on lists them.

```yaml title="kista.yaml"
egress:
  hosts_enforce: true
  hosts: [extensions.duckdb.org, community-extensions.duckdb.org, repo.example.com]
```

A host off the list:

- **upstream add** answers `400` with the problem type `egress-host`, naming the host (the prefix's,
  or the kind's built-in one), checked before any fetch. A bundle-mode upstream contacts nothing and
  is not checked;
- **a run** fails before its cells: `last_run.error` is
  `the run failed: egress: refused: <host> is not on this server's egress host list`, the `upstream.run` event's
  `error` is `egress-host`, no cell record is touched, and the run counts as failed (the next one is
  at the next interval). Adding the host and restarting is enough;
- **a lazy mirror's** first request records the cell `failed` with that error as its detail, and
  DuckDB is answered `404` (its retry after the first request's `503`), as for any fetch that cannot
  start;
- **a pull-through** miss is answered as any miss, and nothing is recorded;
- **a bundle export's** read of a source's `.well-known` fails that source, naming the host.

The licence relay checks the host too, before asking for a token (see
[Licensing](licensing.md)).

Upstream changes, runs, the builds they land and rejected cells are recorded as events
(`upstream.add`, `upstream.change`, `upstream.run`, `catalogue.arrival`, `upstream.rejected`, ...;
the placements `release.place`; see [Observability](observability.md)).
