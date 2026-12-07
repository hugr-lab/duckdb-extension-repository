---
title: The catalogue
---

# The catalogue

Every build that arrives in a tenant (a publication, a mirror's run, a pull-through or lazy fetch, a
bundle import, an administrator's add) lands in the tenant's **catalogue** first, as a build of its
**source**. Names may coincide: DuckDB's community `h3`, a distributor's `h3` and the tenant's own
`h3` are three entries side by side. A channel serves each name from one source, and **takes** that
source's versions from the catalogue by its administrators' rules. The catalogue itself is never
served to DuckDB.

This page walks through what a tenant's administrators do with it. The reference is in
[The catalogue and a channel's rules](upstreams.md#the-catalogue-and-a-channels-rules),
[Holds](upstreams.md#holds), [Withdrawals](upstreams.md#withdrawals) and
[Publishing into the catalogue](publishing.md#publishing-into-the-catalogue); the design is
[spec 0033](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0033-catalogue/spec.md).

## The parts

| Part | What it is |
| --- | --- |
| **Source** | where a build came from: `upstream:<name>` (a mirror of DuckDB's core or community repository, another repository, a bundle's), `publisher:<name>` (the tenant's CI, or a [distributor's publisher](publishing.md#distributors-publishers)), or `tenant` (its administrators' adds and its principals' publications). To a distribution admin and a server administrator, a distributor's publisher is `publisher-id:<id>` where another distributor's publisher, live or removed, had its name (and that form always names it for them). |
| **Entry** | a build of a source: name, version, platform, DuckDB version or C API, verified once, at arrival, against its source's signature. A version is immutable within its source in the whole tenant (the tenant's own source: within each channel). |
| **Rule** | a channel's choice for a name: the source it serves it from, and a mode (below). |
| **Follow** | a channel taking a whole source automatically: every name of it the channel has no rule for. |
| **Hold** | a time a source's new versions (a publisher's, an eager mirror's), or a channel's automatic placements, wait before any channel takes them automatically. |
| **Withdrawal** | a distributor taking back a version it published: served nowhere in the tenant from then on. |
| **Metadata** | an entry's icon (a small square PNG) and summary (one line of plain text), the same for every version: [below](#give-an-entry-an-icon-and-a-summary). |

A rule's mode says what the channel takes:

| Mode | The channel takes |
| --- | --- |
| `auto` | each new version of the source, once its holds have passed |
| `manual` | the versions an administrator places, and the later builds of those versions (another DuckDB version or platform) |
| `follow` | a rule a follow wrote: `auto` while the channel follows the source, `manual` once it no longer does |
| none | a rule the name's first release wrote: the channel serves what lands in it (a mirror's runs into its own channel, publications into it) |

The tenant's own source, `tenant`, is never `auto` and never followed: it is everyone who may
publish in the tenant, so taking it automatically would let a grant on `dev` reach `prod`.

A version in the catalogue is **available**, **held** (until its hold ends), **revoked** (held when
its publisher key was revoked, and placed early before: it stays where it is, but nothing places it
automatically again) or **withdrawn** (by its distributor, with a reason: served nowhere).

## Common tasks

The commands below are `kista admin -config <file> …`; each has its API route, and all but a
source's hold (`upstream hold`, `publisher hold`) and `catalogue add` have a place in the
[console](console.md) too (the console shows those holds, and sets a channel's).

### Mirror a DuckDB extension into a channel

Add an upstream with the name in its allowlist and the channel as its home channel, as
[Upstreams](upstreams.md) describes. Its runs keep the channel current: the first release writes the
channel's rule for the name, without a mode. Another channel takes the same mirror with a rule of its
own:

```bash
kista admin channel source acme/nightly h3 -set upstream:community -mode auto
```

Two limits remain: a mirror's matrix follows its home channel's DuckDB versions (another channel
gets the builds of the versions both serve), and a lazy or pull-through upstream fetches on a miss in
its home channel only. An upstream without a home channel is a follow-up.

### Take a distributor's builds

A distributor (such as Enterest) publishes into the catalogue only, through its publisher in the
tenant, and reaches no channel by itself. Its builds are held for at least the tenant's minimum hold
for distributors' publishers, one day unless you change it (below). A channel takes its builds by a
rule per name, or by following it:

```bash
kista admin channel source acme/prod geo_tools -set publisher:enterest-ci -mode auto
kista admin channel follow acme/nightly publisher:enterest-ci
kista admin channel follow acme/nightly          # the follows, and the names each skips
```

A follow does not take a name the tenant uses from another source (another source has builds of it,
or a channel serves it from another source), or a name two of the channel's follows offer: each is
listed as skipped, with the reason, after the placement pass's next look at the source (a new build
of it, or hourly). A rule naming the source takes such a name. No name is reserved: a follow takes
the names DuckDB's repositories have too, and a name a lazy or pull-through upstream of the channel
lists but has not fetched yet; a channel that must take a name from one source gets a
[rule](#switch-a-names-source) for it beforehand.

What the distributor reads of the tenant's catalogue is its own: a distribution admin reads its
distributors' publishers' entries, and the publisher itself reads its own entries with a signed
request (spec 0037: `GET …/catalogue`, `…/catalogue/publisher:<its name>/extensions/<name>`), so
the distributor's publishing worker checks its versions, holds and withdrawals with its key alone.
Neither reads the tenant's rules, follows or where a build is placed
([Distributors' publishers](publishing.md#distributors-publishers)).

### Choose versions by hand

Give the name a `manual` rule and place the version you want:

```bash
kista admin channel source acme/prod geo_tools -mode manual
kista admin channel source acme/prod              # each name's current and newest version
kista admin release place acme/prod -name geo_tools -source publisher:enterest-ci -version 1.4.0
```

Placing needs `promote` on the name in the channel, which `admin` does not imply. Its builds for
DuckDB versions or platforms that arrive later follow it. A held version is placed only with `-early`,
by a channel administrator; the choice is recorded in the `release.place` event.

### Know what waits

kista says what waits for an administrator, and when what waits for a hold arrives (spec 0041):

- **A held version's end.** `GET …/catalogue` lists, beside each entry's `held` versions,
  `held_until`: each held version with the moment it leaves held (the latest end of hold of its
  builds held now). `kista admin catalogue list` shows it in its `HELD` column. That is the source's
  hold; a channel's own hold is per rule, below.
- **What a rule waits for.** A channel's `GET …/sources` answers, per rule with a mode, `waiting`:
  the newest version the rule could take that the channel has not had, as the placement pass reads
  its candidates (an available entry, its body not blocked, for a DuckDB version the channel serves,
  newer than everything its cells have or had from the source, yanked and purged releases included).
  Under an `auto` rule it is what the next look places; under a `manual` one, what you may place. A
  rule that places automatically also answers `waits_until` while its next placement waits for a
  hold: the earliest end of the source's and the channel's holds among its candidates.
- **A tell.** When the placement pass finds a version waiting under a `manual` rule (or a follow's
  rule once the channel no longer follows the source), it writes the event `source.waiting`, once
  per version: subject `channel:<c>/ext:<name>`, data the source, the version, the channel's current
  version and the rule's mode. A version arriving held is told when its source's hold ends. The
  tenant's own source is never the pass's: what waits under its rules is in the sources answer, and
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
| `dismiss` (a follow's skip) | a channel, a source, a name: the skip's reason | the follow skips the name for another reason |
| `dismiss` (no channel, or some channels only) | the tenant, a source, a name: the channels whose rules take the name | that set of channels changes |

A decision changes nothing else: a skipped version can still be placed or promoted, and a dismissal
changes no follow. The tenant's administrators write them (`PUT …/decisions`) and remove them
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

A source's hold (`kista admin publisher hold`, `kista admin upstream hold`) keeps its new versions
out of every channel for a while: time to look at a build, or to revoke a stolen key before an
automatic placement serves it. A distributor's publisher's hold is the distributor's, but its
builds are held at least for the tenant's [minimum hold for distributors'
publishers](access.md#the-minimum-hold-for-distributors-publishers) (spec 0037), one day by default
(`kista admin tenant distributor-hold acme 2h`; `0` for none). A tenant that wants longer for one
channel holds that channel:

```bash
kista admin channel hold acme/prod 2d
```

A channel's hold applies to its automatic placements only, and changing it applies at once.

### Purge a build placed nowhere

```bash
kista admin catalogue list acme -name maps
kista admin catalogue show acme tenant maps       # each build's id, state and where it is released
kista admin catalogue purge acme <build id>
```

A build that was never released is deleted, and its slot is free again (no one could have installed
it). A withdrawn build is never purged.

**Room.** Each source's builds placed nowhere are bounded by `catalogue.max_entries` and
`catalogue.max_bytes` (`429`, `catalogue-full`). Beside it, the tenant's
[limit on its own bytes](administration/tenants-and-channels.md#limits) (spec 0038) counts every
build it keeps, placed or not, each body once, distributors' builds left out (`429`,
`tenant-limit`); purging a build placed nowhere, or a yanked release, frees its room at once.

### Withdraw a distributor's version

A distribution admin or a server administrator, never a tenant administrator:

```bash
kista admin catalogue withdraw acme publisher:enterest-ci geo_tools 1.4.0 -reason "CVE-2026-0001"
```

Every channel of the tenant stops serving it at once, and no build of the version arrives from that
source again. The tenant's administrators are told by a `catalogue.withdrawn` event. An `auto` rule
does not fall back to an older version by itself: a newer version, or a placement by hand, is needed.

### Give an entry an icon and a summary

An entry (a source's name, of a package type) may carry an **icon** and a **summary**, shown in the
catalogue and on the entry's page, and (spec 0050) three **links** (`docs`, `homepage`,
`repository`) and a **licence text**, shown on the entry's page. They belong to the entry, not to a
version: a new version keeps them, and they outlive the entry's builds (purged or collected), so a
re-publication finds them again. Only the tenant's deletion removes them.

Who sets them depends on the entry's source:

| Source | Who writes the metadata |
| --- | --- |
| the tenant's own (an upstream, the tenant's own publisher, `tenant`) | a tenant-wide administrator, or a server administrator |
| a [distributor's publisher](publishing.md#distributors-publishers), live or removed | its distribution admin or a server administrator; never the tenant's administrators, who read it |
| any publisher's own entries | the publisher itself, by a [signed request](publishing.md#an-entrys-icon-and-summary) |

```bash
kista admin catalogue meta acme tenant maps                    # the metadata, and who set it
kista admin catalogue meta acme tenant maps -summary "Vector tiles for the maps team" -icon maps.png
kista admin catalogue meta acme tenant maps -clear-icon        # the summary stays
kista admin catalogue meta acme tenant maps -docs https://docs.example/maps \
  -repository https://github.com/acme/maps -license "Apache-2.0"
kista admin catalogue meta acme tenant maps -clear-docs        # the other members stay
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
  kept as sent in the tenant's storage domain and counts toward its source's
  `catalogue.max_bytes`: a publisher's or a distribution admin's write beyond it is refused (`429`,
  `catalogue-full`); a tenant's or a server administrator's is not bounded. An icon of the tenant's
  own source counts toward its [bytes limit](administration/tenants-and-channels.md#limits) too
  (spec 0038), for every writer (`429`, `tenant-limit`).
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
  and, for a signed write, the key.

## In the console

- **Catalogue** (tenant administrators: their home, spec 0041) is a matrix: every source and name
  with its icon, summary and versions (each marked held, revoked or withdrawn), against the tenant's
  signed channels, each cell the channel's rule, what waits under it, a failed placement, another
  source's rule or a follow's skip, and **+ Rule…**; filtered by a name prefix and a source. **Needs
  a decision** under it is the [queue](#know-what-waits), with its count. An entry's page is per
  name, every source side by side: each channel's rule for it edited in place, then per source its
  licence, its links and licence text, **Edit…** (the summary, the links, the licence text, a PNG
  file, or removing the icon; it starts from the metadata and the bounds the API answers when it
  opens) on the tenant's own sources,
  never on a distributor's entry, and each version's builds: platform, DuckDB version or C API,
  state (held until when, withdrawn and why, revoked), visibility and the channels it is placed in. **Place…**
  places a version into a signed channel where the caller holds `promote` on the name (privately, not
  current, or early for a held version, a channel administrator's); **Purge…** deletes a build placed
  nowhere; a server administrator withdraws a distributor's version with **Withdraw…** and a reason.
- A channel's **Sources** tab (its administrators) shows each name's source, the rule's mode, the
  version the channel holds and what waits (`waiting`, and `waits_until` while a hold lasts), and the
  placement pass's last outcome;
  **Change…** switches the source or the mode, **Place…** places a version by hand, **Clear…**
  removes the rule. Beside it are the channel's **hold** and its **Follows**, each with the names it
  skips and why, followed and unfollowed there.

See [Administration console](console.md#screens).
