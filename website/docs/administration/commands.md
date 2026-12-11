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

Some commands only record a request: `upstream sync` marks a run as requested, and a running
`kista serve` takes it. Without a server, nothing runs.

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
- `<source>`, and every `-source <source>`, names a source by [its form](../api.md#a-sources-forms):
  `tenant:<name>`, `upstream:<name>`, or a removed upstream's `upstream-id:<id>`. Every command
  refuses anything else as a usage error (exit `2`), before it reads anything.
- Lists print an aligned table with a header row. Timestamps are UTC, RFC 3339.

**Exit status** of every `kista admin` command:

| Status | Meaning |
| --- | --- |
| `0` | done |
| `1` | refused or failed; the reason is on stderr after `kista admin:` |
| `2` | usage error (unknown command, missing argument or flag); the usage text is printed to stderr |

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

A single-tenant server (one that does not say `serve.multi_tenant: true`) exits `1` before it binds,
naming the tenants and the settings, when its store holds another tenant that is active or
suspended, when its tenant is being deleted or was deleted, when another tenant holds the host's
short prefixes, when it cannot make its tenant on a fresh store (it is started again), and when the
store holds deleting or deleted tenants and no row of its tenant, unless the bootstrap section is
the tenant's ([The server's flavour](../configuration.md#the-servers-flavour)). `kista admin` runs
whatever the store holds.

On `SIGTERM` or `SIGINT`:

1. `/readyz` fails, and kista waits `serve.drain_timeout` (5 seconds by default), so load
   balancers stop sending.
2. The listeners shut down. Downloads still running after `serve.shutdown_timeout` (30 seconds by
   default) are aborted.
3. The background runners (re-signer, upstreams and pull-through fetches, the tenant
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
  complete, its files inflating to the manifest's sizes and hashes. It copies the bundle once,
  readable by its owner only (`0600`: it may carry licences), and never writes over an existing
  file.
- `inspect` checks a bundle offline: the manifest's signature, every entry's hash and size, every
  file's source signature, footer and the file checks publication runs. With `-plan` it also says
  whether the bundle key is pinned, and each source key pinned, listed only or missing, applies the
  plan's version filters, and reports a bundle answering another plan. It lists each licence the
  bundle carries (name, holder, key, expiry), and reports one not of its name or of the plan's holder. `-max-body` (default 1 GiB,
  the site's `blob.max_body`) bounds what it inflates. It prints the cells per outcome, the sizes,
  the spool an import needs and the bundle's SHA-256, and exits `1` on any problem. Without
  `-plan`, a bundle is reported consistent, not trusted. The statements a bundle written before
  spec 0053 carries are read through.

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
| `migrate` | applies pending migrations, whatever `store.migrate` says; on a single-tenant server, a store holding no tenant gets the server's tenant (`tenant.create` by `system:bootstrap`) unless the bootstrap section is that tenant's ([The server's flavour](../configuration.md#the-servers-flavour)) | `schema ok` |
| `check` | checks the schema without changing it: fails if migrations are pending or the database needs a newer binary | `schema ok` |
| `backup <file>` | SQLite only: a consistent copy (`VACUUM INTO`) into a new file with mode `0600`; refuses an existing file | none |

`backup` on PostgreSQL or SQL Server fails: use the database's own backups. See
[Backup and restore](backup-restore.md).

## Bootstrap

| Command | What it does |
| --- | --- |
| `bootstrap [-adopt]` | applies the configuration's `bootstrap` section once, printing its plan; `-adopt` also creates objects in a tenant the bootstrap did not make (a server's section, without a tenant, needs none) |
| `bootstrap -dry-run` | prints the plan (create, add, same or refused, one line per object) after opening the signers, fetching a new issuer's keys and reading each new upstream's `.well-known` (the network, as the bootstrap does); takes no lease, writes nothing; exits `1` when an object is refused |
| `bootstrap -accept` | takes a changed section as the applied one, without applying it (`bootstrap.accept`) |
| `bootstrap -rearm` | forgets that it was applied (`bootstrap.rearm`); the next apply needs `-adopt` for the tenant it made (a server's section needs none; its next `serve` re-applies) |

`bootstrap` exits `1` when an object exists and differs (nothing written), when a failure persists
past four minutes, and when the section changed since it was applied (naming the fields, until
`-accept`). `-accept` and `-rearm` without a record fail; either with another flag is a usage error.
See [bootstrap](../configuration.md#bootstrap).

## DuckDB versions

DuckDB versions are server-wide. A channel serves a subset of them.

| Command | What it does |
| --- | --- |
| `version add <name> -kind release` or `-kind dev` `[-c-api v1.5.6]...` | registers a version: a release tag (`v2.0.0`) or a 10-character source id (`eb0d9df48e`); one `-c-api` per C API major, the highest version of that major the engine accepts |
| `version c-api <name> -c-api <v>` | adds the maximum for a major the version does not have yet; an existing major is never changed |
| `version list` | `NAME`, `KIND`, `C API` |

Without C API data a version serves no `c_struct` build. Example:

```bash
kista admin -config kista.yaml version add v2.0.0 -kind release -c-api v1.5.6 -c-api v2.0.0
```

## Tenants

| Command | What it does | Output |
| --- | --- | --- |
| `tenant create <name> [-display-name <text>]` | creates a tenant, in the one storage domain; a deleted tenant's name is refused, and so are `livez`, `v2`, `auth`, `oauth`, `login` and `assets`; on a single-tenant server, any name but the server's tenant's (`serve.default_tenant`, or `main`) | the tenant id |
| `tenant list [-state <s>,…]` | the tenants in the given states (`active`, `suspended`, `deleting`, `deleted`); by default every state but `deleted` | `NAME`, `STATE`, `DISPLAY NAME`, `CREATED` |
| `tenant show <name>` | a tenant in any state: its record (`short prefixes:` when it holds the host's short prefixes), and when a suspended one becomes deletable; for a deleting or deleted one, who started the deletion and when, its progress, the last error and the keys to retire | `name:`, `state:`, `deletable from:`, `deletion by:`, … one per line |
| `tenant limits <name> [-channels …]` | the tenant's [limit](tenants-and-channels.md#limits) (spec 0038): `-channels` sets it (a number; `0` for none; `unlimited`; `default`, the configuration's `limits:`), an empty value is refused; a change is a `tenant.limits` event | the limit: what is set, in force and used |
| `tenant retention <name> [-keep N\|none] [-grace <duration>\|none]` | the tenant's default [retention](tenants-and-channels.md#retention) (spec 0042) for its signed channels without their own: it reads the rule, applies the flags given (`none` clears that field: no retention by default) and sends the whole rule; a change is a `retention.set` event | the rule: `keep 3, grace 720h` (`unset` for a field not set); `default` is refused here |
| `tenant suspend <name>`, `tenant resume <name>` | a suspended tenant is served nothing and its API answers `404` except to server administrators; both are refused once a deletion started | |
| `tenant delete <name> -confirm <name>` | deletes a tenant suspended for at least `tenants.min_suspended`, but a single-tenant server's tenant; the name is given twice; cannot be undone; warns when `gc.interval` is `0` | the keys to retire in their key sources (`KIND`, `ID`, `FINGERPRINT`, `SIGNER`) |
| `tenant reap <name> [-force]` | removes a deleting tenant's rows in this process and writes its tombstone; refused before the settle period (2 hours after the delete) ends, saying how long remains; `-force` skips the wait, only when no `kista serve` and no other command runs | `tenant <name> deleted` |
| `tenant audience add <tenant> <audience>` | assigns an extra token audience; unique across tenants; needs `serve.public_url` | |
| `tenant audience remove <tenant> <audience>` | removes one | |
| `tenant audience list <tenant>` | the assigned audiences, one per line | |

See [Tenants and channels](tenants-and-channels.md) and
[Deleting a tenant](tenants-and-channels.md#deleting-a-tenant).

## Channels

| Command | What it does | Output |
| --- | --- | --- |
| `channel create <tenant>/<channel> -kind signed` or `-kind passthrough [-upstream <name>]` `[-type <package type>]` | creates a channel; its kind and its [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default; a passthrough channel's) never change; `channel list` shows a type that is not the default after the kind (`signed/<type>`). `-upstream` (spec 0053 phase 4c): a passthrough channel created following an existing `duckdb-core` upstream, an eager mirror or a bundle-mode one, public, any of the server's ([Passthrough channels](../upstreams.md#passthrough-channels)). A new channel's name is none of `livez`, `v2`, `auth`, `oauth`, `login`, `assets`, and on a single-tenant server no tenant's name ([Names](tenants-and-channels.md#names)) | |
| `channel versions <tenant>/<channel> [-add <v>]... [-remove <v>]...` | changes the DuckDB versions the channel serves; without flags, lists them | the channel's versions, one per line |
| `channel source <tenant>/<channel> [<name> [-set <source>] [-mode auto\|manual] \| -clear]` | a name's source in the channel ([spec 0031](../upstreams.md#a-names-source-in-a-channel)): `tenant:<tenant>` (any tenant's own) or `upstream:<name>` (any upstream: upstreams are the server's), and its rule's mode ([spec 0033](../upstreams.md#the-catalogue-and-a-channels-rules)); `-mode` alone changes the mode; a new rule set without `-mode` is `manual` (spec 0053 phase 4d: every rule has a mode; in a passthrough channel `follow`); `-clear` removes it | each name, its source, mode, the version held and the newest in the catalogue, who set it and when, the sources with releases of it, the last outcome, and `SERVING` (the last column): the removed source the rule replaced while its releases are served (spec 0053 phase 4d) |
| `channel follow <tenant>/<channel> [<source> [-mode auto\|manual]]` | follows a whole source ([spec 0033](../upstreams.md#the-catalogue-and-a-channels-rules): any tenant's own, or any upstream): its names the channel has no rule for (or one naming a removed source) are taken, each new version placed (`auto`, a new follow's default) or left to be placed by hand (`manual`); `-mode` on a source followed already changes its mode (spec 0053 phase 4c), none keeps it; a passthrough channel's one follow is never changed, but a passthrough channel with no follow (none chosen at its creation, or its upstream removed) follows a fit `duckdb-core` upstream (without `-mode`), taking each name once that upstream brings a build of it; without a source, lists the follows; a channel follows an upstream this way (an upstream is made in no channel) | `SOURCE`, `MODE`, `SET BY`, `SET AT` (a name a follow loses is the event `follow.skip`, `events list -kind follow.skip`) |
| `channel unfollow <tenant>/<channel> <source>` | stops following it; what it placed stays, its rules keep the versions they hold | |
| `channel hold <tenant>/<channel> [<duration>]` | the channel's [hold](../upstreams.md#holds), its delay: an automatic placement waits until an entry's arrival plus it, the one delay it waits for (spec 0053) (`24h`, `2d`; `0` for none); without a duration, shows it | the hold |
| `channel order <tenant> [-type <package type>] [<channel> <channel>... \| -clear]` | [the channels' order](tenants-and-channels.md#the-channels-order) (spec 0043, for the console's display; read in one place: what a promote holder may place by hand, spec 0053): with two channels or more, sets that chain as the whole order of the type (the default without `-type`); `-clear` clears it; without either, prints it | one chain per line: `nightly -> staging -> prod` |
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
| `catalogue list <tenant> [-source <source>] [-name <name>]` | the [catalogue](../upstreams.md#the-catalogue-and-a-channels-rules), every source's entries (spec 0053 phase 5b-5), the tenant's channels' rules beside each; `-source` in one of the forms, matched by the source it names (`upstream-id:<id>` names a live upstream too) | `SOURCE`, `NAME`, `VERSIONS` (newest first), `RULES` (channel=mode), `TAKEN BACK` (the versions taken back) |
| `catalogue sources <tenant>` | the [sources the tenant reads](../catalogue.md#the-sources-a-tenant-reads) (spec 0053 phase 5b-5): those with a build, removed ones too, every live upstream, and its own source; no flag (`2` with one) | `SOURCE` (as routes name it), `KIND`, `NAME`, `OWN`, `REMOVED`, `UPSTREAM` (a live upstream's kind, mode, fetch mode and visibility; `-` otherwise) |
| `catalogue show <tenant> <source> <name>` | an entry's builds, of any source (a removed upstream by `upstream-id:<id>`) | `VERSION`, `PLATFORM`, `SLOT`, `BODY`, `VISIBILITY`, `ORIGIN`, `CREATED`, `RELEASED IN`, `TAKEN BACK` (when it was taken back), `REASON` (the take-back's), `ID` (the build's, for `catalogue purge`); after the table, `summary:` and `icon: <sha256> <width>x<height>` (`-` for none, spec 0036) |
| `catalogue add <tenant> <file\|-> -name <name> [-private]` | puts the tenant's own build into the catalogue (source `tenant:<tenant>`; the file checks always run: spec 0008; its key block's licence keys are recorded), placed at once by the channels whose rules or follows take the tenant's source; anywhere else by hand (`release place … -source tenant:<tenant>`) | the build's id; on standard error, `admin catalogue add <tenant> <name> <version> <platform> <slot> by <actor>` (or `the catalogue already holds the build`), then `admin placed in <channel> (<state>) by <actor>` per placement; a placement that fails prints `placing it: <error> (the placement pass finishes it)` and the command still exits `0` |
| `catalogue list\|show\|add … -type <package type>` | the catalogue of a [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default; this server reads DuckDB extensions only) | |
| `catalogue purge <build-id> [-drop-releases]` | [purges](../upstreams.md#purging-a-build) a build of any source that no release holds (spec 0053 phase 5b-1), a once-released or taken-back one too: its body goes, its row stays a tombstone (the version immutable; the same body published again brings it back); `-drop-releases` purges a taken-back build's dead releases first; `-type` is a usage error (exit `2`): the id names the build, whatever its type | on standard error, `admin catalogue purge <id> <source> <name> <version> <platform> <slot> (<n> releases dropped) by …` |
| `catalogue take-back <source> <name> <version> -reason <text> [-type <package type>]` | [takes back](../upstreams.md#take-backs) a version of any source (`tenant:<tenant>`, `upstream:<name>`, or a removed upstream's `upstream-id:<id>` with the id `upstream show` prints), whether it holds builds of it or not: served and placed nowhere in any tenant from then on, and no build of it arrives again from that source; a version taken back already gets the new reason | on standard error, `admin catalogue take-back … (<n> rows, <n> builds) by …`; for a version taken back already, `admin catalogue take-back … again, its rows taking this reason (<n> rows) by …`, or `the version was taken back already, with this reason` (the same reason by the same actor: nothing changes) |
| `catalogue take-backs [-source <source>] [-name <name>] [-type <package type>]` | every source's take-back rows, a row per build of a version and one for the version | `SOURCE`, `NAME`, `VERSION`, `PLATFORM` and `BODY` (`-` on a version's row), `BY`, `TAKEN`, `REASON` |
| `catalogue lift <source> <name> <version> [-type <package type>]` | lifts every take-back row of the version (the one lift: a tenant's administrators lift none): its builds are served again where releases hold them, the rules and follows that never placed them place them, and an upstream's cells of the name are fetched again at its next run | on standard error, `admin catalogue lift … (<n> rows, <n> builds) by …` |
| `catalogue meta <source> <name> [-summary <text>] [-icon <file.png>] [-docs <url>] [-homepage <url>] [-repository <url>] [-license <text>] [-clear-summary] [-clear-icon] [-clear-docs] [-clear-homepage] [-clear-repository] [-clear-license] [-type <package type>]` | an entry's [metadata](../catalogue.md#give-an-entry-an-icon-and-a-summary): its icon and summary (spec 0036), its links and licence text (spec 0050), on the server's route (`GET` and `PUT /api/v1/catalogue/{source}/extensions/{ext}/meta`), of any source: a tenant's own, an upstream's, a deleted tenant's. Without a flag, printed; with one, the current metadata read and the whole of it written, a member not named keeping its value (the icon by its hash); a member's flag and its `-clear-…` together are a usage error. It reads, then writes: only the icon is guarded by its hash (`409` when it changed), so a change of a text member made by someone else between the two is overwritten | `summary: <text>`, `icon: <sha256> <width>x<height>`, `docs: <url>`, `homepage: <url>`, `repository: <url>`, `license: <text>` (`-` for none), `set: <when> by <actor>`; a write logs `admin catalogue meta <source> <name>` on standard error |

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

## Releases

| Command | What it does | Output |
| --- | --- | --- |
| `release list <tenant>/<channel> [-name <name>]` | `ID`, `NAME`, `VERSION`, `PLATFORM`, `SLOT`, `STATE` (`active`, `deprecated`, `yanked` or `retired`; `(withdrawn)` after it when its build was [taken back](../upstreams.md#take-backs)), `VISIBILITY`, `SEQ`, `CREATED` | |
| `release yank`, `deprecate`, `activate`, `current`, `public`, `private`, `restore` `<tenant>/<channel> <release id>` | changes a release's state, currency or visibility: `deprecate` an active release, `activate` a deprecated one again, `current` makes an active release the one the flat path serves; `restore` a [retired](tenants-and-channels.md#retention) release back to its state before, until the next pass unless the rule or a pin keeps it (pin what must stay: `channel pin`, a channel administrator's act); `yank` is final | |
| `release purge <tenant>/<channel> <release id> [-force]` | deletes a yanked or retired release for good; its slot stays taken; needs `-force` while `gc.interval` is 0 | |
| `release place <tenant>/<channel> -name <name> -source <source> -version <v> [-private] [-not-current] [-type <package type>]` | releases a version's builds from the catalogue here ([placing from the catalogue](../publishing.md#placing-from-the-catalogue)), at once (the channel's delay holds automatic placements only), writing the name's `manual` rule where it has none or one naming a removed source (spec 0053); a taken-back version is refused; its later builds follow; `-type` names the builds' [package type](../concepts.md#packages-and-package-types) (the channel's when left out; another is refused) | the new release ids |

A build reaches a channel from the catalogue: put it there with `catalogue add`, then `release
place` it (or let a rule or a follow take it). A command or flag this page does not list is unknown:
a usage error (exit `2`). [Upgrading](upgrading.md) maps what an older kista had to what is.
Details are in [Publishing](../publishing.md).

## Blocks

| Command | What it does |
| --- | --- |
| `block add <tenant> <body hash> -reason <text>` | bans a body tenant-wide; its releases are yanked and it cannot be released again |
| `block list <tenant>` | `BODY HASH`, `REASON`, `CREATED`, `BY`, `WHAT` (spec 0041: the first of the builds of the body from every source, `+n` for more; `-` for none) |
| `block remove <tenant> <body hash>` | lifts the ban; yanked releases stay yanked |

## Issuers, audiences and grants

| Command | What it does | Output |
| --- | --- | --- |
| `issuer add <tenant> -name <n> -url <issuer URL> [flags]` | adds an issuer record; discovery and the JWKS are fetched at once and must work | |
| `issuer list <tenant>` | `NAME`, `URL`, `JWKS`, `ALGORITHMS`, `REQUIRED CLAIMS`, `ROLES`, `GROUPS`, `CLIENT`, `MAX LIFETIME` | |
| `issuer remove <tenant> <name>` | removes the record and its grants | |
| `issuer console <tenant> <name> -client-id <id> [-scopes a,b] [-audience <a>] [-audience-parameter <p>]` | sets the administration console's public client at that issuer; scopes default to the console's defaults and must include `openid` | |
| `issuer console <tenant> <name> -remove` | removes it | |
| `grant add <tenant> -principal <principal> -verb <verb> [-verb ...] [-channel <c>] [-extension <x> or -extension-group <g>] [-type <t>]` | adds a grant; `-type` is its [package type](../access.md#package-types) (with an extension, `duckdb_extension` by default; without one, `*`, every type); a `publisher:<name>` principal is refused, naming `tenant publisher-key add` (a key holds no grant) | the grant id |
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
`client:<issuer>|<value>` or `issuer:<issuer>` (a publisher key takes no grant). Verbs are
`install`, `admin`, `promote` and `audit`: `publish` is a publisher key's alone (spec 0053 phase
5b-1), and `-verb publish` is refused. Quote principals in the shell: `|` is a pipe. See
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

## Publisher keys

| Command | What it does | Output |
| --- | --- | --- |
| `tenant publisher-key add <tenant> <file.pub or -> [-expires <days>d or <RFC 3339 time>]` | registers a public SSH key (`ssh-ed25519` or `ecdsa-sha2-nistp256`) on the tenant: a request it signs publishes as the tenant (spec 0023; spec 0053); an expiry within `limits.ceilings.publisher_key_lifetime` (a year by default), or none; at most `limits.ceilings.publisher_keys` unexpired keys a tenant (100 by default), and twice that counting expired ones (remove expired keys to add more) | the key id |
| `tenant publisher-key list <tenant>` | `ID`, `FINGERPRINT`, `TYPE`, `TITLE`, `EXPIRES`, `LAST USED`, `CREATED`, `BY` | |
| `tenant publisher-key remove <tenant> <key id> [-take-back-since <RFC 3339 time>]` | removes it: it stops at once; `-take-back-since` takes back every version of the tenant's own source it published at or after the time (a time in the future is refused), with the reason `its publisher key was removed` ([a stolen key](../publishing.md#a-stolen-key)) | with `-take-back-since`, `… N versions published since <time> taken back` on standard error, then `TYPE`, `NAME`, `VERSION` |

See [Publishing](../publishing.md).

## Upstreams

| Command | What it does |
| --- | --- |
| `upstream add <name> -kind <k> -platforms <p,...> [flags]` | adds an upstream of the server's, in no channel (a tenant's channel follows it with `channel follow <tenant>/<channel> upstream:<name>`); `-kind` is `duckdb-core`, `duckdb-community` or `repository` |
| `upstream list` | `NAME`, `KIND`, `MODE` (`mirror (lazy)` for a lazy mirror), `STATE`, `VISIBILITY`, `EXTENSIONS`, `LAST RUN`, `ID` (what names its source once it is removed, `upstream-id:<id>`; a live one is `upstream:<name>`, its name unique on the server) |
| `upstream show <name>` | its id, settings, entries, a `*` mirror's number of discovered names (`discovered:`), requested run, last run and, in bundle mode, the last bundle; a line when this kista is older than its source ([Compatibility](../compatibility.md)) |
| `upstream remove`, `pause`, `resume`, `public`, `private` `<name>` | |
| `upstream sync <name> [-dry-run]` | requests a run; a running `kista serve` takes it (a lazy mirror's: its whole matrix; a dry run: what a scheduled run would fetch) |
| `upstream fetch <name> eager\|lazy` | a mirror's fetch mode ([Lazy mirrors](../upstreams.md#lazy-mirrors)) |
| `upstream duckdb-versions <name> <v,...>\|-` | its own DuckDB versions ([What is fetched](../upstreams.md#what-is-fetched)); `-`: the server's again |
| `upstream cells <name> [-outcome <outcome>]` | `DUCKDB`, `PLATFORM`, `NAME`, `OUTCOME`, `FETCHED`, `DETAIL`; a lazy mirror's `-outcome not_asked` lists the cells offered but not fetched; an outcome no cell records (or a dry run's `would_land`) is refused (spec 0053 phase 4c), and an unknown upstream or a refused caller fails before any table (exit 1); a later page's failure, or a later page that ends where its cursor stood (not printed), exits `1` after the rows read before it |
| `upstream channels <name>` | the channels of any tenant that take the upstream ([Who takes an upstream](../upstreams.md#who-takes-an-upstream)): `TENANT`, `CHANNEL`, `FOLLOW` (`auto`, `manual`, or `-` without a follow), `RULES` (its rules naming the upstream, `auto` or `manual`; a follow's once the channel no longer follows it), `RELEASES` (its releases of it, of any state); a channel of a tenant whose deletion has started is left out; `<name>` may be `upstream-id:<id>`, a removed upstream's only form (its rules and releases listed, its follows gone); an unknown upstream fails before any table (exit 1); a later page's failure, or a later page that ends where its cursor stood (not printed), exits `1` after the rows read before it |
| `upstream credential <name> <credential>` | sets a private upstream's credential by name, a file entry's or a [credential row](../upstreams.md#credential-rows)'s ([Credentials](#credentials)); `-` clears it |
| `upstream licenses <name> [-sync]` | the upstream's last licence relay; `-sync` requests one, which a running `kista serve` takes ([Licensing](../licensing.md)) |
| `upstream names <name>` | the names a mirror's `*` took from its kista remote, one a line ([`*` on a mirror of a kista](../upstreams.md#on-a-mirror-of-a-kista)) |
| `upstream extension add <name> <extension> [-versions <v,...>] [-eager]` | adds or replaces an allowlist entry; `-eager`: a lazy mirror fetches it unasked |
| `upstream extension remove <name> <extension>` | |
| `upstream platform add` or `remove` `<name> <platform>` | |
| `upstream key add` or `remove` `<name> <fingerprint>` | a `repository` upstream's pinned keys |
| `bundle plan [-upstream <name,...>] [-licenses [-license-holder <sub>]] [-o <plan.json>]` | the plan of the server's active bundle-mode upstreams (all, or the named ones), with the pinned bundle keys (`upstreams.bundle_keys`); it names no tenant; to standard output without `-o`. `-licenses` asks for the licences of the names whose files come, of the holder `-license-holder` names (a licence's `sub`) when given |
| `bundle export -plan <plan.json> (-key <key.pem> \| -unsigned) -o <out> [-sync] [-private <prefix>]... [-licenses]` | exports a bundle answering a site's plan from the server's mirrors, or from the signed channel a plan source's prefix names (`<public_url>/<tenant>/<channel>`, or on a single-tenant server `<public_url>/<channel>`); prints `KIND`, `PREFIX`, `FROM`, `COUNTS`, `BYTES`, `ERROR` per source, the listed key fingerprints, the first 20 cells not exported, each licence carried (name, holder, expiry) and the bundle's SHA-256, and exits `1` when a source failed as a whole. `-licenses` carries the licences the plan asks for; without it none go, and it says so ([Exporting a bundle](../upstreams.md#exporting-a-bundle)) |
| `bundle import <file\|-\|blob:default/imports/<name>> [-upstream <name,...>] [-dry-run]` | imports a signed bundle into the server's bundle-mode upstreams; prints `TARGET`, `STATUS`, `COUNTS`, `DETAIL`, the licences' counts and refusals, and exits `1` unless every target was imported, the bundle read whole and the licences could be stored ([Importing a bundle](../upstreams.md#importing-a-bundle)) |
| `bundle list [-limit <n>]` | the server's imports, newest first (`-limit` 50 by default): `ID`, `STARTED`, `STATE`, `DRY RUN`, `MANIFEST`, `CREATED` |
| `bundle show <import id>` | one import: its manifest, exporter, bundle key, input SHA-256, counts per target and the licences it took |
| `bundle reset <upstream>` | clears a bundle-mode upstream's last-bundle mark, so it takes older bundles again |

`upstream add` flags: `-extensions <name,...>` or `*`, `-prefix <https://...>` and
`-keys <sha256:...,...>` (for `repository`), `-public`, `-mode mirror`, `-mode pull-through` or
`-mode bundle`, `-fetch eager` or `-fetch lazy` (a mirror's), `-credential <name>`. See [Upstreams](../upstreams.md).

## Credentials

The server's [credentials](../upstreams.md#private-upstreams): the configuration file's entries,
read, and the [credential rows](../upstreams.md#credential-rows) a server administrator writes with
no restart, as `/api/v1/credentials` does. An upstream names either by `upstream credential`.

| Command | What it does | Output |
| --- | --- | --- |
| `credential list` | the file's entries, `NAME`, `KIND`, `PREFIXES`, `PUBLIC`; then, when there are any, the rows: `ROW`, `PREFIX`, `TOKEN HOST`, `PUBLIC`, `USED BY` (the upstreams that name it, `-` when none does) | |
| `credential show <name>` | a row: its members by the API's names, the upstreams that name it, who made and last changed it and its version; or a file entry's name, kind, prefixes and `allow_public` (never its settings) | a row: `name:`, `origin: row`, `kind:`, `token_url:`, `client_id:`, `scope:`, `audience:` (`-` for none), `prefix:`, `allow_public:`, `used_by:` (`-` for none), `created: <when> by <actor>`, `changed: <when> by <actor>`, `version:`; a file entry: `name:`, `origin: file`, `kind:`, `prefixes:`, `allow_public:` |
| `credential add <name> -prefix <https://…> -token-url <url> -client-id <id> [-scope <s>] [-audience <a>] [-allow-public]` | adds a row; refused without the server's [client key](../signing-keys.md#the-client-key) (`upstreams.client_key`), for a file entry's name, and while an upstream names the name already | the row, as `show` prints it |
| `credential set <name> [-token-url <url>] [-client-id <id>] [-scope <s>] [-audience <a>] [-allow-public=true\|false]` | changes a row: it reads the row, changes the members the flags name, **keeps every member a flag leaves out** (`-scope ''` and `-audience ''` clear theirs), and writes the whole row with the version read, so a change made in between is refused (exit `1`, `changed concurrently`), never overwritten. The name and the prefix never change (`-prefix` is a usage error); a set that changes nothing writes nothing and says so. A file entry is changed in the file | the row |
| `credential remove <name>` | removes a row; refused, naming them, while an upstream names it | |
| `credential check <name>` | one token request for a row now ([Check now](../upstreams.md#credential-rows)), the answer's members printed as the API names them; exits `1` unless the outcome is `ok` | `outcome:`, and `status:`, `error:`, `key_state:`, `host:`, `checked_at:`, `clock_skew_seconds:`, `retry_after_seconds:` when the answer has them |
| `credential client-key` | the server's [client key](../signing-keys.md#the-client-key): its public key, the PKIX PEM block a token endpoint registers, alone on standard output (`… credential client-key > client.pub`), and its fingerprint and protection on standard error. It opens the key as a start does, with every check, and registers its fingerprint as the client key's: run it with the server's configuration. Exits `1` naming `upstreams.client_key` without one | the PEM block; on standard error `fingerprint:` and `protection:` (when the key source tells one) |

## Attachments

Documents are about a source's build ([Attachments](../attachments.md)); the commands act as the
server's routes do (`/api/v1/catalogue/{source}/extensions/{ext}/attachments`), any source by its form.
The CLI acts as the OS, a server administrator: what it writes is the server's (`written_by`
`server`), and it changes any document.

| Command | What it does | Output |
| --- | --- | --- |
| `attachment add <source> <extension> <file or -> -body-hash <h> -kind <k> -media-type <t> -title <t> [-supersedes <id>]` | attaches a document to a body of the source's build of the extension; kinds `sbom`, `vulnerabilities`, `review`, `provenance`, `notes`, `report` | the attachment id |
| `attachment list <source> <extension> [-body-hash <h>]` | every document of the source's entry, whoever wrote it, and the server's documents a purged build's tombstone keeps: `ID`, `SOURCE`, `BODY`, `KIND`, `TITLE`, `WRITTEN BY` (`source` or `server`), `VISIBILITY`, `HEAD`, `BUILD PURGED`, `SUMMARY` | |
| `attachment show <source> <extension> <id> [-content]` | its record (its source, who wrote it), or with `-content` its bytes | |
| `attachment readers` or `administrators` `<source> <extension> <id>` | who may read it, of any document of the entry | |
| `attachment remove <source> <extension> <id>` | any document of the entry | |
| `attachment … -type <package type>` | every attachment command: the extension's [package type](../concepts.md#packages-and-package-types) (`duckdb_extension` by default) | |
| `documents list <tenant>` | the tenant's visibility rows: the entries, of any source, whose documents the tenant sees beyond its own source's: `SOURCE` (by its form: a removed upstream's `upstream-id:<id>`, so its row clears by its id), `NAME`, `TYPE`, `SET BY`, `SET AT`; an unknown tenant fails before any table, a later page's failure, or a later page that ends where its cursor stood (not printed), exits `1` after the rows read before it | |
| `documents set <tenant> <source> <extension> [-type <package type>]` | the tenant sees the entry's documents ([Who sees a document](../attachments.md#who-sees-a-document)); the entry need not have a build yet; a row that is there already is left as it is, and said so. `documents.set` is told in the tenant, at the server, and in the source's tenant when that is another tenant and still writable | |
| `documents clear <tenant> <source> <extension> [-type <package type>]` | no longer (`documents.clear`, told as `documents.set` is); refused when the tenant has no such row | |

See [Attachments](../attachments.md).

## Licences

| Command | What it does |
| --- | --- |
| `license keys <tenant> [<name>] [-source <s>]` | `NAME`, `KEY`, `SOURCES`: the live licence keys in the tenant, of any source's entries (spec 0053 phase 5b-5), each with the entries it is live for, each entry with its builds declaring it (`tenant:acme (builds 2)`): what an import into each accepts (spec 0035); `-source` lists one entry's |
| `license list <tenant> [-source <s>]` | `NAME`, `ENTRY`, `LEVEL`, `PLAN`, `HOLDER`, `STATUS`, `EXPIRES`, `SOURCE`, `VISIBILITY`: the licences the tenant may serve, `ENTRY` the licence's catalogue entry, by its source, `LEVEL` `tenant` (its own) or `server` (a [server row](../licensing.md#server-rows) of its sources' entries: relayed or brought by a bundle), `SOURCE` how it arrived; an entry's own row and server row side by side, its own first (served while it counts); `-source` lists one entry's |
| `license show <tenant> <name> [-source <s>]` | a licence's claims, limits and state (`entry:` its entry, `level:` its level); `-source` where the extension has licences in several entries |
| `license token <tenant> <name> [-source <s>]` | the licence as received |
| `license import <tenant> <file or -> -source <s> [-replace]` | stores a licence under the extension it names, in the entry `-source` names (`upstream:<name>`, `tenant:<tenant>`, `upstream-id:<id>`), verified against that entry's live keys; `-replace` replaces the one stored there; a refusal names its rule (`kid_untrusted`, `older` for a licence older than the one its entry holds from its issuer for its holder, …); the commands on a tenant's licences take `-type <package type>` (`duckdb_extension` by default: a licence is per type and name) |
| `license remove`, `public`, `private` `<tenant> <name> -source <s>` | `-source` names the licence's entry (`remove` also takes a removed source's id form); the writes refuse to run without it, before any call (spec 0035); the tenant's own rows only: a server row it serves is refused (`forbidden`) |
| `license list -server [-source upstream:<name>] [-type <t>]` | the server rows of a package type, as `license list` prints them, each entry as the server's routes name it (`upstream:<name>`, a removed upstream's `upstream-id:<id>`) |
| `license remove`, `public`, `private` `-server <name> -source upstream:<name> [-type <t>]` (a removed upstream's `upstream-id:<id>`) | a server row removed, or made public or private in every tenant that serves it (the relay of its upstream stores a removed one again at its next run while the upstream lists it) |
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
| `blob check` | runs the storage startup checks (the domain pinned to its store, its marker, not public) and prints `domain default ok` |
| `blob verify [-full [-mark] [-unmark]] [-concurrency <n>]` | checks every stored body: present and of its length; `-full` reads every chunk |
| `blob gc [-apply] [-force]` | collects storage garbage; a dry run unless `-apply`; `-apply` needs `-force` while `gc.interval` is 0 |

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
