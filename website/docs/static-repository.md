---
title: A static repository
---

# A static repository with an index

A DuckDB extension repository does not need a server: a directory of signed extension files behind
any web server or object store is one. `kista repo index` writes the **index** of such a tree: a
few small JSON files that say what the repository holds beyond the binaries (each name's builds, a
summary, links and an icon, and the builds taken back), under one signature. It is the format a
kista serves for its own channels. The design is in
[spec 0050](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0050-info-file/spec.md).

:::note
Nothing in kista reads an upstream's index yet: descriptions and icons arriving at a mirror, and a
remote's take-backs shown to its administrators as marks, are a later phase of spec 0053. A remote's
take-backs and yanks are never applied ([a remote's revocations](upstreams.md#revocations-from-a-kista)).
Today a kista mirrors the binaries of a static tree, as before, and DuckDB installs from it.
:::

The command needs no server and no database, and it reads no previous output: every run computes
everything from the tree.

```bash
kista repo index -dir <tree> -key <key file> [-meta <file>] [-revoked <file>]
kista repo index -config <file|env:NAME> -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]
```

## First steps

```bash
# 1. the repository's key (once); keep it out of the tree
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out repo-key.pem
chmod 600 repo-key.pem

# 2. a tree of extensions that carry this key's signature (see "The key")
#    site/v2.0.0/linux_amd64/acl.duckdb_extension.gz
#    site/acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension.gz

# 3. the index, and .well-known when the tree has none
kista repo index -dir site -key repo-key.pem

# 4. upload, the root last (see "Upload order")
```

And in DuckDB, with the repository at `https://ext.example.org/prod`:

```sql
CREATE EXTENSION REPOSITORY r WITH PREFIX 'https://ext.example.org/prod';
INSTALL acl FROM r;
LOAD acl FROM r;
```

Registering by the prefix alone reads the key from `.well-known/duckdb-extension-repo.json`, which
DuckDB does through httpfs: httpfs must be loaded first, or the key given in the statement
(`USING PUBLIC KEYS '…'`). See [Keys](duckdb.md#keys) and
[Bootstrapping httpfs](duckdb.md#bootstrapping-httpfs).

## The tree

`-dir` is the directory the repository's prefix serves, in DuckDB's two layouts:

```text
<duckdb version>/<platform>/<name>.duckdb_extension.gz                      flat: INSTALL x FROM r
<name>/<version>/<duckdb version>/<platform>/<name>.duckdb_extension.gz     versioned: INSTALL x FROM r VERSION 'v'
```

Over HTTP, DuckDB's built-in client asks for the `.gz` name only, and httpfs for the `.gz` name
first ([Two ways DuckDB downloads](duckdb.md#two-ways-duckdb-downloads)): a served tree holds the
`.gz` files. The plain file (`<name>.duckdb_extension`) may sit beside one or stand for it; the
command reads both.

Every extension file in the tree is read, and the run is refused, naming the file, when one:

- is at a path that is in neither layout, or under another platform or version than its footer
  names (the first directory of a versioned path is the extension's name);
- is a C++ build (ABI `CPP` or `C_STRUCT_UNSTABLE`) under another DuckDB version than its footer
  names: DuckDB would not load it there. A C API build (`C_STRUCT`) is not checked against its
  directory: it is served under every DuckDB version that takes its C API version;
- is not what kista would take as a build: a footer that does not parse, a name, version or
  platform outside the grammar ([What is checked](publishing.md#what-is-checked));
- **does not carry the key's signature**;
- is another build than the file of the same name beside it (the plain file and its `.gz` are one
  build);
- is not a regular file.

**A link anywhere in the tree refuses the run**, a file or a directory, the index's own directories
included: the tree is what the web server will serve, and the command neither describes nor
overwrites what a link points at. `-dir` itself may be reached through a link.

Other files are left alone. The top-level directories `-/` and `.well-known/` hold no extensions.

## The key

One key signs a tree: its extensions and its index.

- Without `-config`, `-key` is the private key file: an unencrypted RSA-2048 key in PEM (PKCS#8 or
  PKCS#1), readable by its owner only (mode `0600`), the form a `file:` channel key has
  ([Signing keys](signing-keys.md)).
- With `-config`, `-key` is a **signer reference** (below), so a vault or a KMS signs the index.
- **The command signs no extension.** Each must already carry that key's signature: built with
  [hugr-lab/extension-ci-tools](https://github.com/hugr-lab/extension-ci-tools), or downloaded from
  a kista channel whose key it is. A tree of DuckDB-signed builds cannot be indexed.
- `.well-known/duckdb-extension-repo.json` is written with the key when the tree has none. A file
  that is there is never rewritten, and must list **the key and no other**: its member
  `signature_keys` (by that exact name, once) holds only that key, in a form DuckDB takes. A file
  that lists a second key refuses the run: every extension in the tree is signed by one.

To look at a file before or after a run:

```bash
openssl pkey -in repo-key.pem -pubout -out repo-key.pub           # the public key
kista ext inspect acl.duckdb_extension -key repo-key.pub          # body hash, footer, signature
gunzip -c acl.duckdb_extension.gz > /tmp/acl.duckdb_extension     # a .gz file: inflate it first
```

### A key in a vault or a KMS: `-config`

`-config <file|env:NAME>` takes a **complete, valid kista configuration**, exactly as
`kista admin -config` takes it: the server's own file is the intended input. `KISTA_*` environment
variables apply to it and are checked as for `kista admin`. Only its
[`signers`](configuration.md) part is used: `-key` is then a reference, `file:<name>` or
`<source>:<key>`, resolved as a channel key's registration resolves one (the source's allow list,
the key's checks, a probe signature). No database is opened, and nothing is contacted but the key
source. The metadata limits below stay the defaults whatever the configuration says.

A minimal configuration that passes (the database is named because a configuration must name one;
it is never opened):

```yaml
# repo-index.yaml
store: { kind: sqlite, sqlite: { path: /var/lib/kista/unused.db } }
signers:
  sources:
    - name: transit
      kind: vault
      allow: ["ext-"]
      vault:
        address: https://vault.example.org
        mount: transit
        software_keys: true
        auth: { kind: token_file, token_file: /run/secrets/vault-token }
```

```bash
kista repo index -config repo-index.yaml -dir site -key transit:ext-prod:v1
```

See [Signing keys](signing-keys.md) for each kind of source and its reference.

## What it writes

```text
<dir of each build>/<name>.info.json     the build's info: name, version, platform, body hash
-/artifacts/<name>/<sha256>              an icon
-/index/<name>.info.json                 the name's part: metadata, builds, revoked builds
-/index.info.json                        the root: every name with its part's hash, signed
.well-known/duckdb-extension-repo.json   only when the tree had none
```

- **One build is one (version, platform, body hash)**, wherever it sits. A build at several paths
  (the flat and the versioned one, or under several DuckDB versions) has the same info, byte for
  byte, at each, and its part lists it once. The path the part names is the versioned one when the
  build has one, and the first in byte order among several of a kind.
- An info lists no documents: a static tree has no issuer of reports.
- Only the root is signed. It names each part by its SHA-256, and a part names each info by its
  SHA-256, so the one signature covers them all.
- The root's `package_type` is `duckdb_extension`.

**The output is deterministic**, apart from the root's `issued_at` (the time of the run, shown by
readers and ordering nothing): a second run on a clean checkout of the same tree writes the same
infos, parts and artifacts, and a root that differs in `issued_at` and its signature only.

**A refused tree is left as it was**: everything is checked before anything is written. Each file
is first written whole beside its place, as `.kista-repo-index-<random>`, and only when all are on
disk is each renamed into place, in upload order. An I/O error while writing may leave part of the
output (the message names the files already replaced): run again. A run that was killed can leave
`.kista-repo-index-*` files behind; the next run removes them from the directories it writes to
(it removes nothing else, and nothing when it refuses the tree). A `.gz` extension is inflated
into a temporary file in the system's temporary directory (`$TMPDIR`) while it is read, so that
directory needs room for the largest extension.

**Stale files are not removed.** After a build or a name leaves the tree, delete what the earlier
runs wrote for it: the `<name>.info.json` beside the removed build, and, to start clean, the whole
`-/` directory before a run. Nothing in a new index refers to them, but a web server would still
serve them.

The format's sizes are never worked around: a part over 4 MiB (in practice, one name with
thousands of revoked rows) is refused by name, and nothing is cut.

## Upload order

The command prints the files it wrote, relative to the tree, in the order to upload them:

1. **artifacts and infos** (and `.well-known`, when it was written),
2. then **parts**,
3. **the root last**.

A reader starts at the root. In this order a new root never names a part, or a part an info, that
is not there yet. While a republish is under way a reader can still catch the old root with a new
part: the part then does not match the hash its root names, the reader reads the root again once,
and otherwise takes it up at its next pass. With a tool that syncs a whole directory, sync
everything but `-/index.info.json`, then copy that file:

```bash
kista repo index -dir site -key repo-key.pem -meta meta.yaml -revoked revoked.yaml
aws s3 sync site s3://<bucket>/<prefix> --exclude '-/index.info.json'
aws s3 cp site/-/index.info.json s3://<bucket>/<prefix>/-/index.info.json
```

## Metadata: `-meta`

A YAML mapping with the one key `extensions`, a mapping by extension name. Every member of an
entry is optional:

```yaml
extensions:
  acl:
    summary: Row and column access control for DuckDB
    docs: https://example.org/acl/docs
    homepage: https://example.org/acl
    repository: https://example.org/src/acl
    license: Apache-2.0
    icon: icons/acl.png        # relative to this file's directory, or absolute
  otel:
    summary: OpenTelemetry traces for queries
```

Each value passes the checks a kista applies to an administrator's write
([An entry's icon and summary](publishing.md#an-entrys-icon-and-summary)). The limits are the
**defaults** of a server's `metadata.*` settings, with `-config` too:

| Member | Rule |
| --- | --- |
| `summary` | plain text on one line, at most 160 characters |
| `license` | plain text on one line, at most 100 characters (text, not an SPDX expression) |
| `docs`, `homepage`, `repository` | an absolute `https` URL without credentials, in ASCII, at most 400 bytes |
| `icon` | a path to a square PNG, 64 to 512 pixels a side, at most 256 KiB, under the icon's strict PNG rules |

A name the file describes must have a build in the tree or a row in `-revoked`.

## Builds taken back: `-revoked`

A YAML mapping with the one key `revoked`, a list of the builds the repository took back, each
once:

```yaml
revoked:
  - name: acl
    version: 1.4.1
    platform: linux_amd64
    body_hash: "5f2c…"          # 64 hex characters; quote it
    state: withdrawn            # withdrawn, blocked or yanked
    reason: a regression in row filters
```

- `name`, `version`, `platform`, `body_hash` and `state` are required. `state` is one of the
  [index's revoked states](index-files.md), strongest first: `withdrawn` (taken back), `blocked`,
  `yanked`. `reason` is optional: printable text on one line, at most 400 bytes.
- **Take the `body_hash` before you delete the build.** It is in the `<name>.info.json` beside the
  build and in the name's part (`-/index/<name>.info.json`, under `builds`) from the last run, and
  `kista ext inspect` prints it for the file.
- **The build's files must be gone from the tree**: a build taken back is served at no path. A row
  whose body is still in the tree under that name, at any path and whatever version its file
  claims, refuses the run. Keep the row for as long as the repository should say so: a reader never
  takes a row's absence as "restored".
- A name whose every build was taken back still gets a part, with its rows and no builds.

## Strict files

Both files are part of kista's [compatibility promise](compatibility.md#the-files-of-kista-repo-index):
a later release reads what this one reads. They are read exactly, so a typing error is never
silently ignored. The run is refused for:

- more than one YAML document; an unknown key, at the top or in an entry; a key or a name twice;
- an anchor, an alias, a merge key, or an explicit tag (`!!binary`);
- an entry or a row without a value (`acl:` alone, a bare `-`);
- **a value YAML does not read as text.** `version: 1.10` is the number 1.1 to YAML, and a
  `body_hash` of digits alone is a number too: the command refuses each and says "quote it"
  (`version: "1.10"`), instead of keeping a spelling you did not write.

An empty file lists nothing. A top-level key without a value is refused like any other member
without one: for none, write `extensions: {}` or `revoked: []`. A `reason` is on one line, so write
it plain or quoted, not as a block scalar (`|` keeps a line break at its end).

The files are YAML as kista's YAML library reads it, with YAML 1.1's rules for what is text; a
`%YAML 1.2` directive is refused.

Neither file has a size limit of its own; a path that is not a regular file (a directory, a device)
is refused before it is opened.

## Exit codes

`0` when the index was written; `1` when the run was refused or failed (the reason, with the file,
on standard error); `2` for a usage error, with its reason before the help.
