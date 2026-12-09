---
title: Concepts
---

# Concepts

This page names the parts of kista and how they relate. Each section is short and links to the page
that explains how to operate it.

```mermaid
flowchart TB
  server[kista server] --> tenant[Tenant]
  tenant --> issuers[Issuers]
  tenant --> channels[Channels]
  tenant --> builds[Builds]
  tenant --> upstreams[Upstreams]
  tenant --> grants[Grants]
  tenant --> groups[Extension groups]
  tenant --> pkeys[Publisher keys]
  channels --> keys[Key set]
  channels --> releases[Releases]
  releases -- "a Build in a channel,<br/>signed by the channel" --> builds
  builds -- "body hash" --> blobs[(Bodies in the<br/>storage domain)]
  builds -- "body hash" --> attachments[Attachments]
  upstreams -- "bring builds into<br/>the catalogue" --> builds
  pkeys -- "sign publications<br/>of the tenant's own builds" --> builds
```

## Tenants

A **tenant** is a namespace, the unit of isolation: its own channels, issuers, grants, upstreams and
publisher keys (every tenant's bodies are kept in the server's one storage domain). A tenant
publishes as itself: its builds are its own source, `tenant:<tenant>`. A self-hosted
organisation usually has one tenant; a public service has many. Server administrators create
tenants; a tenant administrator holds `admin` on the tenant. Tenant and channel names are public,
because they are part of every URL.

A tenant can be suspended and resumed. See
[Tenants and channels](administration/tenants-and-channels.md).

## Channels

A **channel** is one DuckDB extension repository inside a tenant, at the prefix
`https://<host>/<tenant>/<channel>`. Typical channels are `prod`, `staging` and `nightly`. A channel
has a list of the DuckDB versions it serves, and one of two kinds:

| Kind | Serves | Used with |
| --- | --- | --- |
| `signed` | each binary with the channel's own signature | `CREATE EXTENSION REPOSITORY`, `INSTALL x FROM r`, `LOAD x FROM r` |
| `passthrough` | DuckDB's core binaries byte-identical, with DuckDB's signature | `custom_extension_repository` / `autoinstall_extension_repository`, so DuckDB can autoload them |

A channel's prefix is permanent: DuckDB records it with each install. See
[Tenants and channels](administration/tenants-and-channels.md).

## Packages and package types

