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
- **Released versions are immutable within their source.** A released (source, name, version,
  DuckDB version, platform) never changes its body in the tenant, even once purged (the tenant's
  own source: per channel). It can be yanked or purged, never
  replaced; a purged slot stays taken. A key rotation changes only the signature. Two sources may
  release one version under different bodies in one channel: only the selected source's is served,
  and a switch of the source, an administrator's act, is the one way the body behind a version
  changes.
- **Separate keys per channel.** A key belongs to one channel; one fingerprint exists once per
  server. A `staging` channel that signs whatever a publisher uploads must not share keys with
  `prod`.
- **Revocation.** A yanked binary stays loadable where it is installed, because the client trusts
  the key. Only retiring the key (after rotating to a new one) revokes it everywhere. See
  [Key rotation](administration/key-rotation.md).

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
  name, for a name the upstream lists (or `*` for pull-through), bounded per tenant and per caller;
  a caller without the grant gets the answer it would get without them, so it learns nothing of what
  is mirrored.

A build that fails any check is rejected: a publisher gets an error answer, and an upstream run
records the rejection as an `upstream.rejected` event.

## Who can take a name in a channel

kista reserves no name and keeps no list of names. A channel serves each name from one source,
the one its **rule** names ([The catalogue](catalogue.md)), and that rule is the one place a name
is held.

- **What refuses.**
  - A release under a name whose rule names another source: for every caller, under the channel's
    lock, whatever its grants (`409`).
  - A placement from the catalogue by a caller who does not administer the channel, into a channel
    with no rule for the name. A promotion is an arrival: its build writes the rule when it lands.
  - Two upstreams of one channel listing one name.
  - An alias (`postgres`, `s3`) as a name.
- **A name without a rule goes to the first arrival.** The first build to land under a name writes
  its rule (`source.set` with `arrival: true`), DuckDB's core and community names included. It holds
  for every way a build arrives:
  - a publisher with `publish` on the tenant or the channel publishes it. The tenant's own
    administrators gave that grant and can give a narrow one; the publisher could already publish
    any other name the channel's clients install;
  - a **follow** takes every name of its source the channel has no rule for, once the source's
    holds have passed. A follow is the tenant's consent to a source, not to a name: a tenant that
    follows a distributor and uses `httpfs` from no other source gets that distributor's `httpfs`;
  - `*` on a pull-through upstream, or on a mirror of a kista channel, takes any name no other
    upstream of the channel lists when its fetch starts; a name listed after that is settled by the
    channel's rule.
- **Listing a name does not hold it.** A publisher or a follow takes a name a lazy mirror or a
  pull-through upstream of the channel lists but has not fetched yet, as any name without a rule.
  `*` never takes a name another upstream of the channel lists.
- **A distributor cannot place.** Its publisher publishes into the tenant's catalogue only, under
  any name; a publication on a channel's route is refused, and so is a grant to it. Its build
  reaches a channel by the tenant's rule naming that source, by an administrator's decision or
  placement, or by a follow the tenant set up.
- **What to do.** A channel that must take a name from one source gets a rule for it beforehand: a
  channel administrator writes a rule for any name and any source of the tenant before a build
  exists. An administrator who finds a name taken switches the rule back, which lets the other
  source in again.
- **Autoload installs DuckDB's builds only.** DuckDB autoloads core extensions from its own
  repository or a passthrough channel, and accepts DuckDB's key only: pointed at a signed channel it
  fetches the file and refuses the signature. A client gets a signed channel's `httpfs` only by
  `INSTALL httpfs FROM <repo>`. Not verified at kista's DuckDB pin: whether a later autoload loads
  the copy such an install left in the extension directory. A passthrough channel serves DuckDB's
  own bytes whatever the tenant's signed channels hold.
- **Reads.** `publish` or `promote` on a tenant or a channel reads the provenance and the download
  statistics of every name in its scope, mirrored ones included, and attaches documents to their
  builds.

## Key custody

