# Spec 0051: A single-tenant server and registration by host

- **Status**: accepted (2026-12-03; the owner's decisions of 2026-12-03; three reviews applied); PRs 0 (#200), 1 (#207) and 2 (2026-12-10, "As built (PR 2)") implemented
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: `reserved …` leaves the `kista admin` table; `make reserved` and the core names lines leave "Moving the pin" and "Before the tag".
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: the feed names and statements this spec names went with the feed.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-09, phase 5b-4): `client-key` leaves the commands (the server has one client key, the setting `upstreams.client_key`; the command exits `2` naming it); `upstream credentials` lists the server's credentials, the file's entries and the credential rows.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, the plan of phase 5c, the owner's decisions): one pass with 0053's phase 5c: PR 2 lands before its bootstrap pull requests, PR 3 carries its scripts and PR 6 its templates and the docs' history (Delivery); a bootstrap section without a tenant is `T`'s or the server's ("The two settings"); the grammar table names 0053's commands (`credential`, `documents`, `catalogue meta <source>`; upstreams and bundles the server's since 0053's phase 5b-6) and drops the removed ones.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5c-4): the CLI's server forms: `upstream credentials` is `credential list`, beside `credential show/add/set/remove/check/client-key` (no tenant); `attachment … <source> …` and `catalogue meta <source> <name>` name no tenant; `documents list <tenant>`, `documents set|clear <tenant> <source> <extension>` take the tenant positionally until PR 3, whose table names them (`documents list/set/clear`, the tenant in effect).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5c-5): an upstream of the bootstrap names no channel, so a section of `upstreams` alone (with `versions` or not) is the server's: its upstreams made, the section recorded without a tenant.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-6): a section of `credentials` alone (with `versions` and `upstreams` or not) is the server's too, and `publisher_keys` is a tenant's part (on a single-tenant server a section naming them is the server's tenant's; on a multi-tenant one it needs `tenant.name`); a server's section has no tenant to adopt, so `-adopt` changes nothing for it, and after `-rearm` its next apply makes what is absent without it.
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

kista comes in two flavours from one image. **A server that is told nothing is single-tenant**:
it has one tenant, `main`, and that tenant is not in a channel's address
(`https://<host>/<channel>`), not asked for by the console, and not typed in `kista admin`. A
**multi-tenant** server says so with one line, `serve.multi_tenant: true`, and is today's:
`https://<host>/<tenant>/<channel>`. Enterest is multi-tenant.

The short address is an **alias**. The tenant still exists under its name in the management
API, in events, in a token's audience and in a statement's issuer. A single-tenant server
answers both addresses and prints the short one.

Second, a server can name one channel as **the host's repository**. DuckDB v2.0.1 registers a
repository by its host, `CREATE EXTENSION REPOSITORY repo.example.com;`. kista answers the file
DuckDB reads for that, and prints the statement.

Both parts are in `v0.2.0`, the first release with a compatibility promise (spec 0046). The
release waits for the second part to be proven on DuckDB v2.0.1 end to end.

### Decisions (2026-12-03)

The owner's:

- Two flavours: multi-tenant, and one default tenant with the tenant out of the path and the
  console. One image.
- **The default is single-tenant** (the owner's words: "with one default tenant"). A multi-tenant
  server says so explicitly.
- Both parts in `v0.2.0`. The management API keeps `/api/v1/tenants/{t}`.
- AWS's repository is an example of a repository to mirror, with no rules of its own.

Taken in review:

- A single-tenant server has exactly one tenant in `v0.2.0`. More tenants with the short form
  kept is a later, additive change.
- The docs are written once, in the single-tenant form.
- The first path segment decides the form: a tenant's name is the long form, anything else is a
  channel of the default tenant.
- The names `t`, `server` and `[0-9a-f]{10}` are **not** reserved: they protect no route and
  would refuse organisations Enterest accepts.
- New name rules are creation rules. No existing row stops being served.
- A host's short prefixes belong to one tenant for the life of the store.
- `kista admin` has one grammar on both flavours: the tenant is never a bare positional argument.
- The host's repository is named by an explicit setting only; the console and the CLI print the
  statements and say what is missing.

## Problem

Checked in the code at `2e10dfc`, and in DuckDB's source at tag `v2.0.1` (`8d78114`).

- **Most installations have one tenant, and every address carries it.** A bootstrap creates
  exactly one (`internal/config/bootstrap.go:20-23`); the Marketplace form has one "First tenant"
  step (`deploy/azure-marketplace/createUiDefinition.json:193-200`). Yet a user types
  `https://host/main/prod`, the console opens on a form that asks for the tenant's name
  (`web/console/src/screens/Landing.tsx:41-47`), and 111 usage lines of `kista admin` take
  `<tenant>` (`cmd/kista/admin.go:42-282`).
- **The serving path knows one shape** (`internal/serve/route.go:78-81`).
- **The serving layout is not a named interface.** `website/docs/compatibility.md:142-148` does
  not list the URL layout, which every client pins.
- **kista cannot be registered by host.** `/.well-known/duckdb-extension-repo.json` at the root
  is no route. On v2.0.1 that form needs no opt-in where httpfs is loaded or can be autoloaded:
  the default `allow_extension_repositories` is `hosts`, and a repository added by prefix needs
  `allowed` first (`src/common/settings.json:60-64`).
- **Nothing prints a channel's address or a DuckDB statement** (no `WITH PREFIX` in `cmd`,
  `internal` or `web/console/src`).
- **kista is tested on v2.0.0** (`e2e/DUCKDB_PIN`).

## Design

### The two settings

```yaml
serve:
  multi_tenant: true          # file-only; absent: single-tenant
  default_tenant: main        # file-only; the default is main
  host_repository: prod       # file-only; absent: no host's repository
```

| `multi_tenant` | `default_tenant` | The server |
| --- | --- | --- |
| absent or `false` | absent | single-tenant; its tenant is `main` |
| absent or `false` | a name | single-tenant; its tenant is that name (a deployment whose one tenant is `acme`) |
| `true` | absent | multi-tenant, as today |
| `true` | a name | refused at start in `v0.2.0`. It is the spelling a later release gives to "more tenants, the short form kept" |

`T` below is a single-tenant server's tenant. **What `v0.2.0` does on a single-tenant server**
(the behaviour of this release, not the meaning of the keys):

