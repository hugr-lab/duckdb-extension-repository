---
title: Security
---

# Security

DuckDB loads extensions as native code. kista's job is to make sure that what a client loads from a
channel is what the channel's administrators admitted, and that nobody gets a private extension, or
learns it exists, without a grant. This page states what kista guarantees, what it relies on, and
where each guarantee is enforced. The reasoning is in the specs, starting with
[0001](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0001-architecture/spec.md).

## What a signature means

A DuckDB client trusts a repository's keys, pinned at `CREATE EXTENSION REPOSITORY` from the
channel's `.well-known/duckdb-extension-repo.json`, and checks the signature on every `LOAD`.

- **Signed channel.** The signature means "checked and admitted by this tenant into this channel".
  kista re-signs everything it serves there with the channel's key: its own builds, mirrored core
  and community builds, and builds from other repositories. A mirrored binary is served under
  kista's signature only after its original signature was verified (below).
- **Passthrough channel.** The deliberate exception. It serves core extensions byte-identical, with
  DuckDB's own signature, because DuckDB autoloads core extensions only under its built-in keys. It
  adds no signature of its own; its guarantee is the allowlist, and it serves only files that verify
  with DuckDB's core keys. A passthrough channel is public to anyone who can reach it: DuckDB's
  built-in HTTP client sends no token.
- **Versions are immutable within their source, on the whole server.** A (source, name, version,
  DuckDB version, platform) has one body: another is refused in every tenant, even once the build is
  purged, since a purge keeps the build's row as a tombstone (the same body arriving again brings it
  back). A release can be yanked or purged, never replaced; a purged release's slot stays taken in
  its channel. A key rotation changes only the signature. Two sources may
  release one version under different bodies in one channel: only the selected source's is served,
  and a switch of the source, an administrator's act, is the one way the body behind a version
  changes.
- **Separate keys per channel.** A key belongs to one channel; one fingerprint exists once per
  server. A `staging` channel that signs whatever the tenant's keys upload must not share keys with
  `prod`.
- **Revocation.** A yanked or taken-back binary stays loadable where it is installed, because the
  client trusts the key. Only retiring the key (after rotating to a new one) revokes it everywhere.
  See [Key rotation](administration/key-rotation.md).