- **Private keys never leave the signer.** Production keys live in HashiCorp Vault / OpenBao
  Transit, Azure Key Vault, Azure Managed HSM, AWS KMS or Google Cloud KMS; kista sends a 32-byte
  digest and receives a signature. The database stores public keys and signer references only.
- **Keys are checked, not trusted.** RSA-2048 with `e = 65537`; signing only; not exportable; not
  imported; version pinned; HSM-backed on Azure and Google Cloud by default; tagged or labelled with
  their purpose on Azure, AWS and Google Cloud; properties re-read while in use; every signature
  verified against the registered public key and the key identity the backend reports.
- **One key, one role.** A key is a channel key, a tenant's attestation key or a tenant's client
  key, and never two of them, nor two tenants': a fingerprint is registered once on the server and
  never again, and a cloud key is opened only for the role its `kista-purpose` tag or label names
  (`channel-signing`, `attestation-signing`, `client-assertion`). A signer signs the 32-byte digest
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
  client keys, never an attestation key; a client key there is held at this weakest tier, which
  server administrators see beside the key and its `client_key.add` event records.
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
- **Licence managers** (`auth.server_license_admins`, from the configuration file only) manage
  every tenant's licences and nothing else, so a job that writes licences needs no server
  administrator's token. It reads every licence, and writes only the entries of distributors'
  publishers (spec 0035): any other entry answers as a missing path does. A leaked licence manager's
  token can import, replace, remove licences of those entries and make them private. It can never make one public (which would serve its token to anyone served a
  public release), publish, block, or add upstreams or keys. A licence still has to verify against
  a key a live release declares. A distributor's entry is its licence manager's and the server
  administrators' to write (spec 0037): a tenant administrator, or a stolen tenant administrator's
  token, can no longer remove, replace or make public a distributor's licence in its entry. They can
  still import a copy of it into another entry where its key is live and make that public: the
  distributor's terms and the public-serving warning cover it, kista does not prevent it. A licence
  older (by `iat`) than one the tenant holds from the same issuer for the same holder (in a
  distributor's entry whatever its key, elsewhere verified by the same key, so a licence a tenant
  administrator signs with a key of their own never blocks the issuer's) is refused on every path.
  The rule stops replays (a remote restored from a backup, a bundle imported
  again) but not a writer who may remove the newer licence first; short licence lifetimes remain the
  real control.
- **Distribution admins** (`auth.server_distribution_admins`, from the configuration file only)
  provision a distributor's part of every tenant. It reaches distributors' publishers only (spec
  0037): never the tenant's own publishers, with the licence-key mark or without, so not a tenant's
  CI publisher that holds its grants (they answer it `404`), and it writes no grants and creates no
  ordinary publisher. A leaked distribution admin's token can create a distributor's publisher, add
  its own key to one, and publish into the catalogue as the distributor does. Nothing it publishes
  reaches a channel by itself, and a channel's `auto` rule or follow of that publisher, which the
  tenant wrote, places it only once the tenant's [minimum hold for distributors'
  publishers](access.md#the-minimum-hold-for-distributors-publishers) has passed (a day by default;
  the role cannot lower it): time to revoke the key with `purge_held`, which purges what it
  published. Through a follow of that publisher, or an `auto` rule, the token brings new versions
  and, through a follow, new names too: a follow takes every name of its source the channel has no
  rule for, DuckDB's names and a name an upstream lists but has not fetched yet among them
  ([Who can take a name in a channel](#who-can-take-a-name-in-a-channel)). A distributor alerts on
  `publisher.key.add` and on a `catalogue.hold` by a distribution admin. Probes are refusals: a
  name one of the tenant's own publishers holds answers `409 publisher-taken`, recorded as
  `authz.refused`; a key is unique in the tenant, so adding to a distributor's publisher a public
  key one of the tenant's own publishers holds answers `409`, recorded as `authz.refused` (`reason`
  `key-taken`; one a distributor's publisher holds already is a plain `409`). That `409` tells the
  distribution admin that the tenant holds that public key (a public key, not a secret); and the
  other way round, a key a distributor's publisher registered first cannot be registered on one of
  the tenant's own publishers. Distributors' publishers are counted apart (at most 10 a tenant by default, `limits.ceilings.distributor_publishers`), so
  they never use up the tenant's own room. It can still withdraw a distributor's versions. It cannot
  read channels or keys, or change a tenant, a channel or a key set; it reads a tenant's state and
  expected holder, each read an event. A server has one distributor: a second
  one's publishers on the same server would be the first's distribution admin's and licence
  manager's to reach. It reads a distributor's download statistics
  across tenants (spec 0036), for the distributor's entries only: every row is a sum per week and
  extension, naming no tenant or channel, and a tenant's downloads (and, on their own, its
  installer-days) appear only in a row with at least `statistics.distributor_min_tenants` such
  tenants. Each week is a snapshot computed once when it is complete and never again, so asking
  twice, before and after a publisher's re-mark, a tenant's deletion, a late count or a prune,
  answers the same week the same: two answers cannot be subtracted to isolate a tenant. Only tenants
  the operator lists in `statistics.public_tenants` are answered whatever their size; an empty list
  exempts no one. The minimum guards against accidental disclosure, not against the server's
  operator nor against a distributor controlling several tenants (or one organisation's several
  tenants), which can make up the minimum alone; and a `withheld` row still tells that at least one
  tenant, fewer than the minimum, downloaded the extension that week. A deleted tenant's share
  stays in the weeks already computed, for up to 106 weeks (sums naming no one, but a row may be a
  single public tenant's figure).
- **Publishers** sign each request with their developer's SSH key (spec 0023). kista stores only
  public keys, so a copy of its database cannot publish. A signature binds the method, the path and
  query, the body's SHA-256 and a time within five minutes, so a captured request cannot be sent
  elsewhere or with another body; the body is checked before anything is written. Signed requests
  are accepted only on the publishers' routes.
- **DuckDB clients** send the token from an http secret. Its `SCOPE` must end with a slash
  (`https://host/acme/prod/`): DuckDB matches scopes by string prefix, so without the slash the
  token would also be sent to `https://host/acme/prod2/`.

Details: [Access](access.md).

## Grants and visibility

- **Default deny.** Without a grant, a principal gets nothing beyond public releases. `publish` and
  `promote` are never implied by `admin`, and an issuer-wide grant never carries `admin`'s rights.
- **Public and private.** A public release is served to anyone, also over plain `http` (the
  signature, not the transport, protects it; this is how a client bootstraps httpfs). A private
  release needs `https` and a token with `install`.
- **No existence leaks.** Inside a channel, a request without a valid token for anything not public
  answers `401`; with a valid token but no grant, `404`, the same as a missing path, with identical
  bodies and headers and the same database work. Non-public answers carry
  `Cache-Control: private, no-store` and `Vary: Authorization`.
- **What is always public**: tenant and channel names, a signed channel's
  `/.well-known/duckdb-extension-repo.json` (the public keys DuckDB needs before it can send a
  token), a tenant's attestation public keys, and passthrough channels.
- **Blobs are never reachable by hash.** A body is resolved only through a release the caller may
  see, and whether another tenant stores the same body is not observable: every commit uploads.

## Outbound requests

Every request kista makes on a tenant's behalf (issuer discovery, JWKS, upstream fetches, private
upstream token endpoints, feeds, event sinks) goes through one egress client:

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

### A tenant's credentials {#a-tenants-credentials}

A tenant's administrator may write a [credential](upstreams.md#a-tenants-credentials) for a private
upstream: an address kista posts a token request to, and a prefix the token is sent under.

- **No secret at rest.** No row, answer, event or log holds one. The credential names a client key
  of its own tenant; the private key never leaves its key source. Pointing kista at a key stays a
  server administrator's act: a tenant's administrator names no signer reference, so cannot make
  kista sign with another tenant's key or probe a key source.
- **One key, one tenant, one audience.** Two tenants never share a key, so a tenant that names
  another's client id signs with its own key and is refused. The assertion's `aud` is the endpoint
  it is posted to and nothing else, so an endpoint that receives one cannot use it at another. The
  claims are built and signed inside the key service: no route has a client key sign bytes of the
  caller's choosing.
- **The request** is bounded as an issuer's or an upstream's URL is: one form
  `POST` to a path on a host the tenants' egress reaches, with three values the administrator chose
  (`client_id`, `scope`, `audience`) and an assertion valid a minute for that endpoint only. The
  URL takes no query and no fragment. Not the configured credentials' client: a tenant credential
  has no `allow` of its own.
- **The answer is untrusted**: its token's size and life are bounded by settings, its error code
  by a grammar. **The request budget is the name's**: a failure's 30 seconds, and the 30 seconds
  between two checks, cannot be reset by rewriting the credential, by removing and adding it, or by
  abandoning a request; the names a replica remembers for a tenant are bounded by its ceiling of
  credentials. A host in either URL takes no percent-encoding, so nothing decoded reaches a record,
  a list or a log.
- **Where the token goes**: only to an upstream of the same tenant whose prefix is under the
  credential's one prefix, on a host egress allows, never on a redirect.
- **Who decides.** A tenant's administrator alone starts a licence relay from, and usage forwarding
  to, any host egress allows. The operator keeps the view of it (`GET /api/v1/tenant-credentials`) and the
  [host list](#the-host-list).
- **Public.** With `upstreams.tenant_credentials_public` off, content fetched with a tenant's
  credential is not served to anonymous callers. That guards against an accident and is not a
  boundary: an administrator who can fetch a private file can publish it as an own build. With it
  on, the mirror re-publishes a source's private content when its administrator chooses so. A
  hosted service leaves it off.
- **Fail closed.** No credential of the name, a retired key, a key that changed in its source, a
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
are checked against their hash on every read. Storage domains are pinned to their stores and marked
with the deployment; kista refuses to start on a store that is readable anonymously. A bucket
writer can deny service, not substitute a body. See [Storage](storage.md).

## Entries' icons and summaries

A catalogue entry's icon (spec 0036) is never active content: only a PNG passes, with a strict chunk
allow-list, nothing after `IEND`, its image data ending with its last `IDAT`, its size read from the
header before anything is decoded (at most 512 pixels a side, decodes 4 at a time, about 4 MiB each at
a decode's peak), and a full decode
whose size must be the header's. It is served with kista's own type, `nosniff`, `default-src 'none';
sandbox`, `inline` and `same-origin`, after the caller is authorized and the entry found, checked
against its hash; the console shows it from a `blob:` URL of a fixed type. The summary is plain text
on one line, without control, format, separator or invisible filler characters, and the console
never makes it markup or a link. A publisher writes only its own entries; a tenant's administrators
only the tenant's own sources; a distributor's entries are its publisher's, its distribution admins'
and the server administrators'. A captured signed write never undoes a newer one (`409 stale`).
A stolen distribution admin's token, or a publisher key it adds, could restyle every distributor's
entry at once: every write is a `catalogue.meta` event naming the actor kind and the signing key,
to alert on.

## Attachments and signed statements

[Attachments](attachments.md) are documents about a body (SBOM, vulnerability scan, review,
provenance). They are shown only through a release the reader may see, are served as data with
`nosniff` and a sandboxing content security policy, and record who stands behind them: a
publisher's self-assessment is labelled as such.

Between repositories, documents travel as **signed statements**: a JSON object canonicalised by
RFC 8785, signed RSA PKCS#1 v1.5 over SHA-256 of `kista-statement-v1\0` followed by it, with a
tenant's attestation key. The domain separator keeps a statement signature apart from an extension
signature, and the fingerprint registry (and on Azure, AWS and Google Cloud the
`attestation-signing` tag or label) keeps an attestation key apart from a channel key and from a
tenant's [client key](signing-keys.md#client-keys). A subscriber
accepts statements only under keys it pinned, only for bodies it holds, and verifies every field it
shows; content is fetched only from the fixed path under the configured feed URL, through egress.

**Documents handed on** ([spec 0045](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0045-received-reports/spec.md)).
A tenant whose feed has `export` set hands that source's documents on, online and in bundles, with
the issuer's statements unchanged: it signs nothing.

- **Integrity.** The downstream verifies each statement against keys its administrator pinned, the
  content against the statement, and a report against its own list of bodies. A relay, a gateway
  or a bundle cannot alter, retitle or re-bind a document.
- **Keys.** Pins come from the issuer, out of band. kista shows no fingerprint a relay sent, so a
  relay cannot talk an administrator into pinning its key. A rotation at the issuer stops documents
  until the new key is pinned.
- **A relay can withhold**, and what it omits is omitted for good: the downstream's cursor passes
  it, and moves no further than the body's own verified statements. A lower issue of a report can
  show as current when the highest was withdrawn before the downstream first received the body's
  documents: a source retracts with a higher issue.
- **Leaving a tenant** takes `export` on the source's feed and a `feed` grant; setting `export`
  widens what every existing holder of `feed` receives. A feed with `via` contacts only `via`: its
  issuer's URL is an identity.
- **What a source learns** from the default offer: the hashes of every build the tenant received
  from outside, undecided ones and other upstreams' included; never the tenant's own builds.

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
says is not promised: it is the issuer's word, inside a border that names the issuer from the
record. A report's summary members have fixed names, grammars and bounds; a list that breaks its
rule is left out and flagged, never shown.

## Bundles

An air-gapped site takes extensions from **bundles** a connected kista exports
([Exporting a bundle](upstreams.md#exporting-a-bundle), [Importing a bundle](upstreams.md#importing-a-bundle)).
The trust comes from the site:

- **Bundle keys.** Every bundle is signed with an Ed25519 key, and is imported into a tenant only
  when that key's fingerprint is pinned for the tenant in the configuration (`upstreams.bundle_keys`):
  one tenant's key holder cannot sign for another tenant. Sign offline (`kista bundle sign`) rather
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
  `upstreams.bundle_sources` allows that source for the tenant. The flag is the exporter's word: an
  honest-user control, not DRM.
- **Input.** The manifest, the tar and its order are checked, entries outside the manifest are read
  through and capped, sizes are bounded by `blob.max_body`, and one file at a time is spooled.
- **The gateway.** The export ships each mirrored file with the signature its source made, never a
  key of the gateway's: a gateway without the bundle key can only withhold. An own channel exported
  as a source is the exception, signed by the channel's key the site pinned. Apart from `-sync`,
  which runs the mirrors, the export contacts nothing but the sources' `.well-known` files, through
  egress, and no credential reaches a bundle.
  A plan discloses the site's sources, allowlists, platforms, DuckDB versions and held bodies to
  whoever exports it.
- **Statements** (spec 0014 phase 1b). They stay signed by their issuer and are judged at the site
  under its own pins; the bundle's keys file is unsigned and used only by fingerprint. Neither a
  carrier nor the bundle key's holder can forge, change or reorder a statement. The holder can leave
  statements out of a range, a withdrawal among them, and withhold documents: a source's numbering
  has gaps, so a range cannot prove it is whole. The site applies every withdrawal it receives and
  moves a cursor no further than a statement it verified; `bundle reset -feed` takes the history
  again from another bundle. A gateway's export feeds keep what they refused and statements about
  documents they do not hold within a cap of their own, apart from the documents quota.

## Tenant deletion

- **Two steps, server administrators only.** A tenant is suspended first and can be deleted only
  after `tenants.min_suspended`; the delete needs the tenant's exact ETag over the API and the name
  typed again in the CLI and the console. A tenant administrator cannot delete its own tenant.
- **Fail closed.** From the delete, the tenant answers `404` on every DuckDB and API route exactly
  as a name that never existed, no write for it commits, its upstreams, feeds and re-signing stop,
  and nothing is served or signed from a half-deleted tenant.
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
| Publishers' uploads | footers, entry points, grants, the channel's rule for the name |
| The object store | chunk digests and content hashes in the database |
| Tenants' issuer records, upstream prefixes and feed URLs | the egress guard; with `egress.hosts_enforce`, the host list too |
| Feed sources | pinned keys, signed fields, content hashes |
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