- **A fresh store gets `T`.** When the store holds no tenant at all and the configuration has
  no `bootstrap` section that is `T`'s (below), `kista admin migrate` and the start of `kista
  serve` create `T` with the defaults of `tenant create`, as the event `tenant.create` by the
  bootstrap's actor, marked where it is made. *(coordinator, review)*: if that fails, the start
  is refused and the orchestrator starts it again; a store that holds tenant rows but none of
  `T` (deleting or deleted tenants alone) is not fresh, and its start is refused, naming `kista
  admin tenant create T`, unless the bootstrap section is `T`'s and makes it (when `T` itself is a
  tombstone, the refusal below: a deleted tenant's name is never made again).
- **A bootstrap's tenant is `T`.** `bootstrap.tenant.name` may be left out; given, it must be
  `T`, or the configuration is refused. *(Spec 0053, the plan of phase 5c; the owner, 2026-12-10)*:
  a section without a tenant is `T`'s when it names `channels`, `issuer`, `grants` or
  `publisher_keys`, and otherwise the server's (`versions`, `upstreams`, `credentials` alone); on a
  multi-tenant server a section without a tenant is the server's, and one naming any of those is
  refused.
- **One tenant.** `POST /api/v1/tenants` and `tenant create` refuse any other name and name the
  setting. `tenant delete T` is refused while `T` is the default.
- **`kista serve` refuses to start**, naming the row and the settings, when:
  - another tenant is `active` or `suspended`. The message names it and both ways out:
    `serve.multi_tenant: true`, or `serve.default_tenant: <it>` if it is the only one. A tenant
    that is `deleting` or `deleted` does not block: the reaper runs in `kista serve`
    (`internal/app/serve.go:349-356`), so the way from two tenants to one needs no detour;
  - `T` is `deleting` or `deleted`;
  - another tenant's row carries the short-prefix mark (below).
- **`kista admin` always runs**: it is the tool that fixes a store a server refuses.
- The refusal of a second tenant lives in each process's configuration. A CLI run with another
  file can create one; the running servers do not see it, and the next start is refused with
  the message above.

**What an existing deployment sees after upgrading without a line.** With several tenants: the
new pods refuse to start and say `serve.multi_tenant: true`; the old pods keep serving. With one
tenant `acme`: the same, and the message says `serve.default_tenant: acme`. Enterest and our
benches write their line in the same change that moves the image to this release
*(coordinator, review)*: the older loader refuses an unknown key, so a rollback to an older image
needs the line removed.

**The short-prefix mark.** `T`'s row is marked where `T` is made on a single-tenant server, or at
the first single-tenant start that finds it unmarked *(coordinator, review)*: one nullable column
on `tenants`, on three dialects, an expand-only migration. A server never
starts single-tenant with another marked row. So `https://host/prod` names a channel of one
tenant for good, as spec 0019 keeps a deleted tenant's name.

### Two forms of a channel's prefix

```text
https://<host>/<tenant>/<channel>      the long form: every server
https://<host>/<channel>               the short form: a single-tenant server, T's channels
```

Everything DuckDB or a mirror requests is `<prefix>/<rest>`.

**The rule**, as the compatibility page states it:

> On a single-tenant server, a first segment that is a tenant's name is the long form. Any other
> first segment is a channel of the default tenant.

A tenant's name is any tenant row's, a deleted tenant's included. In `v0.2.0` those are `T` and
the tombstones the store already holds. A multi-tenant server has the long form only.

`parseRoute` works in two steps.

1. **The prefix**, from the first segment and the set of tenants' names, which the server reads
   at start (on a single-tenant server it cannot change while the server runs).
2. **The rest**, matched against one route table. The table never learns which form the prefix
   had. A route added under a prefix exists in both forms by construction: spec 0050's
   `-/index.info.json`, `-/index/<name>.info.json`, `-/artifacts/<name>/<sha256>` and
   `<name>.info.json` need nothing for the short form.

Telling the forms apart by segment count and the place of `-` is rejected: equal counts exist
(4, 5 and 6), `-` alone is a valid extension version (`internal/release/grammar.go:17`), and it
would need a new proof for every route.

| Request on a single-tenant server (`T` is `main`) | Read as |
| --- | --- |
| `/prod/<rest>` | channel `prod` of `main` |
| `/main/prod/<rest>` | the same channel, the same bytes, the same `ETag` |
| `/acme/<rest>`, `acme` a deleted tenant | the long form of a tenant that is gone: `404` |
| `/other/prod/<rest>`, `other` no tenant | channel `other`, rest `prod/…`: no route, `404` |
| `/.well-known/duckdb-extension-repo.json` | the host's file |

**No path is ever ambiguous.** A channel of `T` that is named as a tenant (itself or a
tombstone) is reachable by its long address alone. Such a channel is made only where the rule
under "Names" does not hold: in a store made before it, or by a process whose configuration is
multi-tenant *(coordinator, review)*. The server logs each such channel at start and does not refuse.

### Names

**One rule, where rows are made.** On a single-tenant server a channel is never created with
the name of a tenant row, tombstones included. *(coordinator, review)*: on every server a tenant
is never created with the name of a channel of the tenant that holds the short-prefix mark: a
name such a channel holds is lost to tenants for good, so a server that turns multi-tenant and
back keeps `https://host/<channel>` that tenant's. A bootstrap checks its channels and its tenant
against the rules before it applies anything, not at every start.

**The reserved first segments, reviewed once for the major.** A reservation can be lifted
later and never added.

| Word | Why |
| --- | --- |
| `api`, `ui`, `healthz`, `readyz` | routes today |
| `admin`, `metrics`, `static` | reserved today, unused |
| `livez` | the third probe name |
| `v2` | the root a container registry's clients hard-code, for a later package type |
| `auth`, `oauth`, `login` | an identity flow a browser or a client expects at the root |
| `assets` | a web bundle's root |

- The six new words are **creation rules**: a second function used by `CreateTenant`,
  `CreateChannel` and the bootstrap. `store.ValidName` validates both segments of every request
  (`internal/serve/route.go:78`) and also upstream names, feed names and a bundle's tenant; it
  gains nothing, so no existing row is unserved and no existing bundle stops validating.
- **Any other later top-level route lives under `/-/…`**. `-` and `.well-known` are no names.
- Not reserved, and why: `t`, `server` (console words under `/ui/`, colliding with nothing);
  `[0-9a-f]{10}` (the first segment is never a DuckDB version); an extension's name (the first
  segment is never one); `default`.
- `T` passes the creation rules, or the configuration is refused.

### What stays long

- **The management API**: `/api/v1/tenants/{t}/…`. A publisher's signed request binds the exact
  path (`internal/api/signed.go:53-57`).
- **A token's canonical audience**: `<public_url>/<tenant>` (`internal/auth/cache.go:49-75`).
- **A statement's issuer**: `<public_url>/api/v1/tenants/<t>`
  (`internal/attachment/feed.go:29-32`), inside signed payloads and spec 0050's root.
- **The console's paths**: `/ui/t/<tenant>/…`, `/ui/server/tenants/<tenant>/…`, and the
  redirect URI registered at the identity provider.
- **Events and actor ids.**

So whoever configures an identity provider or reads an event sees `main`.

### One prefix builder, and two strings

One function prints a channel's prefix (short for `T`, long otherwise; lowercase host, no
default port, no trailing slash) and one parses it back. The parser is exact: after the base,
one name (short, single-tenant only) or `<tenant>/<name>`; never a prefix match, so a short
base does not match the whole host, and on a multi-tenant server a short string is not the
server's own.

The two forms are two strings wherever prefixes are compared. kista treats them as one channel
only where it parses its own address. Everywhere else **the form a client was given is the form
it keeps**, and the long form never stops being answered.

