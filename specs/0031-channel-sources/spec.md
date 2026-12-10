# Spec 0031: A name's source in a channel

- **Status**: implemented (part 1: the store, intake, serving, switching over the API and the CLI;
  part 2: the console's Sources tab and the DuckDB end to end)
- **Changed by** [0037](../0037-distributor-in-a-tenant/spec.md) (PR 2): tenant reservations are removed, so "a distributor's tenant reservations remain available" no longer holds; reserved names are the server's (and an upstream's in its tenant) only.
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: in "What changes in spec 0009", "Tenant shadows … stay as they are" goes with the shadows (a passthrough channel serves every name its upstreams brought), and "Reserved names … stay" goes: the source rule alone decides.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: no distributor's publisher and no distribution admin remain; the refusal of a distribution admin's grants goes with them.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 4a): precedence: a rule of a name stays, whoever wrote it (a follow whose source it does not name loses the name), and the follow set first wins only a name with no rule; a placement by hand, the tenant's own upload by hand included, writes the `manual` rule where the name has none, not a rule without a mode; a passthrough channel's rule names its follow's source only.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 4b): a mirror no longer writes a name's rule by its arrival (its home channel's follow does), nor is its cell `other_source`: it fetches the name into the catalogue, and the channel's rule decides; a successor takes the removed upstream's rules and releases when it is added, when an entry is added to it and when its `*` discovers a name, not at its first arrival (until 0053's phase 5a).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 4d): the removal: succession goes: a rule naming a removed source counts as none and records the source it replaced (`channel_sources.replaced`), whose releases alone the channel serves until the rule's source has a current release of the name; every rule has a mode (migration 0066 converts the rules without one); `follow_skips` goes (`follow.skip` is told once per new build).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-3): the publishers become the tenant's keys: the sources are `upstream:<id>` and the tenant's own, `tenant:<id>` (shown `tenant:<name>`): `publisher:<id>` and the bare `tenant` go; the tenant's own source takes `auto` rules and is followed as any source, and the placement pass places from it.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5b-5): a channel's source resolves server-wide: `tenant:<a tenant's name>` (any tenant's own source), `upstream:<name>` (an upstream's name is unique among the server's live upstreams), `upstream-id:<id>` (a removed upstream's too); labels are read for the sources an answer names. Until 5b-6 a rule takes another tenant's own source, never another tenant's upstream (`400`).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5b-6): a rule takes any upstream, the server's (5b-5's `400` for another tenant's upstream goes).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5c-1): a removed source is named by the form that reaches it, a removed upstream `upstream-id:<id>`, a deleted tenant `tenant:<name>`, in every answer and event (no `upstream:(removed)`), and `source.set` names the source resolved.
- **Date**: 2026-10-22
- **Author**: vgsml, Claude

## Summary

A channel serves each extension name from one **source**: a mirror (an upstream of the channel), a
publisher, or the tenant itself. The source of a name in a channel is set when the name first lands
there, by whoever brings it, and a channel administrator can change it. Releases from other sources
are kept out: a publication is refused, a mirror's cell is not taken. Switching the source serves the
other source's releases at once, and switching back restores the first. This replaces spec 0009's
"a replacement wins" with "the selected source wins", so a tenant that mirrors DuckDB's or
another repository's extensions and also takes builds from a distributor (Enterest) under the same
name sees one of them in a channel, the one it chose, and never a silent mix.

## Problem

A tenant can get an extension name from several places: a mirror of DuckDB's core or community
repository, a mirror of another kista, its own CI publishing, a distributor publishing into it
(Enterest's pipeline, its spec 0003). Today kista decides between them by kind (spec 0009):

- a **replacement** (anything not mirrored) wins over a mirror whatever the order: a publication
  under a name a mirror provides needs only a grant naming it, and the mirror's cells become
  `shadowed`; a mirror cannot take a name a replacement holds, and adding an upstream entry for it is
  refused (`409`);
- two publishers of the same name in one channel simply both publish: versions mix in one index.

So a distributor's build silently replaces what a tenant mirrors, or the tenant's CI and a
distributor interleave versions of one name. What the owner wants (2026-10-22): no names reserved up
front; the channel keeps what it serves until its administrator chooses otherwise; the first to land
a name automatically becomes its source; conflicts never land; the choice is per channel.

## Design

### Sources

Every release records its **source** (a new column, set at insert, never changed):

| Source | Releases |
| --- | --- |
| `upstream:<upstream>` | mirrored by that upstream of the channel (a run, a pull-through fetch, a bundle import) |
| `publisher:<publisher>` | published or promoted by a request signed with that publisher's key (spec 0023) |
| `tenant` | everything else: an administrator's `release add`, a publication or promotion by a tenant principal holding `publish` or `promote` |

A **promotion** keeps the source of the release it promotes, whoever promotes it: a build Enterest
published into `incoming` and an administrator promoted to `prod` is Enterest's publisher's in `prod`
too. The `upstream:` form names the upstream by its id internally and by its name in answers; a
removed upstream's releases keep it (shown as removed).

### The selected source of a name in a channel

```text
channel_sources   channel_id fk, name, source, set_by, set_at;   pk (channel_id, name)
```

- **Arrival sets it.** A release inserted for a name that has no selected source in the channel sets
  it, in the release's transaction, under the channel lock (`set_by` the release's actor). That is
  the "automatic" choice: the first to land.
- **A release from another source is kept out**, checked again under the channel lock before the
  insert:
  - a publication or an administrator's add answers `409` (`type …/source`), naming the channel's
    source for the name; nothing is stored;
  - a promotion likewise, into the target channel;
  - a mirror's cell is `other_source` (a new cell outcome), decided before the download, and asked
    again at each run (so a switch takes effect at the next run);
  - pull-through never offers a name whose source in the channel is another than the upstream.
- **Serving reads only the selected source's releases**: the index, the resolver, `.well-known`'s
  keys are unchanged; the snapshot (spec 0003) keeps the selection, and a change bumps the channel's
  `release_version`. Releases of other sources (there before a switch) stay stored and keep their
  state; they are listed to administrators with `selected: false`, and never served.
- **Switching.** A channel administrator (admin on the channel; a tenant administrator) sets the
  source: `PUT /api/v1/tenants/{t}/channels/{c}/sources/{name}` with `{"source": "…"}`, any source
  the tenant has (an upstream, a publisher, `tenant`; an upstream of another channel is the source of
  mirrored releases promoted from it), whether it has
  releases there yet or not. The new source's stored releases are served at once; a mirror fills in
  at its next run, a publisher publishes. `DELETE …/sources/{name}` clears it: the next arrival sets
  it again. `GET …/sources[/{name}]` lists the selections, each with the sources that have releases
  of the name in the channel (what a switch could serve now). CLI: `kista admin channel source
  <tenant>/<channel> [<name> [-set <source> | -clear]]`. Events: `source.set`, `source.clear` (the
  name, the source before and after, whether it was an arrival). Answers and events name sources
  as `tenant`, `upstream:<name>`, `publisher:<name>` (a removed one's as `upstream:(removed)`,
  `publisher:(removed)`), and `PUT` takes them so (changed by 0053, phase 5c-1: a removed upstream is
  `upstream-id:<id>`, a deleted tenant `tenant:<name>`, the form that reaches it).
- **Yanks and blocks are unchanged**: a yanked release of the selected source is not served; the
  name is then served by nothing until a release of the source is current again or the source is
  switched. Nothing falls back to another source by itself.
- **The same body takes the slot** (found in implementation; gone with spec 0033, where a slot is
  its source's and each source releases the body in its own): a slot is never replaced, so a release
  of the name's source whose body the slot already holds from another source takes that release:
  its source becomes the name's source (a `release.source` event; the release keeps its origin
  and provenance, which say how its body came). The same body arriving for a name without a source
  (cleared) sets it, as any arrival. Without it, a switch to a source that brings the same
  bodies (a publisher republishing what another published, an upstream added again) could never
  serve those versions.
- **A removed upstream's names pass to its successor** (found in implementation; with spec 0033's
  slots per source, the successor takes every release of the removed upstream under the name in the
  channel, and its purged slots, so their states and choices stay): an upstream
  removed and added again (a new id) would otherwise find its names held by a source that no
  longer exists, and its bodies in slots it cannot take. So an upstream arriving at a name whose
  source is a removed upstream's takes the name (`source.set`, `arrival: true`, `before` the removed
  one), with the releases of the same bodies. Only an upstream's intake succeeds one (not a
  promotion of a mirrored release); a publisher's or the tenant's release under such a name is
  refused as any other source's.
- **A promotion takes what the source channel serves**: the releases of its source of the name.

### What changes in spec 0009

- "A replacement published into the channel later wins" and the `shadowed` cell outcome for it go:
  a mirror whose name another source holds is `other_source`; a publication under a name a mirror
  holds is refused until the channel's administrator switches the source.
- Adding an upstream or an entry whose name has releases of another source in the channel is no
  longer refused: the entry is added, its cells are `other_source` until a switch.
- Two upstreams of one channel still never list the same name (spec 0009's collision rule stays).
- **Tenant shadows** (passthrough channels, spec 0009 phase 1b) are about autoloading DuckDB's core
  builds and stay as they are.
- Reserved names (specs 0008, 0030) stay: they decide who may publish or promote a name; the source
  decides which arrival a channel takes.

### Existing data

Migration 0032 (`min_reader 32`: an older replica would serve another source's releases):
- `releases.source` filled from what each release recorded: `upstream:` for upstream releases (the
  upstream from the release's actor, `system:upstream:<tenant>/<name>`, or its cell), `publisher:`
  for releases whose actor is a publisher, `tenant` otherwise; a promotion's (origin `promotion`)
  from the earliest other release of the same build in the tenant, the one it was promoted from,
  else `tenant`. From now on a promotion copies the source of the release it promotes.
- `channel_sources` filled for every (channel, name) with a release that is not yanked: the source
  of the replacement spec 0009 serves today if there is one, else the mirror's, the newest current
  release first. A channel that held one name's releases from several non-mirror sources (an
  administrator's add and a publisher's CI) serves the newest's only from then on; the upgrade notes
  say so.
- A mirrored release whose upstream cannot be found (removed before the migration) gets
  `upstream:` (a removed upstream's), which a later upstream of the channel succeeds.

### Index and API answers

- The index (spec 0007) shows the selected source's releases only, as today's view: an anonymous or
  install caller sees no other source.
- `GET …/extensions/{ext}/releases` (administrators, publishers) lists every source's releases with
  `source` and `selected`; administrators see sources there, not in the index (as built).

## Security

- **Fail closed and explicit**: a second source never lands silently, and nothing falls back to
  another source by itself (a yank leaves the name unserved rather than serving a mirror the tenant
  stopped trusting). A switch is a channel administrator's act, audited.
- **Who may switch** is who may administer the channel: a publisher (even with `publish` on the
  name), an install principal or a distributor cannot. A distribution admin (spec 0030) holds no
  `admin` on channels, so it cannot take a name from a tenant's mirror; it can only publish into a
  name that is unselected or already its publisher's.
- **Existence**: an answer that names a channel's source goes to callers who may publish or
  administer there; others get spec 0007's `404`.
- **Clearing opens the name**: after `DELETE …/sources/{name}`, the next release of the name sets
  its source, whoever brings it (a publisher with publish on it, the next mirror run). An
  administrator who wants a given source sets it rather than clearing.
- **A distributor's grants**: a distribution admin's grants of `publish` and `promote` to a group
  (which promoting out of a channel needs: publish on the source channel) let the group's own
  publications in as the tenant's source, but only where the name has no other source: a channel
  whose name is the distributor's publisher's refuses them. (As first built, those grants went to
  publishers only; Enterest's design needs its organisations' administrators to promote, the owner
  decided on 2026-10-23.)
- **Signing** is unchanged: only stored, signed releases of the selected source are served.

## Testing

- The store suite on three dialects: the column and the table, arrival under concurrent inserts
  (one source wins, the other refused), switching, the migration's backfill.
- Intake: a mirror's cell `other_source` before download, taken after a switch at the next run;
  pull-through skips; publications and promotions refused with `409` naming the source; a promotion
  keeps its source.
- Serving: the index and the resolver show only the selected source; a switch is seen at once (the
  snapshot), switching back restores.
- e2e: a tenant mirrors an extension, another source's build under its name is refused, the
  administrator switches, DuckDB installs that build, switches back, installs the mirror's (as built,
  the other source is the tenant's own build; publishers' refusals and switches are covered by the
  SDK end to end and the API tests); the console's Sources tab shows, clears and switches.

## Alternatives considered

- **Reserving names up front** (the catalogue in every tenant, spec 0030's tenant reservations):
  needs a distributor to know every tenant's names in advance and decides globally what a channel
  should decide. Kept in kista for whoever needs it, not used by Enterest.
- **The first to land always wins, no switching**: a tenant could never move from a mirror to a
  distributor's build without yanking and re-adding.
- **Per tenant instead of per channel**: a tenant could not try a distributor's build in a `nightly`
  channel while `prod` keeps the mirror.
- **Keeping "a replacement wins"**: the silent replacement is the problem.

## Changes to earlier specs

- **0003**: snapshots carry the channel's selections.
- **0007**: index rows of the selected source only; the `source` field for administrators.
- **0008**: publications and promotions refused (`409`) under another source.
- **0009**: replacements no longer win by kind; `other_source` replaces `shadowed` for that case;
  entries for names another source holds are allowed.
