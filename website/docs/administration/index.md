---
title: Administration
---

# Administration

This section is the operator's view of kista: who administers what, where each task is done, and
the order of the first day's setup. The pages below go into each task:

| Page | What it covers |
| --- | --- |
| [Command reference](commands.md) | every `kista` command, its flags, output and exit status |
| [Tenants and channels](tenants-and-channels.md) | tenants, channels and their kinds, keys, issuers, tenant administrators |
| [Key rotation](key-rotation.md) | key states, re-signing, what DuckDB clients see, emergency revocation, the client key |
| [Upgrading](upgrading.md) | migrations, `store.migrate`, `min_reader`, rolling upgrades with several replicas |
| [Backup and restore](backup-restore.md) | the state kista keeps, backup order, restoring and verifying bodies |

## Roles

| Role | Who | Acts through | May do |
| --- | --- | --- | --- |
| **Server administrator** | whoever runs `kista admin` as the service's OS user; or a principal listed in `auth.server_admins`, with a token from a server issuer (`auth.server_issuers`) carrying a server audience | the CLI; the API and the console with a server token | everything, in every tenant |
| **Tenant administrator** | a principal of one of the tenant's issuers holding a tenant-wide `admin` grant | the API and the console with a tenant token | the tenant's issuers, grants, extension groups, publisher keys (while `publishers.tenant_keys` is on), channels and releases; its own source's builds: an upload by hand, a purge, a take-back |
| **Channel administrator** | `admin` granted on one channel | the API and the console | that channel's DuckDB versions, key activation and retirement, releases |
| **Extension administrator** | `admin` granted on one extension or extension group (in a channel or all) | the API and the console | that extension's releases; its attachments with a grant in every channel |
| **Auditor** | the `audit` verb on the tenant | the API and the console | reading the tenant's events, statistics and attachments |

Some operations are **server-only**, whatever the grant, in the CLI and the API alike:

- creating, suspending and resuming tenants;
- adding DuckDB versions and their C API maxima;
- assigning token audiences to tenants;
- registering a channel key by signer reference, and naming the client key (`upstreams.client_key`);
- `force` on key activation and retirement;
- taking back a version of any source, lifting a take-back (a tenant administrator takes back its
  own source's versions; no one but a server administrator lifts), and purging any source's build
  (spec 0053 phase 5b-1);
- a tenant's publisher keys, while `publishers.tenant_keys` is off;
- storage operations: `blob check`, `blob verify`, `blob gc` (CLI only).

Server administrators come from the configuration file (`auth.server_issuers`,
`auth.server_admins`) and change only with a restart. Tenant administrators are grants in the
database and change at once. A token is either a server token or a tenant token, never both: see
[Access](../access.md).

## Where each task is done

`kista admin` covers everything. The [HTTP API](../api.md) covers what tenant administrators do and
most server tasks. The [console](../console.md) at `/ui/` is a UI over the API; it adds no rights of
its own.

| Task | CLI (`kista admin`) | API | Console |
| --- | --- | --- | --- |
| Migrate or check the schema | `migrate`, `check` | no | no |
| Back up a SQLite database | `backup` | no | no |
| Storage checks, verification, garbage collection | `blob check`, `blob verify`, `blob gc` | no | no |
| Check a key in a key source | `key check` | no | no |
| DuckDB versions | `version` | server | server view |
| Tenants, suspend and resume | `tenant` | server | server view |
| Tenant audiences | `tenant audience` | server (tenant admins read) | yes |
| Channels and their DuckDB versions | `channel` | tenant or channel admin | yes |
| Register a channel key | `key add` | server | server, in the key view |
| Activate or retire a key | `key activate`, `key retire` | channel admin (`force`: server) | yes |
| Re-sign a channel | `key resign` | no (replicas with `serve.resign` do it) | progress in the key view |
| Releases: yank, deprecate, current, visibility, purge | `release` | extension admin | yes |
| Place a version from the catalogue (and promote it from the previous channel) | `release place` | the `promote` verb (without channel admin, only what the previous channel of the order serves) | yes (**Place…**, **Promote…**) |
| Read the catalogue | `catalogue list`, `catalogue show` | tenant admin | no |
| Add to or purge from the catalogue | `catalogue add`, `catalogue purge` | tenant admin (over the API: a publication into the catalogue takes one of the tenant's publisher keys, or a tenant admin's upload by hand while `publishers.tenant_keys` is on; a purge of any source's build is the server's) | yes (**Add a build…**, **Purge…**) |
| Take back a version | `catalogue take-back`, `catalogue take-backs` (any source: the server's) | tenant admin, its own source's (spec 0053 phase 5b-1); server: any | yes (**Take back…** on an entry's page; any source's on the server's **Take-backs** page) |
| Lift a take-back | `catalogue lift` | server | the server's **Take-backs** page (**Lift…**) |
| Blocks | `block` | tenant admin | yes |
| Issuers, console clients, grants, extension groups | `issuer`, `grant`, `extension-group` | tenant admin | yes |
| The tenant's publisher keys | `tenant publisher-key` | tenant admin (server while `publishers.tenant_keys` is off) | yes |
| Upstreams (the server's: a tenant's channel follows one) | `upstream` | server | yes (the server area) |
| Bundles: plan, export, import, upload | `bundle` | server | uploads (the server area's **Bundle uploads**) |
| A name's source in a channel | `channel source` | channel admin | yes |
| Follow a whole source (an upstream too: it is made in no channel, spec 0053 phase 4d) | `channel follow`, `channel unfollow` | channel admin | yes (a channel's Sources tab) |
| [Attachments](../attachments.md): documents about a source's builds | `attachment <source> …`, as the server (any source, any kind, a report too) | extension admin, the tenant's publisher keys (SBOM and provenance), of the tenant's own source, never a report; `readers`: tenant admin; a server admin, any source, as the server | yes (a release's Reports card) |
| Which tenants see an entry's documents | `documents` | server admin (the tenant's administrators and auditors read) | no |
| The server's credentials and client key | `credential`; `upstream credential` names one | server admin | the server area's **Credentials** (read; a row added, changed, removed and checked) |
| Events | `events list` | tenant admins and auditors; server events for server admins | yes |

## Day-one setup

The order matters: each step needs the one before. [Getting started](../getting-started.md) does a
minimal version on one machine.

```mermaid
flowchart TD
    A[Build the binary] --> B[Write the configuration]
    B --> C[Database: migrate]
    C --> D[Storage: blob check]
    D --> E[Keys: key check]
    E --> F[DuckDB versions]
    F --> G[Tenant]
    G --> H[Channels and their versions]
    H --> I[Channel keys]
    I --> J[Issuers and tenant administrators]
    J --> K[kista serve]
    K --> L[Releases and upstreams]
```

1. **Get kista**: the image `ghcr.io/hugr-lab/kista` or a release binary, verified
   ([Deployment](../deployment/index.md)), or build `bin/kista` with `make build` (`make console`
   first to embed the console).
2. **Write the configuration** ([Configuration](../configuration.md)): `profile`, `store`,
   `blob.domains` (one domain, `default`), `signers` (key sources), `serve` (listeners, `public_url`),
   `auth` (server issuers and administrators), `egress`.
3. **Prepare the database** ([State](../state.md)): `kista admin -config kista.yaml migrate`, or let
   `kista serve` migrate with `store.migrate: auto`.
4. **Check the storage**: `kista admin -config kista.yaml blob check` pins the domain to its store
   and writes its marker ([Storage](../storage.md)).
5. **Check each signing key**: `kista admin -config kista.yaml key check -signer <ref>`
   ([Signing keys](../signing-keys.md)).
6. **Register DuckDB versions**: `version add` with their C API maxima.
7. **The tenant**: a single-tenant server (the default) has its tenant, `main` or
   `serve.default_tenant`, made by `migrate` on a fresh store; a multi-tenant server
   (`serve.multi_tenant: true`) creates each with `tenant create`
   ([The server's flavour](../configuration.md#the-servers-flavour)).
8. **Create channels**: `channel create` (`signed` or `passthrough`), then `channel versions -add`.
9. **Bind keys** to each signed channel: `key add <tenant>/<channel> -signer <ref> -active`.
10. **Issuers and administrators**: `issuer add`, `tenant audience add` if the issuer cannot use the
    canonical audience, `grant add -verb admin` for the tenant's administrators, and
    `issuer console` for the console's sign-in.
11. **Start** `kista serve` and check `/readyz`.
12. **Fill the channels**: `catalogue add` and `release place`, the tenant's publisher keys and a follow of `tenant:<tenant>` ([Publishing](../publishing.md)),
    upstreams and the channels' follows of them ([Upstreams](../upstreams.md)); grants for `install` on private extensions
    ([Access](../access.md)).

Steps 6 to 10 are the [Tenants and channels](tenants-and-channels.md) page.

## Routine operations

- **Watch events**: `kista admin events list -server`, `kista admin events list <tenant>`, or a
  sink ([Observability](../observability.md)).
- **Verify storage**: a quick `blob verify` daily from cron, `blob verify -full` monthly
  ([Backup and restore](backup-restore.md)).
- **Collect garbage**: set `gc.interval` once every replica runs a version that supports it, or run
  `blob gc -apply` by hand ([Storage](../storage.md)).
- **Rotate keys** on a schedule, and know the emergency procedure ([Key rotation](key-rotation.md)).
- **Back up** the database, then the blob storage ([Backup and restore](backup-restore.md)).
- **Upgrade** with attention to `min_reader` ([Upgrading](upgrading.md)).