| Where | What happens | What makes it safe |
| --- | --- | --- |
| A DuckDB secret's scope | `'https://host/main/'` does not match `https://host/prod/…`: no token is sent | The console and the docs print the scope for the prefix shown. The docs also name `'https://host/'`: on a single-tenant server the whole host is one tenant's, and that scope survives either form and a registration by host |
| A private install without a token | `401` | loud |
| A licence fetch without a token | `401` (`internal/serve/handler.go:255`, `licenses.go:144-150`), which the SDK does not read as "no licence": it asks again and keeps the stored one (`specs/0012-licensing/spec.md:575-578`) | An end-to-end case shows what `<ext>_license()` says then |
| Spec 0049's credential | Its prefix never changes; `Covers` compares on a segment boundary (`internal/upstream/upspec`). A credential for `https://up/main` does not cover `https://up/prod` | Existing upstream rows keep their long prefix and their credential. A new row takes the prefix the source prints; one credential for all channels of a single-tenant source is scoped to the host, and a token is only ever sent under the upstream's own prefix |
| Two upstream rows for one channel, one per form | kista cannot know a foreign host's two strings are one channel: two rows, the bodies stored once | The docs say it; the paste block prints one form |
| A bundle plan's sources, `-private <prefix>` | Compared as written (`internal/upstream/export.go:237-244`); a mismatch fails closed | unchanged |
| `ownPrefix` (`export.go:525-533`) | Uses the parser: both forms of an own channel are the server's own | the parser's refusals are tested |
| A token's audience | `https://host/main`, on both flavours | printed beside the prefix |

### Printing the statements

`GET /api/v1/console` (public; the landing reads it, `Landing.tsx:21`) gains `default_tenant`
and `host_repository`, each present when set.

`kista admin channel show` (the command spec 0050's paste block needs; whichever lands first
adds it) and one card on the channel's page print, from the builder:

```sql
-- when this channel is the host's repository
CREATE EXTENSION REPOSITORY kista.example.com;
INSTALL x FROM kista.example.com;  LOAD x FROM kista.example.com;

-- always
SET allow_extension_repositories = 'allowed';
CREATE EXTENSION REPOSITORY prod WITH PREFIX 'https://kista.example.com/prod';

-- for a private extension
CREATE SECRET (TYPE http, BEARER_TOKEN '…', SCOPE 'https://kista.example.com/prod/');
-- the token's audience: https://kista.example.com/main
```

When the first block is absent the card says why in one line: no `serve.host_repository`; it
names another channel; or `serve.public_url` is not a host DuckDB can name. Beside it, always:
by host needs httpfs; a private CA needs `SET GLOBAL ca_cert_file`.

### The console

On a single-tenant server:

- **The landing offers only scopes that can sign in.** It reads `/api/v1/tenants/<T>/console`
  (anonymous, exists: `internal/api/api.go:662`) beside `/api/v1/console`. One scope with an
  issuer: it goes there at once. Both: two buttons, "Repository" and "Server administration".
  None: it says no sign-in is configured. There is no form for a tenant's name. A tenant's
  console signs in at the tenant's issuers only (`ScopeRoot.tsx:41-44`), and a one-directory
  install has server issuers only, so this is the usual case.
- **The server's scope opens on the repository**: its index is `/ui/server/tenants/<T>/`, the
  tenant's area the server scope already renders (`Server.tsx:172-227`), with the server's own
  entries beside it. No "Tenants" list, no "New tenant" (`Server.tsx:57`, `:115`, `:144`), no
  delete for `T`.
