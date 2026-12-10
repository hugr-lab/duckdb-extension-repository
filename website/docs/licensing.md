---
title: Licensing
---

# Licensing

A paid extension checks, on the user's machine, that its organisation holds a **licence** for it.
kista keeps the organisation's licences and serves them to its users from the channel they install
from. kista issues nothing: a licence is signed by the issuer that sells the extension (Enterest),
and kista stores only licences that verify against a key the extension's own builds declare.

The design reasoning is in
[spec 0012](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0012-licensing/spec.md)
and, for the keys, [spec 0021](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0021-licence-keys/spec.md).
This page covers what kista does today: licences in a tenant and the server's licence rows, the
relay from upstreams, the routes an extension's SDK reads, the usage reports it sends, and the C++
SDK an extension embeds.

## The licence

A licence is a small signed token (a JWS, `typ` `kista-license+jwt`, RS256 with an RSA-2048 key)
naming:

- the **extension** it is for, and optionally a **version range**;
- the **holder**: its id at the issuer (`sub`; for Enterest, an organisation) and its display name;
- the **plan** (`pro`, `enterprise`, …) and **limits** the extension's developer defines
  (`{"max_attached_sources": 5}`): kista carries them, the extension enforces them;
- when it was issued, when it **expires**, and a **grace** period after that (7 days unless the
  licence says otherwise, at most 90).

`kista admin license verify <file> -key <pem>` prints a licence's claims and status offline, checked
against the given public key.

## The keys a licence verifies against

