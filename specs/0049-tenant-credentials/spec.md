# Spec 0049: A tenant's credentials: a private upstream connected without the server's file

- **Status**: draft
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

A private upstream needs a token. Today the credential that obtains it is an entry of the
server's configuration file, read at start. This spec adds a second place: a **tenant
credential**, a row a tenant's administrator writes through the API and the console. It is an
OAuth 2.0 `client_credentials` login with one client authentication, `private_key_jwt`: the row
holds **no secret**. It names a **client key** of the tenant, an RSA key in one of the server's
key sources, which signs the assertion. A server administrator registers that key once per
tenant; after that the tenant's administrator creates, changes and removes credentials alone,
and connects upstreams with them.

An upstream names a tenant credential as `tenant:<name>`. A configured credential keeps its
bare name, so the two never collide. The configured credentials stay, for what is the server's
own. It ships in `v0.2.0`.

### Decisions (2026-12-03)

The owner's:

- A key instead of a secret: no client secret and no static token is stored for a tenant.
- The key is set up by a server administrator, as every key in kista is; the `kubesecret` key
  source opens a key for this purpose.
- No `allow_public` and no `assertion_audience` on a tenant credential.
- Provenance says `tenant:<name>`.
- The configured credentials stay.

Taken in this draft, for the owner to confirm (see "Open questions"):

- The key belongs to the **tenant**, not to one credential, so the server administrator's step
  is once per tenant.
- `tenant:<name>` is also what the upstream itself stores, not only the provenance.
- A credential covers **one** prefix.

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
- **So connecting an own kista still needs the operator twice.** Spec 0050 leaves two manual
  steps ("Connecting an own kista"); the first is this credential.
- **The kinds in the file fit the server, not a tenant.** `azure` lends the platform's
  identity; `file`, `key_file`, `secret` and `token_file` name paths on the server's disk or its
  environment (`internal/credential/credential.go:248-299`). None can be a row a tenant writes.
- **`private_key_jwt` exists, with a key file.** The assertion is built and signed in process
  from a PEM or ZITADEL JSON file (`readKey` and `sign`, `:463-515`). A key source is not
  involved.