- **The browser's paths do not change** (`/ui/t/main/…`, `/ui/server/tenants/main/…`).
- **Strings that change**, and no others:

  | Place | Today | Single-tenant |
  | --- | --- | --- |
  | `Landing.tsx:42-44` | "Tenant administration", the name's input | the buttons above |
  | `ScopeRoot.tsx:80` (the sign-in card and every page's sidebar) | "Tenant main" | "Repository" |
  | `ScopeRoot.tsx:148` | "Another tenant" | "Server administration", or nothing |
  | `Shell.tsx:84` | "Server or another tenant" | the other scope's name, or hidden |
  | `ScopeRoot.tsx:46`, `Tenant.tsx:14`, `mfe.tsx:164,168,223` | "No such tenant." | "This repository is not set up yet." |
  | `Server.tsx:191` | "Tenant main" | "Repository" |

- **No sweep of the word elsewhere** (grant vocabulary, "Tenant default" in retention, the
  empty states): the tenant exists under that word in the API and events. A follow-up.
- **The mount contract of spec 0047 does not change.** No `tenant` option still means the
  server's scope (`mfe.tsx:31-32`). A host passes `tenant: 'main'`, read from `/api/v1/console`.

### `kista admin`: one grammar

The tenant is never a bare positional argument. It comes from `kista admin -tenant <name>`,
written before the command; else from the single-tenant server's `T`. A multi-tenant server has
no default: a command that needs a tenant and has none fails with "name the tenant: `kista
admin -tenant <name>`".

| Commands | Arguments | The tenant |
| --- | --- | --- |
| `migrate`, `check`, `backup`, `bootstrap`, `version …`, `key check`, `license verify`, `credential …`, `upstream …`, `bundle plan/import/export/list/show/reset`, `attachment … <source> …`, `catalogue meta/take-back/take-backs/lift/purge`, `license … -server`, `blob …` | as today (spec 0053: the server's) | none |
| `tenant …`, `tenant audience …` | as today: the tenant's name is the command's object | its argument; `-tenant` is refused |
| `issuer`, `grant`, `extension-group`, `catalogue list/sources/show/add`, `license` (but `verify` and `-server`), `block`, `documents list/set/clear` | today's without the leading `<tenant>`: `issuer remove <name>`, `license keys [<name>]`, `documents list`, `documents set <source> <extension>` | in effect |
| `channel list`, `channel order [<channel>… \| -clear]` | no tenant argument | in effect |
| `channel create/versions/source/follow/unfollow/hold/retention/retention-plan/pin/unpin/retire-line`, `key add/list/activate/retire/events/resign`, `release …`, `wellknown` | `<channel>` | in effect |
| `retention run [<channel>] [-apply]` | a channel, or none | in effect: that tenant's channels. None in effect and no channel: every tenant, as today. None in effect and a channel: refused |
| `events list [-server] …` | no tenant argument | in effect: the tenant's. `-server`: the server's, and refused together with an explicit `-tenant`. Neither on a multi-tenant server: refused, as today |

- `<tenant>/<channel>` is accepted wherever `<channel>` is: it carries its tenant, which must
  agree with the one in effect when there is one.
- `-tenant` other than `T` on a single-tenant server is refused.
- **A line written for one flavour fails clearly on the other.** A single-tenant line on a
  multi-tenant server has no tenant and is refused before it reads its arguments; it cannot
  reach a tenant named like its channel. A line with `-tenant acme` on a single-tenant server is
  refused unless `T` is `acme`, and then means the same.
- **Mechanism**: one table, each command to the place of its tenant argument. The tenant is
  put there before the command runs; the 148 argument checks are not edited. One usage text;
  `kista admin help` needs no configuration.
- Today's lines with a positional tenant stop working. Nothing is released; the docs, the notes,
  the chart's job example and the four live scripts move in the same pull request.
- No environment variable: the loader refuses unknown `KISTA_` variables
  (`internal/config/config.go:1-2`).

**The docs' convention.** Every page is written once, in the single-tenant form: `ka channel
create prod`, `https://kista.example.com/prod`. One box on the commands page tells a
multi-tenant reader the whole difference: `alias ka='kista admin -config … -tenant acme'`, and
the long address. API examples keep `/api/v1/tenants/main/…`. Pages about several tenants
(`air-gapped.md`) write `-tenant` out.

### The host's repository

```text
GET https://<host>/.well-known/duckdb-extension-repo.json
{"version":1,"repository_url":"https://<host>/prod"}
```

- **`serve.host_repository`** names one channel: `<channel>` on a single-tenant server,
  `<tenant>/<channel>` on a multi-tenant one. There is no default: the server cannot know which
  channel, and a guess that moved when a channel was added would break registrations. The
  install surfaces that create a first channel write the line with it; the card says when it is
  missing.
- **`repository_url` is what the builder prints for the channel**: the short form on a
  single-tenant server. It is built from `serve.public_url`, never from the request.
- **The configuration is refused** when `host_repository` is set and `serve.public_url` is not
  `https`, has a port, or its host fails DuckDB's rule, which kista copies with DuckDB's own test
  table (`extension_repository_manager.cpp:402-447`): two or more labels separated by single
  dots; each label one or more words of ASCII letters and digits joined by single dashes (no
  `_`, no leading or trailing `-`, no `--` but a leading `xn--`); the last label letters only;
  not `localhost` and not ending in `.localhost`; compared in lower case.
- **`404`** when the setting is absent, as today; and, with one log line, when the channel does
  not exist yet, is a passthrough channel, has no keys, or its tenant is not active.
- **A private channel** can be the host's repository: the file and the keys are public, an
  install needs a secret.
- **Headers**: a channel's `.well-known`'s (`internal/serve/handler.go:371-374`). `https` only.
  Never a redirect. It is one `GET`, never cached by DuckDB.
- **Repointing it.** A client never reads the host again. After the operator names another
  channel, a client sees it at `CREATE OR REPLACE`, then needs `FORCE INSTALL` or a bare `UPDATE
  EXTENSIONS`; until then the SDK fetches the licence from the old prefix. The docs say so.
- **A channel's own `.well-known` gains `"version": 1`** beside `signature_keys`: DuckDB's
  format for the file (`extension_repository_manager.hpp:42-45`). DuckDB does not check it at a
  prefix, and kista's four readers take `signature_keys` only.

**What a user needs for the by-host statement**, in the docs beside it:

- httpfs loaded or autoloadable. A client that takes httpfs from the kista itself (every
  air-gapped install) first registers by prefix with `SET allow_extension_repositories =
  'allowed'` and `USING PUBLIC KEY`, as today; by host saves that client nothing.
- A name DuckDB accepts, on port 443. A kista on another port, an IP, `localhost`,
  `*.localhost` or a single-label name keeps `WITH PREFIX`.
- A certificate the client trusts. With a private CA: `SET GLOBAL ca_cert_file` first.
- Under `hosts_only` a client can use a kista only by host, so only that one channel.
- An Enterest tenant cannot be registered by host: one host has one file.
- **A company's main domain** (`CREATE EXTENSION REPOSITORY example.com`) is a static two-line
  file on that domain's web server, pointing at the kista. Docs only.

### DuckDB v2.0.1: what the source says

Read at tag `v2.0.1`, compared with `v2.0.0`; a reviewer fetched it again and ran an experiment
on the v2.0.0 build. `manager.cpp` is `src/main/extension/extension_repository_manager.cpp`.
`CREATE EXTENSION REPOSITORY <host>` itself has not been run by anyone, DuckDB's own suite
included (`test/sql/extensions/extension_repository_from_host.test:5-8`).

| Behaviour | Source at `v2.0.1` |
| --- | --- |
| Without a prefix the name is the host; DuckDB reads `https://<name>/.well-known/duckdb-extension-repo.json` | `manager.cpp:554-576`, `:726` |
| The host's rule, as under "The host's repository". Unquoted, `xn--…` is cut at the SQL comment: a punycode host is quoted | `manager.cpp:402-447` |
| It needs httpfs loaded or autoloadable, before any request; otherwise `Missing Extension Error` | `manager.cpp:140-159`, `:463` |
| `version` is the unsigned integer 1; `repository_url` a non-empty string; nothing else is read | `manager.cpp:531-552`, `:597-603` |
| `repository_url` must be `https`; another host and a path are allowed; a trailing `/` is trimmed | `manager.cpp:604-611` |
| At most 64 KiB | `manager.cpp:29`, `:485-510` |
| Redirects are followed for this file and the keys; an install follows none | `http_util.hpp:53`; `extension_install_dynamic.cpp:234` |
| The certificate is always verified. A secret with `VERIFY_SSL false` for the URL refuses the statement; a setting that switches verification off is overruled | `manager.cpp:470-478`; httpfs `httpfs.cpp:194` |
| The keys come from `<repository_url>/.well-known/…`, read the same way; `USING PUBLIC KEY` cannot be written with a host (a syntax error, before the manager is reached) | `manager.cpp:733-741`, `:763-770`; observed |
| Both reads use the statement's context: `ca_cert_file`, `http_proxy` and the http secret matching each URL apply. The default client is curl | `manager.cpp:463-466`; `http_util.cpp:570-608`; httpfs `httpfs.cpp:93-107`, `:185-197`, `httpfs_curl_client.cpp:238-284` |
| **A prefix's keys (`WITH PREFIX`) are read through the database's file system: the http secret and GLOBAL settings apply; session settings do not** | `manager.cpp:162-173`; the reviewer's experiment |
| Stored: `<name>.duckdb_extension.repo.json` with `version`, `name`, `url`, `host`, `public_keys`; installs land in `…/repositories/<host>/` | `manager.cpp:789-802`; `extension_install_dynamic.cpp:438` |
| The host is never read again; `IF NOT EXISTS` returns what is stored without a request; `OR REPLACE` resolves again and keeps the old on failure | `manager.cpp:743-757`, `:777` |
| `allow_extension_repositories`: `hosts` (default), `allowed`, `hosts_only`, `forbidden`; it only tightens. By host needs no opt-in; by prefix needs `allowed`; installing from an existing repository needs none | `settings.json:60-68`; `extension_repository_manager.cpp:235-252` (the values), `:307-339` (`CheckCanCreate`), `:271-292` (`TrustsExistingRepositories`); `custom_settings.cpp:195-226`; `extension_install_dynamic.cpp:428-437` |
| An install records `repository_url` = the repository's stored `url` | `extension_install_dynamic.cpp:192-194`, `:335-337`; `manager.cpp:690`, `:765` |
| `duckdb_extension_repositories()` gains `host`; the statement returns name, url and fingerprints | `duckdb_extension_repositories.cpp:35`, `:84`; `physical_load.cpp:48-55` |
| A bare `UPDATE EXTENSIONS` reaches installs from a user's repository; `UPDATE EXTENSIONS (name)` does not. It goes to the repository's stored URL, found by name, and installs the flat path: **an install made with `VERSION` is replaced by the channel's current build**. Observed on v2.0.1: from an `https` prefix DuckDB records no ETag, so every extension is downloaded again at each run and then reported as not updated; and any failed download (a repository that cannot be reached, a refused or missing token, a missing file) fails the whole statement with no row. The result's `repository` column is the repository's name | `extension_helper.cpp:307-342`, `:361-398` |
| A scope of scheme and authority alone matches at the authority's end | `src/main/secret/secret.cpp:27-39` |

Consequences:

- **The licence fetch works after a registration by host.** The SDK asks
  `<install_info->repository_url>/-/licenses/<name>` with the http secret matching that URL
  (`specs/0012-licensing/spec.md:559-565`; `sdk.cpp:278-303` at `e2e/CI_TOOLS_PIN`). The
  recorded value is the channel's prefix as kista wrote it in the host's file. Confirmed by two
  readings of the source, in both forms; proven by an end-to-end case.
- **The secret's scope must be the prefix `duckdb_extension_repositories()` shows.** A client
  of a deployment that was multi-tenant holds a long-scoped secret; after it registers by host
  its URLs are short and the secret does not match (the table under "two strings").
- **`UPDATE EXTENSIONS` now touches a kista's installs.** A node that pins a version must not
  run it bare; it also downloads every extension again and fails as a whole when one download
  fails. The docs say so and advise updating by reinstalling, and end-to-end cases hold what
  happens.

**Rows of spec 0001's table that change**: the keys (the host form, `version`); the
user-repository row (`hosts`, no `allowed` for an existing repository); the scope row; the
`.well-known` row, which was wrong for a prefix too (it held only for a session `SET`; the docs
can offer `SET GLOBAL ca_cert_file` to a private-CA kista); the `UPDATE EXTENSIONS` row, the
layout bullet "`UPDATE EXTENSIONS` goes back to it" and consequences 2 and 3. Every line number
moves. httpfs's HTTP path is identical between `77392a7` and `f71cfdb` (the reviewer's diff).

