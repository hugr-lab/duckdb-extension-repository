---
title: The catalogue
---

# The catalogue

Every build that arrives in a tenant (a publication, a mirror's run, a pull-through or lazy fetch, a
bundle import, an administrator's add) lands in the tenant's **catalogue** first, as a build of its
**source**. Names may coincide: DuckDB's community `h3`, a publisher's `h3` and the tenant's own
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
| **Source** | where a build came from: `upstream:<name>` (a mirror of DuckDB's core or community repository, another repository, a bundle's), `publisher:<name>` (the tenant's CI), or `tenant` (its administrators' adds and its principals' publications). |
| **Entry** | a build of a source: name, version, platform, DuckDB version or C API, verified once, at arrival, against its source's signature. A version is immutable within its source in the whole tenant (the tenant's own source: within each channel). |
| **Rule** | a channel's choice for a name: the source it serves it from, and a mode (below). |
| **Follow** | a channel taking a whole source: every name of it the channel has no rule for, in a mode as a rule's (`auto` by default, or `manual`). |
| **Delay** | the channel's hold: how long its automatic placements wait after a build's arrival. The one delay an automatic placement waits for (spec 0053); a source's hold no longer delays one. |
| **Withdrawal** | a server administrator taking back a version a publisher published: served nowhere in the tenant from then on. |
| **Metadata** | an entry's icon (a small square PNG) and summary (one line of plain text), the same for every version: [below](#give-an-entry-an-icon-and-a-summary). |

A rule's mode says what the channel takes:

| Mode | The channel takes |
| --- | --- |
| `auto` | each new version of the source, once the channel's delay has passed |
| `manual` | the versions an administrator places, and the later builds of those versions (another DuckDB version or platform) |
| `follow` | a rule a follow wrote: as the follow's mode while the channel follows the source, `manual` once it no longer does |
| none | a rule the name's first release wrote: the channel serves what lands in it (a publisher's publications into it, a promotion; a mirror writes none since spec 0053 phase 4b, and its home channel's follow takes over one it wrote before) |

A placement by hand is the manual rule: placing a version where the name has no rule writes its
`manual` rule, and so does the tenant's own upload by hand into a channel (below).

The tenant's own source, `tenant`, is never `auto` and never followed: it is everyone who may
publish in the tenant, so taking it automatically would let a grant on `dev` reach `prod`.

A version in the catalogue is **available**, **held** (until its source's hold ends: placed by hand
only early; spec 0053 phase 4d removes source holds), **revoked** (held when its publisher key was
revoked, and placed early before: it stays where it is, but nothing places it automatically again)
or **withdrawn** (by a server administrator, with a reason: served nowhere).

The tenant's own source arrives in the catalogue only: an administrator's upload by hand into a
channel (`release add`, or a tenant principal's publication on the channel's route) lands the build
in the catalogue as source `tenant` and places it by hand into the channel, writing the name's
`manual` rule where it has none. A check that refuses the release (another source's name in the
channel, the slot) refuses the upload before anything is stored.

## Common tasks

The commands below are `kista admin -config <file> …`; each has its API route, and all but a
source's hold (`upstream hold`, `publisher hold`) and `catalogue add` have a place in the
[console](console.md) too (the console shows those holds, and sets a channel's).

### Mirror a DuckDB extension into a channel

Add an upstream with the name in its allowlist in the channel, as [Upstreams](upstreams.md)
describes: the upstream fills the catalogue, and the channel follows it (spec 0053 phase 4b), so
its runs keep the channel current, the follow writing the channel's rule for the name. Another
channel takes the same mirror by a follow or a rule of its own:

```bash
kista admin channel follow acme/nightly upstream:community
# or, one name only
kista admin channel source acme/nightly h3 -set upstream:community -mode auto
```

A mirror's matrix is the server's DuckDB versions (or the upstream's own list), whatever channel
takes it: each channel takes the builds its own DuckDB versions serve. A lazy or pull-through upstream
fetches on a miss in any channel whose rule of the name (with a mode) names it, or, for a name the
channel has no rule of, that follows it as the first upstream listing the name.

### Take a publisher's builds

A publisher that publishes into the catalogue (the [developer kit's
route](publishing.md#publishing-into-the-catalogue); a publisher with a hold publishes so only)
reaches no channel by itself. A channel takes its builds by a rule per name, or by following it;
what it publishes is placed at once by the channels that take it so, after each one's delay:

```bash
kista admin channel source acme/prod geo_tools -set publisher:geo-ci -mode auto
kista admin channel follow acme/nightly publisher:geo-ci                  # auto, a new follow's default
kista admin channel follow acme/staging publisher:geo-ci -mode manual
kista admin channel follow acme/nightly          # the follows, their modes, and the names each skips
```

A follow takes any name of its source, the names DuckDB's repositories have too, in its mode: `auto`
places each new version, `manual` takes the names (their rules, mode `follow`) and leaves each
version to an administrator, who places it by hand. The mode is set when the source is followed and
changed later, the follow keeping its place: `channel follow … -mode`, `PUT …/follows/{source}`
with `{"mode": …}`, or the console's **Follow mode** and **Make manual…** / **Make auto…** (spec
0053 phase 4c). A follow of a publisher takes only
the names the publisher may publish in the channel. Which rule wins a name (spec 0053):

- **a rule of the name stays**, whoever wrote it (an administrator, a placement by hand, a name's
  first release, another follow): a follow whose source it names leaves it as it is (a first
  release's rule of its source becomes the follow's), and a follow whose source it does not name
  loses the name; the channel keeps serving what the rule names;
- **between two follows, the one set first wins a name that has no rule** among those that offer
  it: whose source has a build of it the channel can serve (it fits the channel's DuckDB versions,
  or its C API; checked, neither withdrawn nor revoked, its body not blocked, not purged). A follow
  offering nothing of the name the channel can serve neither takes it nor stands in the way of a
  later follow that does. Adding a DuckDB version or a C API maximum to the channel makes its
  follows look again at the next pass.

A name a follow loses is listed as skipped, with the reason, after the placement pass's next look at
the source (a new build of it, or hourly), and told once per new build of it as the event
`follow.skip` (with the winning source). A channel that must take a name from one source gets a
[rule](#switch-a-names-source) for it beforehand.

### Choose versions by hand

Give the name a `manual` rule and place the version you want:

```bash
kista admin channel source acme/prod geo_tools -mode manual
kista admin channel source acme/prod              # each name's current and newest version
kista admin release place acme/prod -name geo_tools -source publisher:geo-ci -version 1.4.0
```

Placing needs `promote` on the name in the channel, which `admin` does not imply. A placement by hand
is the manual rule (spec 0053): where the name has no rule, it writes the `manual` rule naming the
source, so none is needed beforehand. A channel's administrator places any available version; a
holder of `promote` who does not administer the channel places a version live (active or
deprecated) in the channel's previous channel of the [order](administration/tenants-and-channels.md#the-channels-order),
which must serve the name from that source, with its visibility there (public or private, as a
promotion takes it; a mirror's no wider than its upstream now), and learns of
nothing else (`404`). Its builds for DuckDB versions or platforms that arrive later
follow it. A held version is placed only with `-early`, by a channel administrator; the choice is
recorded in the `release.place` event.

### Know what waits

kista says what waits for an administrator, and when what waits for a hold arrives (spec 0041):

- **A held version's end.** `GET …/catalogue` lists, beside each entry's `held` versions,
  `held_until`: each held version with the moment it leaves held (the latest end of hold of its
  builds held now). `kista admin catalogue list` shows it in its `HELD` column. That is the source's
  hold, which holds a version from a placement by hand; a channel's delay is per rule, below.
- **What a rule waits for.** A channel's `GET …/sources` answers, per rule with a mode, `waiting`:
  the newest version the rule could take that the channel has not had, as the placement pass reads
  its candidates (an entry neither withdrawn nor revoked, under a `manual` rule nor held by its
  source, its body not blocked, for a DuckDB version the channel serves, newer than everything its
  cells have or had from the source, yanked and purged releases included).
  Under an `auto` rule it is what the next look places, once the channel's delay has passed; under a
  `manual` one, what you may place (a version its source holds is not). A rule that places
  automatically also answers `waits_until` while its next placement waits for the channel's delay:
  the earliest end of the delay among its candidates.
- **A tell.** When the placement pass finds a version waiting under a `manual` rule (or a follow's
  rule acting as one: its follow `manual`, or the channel no longer following the source), it writes the event `source.waiting`, once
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

A channel's hold is its **delay**, the one delay (spec 0053): its automatic placements (rules,
follows, its upstreams' home follows included) wait that long after a build's arrival. Time to look at a build,
or to revoke a stolen key before an automatic placement serves it:

```bash
kista admin channel hold acme/prod 2d
```

A channel's delay applies to its automatic placements only, and changing it applies at once. A
source's hold (`kista admin publisher hold`, `kista admin upstream hold`) delays no automatic
placement any more: it holds the source's new versions from a placement by hand (`-early`) and a
promotion only, until spec 0053 phase 4d removes it.

**A stolen key.** Removing a publisher's key with `-purge-held` (`?purge_held=true`) purges every
build published with it that no release holds, whatever its hold; removing the publisher purges
every build of it that no release holds. A build already placed (by a
rule, a follow or by hand) stays where it is, revoked: nothing places or promotes it again, but it
is still served there. **Block its body** (`kista admin block add`) to stop serving it. A channel's
delay is the time to do so before an automatic placement serves a stolen key's build.

### Visibility

A release is public only if its build is, unless the build's source is the tenant itself (its own
source and its publishers): the tenant may release its own private build as public. A mirror's build
is as its upstream is now: private while the upstream is private (or removed), public once it is
made public. The credential or the bundle it came through is a ceiling besides: without
`allow_public`, its releases stay private whatever the upstream says. Making a release private no
longer makes its build private (spec 0053): another channel may still take the build publicly.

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
build it keeps, placed or not, each body once (`429`, `tenant-limit`); purging a build placed nowhere, or a yanked release, frees its room at once.

### Withdraw a publisher's version

A server administrator, never a tenant administrator:

```bash
kista admin catalogue withdraw acme publisher:geo-ci geo_tools 1.4.0 -reason "CVE-2026-0001"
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

Who sets them:

| Source | Who writes the metadata |
| --- | --- |
| any of the tenant's (an upstream, a publisher, `tenant`) | a tenant-wide administrator, or a server administrator |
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
  `catalogue.max_bytes`: a publisher's write beyond it is refused (`429`,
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
  opens) on the tenant's own sources, and each version's builds: platform, DuckDB version or C API,
  state (held until when, withdrawn and why, revoked), visibility and the channels it is placed in. **Place…**
  places a version into a signed channel where the caller holds `promote` on the name (privately, not
  current, or early for a held version, a channel administrator's); **Purge…** deletes a build placed
  nowhere; a server administrator withdraws a publisher's version with **Withdraw…** and a reason.
- A channel's **Sources** tab (its administrators) shows each name's source, the rule's mode, the
  version the channel holds and what waits (`waiting`, and `waits_until` while a hold lasts), and the
  placement pass's last outcome;
  **Change…** switches the source or the mode, **Place…** places a version by hand, **Clear…**
  removes the rule. Beside it are the channel's **hold** and its **Follows**, each with the names it
  skips and why, followed and unfollowed there.

See [Administration console](console.md#screens).