- **A key source opens two purposes** (`internal/keysource/keysource.go:31-34`), and
  `kubesecret` refuses all but channel keys
  (`internal/keysource/kubesecret/kubesecret.go:114-116`, spec 0026's open question 4).

## Design

### Who does what

| Step | Who | How often |
| --- | --- | --- |
| A key source is configured | the server's operator | once per server; it is there for channel keys |
| A client key is registered for the tenant | a server administrator | once per tenant, and once more per key rotation |
| The public key is registered at the source's identity provider | the tenant's administrator | once per key and client |
| A credential is created, changed, removed | the tenant's administrator | at will |
| An upstream is added with `credential: tenant:<name>` | the tenant's administrator | at will |
| A host is put on `egress.hosts`, where it is enforced | the server's operator | as for an upstream's host today (spec 0044) |

The one step that stays with the server is **pointing kista at a key**. That is the existing
rule for channel and attestation keys (`internal/keys/keys.go:68-71`,
`internal/keys/attestation.go:54-57`), and this spec keeps it. Three ways cover the step without
a person at a shell:

- `kista admin client-key add <tenant> <signer reference>` (`kista admin` runs on the server
  with the server's rights, `cmd/kista/admin.go:337-342`);
- the bootstrap: `bootstrap.client_key: <signer reference>`, beside `attestation_key`
  (`internal/config/bootstrap.go:27`, `internal/bootstrap/bootstrap.go:555-556`), so a chart
  installation has the key from its first start;
- the API, by a server administrator. A hosted service calls it when it provisions a tenant.

With one of these done, a tenant's administrator finishes a connection alone.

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
  (`internal/store/tenantdelete.go:304`).
- **Registered as an attestation key is** (`AddAttestation`, `internal/keys/attestation.go:54`):
  opened for its purpose, checked (`extfile.CheckKey`), probed with a signature, its public key
  stored. At every later open the source's public key must be the stored one.
- **No `trusted` and `active`.** A credential names the key it signs with, so nothing needs
  "the active one". A key is live or retired. A retired key signs nothing.
- **`kubesecret`.** `Source.Open` today refuses every purpose but `channel-signing`
  (`kubesecret.go:114-116`). It will accept `channel-signing` and `client-assertion`, and keep
  refusing `attestation-signing`; `TestAttestationRefused` (`kubesecret_test.go:482`) stays, and
  a case for the new purpose is added. The reason: a client key lets kista read what one client
  may install, less than a channel key allows, and the same key as `key_file` is already a file
  in the pod. The protection tier is shown as for any key (`keysource.go:36-49`).
- **The ceiling** is `limits.ceilings.signing_keys`, which already counts a channel's and a
  tenant's non-retired keys (`internal/store/ceilings.go:19`, `:56-57`).

```text
GET   /api/v1/tenants/{t}/client-keys                tenant administrators, auditors
POST  /api/v1/tenants/{t}/client-keys   {"signer"}   server administrators
POST  /api/v1/tenants/{t}/client-keys/{id}/retire    tenant administrators (If-Match)
```

- The answer carries the id, the fingerprint, the public key in PEM, the source's scheme and
  protection, and the credentials that name it. `signer_ref` is shown to server administrators
  only, as a channel key's is.
- Retiring is refused (`409`, naming them) while a credential names the key.
- CLI: `kista admin client-key add|list|retire <tenant> …`. `kista admin key check -signer`
  (`cmd/kista/admin.go:959-971`) gains `-purpose`, so an operator can check a key for this role
  before registering it.

### A credential

```text
tenant_credentials
  id, tenant_id (fk tenants), name ([a-z][a-z0-9-]{0,31}; unique per tenant),
  token_url, client_id, scope NULL, audience NULL,
  prefix (the https prefix its token is sent to),
  key_id (fk client_keys),
  version, created_at, created_by, changed_at, changed_by
```

- **Nothing in it is a secret.** kista's database holds none today, and this keeps it so:
  nothing to encrypt, nothing to leak in a dump or an event.
- **The members** are the `client_credentials` members of a configured credential
  (`internal/config/upstreams.go:66-69`) without the server's own: no `kind`, no `client_auth`,
  no file, no `allow`, no `tenants`, no `allow_public`, no `assertion_audience`.
- **`token_url`**: an `https` URL without user info, as the configuration requires (`:162-166`).
  `http` to a loopback address is taken only in the dev profile with
  `egress.allow_loopback_http`, as there.
- **`prefix`**: an `https` prefix without user info, query, fragment or `..` (`httpsPrefix`,
  `:242-246`). One per credential: every channel of one source tenant is under one prefix.
- **`key_id`**: one of this tenant's live client keys. Left out, it is the tenant's only live
  key; with two live keys it must be named.
- **The assertion** is the one a `key_file` credential sends (`sign`,
  `internal/credential/credential.go:499-515`): RS256, `iss` and `sub` the client id, a minute's
  life, a fresh `jti`. Two things differ. `aud` is always `token_url` (what `key_file` does
  without `assertion_audience`, `:270-273`). `kid` is the key's fingerprint, the 64 hex digits
  of `extfile.Fingerprint` (`internal/extfile/keys.go:125-134`). The signature is asked of the
  key source: it signs a SHA-256 digest with PKCS#1 v1.5 (`keysource.Handle.Sign`,
  `keysource.go:86-88`), which is RS256, and the common contract verifies it (`:245`).

```text
GET, POST         /api/v1/tenants/{t}/credentials          tenant administrators; GET: auditors too
GET, PUT, DELETE  /api/v1/tenants/{t}/credentials/{name}   PUT, DELETE: If-Match
```

- **Rights**: `pathAdmin` on the tenant, or a server administrator
  (`internal/api/api.go:558`); reads also for auditors (`audited`, `:653`, spec 0040). They are
  management routes (`m`, `mb`, `:651-657`): a fresh token, unknown members refused.
- **`PUT` states every member.** There is no rename: the name is what upstreams hold.
- **A change that would leave an upstream uncovered** (another `prefix`) is refused, `409`,
  naming the upstreams.
- **`DELETE`** is refused, `409`, naming them, while an upstream names the credential. Writes
  take the tenant's upstream lock (`store.TenantUpstreamLock`,
  `internal/upstream/upstream.go:319`), so an upstream and its credential change in order.
