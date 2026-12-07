---
title: A static repository
---

# A static repository with an index

A DuckDB extension repository does not need a server: a directory of signed extension files behind
any web server or object store is one. `kista repo index` writes the **index** of such a tree: a
few small JSON files that say what the repository holds beyond the binaries (each name's builds, a
summary, links and an icon, and the builds taken back), under one signature. It is the same index a
kista serves for its own channels, so a kista can read a static tree as it reads another kista. The
design is in
[spec 0050](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0050-info-file/spec.md).

:::note
Reading an upstream's index (descriptions, icons and revocations arriving at a mirror) is delivered
in a later phase of spec 0050. Until then a kista mirrors the binaries of a static tree, as before.
:::

The command needs no server and no database, and it reads no previous output: every run computes
everything from the tree.

```bash
kista repo index -dir <tree> -key <key file> [-meta <file>] [-revoked <file>]
kista repo index -config <file|env:NAME> -dir <tree> -key <signer reference> [-meta <file>] [-revoked <file>]
```

## The tree

`-dir` is the directory the repository's prefix serves, in DuckDB's two layouts:

```text
<duckdb version>/<platform>/<name>.duckdb_extension.gz                      flat: INSTALL x FROM r
<name>/<version>/<duckdb version>/<platform>/<name>.duckdb_extension.gz     versioned: INSTALL x FROM r VERSION 'v'
```

The plain file (`<name>.duckdb_extension`) may sit beside the `.gz` one or stand for it. Every
extension file in the tree is read, and the run is refused, naming the file, when one:

- is at a path that is in neither layout, or under another platform or version than its footer
  names (the name of a versioned path's first directory is the extension's);
- is not what kista would take as a build: a footer that does not parse, a name, version or
  platform outside the grammar ([What is checked](publishing.md#what-is-checked));
- **does not carry the key's signature**;
- is another build than the file of the same name beside it (the plain file and its `.gz` are one
  build).

Other files are left alone. The directories `-/` and `.well-known/` are not read for extensions.

## The key

One key signs a tree: its extensions and its index.

- Without `-config`, `-key` is the private key file: an unencrypted RSA-2048 key in PEM (PKCS#8 or
  PKCS#1), readable by its owner only (mode `0600`), the form a `file:` channel key has
  ([Signing keys](signing-keys.md)).
- With `-config <file|env:NAME>`, `-key` is a **signer reference**, `file:<name>` or
  `<source>:<key>`, so a vault or a KMS signs the index and the key never leaves it. The
  configuration is a kista configuration, given as `kista admin` takes it and read for its
  [`signers`](configuration.md) block alone: the reference is resolved as a channel key's
  registration resolves one (the source's allow list, the key's checks, a probe signature). No
  database is opened and no server is contacted but the key source.
- **The command signs no extension.** Each must already carry that key's signature: built with
  [hugr-lab/extension-ci-tools](https://github.com/hugr-lab/extension-ci-tools), or downloaded from
  a kista channel whose key it is. A tree of DuckDB-signed builds cannot be indexed.
- `.well-known/duckdb-extension-repo.json` is written with the key when the tree has none, so
  `CREATE EXTENSION REPOSITORY r WITH PREFIX '…'` finds it. A file that is there must list the key,
  or the run is refused; it is never rewritten.

Check a file's signature and body hash at any time with
[`kista ext inspect <file> -key <public key>`](administration/commands.md#kista-ext).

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

Files of an earlier run that the tree no longer needs (the part of a name that is gone, an old
icon) are not removed; nothing refers to them. Delete `-/` before a run to start clean.

The format's sizes are never worked around: a part over 4 MiB (in practice, one name with
thousands of revoked rows) is refused by name, and nothing is cut.

## Upload order

The command prints the files it wrote, relative to the tree, in the order to upload them:

1. **artifacts and infos** (and `.well-known`, when it was written),
2. then **parts**,
3. **the root last**.

A reader starts at the root, so until the root is replaced it sees the previous index whole; in
this order it never finds a root that names a part, or a part that names an info, that is not there
yet. With a tool that syncs a whole directory, sync everything but `-/index.info.json`, then copy
that file:

```bash
kista repo index -dir site -key repo-key.pem -meta meta.yaml -revoked revoked.yaml
aws s3 sync site s3://<bucket>/<prefix> --exclude '-/index.info.json'
aws s3 cp site/-/index.info.json s3://<bucket>/<prefix>/-/index.info.json
```

## Metadata: `-meta`

YAML keyed by extension name. Every member is optional:

```yaml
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
**defaults** of a server's `metadata.*` settings, with `-config` too (only its signers are read):

| Member | Rule |
| --- | --- |
| `summary` | plain text on one line, at most 160 characters |
| `license` | plain text on one line, at most 100 characters (text, not an SPDX expression) |
| `docs`, `homepage`, `repository` | an absolute `https` URL without credentials, in ASCII, at most 400 bytes |
| `icon` | a square PNG, 64 to 512 pixels a side, at most 256 KiB, under the icon's strict PNG rules |

A name the file describes must have a build in the tree or a row in `-revoked`.

## Builds taken back: `-revoked`

A YAML list of the builds the repository took back, each once:

```yaml
- name: acl
  version: 1.4.1
  platform: linux_amd64
  body_hash: 5f2c…            # 64 hex characters, as kista ext inspect prints
  state: withdrawn            # withdrawn, blocked or yanked
  reason: a regression in row filters
```

- `state` is one of a kista's [revocation states](upstreams.md#revocations-from-a-kista), strongest
  first: `withdrawn`, `blocked`, `yanked`. `reason` is optional: printable text on one line, at
  most 400 bytes.
- **The build's files must be gone from the tree**: a build taken back is served at no path, and a
  row whose build is still there refuses the run. Keep the row for as long as the repository should
  say so: a reader never takes a row's absence as "restored".
- A name whose every build was taken back still gets a part, with its rows and no builds.

## Strict files

Both files are part of kista's [compatibility promise](compatibility.md): a later release reads
what this one reads. They are parsed strictly, so a typing error is never silently ignored: one
YAML document; an unknown key, a key or a name twice, an anchor, an alias or a merge key refuses
the run. Neither file has a size limit of its own; a path that is not a regular file is refused. Quote a version that YAML would read as a number with a different spelling (`"1.10"`).

## Exit codes

`0` when the index was written; `1` when the run was refused (the reason, with the file, on standard
error; nothing was written); `2` for a usage error.