- **Take-backs** (spec 0053 phase 5b-1). A version of a source is taken back by the source's tenant
  administrators (its own source, a version it has a build of) or a server administrator (any
  source, a version not arrived yet too), never by a publisher key: served and placed nowhere at
  once in every tenant, never published or fetched again from that source until a server
  administrator lifts it; only a server administrator lifts one. Who took it back is told to the
  source's tenant and the server only; the reason goes with the mark, to every reader. A take-back
  binds its source only: the same bytes from another source are kept out of a tenant's channels by
  a [block](publishing.md#blocking-a-body), and a second upstream of the same repository, which only
  a server administrator adds, is another source. A remote's revocations are never read or applied: a mirror decides for itself
  ([Upstreams](upstreams.md#revocations-from-a-kista)).

## Intake verification

Nothing reaches a signed channel unchecked. kista verifies the exact bytes it stores: a file is
spooled locally, verified, and the same spool is committed, with no second fetch.

- **Mirrored builds** ([Upstreams](upstreams.md)): the original signature must verify with the
  upstream's keys: DuckDB's built-in core or community keys (kista carries its own copy, taken from
  its DuckDB pin and checked in CI), or a repository's keys pinned by fingerprint. A `repository`
  upstream without a pinned key is refused.
- **Published builds** ([Publishing](publishing.md)): the footer must match the declared version
  and platform, and the binary must export the entry point of the declared name and no other
  extension's, so it loads as that name. This is a naming check, not a code review.
- **Both**: the footer's platform, version and ABI must match the path, so an old signed binary
  cannot be served as a newer version; bodies are size-capped and gzip is inflated under a limit.
- **Names.** No name is reserved: what holds a name in a channel is the channel's rule
  ([Who can take a name in a channel](#who-can-take-a-name-in-a-channel)).
- **Blocks** ban a body hash tenant-wide; every release insert re-checks them.
- **Fetches on a miss** ([pull-through](upstreams.md#pull-through), [lazy
  mirrors](upstreams.md#the-first-request)) are caused only by a caller holding `install` on the
  name, for a name the upstream lists (or `*` for pull-through), bounded per asking tenant (the
  tenant of the channel asked, whatever upstream it asks) and per caller;
  a caller without the grant gets the answer it would get without them, so it learns nothing of what
  is mirrored. The channel decides whom it asks (spec 0053 phase 4b): a channel whose rule names a
  lazy or pull-through upstream, or that follows one, lets its own `install` holders drive that
  upstream's fetches (an upstream is made in no channel, spec 0053 phase 4d). Following such an upstream is a
  channel administrator's act, as giving `install` is: the fetches fill the catalogue with the
  upstream's builds (its backlog bounded by `catalogue.max_bytes`), and what they bring lands there for
  every channel taking the upstream, of any tenant: one tenant's callers may fetch what another
  tenant's channels then place. A `manual` rule of a name on a lazy upstream asks too: the request
  fetches the cell into the catalogue though the channel places nothing, and the builds it lands
  count toward the upstream's backlog, which every tenant taking the upstream shares; the operator
  bounds it with `catalogue.max_bytes`.

A build that fails any check is rejected: a publication gets an error answer, and an upstream run
records the rejection as an `upstream.rejected` event.

## Who can take a name in a channel

kista reserves no name and keeps no list of names. A channel serves each name from one source,
the one its **rule** names ([The catalogue](catalogue.md)), and that rule is the one place a name
is held.

- **What refuses.**
  - A placement under a name whose rule names another source: for every caller, under the
    channel's lock, whatever its grants (`409`).
  - A placement by hand by a holder of `promote` who does not administer the channel, of anything
    but a version live in the channel's previous channel of the order whose rule there names the
    same source (`404`).
  - An alias (`postgres`, `s3`) as a name.

  Two upstreams may list one name (spec 0053 phase 4d): each is its own source, and the channel's
  rule decides.
- **A name without a rule goes to the first rule written.** A publication reaches no channel by
  itself (spec 0053 phase 4d: it lands in the catalogue). The first rule written for a name names
  its source (a follow's, mode `follow`; or a placement by hand's, `manual`), DuckDB's core and
  community names included; a rule naming a removed source counts as none, so the name goes to the
  next rule written. It holds for every way a build is placed:
  - a holder of `promote` on the name in the channel places it by hand. The tenant's own
    administrators gave that grant and can give a narrow one;
  - a **follow** takes every name of its source the channel has no rule for (spec 0053: any name;
    a rule of the name stays, and between two follows the one set first wins a name with no rule),
    each version once the channel's delay has passed. A follow is the tenant's consent to a source, not to a name: a
    channel that follows the tenant's own source, or another tenant's (spec 0053 phase 5b-5), gets
    whatever that tenant's keys publish, its `httpfs` included, wherever the channel has no rule for
    `httpfs`;
  - `*` on a pull-through upstream takes any name no upstream the channel follows lists when its
    fetch starts, and `*` on a mirror of a kista channel every name the source serves, which a
    channel following the mirror takes as any follow does; a name listed after that is settled by
    the channel's rule.
- **Listing a name does not hold it.** A follow of another source, or a placement by hand, takes a
  name a lazy mirror or a pull-through upstream of the channel lists but has not fetched yet, as any
  name without a rule.
  `*` never takes a name another upstream the channel follows lists.
- **What to do.** A channel that must take a name from one source gets a rule for it beforehand: a
  channel administrator writes a rule for any name and any source it may take (any tenant's own,
  any upstream) before a build exists. An administrator who finds a name taken switches the rule back, which lets the other
  source in again.
- **Autoload installs DuckDB's builds only.** DuckDB autoloads core extensions from its own
  repository or a passthrough channel, and accepts DuckDB's key only: pointed at a signed channel it
  fetches the file and refuses the signature. A client gets a signed channel's `httpfs` only by
  `INSTALL httpfs FROM <repo>`. Not verified at kista's DuckDB pin: whether a later autoload loads
  the copy such an install left in the extension directory. A passthrough channel serves DuckDB's
  own bytes whatever the tenant's signed channels hold.
- **Reads.** `promote` on a tenant or a channel reads the provenance and the download statistics of
  every name in its scope, mirrored ones included.

## Key custody

- **Private keys never leave the signer.** Production keys live in HashiCorp Vault / OpenBao
  Transit, Azure Key Vault, Azure Managed HSM, AWS KMS or Google Cloud KMS; kista sends a 32-byte
  digest and receives a signature. The database stores public keys and signer references only.
- **Keys are checked, not trusted.** RSA-2048 with `e = 65537`; signing only; not exportable; not
  imported; version pinned; HSM-backed on Azure and Google Cloud by default; tagged or labelled with
  their purpose on Azure, AWS and Google Cloud; properties re-read while in use; every signature
  verified against the registered public key and the key identity the backend reports.
- **One key, one role.** A key is a channel key or the server's client key, and never both, nor two
  tenants': a key's fingerprint is registered once on the server and never again, as a channel key's
  or as a client key's (when kista opens the client key, `upstreams.client_key`); a channel key's
  registration, from any process, refuses a client key's fingerprint, and the client key's open
  refuses a fingerprint registered to another key: at start it refuses the start, and a key opened
  later (its source failed at start) is refused at its first use. A cloud key
  is opened only for the role its `kista-purpose` tag or label names (`channel-signing`,
  `client-assertion`). A signer signs the 32-byte digest
  it is given, so it is this separation, not the signing call, that keeps a channel key from signing
  anything but extensions.
- **References come from the server administrator only.** A reference names a configured source and
  a key inside it, limited by the source's allow list. It never carries a host, so no tenant can make
  kista call another vault with its identity.
- **Credentials come from the platform**: managed or workload identity, EKS Pod Identity, IRSA,
  ECS task roles, EC2 instance profiles, GKE Workload Identity, Google workload identity federation
  from a projected token, Kubernetes or JWT login, Vault Agent token files. Steering environment
  variables are refused outside `profile: dev`. An S3 domain with an AWS identity follows the same
  rules; it is accepted only for AWS S3 hosts, and every request names the bucket's expected owner.
  On Google Cloud, kista acts only as the configured service account (`principal`), and refuses
  credential sources that answer with the node's identity.
- **File keys** are for development, or need an explicit `signers.allow_file: true`; the file must
  be mode `0600` or narrower, owned by kista's user, and not a symlink. This is stricter than the
  rule for other files (below), on purpose: a Kubernetes Secret mounted into `signers.file_dir` is
  refused.
- **Keys in a Kubernetes Secret** (`kubesecret`) are an explicit opt-in for clouds without a KMS:
  protected only by the cluster's etcd encryption and its RBAC on Secrets. The configuration must
  acknowledge it, kista checks the files come from a read-only Secret volume, and every start logs
  a warning and records `signer.source.weak`
  ([Kubernetes Secrets](signing-keys.md#kubernetes-secrets)). Such a source holds channel keys and
  the client key; a client key there is held at this weakest tier, which
  server administrators see beside its public key (`GET /api/v1/credentials/client-key`).
- Signing happens when a release is made, never on a download, so a KMS outage stops publishing,
  not serving.

Details: [Signing keys](signing-keys.md).

## Files kista reads

kista reads passwords, keys, tokens and certificates from files the configuration names. They all
follow one rule ([spec 0013](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0013-deployment/spec.md)).
The file is checked on the opened descriptor, at every read.

- **A secret's or a token's links stay in its directory.** The file is opened inside its own
  directory (Go's `os.Root`). A relative symlink may lead anywhere under that directory; a link
  that leaves it, or an absolute link (even one pointing inside it), is refused. This is the
  layout Kubernetes uses for Secret and projected volumes (`x -> ..data/x`,
  `..data -> ..2026_10_14…`). The directory must be readable by kista (the `r` bit, not only
  `x`): `/etc/ssl/private` at `0710 root:ssl-cert` fails, and the error names the directory.
- **A public file's links are followed anywhere**: its content is not secret. certbot's `live/`
  links and the system CA bundle's links work for `tls.cert_file` and the `ca_file`s. certbot's
  `privkey.pem` is a secret, though, and its `live/` link leaves the directory: point
  `tls.key_file` at the real file under `archive/` (if its owner, mode and directory fit the
  secret rule), or at a copy, for example one a certbot deploy hook makes.
- A missing file is retried once, for a `..data` swap in progress.
- **A regular file**, opened without blocking, so a FIFO in its place is refused, not waited on.
- **Nobody but the owner may write it** (no group or other write bit).
- **A secret or a token has exactly one hard link.**
- Then the rule of the file's class:

| Class | Owner and mode |
| --- | --- |
| **secret** | owned by the user kista runs as, with no group or other bits (`0600` or narrower); or owned by root, with group equal to kista's group (not `0`) and mode `0440` or narrower |
| **token** | owned by root or by the user kista runs as, any read bits; nobody but the owner may write it (a projected service account token: short-lived and bound to an audience) |
| **public** | owned by root or by the user kista runs as, any read bits; nobody but the owner may write it |

"The user kista runs as" is the effective uid, and "kista's group" the effective gid. The second
shape of a secret is a Kubernetes Secret volume under `fsGroup`, with `defaultMode` `0440` or
`0400`: the kubelet makes the files root-owned, with the pod's `fsGroup` and mode `0440`. It
trusts root and kista's primary group only: not a supplementary group, and never gid `0`. On a
plain host, do not share kista's group with other users. On a system without Unix ownership, only
the directory, regular-file and size rules apply.

| File | Class | Size limit |
| --- | --- | --- |
| `store.login.password_file` | secret | 64 KiB |
| Vault `auth.token_file` with `kind: token_file` (a Vault token) | secret | 64 KiB |
| Vault `auth.token_file` with `kind: kubernetes` or `jwt` | token | 64 KiB |
| Vault `ca_file` | public | 1 MiB |
| S3 `access_key_file` and `secret_key_file` (blob domains) | secret | 4 KiB |
| S3 `ca_file` | public | 1 MiB |
| Azure Blob `account_key_file` | secret | 4 KiB |
| AWS `identity.access_key_file` and `identity.secret_key_file` (`static`) | secret | 64 KiB |
| AWS web identity and Pod Identity token files (`AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`) | token | 64 KiB |
| GCP `credentials_file` (with `profile: dev` it may be a `service_account` key, which holds a private key, yet is checked as public: a gap accepted in dev only) | public | 64 KiB |
| the token file an `external_account` file names (`credential_source.file`) | token | 64 KiB |
| listener `tls.cert_file` | public | 1 MiB |
| listener `tls.key_file` | secret | 1 MiB |
| `egress.ca_file` | public | 1 MiB |
| OTLP sink `headers_file` | secret | 64 KiB |
| upstream credential `token_file` and `assertion_file` | token | 64 KiB |
| upstream credential `client_secret_file` and `key_file` | secret | 64 KiB |

A file that breaks its rule stops kista at start, or fails the read that needs it. The error
names the file and the rule it breaks, with the owner, group or mode that breaks it; never the
file's content. What this rule changes for existing files is in
[Upgrading](administration/upgrading.md#files-kista-reads).

Some files keep rules of their own:

- **Key files** in `signers.file_dir`: no symlink, owned by kista's user, mode `0600` or narrower
  ([Signing keys](signing-keys.md#file-keys)). A Kubernetes Secret mounted there is
  refused.
- **The SQLite database**: created or changed to `0600` at open ([State](state.md)).
- **The jsonl event sink and the blob spool**: files kista writes itself, with mode `0600` (the
  spool directory `0700`).

The Azure workload identity token (`AZURE_FEDERATED_TOKEN_FILE`) is read by the Azure SDK, not by
this rule.

**Docker and host files.** Docker Swarm's default secret mount, `/run/secrets/<name>` owned by
root with mode `0444`, is refused for a secret: others can read it. Compose's file-based secrets
are bind mounts, which keep the host file's owner and mode. A secret file on a host or in a bind
mount must be owned by the uid kista runs as (for example `65532`, the distroless `nonroot`
user) with mode `0400` or `0600`, or owned by root with kista's group and mode `0440`.

## Tokens and issuers

- **Issuers are per tenant.** A tenant administrator registers the tenant's identity providers.
  Algorithms are limited to `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`
  and `EdDSA`; never `none` or `HS*`.
- **The audience is bound to the tenant**: its canonical URL, or an audience the server
  administrator assigns. A token minted for one tenant does not work at another, even with the same
  identity provider. Server audiences and tenant audiences are disjoint.
- **Principals are namespaced by the issuer record**, so controlling claims at one issuer never
  satisfies a grant made for another. Removing an issuer removes its grants.
- **Tokens are read only over https**, never logged, never put in events, never forwarded upstream.
  An invalid token is treated as no token. Management calls require a recently issued token.
- **Server administrators** come from the configuration file (`auth.server_admins`, principals of
  `auth.server_issuers`, which must have required claims). The `kista admin` CLI acts as the server
  administrator: it runs as the service's OS user with the service's configuration.
- **An older licence** (by `iat`) than the one its entry holds from the same issuer for the same
  holder is refused on every path (spec 0037, within the entry and its level since spec 0053). The
  rule stops replays (a remote restored from a backup, a bundle imported again) but not a writer who
  may remove the newer licence first; short licence lifetimes remain the real control. It does not
  hold across levels: a tenant's import is never compared with the entry's server row, so a tenant
  can serve its own older licence in place of the server's.
- **Server licence rows** (spec 0053): what an upstream's relay or a bundle's import brings is a
  server row, which every tenant whose channel serves its entry serves (its key checked against
  that channel's live builds, as any licence's); only those two write one. It is removed by the
  relay's revocation, the expiry pass or a server administrator (who also changes its visibility),
  never by a source's removal. A tenant cannot change or remove a server row (a write naming it, or
  carrying its `"s<N>"` tag, is `403`); it can import its own licence of the entry, which wins in
  that tenant only, while it counts (a dead or refused key, or a grace ended, gives the entry back to
  the server row). Every server row is every tenant's candidate, its key read server-wide (the
  upstream's builds in the catalogue, not taken back): a tenant's block does not keep a licence
  out, it keeps the build out of its channels.
- **Publisher keys**: CI signs each request with one of the tenant's SSH keys (spec 0023; spec
  0053: the tenant's keys, which hold no grant and publish any name of the tenant). kista stores
  only public keys, so a copy of its database cannot publish. A signature binds the method, the path
  and query, the body's SHA-256 and a time within five minutes, so a captured request cannot be sent
  elsewhere or with another body; the body is checked before anything is written. Signed requests
  are accepted only on the routes a key reaches: a publication, the tenant's entries' metadata and
  icons, an attachment, `whoami`; never a channel's. A channel that follows the tenant's own source
  places what any of its keys publishes after the channel's delay: the time to remove a stolen key
  with `take_back_since`.
- **A stolen publisher key reaches the whole of the tenant's own source**, `tenant:<tenant>`, which
  its CI and its administrators' uploads by hand share: it
  publishes any name, DuckDB core names (`httpfs`, `json`, …) included, which every channel
  following the source, or holding an `auto` rule of it, places after the channel's delay, another
  tenant's too (spec 0053 phase 5b-5); it
  writes every entry's metadata of the source (icon, summary, links, licence text), an
  administrator's upload's too; it attaches SBOMs and provenance to the bodies the tenant's keys
  published, and supersedes their documents; the licence keys its builds declare count for the
  source's entry once a build is released; its uploads fill the source's backlog, bounded by
  `catalogue.max_bytes` (further publications `429` until the tenant purges). Remove it with
  `take_back_since` (spec 0053 phase 5b-1): every version it published since that time is taken
  back, served nowhere at once wherever it was placed and never published again; a server
  administrator lifts what should
  stay. A tenant administrator's upload by hand reaches as far: what it uploads is placed by the
  same follows and `auto` rules, without `promote`; with `publishers.tenant_keys` off no tenant
  principal uploads, and only a server administrator (or the server's bootstrap section) adds the
  keys. A key the bootstrap section names and an administrator removed is added again by `kista
  admin bootstrap -rearm` then `-adopt`, but not one removed with `take_back_since` and not added
  again by an administrator since: the plan refuses it as stolen, as long as the tenant's
  `publisher.key.remove` event is kept (`events.retention` only: `events.max_rows_per_tenant` never
  removes it); past `events.retention` it would be added again, so take a stolen key out of the
  section. Keys are not narrowed to names or channels; the channels are: a production channel
  follows `tenant:<tenant>` in `manual` mode (or with a [delay](catalogue.md#hold)), `auto` is for
  development and staging, and a separate trust boundary is a separate tenant ([Publisher
  keys](publishing.md#publisher-keys)).
- **DuckDB clients** send the token from an http secret. Its `SCOPE` must end with a slash
  (`https://host/acme/prod/`): DuckDB matches scopes by string prefix, so without the slash the
  token would also be sent to `https://host/acme/prod2/`.

Details: [Access](access.md).

## Grants and visibility

- **Default deny.** Without a grant, a principal gets nothing beyond public releases. `promote` is
  never implied by `admin`, no grant carries `publish` (a publisher key's alone, spec 0053 phase
  5b-1), and an issuer-wide grant never carries `admin`'s rights.
- **Public and private.** A public release is served to anyone, also over plain `http` (the
  signature, not the transport, protects it; this is how a client bootstraps httpfs). A private
  release needs `https` and a token with `install`.
- **No existence leaks.** Inside a channel, a request without a valid token for anything not public
  answers `401`; with a valid token but no grant, `404`, the same as a missing path, with identical
  bodies and headers and the same database work. Non-public answers carry
  `Cache-Control: private, no-store` and `Vary: Authorization`.
- **What is always public**: tenant and channel names, a signed channel's
  `/.well-known/duckdb-extension-repo.json` (the public keys DuckDB needs before it can send a
  token), and passthrough channels.
- **Blobs are never reachable by hash.** A body is resolved only through a release the caller may
  see, and whether another tenant stores the same body is not observable: every commit uploads.
- **Every tenant reads every source** (spec 0053 phase 5b-5). A tenant's administrators, and its
  channels' administrators (of any channel; their channels' rules and placements only), read the
  whole catalogue: every source's name (`GET …/catalogue/sources` lists the sources with a build,
  removed ones included, the reader's own source, and every live upstream, the server's: in a hosted
  kista, the organisations' names; another is named by typing it, so a tenant's name is readable by typing it, accepted as following
  a tenant not listed by name is; a deleted tenant's name answers as an unknown one, so deletion
  history is not, but to a tenant that releases its build or holds a licence of it), every entry's
  names, summary, icon, links and versions,
  every build's facts (version, platform, ABI, DuckDB version or C API, body hash and length,
  visibility, arrival, whether it is taken back, and a take-back's reason), and a live upstream's
  kind, mode, fetch mode and visibility. Accepted. A document only by the three rules
  ([Attachments](#attachments)). Never another tenant's channels, rules, delays, releases and
  placements, blocks, decisions, licences, visibility rows, keys, grants, principals, statistics or
  events; who posted another source's build or metadata (its `created_by`, its provenance: a
  release of another tenant's or an upstream's build shows only `placed_by` and `placed`; the
  metadata's `set_by`); who took a build back (`by`); an upstream's prefix, credential, keys,
  platforms, entries, cells and runs. A tenant writes its own source only: another source's
  metadata (another tenant's, an upstream's) is `403`, its build's purge `404`, and only its tenant
  (or a server administrator) takes back its versions.
- **`private` is not a wall between tenants.** Any tenant may take another tenant's private build
  into its channel and serve it to its `install` holders; only the build's own tenant may release it
  as public. A paid build is protected by its [licence](licensing.md).
- **An upstream is the server's.** Only a server administrator adds, changes or removes one, sets
  its credential and privacy, and asks for its relay; any tenant's channel takes its builds, under the
  channel's own rules and hold. A tenant administrator learns of an upstream's change through its
  effect on its channels (a passthrough channel's `follow.unfit`) and reads a live upstream's kind,
  mode, fetch mode and visibility in the sources list; never its prefix, credential, pinned keys,
  platforms, allowlist, cells or runs.

## Outbound requests

Every request kista makes for its upstreams and tenants (issuer discovery, JWKS, upstream fetches,
private upstream token endpoints, event sinks) goes through one egress client:

- `https` only; plain `http` only to loopback with `egress.allow_loopback_http`, which needs
  `profile: dev`;
- the host is resolved by kista and **every address is checked on the connection actually dialed**,
  so DNS rebinding does not help;
- only global unicast addresses on port 443. Private, loopback, shared, documentation, multicast
  and other special-purpose ranges are refused, including IPv4 addresses embedded in IPv6 (mapped,
  NAT64, 6to4, Teredo) and zoned addresses;
- link-local ranges and cloud metadata endpoints (`169.254.0.0/16`, `fe80::/10`, `168.63.129.16`,
  `100.100.100.200`, `fd00:ec2::/112`) are refused **even when allowlisted**: a tenant can never
  reach IMDS and the managed identity behind every key;
- the deployment's own host (`serve.public_url`) is refused;
- redirects are never followed; responses are size-capped (1 MiB by default for metadata) and
  time-bounded; proxy environment variables are ignored.

```yaml title="kista.yaml"
egress:                        # file-only
  allow:                       # private ranges kista may reach; CIDRs, never host names
    - cidr: 10.20.0.0/16
      ports: [443, 8443]       # empty: 443
  proxy: http://proxy.internal:3128   # explicit; CONNECT to the checked address
  ca_file: /etc/kista/private-ca.pem  # trust only this bundle
  timeout: 10s                 # 1s to 60s
auth:
  server_egress_allow:         # reached only by the server issuers, never by tenants' issuers
    - cidr: 10.30.0.0/24
```

Key sources and object stores are configured by the server administrator and use their own
clients, with the same rules: TLS 1.2 or later, no proxy from the environment, no redirects. See
[Configuration](configuration.md).

### Credential rows {#credential-rows}

A server administrator may write a [credential row](upstreams.md#credential-rows) for a private
upstream: an address kista posts a token request to, and a prefix the token is sent under. Credentials
are the server's: a tenant writes none. The server's configuration may write rows too, at a first
start (the bootstrap section's `credentials`), and then never changes them.

- **No secret at rest.** No row, answer, event or log holds one. The assertion is signed by the
  server's client key, `upstreams.client_key`, a setting; the private key never leaves its key
  source. No route names a signer reference.
- **One key, one audience.** The assertion's `aud` is the endpoint it is posted to and nothing else,
  so an endpoint that receives one cannot use it at another. The claims are built and signed inside
  the key service: no route has the client key sign bytes of the caller's choosing. One key signs
  for every row: every row's client id is a server administrator's choice.
- **The request** is bounded as an issuer's or an upstream's URL is: one form `POST` to a path on a
  host the tenants' egress reaches, with three values the administrator chose (`client_id`, `scope`,
  `audience`) and an assertion valid a minute for that endpoint only. The URL takes no query and no
  fragment. Not the file entries' client: a row has no `allow` of its own.
- **The answer is bounded**: its token's size and life by settings (`upstreams.token_max_size`,
  `token_max_life`), its error code by a grammar. **The request budget is the name's**: a failure's
  30 seconds, and the 30 seconds between two checks, cannot be reset by rewriting the row, by
  removing and adding it, or by abandoning a request; the names a replica remembers are bounded by
  `limits.ceilings.credentials`. The budget is a process's: each replica keeps its own, and so does
  each run of `kista admin credential check`, which asks the endpoint whatever the replicas asked
  (it is the operator's, beside the server). A host in either URL takes no percent-encoding, so
  nothing decoded reaches a record, a list or a log.
- **Where the token goes**: only to an upstream whose prefix is under the row's one prefix, on a
  host egress allows, never on a redirect.
- **Who names a row.** An upstream is a server administrator's, so only a server administrator
  names a row (or a file entry); no tenant learns the credentials' names.
- **Public.** A row's `allow_public` decides, as a file entry's does: without it, content fetched
  with the row is not served to anonymous callers. That guards against an accident and is not a
  boundary: an administrator who can fetch a private file can publish it as an own build.
- **Fail closed.** No credential of the name, no client key, a key that changed in its source, a
  wrong purpose, a refused host: no token, no fetch, nothing published. A failed read of the
  database is reported as one, never as "not configured".

### The host list

The address rules stop SSRF into private networks and cloud metadata, but not kista fetching from
any public host a tenant's administrator names. `egress.hosts` (spec 0044) narrows the tenants'
client to listed host names, wildcard subdomains and IP literals:

- **Fail-closed when on, never off by accident.** It is on only with `egress.hosts_enforce: true`;
  then a missing or `null` list is a configuration error and `[]` refuses every host. Without the
  switch, nothing changes.
- **Checked on the name first**, in kista (a NetworkPolicy has no names, and kista asks its proxy to
  `CONNECT` to checked addresses): before resolution, any connection or a proxy request, in the
  dial itself. Names are compared IDNA-mapped, lowercase and without a trailing dot, addresses as
  addresses; a wildcard never matches its apex; TLS still verifies the name.
- **No new reach.** The list never admits an address, a port, plain `http`, a redirect or the own
  `serve.public_url` host that the address rules refuse: both must pass. It only removes names.
- **Operator destinations are not narrowed**: server issuers, credential token endpoints and OTLP
  sinks, whose URLs are in the same file-only configuration. No API or variable
  sets the list, and a server administrator's token never widens it.
- **DNS of listed names.** Whoever controls a listed name's DNS chooses the addresses kista connects
  to (within the address rules). List names whose DNS you trust, and avoid wildcards over domains
  your customers control (`*.customer-subdomains.example`).
- **Source-restricted hosts.** kista's requests to a tenant destination carry no credential of the
  operator's; the real risk is a host that trusts requests by their source address. Such hosts (an
  operations realm, an admin console) must not allow kista's egress addresses (its NAT gateway or
  egress IPs); restrict them to the operators' networks.
- **What a tenant learns.** The `egress-host` answer says a name is not on the list: a fact about the
  configuration, decided before resolution. A tenant can probe whether a guessed host is listed;
  each refused add is an audited refusal (`authz.refused`, reason `egress-host`).

## Storage integrity

The object store is not trusted. Every chunk of a body is checked against a digest held in the
database before it is sent; a mismatch aborts the response and marks the body. Attachment contents
are checked against their hash on every read. The storage domain is pinned to its store and marked
with the deployment; kista refuses to start on a store that is readable anonymously. A bucket
writer can deny service, not substitute a body. Every tenant's bodies share the one store (spec
0053: no storage isolation between tenants; a body several hold is stored once, and an upload is
always written, so it tells nothing about what another tenant stored). See [Storage](storage.md).

## Entries' icons and summaries

A catalogue entry's icon (spec 0036) is never active content: only a PNG passes, with a strict chunk
allow-list, nothing after `IEND`, its image data ending with its last `IDAT`, its size read from the
header before anything is decoded (at most 512 pixels a side, decodes 4 at a time, about 4 MiB each at
a decode's peak), and a full decode
whose size must be the header's. It is served with kista's own type, `nosniff`, `default-src 'none';
sandbox`, `inline` and `same-origin`, after the caller is authorized and the entry found, checked
against its hash; the console shows it from a `blob:` URL of a fixed type. The summary is plain text
on one line, without control, format, separator or invisible filler characters, and the console
never makes it markup or a link. A publisher key writes the entries of the tenant's own source only
(an administrator's upload's too); the tenant's administrators write every source's. A captured
signed write never undoes a newer one (`409 stale`). Every write is a `catalogue.meta` event naming
the actor and, for a key's, the key's id and fingerprint, to alert on.

## Attachments

[Attachments](attachments.md) are documents about a source's body (SBOM, vulnerability scan, review,
provenance, report). They are served as data with `nosniff` and a sandboxing content security
policy, and record who wrote them: the source itself (a tenant's administrators or keys, about its
own source's builds only) or the server (a server administrator, about any source's; a report is
always the server's). A tenant changes, supersedes and removes only what its own source wrote. kista
takes a document on its writer's word: it carries no signed statement, and none travels between
kistas or in a bundle (spec 0053 removed the feed, its statements and attestation keys).

**Who reads a document** (spec 0053 phase 5b-2). A tenant sees its own source's documents, the
documents of an entry a server administrator made visible to it (a row per tenant and entry, an
event in the tenant), and an upstream source's own; never another source's otherwise: a second
tenant reads nothing of a report the server wrote about another tenant's build without its row.
By a row it sees the server's documents and the source's `readers` heads, never what the source
keeps to its administrators. Within a tenant, its `readers` heads reach, through the index, only a
caller whose install grant covers the name in the channel (and a server administrator), and every
head its administrators and auditors. **No other caller reads a document through the index**: not
the public view, a token without such a grant, nor a server token that is no administrator's; their
rows carry no per-kind summary. Who attached a document is shown to the server's routes and to the
tenant for its own source's documents and the server's (the server's writer as `server`), never
another source's principal. A server administrator writes as the server on any route (the CLI too),
and changes and removes any document; a source learns from `documents.set` which tenants see its
documents.

**A report's page.** A report carries its issuer's HTML, which is hostile input. kista never parses
it and never serves it as `text/html`. The console shows it in a frame with an empty `sandbox`
(no script, no form, no `meta` refresh, a unique origin), under a `meta` policy that lets no
image, style sheet, font, media, frame or object load but kista's one stylesheet and `data:`
images, and no style sheet, style element or style attribute of the page apply. HTML's
presentational attributes (`bgcolor`, `text`, a `font` element's `color`, `width`, `align`) are
not styles to a policy and still apply: kista's stylesheet states the colours and backgrounds they
could change, so none of them hides or recolours text, but the page's layout is the issuer's.
Resource hints in the page (`dns-prefetch`, `preconnect`) are not verified closed. The console's
`frame-src 'none'` stops a link from navigating the frame ([Console](console.md#a-reports-page)). In the embedded mount the host's policy governs:
link navigation inside the frame is the host's `frame-src` to block. The downloaded page is a file
opened outside kista, under its own `meta` policy and no sandbox: it loads nothing and runs
nothing, and its links are links. A file could not stop a `meta` refresh, so the console offers
no download, and builds no file, for a page whose html contains `http-equiv` or `srcdoc` (a
substring check, any letter case, no parsing; a nested frame's `srcdoc` could carry the instruction
entity-encoded): such a page is shown in the frame only. What the page
says is not promised: it is its author's word, inside a border that names who wrote it, from the
record. A report's summary members have fixed names, grammars and bounds; a list that breaks its
rule is left out and flagged, never shown.

## Bundles

An air-gapped site takes extensions from **bundles** a connected kista exports
([Exporting a bundle](upstreams.md#exporting-a-bundle), [Importing a bundle](upstreams.md#importing-a-bundle)).
The trust comes from the site:

- **Bundle keys.** Every bundle is signed with an Ed25519 key, and is imported only when that key's
  fingerprint is pinned in the configuration (`upstreams.bundle_keys`). An import fills the server's
  bundle-mode upstreams, a server administrator's act; a bundle names no tenant. Sign offline (`kista bundle sign`) rather
  than on an internet-facing gateway.
- **Source keys.** Every file must still verify with the source's keys as the site pinned them:
  DuckDB's compiled-in keys, or a repository's pinned fingerprints, looked up in the bundle's copy
  of its `.well-known` file. The bundle key vouches for what the bundle contains, never for a file.
- **Freshness.** A bundle-mode upstream refuses bundles older than the last one it imported, and a
  cell refuses a build fetched at its source earlier than the newest one it held (also after a
  bundle marked it missing). This stops a lagging or second exporter from rolling a cell back. The
  fetch time is the bundle key holder's word, though: the holder can withhold builds, and could
  bring back an older authentic build by signing it with a new time. Pin exact versions in the
  allowlist where that matters.
- **Visibility.** A cell the exporting side needed a credential for stays private unless
  `upstreams.bundle_sources` allows that source. The flag is the exporter's word: an
  honest-user control, not DRM.
- **Input.** The manifest, the tar and its order are checked, entries outside the manifest are read
  through and capped, sizes are bounded by `blob.max_body`, and one file at a time is spooled.
- **The gateway.** The export ships each mirrored file with the signature its source made, never a
  key of the gateway's: a gateway without the bundle key can only withhold. A gateway's signed
  channel exported as a source (a plan prefix `<public_url>/<tenant>/<channel>` names it) is the
  exception, signed by the channel's key the site pinned. Apart from `-sync`,
  which runs the mirrors, the export contacts nothing but the sources' `.well-known` files, through
  egress, and no credential reaches a bundle.
  A plan discloses the site's sources, allowlists, platforms, DuckDB versions and held bodies to
  whoever exports it.
- **No documents.** A bundle carries none; the statements a bundle written before spec 0053
  carries are read through, and nothing of them is taken.

## Tenant deletion

- **Two steps, server administrators only.** A tenant is suspended first and can be deleted only
  after `tenants.min_suspended`; the delete needs the tenant's exact ETag over the API and the name
  typed again in the CLI and the console. A tenant administrator cannot delete its own tenant.
- **Fail closed.** From the delete, the tenant answers `404` on every DuckDB and API route exactly
  as a name that never existed, no write for it commits, its sources are removed (a publication or
  a fetch in flight is refused), its re-signing stops, and nothing is served or signed
  from a half-deleted tenant.
- **What the catalogue keeps.** The catalogue is the server's: what the tenant's own source
  published that it keeps (its builds, taken back or not, their bodies and licence keys, its entries'
  metadata and icons) stays after the deletion, with the identifiers those rows record: a
  publication's actor and provenance (`created_by`, `provenance`: a principal's issuer and subject,
  or a publisher key's fingerprint), the metadata's writer (`set_by`), a take-back's reason and
  actor. Server administrators read its entries' metadata and documents on the server's routes by
  `tenant:<name>`, purge its builds (`DELETE /api/v1/catalogue/builds/{id}`) and take them back; a
  purge keeps the build's row as a tombstone (its identifiers stay). On a tenant's routes any caller
  reads its entries while a build of it is in the catalogue (the sources list names it), a tenant's
  principals never who wrote them. A privacy request about a deleted tenant covers them.
- **No reuse.** The tenant's row stays as a tombstone, so its name, and the `.well-known` keys
  DuckDB clients pinned under its prefix, never pass to another tenant. Its key fingerprints never
  sign for another tenant, and its audiences cannot be assigned to another one.
- **Signer references** stay out of events; only server administrators read them, in the
  deletion's record, to retire the keys in their sources.

Details: [Deleting a tenant](administration/tenants-and-channels.md#deleting-a-tenant).

## Audit

Every management, release, key, upstream and storage change is recorded as an event in the same
transaction as the change, along with refusals and failed authentications; authenticated downloads
are recorded too (once a day per principal, release and client). Events carry no tokens or secrets.
kista keeps them for `events.retention` (30 days by default) and delivers them at least once to
sinks (OpenTelemetry logs, JSON lines). **Tamper evidence is the log pipeline's**:
send events to a store the database administrators do not control. See
[Observability](observability.md).

## What kista trusts

| Trusted | Why |
| --- | --- |
| The configuration file | it decides key sources, stores, egress, server administrators. Guards (`profile`, `signers`, `blob`, `egress`, `auth`, ...) can only be set in the file, never from `KISTA_*` variables |
| The database | it is the trust root for `.well-known`: whoever can write it can add a key clients will pin. Protect its credentials accordingly |
| Server and tenant administrators | their actions are trusted and recorded as events |
| The key backends | to keep keys non-exportable and to sign only with the pinned key, which kista checks as far as each backend reports |

| Not trusted | How it is checked |
| --- | --- |
| Upstream repositories | signatures against pinned keys, footers, entry points, size limits |
| Publications (the tenant's keys, its administrators' uploads) | footers, entry points, the channel's rule for the name, a principal's grants |
| The object store | chunk digests and content hashes in the database |
| Tenants' issuer records and upstream prefixes | the egress guard; with `egress.hosts_enforce`, the host list too |
| Bundles and their media | pinned bundle keys, then every file against the pinned source keys, freshness per upstream and cell |
| Clients | grants, constant `401` / `404`, download and rate limits |

## Hardening checklist

- Run with `profile: prod` (the default). It refuses development shortcuts: file keys without
  `allow_file`, plain `http` to vaults and stores, Azure `default` credentials, Google
  `service_account` key files, `require_hsm: false`, rotation minimums below `rotation.min_floor`
  (24 hours by default).
- Keep channel keys in a vault or KMS; give kista read and sign on its keys only, and alert on key
  changes in the backend's audit log.
- Block public access on buckets and containers.
- Keep `staging` and `prod` keys apart.
- Send events to an external log pipeline.
- Protect the database credentials as you protect the keys; on AWS and GCP, log in with the
  workload's identity (`store.login.kind: aws` or `gcp`) instead of a password.
- On a cloud, scope signing to one deployment's keys and deny tagging them to anyone else (the
  [AWS](deployment/aws.md#for-production) recipe's `kista-purpose` and `kista-deployment` tags).
- Deploy the image by digest and verify its signature ([Deployment](deployment/index.md#verifying)).
- On Kubernetes, follow the chart's hardening list ([Kubernetes](deployment/kubernetes.md#hardening)):
  the NetworkPolicy on, egress to `169.254.169.254` blocked where no metadata identity is used,
  and the namespace's RBAC treated as the administration boundary.
- On a hosted service, turn on `egress.hosts_enforce` and list the hosts tenants may reach; never let
  a source-restricted host trust kista's egress addresses.

## Reporting a vulnerability

Report vulnerabilities privately through a
[GitHub security advisory](https://github.com/hugr-lab/duckdb-extension-repository/security/advisories/new)
on the repository. Do not open a public issue.
