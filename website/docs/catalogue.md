---
title: The catalogue
---

# The catalogue

Every build that arrives (a publication, a mirror's run, a pull-through or lazy fetch, a bundle
import, an administrator's `catalogue add`) lands in the **catalogue** first, as a build of its
**source**. The catalogue is the server's, and so are its upstreams, which a server administrator
adds: a tenant has channels, rules, follows, licences, grants and keys, and is a source itself when
it publishes. Every tenant reads the whole
catalogue, every source's entries: its own, another tenant's, every upstream's (spec 0053 phase
5b-5). Names may coincide: DuckDB's community `h3`, another repository's `h3`, the tenant's own `h3`
and another tenant's are four entries side by side. A channel serves each name from one source, and
**takes** that source's versions from the catalogue by its administrators' rules. The catalogue
itself is never served to DuckDB.

In a tenant the catalogue is read by its administrators and by its channels' administrators (of a
channel of any package type): every entry, source and build, an entry's metadata and icon, and the
[sources list](#the-sources-a-tenant-reads), with the rules and placements of the channels the
reader administers (a tenant administrator's: every channel's). A channel's administrator writes
nothing of it: an entry's metadata, a purge, a take-back and an upload by hand are the tenant's
administrators'. An extension's or a group's administrator, an auditor and a holder of `promote` or
`install` alone read none of it (`404`).

This page walks through what a tenant's administrators do with it. The reference is in
[The catalogue and a channel's rules](upstreams.md#the-catalogue-and-a-channels-rules),
[Holds](upstreams.md#holds), [Take-backs](upstreams.md#take-backs) and
[Publishing into the catalogue](publishing.md#publishing-into-the-catalogue); the design is
[spec 0033](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0033-catalogue/spec.md).

## The parts

| Part | What it is |
| --- | --- |
| **Source** | where a build came from: `upstream:<name>` (a mirror of DuckDB's core or community repository, another repository, a bundle's; its name unique among the server's live upstreams), or `tenant:<tenant>`, a tenant itself (what its CI publishes with its publisher keys and its administrators upload by hand: one source), the tenant's own or another's. A removed upstream is named `upstream-id:<id>`. `GET …/catalogue/sources` lists the sources with builds, every live upstream and the tenant's own ([below](#the-sources-a-tenant-reads)). |
| **Entry** | a build of a source: name, version, platform, DuckDB version or C API, verified once, at arrival, against its source's signature. A version is immutable within its source, a purged build's included. |
| **Rule** | a channel's choice for a name: the source it serves it from, and a mode (below). |
| **Follow** | a channel taking a whole source: every name of it the channel has no rule for, in a mode as a rule's (`auto` by default, or `manual`). |
| **Delay** | the channel's hold: how long its automatic placements wait after a build's arrival. The one delay (spec 0053): a source has no hold, and a placement by hand never waits. |
| **Take-back** | a version taken back by its source's tenant or a server administrator, with a reason: served and placed nowhere, in any channel, and never arriving again from that source until a server administrator lifts it (spec 0053 phase 5b-1). |
| **Metadata** | an entry's icon (a small square PNG) and summary (one line of plain text), the same for every version: [below](#give-an-entry-an-icon-and-a-summary). |

A rule's mode says what the channel takes:

| Mode | The channel takes |
| --- | --- |
| `auto` | each new version of the source, once the channel's delay has passed |
| `manual` | the versions an administrator places, and the later builds of those versions (another DuckDB version or platform) |
| `follow` | a rule a follow wrote: as the follow's mode while the channel follows the source, `manual` once it no longer does |

Every rule has a mode (spec 0053 phase 4d): a new rule set without one is `manual`.

A placement by hand is the manual rule: placing a version where the name has no rule writes its
`manual` rule.

The tenant's own source, `tenant:<tenant>`, is a source as any other: a channel follows it or takes
its names by `auto` or `manual` rules, and what arrives from it is placed at once by the channels
that take it, after each one's delay. A channel taking it automatically places whatever the
tenant's keys and administrators publish: give `prod` a delay, or `manual` rules, and let a promote
holder move tested versions from `staging`.

A version in the catalogue is **available** or **taken back** (with a reason: served and placed
nowhere). A build stays in the catalogue until it is purged, or, an upstream's, trimmed
([Upstreams](upstreams.md#the-catalogue-and-a-channels-rules)), whatever its releases do.

## Common tasks

The commands below are `kista admin -config <file> …`; each has its API route, and all but
`catalogue add` have a place in the [console](console.md) too.

### Mirror a DuckDB extension into a channel

A server administrator adds an upstream with the name in its allowlist, as
[Upstreams](upstreams.md) describes; a channel administrator, of any tenant, makes the channel
follow it: the upstream fills the catalogue, and its runs keep the channel current, the
follow writing the channel's rule for the name. Another channel takes the same mirror by a follow
or a rule of its own:

```bash
kista admin channel follow acme/prod upstream:community
kista admin channel follow acme/nightly upstream:community
# or, one name only
kista admin channel source acme/nightly h3 -set upstream:community -mode auto
```

A mirror's matrix is the server's DuckDB versions (or the upstream's own list), whatever channel
takes it: each channel takes the builds its own DuckDB versions serve. A lazy or pull-through upstream
fetches on a miss in any channel whose rule of the name (with a mode) names it, or, for a name the
channel has no rule of (or one naming a removed source), that follows it as the first upstream
listing the name.

### Take the tenant's own builds

The tenant's CI publishes into the catalogue with its [publisher
keys](publishing.md#publisher-keys) (the [developer kit's
route](publishing.md#publishing-into-the-catalogue), the one publication route), and its
administrators add builds by hand (`catalogue add`): both land as the tenant's own source,
`tenant:acme`, and reach no channel by themselves. An upload by hand is a tenant administrator's
(spec 0053 phase 5b-1: no grant carries `publish`; CI uses keys). A channel takes them by a rule per name, or by
following the source; what arrives is placed at once by the channels that take it so, after each
one's delay:

```bash
kista admin channel source acme/prod geo_tools -set tenant:acme -mode manual
kista admin channel follow acme/nightly tenant:acme                  # auto, a new follow's default
kista admin channel follow acme/staging tenant:acme -mode manual
kista admin channel follow acme/nightly          # the follows and their modes
```

A follow takes any name of its source, the names DuckDB's repositories have too, in its mode: `auto`
places each new version, `manual` takes the names (their rules, mode `follow`) and leaves each
version to an administrator, who places it by hand. The mode is set when the source is followed and
changed later, the follow keeping its place: `channel follow … -mode`, `PUT …/follows/{source}`
with `{"mode": …}`, or the console's **Follow mode** and **Make manual…** / **Make auto…** (spec
0053 phase 4c). Which rule wins a name (spec 0053):

- **a rule of the name stays**, whoever wrote it (an administrator, a placement by hand, another
  follow): a follow whose source it names leaves it as it is, and a follow whose source it does not
  name loses the name; the channel keeps serving what the rule names;
- **between two follows, the one set first wins a name that has no rule** among those that offer
  it: whose source has a build of it the channel can serve (it fits the channel's DuckDB versions,
  or its C API; checked, not taken back, its body not blocked, not purged). A follow
  offering nothing of the name the channel can serve neither takes it nor stands in the way of a
  later follow that does. Adding a DuckDB version or a C API maximum to the channel makes its
  follows look again at the next pass;
- **a rule naming a removed source counts as none** (an upstream removed): the name
  goes to the first follow set that offers it, whose rule replaces the removed one's when it takes
  the name, and a placement by hand writes its `manual` rule. Nothing is transferred: the removed
  source's releases keep their source, and the channel serves them until the new source has a
  release of the name (also during the channel's delay). A new upstream, or one removed and added
  again, takes nothing from the removed one: its runs land its own builds, and the channels that
  follow it take the names then.

A name a follow loses is told once as the event `follow.skip` (`source`, `name`, `reason`, and the
`winner`, the source that wins) when its source brings a new build of it; it is not listed (spec 0053
phase 4d). A channel that must take
a name from one source gets a [rule](#switch-a-names-source) for it beforehand.

### Take another tenant's builds

Every tenant's own source is a source to every tenant (spec 0053 phase 5b-5): a channel follows
`tenant:<another tenant>`, takes one of its names by a rule, or places a version of it by hand, as it
does its own. The placement pass places what that tenant publishes into the follower's channels,
after each one's delay; a block, a take-back and the [public rule](#visibility) apply as to any
source:

```bash
kista admin channel follow acme/prod tenant:globex
kista admin channel source acme/prod geo -set tenant:globex -mode manual
kista admin release place acme/prod -name geo -source tenant:globex -version 1.2.0
```

Another source's entries, another tenant's or an upstream's, are read, never written: another
tenant's metadata is shown without who set it; a write of either's is `403` (a server
administrator writes an upstream's, at `PUT /api/v1/catalogue/{source}/extensions/{ext}/meta`); a
purge of its build is `404`; only its tenant (or a server administrator) takes back its versions.

A removed source brings no new release: a follow of a removed upstream (by `upstream-id:<id>`) is
`400` ("… was removed"), and so is a placement by hand of a removed source's build ("… was removed:
it brings no new release"), in every channel. A deleted tenant's name answers a follow, a rule, a
placement or a decision as an unknown one ("… is no source"). Its entries stay readable: on a
tenant's routes every caller, a server administrator too, reads an entry, its metadata and its
documents by `tenant:<name>` while the [sources list](#the-sources-a-tenant-reads) names it (a build
of it is in the catalogue), and nothing of it once it is not listed, so deletion history is not read
by typing names; a server administrator purges its builds (`DELETE /api/v1/catalogue/builds/{id}`,
`kista admin catalogue purge <build-id>`, the console's **Purge…** on its entry's page) and reads its
documents on the server's routes always. When a tenant's deletion
starts, the other tenants' follows of its source and their decisions of it go, each follower told
(`follow.clear`, "its tenant was deleted"), and the channels that followed it or whose rules name it
are read again; the releases they took stay, and so do the licences of them
([Licensing](licensing.md)).

### The sources a tenant reads

`GET /api/v1/tenants/{t}/catalogue/sources` (the catalogue's readers: the tenant's administrators
and its channels' administrators; `kista admin catalogue sources <tenant>`)
lists, by kind and name, the sources with at least one build in the catalogue (removed ones too),
the tenant's own source, marked `"own": true`, and every live upstream, the server's (none is a
tenant's own). Each has its `source` by the form that reaches it, the label every answer and event
gives it ([a source's forms](api.md#a-sources-forms)): a live upstream `upstream:<name>`, a removed
one `upstream-id:<id>`, a tenant's source `tenant:<name>`, a deleted tenant's too; then `kind`,
`name`, `removed`, and a live upstream's `upstream` (`kind`, `mode`, a mirror's `fetch`,
`visibility`: what a follow and a passthrough channel depend on), never its prefix, credential,
keys, platforms, entries or cells. A source it does not list (another tenant with no build yet) is
still followed or ruled by typing its name. The console reads it for **Follow a source** (to a
signed channel's administrators, the live tenants and every live upstream, searched by **Find a
source to follow**; to a tenant administrator, for a passthrough channel, the upstreams that fit)
and a channel's **+ Rule…** (its live sources), for a new passthrough channel's upstream, for the
**Catalogue**'s source choice (every source listed), and on an entry's page; it shows a removed
source as "`<name>` (removed)" (an entry of it has a page, as any entry has) and offers no
**Place…** of its versions.

### Choose versions by hand

Give the name a `manual` rule and place the version you want:

```bash
kista admin channel source acme/prod geo_tools -mode manual
kista admin channel source acme/prod              # each name's current and newest version
kista admin release place acme/prod -name geo_tools -source tenant:acme -version 1.4.0
```

Placing needs `promote` on the name in the channel, which `admin` does not imply. A placement by hand
is the manual rule (spec 0053): where the name has no rule, it writes the `manual` rule naming the
source, so none is needed beforehand. A channel's administrator places any available version the
channel serves, at once (the channel's delay holds automatic placements only); a holder of
`promote` who does not administer the channel places a version live (active or deprecated) in the
channel's previous channel of the [order](administration/tenants-and-channels.md#the-channels-order),
which must serve the name from that source, with its visibility there (public or private; a
mirror's no wider than its upstream now), and learns of nothing else (`404`): that is how a tested
version moves from `staging` to `prod` (the console's **Promote…**). Its builds for DuckDB versions
or platforms that arrive later follow it. A taken-back version is placed by no one (`409`,
`…/withdrawn`).

### Know what waits

kista says what waits for an administrator, and when what waits for a channel's delay arrives
(spec 0041):

- **What a rule waits for.** A channel's `GET …/sources` answers, per rule, `waiting`:
  the newest version the rule could take that the channel has not had, as the placement pass reads
  its candidates (an entry not taken back, its body not blocked, for a DuckDB version
  the channel serves, newer than everything its cells have or had from the source, yanked and
  purged releases included).
  Under an `auto` rule it is what the next look places, once the channel's delay has passed; under a
  `manual` one, what you may place. A rule that places
  automatically also answers `waits_until` while its next placement waits for the channel's delay:
  the earliest end of the delay among its candidates.
- **A tell.** When the placement pass finds a version waiting under a `manual` rule (or a follow's
  rule acting as one: its follow `manual`, or the channel no longer following the source), it writes the event `source.waiting`, once
  per version: subject `channel:<c>/ext:<name>`, data the source, the version, the channel's current
  version and the rule's mode. The tenant's own source is never the pass's: what waits under its rules is in the sources answer, and
  no event tells of it. kista delivers the event to no one itself: the tenant's administrators and
  auditors read it, a channel's administrators read their channel's (see
  [Observability](observability.md#reading-events)), and an operator's
  [sinks](observability.md) carry it to whatever alerts people.

What the console's **Needs a decision** queue shows is computed from these reads; an
administrator's answer to an item is a **decision**, kept in kista so every administrator sees the
same queue:

| Kind | Scope | The item comes back when |
| --- | --- | --- |
| `skip` | a channel, a source, a name: the waiting version skipped | a newer version waits |
| `dismiss` (no channel, or some channels only) | the tenant, a source, a name: the channels whose rules take the name | that set of channels changes |

A dismissal is the tenant's: `PUT …/decisions` refuses a `dismiss` naming a `channel` (`400`). A
decision changes
nothing else: a skipped version can still be placed, and a dismissal changes no follow. The tenant's administrators write them (`PUT …/decisions`) and remove them
(`DELETE …/decisions/{id}` with `If-Match`); they and the tenant's auditors read every decision
(`GET …/decisions`), a channel's administrators their channel's (`GET …/channels/{c}/decisions`).
A decision goes with its source, and with the last build of its name from that source. The routes
are in the [API reference](api.md#decisions).

### Roll back, or stay on a version

Yank the bad release ([Changing a release](publishing.md#changing-a-release)): the previous one is
current again. Under an `auto`
rule the yanked version is not placed again, and the next version is. To stay on a version, make the
rule `manual`.

### Switch a name's source

```bash
kista admin channel source acme/prod geo_tools -set upstream:org
```

The new source's releases already in the channel are served at once, and with `auto` its newest
available version is placed by the next pass. The other source's releases stay stored and unserved.

### Hold

A channel's hold is its **delay**, the one delay (spec 0053): its automatic placements (rules and
follows) wait that long after a build's arrival. Time to look at a build, or to remove a stolen key
before an automatic placement serves it:

```bash
kista admin channel hold acme/prod 2d
```

A channel's delay applies to its automatic placements only, and changing it applies at once. A
source has no hold, and a placement by hand never waits.

**A stolen key.** Removing one of the tenant's publisher keys with `-take-back-since <time>`
(`?take_back_since=<RFC 3339>`) takes back every version of the tenant's own source it published
at or after that time: served nowhere at once, wherever it was placed
([Publishing](publishing.md#a-stolen-key)). A channel's delay is the time to do so before an
automatic placement serves a stolen key's build.

### Visibility

A release is public only if its build is, unless the build's source is the tenant itself: the
tenant may release its own private build as public; another tenant's private build is released
private only. A mirror's build
is as its upstream is now: private while the upstream is private (or removed), public once it is
made public. The credential or the bundle it came through is a ceiling besides: without
`allow_public`, its releases stay private whatever the upstream says. Making a release private no
longer makes its build private (spec 0053): another channel may still take the build publicly.

### Purge a build no release holds

```bash
kista admin catalogue list acme -name maps
kista admin catalogue show acme tenant:acme maps   # each build's id, state and where it is released
kista admin catalogue purge <build id>             # the server's
```

A build no release holds (never released, released once, or taken back) may be purged by the
tenant's administrators, of its own sources (the console's **Purge…**, `DELETE
…/catalogue/builds/{id}`; another tenant's build is `404`), or by a server administrator (`DELETE
/api/v1/catalogue/builds/{id}`, any source, the CLI). Its
body is deleted and its row kept as a tombstone: the version stays immutable, so another body of it
is refused for every tenant, and the same body published again brings the build back.

A held build's purge is `409`. Held by the tenant's own channels: "a release holds the build: yank
and purge its releases first". Held only by another tenant's channel, which took it from the
tenant's source: "a release holds the build, in another tenant's channel: take the version back,
after which a server administrator drops its releases" (with
`DELETE /api/v1/catalogue/builds/{id}?releases=drop`, or
`kista admin catalogue purge <build-id> -drop-releases`). The console's **Purge…** says so.

**Room.** Each source's backlog, the stored bodies of its builds no release holds, is bounded by
`catalogue.max_bytes` (`429`, `catalogue-full`); a released build counts nothing, and purging a
build frees its room at once. The tenant's own builds stay until purged.

### Take back a version of the tenant's own

The tenant's administrators take back a version of its own source, with a reason (the console's
**Take back…**, or the API); a server administrator takes back a version of any source:

```text
POST /api/v1/tenants/acme/catalogue/extensions/geo_tools/versions/1.4.0/take-back
{"reason": "CVE-2026-0001"}
```

```bash
kista admin catalogue take-back tenant:acme geo_tools 1.4.0 -reason "CVE-2026-0001"   # the server's
```

The tenant's route takes back a version the source has a build of (a purged one's tombstone
counts). Every channel holding it, in any tenant, stops serving it at once, and no build of the
version arrives from that source again, for any platform. The source's tenant and the server are
told by a `catalogue.withdrawn` event naming who took it back (to the tenant, a server
administrator's name reads `server`); every other tenant holding it, without that; everyone who
sees the mark sees the reason. Taking it back again replaces the reason, except that the tenant's
route leaves a take-back the server wrote as it is (answered `"already": true`).
An `auto` rule does not fall back to an older version by itself: a newer version, or a placement by
hand, is needed. Only a server administrator lifts a take-back (the server's **Take-backs** page in
the [console](console.md), `kista admin catalogue lift <source> <name> <version>`, or `DELETE
/api/v1/catalogue/take-backs?source=&name=&version=`): a tenant that took back a version by mistake
asks the operator. A take-back binds its source only: to keep the same bytes out of the tenant's
channels from any source, block the body. See [Take-backs](upstreams.md#take-backs).

### Give an entry an icon and a summary

An entry (a source's name, of a package type) may carry an **icon** and a **summary**, shown in the
catalogue and on the entry's page, and (spec 0050) three **links** (`docs`, `homepage`,
`repository`) and a **licence text**, shown on the entry's page. They belong to the entry, not to a
version: a new version keeps them, and they outlive the entry's builds (purged or collected), so a
re-publication finds them again. They are the catalogue's, as the builds are: a tenant's deletion
keeps them.

Who sets them:

| Source | Who writes the metadata |
| --- | --- |
| the tenant's own (`tenant:<tenant>`) | a tenant-wide administrator, a server administrator, or any of its publisher keys, by a [signed request](publishing.md#an-entrys-icon-and-summary) |
| an upstream's (`upstream:<name>`) | a server administrator: on the server's route (`GET` and `PUT /api/v1/catalogue/{source}/extensions/{ext}/meta`, as `kista admin catalogue meta` does), or on a tenant's route as the server's write; a tenant's principal's write is `403` |
| another tenant's | its own tenant's writers, and a server administrator (on the server's route, or on this tenant's route as the server's write); this tenant's principals read it without `set_by`, a write `403` |
| a deleted tenant's | a server administrator, on the server's route only |

`kista admin catalogue meta <source> <name>` acts on the server's route, any source by
[its form](api.md#a-sources-forms):

```bash
kista admin catalogue meta tenant:acme maps                    # the metadata, and who set it
kista admin catalogue meta tenant:acme maps -summary "Vector tiles for the maps team" -icon maps.png
kista admin catalogue meta tenant:acme maps -clear-icon        # the summary stays
kista admin catalogue meta tenant:acme maps -docs https://docs.example/maps \
  -repository https://github.com/acme/maps -license "Apache-2.0"
kista admin catalogue meta tenant:acme maps -clear-docs        # the other members stay
kista admin catalogue meta upstream:core json -summary "JSON"  # an upstream's entry
```

A member not named keeps its value (`-summary`, `-icon`, `-docs`, `-homepage`, `-repository`,
`-license`, each with its `-clear-…`). `catalogue show` prints the metadata after its table. The API
is different: a `PUT` carries the whole metadata, and a member it leaves out is cleared.

The lengths and the icon's bounds below are the defaults of the
[`metadata`](configuration.md#metadata) settings.

- **The summary** is plain text on one line: at most 160 characters (after Unicode NFC), printable,
  no control, format or line-separator character (bidirectional controls, zero-width characters,
  tag characters), none of the invisible fillers U+115F, U+1160, U+3164, U+FFA0 and U+2800, at most
  4 combining marks after a character. It is never markup and never a link: the console renders it as
  text.
- **The icon** is a square PNG, 64 to 512 pixels a side, at most 256 KiB, without text, Exif,
  colour-profile or animation chunks ([the rules](publishing.md#an-entrys-icon-and-summary)). It is
  kept as sent in the storage domain and counts toward its source's
  `catalogue.max_bytes`: a publisher key's write beyond it is refused (`429`,
  `catalogue-full`); a tenant's or a server administrator's is not bounded.
- **The links** (`docs`, `homepage`, `repository`) are absolute `https` URLs without credentials,
  at most 400 bytes each, written in ASCII: anything else is percent-encoded, and an
  internationalised host is in its `xn--` form. The host is a DNS name, or an IPv4 address written
  as four decimal parts (`192.0.2.1`; a number in another form, such as `2130706433` or `0x7f.1`,
  is refused: a browser would open another address than the one written), and a port is at most
  65535. So the host shown is the host opened. kista shows the links and never fetches them. The
  console opens one in a new tab with `rel="noopener noreferrer"` and prints its host, with its
  port when it has one, beside it.
- **The licence text** is plain text on one line under the summary's character rules, at most 100
  characters: `Apache-2.0`, `MIT OR Apache-2.0`, `Proprietary`. It is text, not an SPDX identifier,
  and nothing reads it for meaning; it is not a [licence](licensing.md) that lets an extension run.
- Every write that changes something is a `catalogue.meta` event in the tenant, naming the writer
  and, for a signed write, the key. It shows at once in the [index](index-files.md) of every signed
  channel of the type, of any tenant, whose rule of the name or release of it names the entry's
  source (spec 0053 phase 5b-5: what its index serves; a follow serves a name through the rule it
  writes).

## In the console

- **Catalogue** (tenant administrators: their home, spec 0041; a channel's administrator's home is
  **Channels**) is the catalogue, as the tenant reads it, in a matrix: every name of the
  sources the tenant has to do with, its own source and those its channels rule or
  follow (spec 0053 phase 5b-5; the [queue](#know-what-waits)'s "In no channel" covers those only),
  with its icon, summary and versions (each taken back one marked), against the tenant's signed channels, each cell the channel's rule, what waits under it, a failed placement, another
  source's rule, and **+ Rule…**; filtered by a name prefix and a source. The source choice offers
  every source of the [sources list](#the-sources-a-tenant-reads); one the home does not read is read
  when chosen (`GET …/catalogue?source=`), its rows offering **+ Rule…** too, and once a channel's
  rule names it the home reads it, its names in the queue from then on. **Needs
  a decision** under it is the [queue](#know-what-waits), with its count. An entry's page is per
  name, every source side by side: each channel's rule for it edited in place, then per source its
  licence, its links and licence text, whether its [documents](attachments.md#who-sees-a-document)
  are shown in the tenant (a source not the tenant's own: a server administrator's **Show its
  documents** and **Hide its documents**), **Edit…** (the summary, the links, the licence text, a PNG
  file, or removing the icon; it starts from the metadata and the bounds the API answers when it
  opens) on the tenant's own source (never another tenant's or an upstream's), and each version's builds: platform, DuckDB version or C API,
  state (taken back, and when), visibility and the channels it is placed in; a taken-back version
  shows its reason, of any source, and the tenant's own also when and who took it back (from its
  take-backs, paged). **Place…** places an available version into a signed channel where the caller
  holds `promote` on the name (privately, or not current); **Purge…** deletes a build no release
  holds (offered on the tenant's own source only; held by another tenant's channel, it says how
  the build goes); the tenant's administrators take back a version of its own source with **Take back…** and
  a reason. A taken-back version says that a server administrator lifts it, on the server's
  **Take-backs** page. While [`publishers.tenant_keys`](configuration.md#publishers) is off, **Add a
  build…** is not offered to the tenant's principals.
- A channel's **Sources** tab (its administrators) shows each name's source, the rule's mode, the
  version the channel holds and what waits (`waiting`, and `waits_until` while the channel's delay
  lasts), and the placement pass's last outcome;
  **Change…** switches the source or the mode, **Place…** places a version by hand, **Clear…**
  removes the rule; in a signed channel **+ Rule…** gives a name a rule (a live source, one of its
  names in the catalogue, a mode), so a channel's administrator, whose home is not the matrix, adds
  one there. Beside it are the channel's **hold** and its **Follows**, each with its mode,
  followed and unfollowed there (an upstream too: a channel follows an upstream from here); **Follow
  a source** suggests the live tenants and the live upstreams of the
  [sources list](#the-sources-a-tenant-reads) to the channel's administrators, searched by **Find a
  source to follow** (another tenant not
  listed yet is followed by typing `tenant:<name>`); a passthrough channel without a follow offers
  the form, with the upstreams that fit, to the tenant's administrators only, whose choice its
  upstream is.

See [Administration console](console.md#screens).