- **Read back**: every member, the key's fingerprint and public key, and `used_by`.
- **A ceiling**, `limits.ceilings.credentials`, default 20, declared as the others
  (`internal/config/limits.go:32-54`, `internal/store/ceilings.go:47`).
- CLI: `kista admin credential add|set|show|list|remove <tenant> <name> -token-url … -client-id
  … -prefix … [-scope …] [-audience …] [-key <id>]`. It is the operator's tool; a tenant's
  administrator uses the console or the API. `kista admin upstream credentials`
  (`cmd/kista/admin.go:2040-2056`) keeps listing the configured ones.

### How an upstream names one, and which wins

An upstream's `credential` is one string (`internal/store/upstreams.go:83`).

| Value | Means |
| --- | --- |
| `<name>` | the configured credential, as today |
| `tenant:<name>` | this tenant's credential |
| `bundle:<prefix>` | the pseudo-credential of a bundle cell (spec 0014), never set on an upstream |

- **No collision, so no order.** A configured name is `[a-z][a-z0-9-]{0,31}`
  (`internal/config/upstreams.go:130`, `sinkName`) and never holds a colon, which is what
  `bundle:` already relies on (`credential.BundleCredential`,
  `internal/credential/credential.go:186-188`). A tenant's row cannot shadow a configured
  credential, and the configuration cannot take a tenant's name.
