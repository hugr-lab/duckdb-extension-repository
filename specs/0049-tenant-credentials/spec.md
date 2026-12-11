# Spec 0049: A tenant's credentials: a private upstream connected without the server's file

- **Status**: accepted (2026-12-03; the owner's decisions of 2026-12-03; three reviews applied); PRs 1 and 2 implemented; simplified by [0053](../0053-one-catalogue/spec.md) phase 5b-4 (PR 3 not built as such: its screens are 0053's phase 5c-7, its end-to-end case 5c-6)
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: usage forwarding goes: a credential no longer forwards usage, and `forwards_usage` leaves the server's lists.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: attestation keys are removed: a client key is apart from channel keys only.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 4a): a credential's (or a bundle's) leave to make releases public (`allow_public`) is a ceiling only: under spec 0053's rule a mirror's build is as its upstream is now, so its release is public only while the upstream is public and the credential allows.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-09, phase 5b-4): credentials at the server: a credential row is the server's (`credentials`, migration 0073, `min_reader` 73), written by a server administrator at `/api/v1/credentials` (`GET`, `POST`; `{name}` `GET`, `PUT`, `DELETE`; `{name}/check`) with no restart, in one name space with the file's entries (a row is refused an entry's name; kista refuses to start while a name is both), named by its bare name (`tenant:<name>` goes); one client key per server, the setting `upstreams.client_key`, opened at start (never a channel key), its public key at `GET /api/v1/credentials/client-key`, signs every row's assertion (no row is written without it); `client_keys`, the tenant's client-key routes, `kista admin client-key` (exits `2` naming the setting), `bootstrap.client_key`, `tenant-credentials` and the console's Client keys card go; `upstreams.tenant_credentials_public` becomes the row's `allow_public`, `tenant_token_max_size|life` become `upstreams.token_max_size|life`; until upstreams are the server's (5b-6), an upstream names a row only on a server administrator's request; the events `credential.*` are server events, `client_key.*` go.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5b-6): an upstream is the server's: `credentials[].tenants` goes (a file that sets it is refused) and so does the interim rule (a row named only on a server administrator's request); a row's change is a server event only.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, the plan of phase 5c): PR 3's screens are spec 0053's phase 5c's (the server's Credentials forms, the paste on New upstream, a text per outcome on an upstream's last run, the end-to-end case); the paste block's syntax is a JSON object, `{"prefix": "https://…/<tenant>/<channel>", "keys": ["sha256:…"], "token_url": "https://…", "client_id": "…"}`, `prefix` and `keys` (the channel's active and trusted keys' fingerprints) required, `token_url` and `client_id` both or neither, any other member ignored; a credential's stored last check and `state.md`'s token sources are not in 5c.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5c-4): `kista admin credential list|show|add|set|remove|check|client-key` over the file's entries, the rows and the client key, as `/api/v1/credentials`; `upstream credentials` goes (`credential list`); `credential set` keeps the members its flags leave out.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-6): the bootstrap's `credentials` write rows at a first start (`credential <name>` in its plan, made before its upstreams; checked at load by the service's own grammar, now `internal/credential/credspec`; refused without `upstreams.client_key` or under a file entry's name), never changed afterwards (a section changed later only warns); the end-to-end case is e2e `TestUpstreamCredentialRow`, a bench token endpoint taking `private_key_jwt`.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-7): PR 3's screens, at the server: the Credentials page's forms (add, change with `If-Match`, remove, check now; a saved row checked at once; the outcomes in words; this page's checks only, no stored one); New upstream parses the paste block (an optional `v`, 1 when left out, any other refused; a `null` member counted as left out; values trimmed; `prefix` and `token_url` `https`, each key `sha256:` and 64 lowercase hex digits), names the block's row (its `token_url` and `client_id`) covering its prefix, makes none when that client, at that endpoint's host, has rows for other hosts only (a confused deputy), or makes one (named as the upstream when that fits a credential's name, is not `client-key` and is free, else asked; `allow_public` only when checked; a `409` asking for another name with nothing else made), then the upstream naming it and a check, a failed upstream leaving the row, its prefix and visibility fixed, which the next submit names; a text per outcome on an upstream's last run and its cells. The Client keys card is gone (phase 5b-4): the server's Client key card stays beside the rows.
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

A private upstream needs a token. Today the credential that obtains it is an entry of the
server's configuration file, read at start. This spec adds a second place: a **tenant
credential**, a row a tenant's administrator writes through the API and the console. It is an
OAuth 2.0 `client_credentials` login with one client authentication, `private_key_jwt`: the row
holds **no secret**. It names a **client key** of the tenant, an RSA key in one of the server's
key sources, which signs the assertion. The key is made when the server is installed, beside
the channel key.

The measure is the journey. Connecting an own kista to its Enterest tenant becomes three acts,
with no shell and no restart:

1. In the own kista's console, copy the client key's public key.
2. On Enterest's "Connect your own kista" page, paste it; copy the block the page prints.
3. In the own kista's upstream form, paste the block, choose the channel, save.

An upstream names a tenant credential as `tenant:<name>`. A configured credential keeps its
bare name, so the two never collide. The configured credentials stay, for what is the server's
own. It ships in `v0.2.0`.

### Decisions (2026-12-03)

The owner's:

- A key instead of a secret: no client secret and no static token is stored for a tenant.
- A server administrator points kista at the key, as for every key; the `kubesecret` key source
  opens a key for this purpose.
- No `allow_public` and no `assertion_audience` on a tenant credential.
- **One server setting decides "public"**: `upstreams.tenant_credentials_public`, off by
  default. The operator of an own kista sets it at install; a hosted service never does.
- Provenance says `tenant:<name>`.
- The configured credentials stay.

Taken in review:

- **The key is the tenant's**, in a table of its own, not one per credential: the server
  administrator's act is once per tenant.
- **`aud` is always `token_url`.** One key signs for several credentials, so an endpoint that
  receives an assertion must not be able to use it at another. This is why there is no
  `assertion_audience` and no "issuer as `aud`" option, now or later.
- **One prefix per credential**, and it does not change.
- **`tenant:<name>` is what the upstream itself stores**, with an exact parse.
- **"Check now" is in this release**, with a reason per cause.
- **The token endpoint is untrusted**: its answer is bounded by settings.
- The client key is made at install, and a server administrator can register one in the
  console.
- The block of spec 0050 gains optional `token_url` and `client_id`; the upstream form creates
  the credential and the upstream in one submit.
- Both tables' migration raises `min_reader`. Every pull request of this spec lands before
  spec 0050's phase 3.
- Left out of `v0.2.0`: `kista admin credential …`, `key check -purpose`, the start-up
  warning's read of token URLs, a prefix change checked against upstreams.

## Problem

Checked in the code at `0846dff`.

- **A credential is the server's file.** `upstreams.credentials` is file-only
  (`internal/config/upstreams.go:14`, `:55-78`), built once at start (`app.Credentials`,
  `internal/app/app.go:406-431`) into a map by name (`credential.Registry`,
  `internal/credential/credential.go:78-118`). A new one is an edit of the file and a restart.
- **A tenant's administrator cannot see or add one.** The only route lists the configured
  names to server administrators (`internal/api/api.go:913`,
  `internal/api/upstreams.go:595-618`). The console's upstream form is a free text field,
  "a configured credential's name" (`web/console/src/screens/Upstreams.tsx:276`, `:690`).
- **So connecting an own kista is seven acts today**: a service account and its values at the
  source, `openssl` twice, the key registered at the source, an edit of the file with a
  restart, the upstream.
- **The kinds in the file fit the server, not a tenant.** `azure` lends the platform's
  identity; `file`, `key_file`, `secret` and `token_file` name paths on the server's disk or its
  environment (`internal/credential/credential.go:248-299`). None can be a row a tenant writes.
- **`private_key_jwt` exists, with a key file.** The assertion is built and signed in process
  from a PEM or ZITADEL JSON file (`readKey` and `sign`, `:463-515`). A key source is not
  involved.
- **A key source opens two purposes** (`internal/keysource/keysource.go:31-34`), and
  `kubesecret` refuses all but channel keys
  (`internal/keysource/kubesecret/kubesecret.go:114-116`, spec 0026's open question 4).
- **A refused client is the operator's matter.** `invalid_client` is logged as an error, "check
  the credential's configuration" (`internal/upstream/run.go:913-916`).

## Design

### Who does what

| Step | Who | When |
| --- | --- | --- |
| A key source is configured; the client key is made in it, beside the channel key | the server's operator | at install |
| The key is registered for the tenant | the bootstrap at the first start; later a server administrator, in the console or by `kista admin` | once per tenant, and per key rotation |
| `upstreams.tenant_credentials_public` | the operator of an own kista | at install |
| The public key is registered at the source | the tenant's administrator | once per key and client |
| A credential and an upstream | the tenant's administrator | at will |
| A host put on `egress.hosts`, where it is enforced (spec 0044) | the server's operator: a file edit and a restart | per new host; off by default, on in a hosted service |

Pointing kista at a key stays a server administrator's act, the rule for channel and
attestation keys (`internal/keys/keys.go:68-71`, `internal/keys/attestation.go:54-57`).

- **At install.** The docs' install steps (getting started, Kubernetes) make the client key
  where they make the channel key: a file in `signers.file_dir`, a key in the Secret of a
  `kubesecret` source, a Vault Transit or KMS key. `bootstrap.client_key: <signer reference>`,
  beside `attestation_key` (`internal/config/bootstrap.go:27`,
  `internal/bootstrap/bootstrap.go:555-556`), registers it at the first start.
- **On an existing server.** The bootstrap is applied once
  (`internal/bootstrap/bootstrap.go:247-266`), so it does not help. The operator makes the key
  (one shell act, as for a channel key), and a server administrator registers it in the
  console: a one-field form, as a channel key has (`web/console/src/screens/Keys.tsx:87`).
  `kista admin client-key add` does the same at a shell.
- **In a hosted service** the service registers the key through the API, as a server
  administrator. The one operator step left there is the `egress.hosts` row for a new host.

On an own kista the three roles are usually one person. The card never tells that person to
ask someone else: a server administrator sees the form.

### A client key

A tenant's **client key** is an RSA-2048 key in a key source, registered as a channel key is.

```text
client_keys
  id, tenant_id (fk tenants),
  fingerprint (unique; fk key_fingerprints), signer_ref, public_key,
  created_at, created_by, retired_at NULL, retired_by NULL, version
```

- **A third purpose**: `keysource.PurposeClientAssertion = "client-assertion"`. A cloud KMS or
  Key Vault key must carry `kista-purpose=client-assertion`
  (`internal/keysource/awskms/awskms.go:198-208`, `azurekv.go:205`, `gcpkms.go:168`). A file and
  Vault Transit have no marker and rely on the fingerprint registry.
- **One key, one role.** The fingerprint goes into `key_fingerprints`, which is unique across
  channel, attestation and client keys and is never reused
  (`internal/store/tenantdelete.go:304`). A key of a configured `key_file` credential is outside
  the registry: using one PEM for both is the operator's own doing, and the docs say not to.
- **Registered as an attestation key is** (`AddAttestation`, `internal/keys/attestation.go:54`):
  opened for its purpose, checked (`extfile.CheckKey`), probed with a signature, its public key
  stored. At every later open the source's public key must be the stored one.
- **No `trusted` and `active`.** A credential names the key it signs with. A key is live or
  retired; a retired key signs nothing.
- **What signs.** The caller holds a `signer.Signer` (`internal/signer/signer.go:19-24`) and
  asks it for a signature over the SHA-256 digest of the assertion's signing input, cast to
  `extfile.BodyHash`, as a statement's signature does (`internal/attachment/statement.go:202`).
  Every source signs a given digest with PKCS#1 v1.5, which is RS256, and the common contract
  verifies it (`internal/keysource/keysource.go:245`). No new method. The package comment that
  says a signer cannot sign anything but a body hash (`signer.go:3-5`) is amended: keys are kept
  apart by purpose and by the fingerprint registry, not by the argument's type.
- **`kubesecret`.** `Source.Open` refuses every purpose but `channel-signing`
  (`kubesecret.go:114-116`). It will accept `channel-signing` and `client-assertion`, and keep
  refusing `attestation-signing` with today's words, which `TestAttestationRefused` asserts
  (`kubesecret_test.go:482-485`). The reason: a client key lets kista read what one client may
  install, less than a channel key allows, and the same key as `key_file` is already a file in
  the pod.
- **The ceiling.** `limits.ceilings.signing_keys` is one number applied per set: a channel's
  keys, a tenant's attestation keys (`internal/keys/keys.go:117`, `attestation.go:95`). A
  tenant's live client keys are a third set, counted under the lock below.

```text
GET   /api/v1/tenants/{t}/client-keys                    tenant administrators, auditors
POST  /api/v1/tenants/{t}/client-keys   {"signer_ref"}   server administrators
POST  /api/v1/tenants/{t}/client-keys/{id}/retire        tenant administrators (If-Match)
```

- **The answer**: the id, the fingerprint, whether it is retired, the public key, and the
  credentials that name it. `signer_ref` and `protection` are shown to server administrators
  only, as on a channel key (`internal/api/channels.go:149-150`). The body member is
  `signer_ref`, as on the two existing routes (`channels.go:280`, `internal/api/feeds.go:74`).
- **The public key** is a PKIX PEM block, `-----BEGIN PUBLIC KEY-----`, with nothing before or
  after it, as an attestation key's is shown (`feeds.go:27-28`). It is the form Enterest takes.
- Retiring is refused (`409`, naming them) while a credential names the key.
- CLI: `kista admin client-key add|list|retire <tenant> …`, the reference positional as in
  `attestation-key add`. This is all the CLI this spec adds.

### A credential

```text
tenant_credentials
  id, tenant_id (fk tenants), name ([a-z][a-z0-9-]{0,31}; unique per tenant),
  token_url, client_id, scope NULL, audience NULL,
  prefix (the https prefix its token is sent to),
  key_id (fk client_keys),
  version, created_at, created_by, changed_at, changed_by
```

- **Nothing in it is a secret.** kista's database holds none today, and this keeps it so.
- **The members** are the `client_credentials` members of a configured credential
  (`internal/config/upstreams.go:66-69`) without the server's own: no `kind`, no `client_auth`,
  no file, no `allow`, no `tenants`, no `allow_public`, no `assertion_audience`.

| Member | Grammar |
| --- | --- |
| `token_url` | an `https` URL with a host; no user info, **no query, no fragment**, no `..`; at most 1,024 bytes. `http` to a loopback address only in the dev profile with `egress.allow_loopback_http`, as the configuration allows (`:163`) |
| `prefix` | `httpsPrefix`'s rule (`:242-246`); at most 1,024 bytes; set at creation and never changed |
| `client_id`, `audience` | printable ASCII without a space (`%x21-7E`), 1 to 255 bytes |
| `scope` | RFC 6749's scope tokens separated by single spaces, at most 1,024 bytes |
| `key_id` | one of this tenant's live client keys; left out, the tenant's only live key; with two it must be named |

The lengths are the columns' widths. No control character reaches the form, an event or a log.

- **The assertion** is the one a `key_file` credential sends (`sign`,
  `internal/credential/credential.go:499-515`): RS256, `iss` and `sub` the client id, a minute's
  life, a fresh `jti`. `aud` is `token_url`, what `key_file` sends without `assertion_audience`
  (`:270-273`). `kid` is the 64 hex digits of the key's fingerprint: `extfile.Fingerprint`
  gives `sha256:` and the digits (`internal/extfile/keys.go:125-134`), and the prefix is cut.
  The tables hold the prefixed form.

```text
GET, POST         /api/v1/tenants/{t}/credentials               tenant administrators; GET: auditors too
GET, PUT, DELETE  /api/v1/tenants/{t}/credentials/{name}        PUT, DELETE: If-Match
POST              /api/v1/tenants/{t}/credentials/{name}/check  tenant administrators
```

- **Rights**: `pathAdmin` on the tenant, or a server administrator
  (`internal/api/api.go:558`); reads also for auditors (`audited`, `:653`, spec 0040). They are
  management routes (`m`, `mb`, `:651-657`): a fresh token, unknown members refused.
- **`PUT` states every member.** The name and the `prefix` cannot change: another prefix is
  another credential.
- **`DELETE`** is refused, `409`, naming them, while an upstream names the credential.
- **Read back**: every member, the key's fingerprint and public key, and `used_by`.
- **A ceiling**, `limits.ceilings.credentials`, default 20, declared as the others
  (`internal/config/limits.go:32-54`, `internal/store/ceilings.go:47`).

**One lock.** A client key's add and retire, a credential's write and removal, and an
upstream's add or change that names a `tenant:` credential run in one transaction each, under
the tenant's upstream lock (`store.TenantUpstreamLock`). An upstream's add checks its credential
today before that transaction starts (`internal/upstream/upstream.go:245-252`; the lock is taken
at `:319`). With a row that is a race: a `DELETE` could pass between the check and the insert,
and a later credential of the same name would be adopted by the upstream. So an add resolves a
`tenant:` name **again inside the locked transaction**; the "in use" refusals read in the same
one.

### How an upstream names one

An upstream's `credential` is one string (`internal/store/upstreams.go:83`).

| Value | Means |
| --- | --- |
| a configured name, `[a-z][a-z0-9-]{0,31}` | the configured credential, as today |
| exactly `tenant:` and a name of that grammar | this tenant's credential |
| anything else: `bundle:…`, another case, an empty or longer name, a second colon | unknown, with today's answer |

- **No collision, so no order.** A configured name never holds a colon
  (`internal/config/upstreams.go:130`), which `bundle:` already relies on
  (`credential.BundleCredential`, `internal/credential/credential.go:186-188`).
- **The column** `upstreams.credential` is 32 characters wide in PostgreSQL and SQL Server
  (`internal/store/migrations/postgres/0012_upstream_credential.sql`). It is widened to 64.
- **Provenance** follows: a release's `credential` member (`internal/upstream/run.go:771-773`)
  is `tenant:<name>`, and so are `upstream.add` and `upstream.change`. A bundle export marks
  such a cell authenticated as today (`internal/upstream/export.go:795`); the name does not
  travel.

### The resolver

`Registry.For(name, tenant, prefix)` (`credential.go:121-130`) takes no context and reads a map.
It becomes one resolver, **one instance** shared by its users as the map is
(`app.go:380-396`, `internal/app/serve.go:334`), with two forms: `For(ctx, …)`, and one that
reads through a `*store.Tx` for the callers already inside a transaction (`SetCredential`,
`Set`, and the add's second check), so no second connection is taken while one is held.

| User | Where | With a tenant credential |
| --- | --- | --- |
| An upstream's add, credential change and "make public" | `checkCredential`, `upstream.go:441-453`, `:762` | resolved |
| A run, a lazy and a pull-through fetch, names, revocations, and spec 0050's index pass | `Service.token`, `run.go:901-921` | resolved once per run, once per fetch at a request |
| The licence relay | `internal/licenses/relay.go:175` | resolved |
| Usage forwarding | `internal/usage/forward.go:141` | resolved |
| The feed client | `internal/attachment/client.go:148`, `:707` | **not**: `attachment.Feeds.Credentials` keeps the configured registry's type, and a feed given `tenant:<name>` is refused at add and at a pass |

- For `tenant:<name>` the resolver reads the tenant's row and its key, and checks that the
  row's `prefix` covers the upstream's (`upspec.Covers`). A missing row or an uncovered prefix
  is today's answer: "credential … is not one this upstream may use" at a write,
  `upstream.auth: the credential is not configured for this upstream` at a fetch
  (`run.go:907-909`).
- **A database error is itself**: a `500`, a failed run, a day not sent. Every caller maps any
  error of `For` to "not configured" today (`upstream.go:446-448`, `run.go:906-909`,
  `relay.go:176-178`, `forward.go:149-151`); they will tell the two apart.
- The test harnesses that build a registry directly change with it (`e2e/upstream_test.go`,
  `lazy_test.go`, `relay_test.go`, `licensesources_test.go`, `internal/api/wire_test.go`).

### Public or private: one rule

Three places decide whether what a credential brought may be public: `release.MayPublish`
(`app.go:368-374`), an upstream's write (`upstream.go:449`) and the intake of a run
(`run.go:763`). The last two read `AllowPublic` off the credential in hand. All three will ask
one function of the resolver, `MayPublish(tenant, name)`:

| The name | Public is allowed when |
| --- | --- |
| `bundle:<prefix>` | `upstreams.bundle_sources` says so (spec 0014), as today |
| `tenant:<name>` | `upstreams.tenant_credentials_public` is `true` |
| a configured name | the credential is configured and has `allow_public`, as today |

- **The setting** is file-only, a boolean, `false` by default, read at start. The row has no
  member for it and no route changes it.
- **Off**: a public upstream is refused the credential, a run stores private whatever the
  upstream says, and a release it brought cannot be made public: the draft's "always private".
- **On**: an administrator may make such an upstream or release public, exactly as a configured
  credential with `allow_public` allows.
- It is decided by the name's form alone, with no read of the row: with the setting on, a
  release keeps the answer after its credential is removed.

### Where a request and a token may go

A tenant's administrator chooses two addresses. Both are bounded by what bounds every URL a
tenant gives.

| Address | Bound |
| --- | --- |
| `token_url`: kista posts the assertion there | the grammar above; the tenants' egress client (`app.Egress`, `internal/app/egress.go:22-24`): its address rules, port 443 or a port of `egress.allow`, not the deployment's configured own host (`internal/egress/client.go:196-224`), no redirect (`:110`), and `egress.hosts` when enforced |
| `prefix`: the token is sent under it | the upstream's own checks, unchanged: `egress.hosts` at add and at every use (`upstream.go:196`, `run.go:300`, `pull.go:397`, `relay.go:172`, `forward.go:143`); and `covers` |

- **Not the configured credentials' client.** Those post through a client without the host list
  and with the credential's own `allow` (`app.go:407`): their endpoints are the operator's. A
  tenant credential has no `allow` and gets the tenants' client. An identity provider on a
  private address therefore needs `egress.allow` in the server's file; the docs say so.
- **Checked at the write and at the use.** A `token_url` or `prefix` on a host off
  `egress.hosts` is `400 egress-host` at the write, audited as spec 0044's
  (`internal/api/manage.go:104-111`); at a token request the dial decides again. Nothing is
  resolved at the write.
- **The new capability, named**: one form `POST` to a path on a host the tenants' egress
  reaches, with three values the administrator chose (`client_id`, `scope`, `audience`) and an
  assertion valid a minute for that endpoint only.
- **No server identity is lent.** A row has no kind that uses the platform's identity, a file
  or the environment.

**The answer is untrusted.** With a configured credential the endpoint is the operator's; here
a tenant's administrator picks it, on a server shared with others.

| Setting (`upstreams`, file-only) | Default | |
| --- | --- | --- |
| `tenant_token_max_size` | 16 KiB | a longer `access_token` is "no token" |
| `tenant_token_max_life` | 1 h | a token is cached no longer, whatever `expires_in` says (today it is taken as given, `credential.go:404-408`) |

- The body is read up to the egress client's limit (`egress/client.go:79-80`) and nothing of it
  is kept but the token. The OAuth error code is kept only when it is lowercase letters and
  underscores (`errCode`, `credential.go:413-420`) and, new, at most 64 bytes.
- Nothing of the answer is shown but a status and that code. One value does travel: the token
  goes from the first host to the second, as a Bearer header. Both ends are bounded as above,
  and the size bound is for this too.

**Token sources.** Tokens are cached as today (`clientCredentials.token`,
`credential.go:317-360`): per replica, until a minute before the end, one request at a time, a
failure given back for 30 seconds, a refused token forgotten once.

- A replica keeps **one source per row id**, never keyed by a name. Each resolve reads the
  row's version; when it moved, the source's settings and its token are replaced.
- **The single flight and the failure back-off belong to the row id and survive the
  replacement.** A row rewritten in a loop costs one token request per back-off window per
  replica, not one per write.
- A source whose row is gone, or that was not used since its token ended, is dropped, on every
  replica by itself: no message between replicas is needed, and memory is bounded by the rows
  in use.

### Check now

`POST …/credentials/{name}/check` makes one token request through the row's source (so the
back-off holds for it too) and answers what happened. The console runs it when a credential is
saved. A token it obtains is cached for use.

```json
{ "outcome": "client", "status": 401, "error": "invalid_client", "clock_skew_seconds": 2 }
```

| `outcome` | When | What the console says |
| --- | --- | --- |
| `ok` | a token came | - |
| `client` | `invalid_client` or `unauthorized_client` | the public key is not registered at the source, or the client id is wrong |
| `clock` | the same, and the answer's `Date` is further from kista's clock than half the assertion's life | this server's clock is off by so many seconds |
| `denied` | `access_denied`, or a `403` | the client is known and may not have a token (at Enterest: a service account without channels) |
| `egress-host` | the host is off `egress.hosts` | the server's operator lists the host |
| `unreachable` | no connection, TLS, a timeout, an address egress refuses | the address, or `egress.allow` |
| `no-token` | any other answer, a token over the size | the status and the code |
| `key` | the key is retired, gone from its source, or no longer the stored key | which |

The tenants' poster returns the answer's `Date` header beside the status and body, for `clock`.

### Failures in use

The same outcomes, by spec 0009's existing words.

| Outcome | A run | A lazy cell, the licence relay, usage |
| --- | --- | --- |
| no row, prefix not covered | `upstream.auth: the credential is not configured for this upstream` | the same |
| `client`, `clock`, `denied` | the run fails with the class `credential` (`run.go:890-891`) and the outcome as its reason | `upstream.auth: the client is refused`, with the outcome |
| `key`, `no-token`, `unreachable` | `upstream.auth: no token`, with the outcome | the same |
| `egress-host` | `egress-host` | the same |

- **Whose it is.** For a configured credential a refused client is the operator's and is
  logged as an error. For a tenant's it is the tenant administrator's: it is logged as a
  **warning** naming the tenant, and the text "kista's own client (its configuration)"
  (`credential.go:41`), which the licence relay stores in its result (`relay.go:181-183`), is
  not used for it. A tenant cannot raise the server's error log at will.
- The console gains a text per outcome on the upstream's last run. It has none per run class
  today.
- A key source's own error may name the backend's key. It goes to the server's log; the run,
  the cell, the relay's result and the usage result carry only the words above.

### Rotation, removal, deletion

- **The key.** The operator makes a second key and a server administrator registers it (the
  console form). The tenant's administrator registers its public key at the source beside the
  old one, moves each credential to it (`PUT` with the new `key_id`), retires the old key and
  removes it at the source. Nothing is down in between.
- **The client, the scope, the endpoint**: a `PUT`. The next token request uses them.
- **Revoking**: remove the key or the client at the source. kista holds nothing that outlives
  it but a token of at most `tenant_token_max_life`.
- **Deleting a tenant** (spec 0019): `tenant_credentials`, then `client_keys`, join `reapSteps`
  (`internal/store/tenantdelete.go:271`) beside `attestation_keys`; the fingerprints stay in
  `key_fingerprints` (`:304`). No run and no lease of their own. The keys themselves are in the
  operator's key source, and removing them is the operator's, as for channel keys.

### Events

All the tenant's, each with a fixed list of members (`internal/audit/audit.go:151-159`), listed
by `GET /api/v1/event-kinds`.

| Kind | Subject | Members |
| --- | --- | --- |
| `client_key.add` | `client-key:<id>` | `key`, `fingerprint`, `scheme`, `protection`; never the reference |
| `client_key.retire` | `client-key:<id>` | `key`, `fingerprint` |
| `credential.add`, `credential.change` | `credential:<name>` | `name`, `token_url`, `client_id`, `scope`, `audience`, `prefix`, `key`, `fingerprint`; a change adds `changed`, the names of the members that moved |
| `credential.remove` | `credential:<name>` | `name` |

A token request and a check are not events. A refused host is spec 0044's `authz.refused`.

### What the operator sees

A configured credential's `tenants` and `prefixes` were the operator's word on which tenant
talks to which source. With a tenant credential the tenant's administrator decides, and two
things follow a credential's presence: the licence relay (`relays`, `relay.go:114-116`) and
usage forwarding. So the server administrators' list shows them: `GET /api/v1/credentials`
(`internal/api/upstreams.go:595-618`) and `kista admin upstream credentials`
(`cmd/kista/admin.go:2040-2056`) gain the tenant credentials in use, each with its tenant, its
prefix, the token endpoint's host, and the upstreams that name it with whether each forwards
usage and relays licences.

### The console

On the Upstreams screen.

- **A Credentials card.** The tenant's client keys with the public key to copy; for a server
  administrator, the form that registers one. The credentials: name, prefix, client id, key,
  used by, the last check, with **Check now**. A tenant without a key reads why nothing can be
  added; a server administrator reads the form.
- **The upstream form** takes a pasted block. With `token_url` and `client_id` in it and no
  credential of the tenant covering the prefix, one submit makes three calls: `POST
  …/credentials` (the name is the upstream's when it fits the grammar, else asked for), `POST
  …/upstreams` with `credential: tenant:<name>`, `POST …/credentials/{name}/check`, and shows
  the outcome. If the second call fails, the credential stays and the form says so: a
  credential no upstream names does nothing. No compound route: the upstream's own transaction
  checks the credential under the lock.
- Otherwise the credential field is a choice: none; the tenant's credentials that cover the
  prefix typed, as `tenant:<name>`; or "a server credential", today's free text (a tenant's
  administrator cannot list those, `api.go:913`).

### The paste block of spec 0050

The block a source prints names the prefix and the key fingerprint. This spec adds two optional
members, `token_url` and `client_id`. A plain kista prints the block without them: it does not
know its readers' identity provider. A source that is also the identity provider prints them.
The block never names the credential: a name is the mirror's own.

*(Spec 0053, the plan of phase 5c, 2026-12-10)*: the block is a JSON object, `{"prefix": "https://…/<tenant>/<channel>", "keys": ["sha256:…"], "token_url": "https://…", "client_id": "…"}`, `prefix` and `keys` (the channel's active and trusted keys' fingerprints) required, `token_url` and `client_id` both or neither, any other member ignored, so Enterest's "Connect your own kista" prints what kista's New upstream form parses. *(Phase 5c-7, 2026-12-11)*: an optional `v`, the block's major version, 1 when left out and any other refused; a member that is `null` counts as left out; values are trimmed.

### The configured credentials

`upstreams.credentials` stays as it is, documented as **the server's credentials**: the
platform's identity, files mounted into the pod, a credential shared by several tenants, a
bootstrap's upstream. `key_file` stays for a provider that needs a `kid` it assigned itself or
another `aud`: the docs name which providers a tenant credential fits.

A bootstrap upstream names configured credentials only; `tenant:<name>` there is refused with
the existing message (`internal/config/bootstrap.go:559-563`). So a chart installation gets its
client key from the bootstrap, and its Enterest upstream from the three acts.

### For Enterest (a note, not part of this spec)

Enterest's own token service issues these tokens, not tresor. Read in its code, not run:

- It takes `private_key_jwt` for a service account. It tries each registered key and ignores
  `kid`. It accepts RS256 for an RSA key, `iss` and `sub` the client id, a `jti`, at most five
  minutes between `iat` and `exp`, 30 seconds of clock difference
  (`internal/tokens/clients.go:214-243`). kista's assertion fits each.
- It takes only a PKIX `PUBLIC KEY` block with nothing after it
  (`internal/clientkey/clientkey.go:38-39`): the form kista shows.
- It accepts `aud` equal to its issuer plus `/oauth2/token`, or the issuer (`clients.go:234`).
  The address it shows clients is `token_service.public_token_url`. If the two differ, every
  tenant credential is refused and there is no knob here to correct it.

What the journey needs there, as a short spec of its own in the same release:

- **A "Connect your own kista" page**: a name, the channels, the public key pasted. It creates
  the service account with `install` on them, registers the key, and prints the full block:
  prefix, key fingerprint, `token_url`, `client_id`.
- **A start-up check** that `public_token_url` is the issuer plus `/oauth2/token`.
- **A client key for a hosted tenant that mirrors a private source**: made and registered by
  Enterest (it already makes Transit keys for channels), at provisioning or on first use, and a
  decision whether it counts in the organisation's plan.
- **On the bench, still to do**: `aud` against the deployed issuer and public token URL; the
  PEM kista shows pasted as it is; a refused assertion's reason visible to the organisation.

### Forward compatibility

Nothing here is on the wire between kistas. The assertion goes to an identity provider in RFC
7523's form; the token is a Bearer header, as today. The block's two members are optional, and
a form that does not know them ignores them. Bundles carry no credential. Spec 0046 has nothing
to add.

### Data model

Two migrations in three dialects.

| Migration | Content | `min_reader` |
| --- | --- | --- |
| The tables | `client_keys` (`fingerprint` references `key_fingerprints`; an index by tenant); `tenant_credentials` (unique (tenant, name); `key_id` references `client_keys`) | **raised** |
| The column | `upstreams.credential` widened to 64 (PostgreSQL: `ALTER COLUMN … TYPE varchar(64)`; SQL Server: `ALTER COLUMN credential nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL`; SQLite: nothing, the column is `TEXT`) | not raised |

- **Why raised** (corrected in the review of PR 1). Not for the reaper: it runs only on a binary
  at the database's schema level (`Store.SchemaCurrent`, `internal/tenants/reaper.go`), so an
  older replica reaps nothing whatever `min_reader` says. The reason that holds for `client_keys`
  is the start of a deletion: an older replica that serves `DELETE tenants/{t}` writes a deletion
  record without the tenant's client keys, and the operator is never told which signer references
  to retire, while a current replica's reaper deletes the rows. The comments of migrations 0051 to
  0053 give the reaper as their reason and have the same flaw; applied migrations are not edited.
  PR 2's migration states its own reason for `tenant_credentials`. For fetching alone the raise
  was not needed: an older binary does not find `tenant:<name>` and fails closed.
- Both tables join `reapSteps` and the store suite's table list
  (`internal/store/storetest/storetest.go:260-261`).
- **Numbers** are taken at merge. This spec merges first; spec 0050's later phases renumber
  their files and their `min_reader` lines.

### Delivery

Three pull requests, each with its reviews, tests and pages. **All three land before spec
0050's phase 3.** That phase then removes the feed client's use of the registry with the feed
client; the two specs edit the same lines of `reapSteps`, the store suite's list, the ceilings,
the audit kinds and the routes, and one order avoids doing it twice. 0050's phase 4 finds the
resolver in place for its index pass.

| PR | Content | Lines, tests included |
| --- | --- | --- |
| 1 | The purpose through the four backends and the shared suite; `kubesecret`; `client_keys` (migration, store, service, three routes, `kista admin client-key`, bootstrap, events, deletion); the console's key list and form; `deploy/aws-ecs/main.tf`; the `signer` comment | about 1,800 |
| 2 | `tenant_credentials`; the resolver in both forms through five packages and their harnesses; the one rule for public and its setting; the assertion through a signer; the tenants' poster with the bounds; token sources by row; six routes with "check now"; the outcomes in runs, cells, the relay and usage; the operator's list; the ceiling; events | about 2,400 |
| 3 | The console's card and the one-submit form; the block's two members; the end-to-end case with a bench token endpoint (the harness has none: every e2e credential is `token_file`); the docs | about 1,300 |

About 5,500 lines. The comparison is merged work of the same shape: spec 0043, one table with
its API, CLI and console, was 2,031 insertions; spec 0041 was 4,545.

**As implemented, PR 1** (client keys):

- **Two migrations for the tables**, one per pull request: `0057_client_keys` creates
  `client_keys` and raises `min_reader` to 57, for the reason under "Why raised";
  `tenant_credentials` comes with PR 2 in a migration of its own.
- **The answer's extra members**: `created_at`, `retired_at` and `etag`. A retire takes
  `If-Match`, and a key has no `GET` of its own to read an `ETag` from, so each row of the list
  carries it; for the same reason the `201` has no `Location`. `credentials` is a list of the
  credentials' names, empty until PR 2.
- **A retire** takes the key's id or its fingerprint, as a channel key's does. It is refused only
  for a key retired already: the refusal "named by a credential" lands with PR 2, read in the same
  locked transaction.
- **No release is cut between PR 1 and PR 2**: a release with an always-empty `credentials` and a
  retire without the "in use" refusal would freeze both.
- **Failures of a key source** on `POST …/client-keys`: `400` for a reference not allowed or a key
  the source refuses (and any failure of a `file:` key), `503` with `Retry-After` for anything
  else, the backend's words in the log only. The channel and attestation key routes still answer
  `400` for both: making them agree is a follow-up.
- **The signer of a client key** is opened by tenant and key id (`OpenClientSigner`): the service
  reads the row, refuses a retired key and another tenant's, and answers an error that never
  carries the backend's words. A client key is never opened without its purpose: an opener that
  cannot take one is refused, where channel and attestation keys fall back to a plain open.
- **`kubesecret`'s refusal** now reads "holds channel and client keys, not attestation-signing
  keys": the words it had would be untrue.
- **The bootstrap refuses more than the text says**: a `client_key` that is the section's channel
  key or its attestation key (by fingerprint), another key's, a retired client key of the tenant,
  and (with `-adopt`) a tenant at `limits.ceilings.signing_keys` live client keys. Without these
  the plan would say `create` and the apply fail half-way.
- **The deletion record** (spec 0019) lists a tenant's client keys among the keys to retire, with
  the kind `client`.
- **The console's card is "Client keys"**, a card of its own on the Upstreams screen, not yet the
  "Credentials" card: PR 3 decides whether to fold it in, and updates `console.md` and
  `upgrading.md` with it. The Upstreams section is the tenant administrators'; an auditor reads
  the keys through the API.
- **Pages deferred** to the pull requests that make them true: `upstreams.md` (the journey),
  the three settings, the ceiling and "the server's credentials" in `configuration.md`,
  `state.md`. Until then `signing-keys.md`, `getting-started.md`, `deployment/kubernetes.md`,
  `administration/key-rotation.md` and `upgrading.md` say that nothing signs with a client key
  yet; PR 3 removes that and adds "move each credential to the new key" to the rotation.
- **The live EKS script** (`deploy/aws/recipe-live.sh`) holds a second copy of the task role's
  condition and takes the third value too.

**As implemented, PR 2** (credentials):

- **Three migrations in all** (`0057`, `0058`, `0059`), where "Data model" says two: PR 1 split the
  tables in two, and the column is the third. `0058_tenant_credentials` creates the table and raises `min_reader`
  to 58. Its reason: a client key that a credential names is not retired, and the retire reads this
  table under the lock; a replica at level 57 (PR 1's) retires without that read. No release is cut
  at level 57, so the raise locks out no released binary. `0059_upstream_credential_width` widens
  the column and keeps the level; in SQLite it is a statement that changes nothing, so the three
  dialects keep one numbering.
- **The resolver** is `credential.Resolver` (`For`, `ForTx`, `MayPublish`), over the configured
  `credential.Registry` and `credential.Tenants`, which holds the token sources. The feed client's
  field keeps the type `credential.Registry`. A run resolves its credential once for its cells; the
  run's names pass and its revocations pass resolve it once each, as a fetch at a request does.
- **The assertion is built in the key service** (`keys.Service.SignAssertion`): the claims, the
  hash and the signature are made beside the key's open, so no caller hands a client key bytes to
  sign.
- **The lock.** A credential's add, change and removal, a key's retire and an upstream's credential
  change read what guards them inside their own locked transaction. An upstream's add checks a
  tenant's credential before its transaction, where the source is read, and again inside it.
- **A `PUT`** states every member; its body may state the name, which must be the path's, and must
  state the row's `prefix`. One that changes nothing writes nothing: no version, no event, no new
  token request.
- **The ceiling's refusal** is `400`, as every other ceiling's is. PR 1's ceiling on a tenant's live
  client keys answered `409`: it answers `400` from this pull request. **A failed read of the
  database** is the API's `503`, its answer for every internal failure, never `400`. In a run it is
  a failed cell, as any store error in a cell is, and the run goes on; in the names and revocations
  passes a problem of the run; in the relay its result; usage forwarding returns it and records no
  day. Wherever a tenant reads it, its text is fixed (`credential: the credential could not be
  read`): the driver's words are in the server's log only. A failed read of the client key's row is
  the same, never "no token".
- **The request budget is the name's.** The single flight, a failure's 30 seconds and the 30 seconds
  between two checks belong to the tenant and the credential's name as well as to the row: a
  credential removed and added again does not start its back-off anew, and no sequence of writes
  buys a request that one row left alone would not make. A replica remembers at most
  `limits.ceilings.credentials` names per tenant, each until 30 seconds after its last request; a
  name beyond them is not asked for until one is free (the answer: `no-token` without `checked_at`,
  with `retry_after_seconds`). A token request runs detached from its caller, under the egress
  client's own timeout: a caller that goes away stops waiting, and the outcome is recorded all the
  same. A holder (a run) keeps no source of its own: each use takes the row's one source, so there
  are never two requests at once for one row.
- **What still costs a request per write**: in use (not at a check), a new version of a row whose
  endpoint answers tokens asks for one token with the new members. A failure is never cleared by a
  new version.
- **Check now** asks the endpoint unless it was asked for the name within 30 seconds (or a failure's
  30 seconds run); then it answers that request's outcome from memory, whatever was written since.
  A check that fails does not drop a cached token that is still valid. The answer's members beside
  `outcome`, `status` and `error`: `checked_at` (when the endpoint was asked; absent only when it
  never was), `retry_after_seconds` (present when no request was made for this check),
  `clock_skew_seconds` (only with the outcome `clock`, where the spec's example shows it beside
  `client`; positive when this server's clock is ahead), `key_state` (`retired`, `missing`,
  `changed`; only with `key`) and `host` (only with `egress-host`).
- **The token** must be printable ASCII without a space, or it is no token; an answer over the
  egress client's limit is `no-token` too.
- **The words in use**: `upstream.auth: the client is refused (<outcome>)`,
  `upstream.auth: no token (<outcome>)`, `egress-host: <host>`. A run stopped by a refused client
  records `the run failed: upstream.auth: the client is refused (<outcome>)` and the class
  `credential`. Usage forwarding with a failed read of the credential returns the error: no day is
  sent, and none is recorded as failed for it.
- **Egress at the write** checks the two hosts against `egress.hosts` and the grammar; the port,
  the deployment's own host and the addresses are the dial's, at the use. A `%` in the authority of
  `token_url` or `prefix` is refused at the write: the parser would decode it into the host.
  `http` in the dev profile is to a loopback address or `localhost`.
- **The operator's list** is a route of its own, `GET /api/v1/tenant-credentials`, for server
  administrators: in pages bounded in the database, with `?tenant=`; every credential of the live
  tenants, also one no upstream names, each with the upstreams that name it and whether an
  upstream, usage forwarding or the licence relay uses it (a paused upstream forwards and relays
  nothing; an upstream relays only when the server relays at all). `GET /api/v1/credentials` is
  unchanged. `kista admin upstream credentials` prints it as a second table.
- **Logs**: a tenant credential's failure is one warning a run and one a usage pass, naming the
  tenant; the token source's own lines name the tenant too.
- **The key service** opens a client key's signer only for `SignAssertion`: the open is not
  exported.
- **Pages**: `upstreams.md` (the server's and a tenant's credentials, the settings, check now, the
  failures), `configuration.md`, `api.md`, `signing-keys.md`, `administration/key-rotation.md`
  (each credential moved to the new key), `administration/commands.md`, `access.md`,
  `security.md`, `observability.md`, `administration/upgrading.md`, and the two install pages
  (the setting for an own kista). They say that credentials are written over the API and that the
  console's card is not in this build. `upstreams.md` names which identity providers fit by the
  rule (`private_key_jwt` with `aud` equal to the token endpoint, the key found by a `kid` the
  client chooses or by trying the registered keys).

**For PR 3**:

- The console's **Credentials card** and the **one-submit upstream form**: three calls (the
  credential, the upstream, the check), showing the check's `checked_at` and
  `retry_after_seconds` ("checked N seconds ago; asked again in M").
- **"The last check" on the card**: a check is no event and no read-back member carries it, so the
  card can show the check of this session only. If it is to show a stored one, that is a member of
  the credential's answer, to decide before the API freezes.
- **A text per outcome on an upstream's last run** (the run's reason and the cells' details carry
  the outcome in brackets).
- The **server console's Credentials screen** reading `GET /api/v1/tenant-credentials` beside the
  configured credentials.
- The paste block's `token_url` and `client_id`.
- The end-to-end case with a bench token endpoint.
- `console.md`, the journey through the console, and the removal of the "console's card is not in
  this build" sentences (`upstreams.md`, `signing-keys.md`).
- What PR 1 deferred to PR 3: folding the Client keys card into Credentials, `console.md` and
  `upgrading.md` with it.
- `state.md`, which the spec's Pages list names: it lists no credential's state today (nor a
  configured credential's token cache); decide whether the per-replica token sources belong there.

**Deploy recipes.** `deploy/aws-ecs/main.tf:373-379` allows `kms:Sign` only on keys tagged
`channel-signing` or `attestation-signing`: `client-assertion` becomes the third value. The
Azure recipe grants per key it creates: a client key the operator adds needs the same grant and
the tag. The GCP recipe grants on the key ring: a key added to the ring needs its label only.
Their pages say so. The helm chart needs no values change: `bootstrap` passes through.

**Pages**: `getting-started.md` and `deployment/kubernetes.md` (the client key at install, the
setting for an own kista); `deployment/aws.md`, `azure.md`, `gcp.md` (the purposes);
`upstreams.md` (Private upstreams, the journey); `signing-keys.md` and `attachments.md` (where
they say "channel keys only" and what `signing_keys` counts); `administration/key-rotation.md`;
`administration/commands.md`; `configuration.md` (the three settings, the ceiling, the
bootstrap, the server's credentials); `api.md`; `console.md`; `access.md` (what an auditor
reads); `state.md`; `security.md`; `observability.md`.

## Security

- **No secret at rest.** No row, answer, event or log holds one. The private key never leaves
  its key source.
- **A key source now signs something an outsider partly chose.** An assertion holds the
  tenant's `client_id` and `token_url`. It is a JWT, and its digest cannot be made to equal a
  chosen extension body's; the key is a client key and nothing else, by its purpose and the
  fingerprint registry.
- **Pointing kista at a key is a server administrator's act.** A tenant's administrator names
  no reference, so cannot make kista sign with another tenant's key or probe a key source. A
  credential's `key_id` must be a key of its own tenant.
- **One key, one tenant, one audience.** Two tenants never share a key, so a tenant that names
  another's client id signs with its own key and is refused. `aud` is the endpoint posted to,
  so an endpoint that receives an assertion cannot use it at another.
- **Server-side requests.** The new capability is the one named above, bounded as an issuer's
  or an upstream's URL is. With `egress.allow_loopback_http` in the dev profile it reaches the
  server's loopback over `http`, as an issuer's URL does there.
- **The answer is untrusted**: size, life and the code are bounded; the back-off cannot be
  reset by rewriting the row.
- **Where the token goes.** Only to an upstream of the same tenant whose prefix is under the
  credential's, on a host egress allows, never on a redirect. `tenant:<name>` carries no
  tenant: it is resolved inside the upstream's own.
- **Who decides now.** A tenant's administrator alone starts a licence relay from, and usage
  forwarding to, any host egress allows. That is the intent. The operator keeps the view of it
  (above) and the host list.
- **Public.** With the setting off, content fetched with a tenant credential is not served to
  anonymous callers. That is a guard against an accident, not a boundary: an administrator who
  can fetch a private file can publish it as an own build. With the setting on, **the mirror
  re-publishes a source's private content when its administrator chooses so**. The token's
  holder is the organisation itself, and what its licence with the source allows is between
  the two. A hosted service leaves it off: there a tenant would publish from the operator's
  address.
- **Fail closed.** No row, a retired key, a key that changed in its source, a wrong purpose, a
  refused host: no token, no fetch, nothing published. A database error is reported as one.
- **`kubesecret`** holds a client key at its own, weakest tier, shown to server administrators
  and in the key's event.

## Testing

- **Key sources**: the purpose in the shared suite (`internal/keysource/sourcetest`);
  `kubesecret` opens `client-assertion` and refuses `attestation-signing` with today's words.
- **Store suite, three dialects**: both tables; uniqueness; the fingerprint registry across the
  three kinds of key; the widened column; `min_reader`; removal refused while used; tenant
  deletion.
- **Client keys**: who adds, who retires; the same key twice; retire refused while named; the
  set's ceiling; the bootstrap's plan and apply; `signer_ref` and `protection` hidden from a
  tenant's administrator; the PEM's exact form.
- **Credentials**: the API by role; `If-Match`; unknown members; each row of the grammar table
  (a query, a fragment, `..`, a space, a control character, each length); a `prefix` in a
  `PUT`; the ceiling; `key_id` defaulted and required; another tenant's key; the events'
  members.
- **The lock**: an upstream's add racing a credential's `DELETE`; a key's retire racing a `PUT`
  that names it.
- **The resolver**: each row of the parse table; a bare name and `tenant:` of the same name; a
  row of another tenant; an uncovered prefix; a database error not reported as "not
  configured"; the four users each with a tenant credential; a feed refused one, at add and at
  a pass.
- **Public**: with the setting off and on, each of the three places: an upstream's write, a
  run of an upstream stored public, "make public" for a release; a configured and a `bundle:`
  name unchanged.
- **Tokens**, against a fake endpoint: the assertion verified with the stored public key;
  `aud`, `kid`, `iss`, `sub`, a `jti` never twice; a token over the size; `expires_in` over the
  life; an error code over 64 bytes; a row rewritten N times making one request per back-off
  window; a source replaced on a new version, dropped when its row is gone.
- **Check now and the outcomes**: each row of the table, `clock` by a `Date` header; the same
  outcomes on a run, a lazy cell, the relay and usage; the log level and words for a tenant's
  refused client.
- **Egress**: `token_url` off `egress.hosts` at the write (`400 egress-host`, audited) and at
  the use; a redirect not followed; the deployment's own host; `http` outside dev.
- **The operator's list**: tenant credentials with their upstreams, usage and relay.
- **Console**: the card for a tenant's administrator and for a server administrator; a block
  with and without the two members; the three calls; the second call failing.
- **End to end with DuckDB**, in the dev profile (the bench endpoint is `http` on loopback and
  must not be either kista's own host): kista A holds a private channel and trusts the bench
  endpoint's tokens; the endpoint checks `private_key_jwt`. Kista B starts with
  `bootstrap.client_key`. Then, as a tenant's administrator only: the public key read, the
  block pasted, one submit; B mirrors, and `INSTALL` from B works. Once more with the setting
  on and a public channel, anonymously.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0009 | phase 3: a credential is also a tenant's row, named `tenant:<name>`; one rule for public; the configured ones are the server's |
| 0004, 0011 | a third key purpose, `client-assertion`; a signer signs an assertion's digest |
| 0026 | `kubesecret` opens channel and client keys; open question 4 stands for attestation keys |
| 0024 | the bootstrap takes `client_key` |
| 0038 | the ceiling `credentials`; `signing_keys` applies to a third set |
| 0040 | an auditor reads client keys and credentials |
| 0044 | a tenant credential's token endpoint is a host `egress.hosts` checks |
| 0019 | the two tables |
| 0050 | "Connecting an own kista" is the three acts; the block gains `token_url` and `client_id`; its phases 3 and later come after this spec and renumber |

## Alternatives considered

- **A stored client secret.** kista's database holds no secret; its key sources sign and do not
  store. A secret needs a sealing key and a secret store with a backend per vault.
- **A static bearer token in the row.** The same, and it does not expire.
- **The server's file only.** Today's seven acts and a restart. It stays for the server's own.
- **A key per credential, set by a server administrator** (draft 0048): the operator in every
  connection.
- **One client key for the whole server.** A tenant could name another tenant's client id and
  token URL and be signed for it; RFC 7523 has no claim to tell them apart.
- **A tenant's administrator naming the signer reference.** It aims kista at any key its
  sources allow.
- **kista making the key itself**, in a key source the operator names. It needs a `Create` on
  the backends and a wider policy for kista there; `signer.GenerateKeyFile`
  (`internal/signer/file.go:154-157`) writes to one replica's disk. The key at install reaches
  the same journey without it.
- **The tenant's attestation key signing assertions.** One key would hold two roles.
- **A bare name with an order** (draft 0048): a rule for a name taken later and a `shadowed`
  state.
- **`allow_public` on the row.** The tenant's administrator would decide what the operator of a
  hosted server must. One setting says which kind of server this is.
- **`assertion_audience`, or the issuer as `aud`.** See the decision.
- **A list of prefixes; a prefix that changes.** A second source is a second credential.
- **A compound route for a credential and its upstream.** Nothing needs the two to be atomic.
- **A message between replicas to drop a token.** Each replica reads the row's version when it
  resolves.

## Open questions for the owner

None.

## Follow-ups

- A tenant credential named by a bootstrap upstream.
- Key creation by kista in a named key source.
- "Move every credential to this key" for a rotation.
- A pasted secret, with a secret store behind an interface, if a provider that takes no key
  must be reached by a tenant alone.
- Federation at the source (a workload identity in place of a key), when Enterest offers it.