Each build of a licensed extension carries its licence keys in a **key block**, written by the SDK
at build time (`kista_sdk_license_keys`; see the SDK's README). The extension trusts those keys
alone. `kista ext inspect <file>` prints them.

kista reads the key block from every body it takes in, but a string in a binary proves nothing by
itself. It **records** a build's keys only when a trusted source brought the body:

| Source | When |
| --- | --- |
| the tenant itself (`tenant:<tenant>`) | every build of its own source carries the body: a publication by one of its keys, a tenant administrator's upload by hand, and `catalogue add`, a body already released included |
| a `repository` upstream | a mirror run or a pull-through downloads the body, or a bundle import brings it |

Nothing else records keys: DuckDB's core and community upstreams, and an upstream run that gets a
`304` (it does not read the body). A key whose upstream is removed counts for nothing (a deleted
tenant's keep counting where its builds are released: [below](#a-deleted-tenants-keys)). The tenant's
keys count only for its own [entry](#a-licences-entry), `tenant:<tenant>` (spec 0053: the
licence-key mark is gone). See [Publishing](publishing.md#sources-of-licence-keys).

- **A malformed key block** in a build of the tenant's own source is refused (`400`, `license_keys`).
- **Removing a source** (an upstream) drops the keys it brought; a tenant being deleted brings none,
  and keeps those it recorded.

A key is **live** for a [catalogue entry](upstreams.md#the-catalogue-and-a-channels-rules) (a
source's builds of an extension in the tenant) when that source recorded it on **its own** builds
of the extension, while the source exists (an upstream not removed; a tenant's own source, its
deletion started or not), and a build that **counts** declares it, its body not blocked, not taken
back:

- the **tenant's own** build counts once it is released: a release that is `active` or
  `deprecated`, in a signed channel of the tenant that serves the extension from the tenant's own
  source. Its build in the catalogue alone makes no key live: a licence is accepted once a channel
  has released a build declaring its key, so a channel's delay also covers a stolen publisher key;
- an **upstream's** build counts once it has landed in the catalogue: its bytes are its source's,
  verified by the source's signature at intake, whatever a channel's delay, rule or yank; not once
  it is [taken back](upstreams.md#take-backs), its body blocked in the tenant, or purged for good and
  released nowhere.

A record one source made on another source's build counts for neither. A taken-back or blocked
build makes no key live, and a removed upstream has none.

### A deleted tenant's keys

A tenant's versions stay in the channels of other tenants that took them (spec 0053 phase 5b-5),
so a paid extension keeps working there: once the tenant's deletion starts, its keys keep counting
wherever a reading tenant still releases its build, as before the deletion, and that tenant's
licences of `tenant:<the deleted tenant>` are still served there; a new import into that entry (a
renewal) is accepted where the tenant still releases a build of it, and is `400` "is removed" elsewhere. Nothing new arrives
from the source: the other tenants' follows of it, and their decisions of it, go when the deletion
starts (each follower told, `follow.clear`), and a follow or a placement by hand naming it answers as
an unknown name (`400`, "… is no source"). The renewal path names the entry to a tenant that releases
a build of it or holds a licence of it: an import, `…/public` or `…/private` and a keys' read go
through where it still releases a build of the name, else `400` "is removed".
Yanking or blocking every build that declares a key, once newer versions declare another, takes
that key out (a rotation). A key in `licenses.refuse_keys` counts nowhere.

### A licence's entry

A licence belongs to a **catalogue entry**: the package type, the source and the name, and to a
level: a tenant's own row, or a [server row](#server-rows). An entry holds at most one row per
tenant and one server row. One tenant may hold two `geo_pro` entries: `tenant:acme` (its own)
with a licence its administrator imports, and `upstream:org` with none, or with the server row
relayed from `org`.

- **Every write names the entry**: an import, a removal, `…/public` and `…/private` take
  `?source=` (`-source` on the CLI), `400` without it. The forms are `upstream:<name>`,
  `tenant:<a tenant's name>` and `upstream-id:<id>`, resolved server-wide (spec 0053 phase 5b-5: an
  entry is the catalogue's, and any tenant may serve it). The entry must be a live upstream or a live
  tenant's own source, whose builds can declare keys: an unknown, removed or malformed source, or a
  DuckDB core or community upstream answers `400` naming why. Any upstream's entry takes a tenant's
  import: upstreams are the server's, and any tenant's channel may take their builds. A removal also takes the id form of a
  removed upstream, or a deleted tenant's name, whose entry still holds a licence of the tenant.
- **Only that entry's keys count**: an import or a relay verifies the licence against the keys live
  for its entry, and a channel serves the licence of the entry it serves the name from. No other
  entry matters, whatever keys its builds declare.
- **A copied key** (another source's build declaring the same key) is another entry, with no licence
  until one is put there: by its own upstream's relay of a licence its keys verify, or by an
  administrator's import. The copy takes nothing from the genuine entry.
- **Removing a source** (an upstream) drops its keys, so its entries have no live key, and keeps its licences
  (spec 0053): a tenant's imports and the entry's server rows (relayed, or brought by a bundle) stay,
  bound to its id, listed under the id form, served nowhere, and gone at the end of their grace; the
  tenant removes its own, a server administrator a server row. Nothing passes to another
  source. An upstream added again is another source and another entry: its relay supplies a name
  only once a build of it the upstream fetched itself is in the catalogue, and no channel serves its
  licence before one serves the name from it.

`kista admin license keys <tenant> [<name>] [-source <s>]` and
`GET /api/v1/tenants/{t}/license-keys[/{name}][?source=]` list exactly what an import's key check
would accept at that moment: per name and key, the entries it is live for, any source's (spec 0053
phase 5b-5: an upstream's in the catalogue, a tenant's own source's once the tenant releases its
build), each with the number of
its builds that count declaring it (the tenant's own build in the catalogue alone is not listed).
Without `?source=`, the entries the tenant has to do with: its own source, the entries its licences
name, and the sources its channels take (by a rule, a follow or a release). A key
listed for several entries is declared by several sources. Keys the server refuses are left out. With
`?source=`, one entry's keys: an empty list when it has none, `400` as for a write (an unknown,
removed or malformed source, a DuckDB core or community upstream). Being listed means the
key check passes; being in force and `If-Match` are checked separately.

The query's `?source=` names a licence's entry; the licence's own `source` field says how it
arrived (`import` or `upstream`), and `level` whose row it is (`tenant` or `server`). A write checks, in order: the caller, licensing being on, the
entry (`400` as above), then the licence (in force, its key live for the entry, the
[`older` rule](#older-licences-are-refused), `If-Match`).

## On and off

Licensing is on by default:

```yaml
licenses:
  enabled: true        # false: <prefix>/-/licenses answers as a missing path; imports and relays are refused
  refuse_keys: []      # key ids (sha256:…) that count nowhere: a leaked key, while builds declaring it are live
  refresh: 6h          # the relay's interval
```

These settings are file-only. A key in `refuse_keys` is never accepted on import or relay and never
served. `licenses.keys`, the trusted keys of earlier releases, is accepted and ignored with a warning
at start; the next release refuses it.

## Licences in a tenant

A tenant serves one licence per [entry](#a-licences-entry), so its own `h3` and an upstream's `h3`
can each have a licence of their own: its own row of the entry, else the
[server row](#server-rows) of it. A licence is per package too (its type and
name, spec 0034), all of type `duckdb_extension` today: a channel serves only its own type's
licences, a key is live per (type, name, kid), and the licence routes and commands take `?type=` /
`-type` (`duckdb_extension` by default; an import stores the licence under that type, a relay under
its upstream's).

A licence's entry shows as `entry` in the API by [its form](api.md#a-sources-forms) (`upstream:<name>`,
`tenant:<tenant>`, a removed upstream's `upstream-id:<id>`, a deleted tenant's `tenant:<name>`, as
every answer and event names a source: spec 0053 phase 5c-1); `source` stays how it arrived (`import` or
`upstream`), `upstream` names the relaying upstream, and `level` is `tenant` or `server`. A
tenant's list shows its own rows and the server rows of its sources' entries, an entry's two side by
side, its own first; a server row's ETag is `"s<N>"`, its own `"v<N>"`. A read of one entry
(`GET …/licenses/{name}`, `license show|token`) answers the licence the tenant serves there, else the
first: its own, or the server row when it has none. Reads keep `?source=` optional:
`GET …/licenses/{name}` and `license show|token` act on the name's only entry without it, and
answer `409` naming the entries when there are several; `GET …/licenses?source=` and `license list
-source` list one entry's. A licence comes from one of three places: an import is the tenant's own
row, the relay and a bundle write server rows.

**An administrator's import**, for a licence received by other means:

```bash
kista admin license import acme tresor.lic -source tenant:acme             # a new licence
kista admin license import acme tresor.lic -source tenant:acme -replace    # replaces the one stored there
```

Over the API the token is the body of `POST /api/v1/tenants/{t}/licenses?source=<entry>`; replacing
the tenant's licence stored in the entry needs `If-Match` with its ETag (`409` without it; the
entry's server row is no licence of the tenant's to replace). The licence must
be in force (valid, or in its grace) when it is imported and verify against **that entry's** live
keys (`kid_untrusted`, naming the entry, otherwise), and its key must not be refused. The answer's
`Location` names the entry (`…/licenses/<name>?source=…`). The licence routes are the tenant's
administrators' and server administrators': a server administrator imports a licence for a tenant
on the tenant's route, with the server token (Enterest writes its customers' licences so). The
tenant's own row of an entry wins in the tenant over the entry's server row **while it counts**:
within its grace, its key not refused and declared by a live build of the entry in the channel (a
licence whose key counts nowhere holds the entry for nobody, spec 0021). Otherwise the server row is
served. Visibility and grants play no part in the choice: a caller the tenant's own row is not for
gets nothing, whatever the server row's visibility. A tenant write carrying a server row's tag
(`"s<N>"`) is `403`, and an import carrying one makes the tenant's own row (as without `If-Match`).

**The relay from an upstream.** A `repository` upstream with a credential
that is not paused ([private upstreams](upstreams.md#private-upstreams)) is asked for the licences its credential holds, every
`licenses.refresh` (6 hours by default), at `<upstream prefix>/-/licenses`. Each licence goes into
the upstream's **own entry** (`upstream:<name>`) as a [server row](#server-rows) when:

- it is in force;
- the upstream supplies that extension: a build of it that the upstream brought is in the
  catalogue (not taken back), whatever a channel's delay or yank, or a tenant's block.
  An upstream does not hand out licences for names it does not supply (`not_supplied`), and a
  licence it stored before for a name it no longer supplies is removed (revoked);
- it verifies against the keys live for the upstream's entry (`kid_untrusted`).

It replaces the server row stored in the entry when it is newer, or lasts longer, or the stored
one's grace has ended or its key is no longer live (or the server refuses it), and is not
[older](#older-licences-are-refused) than the server row the entry holds from its issuer for its
holder (refused `older`, the stored licence staying: a licence that lasts longer no longer replaces
a later one of the same issuer and holder). A tenant's import in the entry is the tenant's own row:
the relay never replaces or removes it, and it wins in its tenant while it counts. The keys are
read server-wide: the upstream's builds in the catalogue, not taken back. A licence
refused for its key stays stored if this upstream relayed it before, and is tried again at the next
run (a key no live build declares now, a rotation under way): it ends with its grace meanwhile, and
it is not served while no live build of the entry declares its key.

Each entry gets the organisation's licence through its own relay or an import: two upstreams of one
remote (Enterest's `prod` and `nightly` mirrored into a site's `prod` and `nightly`) each store
their own copy, and a renewal reaching either first is taken by each at its own run. An upstream's
relay governs only the server rows of its own entry: one it stops listing is removed (revoked),
an import is never removed by it, and another entry's copy is that entry's. A licence the upstream
lists in a format newer than this kista reads (a higher `v`) is refused (`v`, counted `newer` in the
run), and it is not a name left out: the licence stored for that name stays until its own expiry and
grace ([Compatibility](compatibility.md)). A `404` from the
upstream means it serves no licences and changes nothing, and so does a failure (the credential
refused with `401` or `403`, a network error, an answer over 1,000 licences or 8 MiB). The run's
counts (`stored`, `replaced`, `unchanged`, `removed`, `refused`) are of server rows. Removing the
upstream keeps the server rows of its entry, served nowhere; clearing its credential stops the
relay, and its licences stay until their grace ends. A licence past its grace is removed, whatever
its entry and level.

**A bundle**, for an air-gapped site. The site's plan asks for licences
(`kista admin bundle plan -licenses`, optionally with the holder it expects), the exporting kista
carries the licences it holds for the names whose files the bundle carries
(`bundle export -licenses`: for each name, the licence of the entry the files come from: an
upstream source's the server's rows, never a tenant's own import; a signed channel's, the licence
its tenant serves of the source the channel serves the name from), and the import reads each
licence once, even when several of the bundle's sources carry it, once the files are in the
catalogue. It goes into **each** bundle-mode upstream of a carrying source that supplies the name (a
build of it in the catalogue, not taken back) and whose live keys verify it, as a [server row](#server-rows),
checked as a relayed licence is (an [older](#older-licences-are-refused) one refused `older` per
target); an administrator's import at the site is the tenant's own row, which a bundle never
replaces and which wins in its tenant while it counts, and a bundle revokes nothing. The import's counts (stored, replaced, unchanged, refused), of server rows, are per target, and its
result lists each target's own counts (`targets`, by upstream)
([Exporting a bundle](upstreams.md#exporting-a-bundle),
[Importing a bundle](upstreams.md#importing-a-bundle),
[Air-gapped sites](deployment/air-gapped.md#licences)).

### Server rows

A **server row** is a licence with no tenant (spec 0053): what an upstream's relay or a bundle's
import brings into the upstream's entry. Nothing else writes one: a licence a server administrator
writes for a tenant is the tenant's own row.

- **Who serves it**: every tenant whose channel serves the entry (its rule's source for the name),
  under the same checks as any licence (its grace, its key not refused, a live build of the entry in
  the channel declaring its key, the caller's grant or a public release). A tenant's own row of the
  entry wins in that tenant while it counts (within its grace, its key not refused and declared by a
  live build of the entry in the channel); another tenant still serves the server row.
- **Every tenant's candidates**: every server row is a candidate in every tenant, verified against
  the keys live for its entry server-wide (the upstream's builds in the catalogue, not taken back;
  no tenant's block counts). A tenant lists the server rows it may serve beside its own rows.
- **A tenant cannot change one**: its `DELETE`, `…/public` and `…/private` on an entry where it has
  no row of its own, and the entry's server row is there, answer `403` `forbidden`. It can import its own licence into
  the entry, which then wins in it while it counts. A tenant write carrying a server row's ETag
  (`"s<N>"`) is `403` too, so it never touches the tenant's own row.
- **The server's routes**, a server administrator's: `GET /api/v1/licenses[?source=&type=]` lists
  them; `DELETE /api/v1/licenses/{name}?source=upstream:<name>` removes one, and `POST
  …/{name}/public|private?source=` changes its visibility in every tenant that serves it (`If-Match`
  on each: its `"s<N>"`, or `*`). They name an entry `upstream:<name>`, a removed upstream's
  `upstream-id:<id>`, and take either (spec 0053 phase 5b-5). The CLI: `kista admin license list
  -server [-source upstream:<name>] [-type <t>]`, `license remove|public|private -server <name>
  -source upstream:<name> [-type <t>]`. The relay stores a removed one again at its next run while its
  upstream still lists it.
- **A removed source keeps them**: an upstream's removal leaves the server rows of its entry, bound to its id, served nowhere (its keys count for nothing), ended by the
  expiry pass; a server administrator may remove them.
- **Told at the server and in the tenants**: a server row's `license.remove` (the relay's
  revocation, the expiry pass, a server administrator) and `license.change` are server events and
  events in every tenant whose channels serve the entry, both naming the entry `upstream:<name>`, or
  a removed one's `upstream-id:<id>`. The relay's run (`license.sync`) is a server event.

### Older licences are refused

kista refuses to store a licence when its [entry](#a-licences-entry), at its level (the tenant's
rows, or the server rows), holds another of the same package (type and name), from the same issuer
(`iss`) for the same holder (its id), issued later (`iat`): the rule `older` (spec 0037, within the
entry and its level since spec 0053). A licence with an earlier issue time never
replaces a later one in the same entry and level; a tenant's import is not compared with the
entry's server row. An import, a replacement with `If-Match`
included, answers `400` "the licence is refused (older): …", naming the entry, checked after the
key check and before the stored licence is compared (so not `409`), and recorded as a
`license.refused` event; the relay and a bundle refuse it with the rule `older` in their results,
and the stored licence stays.

- **An equal `iat` is not older**: the same file again is taken (the console replaces a licence with
  the same file).
- **Other issuers are not compared**, nor other holders.
- **A stored licence stops counting** once its grace has ended, or while the server refuses its key
  (`licenses.refuse_keys`: a licence signed with a key later compromised cannot block newer ones).
  A key no longer live in its entry still counts.
- **Going back on purpose**: remove the newer licence, then import the older one; both acts are
  audited.
- **Issuers must make `iat` increase for each holder.** Enterest issues `iat = max(now, last + 1)`.
  A third-party issuer that issued two licences in the wrong order sees the earlier-dated one refused.
- **Other entries are not compared**: each entry's licence is that entry's.

It protects what kista serves against accidents (a remote restored from a backup, a bundle imported
again, a stale token). It does not stop a writer who may remove the newer licence first, and a
licence file placed by hand on a client is outside it. Short licence lifetimes, renewed by the
issuer, remain the real control.

**Its gaps.** kista forgets a licence's `iat` once nothing it serves holds it: after the licence
expires, after a writer removes it, after the relay revokes it. An older licence still in force can
then be stored again: kista keeps no tombstone. An older licence in another entry is not refused,
and a channel whose rule is switched to that entry serves it. Short lifetimes bound both.

`kista admin upstream licenses <upstream> [-sync]` shows the last relay run (received,
stored, replaced, unchanged, removed, refused with reasons) and with `-sync` asks for one now;
the API has `GET` and `POST /api/v1/upstreams/{name}/licenses[/sync]`, a server administrator's. With `egress.hosts_enforce` (spec
0044), a relay to an upstream whose host is off `egress.hosts` asks for no token: its result's error
is `egress: refused: <host> is not on this server's egress host list`.

**In the console**, tenant administrators have **Licences**: the licences the tenant serves with plan,
holder, how each arrived (a server row marked `server`, with its upstream, beside the tenant's own of the entry), visibility, expiry, status (one expiring within 30 days, or in its grace,
is flagged) and its **Entry**; a licence's claims, limits and the fingerprint of the key that signed
it; making one of its own public or private, and removing one (a server row's page says a server
administrator changes it). **Import a licence** reads the file's extension
and key, and lists the entries whose live keys include it, each with its kind. It preselects an
entry only when exactly one lists the key; with several, the administrator chooses; another entry may be named (kista's `400
kid_untrusted` is shown when its keys do not verify the licence). The import always names its entry,
and the tenant's own licence stored there is replaced after a confirmation; over a server row it
says the import takes precedence in the tenant. A licence is flagged when no live
build of its entry declares its key: it is not served. The **licence keys** table shows each key's
entries with their builds. Server administrators have **Licences** in the server scope: the server
rows of a package type, with **Make public**, **Make private** and **Remove…**; a relaying
upstream's last run, with its refusals, and **Sync now** are on its page in the server's
**Upstreams**.

### A changed plan

An upgrade, a downgrade or a renewal is a new licence from the issuer. Nothing is reinstalled: a
relayed licence is replaced at the next relay run (or at once with `-sync`), and the extension
fetches it again at its next `LOAD`. A tenant's own licence of the entry wins while it counts: remove
it to take the renewal. The binary is untouched, so `FORCE INSTALL` is neither needed
nor enough.

## What extensions read

An extension's SDK reads its licence from the repository it was installed from, with the same http
secret as `INSTALL`:

```text
GET <prefix>/-/licenses/<name>     the licence (application/jwt), with an ETag; If-None-Match → 304
GET <prefix>/-/licenses            {"licenses": [...]}: the licences the caller may use here
```

The second route is what a downstream kista's relay reads, so an organisation's kista passes its
licences on to its regional or air-gapped kistas.

Who gets a licence:

- a channel serves the licence of the **entry it serves the extension from** (its rule's source for
  the name): the tenant's own row of the entry while it counts, else its [server row](#server-rows), and only while
  its grace lasts and a live (active or deprecated) release of that entry
  there, that the caller sees, declares the key that signed it. Another entry's licence is never
  served through it, whatever keys its builds declare, and a licence that no live build in the
  channel declares stays stored and is not served there. **Switching the rule's source switches
  kista's answer** at the next request: an entry without a licence answers `404`. The SDK keeps a
  licence it cached before on a `404`, so the switch applies to kista's answers, not to what a
  running client already holds;
- a **private** licence (the default) goes to a token holding `install` on the extension in that
  channel;
- a **public** licence (`kista admin license public <tenant> <name> -source <entry>`) also goes to whoever is served a
  public release of the extension there: for a kista that serves its own users without tokens, on
  an internal network. Anyone who reaches the channel can then copy it;
- everyone else gets exactly the answer of a missing extension path: `401` without a valid token,
  `404` with one, byte for byte. The routes reveal nothing about extensions the caller may not see.

Over plain `http` a token is ignored, as on the extension routes, so only public licences are
served there, and the list route always answers `401`. A passthrough channel has no licences, and
while licensing is off every licence route answers as a missing path.

## Usage reports

An extension reports its use, through the SDK, to the repository it was installed from, with the
same http secret. The C++ SDK sends one event with a count of 1 per call; the format allows more, so
a client may aggregate first:

```text
POST <prefix>/-/usage/<name>      Content-Type: application/json, at most 64 KiB → 204
```

```json
{"version": "1.4.0", "platform": "linux_amd64", "duckdb_version": "v2.0.0",
 "license": "lic-1", "status": "valid",
 "events": [{"name": "query", "count": 1},
            {"name": "attach", "count": 12, "counters": {"sources": 30}}]}
```

- **Who may report** is decided from the path, as for a licence: a token holding `install` on the
  extension in that channel, or anyone served a public release of it. Everyone else gets the answer
  of a missing path, and the body is not read.
- **The rules**: `status` is the SDK's licence status (`valid`, `grace`, `expired`, `not_yet_valid`,
  `not_covered`, `invalid`, or `missing` without a licence; a status this kista does not know, a
  later SDK's, is counted under `other`); `license` is the licence's id; event and
  counter names are `[a-z][a-z0-9_.]{0,63}`; at most 32 events and 16 counters per event; counts are
  integers from 0 to 2^53-1; `version`, `platform`, `duckdb_version` and `status` are required. A
  report breaking them answers `400` with the rule, as `<rule>: <message>`: `json`, `version`,
  `status` (when it is missing), `license`, `events`, `name` or `value`; `415` (`content`) without `application/json`,
  `413` (`size`) over 64 KiB. The rules are stable: an SDK's tests may rely on them.
- A report for a version the caller is not served in that channel, or with a malformed `platform` or
  `duckdb_version`, is dropped and answered `204` all the same.
- **Counts** are kept per (channel, extension, version, event, counter, licence status, day,
  authenticated), with no principal and no address, and written every minute. A count stops at
  2^53-1. Usage has a budget of its own (100,000 keys waiting): a burst of reports beyond it is
  dropped (`kista.usage.dropped`) and never takes download counts with it. A replica also keeps at
  most 256 distinct (event, counter, status) keys per channel, extension and version a day; a report
  adding more is dropped the same way, so an extension should use a fixed set of event names.
- **Audit**: a report by a principal holding `install` on the extension is an `extension.use`
  event, the first per (principal, channel, extension, version, day) on a replica. Once a day has
  ended, the hourly statistics pass counts that day's distinct **users** per (channel, extension,
  version) from these events. Anonymous reports, and reports by a token without `install`, count and
  make no event. A principal counts as a user only on a day its extension sent a report: the SDK
  reports nothing by itself, so an extension that reports nothing has no users here (installs are
  under Downloads).
- `statistics.usage_accept: false` answers `204` to every report it would take, and keeps nothing;
  who may report is still decided first.

Counts are claims, not evidence: anyone who may install a public release can report. They are for
audit and trends, never for billing.

Read them with the download statistics' scopes ([Observability](observability.md#download-statistics)):

```text
GET /api/v1/tenants/{t}/stats/usage?from=&to=&channel=&extension=&group=<d>[,<d>]
    d: day | channel | extension | version | status
    → {from, to, group,
       rows:  [{dimensions…, event, counter, value, authenticated}],
       users: [{dimensions…, users}]}
```

Rows are always per event and counter (`counter` absent for the event's own count). `status` sets use
without a licence apart; `users` are summed over the stored rows (per channel, extension, version and
day), so a principal on two days, versions or channels counts twice when those are not grouped by.
Grouped by `status`, users carry no status: a principal is counted whatever the status it reported.

The console shows the same under **Statistics → Usage**: users per day, then users and events by
day, extension or version, with use without a valid licence (any status but `valid` or `grace`) in
its own columns.

## The C++ SDK

A C++ DuckDB extension embeds the SDK (`kista/sdk/cpp` in
[hugr-lab/extension-ci-tools](https://github.com/hugr-lab/extension-ci-tools), the developer kit,
Apache-2.0; see [Development](development.md#the-developer-kit-for-extensions)) to check its
licence and report its usage:

```cpp
// in the extension's Load
kista::License::Register(loader, "myext");

// where a licence matters
auto lic = kista::License::Get(context, "myext");
lic.Check();                                     // throws unless valid or grace
lic.Limit<int64_t>("max_attached_sources", 1);   // the developer's controls, with a default
kista::Usage::Send(context, "myext", "attach", {{"sources", 3}});       // now; true when taken
kista::Usage::SendAsync(context, "myext", "attach", {{"sources", 3}});  // from a thread of its own
```

- **Where the licence comes from.** When the extension loads, the SDK reads the file
  `myext.kista-license` beside its module. Then it asks the repository the extension was installed
  from, with the http secret `INSTALL` used. A new licence is kept beside the module, and an
  unchanged one costs a `304`. A user can therefore place the file by hand. An air-gapped site's
  kista receives its licences in bundles, and serves them as any other.
- **What a user sees.** `SELECT * FROM myext_license()` shows the status, plan, holder, expiry,
  source, limits, and why. `myext_license_refresh()` fetches the licence again now: after an
  upgrade, a running process sees the new plan without reinstalling.
- **Usage.** The extension reports what it wants, when it wants, to the same repository: one call
  is one report of one event with its counters, under the licence status of the moment. `Send`
  waits for the answer (a 5-second connect and stall timeout, no retries) and answers `true` when the repository
  answered 2xx: delivered, not necessarily counted. `SendAsync` sends from a thread of its own, with
  a connection of its own that does not see the caller's session settings. The SDK keeps nothing,
  retries nothing and reports nothing on its own: installs and downloads are counted by kista
  already.
- **Trust.** Each build names its licence keys (`kista_sdk_license_keys`), and trusts only those:
  the SDK has none of its own. A build without them does not link (or, on macOS with
  `-undefined dynamic_lookup`, does not load). A test build can trust the licence vectors' test
  key, through a separate test-only library.

The SDK's README covers building, the licence keys, the session caveat at load and the test key.
The SDK for C API extensions, and the SDK on Windows, are follow-ups.

## What licensing does not do

Licensing protects honest users from accidents, not against deliberate acts. A patched binary, an
extension loaded with `allow_unsigned_extensions`, a rolled-back clock or a licence copied to
another organisation defeat it; the licence names its holder wherever it goes. Serving a licensed
extension publicly is not refused.

## Events

`license.import`, `license.change` (visibility), `license.remove` (with the reason: `admin`,
`revoked`, `expired`; each names the licence's entry as `source`; a server row's are server events,
its entry named `upstream:<name>` (a removed one's `upstream-id:<id>`), and events in the tenant
whose sources hold the entry, named the same),
`license.sync` (each relay run) and `extension.use` (a usage report by a principal holding
`install`). The licences a bundle carried are in its
`bundle.import` event and import record. See
[Observability](observability.md).
