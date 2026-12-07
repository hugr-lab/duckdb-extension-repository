---
title: Command reference
---

# Command reference

`kista` is one binary with six command groups and a version command:

| Command | What it does |
| --- | --- |
| `kista serve -config <file\|env:NAME>` | runs the repository server |
| `kista ext inspect` and `kista ext verify` | read an extension file on disk; no config, no database |
| `kista bundle keygen\|keys\|sign\|inspect` | bundle keys and bundles ([Bundles](#kista-bundle)); no config, no database |
| `kista repo index` | writes a static repository's index ([kista repo](#kista-repo)); no database, a config only for a key source |
| `kista duckdb core-extensions\|community-extensions` | prints the extension names DuckDB owns ([kista duckdb](#kista-duckdb)); no config, no database |
| `kista admin -config <file\|env:NAME> <command> ...` | the server administrator's CLI |
| `kista version` | prints kista's own version |

Build it with `make build` (writes `bin/kista`) or `go build ./cmd/kista`.

## How the CLI reaches kista

`kista admin` does not call the HTTP API. It loads the same configuration file as `kista serve`
(with the same `KISTA_*` environment overrides), opens the database itself and calls the same
service layer the API calls. So:

- run it as the service's OS user, on a host that can reach the database (and, for the commands
  that touch bodies, the blob storage and the key sources);
- it acts as a **server administrator** with every right. The actor recorded in events and key
  history is `os:<uid>:<user name>`;
- every successful change prints a one-line record to stderr, such as
  `admin tenant create acme by os:1000:kista`. The audit event is written to the database as for an
  API call (see [Observability](../observability.md));
- it works with or without a running `kista serve`. A running server sees changes at its next
  request, because every change bumps a version counter that the server's caches check.

Some commands only record a request: `upstream sync` and `feed sync` mark a run as requested, and a
running `kista serve` takes it. Without a server, nothing runs.

:::warning Migrations
`kista admin` opens the store with the configured `store.migrate`. With the default `auto`, **any**
`kista admin` command run with a newer binary applies that binary's pending migrations first. See
[Upgrading](upgrading.md).
:::

## Conventions

- `-config <file>` (or `-config env:NAME`, a variable holding the YAML: [Configuration](../configuration.md#the-file)) comes **before** the command: `kista admin -config /etc/kista/kista.yaml tenant list`.
- A command's own flags may come before or after its positional arguments.
- Flags take one dash (`-force`); Go's flag parser also accepts two (`--force`).
- `<tenant>/<channel>` addresses a channel, such as `acme/prod`.
- Lists print an aligned table with a header row. Timestamps are UTC, RFC 3339.

**Exit status** of every `kista admin` command:

| Status | Meaning |
| --- | --- |
| `0` | done |
| `1` | refused or failed; the reason is on stderr after `kista admin:` |
| `2` | usage error (unknown command, missing argument or flag); the usage text is printed to stderr |

A command may also print **warnings** on stderr, one per line after `kista admin: warning:
<tenant>:`, without changing its exit status: advisory notes about what it did, which went through.
Today they are licence warnings (spec 0035 phase 2): an entry holding a licence served publicly, from
`license import`, `license public`, `release add`, `release public`, `release place`,
`release promote`, `channel source`, `bundle import` or `bundle export -sync` (the upstream runs it
makes) ([Licensing](../licensing.md#public-serving-of-licensed-entries)). A warning not written
(best effort) is logged on stderr instead.

`kista admin help`, or `kista admin` with no command or without `-config`, prints the usage text and
exits `2`.

## kista serve

```bash
kista serve -config /etc/kista/kista.yaml
```

Runs the server until `SIGTERM` or `SIGINT`. Logs are JSON lines on stdout. At start it logs its
version, the Go version and the platform; with `profile: dev` it also logs a warning. Exit status:
`0` after a clean shutdown, `1` when the configuration cannot be loaded or the server fails, `2` on
a usage error, and the signal's status after a second signal (below). What it serves is in
[Configuration](../configuration.md) and [Using kista from DuckDB](../duckdb.md).

On `SIGTERM` or `SIGINT`:

1. `/readyz` fails, and kista waits `serve.drain_timeout` (5 seconds by default), so load
   balancers stop sending.
2. The listeners shut down. Downloads still running after `serve.shutdown_timeout` (30 seconds by
   default) are aborted.
3. The background runners (re-signer, upstreams and pull-through fetches, feeds, the tenant
   reaper, event retention and sinks, daily statistics, garbage collection) stop and release their
   leases, within one more `serve.shutdown_timeout`. A runner still busy then is abandoned, and its
   lease in the database expires as it would after a crash; another replica takes the work over
   then.
4. The event writer writes what the runners and the drain recorded, and the download counter its
   last counts, within 11 seconds of their own, so a stuck runner cannot take that time from them.
5. Metrics are flushed, for up to 10 seconds.
6. The storage service and the database close. Closing the database waits for queries still in
   progress, so a runner abandoned in the middle of one can delay the exit a little.

A wait that runs out is logged as an error. From the signal to the exit takes at most
`drain_timeout + 2 × shutdown_timeout + 21s` (86 seconds with the defaults), plus closing the
database and the storage. A second `SIGTERM` or `SIGINT` (another Ctrl-C) ends the process at
once; the exit status is then the signal's, as the shell reports it (`143` for `SIGTERM`, `130`
for `SIGINT`).

## kista version

```bash
kista version        # or kista --version
```

Prints kista's version, the Go version it was built with and the platform, then exits `0`:

```text
kista v1.2.3 (go1.27.3, linux/amd64)
```

A build without a version set prints `dev`. This is kista's own version. The DuckDB versions a
server serves are a different thing, listed by `kista admin version list` (see
[DuckDB versions](#duckdb-versions)).

## kista ext

Offline tools for one extension file. They read no configuration.

```bash
kista ext inspect <file> [-key <public key file>]...
kista ext verify  <file> -key <public key file> [-key ...]
```

A public key file is SPKI PEM or base64 DER, at most 64 KiB. `-key` is repeatable. Files up to
1 GiB are read.

**`ext inspect`** prints the footer metadata, the body hash and the licence keys:

```text
file:              httpfs.duckdb_extension
body size:         ...
body hash:         sha256:...
metadata prefix:   true
platform:          linux_amd64
abi:               CPP
duckdb version:    v2.0.0
extension version: 1.0
licence keys:      none (no key block)
signature:         sha256:...
```

For a `C_STRUCT` build it prints `c api version:` instead of `duckdb version:`. `licence keys:`
lists the fingerprints of the keys the build names for its licences (the key block of the kista
SDK, spec 0021), one per line; `none (no key block)` for an extension without one, or
`none (licence keys: malformed: …)` with the reason when the block does not parse, or the binary
holds blocks that differ.

The `signature:` line appears only with `-key`: the fingerprint of the key that verifies the
signature, or `not by any given key`. It exits `0` whether or not the signature verifies, `1` if a file cannot be
read or parsed, `2` on a usage error.

**`ext verify`** needs at least one `-key`. It prints the fingerprint of the key that verifies the
signature and exits `0`, or exits `1` with
`the signature does not verify with any given key`. Usage errors exit `2`.

The body hash is the value the API and `kista admin release list` show, and the one `block` and
`attachment` commands take.

## kista duckdb

The names DuckDB owns, read from its sources (spec 0030). No configuration, no database.

```text
kista duckdb core-extensions <tag> | <source id> -trust-commit | -dir <checkout> [-commit <sha>]
kista duckdb community-extensions [ref] | -dir <checkout>
```

- `core-extensions` prints a DuckDB version's core extensions, the list `version add
  -core-extensions` takes: the extensions in its `extension/` directory, the ones it builds in
  (`internal_extensions[]`), knows functions, settings and types of, or autoloads
  (`extension_entries.hpp`), and the out-of-tree ones its `.github/config` loads. It streams the
  source tarball at the ref from `codeload.github.com` (a release tag, or a dev build's source id),
  keeps the few files it reads in memory and never runs anything it fetched. The first line, `#
  commit <sha> (...)`, names the commit read; `version add` records it. With `-dir` it reads a
  checkout instead (`-commit` names its commit). A source id or other commit needs
  `-trust-commit`: GitHub serves any fork's commit under `duckdb/duckdb`, so the operator vouches
  for it; a release tag is DuckDB's own. It fails when a source it reads comes out empty, or the
  list lacks `icu`, `json` or `parquet`: DuckDB's sources changed layout. `version add` refuses
  the community list as a version's core extensions.
- `community-extensions` prints duckdb/community-extensions' extension names (each
  `extensions/<dir>` and the name its `description.yml` gives), at a ref (default: its default branch), for
  `reserved add -kind community`.

## kista bundle

Bundle keys and bundles for air-gapped sites (spec 0014). No configuration, no database.

```text
kista bundle keygen -o <key.pem>
kista bundle keys <https://host/tenant/channel>
kista bundle sign -key <key.pem> -plan <plan.json> -in <unsigned bundle> -o <bundle>
kista bundle inspect <bundle> [-plan <plan.json>] [-max-body <bytes>]
```

- `keygen` writes a new Ed25519 bundle key (PKCS#8 PEM, mode `0600`, never over an existing file)
  and prints its fingerprint, `sha256:<hex>`, the value a site pins in `upstreams.bundle_keys`.
- `keys` fetches a repository's `.well-known` file and prints its keys' fingerprints, to compare
  with what the publisher published before pinning one. Never trust the media for a fingerprint.
- `sign` signs a bundle exported unsigned, on a machine that holds the key: the key must be among
  the plan's bundle keys, the bundle must answer that plan and ask for nothing else (its licence
  request the plan's, each licence of the name it is carried for and of the holder the plan names), and be
  complete, its files inflating to the manifest's sizes and hashes. A feed's entries must be whole,
  and each feed body must start at the plan's cursor (or at `0` for a body of a file the bundle
  brings for the feed's sources). It copies the bundle once, readable by its owner only (`0600`: it
  may carry licences), and never writes over an existing file.
- `inspect` checks a bundle offline: the manifest's signature, every entry's hash and size, every
  file's source signature, footer and the file checks publication runs. With `-plan` it also says
  whether the bundle key is pinned, and each source key pinned, listed only or missing, applies the
  plan's version filters, and reports a bundle answering another plan. It lists each licence the
  bundle carries (name, holder, key, expiry), and reports one not of its name or of the plan's holder. `-max-body` (default 1 GiB,
  the site's `blob.max_body`) bounds what it inflates. It prints the cells per outcome, the sizes,
  the spool an import needs and the bundle's SHA-256, and exits `1` on any problem. Without
  `-plan`, a bundle is reported consistent, not trusted.
  For a bundle's feeds (spec 0014 phase 1b), `inspect` checks their
  entries' order, hashes and sizes, each statement's signature against the bundle's keys file (with
  `-plan`, only the keys the plan's feed pins, printed `pinned` or `listed, not pinned`), its
  issuer, its body within a covered range, and that a statement with content has its document after
  the batch that names it. It prints the feeds' statements, withdrawals, statements without content
  and documents.

## kista repo

The index of a static repository (spec 0050): a tree of signed extension files served without a
kista. No database, no previous output.

```text
kista repo index -dir <tree> -key <key file> [-meta <file>] [-revoked <file>]
kista repo index -config <file|env:NAME> -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]
```

- `-dir` is the tree in DuckDB's layouts; `-key` the one private key (RSA-2048 PEM, mode `0600`)
  whose signature every extension in it already carries and which signs the index. The command
  signs no extension. It refuses a tree with a file that does not verify, with a link anywhere in
  it, or whose `.well-known` file lists anything but the key (it writes that file when there is
  none).
- With `-config`, `-key` is a signer reference (`file:<name>`, `<source>:<key>`), resolved as
  `key add -signer` resolves one. The configuration is a complete, valid kista configuration, as
  `kista admin -config` takes it (the server's own file; `KISTA_*` variables apply and are checked
  the same way). Only its signers are used, and no database is opened.
- `-meta` is YAML: `extensions:`, a mapping by name of `summary`, `docs`, `homepage`, `repository`,
  `license`, `icon` (a path to a PNG), checked with the defaults of the `metadata.*` settings.
  `-revoked` is YAML: `revoked:`, a list of the builds taken back (`name`, `version`, `platform`,
  `body_hash`, `state`, `reason`). Both are read strictly: an unknown key, or a value YAML does not
  read as text (an unquoted `1.10`), refuses the run.
- It writes `<name>.info.json` beside each build, `-/index/<name>.info.json` per name, an icon as
  `-/artifacts/<name>/<sha256>` and the signed root `-/index.info.json`, and prints the files
  written in the order to upload them: artifacts and infos, then parts, the root last.
- It exits `0` when the index was written, `1` when the run was refused (the tree is left as it
  was) or failed while writing (run again), `2` on a usage error.

See [A static repository](../static-repository.md) for the formats and the upload.

## Database

| Command | What it does | Output |
| --- | --- | --- |
| `migrate` | applies pending migrations, whatever `store.migrate` says | `schema ok` |
| `check` | checks the schema without changing it: fails if migrations are pending or the database needs a newer binary | `schema ok` |
| `backup <file>` | SQLite only: a consistent copy (`VACUUM INTO`) into a new file with mode `0600`; refuses an existing file | none |

`backup` on PostgreSQL or SQL Server fails: use the database's own backups. See
[Backup and restore](backup-restore.md).

## Bootstrap

| Command | What it does |
| --- | --- |
| `bootstrap [-adopt]` | applies the configuration's `bootstrap` section once, printing its plan; `-adopt` also creates objects in a tenant the bootstrap did not make |
| `bootstrap -dry-run` | prints the plan (create, add, same or refused, one line per object) after opening the signers, fetching a new issuer's keys and reading each new upstream's `.well-known` (the network, as the bootstrap does); takes no lease, writes nothing; exits `1` when an object is refused |
| `bootstrap -accept` | takes a changed section as the applied one, without applying it (`bootstrap.accept`) |
| `bootstrap -rearm` | forgets that it was applied (`bootstrap.rearm`); the next apply needs `-adopt` for the tenant it made |

`bootstrap` exits `1` when an object exists and differs (nothing written), when a failure persists
past four minutes, and when the section changed since it was applied (naming the fields, until
`-accept`). `-accept` and `-rearm` without a record fail; either with another flag is a usage error.
See [bootstrap](../configuration.md#bootstrap).

## DuckDB versions

DuckDB versions are server-wide. A channel serves a subset of them.

| Command | What it does |
| --- | --- |
| `version add <name> -kind release` or `-kind dev` `[-c-api v1.5.6]... -core-extensions <file or -> [-force]` | registers a version: a release tag (`v2.0.0`) or a 10-character source id (`eb0d9df48e`); one `-c-api` per C API major, the highest version of that major the engine accepts; its core extensions as [`kista duckdb core-extensions`](#kista-duckdb) prints them (required), each reserved as core; a name tenants have releases under needs `-force`, as for `reserved add`; logs the names that were not reserved before |
| `version c-api <name> -c-api <v>` | adds the maximum for a major the version does not have yet; an existing major is never changed |
| `version core-extensions <name> -core-extensions <file or -> [-force]` | reserves more core extensions of a registered version |
| `version list` | `NAME`, `KIND`, `C API` |

Without C API data a version serves no `c_struct` build. Example:

```bash
kista duckdb core-extensions v2.0.0 >core.txt
kista admin -config kista.yaml version add v2.0.0 -kind release -c-api v1.5.6 -c-api v2.0.0 -core-extensions core.txt
```

## Reserved names

The server's reserved extension names (spec 0030; [Reserved names](../publishing.md#reserved-names)).
Server administrators only. Every command takes
`-type <package type>` (spec 0034): names are reserved per type, `duckdb_extension` by default.

| Command | What it does |
| --- | --- |
| `reserved add <name>... -kind core` or `-kind community` `[-force]` | reserves names, with the source `admin:<actor>`; a name that becomes reserved (or community that becomes core) with releases that are not yanked or purged in some tenant is refused, naming the tenants, unless `-force` (the releases stay, and only grants naming the extension reach the name from then on) |
| `reserved list [-name <name>]` | `NAME`, `KIND`, `ADDED`, `SOURCES` |
| `reserved remove <name>` | removes a name only administrators reserved; a name a version, an upstream or the seed brought stays |

## Tenants

| Command | What it does | Output |
| --- | --- | --- |
| `tenant create <name> [-display-name <text>] [-domain <storage domain>] [-holder-id <id>]` | creates a tenant; without `-domain` it lives in `default`; the domain must be configured and never changes; a deleted tenant's name is refused; `-holder-id` sets the holder its licences must name | the tenant id |
| `tenant list [-state <s>,…]` | the tenants in the given states (`active`, `suspended`, `deleting`, `deleted`); by default every state but `deleted` | `NAME`, `STATE`, `DOMAIN`, `DISPLAY NAME`, `CREATED` |
| `tenant show <name>` | a tenant in any state: its record (with its expected holder, when set), and when a suspended one becomes deletable; for a deleting or deleted one, who started the deletion and when, its progress, the last error and the keys to retire | `name:`, `state:`, `holder id:`, `distributor hold:` (spec 0037), `deletable from:`, `deletion by:`, … one per line |
| `tenant holder <name> <id>`, `tenant holder <name> -clear` | sets or clears the holder the tenant's licences must name (their `sub`, 1 to 128 bytes; an empty id is refused, only `-clear` clears it; setting the holder it has, or clearing none, changes nothing); every path that stores a licence then refuses another holder's (`holder_mismatch`); setting it is refused while the tenant holds a licence of another holder, naming those licences ([An expected holder](../licensing.md#an-expected-holder)) | |
| `tenant limits <name> [-bytes …] [-channels …] [-upstreams …] [-publishers …]` | the tenant's [limits](tenants-and-channels.md#limits) (spec 0038): each flag given sets one (a number, for bytes also a size such as `50GiB`; `0` for none; `unlimited`; `default`, the configuration's `limits:`), a flag left out changes nothing, an empty one is refused; a change is a `tenant.limits` event | the limits: what is set, in force and used |
| `tenant distributor-hold <name> [<duration>]` | the tenant's [minimum hold for distributors' publishers](../access.md#the-minimum-hold-for-distributors-publishers) (spec 0037): a distributor's publisher's builds are held at least this long, whatever its own hold (`24h`, `2d`; `0` for none; one day by default). Raising it holds the distributors' entries held now longer | without a duration, the hold (`24h0m0s`) |
| `tenant retention <name> [-keep N\|none] [-grace <duration>\|none]` | the tenant's default [retention](tenants-and-channels.md#retention) (spec 0042) for its signed channels without their own: it reads the rule, applies the flags given (`none` clears that field: no retention by default) and sends the whole rule; a change is a `retention.set` event | the rule: `keep 3, grace 720h` (`unset` for a field not set); `default` is refused here |
| `tenant suspend <name>`, `tenant resume <name>` | a suspended tenant is served nothing and its API answers `404` except to server administrators; both are refused once a deletion started | |
| `tenant delete <name> -confirm <name>` | deletes a tenant suspended for at least `tenants.min_suspended`; the name is given twice; cannot be undone; warns when `gc.interval` is `0` | the keys to retire in their key sources (`KIND`, `ID`, `FINGERPRINT`, `SIGNER`) |
| `tenant reap <name> [-force]` | removes a deleting tenant's rows in this process and writes its tombstone; refused before the settle period (2 hours after the delete) ends, saying how long remains; `-force` skips the wait, only when no `kista serve` and no other command runs | `tenant <name> deleted` |
| `tenant audience add <tenant> <audience>` | assigns an extra token audience; unique across tenants; needs `serve.public_url` | |
| `tenant audience remove <tenant> <audience>` | removes one | |
| `tenant audience list <tenant>` | the assigned audiences, one per line | |

See [Tenants and channels](tenants-and-channels.md) and
[Deleting a tenant](tenants-and-channels.md#deleting-a-tenant).

## Channels

| Command | What it does | Output |
| --- | --- | --- |
| `channel create <tenant>/<channel> -kind signed` or `-kind passthrough` `[-type <package type>]` | creates a channel; its kind and its [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default; a passthrough channel's) never change; `channel list` shows a type that is not the default after the kind (`signed/<type>`) | |
| `channel versions <tenant>/<channel> [-add <v>]... [-remove <v>]...` | changes the DuckDB versions the channel serves; without flags, lists them | the channel's versions, one per line |
| `channel source <tenant>/<channel> [<name> [-set <source>] [-mode auto\|manual] \| -clear]` | a name's source in the channel ([spec 0031](../upstreams.md#a-names-source-in-a-channel)): `tenant`, `upstream:<name>` or `publisher:<name>`, and its rule's mode ([spec 0033](../upstreams.md#the-catalogue-and-a-channels-rules)); `-mode` alone changes the mode; `-clear` removes it | each name, its source, mode, the version held and the newest in the catalogue, who set it and when, the sources with releases of it, the last outcome |
| `channel follow <tenant>/<channel> [<source>]` | follows a whole source ([spec 0033](../upstreams.md#the-catalogue-and-a-channels-rules)): its names the channel has no rule for are taken automatically; without a source, lists the follows | `SOURCE`, `SET BY`, `SET AT`, `SKIPPED` (each name with its reason) |
| `channel unfollow <tenant>/<channel> <source>` | stops following it; what it placed stays, its rules keep the versions they hold | |
| `channel hold <tenant>/<channel> [<duration>]` | the channel's [hold](../upstreams.md#holds): an automatic placement waits until an entry's arrival plus it (`24h`, `2d`; `0` for none); without a duration, shows it | the hold |
| `channel order <tenant> [-type <package type>] [<channel> <channel>... \| -clear]` | [the channels' order](tenants-and-channels.md#the-channels-order) (spec 0043, for the console's display only): with two channels or more, sets that chain as the whole order of the type (the default without `-type`); `-clear` clears it; without either, prints it | one chain per line: `nightly -> staging -> prod` |
| `channel list <tenant>` | `NAME`, `KIND`, `VERSION`, `CREATED` (`VERSION` is the channel's change counter) | |
| `channel retention <tenant>/<channel> [-keep N\|default\|none] [-grace <duration>\|default]` | the channel's own [retention](tenants-and-channels.md#retention) (spec 0042): the flags given change those fields (`default`: the tenant's; keep `none`: no retention here, whatever the tenant's) and the whole rule is sent; a grace above `limits.ceilings.retention_grace` is refused where it changes | `rule:` (the channel's own), `in force:` (each field and where it comes from, or what is missing), `checked:`, then the pins (`PIN`, `NAME`, `VERSION`, `DUCKDB`, `REASON`, `PINNED`) |
| `channel retention-plan <tenant>/<channel>` | what the next retention pass would do | `ACTION` (`retire`, `purge`, `pinned`, `retired`), `NAME`, `VERSION`, `RELEASE`, `PLATFORM`, `BYTES`, `WHEN` (the lines, or when it is purged) |
| `channel pin <tenant>/<channel> <name> <version> [-duckdb-version <v>] -reason <text>` | keeps a version in one DuckDB version, or in every one, whatever the rule (from retirement, and a retired one from the pass's purge, not from an administrator's); the version needs a release in the channel | the pin's id (`the version is pinned already` on stderr when it was) |
| `channel unpin <tenant>/<channel> <pin id>` | removes a pin | |
| `channel retire-line <tenant>/<channel> <duckdb version> [-name <name>]` | retires what only that DuckDB version keeps, current and pinned versions included, and removes its pins; the version need not be served any more | `RELEASE`, `NAME`, `VERSION`, `PLATFORM`, `OUTCOME` (`retired`, or `kept by` the other lines) |
| `retention run [<tenant>[/<channel>]] [-apply]` | the retention pass now, in every channel (of a tenant, or one) whose rule may be in force: a dry run printing each channel's plan, unless `-apply` (under the pass's lease) | per channel: `retired`, `purged`, `failed` |
| `wellknown <tenant>/<channel>` | the channel's `.well-known/duckdb-extension-repo.json` as served | JSON |

## The catalogue

| Command | What it does | Output |
| --- | --- | --- |
| `catalogue list <tenant> [-source <source>] [-name <name>]` | the tenant's [catalogue](../upstreams.md#the-catalogue-and-a-channels-rules) | `SOURCE`, `NAME`, `VERSIONS` (newest first), `RULES` (channel=mode), `HELD` (the versions held, each with the end of its hold: `1.1(until <time>)`, spec 0041), `REVOKED` (the versions a purge kept, revoked), `WITHDRAWN` (the versions withdrawn) |
| `catalogue show <tenant> <source> <name>` | an entry's builds | `VERSION`, `PLATFORM`, `SLOT`, `BODY`, `VISIBILITY`, `ORIGIN`, `CREATED`, `RELEASED IN`, `HELD UNTIL`, `REVOKED`, `WITHDRAWN` (when, and the reason), `ID` (the build's, for `catalogue purge`); after the table, `summary:` and `icon: <sha256> <width>x<height>` (`-` for none, spec 0036) |
| `catalogue add <tenant> <file\|-> -name <name> [-private]` | puts a build into the catalogue only, placed nowhere (source `tenant`; the file checks always run) | the build's id |
| `catalogue list\|show\|add … -type <package type>` | the catalogue of a [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default; this server reads DuckDB extensions only) | |
| `catalogue purge <tenant> <build-id>` | deletes a build that was never released; its slot is free again (never a withdrawn one) | |
| `catalogue withdraw <tenant> publisher:<name>\|publisher-id:<id> <name> <version> -reason <text> [-type <package type>]` | [withdraws](../upstreams.md#withdrawals) a version of a distributor's publisher (removed or not; `publisher-id:<id>` when two had the name), whether it holds builds of it or not: served nowhere in the tenant from then on, for good | on standard error, `admin catalogue withdraw … (<n> entries) by …`, or `the version was withdrawn already` |
| `catalogue meta <tenant> <source> <name> [-summary <text>] [-icon <file.png>] [-docs <url>] [-homepage <url>] [-repository <url>] [-license <text>] [-clear-summary] [-clear-icon] [-clear-docs] [-clear-homepage] [-clear-repository] [-clear-license] [-type <package type>]` | an entry's [metadata](../catalogue.md#give-an-entry-an-icon-and-a-summary): its icon and summary (spec 0036), its links and licence text (spec 0050), a server administrator's: without a flag, printed; with one, the current metadata read and the whole of it written, a member not named keeping its value (the icon by its hash); a member's flag and its `-clear-…` together are a usage error. It reads, then writes: only the icon is guarded by its hash (`409` when it changed), so a change of a text member made by someone else between the two is overwritten | `summary: <text>`, `icon: <sha256> <width>x<height>`, `docs: <url>`, `homepage: <url>`, `repository: <url>`, `license: <text>` (`-` for none), `set: <when> by <actor>`; a write logs `admin catalogue meta …` on standard error |

## Channel keys

| Command | What it does | Output |
| --- | --- | --- |
| `key check -signer <ref>` | opens a key, checks it (RSA-2048, `e = 65537`, the source's rules) and signs a probe; stores nothing | `<ref> <fingerprint> protection=<tier>` |
| `key add <tenant>/<channel> -signer <ref> [-active]` | registers a key as `trusted`; `-active` only for a channel that never had a key | `<key id> <fingerprint>` |
| `key list <tenant>/<channel>` | `ID`, `FINGERPRINT`, `STATE`, `SIGNER`, `PROTECTION`, `TRUSTED SINCE`, `STATE CHANGED` | |
| `key activate <tenant>/<channel> <key id or fingerprint> [-force]` | makes a trusted key active and demotes the current one; refused before `rotation.min_trusted` unless `-force` | a reminder on stderr that existing releases keep the old signatures until a re-sign |
| `key retire <tenant>/<channel> <key id or fingerprint> [-force]` | removes a trusted key from `.well-known` for good; refused before `rotation.min_demoted` unless `-force`; always refused for the active key and the serving key | |
| `key resign <tenant>/<channel>` | signs every non-yanked release with the active key, then moves the serving key to it; runs in the foreground | the count and whether the serving key moved, on stderr |
| `key events <tenant>/<channel>` | the key history: `AT`, `KEY`, `FROM`, `TO`, `ACTOR`, `FORCED` | |

A signer reference is `file:<name>` or `<source>:<key>` (see [Signing keys](../signing-keys.md)).
The protection tier is the source's: `file`, `kubesecret` (a Kubernetes Secret, the weakest),
`software` (Vault Transit) or `kms`; `-` for a reference whose source is no longer configured.
`key check`, `key add` and `key resign` need access to the key source. See
[Key rotation](key-rotation.md).

## Client keys

A tenant's [client keys](../signing-keys.md#client-keys): the keys that identify it to the source of
a private upstream.

| Command | What it does | Output |
| --- | --- | --- |
| `client-key add <tenant> <signer ref>` | registers a key: opened for the purpose `client-assertion`, checked, probed with a signature, its public key stored; refused for a key that is or was a channel, an attestation or a client key anywhere on the server, and over `limits.ceilings.signing_keys` live client keys | the key id |
| `client-key list <tenant>` | the tenant's keys, the retired ones too: `ID`, `FINGERPRINT`, `STATE` (`live` or `retired`), `SIGNER`, `PROTECTION`, `CREATED`, `RETIRED` | |
| `client-key retire <tenant> <id or fingerprint>` | retires a live key: it signs nothing from then on and is never registered again | |

`client-key add` needs access to the key source. `key check` opens a key for the channel purpose, so
it refuses a cloud key tagged `client-assertion`: `client-key add` is that key's check.

## Releases

| Command | What it does | Output |
| --- | --- | --- |
| `release add <tenant>/<channel> <file or -> -name <name> [-private] [-not-current] [-unchecked]` | stores and signs a build (`-` reads stdin); adding the same build again returns the existing release | the release id; `the release already exists` on stderr when it did |
| `release list <tenant>/<channel> [-name <name>]` | `ID`, `NAME`, `VERSION`, `PLATFORM`, `SLOT`, `STATE` (`active`, `deprecated`, `yanked` or `retired`; `(withdrawn)` after it when its build was [withdrawn](../upstreams.md#withdrawals)), `VISIBILITY`, `SEQ`, `CREATED` | |
| `release yank`, `deprecate`, `activate`, `current`, `public`, `private`, `restore` `<tenant>/<channel> <release id>` | changes a release's state, currency or visibility: `deprecate` an active release, `activate` a deprecated one again, `current` makes an active release the one the flat path serves; `restore` a [retired](tenants-and-channels.md#retention) release back to its state before, until the next pass unless the rule or a pin keeps it (pin what must stay: `channel pin`, a channel administrator's act); `yank` is final | |
| `release purge <tenant>/<channel> <release id> [-force]` | deletes a yanked or retired release for good; its slot stays taken; needs `-force` while `gc.interval` is 0 | |
| `release promote <tenant>/<channel> -name <name> -from <channel> (-release <id> or -version <v>) [-private] [-not-current]` | releases the builds of another channel of the same tenant here, signed with this channel's key | the new release ids |
| `release place <tenant>/<channel> -name <name> -source <source> -version <v> [-private] [-not-current] [-type <package type>] [-early]` | releases a version's builds from the catalogue here ([placing from the catalogue](../publishing.md#placing-from-the-catalogue)); its later builds follow; `-type` names the builds' [package type](../concepts.md#packages-and-package-types) (the channel's when left out; another is refused); `-early` places a held version ([holds](../publishing.md#holds-and-early-placement)) | the new release ids |

`-unchecked` skips the publication checks of a build (such as the init symbol that binds the name).
Details are in [Publishing](../publishing.md).

## Blocks

| Command | What it does |
| --- | --- |
| `block add <tenant> <body hash> -reason <text>` | bans a body tenant-wide; its releases are yanked and it cannot be released again |
| `block list <tenant>` | `BODY HASH`, `REASON`, `CREATED`, `BY`, `WHAT` (spec 0041: the first of the tenant's catalogue builds of the body, `+n` for more; `-` for none) |
| `block remove <tenant> <body hash>` | lifts the ban; yanked releases stay yanked |

## Issuers, audiences and grants

| Command | What it does | Output |
| --- | --- | --- |
| `issuer add <tenant> -name <n> -url <issuer URL> [flags]` | adds an issuer record; discovery and the JWKS are fetched at once and must work | |
| `issuer list <tenant>` | `NAME`, `URL`, `JWKS`, `ALGORITHMS`, `REQUIRED CLAIMS`, `ROLES`, `GROUPS`, `CLIENT`, `MAX LIFETIME` | |
| `issuer remove <tenant> <name>` | removes the record and its grants | |
| `issuer console <tenant> <name> -client-id <id> [-scopes a,b] [-audience <a>] [-audience-parameter <p>]` | sets the administration console's public client at that issuer; scopes default to the console's defaults and must include `openid` | |
| `issuer console <tenant> <name> -remove` | removes it | |
| `grant add <tenant> -principal <principal> -verb <verb> [-verb ...] [-channel <c>] [-extension <x> or -extension-group <g>] [-type <t>]` | adds a grant; `-type` is its [package type](../access.md#package-types) (with an extension, `duckdb_extension` by default; without one, `*`, every type) | the grant id |
| `grant list <tenant> [-extension-group <g>] [-extension <x> [-type <t>]]` | `ID`, `PRINCIPAL`, `VERBS`, `CHANNEL`, `EXTENSION`; with `-extension`, the grants that reach that extension (of `-type`); a grant's type shows before its extension when it is not the default (`<type>:<name>`, `<type>:*`) | |
| `grant remove <tenant> <grant id>` | removes a grant | |

`issuer add` flags:

| Flag | Meaning |
| --- | --- |
| `-name` | record name, `[a-z][a-z0-9-]{0,15}`, required |
| `-url` | the issuer URL, `https`, exact, required |
| `-jwks-uri` | skip discovery and use this JWKS URL |
| `-alg` | an accepted algorithm, repeatable (`RS256`, `PS256`, `ES256`, `EdDSA`, ...) |
| `-require claim=value` | a claim every token must carry, repeatable |
| `-roles-claim`, `-groups-claim`, `-client-claim` | claim paths: keys joined by dots (`realm_access.roles`), or a JSON array of keys when a key has dots (`'["https://example.com/roles"]'`) |
| `-max-lifetime` | the longest `exp - iat` accepted (default 24h, at most 7 days) |

A principal is `subject:<issuer>|<value>`, `role:<issuer>|<value>`, `group:<issuer>|<value>`,
`client:<issuer>|<value>`, `issuer:<issuer>` or `publisher:<name>`. Verbs are `install`, `admin`,
`publish`, `promote`, `audit` and `feed`. Quote principals in the shell: `|` is a pipe. See
[Access](../access.md).

## Extension groups

| Command | What it does |
| --- | --- |
| `extension-group add <tenant> <group> [-description <text>]` | creates a named set of extension names |
| `extension-group list <tenant>` | `NAME`, `MEMBERS`, `GRANTS`, `DESCRIPTION` |
| `extension-group show <tenant> <group>` | the group, its members and the grants on it |
| `extension-group description <tenant> <group> <text>` | replaces the description |
| `extension-group remove <tenant> <group>` | refused while a grant names it |
| `extension-group members <tenant> <group>` | `NAME`, `ADDED`, `BY`; a member of another type than `duckdb_extension` as `<type>:<name>` |
| `extension-group members <tenant> <group> [-add a,b] [-remove c] [-type <t>]` | changes members, names of `-type` (`duckdb_extension` by default); removals run first |

## Publishers

| Command | What it does | Output |
| --- | --- | --- |
| `publisher add <tenant> <name>`, `publisher remove <tenant> <name>` | an identity that only publishes and promotes | |
| `publisher add <tenant> <name> -distributor <distributor>` | a [distributor's publisher](../publishing.md#distributors-publishers), marked at its creation: it publishes into the catalogue only, without grants; its keys, hold, purges and withdrawals are the distributor's | |
| `publisher list <tenant>` | `PUBLISHER`, `ID`, `LICENSE KEYS`, `KEY`, `FINGERPRINT`, `TITLE`, `HOLD`, `HELD FOR` (how long its entries are held: a distributor's publisher's, the larger of its hold and the tenant's `distributor-hold`, spec 0037), `DISTRIBUTOR` | |
| `publisher show <tenant> <name>` | a publisher: `name`, `id` (spec 0037: a distributor recognises its publisher by it), `created`, `created by`, `license keys`, `hold`, `held for` (a distributor's publisher's only), `distributor`, `keys` (how many) | |
| `publisher hold <tenant> <name> <duration>` | its [hold](../publishing.md#holds-and-early-placement) (`24h`, `2d`; `0` for none): what it publishes is held, and it publishes into the catalogue only; a distributor's publisher's is the distributor's, and holds only above the tenant's `distributor-hold` | |
| `publisher distributor <tenant> <name> <distributor>` | renames a [distributor's publisher](../publishing.md#distributors-publishers)'s distributor, an unused one's (spec 0036); an existing publisher is never marked a distributor's (spec 0037: one without the mark is refused) | |
| `publisher license-keys <tenant> <name> on or off` | marks it a source of licence keys (spec 0021), or unmarks it: a server administrator's act | |
| `publisher key add <tenant> <name> <file.pub or -> [-expires <days>d or <RFC 3339 time>]` | registers a public SSH key (`ssh-ed25519` or `ecdsa-sha2-nistp256`) the publisher signs its requests with (spec 0023); an expiry within `limits.ceilings.publisher_key_lifetime` (a year by default), or none | the key id |
| `publisher key list <tenant> <name>` | `ID`, `FINGERPRINT`, `TYPE`, `TITLE`, `EXPIRES`, `LAST USED`, `CREATED`, `BY` | |
| `publisher key remove <tenant> <name> <key id> [-purge-held]` | removes it: it stops at once; `-purge-held` purges the builds it published that are still held, and prints how many and those it kept, revoked (placed early) | |

See [Publishing](../publishing.md).

## Upstreams and shadows

| Command | What it does |
| --- | --- |
| `upstream add <tenant> <name> -kind <k> -channel <c> -platforms <p,...> [flags]` | adds an upstream; `-kind` is `duckdb-core`, `duckdb-community` or `repository`; `-revocations` switches on applying its source's revocations (a repository mirror of a kista, or a bundle-mode upstream; [Revocations from a kista](../upstreams.md#revocations-from-a-kista)) |
| `upstream list <tenant>` | `NAME`, `KIND`, `MODE` (`mirror (lazy)` for a lazy mirror), `STATE`, `VISIBILITY`, `EXTENSIONS`, `LAST RUN` |
| `upstream show <tenant> <name>` | its settings, entries, a `*` mirror's number of discovered names (`discovered:`), requested run, last run and, in bundle mode, the last bundle; a line when this kista is older than its source ([Compatibility](../compatibility.md)) |
| `upstream remove`, `pause`, `resume`, `public`, `private` `<tenant> <name>` | |
| `upstream sync <tenant> <name> [-dry-run]` | requests a run; a running `kista serve` takes it (a lazy mirror's: its whole matrix; a dry run: what a scheduled run would fetch) |
| `upstream fetch <tenant> <name> eager\|lazy` | a mirror's fetch mode ([Lazy mirrors](../upstreams.md#lazy-mirrors)) |
| `upstream hold <tenant> <name> <duration>` | an eager mirror's [hold](../upstreams.md#holds) (`24h`, `2d`; `0` for none); `upstream show` prints it |
| `upstream cells <tenant> <name> [-outcome <outcome>]` | `DUCKDB`, `PLATFORM`, `NAME`, `OUTCOME`, `FETCHED`, `DETAIL`; a lazy mirror's `-outcome not_asked` lists the cells offered but not fetched |
| `upstream credential <tenant> <name> <credential>` | sets a private upstream's credential by name; `-` clears it |
| `upstream credentials` | the credentials in the configuration: `NAME`, `KIND`, `TENANTS`, `PREFIXES`, `PUBLIC`, `FORWARDS USAGE`; then, when there are any, the tenants' [own credentials](../upstreams.md#a-tenants-credentials), a line per upstream that names one (`-` when none does): `TENANT`, `CREDENTIAL` (`tenant:<name>`), `PREFIX`, `TOKEN HOST`, `UPSTREAM`, `FORWARDS USAGE`, `RELAYS LICENCES` |
| `upstream licenses <tenant> <name> [-sync]` | the upstream's last licence relay; `-sync` requests one, which a running `kista serve` takes ([Licensing](../licensing.md)) |
| `upstream usage <tenant> <name> [forward\|off]` | the upstream's usage switch and its last forwarding run; `forward` or `off` sets it ([Licensing](../licensing.md#forwarding-usage-upstream)) |
| `upstream revocations <tenant> <name> [on\|off]` | whether the source is a kista, the revocations switch, and the stored revocations (`BUILD`, `NAME`, `VERSION`, `PLATFORM`, `STATE`, `APPLIED`, `LIFTED`, `REASON`); `on` or `off` sets it ([Revocations from a kista](../upstreams.md#revocations-from-a-kista)) |
| `upstream revocation lift <tenant> <name> <build>` | lifts the upstream's revocation of a build and restores what it yanked |
| `upstream names <tenant> <name>` | the names a mirror's `*` took from its kista remote, one a line ([`*` on a mirror of a kista](../upstreams.md#on-a-mirror-of-a-kista)) |
| `upstream extension add <tenant> <name> <extension> [-versions <v,...>] [-allow-reserved] [-eager]` | adds or replaces an allowlist entry; `-eager`: a lazy mirror fetches it unasked |
| `upstream extension remove <tenant> <name> <extension>` | |
| `upstream platform add` or `remove` `<tenant> <name> <platform>` | |
| `upstream key add` or `remove` `<tenant> <name> <fingerprint>` | a `repository` upstream's pinned keys |
| `shadow list <tenant>` | core names the tenant replaced: its passthrough channels do not serve them |
| `shadow remove <tenant> <name>` | serves DuckDB's build of that name from passthrough channels again |
| `bundle plan <tenant> [-upstream <name,...>] [-feed <name,...>] [-licenses [-license-holder <sub>]] [-o <plan.json>]` | the plan of the tenant's active bundle-mode upstreams and feeds (all, or the named ones; with only one of `-upstream` and `-feed`, the other kind is left out), with the bundle keys pinned for the tenant (`upstreams.bundle_keys`); to standard output without `-o`. `-licenses` asks for the licences of the names whose files come, of the holder `-license-holder` names (a licence's `sub`) when given |
| `bundle export <tenant> -plan <plan.json> (-key <key.pem> \| -unsigned) -o <out> [-sync] [-private <prefix>]... [-licenses]` | exports a bundle answering a site's plan from this tenant's mirrors and own channels; prints `KIND`, `PREFIX`, `FROM`, `COUNTS`, `BYTES`, `ERROR` per source and `FEED`, `FROM`, `STATUS`, `LAST SUCCESS`, `COUNTS`, `BYTES`, `ERROR` per feed, the listed key fingerprints, the first 20 cells not exported, each licence carried (name, holder, expiry) and the bundle's SHA-256, and exits `1` when a source or a feed failed as a whole. `-licenses` carries the licences the plan asks for; without it none go, and it says so ([Exporting a bundle](../upstreams.md#exporting-a-bundle)) |
| `bundle import <tenant> <file\|-\|blob:<domain>/imports/<name>> [-upstream <name,...>] [-feed <name,...>] [-dry-run] [-any-tenant]` | imports a signed bundle into the tenant's bundle-mode upstreams and feeds (with only one of `-upstream` and `-feed`, the other kind takes no target); prints `TARGET`, `STATUS`, `COUNTS`, `DETAIL` (feeds as `feed:<name>`), the licences' counts and refusals, and exits `1` unless every target was imported, the bundle read whole, no feed body was a gap and the licences could be stored ([Importing a bundle](../upstreams.md#importing-a-bundle)) |
| `bundle list <tenant> [-limit <n>]` | the tenant's imports, newest first (`-limit` 50 by default): `ID`, `STARTED`, `STATE`, `DRY RUN`, `MANIFEST`, `CREATED` |
| `bundle show <tenant> <import id>` | one import: its manifest, exporter, bundle key, input SHA-256, counts per target and the licences it took |
| `bundle reset <tenant> <upstream>` | clears a bundle-mode upstream's last-bundle mark, so it takes older bundles again |
| `bundle reset <tenant> -feed <name>` | clears a bundle-mode feed's last-bundle mark and resets its cursors, so the next bundle takes its history again |

`upstream add` flags: `-extensions <name,...>` or `*`, `-prefix <https://...>` and
`-keys <sha256:...,...>` (for `repository`), `-public`, `-mode mirror`, `-mode pull-through` or
`-mode bundle`, `-fetch eager` or `-fetch lazy` (a mirror's), `-credential <name>`. See [Upstreams](../upstreams.md).

## Attachments, attestation keys and feeds

| Command | What it does | Output |
| --- | --- | --- |
| `attachment add <tenant> <extension> <file or -> -body-hash <h> -kind <k> -media-type <t> -title <t> [-supersedes <id>]` | attaches a document to a body; kinds `sbom`, `vulnerabilities`, `review`, `provenance`, `notes` | the attachment id |
| `attachment list <tenant> <extension> [-body-hash <h>]` | `ID`, `BODY`, `KIND`, `TITLE`, `ORIGIN`, `VISIBILITY`, `HEAD`, `SUMMARY` | |
| `attachment show <tenant> <extension> <id> [-content]` | its record, or with `-content` its bytes | |
| `attachment readers` or `administrators` `<tenant> <extension> <id>` | who may read it | |
| `attachment feedable` or `unfeedable` `<tenant> <extension> <id>` | offered by the tenant's feed, or withdrawn; `feedable` fails while the tenant cannot sign (no active attestation key, or no `serve.public_url`) | |
| `attachment remove <tenant> <extension> <id>` | | |
| `attachment … -type <package type>` | every attachment command: the extension's [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default) | |
| `attestation-key add <tenant> <signer ref> [-active]` | registers a key that signs the feed's statements; `-active` only for a tenant that never had one | the key id |
| `attestation-key list <tenant>` | `ID`, `FINGERPRINT`, `STATE`, `TRUSTED SINCE`, `SIGNER` | |
| `attestation-key activate` or `retire` `<tenant> <id or fingerprint> [-force]` | as channel keys; only a trusted key can be retired | |
| `feed add <tenant> <name> -url https://<host>/api/v1/tenants/<t> -credential <c> -key <fp,...> [-kinds <k,...>] [-readers] [-channels <c,...>] [-export] [-via https://<relay>/api/v1/tenants/<t>]` | subscribes to another repository's feed; `-export` hands its documents on, to bundles and to kistas that take this tenant's feed (at most one feed per issuer in a tenant: refused while another feed of the URL has it) ([Handing received documents on](../attachments.md#handing-received-documents-on)); `-via` takes the feed through a relaying tenant ([A feed through a relay](../attachments.md#a-feed-through-a-relay)): `-url` is then the issuer's identity, never contacted, and `-via` is set at creation only | |
| `feed add <tenant> <name> -mode bundle -url … -key <fp,...> [-kinds …] [-readers] [-channels …]` | a bundle-mode feed: its statements arrive in bundles; no credential, never run | |
| `feed list <tenant>` | `NAME`, `URL`, `MODE`, `STATE`, `STATUS`, `LAST SUCCESS`, `KINDS`, `READERS`, `EXPORT` | |
| `feed show`, `sync`, `pause`, `resume` `<tenant> <name>` | `show` gives the mode, export, `via` when the feed has one, a line when its relayed answers end at a statement its pinned keys do not verify, when the keys file was kept and the last bundle, and a line when statements wait because this kista is older than its source ([Compatibility](../compatibility.md)); `sync` requests a run that a running `kista serve` takes, refused for a bundle-mode feed | |
| `feed set <tenant> <name> [-credential <c>] [-key <fp,...>] [-kinds <k,...> or -] [-readers=true or false] [-export=true or false]` | changes a subscription; `-kinds -` accepts every kind; `-export=true` resets the cursors and reads the history again, `-export=false` deletes what it kept | |
| `feed remove <tenant> <name> [-documents]` | its documents stay unless `-documents` | |

See [Attachments](../attachments.md).

## Licences

| Command | What it does |
| --- | --- |
| `license keys <tenant> [<name>] [-source <s>]` | `NAME`, `KEY`, `SOURCES`: the tenant's live licence keys, each with the entries it is live for, each entry with its builds declaring it (`publisher:enterest-ci (builds 2, distributor enterest)`): what an import into each accepts (spec 0035); `-source` lists one entry's |
| `license list <tenant> [-source <s>]` | `NAME`, `ENTRY`, `PLAN`, `HOLDER`, `STATUS`, `EXPIRES`, `SOURCE`, `VISIBILITY`: `ENTRY` is the licence's catalogue entry, by its source, `SOURCE` how it arrived; `-source` lists one entry's |
| `license show <tenant> <name> [-source <s>]` | a licence's claims, limits and state (`entry:` its entry); `-source` where the extension has licences in several entries |
| `license token <tenant> <name> [-source <s>]` | the licence as received |
| `license import <tenant> <file or -> -source <s> [-replace]` | stores a licence under the extension it names, in the entry `-source` names (`upstream:<name>`, `publisher:<name>`, `upstream-id:<id>`, `publisher-id:<id>`), verified against that entry's live keys; `-replace` replaces the one stored there; a refusal names its rule (`kid_untrusted`, `holder_mismatch`, `older` for a licence older than one the tenant holds from its issuer for its holder, …); the commands on a tenant's licences take `-type <package type>` (`duckdb_extension` by default: a licence is per type and name) |
| `license remove`, `public`, `private` `<tenant> <name> -source <s>` | `-source` names the licence's entry (`remove` also takes a removed source's id form); the writes refuse to run without it, before any call (spec 0035); an import or `public` into an entry served publicly warns on stderr ([warnings](#conventions)) |
| `license verify <file or -> -key <pem>` | checks a licence offline against the key given, and prints its claims and status |

See [Licensing](../licensing.md).

## Events

```bash
kista admin -config kista.yaml events list [-server] [-kind <k>] [-subject <prefix>] [-actor <a>] \
  [-since <RFC 3339>] [-limit <n>] [-follow] [-format table|jsonl] [<tenant>]
```

Give exactly one of `-server` (the server's own events) or a tenant; a deleting or deleted tenant's
events are read too. Newest first; `-limit`
defaults to 100. Table columns: `AT`, `KIND`, `OUTCOME`, `ACTOR`, `SUBJECT`, `DATA`. `-format jsonl`
prints one JSON object per event. `-follow` prints oldest first from `-since` (default: one minute
ago), polls every two seconds and runs until interrupted. See [Observability](../observability.md).

## Blob storage

| Command | What it does |
| --- | --- |
| `blob check` | runs the storage startup checks (each domain pinned to its store, its marker, not public) and prints `domain <d> ok`; lists tenants whose domain is not configured and exits `1` if there are any |
| `blob verify [-domain <d>] [-full [-mark] [-unmark]] [-concurrency <n>]` | checks every stored body: present and of its length; `-full` reads every chunk |
| `blob gc [-domain <d>] [-apply] [-force]` | collects storage garbage; a dry run unless `-apply`; `-apply` needs `-force` while `gc.interval` is 0 |

**`blob verify`** prints one tab-separated line per problem (domain, body hash, stream hash,
outcome, detail, and `(marked)`, `(unmarked)` or `(marked before: served 503)`), then a table per
domain: `DOMAIN`, `CHECKED`, `OK`, `SKIPPED`, `MARKED-OK`, `MISSING`, `SHORT`, `LONG`, `CORRUPT`,
`RECORD`, `UNREADABLE`, `MARKED`, `UNMARKED`, `BYTES`. `-concurrency` is 1 to 32 (default 4).
`-mark` and `-unmark` need `-full`. It exits `0` only when every record is `ok` or skipped, so cron
can alert on it. Each pass per domain is recorded as the server event `storage.verify`.

**`blob gc`** prints `DOMAIN`, `BUILDS`, `BODIES`, `MARKED`, `STREAMS`, `ICONS` (spec 0036), `TMP`, `UPLOADS`,
`ATTACHMENTS`, `BYTES` per domain, `skipped: another replica is collecting it` when a replica holds
the domain's lease, and `a dry run: nothing was deleted (-apply to collect)` without `-apply`.

See [Storage](../storage.md) and [Backup and restore](backup-restore.md).