### Moving the pin

`e2e/DUCKDB_PIN` moves to `v2.0.1` (`8d78114e90a53823803660bf821f6073ac87da8c`), httpfs
`f71cfdb4bff85b9e15b1f3b842d9aa395aff0167`.

- `hugr-lab/extension-ci-tools` moves first; then `e2e/DUCKDB_PIN` and `e2e/CI_TOOLS_PIN` in one
  commit (`e2e/sdk_test.go:364` compares them; the cache key hashes both,
  `.github/workflows/e2e.yml:55`). One cold build per OS.
- The extension template: its `duckdb` submodule and `README.md:47`.
- `make reserved` in the same pull request (a CI check). `sirius` is a new core name
  (`.github/config/extensions/sirius.cmake`). Aliases and signing keys did not change.
- Docs that name the pin or the old setting value: `website/docs/development.md:345-350`,
  `:416`; `getting-started.md:255-273`; `duckdb.md:17`, `:96-100`, `:152`, `:311`; `CLAUDE.md`.
  `undecided` is not accepted at v2.0.1 and `hosts` is not at v2.0.0: "since v2.0.1" gives both.
- Spec 0001's table, row by row.
- Unchanged between the tags, checked by the reviewer: the C API versions, the footer and the
  signature, the URL templates, gzip handling, core-typed URLs. Not checked: release note
  #29057 ("export only the entrypoint from C API loadable extensions") against the dev kit.

One pin. Clients on v2.0.0 keep working: the paths, the signature and the file under a prefix
are the same.

### Mirroring a repository that is registered by host

An upstream is added by its prefix, as today; kista does not resolve a host.

```bash
curl https://aws.amazon.com/.well-known/duckdb-extension-repo.json
# {"version": 1, "repository_url": "https://downloads.aws.com/duckdb-extensions"}
```

The prefix is `repository_url`; the keys are pinned from the prefix's own `.well-known`. Such a
repository has no index and answers `403` for a missing object: binaries only
(`specs/0050-info-file/spec.md:291`).

### Switching later

| From | To | What it costs |
| --- | --- | --- |
| multi-tenant, one tenant `acme` | single-tenant | Replace `multi_tenant: true` with `default_tenant: acme`. Addresses: nothing breaks; the long form stays, the short one starts, kista prints the short one. Hand it out after every replica has restarted. Admin lines keep working with or without `-tenant acme`. A channel named `acme` or as a deleted tenant keeps its long address only |
| multi-tenant, several tenants | single-tenant | Suspend and delete the others; the server starts once they are `deleting` |
| single-tenant | multi-tenant | Set `multi_tenant: true`, drop `default_tenant`. **The short form stops.** Clients that pinned it register again and reinstall; a secret scoped to a short prefix is made again (one scoped to the host survives). `host_repository` becomes `main/prod`, the host's file names the long prefix, and every client registered by host answers `404` until `CREATE OR REPLACE`. Downstream upstream rows and their credentials are made again. Every admin line needs `-tenant` |
| single-tenant | a second tenant, the short form kept | Not in `v0.2.0`. Until a later release: the row above, or a second kista. An operator who expects several tenants starts multi-tenant |
| single-tenant `main` | single-tenant under another name | Never. Tenants are not renamed, and the mark keeps a host's short prefixes with their first tenant |
| single-tenant | single-tenant, `T` deleted | Refused while `T` is the default |

### Delivery

Seven pull requests, each with its reviews, tests and pages.

| PR | Content | Code | Tests |
| --- | --- | --- | --- |
| 0 | **No behaviour change.** `parseRoute` as a prefix and a route table; the prefix builder and its parser; `ownPrefix` on it | 120 | 200 |
| 1 | The pin at v2.0.1 with everything under "Moving the pin", and **the by-host harness as a spike**: the proxy, the two processes, a by-host registration against a file the harness serves | 60, and generated files | 300 |
| 2 | The two settings and the default; the start refusals; the mark's migration; `T` on a fresh store; the name rule and the reserved words as creation rules; one tenant; the short form; `/api/v1/console`; the compatibility page | 330 | 550 |
| 3 | `kista admin`: one grammar; `NOTES.txt`, the chart's job example, `deploy/helm/kind/run.sh` and the three `recipe-live.sh` (86 lines) | 180 | 250, and about 300 call sites edited |
| 4 | The console | 160 | 180 |
| 5 | `serve.host_repository`, the route, `version`; `channel show` and the card; the end-to-end cases of both parts | 150 | 120, and 450 end to end |
| 6 | The docs in the single-tenant form (about 340 occurrences in 25 pages), the box for multi-tenant, the by-host and mirroring pages; the recipes (a `host_repository` variable for AWS and GCP, no hand-made tenant); the Marketplace form without its tenant-name field (the template keeps `main`) | 800 of docs and templates | the recipes' tests |

