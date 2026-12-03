# Spec 0051: A single-tenant server and registration by host

- **Status**: draft (2026-12-03; the owner's decisions of 2026-12-03)
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

kista is offered in two flavours from one image. A **multi-tenant** server is today's: a
channel's address is `https://<host>/<tenant>/<channel>`. A **single-tenant** server has one
tenant, named by one file-only setting, and that tenant leaves the address:
`https://<host>/<channel>`. The console stops asking which tenant, and `kista admin` stops
taking it. The short address is an **alias**: the tenant still exists under its name in the
management API, in events, in a token's audience and in a statement's issuer. A single-tenant
server answers both addresses and prints the short one.

Second, a server can name one channel as **the host's repository**. DuckDB v2.0.1 registers a
repository by its host, `CREATE EXTENSION REPOSITORY repo.example.com;`, with no prefix, no key
and no opt-in setting. kista answers the file DuckDB reads for that.

Both parts are required in `v0.2.0`, the first release with a compatibility promise (spec 0046).
The release waits for the second part to be proven on DuckDB v2.0.1 by the end-to-end suite.

### Decisions (2026-12-03)

The owner's:

- Two flavours: multi-tenant (Enterest) and one default tenant, with the tenant out of the path
  and out of the console.
- One image, one setting chosen at install.
- Both parts in `v0.2.0`: the short path, the console, `kista admin`; and registration by host.
  The management API keeps `/api/v1/tenants/{t}`.
- AWS's repository is an example of a repository to mirror. It gets no rules of its own.

Proposed here:

- The short form is an alias for a named tenant, not a mode without tenants.
- **The first path segment decides the form**, and one name rule makes that total: a channel is
  never named as its tenant.
- A single-tenant server has one tenant. A second one is refused while the setting is set.
- The CLI's tenant comes from a flag, else from the setting; never from an environment variable.

## Problem

Checked in the code at `2e10dfc`, and in DuckDB's source at tag `v2.0.1` (`8d78114`).

- **Most installations have one tenant, and every address carries it.** A bootstrap creates
  exactly one (`internal/config/bootstrap.go:20-23`). The Azure Marketplace form has one "First
  tenant" step with the default `main` (`deploy/azure-marketplace/createUiDefinition.json:193-200`).
  Yet a user types `https://host/main/prod`, the console opens on a form that asks for the
  tenant's name (`web/console/src/screens/Landing.tsx:41-47`), and 111 usage lines of `kista
  admin` take `<tenant>` (`cmd/kista/admin.go`).
- **The serving path knows one shape.** `parseRoute` reads segment 0 as the tenant and segment 1
  as the channel and needs four segments (`internal/serve/route.go:78-81`).
- **The serving layout is not a named interface.** `website/docs/compatibility.md:140-148` lists
  wire formats, the API, the config file, the schema and the mount contract. The URL layout,
  which every client pins, is not there.
- **DuckDB v2.0.1 can register a repository by host; kista cannot be registered so.** The path
  `/.well-known/duckdb-extension-repo.json` at the host's root is two segments: no route, `404`.
  A channel's file holds `signature_keys` only (`internal/keys/keys.go:369-381`).
- **By host is the only form that needs no opt-in on v2.0.1.** Its default
  `allow_extension_repositories` is `hosts`: a repository named by its host can be added, one
  added by prefix needs `allowed` first (`src/common/settings.json:60-64`,
  `extension_repository_manager.cpp:307-314`). A user of a kista types two statements more than a
  user of a repository that serves the host's file.
- **kista is tested on v2.0.0** (`e2e/DUCKDB_PIN`). Nothing above can be proven on it.

## Design

### The setting and the two flavours

```yaml
serve:
  default_tenant: main        # file-only; absent: a multi-tenant server, as today
  host_repository: prod       # file-only; absent: no host's repository
```

- **Absent, nothing changes.** An existing deployment and Enterest see the same routes, console
  and CLI as before. This is what the compatibility table asks of a new key.
- **Set, the server is single-tenant.** The tenant it names is the default tenant, `T` below.
  - `T` follows the name rule (`store.ValidName`). With a `bootstrap` section its tenant must be
    `T`, or the configuration is refused.
  - No second tenant: `POST /api/v1/tenants` and `kista admin tenant create` refuse any name but
    `T`, and say which setting makes it so.
  - `kista serve` refuses to start when the store holds another tenant that is not `deleted`, or
    when `T` has a channel named `T`. Both messages name the setting.
  - `T` not created yet is not an error: the server starts, the short paths answer `404`, and the
    log says once that `serve.default_tenant` names a tenant that does not exist.
- **One recommended name: `main`.** The docs, the chart's notes and the recipes use it. It is
  already the Marketplace form's default. `default` is avoided: it is the default storage
  domain's name (`internal/store/blobs.go:13`) and a keyword of `kista admin tenant limits`.
- **A new install is single-tenant.** The binary's default is unchanged (no setting). The chart's
  example values, `getting-started`, and the three cloud recipes set `serve.default_tenant: main`
  with a bootstrap tenant `main`. Enterest's configuration does not set it.
- **No second image.** Nothing in the binary, the console bundle or the migrations differs.

### Two forms of a channel's prefix

```text
https://<host>/<tenant>/<channel>      the long form: every server
https://<host>/<channel>               the short form: a single-tenant server, for T's channels
```

Everything DuckDB or a mirror requests is `<prefix>/<rest>`: `.well-known/…`, the flat and the
versioned paths, spec 0012's and spec 0050's routes under `-/`.

**The rule.** `parseRoute` works in two steps.

1. **The prefix, from the first segment alone.**
   - No `serve.default_tenant`: segment 0 is the tenant, segment 1 the channel. Today's parser.
   - With it: if segment 0 equals `T`, the path is in the long form and segment 1 is the channel.
     Otherwise the path is in the short form: segment 0 is a channel of `T`.
2. **The rest, by one table.** What follows the prefix is matched against one list of routes.
   The table never learns which form the prefix had.

Why this cannot be ambiguous:

- Step 1 needs one fact: no channel of `T` is named `T`. So **a channel is never named as its
  tenant**. The rule is for every tenant on every server, checked when a channel is made, so a
  server can become single-tenant later without a look at its names. The trial tags are outside
  the compatibility rules, and the check at start catches a store made by one.
- Step 2 is shared. A route added under a prefix exists in both forms by construction, and
  cannot make them collide. Spec 0050's routes (`-/index.info.json`, `-/index/<name>.info.json`,
  `-/artifacts/<name>/<sha256>`, `<name>.info.json` beside a build) need nothing for the short
  form. Neither does a route nobody has thought of yet.
- The parser stays pure: no store lookup, the same database work for both forms, the same
  metrics label.

The inventory before this spec told the forms apart by segment count and the position of `-`.
That works for today's routes and would have to be proven again for each new one (`-` alone is a
valid extension version, `internal/release/grammar.go:17`). It is rejected for that reason.

**What a single-tenant server answers.**

| Request | Read as |
| --- | --- |
| `/prod/<rest>` | channel `prod` of `T` |
| `/main/prod/<rest>` (`T` is `main`) | the same channel, the same bytes, the same `ETag` |
| `/acme/prod/<rest>` | channel `acme` of `T`, rest `prod/…`: no route, `404` |
| `/.well-known/duckdb-extension-repo.json` | the host's file (below) |

It answers both forms so that a deployment that was multi-tenant with one tenant can set the
setting and break nothing: every pinned prefix, secret scope and upstream row keeps working.

**Top-level routes.** A new route at the host's root starts with a segment that is no valid
name: it begins with `-` or `.`, or is one of the reserved words. `api`, `ui`, `healthz`,
`readyz`, `metrics`, `static` and `admin` are reserved already (`internal/store/store.go:163-165`).
A test holds this for every word the dispatcher matches (`internal/serve/handler.go:284-304`).

### Name rules, decided before the freeze

A reserved word cannot be added once names exist. For tenants and channels alike:

| Name | Decision | Why |
| --- | --- | --- |
| a channel named as its tenant | refused | the rule above |
| `[0-9a-f]{10}` | refused | it reads as a DuckDB source id (`store.go:178`), so `/<it>/<platform>/…` reads as a flat path at the host's root |
| `t`, `server` | reserved | the console's scope words (`web/console/src/lib/scope.ts:12-13`) |
| a version tag (`v2.0.1`) | nothing to do | a dot is not in the grammar; a test pins it |
| an extension's name (`httpfs`, `prod`) | allowed | the first segment is never an extension's name; the grammars overlap and cannot be separated |
| `default` | allowed, not recommended | a plausible channel name |
| `.well-known`, `-` | nothing to do | not in the grammar |

### What stays long

These name the tenant on every server and do not change:

- **The management API**: `/api/v1/tenants/{t}/…`, nine in ten of its routes. A publisher's signed
  request binds the exact path (`internal/api/signed.go:53-57`).
- **A token's canonical audience**: `<public_url>/<tenant>` (`internal/auth/cache.go:49-75`). It
  is a string in the token, not a request path.
- **A statement's issuer**: `<public_url>/api/v1/tenants/<t>` (`internal/attachment/feed.go:29-32`).
  It is inside signed payloads and in spec 0050's root.
- **The console's paths**, with the redirect URI registered at the identity provider:
  `/ui/t/<tenant>/callback`.
- **Events and actor ids**, which carry the tenant's name as data.

So the tenant's name is not secret and not gone: whoever configures an identity provider or
reads an event sees `main`.

### One prefix builder

No code prints a channel's address today; the only builder is `ownPrefix`, for a bundle export
(`internal/upstream/export.go:525-533`). This spec adds one function: the public URL, the
default tenant, a tenant and a channel in; the prefix out, short when the tenant is `T`, long
otherwise, in the normalised form (lowercase host, no default port, no trailing slash).

Its users: the host's file; `ownPrefix`, which must recognise **both** forms as the server's
own; the paste block of specs 0050 and 0049, its first printer; `kista admin channel show`; the
console. `GET /api/v1/console` gains `default_tenant` (present when set), so the console and a
host application learn the flavour before any sign-in.

A secret's scope is printed as the prefix with a trailing slash, as everywhere (spec 0001):
`'https://host/prod/'`.

### The console

The console learns the flavour from `GET /api/v1/console`, which the landing reads already
(`Landing.tsx:21`).

- **The landing**: no form for a tenant's name. One button opens `/ui/t/<T>/`. The server's
  administration stays below it when the server has console issuers. With none, the landing goes
  to `/ui/t/<T>/` at once.
- **The switch** in the header (`Shell.tsx:84`, "Server or another tenant") says "Server
  administration" in a tenant's scope and "Repository" in the server's. It is hidden when there
  is nothing to switch to.
- **The server's scope** has no "Tenants" list and no "New tenant" (`Server.tsx:57`, `:115`,
  `:144`).
  One entry, "Repository", opens the one tenant's server-level page: limits, suspend, the holder.
- **No sweep of the word "tenant".** About 130 strings in 46 files say it. The tenant exists
  under that word in the API, the CLI and events, so the word is true. A sweep is about 150 edits
  with their tests and changes no behaviour. It is a follow-up. The strings on the three
  screens above are the ones this spec changes.
- **The mount contract of spec 0047 does not change.** No `tenant` option still means the
  server's scope (`mfe.tsx:31-32`). A host of a single-tenant kista passes `tenant: 'main'`; it
  can read the name from `/api/v1/console`.

### `kista admin`

The tenant a command runs for comes from the flag `kista admin -tenant <name>`, written before
the command; else from `serve.default_tenant`.

- **When a tenant is in effect**, no command takes a positional `<tenant>`, and
  `<tenant>/<channel>` is written `<channel>`. `<tenant>/<channel>` is also accepted when its
  tenant is the one in effect: the slash makes it unambiguous.
- **When none is in effect** (a multi-tenant server, no flag), every form is today's.
- **The `tenant` command keeps its argument always**: `tenant create main`, `tenant limits main`,
  `tenant audience add main <audience>`. It names a tenant as its object.
- The mode is known before the arguments are read. Nothing is decided by counting them.
- A command line in today's form, run under a tenant in effect, fails or means the same. It
  never acts on something else: a stray tenant where a channel is expected finds no channel,
  because no channel is named as its tenant. A table test over all 111 forms holds this.
- `kista admin -tenant acme channel create prod` works on both flavours. That is the form for
  a script meant for both.
- No environment variable: the configuration loader refuses unknown `KISTA_` variables
  (`internal/config/config.go:1-2`), and a tenant taken from a pod's environment is too easy to
  miss.

### The host's repository

```text
GET https://<host>/.well-known/duckdb-extension-repo.json
{"version":1,"repository_url":"https://<host>/prod"}
```

- **`serve.host_repository`** names one channel: `<channel>` on a single-tenant server, or
  `<tenant>/<channel>` on any. A multi-tenant server may set it: one channel for the whole host,
  the operator's choice (Enterest's public channel, say).
- **`repository_url` comes from the prefix builder**, so it is the string kista prints
  elsewhere. It is built from `serve.public_url`, never from the request.
- **The configuration is refused** when `host_repository` is set and `serve.public_url` is not
  `https`, has a port, or has a host DuckDB will not take as a name (below). The feature could
  not work, and the operator should hear it at start.
- **Absent, `404`**, as today. Also `404`, with one log line: the channel does not exist, is a
  passthrough channel, has no keys, or its tenant is not active. DuckDB would fail on the keys
  next anyway; `404` gives its clearer message, which names `WITH PREFIX`.
- **A private channel** can be the host's repository. Visibility is per release. The file and
  the channel's keys are public; an install needs a secret scoped to the prefix, as always.
- **A channel is never removed** (no such operation exists), so the file cannot dangle.
  Suspending the tenant makes it `404`.
- **Key rotation** does not touch the file: it holds no keys. A client pins the channel's keys
  when it registers, as with a prefix, and follows a rotation with `CREATE OR REPLACE`.
- **Headers**: those of a channel's `.well-known` (`internal/serve/handler.go:371-374`):
  `application/json`, `nosniff`, `Cache-Control: public, no-cache`, an `ETag` of the bytes.
- **`https` only.** DuckDB reads it over nothing else. Never a redirect.
- **A channel's own `.well-known` gains `"version": 1`** beside `signature_keys`. It is DuckDB's
  format for the file (`extension_repository_manager.hpp:42-45`). DuckDB does not read it at a
  prefix today, and kista's four readers take `signature_keys` only.

**A company's main domain.** `CREATE EXTENSION REPOSITORY example.com` reads the file from
`example.com`, which is rarely the kista. The file may point at another host, so the web server
of `example.com` serves the two lines above as a static file. The docs show it.

### DuckDB v2.0.1: what the source says

Read at tag `v2.0.1`, compared with `v2.0.0`. Paths are in the duckdb tree; `manager.cpp` is
`src/main/extension/extension_repository_manager.cpp`. None of it was run: every row is confirmed
by the end-to-end cases below, or the release waits.

| Behaviour | Source at `v2.0.1` |
| --- | --- |
| Without a prefix the name is the host. DuckDB reads `https://<name>/.well-known/duckdb-extension-repo.json` | `manager.cpp:554-576`, `:726` |
| The name is a public host: two or more labels, the last of letters only, not `localhost`. No port, no path, no IP literal, no single word | `manager.cpp:425-447`, `:341-357` |
| The file is JSON: `version` is the unsigned integer 1, anything else is refused; `repository_url` is a non-empty string. Nothing else is read, `signature_keys` included | `manager.cpp:531-552`, `:597-603`; `extension_repository_manager.hpp:42-45` |
| `repository_url` must be `https`. It may be on another host and may have a path. A trailing `/` is trimmed | `manager.cpp:604-611` |
| At most 64 KiB, by `Content-Length` or as it arrives | `manager.cpp:29`, `:485-510` |
| Redirects are followed for this file and for the keys. An install follows none | `manager.cpp:454-457`; `http_util.hpp:53`; `extension_install_dynamic.cpp:234` |
| The certificate is always verified. A secret or setting with `VERIFY_SSL false` for the URL refuses the statement | `manager.cpp:470-478` |
| The keys come from `<repository_url>/.well-known/duckdb-extension-repo.json`, read the same strict way. `USING PUBLIC KEY` is refused in this form | `manager.cpp:733-741`, `:763-770` |
| Both reads go through the HTTP provider with the statement's context. With httpfs that applies `ca_cert_file` and the http secret matching each URL: its Bearer token, proxy and `verify_ssl` | `manager.cpp:463-466`; httpfs `f71cfdb`: `src/http/httpfs.cpp:80-107`, `:185-197`, `httpfs_httplib_client.cpp:117-118` |
| A prefix's keys (`WITH PREFIX`) are still read through the file system, without an opener | `manager.cpp:162-173` |
| Stored: `<name>.duckdb_extension.repo.json` with `name`, `url` (the `repository_url`), `host`, `public_keys` | `manager.cpp:789-802`, `:618-628` |
| The host is never read again. The keys are pinned. `IF NOT EXISTS` returns what is stored; only `OR REPLACE` resolves again, keeping the old definition if that fails | `manager.cpp:743-757`, `:777` |
| `allow_extension_repositories` is `hosts` by default, then `allowed`, `hosts_only`, `forbidden`; it only tightens. By host needs no opt-in; by prefix needs `allowed`. Installing from an existing repository needs no opt-in; under `hosts_only` only a repository resolved from its host is trusted | `src/common/settings.json:60-64`; `manager.cpp:283-292`, `:307-314`; `custom_settings.cpp:218-225`; `extension_install_dynamic.cpp:428-437` |
| An install records `repository_url` = the repository's stored `url`, and its name | `extension_install_dynamic.cpp:192-194`, `:335-337`; `manager.cpp:765`, `:690` |
| `duckdb_extension_repositories()` gains `host` | `duckdb_extension_repositories.cpp:35`, `:84` |
| `UPDATE EXTENSIONS` updates an extension from a user's repository while that repository exists and is trusted | `extension_helper.cpp:307-337`, `:361-371`; `test/extension/update_extensions_user_repository.test:2` |
| A secret's scope that is only scheme and authority matches at the authority's end, not inside a longer host name | `src/main/secret/secret.cpp:27-39` |

Three consequences.

- **The licence fetch works after a registration by host**, by this reading. The SDK fetches
  `<install_info->repository_url>/-/licenses/<name>` and relies on the http secret matching that
  URL (`specs/0012-licensing/spec.md:559-565`). After `CREATE EXTENSION REPOSITORY <host>` the
  recorded value is the channel's prefix, exactly as kista wrote it in the host's file, not the
  host. A secret scoped to the prefix matches the install and the licence fetch alike. An
  end-to-end case proves it.
- **Not every kista can be registered by host.** A kista on a port other than 443, on an IP, on
  `localhost` or on a single-label name (`kista`) cannot. Those keep `WITH PREFIX`. The docs say
  so beside the statement.
- **DuckDB's own suite does not run the resolution**
  (`test/sql/extensions/extension_repository_from_host.test:5-8`). kista's cases are the first
  proof kista has; that is why the release waits for them.

**Rows of spec 0001's table that change** at v2.0.1: the keys' row (the host form, `version`,
`repository_url`); the user-repository row (no `allowed` to install from an existing repository;
`hosts`, `hosts_only`); the scope row (an authority-only scope); the `.well-known` row (the host
form goes through the provider, with secrets and `ca_cert_file`; the prefix form as before); the
`UPDATE EXTENSIONS` row and the consequence that names it. The docs page for AWS says `UPDATE
EXTENSIONS` skips such extensions; the source and its test say otherwise, and the pin move
settles it. Every row's line numbers move. The transport row is unchanged in
`extension_install_dynamic.cpp` between the tags; httpfs moves from `77392a7` to `f71cfdb`
(`.github/config/extensions/httpfs.cmake`) and was not compared: the existing cases re-confirm it.

### Moving the pin

`e2e/DUCKDB_PIN` moves to `v2.0.1` (`8d78114e90a53823803660bf821f6073ac87da8c`) with httpfs
`f71cfdb4bff85b9e15b1f3b842d9aa395aff0167`. With it:

- the build (`e2e/build-duckdb.sh` checks both commits, `:33-47`); CI's cache key follows the
  file (`.github/workflows/e2e.yml:55`);
- `hugr-lab/extension-ci-tools`' `kista/DUCKDB_PIN` and `e2e/CI_TOOLS_PIN`, which must agree
  (`e2e/sdk_test.go:364`), and the extension template;
- the lists generated from the pin: aliases, DuckDB's keys, the reserved core and community
  names (`Makefile:38`);
- `v2.0.1` as a DuckDB version in the harness; `allow_extension_repositories` in
  `e2e/harness_test.go:138` stays `allowed` for the existing cases;
- spec 0001's table read again row by row, and `website/docs/duckdb.md`.

One pin, not two. Clients on v2.0.0 keep working: the paths, the signature and the file under a
prefix are the same. The docs mark what differs "since v2.0.1".

### Mirroring a repository that is registered by host

An upstream is added by its prefix, as today. kista does not resolve a host: the docs show how
to find the prefix, and one more outbound fetch with redirects is not worth a `curl`.

```bash
curl https://aws.amazon.com/.well-known/duckdb-extension-repo.json
# {"version": 1, "repository_url": "https://downloads.aws.com/duckdb-extensions"}
```

The prefix is `repository_url`; the keys are pinned by fingerprint from the prefix's own
`.well-known`. Such a repository has no index and answers `403` for a missing object: spec 0050
mirrors it as binaries only (`specs/0050-info-file/spec.md:291`).

### Switching later

| From | To | What it costs |
| --- | --- | --- |
| multi-tenant with one tenant | single-tenant | Set the setting. Nothing breaks: the long form stays answered. kista prints the short form from then on |
| single-tenant | multi-tenant, in `v0.2.0` | Remove the setting. The short form stops. Every client that pinned it registers again and reinstalls with `FORCE`; secrets are scoped again; mirrors get a new upstream and credential. Clients that were given the long form notice nothing |
| single-tenant | multi-tenant, keeping the short form | A follow-up (below). Nothing in `v0.2.0` closes it |

The docs say: if more tenants are likely, give clients the long form from the start.

### Delivery

Five pull requests, each with its reviews, tests and pages.

| PR | Content | Code | Tests |
| --- | --- | --- | --- |
| 1 | The name rules; `serve.default_tenant` with its checks and the refusal of a second tenant; `parseRoute` in two steps; the prefix builder and `ownPrefix`; `default_tenant` on `/api/v1/console`; the compatibility row | 300 | 550 |
| 2 | `kista admin -tenant` and the default; the usage text | 200 | 250 |
| 3 | The console's three screens; the docs for a single-tenant install; the chart's values and notes; the recipes | 120, and 350 of docs | 150 |
| 4 | The pin at v2.0.1, with everything under "Moving the pin" | 100, and generated files | the suite as it is |
| 5 | `serve.host_repository`, the route, `version` in a channel's file; the end-to-end cases for both parts; the docs, the mirroring example included | 80 | 120, and 500 end to end |

About 800 lines of code and 1,600 of tests. The inventory's estimate was 500 to 700 and about
1,000 for the first part, 80 and 120 plus the pin for the second; the difference is the
end-to-end harness for a host name.

Order against the planned work:

- **PR 1 lands before spec 0050's phase 2.** Phase 2 adds routes to `parseRoute`. On the
  two-step parser each is written once, into the table. It also lands before spec 0049's PR 3
  and whichever phase of 0050 prints the paste block, so the block is born on the builder.
- PR 2 is independent.
- PR 3 does not touch the mount contract. If spec 0047's code is open at the same time, PR 3
  goes after it: both edit `Shell.tsx`.
- PR 4 can go at any time; sooner is better, since every later end-to-end case runs on it.
- PR 5 needs 1 and 4.
- **The `v0.2.0` tag waits for PR 5's cases to pass.**

## Security

- **The short path serves nobody new.** Both forms become the same parsed route before any
  decision, so authorization, the `401`/`404` rule, the headers and the database work are one
  code path. A test runs the access matrix through both forms and compares the answers byte by
  byte.
- **A first segment cannot be taken over.** On a single-tenant server there is no second
  tenant, and no channel is named as the tenant. The checks are at creation and again at start.
- **The host's file reveals a channel's name**, and on a multi-tenant server its tenant's. Both
  are public already: a signed channel's `.well-known` is always public (spec 0001). Only a
  server's operator sets it, in the file. No tenant administrator can point the host at a
  channel.
- **Who serves the host's file decides what every by-host client trusts.** That is why the
  setting is file-only, and why on Enterest it is ours alone.
- **Cache poisoning.** The file's content comes from the configuration, never from `Host` or a
  forwarded header. It is `public, no-cache` with an `ETag`, like a channel's file.
- **A hostile or careless reverse proxy.** Paths are matched as sent: no unescaping, `%`, `\`
  and dot segments refused (`route.go:59-76`). The two forms add no way to reach another
  tenant's channel: there is no other tenant. `serve.public_url` has no path
  (`internal/config/serve.go:95-96`), so kista is not served under one, as before.
- **Redirects.** DuckDB follows them for the host's file, wherever they lead. kista never sends
  one. The first hop is verified `https`.
- **A token on the file's request.** A secret scoped to the host sends its Bearer token with
  the host's file and the keys. kista ignores it there and logs none.
- **A wide scope.** On a single-tenant server `'https://host/'` is tempting and would send the
  token to `/api/` and `/ui/` too. kista prints the channel's scope, with the slash.
- **Fail closed.** A host's repository that cannot serve keys answers `404`. A configuration
  that cannot work is refused at start.
- **The CLI** acts on the tenant in effect or fails. The table test holds it.

## Testing

- **The route table**, in `internal/serve`: every route (today's, and each of spec 0050's as its
  phase adds it) in the flat and the versioned layout, through the long form, the short form,
  and with no setting. The same parsed route from both forms. The `T`-named first segment; an
  unknown first segment; the host's file; every top-level word against the name rule.
- **The name rules**, in the store suite on three dialects: a channel named as its tenant, ten
  hex digits, `t`, `server`; a version tag and `-` against the grammar.
- **The setting**: validation with and without a bootstrap; the start-time refusals; the second
  tenant refused through the API and the CLI.
- **The prefix builder**: both forms, the normal form; `ownPrefix` recognising both.
- **The CLI**: the table over 111 forms, under a flag, under the setting, and under neither.
- **The console**: unit tests for the landing, the switch and the server's menu in both
  flavours; one end-to-end case that signs in on a single-tenant server without typing a name.
- **The host's file**: its bytes, headers and `ETag`; each `404` reason; `https` only; the
  refused configurations; `version` in a channel's file with the four readers unchanged.
- **The wire fixtures** gain the host's file and the channel's file with `version`.
- **End to end, the short form** (`e2e/single_test.go`, one more server start, the suite is not
  run twice): register by the short prefix, install and load a public extension; a private one
  with a secret scoped to the short prefix; a licensed extension fetching its licence; the long
  form answering the same bytes. The existing suite stays on `/acme/prod` with no setting, which
  is the multi-tenant flavour.
- **End to end, by host**, on v2.0.1, with `allow_extension_repositories` left at its default:
  1. `CREATE EXTENSION REPOSITORY <host>`; `duckdb_extension_repositories()` shows `host` and a
     prefix equal to what kista prints;
  2. `INSTALL x FROM <host>` and `LOAD x FROM <host>`;
  3. a private extension with a secret scoped to the prefix;
  4. a licensed extension: the licence fetched at load, the recorded `repository_url` being the
     prefix;
  5. no `host_repository`: the statement fails and names `WITH PREFIX`;
  6. `CREATE OR REPLACE` after a rotation pins the new key.
- **How the harness names a host.** DuckDB takes a name of two labels on port 443 with a verified
  certificate. The harness has a CA already (`e2e/auth_test.go:99`). It adds a name to the
  certificate and a small CONNECT proxy that maps that name to kista's listener; DuckDB gets
  `http_proxy` and `ca_cert_file` as global settings, so the SDK's own connection sees them.
  Whether httpfs tunnels `https` through `http_proxy` is the first thing PR 5 checks. If not, the
  cases run in the kind run (`deploy/helm/kind/run.sh`), where DuckDB already goes through an
  ingress.
- **CI minutes.** One DuckDB build, as today. One extra server start for the short form and one
  for the host. No second pin.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0001 | "URL layout": both forms and the host's file; the table of DuckDB behaviour at v2.0.1, the rows named above; the bootstrap text on `allow_extension_repositories` |
| 0003 | the name rules; the two settings |
| 0006 | the route grammar is a prefix and a rest; top-level routes |
| 0012 | the SDK's source lines at v2.0.1; `repository_url` after a registration by host |
| 0013, 0020, 0025 | the chart's values and notes and the recipes default to a single tenant `main` |
| 0014 | an export recognises both forms of its own prefix |
| 0015 | the landing, the switch and the server's menu on a single-tenant server |
| 0047 | a note only: the contract is unchanged; a host reads `default_tenant` from `/api/v1/console` |
| 0049 | the paste block's prefix comes from the builder; a credential's prefix may be either form |
| 0050 | its routes are under a prefix in either form; phase 2 adds to the route table; the paste block |

`website/docs/compatibility.md` gains a row:

| Interface | A later release may | Never, within the major |
| --- | --- | --- |
| Serving URL layout: `<host>/<tenant>/<channel>/…`, `<host>/<channel>/…` on a single-tenant server, the host's file | add a route under a prefix, in both forms at once; add a top-level route whose first segment is no valid name; add a member to the host's file | change what a path means; stop answering the long form; reserve a name that was valid |

## Alternatives considered

- **Two images.** They would differ by one configuration value. A values preset does that.
- **A mode without tenants.** The tenant is in a token's audience, a statement's issuer, signed
  request paths and every event. Removing it is a second data model, and a single-tenant server
  could never take a second tenant.
- **Removing the tenant from the API too.** Nine in ten of the routes, about 200 reads of the
  path's tenant, the `Location` builders, signed publisher requests that bind the path, the
  issuer identity, the mount option, the docs' API examples, and the publish action and
  Enterest as clients. As a second set of routes it is 1,200 to 2,000 lines of code and as
  many of tests, carried for the whole major, and the tenant would stay in signed paths anyway.
  It is additive later; nothing is lost by waiting.
- **Telling the forms apart by segment count and `-`.** Above: true today, unproven for every
  later route.
- **The short form only on a single-tenant server.** Simpler by one branch, and it breaks every
  client of a deployment that turns the setting on.
- **Resolving the first segment in the store** (a tenant if one exists, else a channel). A
  lookup before the route is known, and a tenant created later could take over a channel's
  address. It is the follow-up's problem, with a rule there.
- **The host as the repository** (`repository_url` the host itself, one file for both). The
  versioned path would start with an extension's name at the root, which no name rule can keep
  apart from a channel.
- **A tenant from `KISTA_TENANT`.** The loader refuses unknown variables, and the mode would
  hide in the environment.
- **kista resolving a host when an upstream is added.** One more fetch with redirects to save
  one `curl`.
- **Keeping v2.0.0 as a second pin.** A second build in CI for behaviour that did not change.

## Open questions for the owner

1. **A single-tenant server that takes more tenants and keeps its short form**, in `v0.2.0` or
   later? It needs the first segment looked up (a tenant's name, else a channel of `T`) and one
   namespace for tenants' names and `T`'s channels, checked across two tables: about 150 lines
   and 250 of tests. **Recommendation: later.** It is additive, and `v0.2.0` closes nothing.
2. **`t` and `server` as reserved names.** They cost one line now and cannot be added later.
   **Recommendation: reserve.** `default` stays allowed.
3. **A company's main domain** pointing at a kista is a static file on another web server.
   **Recommendation: docs only**, no feature.

## Follow-ups

- A single-tenant server that admits more tenants and keeps the short form (question 1).
- The console's copy without the word "tenant" on a single-tenant server.
- kista resolving a host when an upstream is added, if operators ask.
- Short management routes, if ever wanted: additive.
- A custom domain per tenant (spec 0001's follow-up) could give each tenant a host's repository
  of its own.