- **One resolver in place of the map.** `For(name, tenant, prefix)` (`:121-130`) is asked by:

  | User | Where | With a tenant credential |
  | --- | --- | --- |
  | An upstream's add, credential change and "make public" | `checkCredential`, `internal/upstream/upstream.go:441-453`, `:762` | resolved; public refused (below) |
  | A run, a lazy and a pull-through fetch, and spec 0050's index pass | `Service.token`, `internal/upstream/run.go:901-921` | resolved |
  | The licence relay | `internal/licenses/relay.go:175` | resolved |
  | Usage forwarding | `internal/usage/forward.go:141` | resolved |
  | The feed client | `internal/attachment/client.go:148`, `:707` | not offered: spec 0050 removes it |

  For `tenant:<name>` the resolver reads the tenant's row and checks that its `prefix` covers
  the upstream's (`upspec.Covers`, `internal/upstream/upspec`), the rule a configured one has.
  A missing row or an uncovered prefix is the same answer as today: "credential … is not one
  this upstream may use" at a write, `upstream.auth: the credential is not configured for this
  upstream` at a fetch (`run.go:907-909`).
- **Tokens** are cached as today (`clientCredentials.token`, `credential.go:317-360`): per
  replica, until a minute before the end, one request at a time, a failure given back for 30
  seconds, a refused token forgotten once. A replica keeps one token source per (row, version):
  any change of the row drops its token.
- **Never public.** What a credential brings is private unless the credential allows public
  releases (`run.go:762-765`, `release.MayPublish`, `internal/app/app.go:368-374`). A
  `tenant:` name is not in the configured map, so the answer is no, with no new code: a public
  upstream is refused the credential, and a release it brought cannot be made public. An
  operator who wants such content public keeps that credential in the file, with
  `allow_public`.
- **Provenance** follows: a release's `credential` member (`run.go:771-773`) is
  `tenant:<name>`, and so are `upstream.add` and `upstream.change`. A bundle export marks such a
  cell authenticated as it does today (`internal/upstream/export.go:795`).
- **The column** `upstreams.credential` is 32 characters wide in PostgreSQL and SQL Server
  (`migrations/postgres/0012_upstream_credential.sql`). It is widened to 64.

### Where a request and a token may go

A tenant's administrator chooses two addresses. Both are bounded by what bounds every URL a
tenant gives.

| Address | Bound |
| --- | --- |
| `token_url`: kista posts the assertion there | `https`; the tenants' egress client (`app.Egress`, `internal/app/egress.go:22-24`): its address rules, port 443 or a port of `egress.allow`, never this deployment's own host (`internal/egress/client.go:198-224`), no redirect (`:110`), and `egress.hosts` when enforced |
| `prefix`: the token is sent under it | the upstream's own checks, unchanged: `egress.hosts` at add and at every run (`upstream.go:196`, `run.go:299`, `pull.go:397`, `relay.go:172`, `forward.go:143`); and `covers` |

- **Not the configured credentials' client.** Those post through a client without the host list
  and with the credential's own `allow` (`app.go:407`): their endpoints are the operator's.
  A tenant credential has no `allow` and gets the tenants' client.
- **Checked at the write and at the use.** A `token_url` or `prefix` on a host off
  `egress.hosts` is `400 egress-host` at the write, audited as spec 0044's
  (`internal/api/manage.go:104-111`); at a token request the dial decides again. The start-up
  warning about stored hosts off the list (`warnEgressHosts`, `egress.go:42-87`) reads the
  credentials' token URLs too.
- **What is posted** is an assertion whose `aud` is that endpoint, valid a minute, useless
  elsewhere. **What comes back** is never shown: a failure is a status and an OAuth error code
  (`credential.go:399-403`, `errCode`), so the endpoint is no reader of an internal address.
- **No server identity is lent.** A row has no kind that uses the platform's identity, a file
  or the environment.

### Failures

By their existing words (spec 0009). One differs in whose it is.

| What | Seen as |
| --- | --- |
| No row, or the prefix not covered | `upstream.auth: the credential is not configured for this upstream` |
| The key retired, gone from its source, or no longer the stored key | `upstream.auth: no token`; a retired key shows in the key list, a source's failure in the server's log |
| The token endpoint fails or answers no token | `upstream.auth: no token` |
| The identity provider refuses the client (`invalid_client`) | the run fails with the class `credential` (`run.go:890-891`); a lazy cell says `upstream.auth: kista's client is refused` (`pull.go:447-450`) |
| A host off `egress.hosts` | `egress-host` |

For a configured credential a refused client is the operator's matter and is logged as an
error. For a tenant's it is the tenant administrator's: the console's text for the class says
to check the client id and that the public key is registered there.

### Rotation, removal, deletion

- **The key.** A server administrator registers a second key. The tenant's administrator
  registers its public key at the identity provider beside the old one, moves each credential to
  it (`PUT` with the new `key_id`), then retires the old key and removes it at the provider.
  Nothing is down in between.
- **The client, the scope, the endpoint**: a `PUT`. The next token request uses them.
- **Revoking**: remove the key or the client at the identity provider. kista holds nothing that
  outlives it but a token of at most its own lifetime.
- **Removing a credential or retiring a key in use** is refused, as above.
- **Deleting a tenant** (spec 0019): `tenant_credentials`, then `client_keys`, join `reapSteps`
  (`internal/store/tenantdelete.go:271`) beside `attestation_keys`; the fingerprints stay in
  `key_fingerprints` (`:304`). There is no run and no lease of their own. The keys themselves
  are in the operator's key source, and removing them is the operator's, as for channel keys.

### Events

All the tenant's, with their members declared (`internal/audit/audit.go:151-159`) and listed by
`GET /api/v1/event-kinds`.

