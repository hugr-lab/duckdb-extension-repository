---
title: Access
---

# Access

kista has no accounts and stores no passwords. It verifies JWTs from issuers you trust, turns a
token's claims into **principals**, and decides with **grants**: principal × resource × verbs. Each
tenant trusts its own issuers; the server trusts its own for server administrators. The design
reasoning is in
[spec 0006](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0006-serve/spec.md),
[spec 0007](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0007-api/spec.md)
and [spec 0017](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0017-extension-groups/spec.md).

## Public and private

Every release is `public` or `private`.

- A **public** release is served to anyone, over `http` and `https`, with or without a token.
- A **private** release is served only over `https` to a token holding `install` on it. To everyone
  else it does not exist: a private, yanked, unserved and never-existing path answer the same.

| Request on a signed channel's DuckDB route | Public release | Private release | Missing, yanked, not served |
| --- | --- | --- | --- |
| no valid token, or the `http` listener | `200` | `401` | `401` |
| valid token, no `install` | `200` | `404` | `404` |
| valid token with `install` | `200` | `200` | `404` |

An invalid or expired token is treated as **no token**: public releases are still served, so a stale
DuckDB secret never breaks the bootstrap. "Current" is decided per caller: adding a private release
never changes what an anonymous client gets. Tenant and channel names are public, and so is each
signed channel's `/.well-known/duckdb-extension-repo.json`. A passthrough channel looks at no token
and answers `404` for every miss (see [Upstreams](upstreams.md#passthrough-channels)).

## How DuckDB presents a token

DuckDB sends the token of an `http` secret whose `SCOPE` covers the repository's URL:

```sql
SET allow_extension_repositories = 'allowed';   -- to add a repository by its prefix
CREATE EXTENSION REPOSITORY acme WITH PREFIX 'https://kista.example.com/acme/prod';
CREATE SECRET acme_token (
    TYPE http,
    BEARER_TOKEN 'eyJhbGciOi…',
    SCOPE 'https://kista.example.com/acme/'
);
INSTALL tresor FROM acme;
LOAD tresor;
```

- Tokens are read only on `https` listeners; an `http` listener ignores `Authorization`.
- A token issued by tresor (or any issuer of the tenant) must carry the tenant's audience (below).
- A server administrator's token is no token on the DuckDB routes, and so is a `kista_…` Bearer (a
  retired API key, before spec 0023), so a stale configuration still installs public releases.
- An issuer record's `max_token_lifetime` (default 24h, at most 7 days by default: `limits.ceilings.issuer_token_lifetime`) bounds how long a token in a
  persistent DuckDB secret can live.

See [Using kista from DuckDB](duckdb.md) for repositories, keys and secrets in full.

## Token issuers per tenant

An **issuer record** names an OIDC/JWT issuer a tenant trusts. A tenant holds at most 16 by default (`limits.ceilings.issuers`).

```bash
# Keycloak: roles from realm_access.roles
kista admin -config /etc/kista/kista.yaml issuer add acme \
  -name kc -url https://sso.acme.example/realms/acme \
  -roles-claim realm_access.roles -groups-claim groups -client-claim azp

# Microsoft Entra ID: pin the directory
kista admin -config /etc/kista/kista.yaml issuer add acme \
  -name entra -url https://login.microsoftonline.com/<tenant-id>/v2.0 \
  -require tid=<tenant-id> -roles-claim roles -client-claim azp -max-lifetime 12h
```

| Field (API) | Flag | Meaning |
| --- | --- | --- |
| `name` | `-name` | `[a-z][a-z0-9-]{0,15}`, unique in the tenant, immutable; principals are namespaced by it |
| `url` | `-url` | the issuer URL, `https`, exact, unique in the tenant, immutable (a new URL is a new record) |
| `jwks_uri` | `-jwks-uri` | skip discovery and use this JWKS |
| `algorithms` | `-alg` (repeat) | from `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `EdDSA`; default all of them. `none` and `HS*` never |
| `required_claims` | `-require claim=value` (repeat) | exact claim values every token must carry, at most 16 |
| `roles_claim`, `groups_claim`, `client_claim` | `-roles-claim`, `-groups-claim`, `-client-claim` | claim paths: keys joined by dots, or a JSON array of keys when a key has dots of its own (`'["https://example.com/roles"]'`) |
| `max_token_lifetime` | `-max-lifetime` | `exp - iat` above it is refused; default 24h, 1m..7d |

When a record is added, discovery (unless `jwks_uri` is given) and the JWKS are fetched through the
[egress client](upstreams.md#egress); the discovered `issuer` must equal the record's URL and the JWKS
must hold a usable signing key. Issuers on a private network need `egress.allow`.

**The host list.** With `egress.hosts_enforce` (spec 0044, see
[Upstreams](upstreams.md#the-host-list)), an issuer works only when both its URL's host and its
JWKS's host are on `egress.hosts`. They often differ: Google's discovery is on `accounts.google.com`
and its JWKS on `www.googleapis.com`; Entra serves both from `login.microsoftonline.com`. Issuer add
checks the URL's host and an explicit `jwks_uri`'s first, and a discovered `jwks_uri`'s before it is
fetched; a host off the list answers `400` with the problem type `egress-host`, naming that host.
The list changes only at restart, and nothing is cached across one, so an issuer whose host was
removed fails at once: each of its tokens fails with the reason `issuer host not allowed` (the
token-failure log line; `issuer_host_not_allowed` in the `auth.failure` event). Server issuers are
not narrowed: their URLs are the configuration's own.

**Required claims matter** for issuers that let anyone choose the audience (GitHub Actions, Google,
a shared Keycloak realm): without them, any account of the issuer could present a token. For Entra,
also set "assignment required" on the app registration.

Over the API (tenant administrators): `GET, POST /api/v1/tenants/{t}/issuers`,
`GET /issuers/{name}`, `DELETE /issuers/{name}` with `If-Match` (an issuer's ETag is its id).
Removing a record removes its grants, so a record added later under the same name starts with none.
A record cannot have a CI token issuer's URL: GitHub Actions' (`https://token.actions.githubusercontent.com`,
or `token.actions.<name>.ghe.com`) or a GitHub Enterprise Server's (`…/_services/token`). Any
workflow there can request a token for any audience. CI publishes with one of the tenant's
publisher keys instead (see [Publishing](publishing.md#publisher-keys)).

### Audiences

A token must carry, in `aud`, one of its tenant's audiences:

- the canonical `<serve.public_url>/<tenant>`, for example `https://kista.example.com/acme`;
- audiences a **server administrator** assigns, unique across tenants, for IdPs that cannot issue an
  https audience without a verified domain (Entra: `api://kista-acme`):

```bash
kista admin -config /etc/kista/kista.yaml tenant audience add acme api://kista-acme
```

A token for tenant A never works at tenant B. Changing `serve.public_url` changes every canonical
audience.

### Verification

A token is a compact JWS of at most 16 KiB with a `kid`; its key comes from the record's JWKS (RSA
2048-4096 bits, or the curve the `alg` names). `exp` and `iat` are required, `nbf` respected, with
60 seconds of skew. JWKS are cached by `Cache-Control` within 5m..24h; an unknown `kid` triggers at
most one background refresh per URL per minute. Failed tokens are logged with the record and a reason
class, never the token or its claims.

## Principals

A valid token yields principals, namespaced by the issuer record's name:

| Principal | From |
| --- | --- |
| `subject:<issuer>\|<sub>` | the `sub` claim |
| `role:<issuer>\|<role>` | each value at `roles_claim` |
| `group:<issuer>\|<group>` | each value at `groups_claim` (the IdP's groups of people) |
| `client:<issuer>\|<id>` | the value at `client_claim` (`azp`, `appid`, `client_id`) |
| `issuer:<issuer>` | any valid token of that record |

A request signed with one of the tenant's [publisher keys](publishing.md#publisher-keys) has no
principal and takes no grant: it publishes as the tenant. A grant naming `publisher:<name>` is
refused (`400`; `grant add` names `tenant publisher-key add` instead).

Claim values must be strings without control or format characters, at most 256 bytes each and 256
per claim. An Entra groups overage is not resolved.

`GET /api/v1/tenants/{t}/whoami` with a tenant token answers its principals, its grants and
`holds_admin` / `holds_audit`.

## Verbs

| Verb | Gives | Implied by `admin` |
| --- | --- | --- |
| `install` | private releases on the DuckDB routes, and their rows in the index | yes |
| `admin` | management of its resource: the tenant, a channel, an extension or an extension group | - |
| `promote` | place by hand in a channel a version of the catalogue: a channel administrator any version the channel serves, anyone else only a version live in the channel's previous channel of the order (spec 0053) | **no** |
| `audit` | read the tenant's events and statistics, and its structure read-only ([below](#who-sees-what)); tenant-wide grants of every package type only; `whoami` answers it as `holds_audit` | yes, on a tenant-wide grant of every type |

`promote` is never implied by `admin`. There is no `publish` verb for principals (spec 0053 phase
5b-1): a grant naming it is `400`, and the bootstrap refuses it. A tenant's builds are published by
its [publisher keys](publishing.md#publisher-keys) (CI) or uploaded by hand by a tenant
administrator (`admin` on the tenant, never on an extension).

## Grants

A grant is principal × resource × verbs. The resource is one of:

| Resource | Covers |
| --- | --- |
| the tenant | everything in the tenant, every channel, present and future |
| a channel | that channel and every extension in it |
| an extension | that name's releases, in every channel or in one |
| an extension group | each member as a grant on that extension would, in every channel or in one |

```bash
# nodes install everything in prod
kista admin -config /etc/kista/kista.yaml grant add acme \
  -principal 'role:kc|hugr-node' -verb install -channel prod
# a team administers one extension everywhere
kista admin -config /etc/kista/kista.yaml grant add acme \
  -principal 'group:kc|acl-team' -verb admin -extension duckdb_acl
# tenant administrators
kista admin -config /etc/kista/kista.yaml grant add acme -principal 'role:kc|kista-admin' -verb admin
# any token of the record with its required claims may install
kista admin -config /etc/kista/kista.yaml grant add acme -principal issuer:entra -verb install
```

Over the API (tenant administrators):

```bash
curl -sS -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"principal":"role:kc|hugr-node","verbs":["install"],"channel":"prod"}' \
  https://kista.example.com/api/v1/tenants/acme/grants
```

`GET, POST /grants`, `GET, DELETE /grants/{id}`. `GET /grants` takes `?principal=`,
`?extension_group=` and `?extension=`; with `?extension=` each row shows `via` (`tenant`, `channel`,
`extension`, `extension_group`) and `verbs_on_extension`, the verbs that actually apply to that name.
CLI: `grant add|list|remove`, `grant list <tenant> -extension <x>` or `-extension-group <g>`.

Rules:

- An `issuer:` grant carries `install` only, and needs the record to have required claims.
- `audit` is granted on the tenant only, of every package type.
- No name narrows a grant: `promote` on a tenant, a channel or a group reaches every
  name in their scope, DuckDB's core and community names among them. What holds a name in a channel
  is the channel's [rule](catalogue.md#switch-a-names-source): a placement from another source is refused, whatever
  the grant.
- An identical grant is not added twice. A tenant holds at most 1,000 grants by default (`limits.ceilings.grants`), both kinds counted.
- A tenant administrator cannot remove the last tenant-wide `admin` grant (or an issuer record whose
  removal would remove it); a server administrator or the CLI can.
- Grants, issuers, audiences and groups are cached per tenant behind a version: a change applies at
  the next request on every replica.

### Package types

A grant has a **package type** (`package_type` in the API, `-type` in the CLI; see
[Concepts](concepts.md#packages-and-package-types)):

- A grant that names an extension names its type: `duckdb_extension` by default; `*` with a name is
  refused (`400`).
- A grant without a name is of every type, `*`, by default (what every such grant meant before
  types existed), or of one type: then it covers that type's channels and packages only, and
  nothing tenant-level, so creating channels, groups and grants, managing issuers,
  reading the log and listing or importing licences take a `*` grant. `audit` is never granted on a
  grant of one type (`400`): the log has no type. An `admin` grant of one type reads the
  [catalogue](catalogue.md) as an administrator of that type's channels does: their rules and
  placements only.
- A grant on a channel covers the channel's type only. Without a name, `package_type` set to the
  channel's type is the same grant as `*` there: it is stored, and answered, as `*`, so adding the
  other is a duplicate (`409`).
- Answers (`GET /grants`, `whoami`) and events show `package_type` only when it is not the default
  for the grant's shape; `GET /grants?extension=` takes `?type=` for the name's type. `POST /grants`
  takes the type in its body only: `?type=` there is `400`.
- Today `duckdb_extension` is the only type: grants that name no type mean what they did.

## Extension groups

An **extension group** is a named, explicit set of extension names in a tenant: `hugr-platform` =
`tresor`, `hugr_node`, `duckdb_acl`. A grant on the group covers each member, and a name added to the
group is covered at once. Groups are not patterns, and do not nest.

```bash
kista admin -config /etc/kista/kista.yaml extension-group add acme hugr-platform -description "hugr's own"
kista admin -config /etc/kista/kista.yaml extension-group members acme hugr-platform -add tresor,hugr_node,duckdb_acl
kista admin -config /etc/kista/kista.yaml grant add acme \
  -principal 'role:kc|platform-team' -verb admin -extension-group hugr-platform
```

- A name is `[a-z0-9][a-z0-9-]{0,62}`, unique in the tenant and immutable. A member may be added
  before anything is released under it, and may be in several groups.
- Limits, by default (`limits.ceilings.package_groups`, `group_members`, `tenant_group_members`): 100 groups a tenant, 1,000 members a group, 10,000 members a tenant.
- Only a tenant administrator changes members; every change is an event. `admin` on a group lets its
  holders read the group and administer its members' releases, never change its members.
- A group's grants cannot carry `audit`.
- Removing a group a grant names is `409`: revoke its grants first.

API: `GET, POST /api/v1/tenants/{t}/extension-groups`, `GET, DELETE …/{g}`,
`POST …/{g}/description`, `GET, POST …/{g}/members {"add": [...], "remove": [...]}` (1-100 names a
request; names already present or absent are skipped). See [commands](administration/commands.md).
A member is a (package type, name) pair: a change names its names' type as `"package_type"`
(`duckdb_extension` by default; CLI `-type`), the members list shows a member's `package_type`
when it is not the default, and `GET /extension-groups?extension=` takes `?type=`.

## Server administrators and tenant administrators

| | Server administrator | Tenant administrator |
| --- | --- | --- |
| Who | a principal of a server issuer listed in `auth.server_admins`, or the OS user running `kista admin` | a principal holding `admin` on the tenant |
| Token audience | `auth.server_audiences` (default `serve.public_url`) | the tenant's audiences |
| Scope | every tenant and the server | its tenant |
| Server-only | creating, suspending and resuming tenants; DuckDB versions and their C APIs; assigned audiences; registering signing keys by signer reference; `-force` on key operations; the server's upstreams (spec 0053 phase 5b-6: every upstream route, its runs, cells, licence relay and entries' metadata) and bundles (uploads, imports); the server's credentials (the file's entries and the credential rows, their writes and checks, the client key's public key); [taking back](upstreams.md#take-backs) a version of any source and lifting any take-back (a tenant administrator takes back its own source's versions, and lifts none); purging any source's build; a tenant's publisher keys while `publishers.tenant_keys` is off | - |

Administrators of a channel, an extension or an extension group administer that resource only.

```yaml title="kista.yaml"
auth:                                  # file-only; changes take effect at restart
  server_issuers:
    - name: ops
      url: https://sso.example.com/realms/ops
      required_claims: {azp: kista-ops}  # required for a server issuer
      roles_claim: realm_access.roles
  server_audiences: []                 # default: [ serve.public_url ]
  server_admins:
    - role:ops|kista-admin             # kind:issuer|value; issuer: is refused
  server_egress_allow: []              # CIDRs reached only by the server issuers' fetcher
  admin_token_max_age: 1h              # management needs a token issued this recently; at least 1m, at most limits.ceilings.admin_token_max_age (24h)
```

A server issuer's principals never match a tenant's, whatever a tenant names its records. A server
token's identity is at `GET /api/v1/whoami`, with `administrator`.

**Fresh tokens for management.** Every management route, reads included, needs a token issued
within `auth.admin_token_max_age` (default 1h), and a write needs a `sub` or client claim to record
as the actor. A node's long-lived install token is not enough; a token that may not use a route at all
gets `404`. See [HTTP API](api.md).

## Who sees what

- Management answers that the caller may not see are `404`, the same as for a resource that does not
  exist.
- A tenant administrator sees `created_by: server` for records a server administrator or the CLI
  made, and no infrastructure details (signer references).
- A holder of `audit` on the tenant (an auditor; a tenant-wide `admin` of every type implies it)
  reads, read-only and with the administrators' answers, the tenant's structure: `GET` on
  `issuers`, `issuers/{name}`, `audiences`, `grants`, `grants/{id}`, `extension-groups` (every
  group with its grants, `?extension=` too), `extension-groups/{g}` and its `members`,
  `publisher-keys` and `publisher-keys/{id}` (upstreams, credentials and the client key are the
  server's: a tenant reads none; a live upstream's kind, mode and visibility show in the
  [sources list](catalogue.md#the-sources-a-tenant-reads)). It writes nothing, and reads no
  `grants/principals`. An administrator of
  one package type, a channel, an extension or a group holds no tenant-wide `audit` (a group's
  administrator still reads its own group). These reads write no event. An auditor reads the
  [decisions](catalogue.md#know-what-waits) on the decision queue too (spec 0041), and writes none.
- A channel's administrator who is not an auditor reads its channel's events (spec 0041):
  `GET …/events?subject=channel:<c>` (that subject and those under `channel:<c>/`) or a longer
  prefix, and `…/events/{id}` of such an event, never the serving plane's kinds (`install`,
  `extension.use`: they name the installers, whom it sees as counts only), and each
  event's actor by its id only, without its display name or client address; and its channel's
  decisions
  (`GET …/channels/{c}/decisions`). The decision queue and writing decisions are the tenant's
  administrators'.
- A channel's administrator, of a channel of any package type, reads the [catalogue](catalogue.md)
  as the tenant's administrators do, with a fresh token as any management read: every entry, source
  and build, an entry's metadata and icon (with `set_by`, of the tenant's own source) and the
  [sources list](catalogue.md#the-sources-a-tenant-reads), with the rules and placements of the
  channels it administers only. It writes none of it. An extension's or an extension group's
  administrator, in a channel or in every channel, an auditor, and a holder of `promote` or
  `install` alone get `404` on each of those reads.
- `created_by`, and an event's `actor`, take these forms for a tenant's readers:
  `principal:<tenant>/<issuer id>|<sub>` (the token's bare `sub`; `client:<id>` for a token without
  a `sub`; `sub:<sub>` only when the `sub` itself begins with `client:` or `sub:`; the issuer
  record's `id` is in its answer), `publisher:<tenant>` (any of its publisher keys: the event's `key`
  and `fingerprint` name the key, [Observability](observability.md#event-kinds)), `system:<what>`, `anonymous` (an
  event of an unauthenticated request), and, masked, `server` (any other actor: a server
  administrator's, the CLI's). Only a server administrator sees who those were: to a tenant's reader
  the events' `actor=server` filter matches every masked actor, and a masked actor's own form is
  `400`.
- The index lists, to a caller with `install`, the private extensions it may install; to anyone else,
  public ones only.

See [Security](security.md) for the threat model.
