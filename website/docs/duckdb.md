---
title: Using kista from DuckDB
---

# Using kista from DuckDB

DuckDB 2.0 uses a kista channel as a trusted extension repository with no plugin. This page shows
the SQL a client runs, what DuckDB requests, and the server settings each case needs. The behaviour
described here is that of the DuckDB commit in `e2e/DUCKDB_PIN` (the v2.0.1 release), most of it
confirmed by kista's end-to-end tests; the source locations are in
[spec 0001](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0001-architecture/spec.md)
("DuckDB behaviour relied on").

## The short version

```sql
SET allow_extension_repositories = 'allowed';
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'https://extensions.example.com/acme/prod';
INSTALL tresor FROM corp;
LOAD tresor FROM corp;
```

The prefix is `<public_url>/<tenant>/<channel>`; on a single-tenant server (the default) its
tenant's channels are also at `<public_url>/<channel>`: when `acme` is the server's tenant, here
also `https://extensions.example.com/prod`
([The server's flavour](configuration.md#the-servers-flavour)). Without `USING PUBLIC KEY`, DuckDB
reads the keys from the channel's `.well-known` file, which needs httpfs (see [Keys](#keys)).

## URL layout

Every channel answers these paths under its prefix, `/<tenant>/<channel>` or, on a single-tenant
server, also `/<channel>` for its tenant's channels. Both prefixes give the same answers, byte for
byte. They are two strings wherever a client compares prefixes: a DuckDB secret's `SCOPE`
`'https://host/main/'` does not match `https://host/prod/…`, so scope a secret to the prefix the
client registered, or to `'https://host/'` on a single-tenant server. A host-wide scope also sends
the token to the server's `/api/` and `/ui/`, which is the party it was issued for; use it only on
a host that serves kista alone, never on a host shared with something else.

| Path | What |
| --- | --- |
| `/<tenant>/<channel>/.well-known/duckdb-extension-repo.json` | the channel's trusted keys, `{"signature_keys": ["-----BEGIN PUBLIC KEY-----…"]}`; signed channels only, always public |
| `/<tenant>/<channel>/<duckdb_version>/<platform>/<name>.duckdb_extension.gz` | the **flat** path: the current release for that DuckDB version and platform |
| `/<tenant>/<channel>/<name>/<ext_version>/<duckdb_version>/<platform>/<name>.duckdb_extension.gz` | the **versioned** path: one extension version |
| `/<tenant>/<channel>/-/licenses/<name>` | the licence a licensed extension's SDK reads; signed channels only ([Licensing](licensing.md)) |
| `/<tenant>/<channel>/-/licenses` | the licences the caller may use in the channel, for a downstream kista's relay |
| `/<tenant>/<channel>/-/usage/<name>` | `POST`: a licensed extension's usage report; signed channels only ([Licensing](licensing.md#usage-reports)) |
| `/<tenant>/<channel>/-/revocations[/<cursor>]` | the channel's revoked releases in the caller's view (taken back, with the take-back's reason; blocked; yanked): `{"api":1,"rows":[{name, version, platform, body_hash, state, reason}],"next"}`, 1,000 rows a page, the next page by path; signed channels only. No kista reads it ([a remote's revocations](upstreams.md#revocations-from-a-kista) are never applied), and a later phase of spec 0053 drops it |
| `/<tenant>/<channel>/-/names[/<cursor>]` | the extension names the channel serves in the caller's view, for a downstream kista's `*`: `{"api":1,"names":[...],"next"}`, 500 a page, the next page by path; signed channels only ([`*` on a mirror of a kista](upstreams.md#on-a-mirror-of-a-kista)) |
| `/<tenant>/<channel>/-/index.info.json`, `-/index/<name>.info.json`, `-/artifacts/<name>/<sha256>`, and `<name>.info.json` beside a build's file in either layout | the channel's [index](index-files.md) (spec 0050): its signed root and each name's part in the caller's view, an icon a part lists, and a build's info, answered as the binary beside it; `GET` and `HEAD`, signed channels only |

The `-` routes are kista's own, for the SDK and downstream kistas. `-/revocations` and `-/names`
answer in the caller's view (anonymous: public releases; a token: what it may install too) with an
`ETag` bound to that view; a suspended tenant answers `-/revocations` to its install holders only,
and `-/names` to nobody.

- `<duckdb_version>` is DuckDB's release tag (`v2.0.0`) or, on a development build, its source id
  (`eb0d9df48e`). `<platform>` is what `PRAGMA platform` returns (`linux_amd64`, `osx_arm64`, ...).
- Each binary path also answers without `.gz`. The `.gz` answer is always gzip; the plain one is the
  uncompressed file. Both answer `GET` and `HEAD` with an `ETag` and `304` on a matching
  `If-None-Match`; the `.gz` answer also takes a single `Range`.
- kista never redirects: DuckDB's built-in client does not follow redirects.
- `/healthz` and `/readyz` are the health checks; `/api/` and `/ui/` are the HTTP API and the
  console, on `https` only.

## Two ways DuckDB downloads

Which HTTP client DuckDB uses decides what works:

| Prefix | Client | What it does |
| --- | --- | --- |
| `http://…`, httpfs not loaded | DuckDB's built-in client | one `GET` of the `.gz`; no `HEAD`, no fallback, never an `Authorization` header |
| `https://…` | httpfs | checks the `.gz`, then the plain name; sends the Bearer token of a matching http secret |
| `http://…`, httpfs loaded | httpfs | DuckDB changes the scheme to `https` on the **same host and port** first |

So:

- public releases can be installed over plain `http` with no extension loaded, which is how a client
  gets httpfs in the first place;
- private releases need `https` and httpfs, because only httpfs sends a token;
- once httpfs is loaded, an `http://host:8080` prefix is fetched as `https://host:8080`. Serve both
  schemes on one port with a `dual` listener, or use the default ports (`http` on 80, `https` on
  443).

```yaml title="kista.yaml"
serve:
  public_url: https://extensions.example.com
  listeners:
    - addr: 0.0.0.0:443
      scheme: https
      tls:
        cert_file: /etc/kista/tls.crt
        key_file: /etc/kista/tls.key
    - addr: 0.0.0.0:80
      scheme: http            # public releases for the bootstrap; no tokens, no API
```

A `dual` listener (`scheme: dual`, with `tls`) answers TLS and plain `http` on one port. Behind a TLS
proxy, use `scheme: https` with `behind_proxy: true` and set `serve.trusted_proxies`. The key file
follows [Files kista reads](security.md#files-kista-reads). A `health` listener adds a probe port
that DuckDB never uses. See [Configuration](configuration.md) for every listener setting.

## Allowing repositories

```sql
SET allow_extension_repositories = 'allowed';
```

A repository added by its prefix needs `allowed`. Since DuckDB v2.0.1 the setting starts as `hosts`:
repositories created earlier are still trusted and can be installed and loaded from, but a new one
can be added only by its host (`CREATE EXTENSION REPOSITORY <host>;`, for a host that publishes the
file DuckDB reads for it), not by a prefix. This page adds repositories by prefix. While the database is running the setting can only
be tightened, in this order: `hosts`, `allowed`, `hosts_only` (only repositories registered by their
host are trusted), `forbidden` (nothing can be added, and existing repositories are distrusted too).
It can be set to any value at startup.

On DuckDB v2.0.0 the setting starts as `undecided` instead, with the same meaning for a prefix, and
has no `hosts` or `hosts_only`. The statement above is the same on both.

DuckDB keeps each repository in its `extension_repository_directory`, so it survives the session.
`CREATE OR REPLACE EXTENSION REPOSITORY` changes one; `DROP EXTENSION REPOSITORY` removes it.
`duckdb_extension_repositories()` lists them with their prefixes and key fingerprints.

## Keys

DuckDB pins a channel's keys when the repository is created and checks them on **every `LOAD`**, not
only at `INSTALL`. There are two ways to give them.

**From `.well-known`.** With no key in the statement, DuckDB reads
`<prefix>/.well-known/duckdb-extension-repo.json`:

```sql
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'https://extensions.example.com/acme/prod';
```

DuckDB reads this file through httpfs: on an `http(s)` prefix, when httpfs is not loaded and DuckDB
cannot autoload it, the statement fails with a `Missing Extension Error`. The read does not see a setting made with a plain `SET` in the session: for a server whose
certificate comes from a private CA, set the CA for the whole database first
(`SET GLOBAL ca_cert_file = '…'`), or give the key instead. An http secret whose scope matches the
URL applies, so its token goes with this request too; kista ignores it there.

**In the statement.** `USING PUBLIC KEY` and `USING PUBLIC KEYS` are the same clause: a
comma-separated list of one or more keys, each an SPKI PEM string or base64 DER:

```sql
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'http://extensions.example.com/acme/prod'
  USING PUBLIC KEYS '-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA…
-----END PUBLIC KEY-----', '-----BEGIN PUBLIC KEY-----
…
-----END PUBLIC KEY-----';
```

Get the keys from the server administrator (`kista admin wellknown acme/prod`) or from the
`.well-known` URL. Compare the fingerprints `CREATE` reports with the ones the administrator lists
(`kista admin key list acme/prod`): both are `sha256:` and the hex SHA-256 of the key.

When the channel's keys rotate, a client recreates the repository with the new key set
(`CREATE OR REPLACE …`, or both keys in `USING PUBLIC KEYS`). An extension installed before the
rotation keeps loading as long as its signing key is still pinned. See
[Key rotation](administration/key-rotation.md).

## Bootstrapping httpfs

A client that needs `https` (private extensions, `.well-known`) first needs httpfs. If DuckDB
publishes httpfs for the client's version, it comes from DuckDB's autoinstall or from a passthrough
channel. Otherwise it comes from a public signed channel over plain `http`, with the key given:

```sql
SET allow_extension_repositories = 'allowed';

-- 1. plain http, DuckDB's built-in client, key in the statement
CREATE EXTENSION REPOSITORY boot WITH PREFIX 'http://extensions.example.com/acme/prod'
  USING PUBLIC KEY '-----BEGIN PUBLIC KEY-----
…
-----END PUBLIC KEY-----';
INSTALL httpfs FROM boot;
LOAD httpfs FROM boot;

-- 2. https from now on: .well-known, tokens
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'https://extensions.example.com/acme/prod';
INSTALL tresor FROM corp;
LOAD tresor FROM corp;
```

The channel must hold httpfs as a public release for the client's DuckDB version and platform.
kista serves public releases over plain `http` for this reason: the signature protects them, not the
transport. Private releases are never served over `http`.

## Install and load

```sql
INSTALL my_ext FROM corp;      -- the current release, flat path
LOAD my_ext FROM corp;
```

- DuckDB keeps an install from a named repository under `…/repositories/<repo>/`. Installs of the
  same name from two repositories coexist, and `LOAD my_ext FROM r2` refuses one installed from
  `r1`.
- A bare `LOAD my_ext` checks DuckDB's own core keys, not the channel's. Always load with `FROM`.
- Autoloading never installs a replacement of a core extension (your own `httpfs` in a signed
  channel): it accepts DuckDB's key only. Install and load it explicitly, `INSTALL httpfs FROM corp`
  and `LOAD httpfs FROM corp`. Whether a later autoload loads the copy such an install left in the
  extension directory is not verified at kista's DuckDB pin.
- A `C_STRUCT` (C API) build is served under every DuckDB version of the channel that accepts it;
  a `CPP` or `C_STRUCT_UNSTABLE` build only under its exact DuckDB version.
- From a channel a [lazy mirror](upstreams.md#lazy-mirrors) fills, the first `INSTALL` of an
  extension not fetched yet for your DuckDB version and platform is answered `503` with
  `Retry-After: 5` while kista fetches it, which DuckDB retries by itself, so the `INSTALL` usually
  succeeds within about 40 seconds. It takes a token with `install` on the extension: an anonymous
  request asks for nothing.

## Version pinning

```sql
INSTALL my_ext FROM corp VERSION '1.2.0';
LOAD my_ext FROM corp;
```

`VERSION` makes DuckDB request the versioned path with the version verbatim. That path serves an
`active` or `deprecated` release of that version; a yanked one is served nowhere, and neither is one
the channel's [retention](administration/tenants-and-channels.md#retention) retired (DuckDB gets the
same answer as for a version that never existed; a pin keeps a version a node must keep finding).
Without `VERSION` DuckDB gets the channel's current release.

A version in a channel never changes its body: a fix is a new version. So pinning the extension
version and the repository is enough; there is no need to pin a hash, which would change on every
key rotation anyway.

## Updating

Update one extension with `FORCE INSTALL`:

```sql
FORCE INSTALL my_ext FROM corp;                     -- the current release
FORCE INSTALL my_ext FROM corp VERSION '1.3.0';     -- a given version
```

`UPDATE EXTENSIONS` depends on the DuckDB version:

- **Since v2.0.1 a bare `UPDATE EXTENSIONS` also updates installs from a named repository**, a kista
  channel included. It asks the repository's flat path, so **an install made with `VERSION` is
  replaced by the channel's current release**: a client that pins versions must not run it. From an
  `https` prefix it downloads every such extension again each time (DuckDB keeps no `ETag` for
  those).
- **A bare `UPDATE EXTENSIONS` is all or nothing.** When any one extension cannot be downloaded, the
  whole statement fails with `Extension updating failed when trying to install '<name>'` and
  reports nothing for the others, DuckDB's own extensions included. For a kista channel that is: the
  server cannot be reached, the token of a private extension is missing or has expired in that
  session, or the extension is no longer served for this DuckDB version and platform (yanked,
  retired). Update one extension with `FORCE INSTALL`, as above, or create the secret first.
- `UPDATE EXTENSIONS (my_ext)` looks only at DuckDB's own folder and answers that an extension from
  a named repository is not installed.
- On v2.0.0 neither form sees an install from a named repository.

Moving a client from one channel to another means a new repository name, or
`CREATE OR REPLACE EXTENSION REPOSITORY` of the same name with the new prefix followed by
`FORCE INSTALL` (or, since v2.0.1, a bare `UPDATE EXTENSIONS`). A channel's prefix never changes,
because DuckDB records it with each install.

## Private extensions

A private release is served only over `https`, to a request with a Bearer token that holds `install`
on it. DuckDB sends a token through httpfs from an http secret whose `SCOPE` matches the URL:

```sql
LOAD httpfs FROM boot;   -- see "Bootstrapping httpfs"

CREATE SECRET corp_token (
  TYPE http,
  BEARER_TOKEN 'eyJhbGciOi…',
  SCOPE 'https://extensions.example.com/acme/prod/'
);
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'https://extensions.example.com/acme/prod';
INSTALL private_ext FROM corp;
LOAD private_ext FROM corp;
```

- **End the scope with a slash.** DuckDB matches a scope by plain string prefix (the longest match
  wins), so `…/acme/prod` without the slash also sends the token to `…/acme/prod2/` and to any
  tenant whose name starts the same way.
- The token is a JWT from one of the tenant's issuers. Its audience must be the tenant's canonical
  URL, `<public_url>/<tenant>` (for example `https://extensions.example.com/acme`), or an audience
  the server administrator assigned to the tenant (`kista admin tenant audience add`).
- Without a valid token every non-public path answers `401`; with a valid token but no grant it
  answers `404`, exactly like a missing path. DuckDB reports both as a failed install.
- The token is only read on `https` requests. DuckDB's built-in client never sends one.
- tresor keeps the secret's token fresh on hugr nodes.

On the server side the administrator adds an issuer, a grant and makes the release private:

```bash
kista admin -config kista.yaml issuer add acme -name corp -url https://idp.example.com/realms/corp
kista admin -config kista.yaml grant add acme -principal 'subject:corp|alice' -verb install -channel prod
kista admin -config kista.yaml catalogue add acme private_ext.duckdb_extension -name private_ext -private
kista admin -config kista.yaml release place acme/prod -name private_ext -source tenant:acme -version v1.0.0
```

See [Access](access.md) for issuers, claims, principals and grants.

## Autoloading and the passthrough channel

DuckDB treats `custom_extension_repository`, `autoinstall_extension_repository` and
`INSTALL x FROM '<url>'` as **core-typed**: a binary from such a URL must carry DuckDB's own core
signature, and autoloading works only there. A signed channel's binaries are refused on that path.

A **passthrough** channel serves DuckDB's core binaries byte-identical, so a client can autoload core
extensions from your server, for example on a network without internet access:

```sql
-- where autoloading installs core extensions from
SET autoinstall_extension_repository = 'http://extensions.example.com/acme/core';
SET autoinstall_known_extensions = true;
SET autoload_known_extensions = true;
SELECT '127.0.0.1'::INET;   -- inet is installed from the passthrough channel and loaded

-- where a plain INSTALL x (no FROM) installs from
SET custom_extension_repository = 'http://extensions.example.com/acme/core';
INSTALL spatial;
LOAD spatial;
```

`duckdb_extensions()` shows the channel's prefix in `installed_from`. A plain `http://` URL here uses DuckDB's built-in client, so autoloading works
before httpfs is available; the channel answers the same bytes over `https`.

- A passthrough channel serves only `duckdb-core` extensions, mirrored from `extensions.duckdb.org`
  into the catalogue for the upstream's DuckDB versions (the server's registered ones, or its own
  list); the channel serves those of its own DuckDB versions. Community extensions would fail
  DuckDB's core-key check.
- It has no keys and no `.well-known` file, and it never looks at a token: its releases are public
  to anyone who can reach it. Its guarantee is the allowlist of the upstream it follows.
- It is one follow of a `duckdb-core` upstream (spec 0053), and serves every name its upstream
  brought, whatever the tenant's signed channels hold; while its upstream is private or lazy, or
  once it is removed, it serves nothing. A client
  names the repository it installs from: `INSTALL httpfs FROM <signed channel>` takes the tenant's
  own build, autoloading installs DuckDB's from the passthrough channel.

The server side:

```bash
kista admin -config kista.yaml upstream add core-pass -kind duckdb-core \
  -platforms linux_amd64,osx_arm64 -extensions inet,spatial,httpfs -public
kista admin -config kista.yaml channel create acme/core -kind passthrough -upstream core-pass
kista admin -config kista.yaml channel versions acme/core -add v2.0.0
```

`-public` is required: a passthrough channel's releases are always public. See
[Upstreams](upstreams.md).

## Troubleshooting

| Symptom | Likely cause |
| --- | --- |
| `CREATE EXTENSION REPOSITORY … WITH PREFIX` refused | `allow_extension_repositories` is not `allowed` (it starts as `hosts` since DuckDB v2.0.1, `undecided` on v2.0.0) |
| `CREATE` without a key fails on an `http` prefix with a `Missing Extension Error` | httpfs is not loaded and cannot be autoloaded; give `USING PUBLIC KEY` |
| `CREATE` without a key fails on a certificate error | the server's CA is private and `ca_cert_file` is set for the session only; use `SET GLOBAL ca_cert_file`, or give `USING PUBLIC KEY` |
| install fails with a signature error | the pinned keys do not include the key that signed the served file; recreate the repository with the channel's current keys |
| `LOAD x FROM r` fails after a key rotation | the key that signed the installed file is no longer pinned; `FORCE INSTALL` or pin both keys |
| a private extension fails to install | no httpfs, an `http` prefix, a scope without the trailing slash, a wrong audience, or no `install` grant |
| `http://host:port` fails after `LOAD httpfs` | the port does not speak TLS; use a `dual` listener |
| `UPDATE EXTENSIONS (x)` says the extension is not installed | an install from a named repository is updated with `FORCE INSTALL x FROM r` |
| a bare `UPDATE EXTENSIONS` fails with `Extension updating failed when trying to install …` | one extension could not be downloaded, which fails the whole statement: no http secret in the session (or an expired token) for a private extension, an extension that is no longer served, or a server that cannot be reached. Create the secret, or update by name with `FORCE INSTALL x FROM r` |
| a bare `UPDATE EXTENSIONS` replaced a pinned version | since DuckDB v2.0.1 it updates installs from a named repository to the channel's current release; reinstall with `FORCE INSTALL x FROM r VERSION '…'` and do not run it bare |
| the first install from a lazily mirrored channel fails after retries | the fetch took longer than DuckDB's retries (a large body, a slow upstream), was dropped by a limit, or could not start (the upstream's keys unreadable); the next run fetches it, or install again |