About 1,000 lines of code, 2,000 of tests, 800 of docs, scripts and templates.

- **PR 0 first**: it unblocks spec 0050's phase 2 (its routes go into the table) and the paste
  block (spec 0049's PR 3) at once.
- **PR 1 next**, before the feature: the release waits on what it spikes.
- PR 4 after spec 0047's code if both are open (`Shell.tsx`, `ScopeRoot.tsx`).
- PR 5 needs 1 and 2. PR 6 needs 3 and 5.
- *(Spec 0053, the plan of phase 5c; the owner, 2026-12-10)*: one pass with 0053's phase 5c. PR 2
  lands before 0053's bootstrap pull requests (5c-5, 5c-6), and declares `serve.multi_tenant:
  true` in the CI configurations that use several tenants or the long form: the kind job,
  `web/console/e2e/run.sh`, the air-gapped page and Terraform's `examples/trial.tfvars`; the Bicep
  template (and so `deploy/azure/managed-app-live.sh` and a Marketplace install) sets
  `serve.default_tenant` to its section's tenant instead, so the single-tenant rule takes the name
  the section gives until PR 6 drops the form's tenant-name field *(drafting)*. PR 3 carries 0053's
  scripts (the chart's notes and a bootstrap case, the kind job through a bootstrap, the live
  recipes following the tenant's own source); PR 6 its templates (Bicep's and Terraform's bootstrap) and the removal of spec 0053's
  history from every docs page but `upgrading.md`.
- **Enterest**: `serve.multi_tenant: true` in its kista's configuration, in the same change that
  moves the image to this release *(coordinator, review)*.
  Nothing else: it manages through the API and builds long prefixes itself. Two things to check
  there, not changes: any bench script that calls `kista admin` with a positional tenant, and
  that its forms refuse the six new reserved words (kista refuses them as it refuses `api`).
- **The `v0.2.0` tag waits for**: the pin on v2.0.1; by host, install and load; a private
  channel with a secret; a licensed extension's licence after a registration by host; `UPDATE
  EXTENSIONS`; *(coordinator, review)* the short prefix end to end (`e2e/shortprefix_test.go`:
  register, install and load; a private extension with a secret scoped to the short prefix and to
  the host, and `401` with one scoped to the long prefix; a licence; `UPDATE EXTENSIONS`; the long
  form answering the same bytes).

### As built (PR 2)

*(drafting, 2026-12-10)* The choices the text left open, and the decisions of the pull request's
three reviews, each marked:

- **The settings** are `serve.multi_tenant` and `serve.default_tenant`, file-only; both set, or a
  default tenant that fails the creation rules, is refused at load. `config.Config.DefaultTenant()`
  is `T` (`""` on a multi-tenant server), and every service built from the configuration takes it:
  `tenants.Service.DefaultTenant` refuses another tenant's creation, `T`'s deletion and a channel
  named as a tenant with a `Refusal` (`409`, the CLI's exit `1`). *(drafting)*
- **The order of the refusals** *(coordinator, review)*: a tenant's creation meets one tenant
  (`409`) first, then the name's rules (`400`), then the short-prefix holder's channels (`409`); a
  channel's meets a tenant's name (`409`) before the name's rules (`400`).
- **The mark** is `tenants.short_prefix_at`, in migration `0076_short_prefix_mark` on three
  dialects: additive, `min_reader` kept at 75 (an older replica is multi-tenant and reads tenants by
  their columns), no precheck (not a migration of spec 0053 that changes meaning). *(drafting)*
  - *(coordinator, review)* It is written where `T` is made: `tenants.Service`, with `DefaultTenant`
    set, makes the tenant and marks it in one transaction under the lock `kista/short-prefix`
    (`store.ShortPrefixLock`), refused (`409`) when another row is marked; so `FreshTenant`, the
    bootstrap, the API and the CLI all mark it. `kista serve` also marks an existing `T` at its
    start (`Store.MarkShortPrefix`, the same lock): a store upgraded from a multi-tenant server;
    it logs one Info line when it writes the mark *(coordinator, post-PR review)*.
    Another row marked refuses it (`ErrShortPrefix`) with nothing written; a tenant whose deletion
    started is not marked. `tenant show` (`short prefixes`) and the tenant's API answer
    (`short_prefix_at`) print it.
  - *(coordinator, review)* On every server `Tx.CreateTenant` refuses a name that is a channel of the
    tenant holding the mark (one query, three dialects), and the bootstrap's plan refuses such a
    tenant, and one to make while another row is marked: `https://host/<channel>` stays that
    tenant's when a server turns multi-tenant and back.
  - *(coordinator, post-PR review)* A tenant and a channel of the holder made at once never both
    land: `CreateChannel` and `CreatePassthrough` take `store.ShortPrefixLock` first (the latter
    `[ShortPrefixLock, Shared(UpstreamLock(id))]`), before the tenant's row lock, as tenant creation
    takes it; tested on three engines. During a rolling upgrade an older replica makes tenants and
    channels without the lock and without these rules: the window closes when every replica runs
    this release.
- **A fresh store** is one holding no tenant row, a tombstone included (the text's "no tenant at
  all"). `app.FreshTenant` makes `T` there, as `system:bootstrap`, from `kista admin migrate` and
  the start of `kista serve`, unless the bootstrap section is `T`'s; another replica's make is no
  error. *(drafting)* *(coordinator, review)*: a make that fails refuses the start (the
  orchestrator starts it again); a store holding tenant rows but none of `T` (deleting or deleted
  tenants alone) refuses the start, naming `kista admin tenant create T`, unless the bootstrap section is
  `T`'s and makes it. The text's old reason for starting anyway (the default storage domain) went
  with spec 0053's one domain.
- **The start**: the refusals and `T` on a fresh store before the bootstrap; the mark and the
  layout after it (the bootstrap may make `T`). Each channel of `T` named as a tenant is logged.
  *(drafting)* The refusal offers `serve.default_tenant: <x>` only for the one live tenant while
  `T` is not live, only when `x` passes the creation rules, and only when no other row holds the
  short prefixes, in the holder's clause too *(coordinator, review)*.
- **The layout** (`internal/layout`): `Server.SingleTenant(T, names)`, the names every tenant row's
  read at start, and `T`'s always (a `T` made through the API while the server runs stays the long
  form). `Prefix` prints the short form for `T`'s channels but for one named as a tenant (long only),
  and nothing for a tenant it did not read; `ParsePrefix` takes both forms of `T`'s channels.
  `serve.Options.Layout` reads requests by it; `upstream.ExportOptions.Layout` reads a plan's own
  channel by it (`kista admin bundle export` reads the names from the store, and its usage names
  both forms). *(drafting)*
- **The creation rules**: `store.ValidNewName` (`ValidName` and the six words), in the store's
  `CreateTenant` and `CreateChannel`, so the API, the CLI and the bootstrap meet it alike (`400`).
  *(drafting)*
- **The bootstrap**: on a single-tenant server a section naming `channels`, an `issuer`, `grants` or
  any of the tenant's fields is `T`'s, its name filled in at load so the digest is the same written
  or left out; `publisher_keys` and `credentials` join the rule with 5c's sections. A section without
  them is the server's: its versions, recorded with no tenant, its events at the server with the
  subject `server` (`audit.SubjectForm`: `tenant:<name> or server`). A section of `upstreams` alone
  is refused by its channel check: until spec 0053's 5c-5 an upstream of the section is a channel's
  sugar. The plan refuses a channel to make whose name is one of the six words or, on a
  single-tenant server, a tenant's (the section's own tenant, made in the same run, included), and
  a tenant to make with one of the six words or the name of the holder's channel; an existing
  channel is not checked again. *(drafting)*