What kista distributes is a **package**: a name of one **package type**, with versions and builds.
Today the only type is `duckdb_extension`, so every package is a DuckDB extension and the word
extension is used throughout. A later release adds other types (ADBC drivers). Every place that
holds a name holds the pair (type, name): a grant on a name, a group's member, a licence, a
catalogue entry. A channel serves one type, chosen when it is created
(`duckdb_extension` by default) and never changed; a build is placed only into a
channel of its type. The API names a type as `package_type` in bodies and `?type=` on the routes
keyed by a name, both defaulting to `duckdb_extension` and left out of answers for it, so nothing
changes for a client that does not name one. See [Access](access.md#package-types).

## Keys

Every signed channel has a **key set**: one active key, which signs new releases, plus trusted
keys. The channel's `.well-known/duckdb-extension-repo.json` lists the active key and every trusted
key, and DuckDB pins them when the repository is created. A key is RSA-2048 and lives in a key source: a key file for
development, HashiCorp Vault / OpenBao Transit, Azure Key Vault / Managed HSM, AWS KMS or Google
Cloud KMS.

A `staging` channel signs whatever the tenant's keys publish, so its key must never be trusted where the
`prod` key is. Rotation adds a key as trusted, makes it active, re-signs the releases and retires
the old key once clients have reinstalled. See [Signing keys](signing-keys.md) and
[Key rotation](administration/key-rotation.md).

## Builds and releases

A **build** is a body (the extension file without its last 256 bytes, the signature) known under a
name in a tenant: name, extension version, platform, ABI type and DuckDB compatibility, addressed by
its **body hash**. A `CPP` (or `C_STRUCT_UNSTABLE`) build serves one exact DuckDB version; a
`C_STRUCT` build serves every DuckDB version of the channel that accepts its C API version.

A **release** is a build in a channel, signed with that channel's active key. It is `active`,
`deprecated` (served only on the versioned path) or `yanked` (served nowhere). For each DuckDB
version, platform and name, one release is **current**: the one DuckDB gets on the flat path
(`INSTALL x FROM r`). Another version is reached with `INSTALL x FROM r VERSION '…'`.

Versions are immutable: a released name, extension version, DuckDB version and platform never
changes its body within its source, in the catalogue and in any channel. A fix
is a new version. Another source may release
the same version under another body, and a channel serves the source its administrator selected
([A name's source in a channel](upstreams.md#a-names-source-in-a-channel)), so switching the source
can change the body a version installs. A **block** bans a body hash in every channel
of the tenant at once, for example after a CVE. See [Publishing](publishing.md).

## Publication and promotion

**Publication** uploads a new build into the catalogue, as the tenant's own source (spec 0053: never straight into a
channel), where the channels whose rules or follows take its source place it. kista checks the footer
against the declared extension version and platform (the footer carries no name), and checks that
the binary exports the entry point DuckDB calls for the name it is published under. People publish
with a token; CI signs its requests with one of the tenant's **publisher keys**, SSH keys
registered on the tenant, from any forge's CI. Either way the build is the tenant's own source's.

**Promotion** places a version that is live in one channel (`staging`) in the next channel of the
tenant's order (`prod`), signed with the target channel's key: a placement by hand from the
catalogue, no body uploaded again. It needs `promote` on the name in the target channel (a channel
administrator who holds `promote` places any version).

No name is reserved: a grant reaches every name in its scope, the names DuckDB's repositories have
among them. What holds a name in a channel is the channel's rule: a placement from another source
is refused. See [Publishing](publishing.md).

## The catalogue

Every build that arrives, published or mirrored, lands in the **catalogue** as a build of its
**source** (an upstream, or a tenant itself), so two sources may bring the same name side by side.
The catalogue is the server's: a tenant has channels, rules, follows, licences, grants and keys,
and is a source itself when it publishes; every tenant reads every source's entries, and a channel
may take another tenant's own source as it takes its own (spec 0053 phase 5b-5; another tenant's
upstream only once upstreams are the server's). A channel serves each name from one source, and takes that source's
versions from the catalogue by a **rule**: automatically, each new version (`auto`), or the versions
an administrator places (`manual`; a placement by hand is the manual rule); a channel may also
**follow** a whole source, in either mode. A rule of a name stays, whoever wrote it, and between two
follows the one set first wins a name that has no rule. A channel may set a **hold**, its delay, so new versions reach it automatically
only once it has passed (the one delay, spec 0053). A version may be **taken back** by its source's
tenant administrators or a server administrator: served and placed nowhere, in any channel, and
never arriving again from that source until a server administrator lifts it (spec 0053 phase
5b-1). See [The catalogue](catalogue.md).

## Upstreams

An **upstream** is a source a tenant adds, bringing builds into the catalogue (spec 0053: it is made
in no channel, and a channel takes its builds by a rule or a follow; until upstreams are the
server's, only its tenant's channels do), its name unique among the server's live upstreams: `duckdb-core`
(`extensions.duckdb.org`), `duckdb-community` (`community-extensions.duckdb.org`), or `repository`
(any DuckDB repository, such as another kista, with its keys pinned by fingerprint). It has an
allowlist of names and platforms, and a mode:

- **mirror**: runs on a schedule and on request, fetching every allowlisted cell; a **lazy** mirror
  fetches only the cells callers asked for and its eager entries;
- **pull-through**: fetches a missing build when an authorized caller asks for it;
- **bundle**: never contacts its source; bundles carried to an air-gapped site fill it.

Every fetched binary must verify with the upstream's keys before it is stored, and its footer must
match the path. In a signed channel it is then re-signed with the channel's key; in a passthrough
channel it is served with DuckDB's own signature. A passthrough channel takes `duckdb-core`
mirrors only. See [Upstreams](upstreams.md).

## The storage domain

Bodies are stored once, in the one **storage domain** (`default`), however many channels, tenants
and upstreams serve them; signatures are stored per release. The domain is a local directory, an
S3-compatible bucket, an Azure Blob container or a Google Cloud Storage bucket, the same for every
tenant (spec 0053). The bodies of builds purged or trimmed from the catalogue are removed by
garbage collection. See
[Storage](storage.md).

## Public and private extensions

A release is **public** (served to anyone, also over plain `http`) or **private** (served only over
`https` to a caller whose Bearer token holds `install` on it). The `.well-known` file is always
public.

Inside a channel, nothing tells an outsider whether a private name or version exists: without a
valid token every non-public path answers `401`, with a valid token and no grant it answers `404`,
the same as a missing path. See [Access](access.md) and
[Using kista from DuckDB](duckdb.md#private-extensions).

## Principals and grants

A tenant trusts one or more **issuers**: OIDC / JWT identity providers, each stored as a named
issuer record. A token must carry an audience bound to the tenant, so a token for one tenant never
works at another.

A verified token yields **principals**, each namespaced by the issuer record's name:

| Principal | From |
| --- | --- |
| `subject:<issuer>\|<sub>` | the token's subject |
| `role:<issuer>\|<name>` | the issuer's roles claim |
| `group:<issuer>\|<name>` | the issuer's groups claim |
| `client:<issuer>\|<id>` | the issuer's client claim |

A **grant** is principal, resource and verbs. The resource is the tenant, a channel, an extension
name (in every channel or in one) or an extension group (in every channel or in one). A grant has
a package type too: one on a name is of that name's type (`duckdb_extension` by default); one
without a name is of every type (`*`, the default) or of one type, covering only that type's
channels and packages. The verbs are:

| Verb | Allows |
| --- | --- |
| `install` | download private releases |
| `promote` | place by hand into a channel, and promote from its previous channel (never implied by `admin`) |
| `audit` | read the tenant's events |
| `admin` | manage the tenant or channel; implies `audit`; on the tenant, upload a build by hand and take back the tenant's own versions |

A tenant's CI publishes with its [publisher keys](publishing.md#publisher-keys), which hold no
grant: `publish` is a key's alone (spec 0053 phase 5b-1), never a principal's.

See [Access](access.md).

## Extension groups

An **extension group** is a named set of extension names in a tenant (each of a package type,
`duckdb_extension` by default), such as all the extensions
one team owns. A grant on the group covers every member, in every channel or in one, and a name
added to the group is covered at once. Only a tenant administrator changes the members. Extension
groups are not the `group:` principals above, which are groups of people from the identity
provider. See [Access](access.md).

## Attachments

An **attachment** is a document about one body of a catalogue entry: an SBOM, a vulnerability
report, a review, a provenance statement, a report or notes. It is bound to the entry's source and
the body hash, so it never applies to another binary. It is written by its source (a tenant about
its own builds: an administrator, or its CI with a publisher key) or by the server (any source's, a
report always). A tenant sees its own source's documents and those of an entry a server
administrator made visible to it; its install holders read them through a release they may see,
with a token. See [Attachments](attachments.md).


## Licences

A **licence** lets a paid extension run for an organisation until an expiry, at a plan with limits
the extension's developer defines. It is signed by the issuer that sells the extension; kista issues
none. A tenant serves one per **catalogue entry** (a source's builds of the extension), verified
against the keys that entry's own builds declare: its own, imported by an administrator into the
entry it names, or a server row, relayed by an upstream into its own entry or brought by a bundle,
which every tenant whose channel serves the entry serves (a tenant's own winning there while it
counts). A channel
serves the licence of the entry it serves the extension from to the callers who may install it.
See [Licensing](licensing.md).
## Events

kista records what happens as **events**: installs, publications, placements, key, grant and
upstream changes. A tenant reads its own events with `audit`; download statistics are counted per
tenant. See [Observability](observability.md).