| Kind | Subject | Members |
| --- | --- | --- |
| `client_key.add` | `client-key:<id>` | `key`, `fingerprint`, `scheme`, `protection`; never the reference |
| `client_key.retire` | `client-key:<id>` | `key`, `fingerprint` |
| `credential.add` | `credential:<name>` | every member, the key's fingerprint |
| `credential.change` | `credential:<name>` | the members that changed, old and new: none is secret |
| `credential.remove` | `credential:<name>` | `name` |

A token request is not an event. A refused host is spec 0044's `authz.refused`.

### The console

Short, on the Upstreams screen.

- A **Credentials** card: the list (name, prefix, client id, key fingerprint, used by), the
  form, and per key the public key to copy with one line on where it goes. Without a client
  key the card says so, and that a server administrator registers one.
- **The upstream form's credential field** becomes a choice: none; the tenant's credentials
  whose `prefix` covers the prefix typed, shown as `tenant:<name>`; or "a server credential",
  the free text of today (a tenant's administrator cannot list those, `api.go:913`). An
  upstream's page links its tenant credential.

### The paste block of spec 0050

The block a source prints names the prefix, the key fingerprint and "the name a credential must
cover". It does **not** name the credential: a name is the mirror's own. It prints the prefix as
the credential's `prefix`; the mirror's form offers the credentials that cover it, or a new one
with the prefix filled in. The token endpoint and the client id come from the source's identity
provider, not from the block.

Spec 0050's "Connecting an own kista" then reads: a client key for the tenant (once, the
server's); a credential; an upstream.

### The configured credentials

`upstreams.credentials` stays as it is, documented as **the server's credentials**: the
platform's identity, files mounted into the pod, a credential shared by several tenants, and the
one place where `allow_public` is decided. `key_file` stays for an identity provider key that
no key source holds.

### What Enterest must offer (a note, not part of this spec)

Enterest's own token service issues these tokens, not tresor (Enterest spec 0005, "Service
accounts"). Its spec 0008, part 1d, marked implemented, already takes `private_key_jwt` for a
service account: a registered PEM public key (RSA of 2,048 bits or more), an assertion in RS256
with `iss` and `sub` the client id, `aud` the token endpoint's URL or the issuer, at most five
minutes of life, a `jti` used once. kista's assertion fits each point. To verify on the bench,
none of it confirmed here:

- that `aud` equal to the URL kista posts to is accepted when the token service has a public and
  an inner address (`token_service.public_token_url`);
- how the key is chosen: by `kid`, by Enterest's thumbprint, or by trying the registered keys;
  and that a PKIX `PUBLIC KEY` PEM is taken;
- that a service account's page shows what the credential's form asks for: the token endpoint,
  the client id, the prefix.

A registered key there may expire after a year at most: a reminder belongs to Enterest.

### Forward compatibility

Nothing here is on the wire between kistas. The assertion goes to an identity provider in RFC
7523's form; the token is a Bearer header, as today. The new API members are read by the
console of the same build. Bundles carry no credential. Spec 0046 has nothing to add.

### Data model

Two migrations in three dialects, numbered at merge.

| Table | Content |
| --- | --- |
| `client_keys` | as above; `fingerprint` references `key_fingerprints`; an index by tenant |
| `tenant_credentials` | as above; unique (tenant, name); `key_id` references `client_keys` |
| `upstreams` | `credential` widened to 64 (PostgreSQL: `ALTER COLUMN … TYPE varchar(64)`; SQL Server: `ALTER COLUMN credential nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL`; SQLite: nothing, the column is `TEXT`) |

- Both tables join `reapSteps` and the store suite's table list
  (`internal/store/storetest/storetest.go:261`).
- **No `min_reader`.** An older binary does not find `tenant:<name>` in its map and fails closed
  with "not configured": it fetches nothing and publishes nothing. No released kista exists.
- The bootstrap gains `client_key`, planned and applied as `attestation_key` is.

### Delivery

Two pull requests, each with its reviews, tests and docs pages.

| PR | Content | Lines, tests included |
| --- | --- | --- |
| 1 | The purpose, `kubesecret`, `client_keys` (store, service, API, CLI, bootstrap, events, tenant deletion), `key check -purpose` | about 900 |
| 2 | `tenant_credentials`, the resolver, the assertion through a key source, the egress checks, the API and CLI, the console card and form, the ceiling, the end-to-end case | about 1,700 |

Pages: `upstreams.md` (Private upstreams), `signing-keys.md`, `configuration.md` (the server's
credentials, the ceiling, the bootstrap), `api.md`, `console.md`, `security.md`,
`observability.md` (events), `administration/commands.md`, `deployment/kubernetes.md`.

It does not depend on spec 0050's phases. If it lands before 0050's phase 3, the feed client
keeps the configured map only.

## Security

- **No secret at rest.** No row, answer, event or log holds one. The private key never leaves
  its key source; kista asks for signatures over assertions it built itself.
- **Pointing kista at a key is a server administrator's act.** A tenant's administrator names
  no reference, so cannot make kista sign with another tenant's key or probe a key source. A
  credential's `key_id` must be a key of its own tenant.
- **One key, one role, one tenant.** A client key is never a channel or attestation key. Two
  tenants never share one, so a tenant that names another's client id signs with its own key and
  is refused by the identity provider.
- **Server-side requests.** `token_url` is the new address a tenant's administrator gives. It is
  bounded as an issuer's or an upstream's URL: `https`, the address rules, `egress.hosts`, no
  redirect, and no body of the answer shown.
- **Where the token goes.** Only to an upstream of the same tenant whose prefix is under the
  credential's, on a host egress allows, never on a redirect. The token is the tenant's own
  client's: the tenant's administrator registered the key for it.
- **Never public.** Content fetched with a tenant credential cannot be served to anonymous
  callers. Only the operator's file can allow that.
- **Fail closed.** No row, a retired key, a key that changed in its source, a wrong purpose, a
  refused host: no token, no fetch, nothing published.
- **What a caller learns.** The routes answer tenant administrators and auditors. Another
  tenant's credential has no name here: the reference is resolved inside the upstream's tenant.
- **`kubesecret`** holds a client key at its own, weakest tier, shown in the key's row and its
  event.

## Testing

- **Key sources**: the purpose in the shared suite (`internal/keysource/sourcetest`): a key
  without the marker refused where a source has markers; `kubesecret` opens `client-assertion`
  and still refuses `attestation-signing`.
- **Store suite, three dialects**: both tables; uniqueness; the fingerprint registry across the
  three kinds of key; the widened column holding `tenant:` and a 32-character name; removal
  refused while used; tenant deletion.
- **Client keys**: who adds and who retires; a key registered twice; retire refused while
  named; the ceiling; the bootstrap's plan and apply.
- **Credentials**: the API by role (an extension's administrator and a publisher refused, an
  auditor reads); `If-Match`; unknown members; each member's grammar; the ceiling; `key_id`
  defaulted and required; another tenant's key refused; a `prefix` change that uncovers an
  upstream; the events.
- **The resolver**: a bare name and `tenant:` of the same name side by side; a row of another
  tenant; an uncovered prefix; the four users (run, lazy and pull-through fetch, licence relay,
  usage) each with a tenant credential.
- **Tokens**, against a fake endpoint: the assertion verified with the stored public key;
  `aud`, `kid`, `iss`, `sub`, a `jti` never twice; a row change dropping the cached token; a
  retired key; a source whose key changed; `invalid_client` giving the class `credential`.
- **Egress**: `token_url` off `egress.hosts` at the write (`400 egress-host`, audited) and at
  the use; a redirect not followed; this deployment's own host; `http` outside dev.
- **Visibility**: a public upstream refused a tenant credential; "make public" refused for the
  upstream and for a release it brought.
- **Console**: the card, the public key to copy, the form's choice.
- **End to end with DuckDB**: kista A holds a private channel and a bench token endpoint that
  checks `private_key_jwt`. On kista B a client key is registered from a file source; then, as a
  tenant's administrator only, a credential and an upstream are created through the API; B
  mirrors, and `INSTALL` from B works with a token. With spec 0050's phase 4 the same case
  carries the index.

## Changes to earlier specs

| Spec | Amended |
| --- | --- |
| 0009 | phase 3: a credential is also a tenant's row, named `tenant:<name>`; the configured ones are the server's |
| 0004, 0011 | a third key purpose, `client-assertion` |
| 0026 | `kubesecret` opens channel and client keys; open question 4 stands for attestation keys |
| 0024 | the bootstrap takes `client_key` |
| 0038 | the ceiling `credentials`; `signing_keys` counts client keys |
| 0040 | an auditor reads client keys and credentials |
| 0044 | a tenant credential's token endpoint is a host `egress.hosts` checks, and is in the start-up warning |
| 0019 | the two tables |
| 0050 | "Connecting an own kista", step 1; the paste block names the prefix, not a credential |

## Alternatives considered

- **A stored client secret.** kista's database holds no secret; its key sources sign and do not
  store. A secret needs a sealing key and a secret store behind an interface with a backend per
  vault: a mechanism of its own.
- **A static bearer token in the row.** The same, and worse: it does not expire, and whoever
  reads the database installs as the tenant.
- **The server's file only.** Today's state: every connection is an edit and a restart by the
  operator. It stays for the server's own credentials.
- **A key per credential, set by a server administrator** (draft 0048). The operator is then
  needed for every credential, not once per tenant.
- **One client key for the whole server.** A tenant could name another tenant's client id and be
  signed for it.
- **A tenant's administrator naming the signer reference.** It aims kista at any key its sources
  allow.
- **The tenant's attestation key signing assertions.** One key would hold two roles.
- **A bare name with an order** (the configured one first, then the tenant's; draft 0048). It
  needs a rule for a name taken later and a `shadowed` state; a prefix needs neither.
- **`allow_public` and `assertion_audience` on the row.** Decided against: the first is the
  operator's control, the second a knob no known provider needs when `aud` is the endpoint.
- **A list of prefixes.** One covers a source tenant's channels; a second source is a second
  credential.

## Open questions for the owner

1. **A key per tenant, registered once** (this draft), or per credential? Recommended: per
   tenant. It is what lets a tenant's administrator work alone afterwards.
2. **May a tenant's administrator do the key step too?** Not safely by naming a key. The
   smallest variant that would allow it: the operator names, once per server, a key source in
   which kista may **create** keys (`upstreams.client_keys.source`), and `POST …/client-keys`
   without a reference, by a tenant's administrator, makes one under a name kista chooses. It
   needs a `Create` on the key source's backend (Vault Transit first; today no backend creates a
   key, and `signer.GenerateKeyFile`, `internal/signer/file.go:154-157`, writes to one
   replica's disk) and a wider policy for kista in that source. About 500 lines. Recommended:
   not in `v0.2.0`. The bootstrap covers an own kista, and a hosted service registers the key
   when it provisions the tenant.
3. **`tenant:<name>` on the upstream itself**, not only in the provenance? Recommended: yes. It
   removes the collision question, and costs one widened column.
4. **Always private.** With no `allow_public`, an own kista that mirrors its Enterest tenant
   with a tenant credential cannot serve that content anonymously inside its network; its nodes
   install with a token, or the operator keeps a configured credential. Recommended: keep it so.
5. **One prefix per credential.** Recommended: yes.

## Follow-ups

- Key creation by kista in a named key source (question 2).
- A "check now" action on a credential: one token request, the outcome's class in the answer.
- A tenant credential named by a bootstrap upstream (it names configured ones only,
  `internal/config/bootstrap.go:559-569`).
- A pasted secret, with a secret store behind an interface, if an identity provider that takes
  no key must be reached by a tenant alone.