- **CI and templates**: `serve.multi_tenant: true` in the kind job's values, the console e2e's
  configuration and the air-gapped page (a `ci=config` yaml block `deploy/air-gapped/test.sh` appends
  to both sides' `kista.yaml`) *(drafting)*. The Terraform recipes' new variable `multi_tenant`
  (default `false`) is rendered only when true, so a deployment that leaves it out does not roll,
  and has no `default_tenant` companion; `examples/trial.tfvars` sets it, and each
  `tests/plan.tftest.hcl` holds both values *(coordinator, review)*. Bicep sets
  `serve.default_tenant` to its bootstrap's tenant (none without a bootstrap). The Marketplace form
  refuses a tenant or channel name kista reserves (a lookahead that consumes the value, the
  character rule kept beside it) and a channel named as the tenant *(coordinator, review)*; not
  tried in the portal's sandbox. The chart's `NOTES.txt` follows the flavour: on a single-tenant
  server its channel in `serve.default_tenant` (or `main`), served at `https://<host>/prod`; on a
  multi-tenant server `tenant create` and the long address *(coordinator, post-PR review)*. `make test` runs with `-timeout 25m`, as CI's store suite.
- **The live recipes** *(coordinator, review)*: the AWS recipe's EKS values and ECS tfvars and the
  GCP recipe's tfvars say `multi_tenant`; the Azure live recipe gets a `multiTenant` parameter in
  PR 6, and until then fails at its tenant (`POST tenants` of `acme`, `409`).
- **The upgrade path** *(coordinator, post-PR review)*: `TestServeTenantNamedChannel` holds a `T`
  made unmarked by a multi-tenant configuration, marked by the first single-tenant start.
- **End to end** *(coordinator, review)*: the DuckDB harness serves acme single-tenant
  (`kistaOpts.single`), and `e2e/shortprefix_test.go` registers, installs and loads over the short
  prefix, installs a private extension with a secret scoped to it and one scoped to the host, is
  answered `401` with a secret scoped to the long prefix, reads a licensed extension's licence, runs
  a bare `UPDATE EXTENSIONS` and compares the long form's bytes. The rest of the suite stays long.
- **Docs**: `configuration.md` ("The server's flavour", whose section a bootstrap is),
  `compatibility.md` (the serving URL layout and the flavour, the reserved first segments),
  `administration/tenants-and-channels.md` (the names, "One tenant or several", deleting the
  default), `administration/commands.md` (`migrate`, `tenant create|delete`, `channel create`,
  `kista serve`'s refusals), `administration/index.md` (the setup's tenant step),
  `administration/upgrading.md` (schema 76, the line in the same change as the image), `api.md`
  (`GET console`'s `default_tenant`, `POST tenants`, `DELETE tenants/{t}`, `POST …/channels`,
  `short_prefix_at`), `observability.md` (the bootstrap's subject, the fresh tenant's actor),
  `duckdb.md` (both prefixes, the host-wide scope's caveat), `development.md` (`ci=config`,
  `ci=site-config`), `getting-started.md` and `deployment/kubernetes.md` (their first runs in
  `main`), `deployment/air-gapped.md` (the line under `serve:`), `deployment/aws.md`, `gcp.md`
  (`multi_tenant`) and `azure.md` (the default tenant, the form's names). The other pages' examples
  keep `acme`, a multi-tenant server's, until PR 6. *(coordinator, review)*
- **Left for PR 3**: the chart's job example and `deploy/helm/kind/run.sh`'s commands (the values say
  `multi_tenant`); for PR 6, the Azure live recipe's `multiTenant`.

## Security

- **The short path serves nobody new.** Both forms become one parsed route before any decision.
  A test runs the access matrix through both and compares the answers byte by byte.
- **A short prefix never changes owner.** One tenant; no channel made with a tenant's name; a
  tombstone's name read as the long form; `T` not deletable while default; the mark.
- **No existing row is unserved** by a rule of this spec, and none stops a start by its name.
- **The host's file reveals a channel's name**, and on a multi-tenant server its tenant's. Both
  are public (spec 0001). Only the operator sets it, in the file.
- **Who serves the host's file decides what every by-host client trusts**: file-only, and on
  Enterest ours alone.
- **Cache poisoning.** The file comes from the configuration, never from `Host` or a forwarded
  header; `public, no-cache` with an `ETag`.
- **A reverse proxy.** Paths are matched as sent (`route.go:59-76`); `serve.public_url` has no
  path (`internal/config/serve.go:95-96`). The two forms reach no other tenant: there is none.
- **Redirects.** DuckDB follows them for the host's file; kista sends none.
- **A token on `.well-known`.** A matching secret's token is sent with the host's file and the
  keys, by host and by prefix alike. kista ignores it there and logs none.
- **The host-wide scope** sends a tenant's token to `/api/` and `/ui/` of the same server, which
  is the party it was issued for. Not on a host shared with something else.
- **Fail closed.** A host's repository that cannot serve keys is `404`; a configuration that
  cannot work is refused at start; a command without its tenant does nothing.

## Testing

- **The route table**: every route (spec 0050's as its phases add them), flat and versioned,
  through the long form, the short form and a multi-tenant server; one parsed route from both
  forms; a tombstone's name; an unknown first segment; the host's file; every top-level word.
- **Names**, in the store suite on three dialects: the creation rule in both directions with a
  tombstone; the six words refused at creation; **an existing row with such a name still
  served**, and still valid as an upstream's name and a bundle's tenant.
- **The settings**: the four combinations; each start refusal with its message; a `deleting`
  tenant not blocking; the mark; `T` created on a fresh store and not on any other; the
  bootstrap's tenant and its check; the second tenant and the deletion of `T` refused.
- **The builder and its parser**: both forms; the refusals (two segments under a short base,
  `api/v1/…`, a short string on a multi-tenant server); one channel in both forms in one plan.
- **The CLI**: the table over every command, on a single-tenant server, on a multi-tenant one
  with and without `-tenant`, and each line of one flavour run on the other.
- **The console**: the landing with tenant issuers, server issuers, both and none; the server
  scope's index; the strings; an end-to-end case that reaches the repository without typing a
  name on a server-issuers-only install.
- **The host's file**: bytes, headers, each `404`; the refused configurations against DuckDB's
  host table; `version` in a channel's file. The wire fixtures gain both files.
- **End to end, the short form** (one more server start; the suite is not run twice): register
  by the short prefix, install, load; a private extension; a licence; the long form answering
  the same bytes. The existing suite stays long, on a harness that says `multi_tenant`.
- **End to end, by host**, on v2.0.1:
  1. `CREATE EXTENSION REPOSITORY <host>` under the default `hosts`; the statement's result and
     `duckdb_extension_repositories()` show the host and the prefix kista prints;
  2. `INSTALL` and `LOAD … FROM <host>`;
  3. a private extension with a secret scoped to the prefix; and with a long-scoped secret: `401`;
  4. a licensed extension: the licence fetched at load; without a token, what `<ext>_license()`
     says;
  5. no `host_repository`: the statement fails and names `WITH PREFIX`;
  6. `CREATE OR REPLACE` after a rotation pins the new key;
  7. httpfs not loaded: `Missing Extension Error`;
  8. a bare `UPDATE EXTENSIONS`: downloaded again from an `https` prefix (no ETag at this pin;
     kista's own `304` is held by a Go client), a version-pinned install replaced, the whole
     statement failing when one download fails; `UPDATE EXTENSIONS (name)`: not installed.
- **The by-host harness.**
  - A CONNECT proxy in the test maps `repo.kista.test:443` to kista's listener; the certificate
    carries that name under the harness's CA (`e2e/auth_test.go:99`). DuckDB gets `SET GLOBAL
    http_proxy` and `SET GLOBAL ca_cert_file`: global, because the SDK's fetch opens its own
    connection. The proxy is set after the `http` bootstrap. The reviewer's experiment showed
    the tunnel, the CA and the Bearer token on the v2.0.0 build.
  - Two runner processes share one `extension_directory` and one temporary
    `extension_repository_directory` (the harness uses the caller's `~/.duckdb` today, where a
    second run of a plain `CREATE` would fail on the name). The first, with `allowed`, registers
    by prefix and installs httpfs. The second, with no setting, loads it from that repository
    and runs the by-host statements. The setting only tightens, so one process cannot do both.
  - No `*.localhost` name; the kind run is on `kista.localhost` and cannot run these cases.
  - **Not exercised**: DNS, and a listener on a real port 443. One by-host statement in a live
    cloud run covers both when the owner next allows a live run. It is not a condition of these
    pull requests.
- **CI minutes.** One DuckDB build. Two extra server starts.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0001 | "URL layout": both forms, the host's file; the DuckDB table at v2.0.1 and the rows named above; the bootstrap text on `allow_extension_repositories` |
| 0003 | the settings; the creation rules; the reserved words |
| 0006 | the route grammar is a prefix and a rest; top-level routes; `/-/` |
| 0012 | the SDK's source lines at v2.0.1; `repository_url` after a registration by host |
| 0013, 0025 | the chart's notes and job example; the default flavour |
| 0014 | an export parses both forms of its own prefix |
| 0015 | the landing, the server scope's index, the strings |
| 0019 | `T` is not deleted while default; the mark; a tombstone's name as a first segment |
| 0020 | a bootstrap's tenant is `T`; its check before applying; `T` on a fresh store; the recipes; the Marketplace form |
| 0047 | a note only: the contract is unchanged |
| 0049 | the paste block's prefix is the builder's; a credential for a single-tenant source |
| 0050 | its routes are under a prefix in either form; phase 2 adds to the table; `channel show` |

`website/docs/compatibility.md` gains:

| Interface | A later release may | Never, within the major |
| --- | --- | --- |
| Serving URL layout: `<host>/<tenant>/<channel>/…` on every server. On a single-tenant server a first segment that is a tenant's name is the long form, and any other first segment is a channel of the default tenant. The host's file | add a route under a prefix, in both forms at once; add a top-level route under `/-/` or at a reserved word; admit more tenants on a single-tenant server; lift a reservation | change what an answered path means; give a short prefix to another tenant; stop answering the long form; reserve a name that was valid |
| The flavour | give `multi_tenant: true` with `default_tenant` a meaning | change the default: a configuration that says nothing is single-tenant, and its tenant is `main` |

## Alternatives considered

- **Multi-tenant when nothing is said.** Six install surfaces would each need a hand edit to be
  what the owner called the default, and the default could never change after `v0.2.0`.
- **One setting, an empty `default_tenant` for multi-tenant.** A template that renders an empty
  value by accident would change the flavour, and the later "more tenants, the short form
  kept" would need a second key anyway.
- **Two images**; **a mode without tenants**: one configuration value; a second data model.
- **Removing the tenant from the API too.** Nine in ten of the routes, about 200 reads of the
  path's tenant, signed request paths, the issuer identity, the mount option, and the publish
  action and Enterest as clients: 1,200 to 2,000 lines carried for the major. Additive later.
- **Two CLI grammars**, positional on a multi-tenant server. A short line there could act on a
  tenant named like its channel (`retention run prod -apply`), and the docs would need two
  variants of every command.
- **Reserving `t`, `server`, ten hex digits; a rule for every server that a channel is not
  named as its tenant.** They protect no route; Enterest accepts such names today.
- **Refusing to start on a name conflict.** Reading a tenant's name as the long form leaves no
  conflict to refuse.
- **A default host's repository** (the only channel, the first one). It would move.
- **The host as the repository** (`repository_url` the host itself): the versioned path would
  start with an extension's name at the root.
- **The short form only on a single-tenant server**: it breaks a deployment that turns it on.
- **kista resolving a host when an upstream is added**; **v2.0.0 as a second pin**; **the kind
  run for the by-host cases** (`*.localhost` is refused).

## Open questions for the owner

None.

## Before the tag

- The Azure Marketplace form offers DuckDB v2.0.1 with its core names (`sirius` is new); today
  it offers v2.0.0 only, and a fresh deployment answers `404` to a v2.0.1 client.
- `hugr-lab/extension-template` builds against DuckDB v2.0.1 (its submodule and README), and
  `development.md` says so. `hugr-lab/extension-ci-tools` moved with PR 1.
- A server learns a DuckDB version's core names when the version is registered: the docs'
  examples register v2.0.1 with v2.0.1's list.

## Follow-ups

- A single-tenant server that admits more tenants and keeps the short form: `multi_tenant: true`
  with `default_tenant`; the first segment looked up as it changes (the name rule's second half,
  no tenant named as the holder's channel, is in force from PR 2).
- The console's and the Marketplace form's remaining "tenant" words, the audience's
  explanation included.
- One by-host statement in a live cloud run.
- Short management routes, if ever wanted: additive.
- A custom domain per tenant (spec 0001's follow-up) could give each tenant a host's repository.
