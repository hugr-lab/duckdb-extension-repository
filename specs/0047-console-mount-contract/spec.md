# Spec 0047: The console's mount contract: a tenant's sections in the host's menu

- **Status**: accepted (2026-12-03; the owner's decisions of 2026-12-03; two reviews applied)
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, the plan of phase 5c, the owner's decision): a tenant has twelve sections: `upstreams` goes (an upstream is the server's), and the publisher keys are the section `publisher-keys`, listed only while `publishers.tenant_keys` is on or the tenant holds a key; spec 0053's phase 5c leaves `tenantSections` so before this spec's code freezes the ids.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-9): `tenantSections` lists the twelve sections of the table below with their ids and their groups' (`sectionIds`, `groupIds` in `TenantArea.tsx`; `NavItem` gains `id` and `sectionId`), `publisher-keys` listed while `publishers.tenant_keys` is on or the tenant holds a key, and always in a server administrator's view of a tenant (who adds its keys whatever the setting); the ids are final. This spec's `menu: 'host'`, `onSections` and the rest are still its own pull request's.
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

kista's console is also a micro-frontend that a host page mounts (spec 0015, contract 1). From
`v0.2.0` the contract only grows (spec 0046), so what a host needs is added before the tag. A host
can draw a tenant's **sections in its own menu**: with the mount option `menu: 'host'` the console
draws no tabs and tells the host the sections the signed-in user has (`onSections`, or the
element's `kista-sections` event): a stable id, the console's label, the host's path, the group, a
count, and which one is shown. The sections exist for the host only while the console is mounted.
`contract` stays `1`. The same pull request makes a **report's page fail closed** when the page's
policy refuses kista's report stylesheet, and states what a host's policy must admit.

## Problem

Verified at `54b2569`, and in Enterest (the one host today) at `29f01fb`.

1. **The embedded console always draws its sections as tabs**
   (`web/console/src/screens/Shell.tsx:53-54`, `:186-218`; `web/console/src/mfe.tsx:316`), and no
   option changes it (`KistaOptions`, `:26-47`).
2. **The host is told a path and a title, never the sections**: `onNavigate` (`mfe.tsx:259-266`)
   and `onTitle`, a word by one of nine path patterns (`:78-82`, `:267-268`), none for eight of a
   tenant's sections. The list is built inside the console from the caller's grants
   (`web/console/src/screens/TenantArea.tsx:70-95`), with the count of decisions that wait.
3. **A host with a menu of its own shows two.** Enterest's left menu
   (`enterest/web/app/src/screens/OrgLayout.tsx:45-54`, `:86-97`) has one item, Repository, for
   the whole console; the sections are tabs inside the page
   (`enterest/web/app/src/screens/Repository.tsx:136`). Its interface pass wants them in the menu.
4. **After `v0.2.0` the shape cannot change** (`specs/0046-forward-compatibility/spec.md:326`,
   `website/docs/compatibility.md:148`; held by `web/console/src/mfe.test.tsx:162`).
5. **A host's policy can silently switch off a report page's protection.** The frame's document
   links kista's one report stylesheet (`web/console/src/lib/report.ts:9-11`, `:27-31`), which is
   what keeps an issuer's page from hiding or recolouring its text with HTML's presentational
   attributes; no policy governs those (`web/console/src/report.css:49-51`, spec 0045,
   `web/console/e2e/report-frame.spec.ts:229-250`). A `srcdoc` frame inherits the page's policy,
   and Enterest's `style-src 'self'` (`enterest/web/app/app.go:39-41`) refuses a stylesheet on
   kista's origin: there `<body text="#fff" bgcolor="#fff">` hides a finding, unseen by the
   console (the frame's origin is opaque).

## Design

### What is added

```ts
export interface KistaSection {
  id: string        // a stable name from the table below: 'catalogue', 'channels', …
  label: string     // the console's own text, in the console's language: 'Catalogue'
  path: string      // the host's full path of the section
  group?: { id: string; label: string }  // 'organisation' | 'audit', with the console's heading
  badge?: number    // how many things wait for the user in the section; absent when none
  current: boolean  // the section the console shows now
}
export interface KistaSections { sections: KistaSection[] }   // may gain members

export interface KistaOptions {
  // … today's options, unchanged
  /** Who draws a tenant's sections: 'console' (the default: its tabs, as today) or 'host'. */
  menu?: 'console' | 'host'
  /** With menu 'host': the user's sections, whole and in the console's order. */
  onSections?: (told: KistaSections) => void
}
```

- **One mechanism, one shape.** `mountKista` takes the callback. The element takes `onSections`
  as a property (read at each call, so it may be set late; there is no replay) and, without it,
  dispatches `kista-sections` on itself (not bubbling, not composed), as the three existing
  callbacks pair with their events (`mfe.tsx:436-438`). The callback's argument and the event's
  `detail` are the same object, `{ sections }`: an object so that it can gain a member. The
  object and the array are new on every call; the host may keep them.
- **`KistaHandle` does not change.** No method to read the list or to go to a section, no icons,
  no way to add, hide, rename or reorder a section.
- **`menu` is read at the mount**, not in `update`; the element reads its `menu` attribute when
  it mounts. A value other than `'host'` is `'console'`.

### `menu: 'host'`

- **A tenant's mount only, for good.** Without `tenant` (the server scope) `menu: 'host'` is the
  console's own tabs and no sections, in every release of this contract: a host may pass the
  value on every mount. A host menu for the server scope, if ever wanted, is a new value or
  option, which an older console reads as `'console'`.
- **Somebody always draws the navigation.** `mountKista` with `menu: 'host'` and no `onSections`
  function is `'console'`: the tabs. On the element the attribute alone is host mode, because
  the event is always dispatched and a listener cannot be detected: an element with
  `menu="host"` and no listener has no navigation, and the docs say so in those words.
- **The console draws no section tabs** (`EmbeddedFrame` without its `nav`): banners and the
  page. Its pages, the links inside them and `onNavigate` are as today.
- **Only while mounted** (the owner's decision): no list before a mount and none outside it.
  Enterest therefore shows the sections only inside its Repository area.
- **A section the caller's grants do not include is not listed.** The list is what the console
  would draw as tabs for this caller (`TenantArea.tsx:70-95`): a channel administrator gets
  `channels` and `stats`, an auditor `events` and `stats`. The list only hides; the API decides.

### When the host is told

- **Nothing told means no sections**: a host treats "never called" and an empty list alike.
- **The rule**: the console keeps the last list told (empty at the mount) and tells the whole
  list, never a difference, whenever it differs from that one **by value**: every member, in
  order. An equal list is not told twice; an empty one is told only after a non-empty one. The
  comparison sits at the one place that tells, so React's double effects repeat nothing.
- **The first call** comes when the tenant's `whoami` has answered and the caller has sections.
  Nothing to administer, an unknown tenant, no token: no call; the page says why.
- **Several calls at a mount are normal**, each replacing the last: a tenant administrator is
  told the list with no current item (the index redirects, `TenantArea.tsx:40`), then with
  `catalogue` current, then with the badge when the queue is read.
- **Calls come after a render**, not inside `mountKista` or `update({ path })`, and **in no
  promised order with `onNavigate`**: the host reads the current item from the list only.
- **Grants lost while mounted** (unreadable after "Try again"): an empty list.
- **`update({ tenant })`** tells an empty list before it returns (if the last was not empty) and
  never the old tenant's after that; the new tenant's follows by the rule. `basePath` is fixed
  at the mount (`mfe.tsx:310`, `:331`): a host whose `basePath` names the tenant remounts, as
  Enterest does (`Repository.tsx:23`, `:90`).
- **After `unmount()` returns nothing is told**, and `unmount` itself tells nothing: a host that
  unmounts, or changes an element's scope, drops the items. The element unmounts a microtask
  after it is disconnected (`mfe.tsx:389-403`): it tells nothing while disconnected, and a moved
  element keeps its console and its list.

### A section's members

- **`path`** is the mount's `basePath` (trailing slashes trimmed, `mfe.tsx:66`) plus the
  console's own path: no query, no trailing slash, `/catalogue` without a `basePath`. **A host
  takes `path` from the item and never builds one from an `id`**, and draws an item only if its
  `path` is below the `basePath` it mounted with.
- **`current`**: true for the one listed section whose path the console's route equals or is
  below **by whole segments** (`/channels/prod` is below `/channels`; `/channelsx` is not), the
  rule the tabs have from `NavLink` (`Shell.tsx:198`). At most one item is current; none on a
  route that is no listed section's (the index before its redirect, "Not found", a page the host
  sent an unlisted caller to).
- **`group`**: sections of one group are next to each other in the list (frozen: a host draws
  each run of equal `group.id` under one heading), and one `group.id` has one `label` in a list.
  Where the ungrouped ones stand is not promised.
- **`badge`**: a positive integer, the count of things that wait for the user in that section;
  absent when there are none, before it is read and when the read failed. Today only `decisions`
  has one (`TenantArea.tsx:34-36`); it changes when the console re-reads its queue, not as a live
  counter, and no request is made for the host's sake. **The meaning is frozen instead of a
  second member** (`badgeLabel`): a host's one phrase, "`<label>`, `<n>` waiting" in its own
  language, is then right for every section, known or not, with no second string to keep in
  step. A host may shorten what it shows ("99+"), not what it says.
- **`label`, `group.label`** are the console's strings in its language (English until `locale`
  is implemented); a host draws them as text and does not translate ids.

### Going to a section

Nothing new. The host navigates its own router to the item's `path` and passes the address on
with `update({ path })` (`navigate(path)` on the element), as for its back button today
(`mfe.tsx:253-256`, `:334`, `:416-418`; Enterest: `Repository.tsx:92-95`). The console follows,
does not echo the move through `onNavigate` (`:255`, `:262`), and tells the list with the new
`current`. A host without `onNavigate` pushes its entry before `update({ path })`.

### The sections and their ids

A tenant has twelve (the router and `tenantSections`, `TenantArea.tsx`; spec 0053's phase 5c, the
owner's decision of 2026-12-10: thirteen before, with `upstreams` and `publishers`):

| Group | Ids, in the console's order |
| --- | --- |
| none | `catalogue`, `decisions`, `channels` |
| `organisation` | `groups`, `access`, `identity`, `publisher-keys`, `blocks`, `licenses`, `limits` |
| `audit` | `events`, `stats` |

- **The meaning of an id is frozen, not the set.** An id is never renamed and never given to
  another section. A section may stop being listed, for a viewer or in a release, and new ids
  may come: a host draws what it is told.
- An id is not a text (`licenses` is labelled "Licences") and not a path (these were taken from
  the routes' first segments, which is no rule). Ids are unique within one list; a host with
  keys of its own (Enterest has `licences`, `reports`) keeps kista's under a prefix.
- **An id names a section, never a card inside one.** `publisher-keys` is listed only while
  `publishers.tenant_keys` is on or the tenant holds a key (spec 0053); a host draws what it is
  told.

### Compatibility: `contract` stays 1

| Host | Console | What happens |
| --- | --- | --- |
| old | old | Today's. |
| old | new | No `menu`: the default `'console'` draws the tabs and calls nothing new. |
| new | old | The console reads only the options it knows (`mfe.tsx:287-323`) and the element ignores a `menu` attribute (`:356`, `:427-439`): tabs, no sections told, so the host adds no items. |
| new | new | The host's menu, no tabs. |

A host **never waits for sections** and never detects a feature. "Old console" is a trial tag
only (`v0.1.x`, outside the rules): every console under the rules has the option. `contract`
could not say this better: Enterest mounts only when `contract === 1`
(`enterest/web/app/src/kista.ts:32`, `Repository.tsx:48`), so a `2` would switch the page off.

**Frozen from `v0.2.0`**: `menu`, its two values, the default and the two fallbacks to
`'console'` (no `tenant`; `mountKista` without `onSections`); `onSections`, `kista-sections`,
their one argument `{ sections }`; a section's members and their meanings; the rules of "When
the host is told"; the meaning of each of the twelve ids and of `organisation` and `audit`.

**A later release may** add a section or a group, stop listing a section, change a label, the
order or which grants show a section, give another section a badge, add a member to a section or
to `{ sections }`, take `menu` in `update`. So a host draws the list as it comes, **an id or
group it does not know by its `label`**; ignores unknown members; never requires an id to be
present; never reads the list as a permission.

### The title and the focus

- **`onTitle` covers every section** (the smaller choice: eight rows in a table, `mfe.tsx:78-82`,
  against a duty on every host): for a tenant's route it gives the label of the section the
  route is in, in both menu modes. A host that sets the document's title from `onTitle`, as
  Enterest does (`Repository.tsx:71-73`), needs nothing new.
- **The console moves the focus.** In host mode, when `update({ path })` takes the console to
  another section than the one shown (not to the path it is at, which is how a host echoes the
  console's own moves), the console focuses the page's `h1`, as it does after a dismissed warning
  (`web/console/src/components/ui.tsx:305-312`). Today no route change moves focus, which suited
  tabs beside the content; a host's menu is far from it in the tab order. Each of the twelve
  pages has its `h1` checked (eleven use `PageTitle`, `ui.tsx:87-97`).

### A report's page fails closed

- **The probe.** Before it builds a report's frame the console loads the report stylesheet's
  URL itself: a `<link rel="stylesheet" media="not all">` beside the frame's place (fetched, never
  applied). The page's policy governs that load as it governs the frame's. On `load` the frame
  is built as today. On `error` (the policy refuses it, or it cannot be fetched) **no frame is
  shown**: "The page cannot be shown here: this site does not allow kista's report stylesheet,
  which keeps a page from hiding its own text", with **Download the page** where spec 0045's
  rule allows a download (`ReportPage.tsx:62-64`, `:83-88`; the file inlines the stylesheet from
  the bundle, `report.ts:47-53`). A success is remembered for the page's life; a failure is tried
  again by "Show the page again".
- It holds standalone too (a proxy that rewrites the console's policy) and needs no option.
- **What a host's policy must admit**, in the mount docs as security requirements:
  - `style-src`: kista's module assets, `<kista>/ui/mfe/assets/` (`vite.mfe.config.ts`,
    `web/console/console.go:123-143`). **Required for a report's page**; without it the console
    shows no report page (before this spec: a page whose text an issuer could hide).
  - `frame-src 'none'` (or a `default-src` that gives it), so a link in an issuer's page cannot
    navigate the frame; inline styles stay blocked. As the docs say today.
  - `img-src data:` for a report's images: a report page may carry `data:` images and nothing
    else (spec 0045's frame policy, `report.ts:10`). A host that does not admit them shows the
    page with broken images; nothing is hidden by that, so it is not probed.
- **Enterest** (a note): its `style-src 'self'` is a security fix to ship on its own, before or
  with the menu work; until then a kista with this spec shows its users the refusal and the
  download.

### Not in this spec

The theme: `Theme` stays `'light' | 'dark'` and the embedded default `light` (`mfe.tsx:24`,
`:297`, `:433`); `system` and a three-way standalone switch are out of this release. A host that
follows the system calls `update({ theme })` itself (Enterest: `Repository.tsx:97-104`). `locale`
stays reserved; when it is implemented labels follow it and ids do not change.

### What Enterest then builds (not normative)

- `kista.ts`, `Repository.tsx`: the two options; `onSections` guarded by the effect's `stop`
  flag; the list cleared in the cleanup and whenever the console is not mounted.
- `OrgLayout.tsx`: the list lifted to state beside the organisation (a setter in the outlet
  context); nested items under Repository as plain links (not `NavLink`s) with their state from
  the list, group headings, the badge and its phrase; the Repository item no longer the current
  page while a section is. The title and the focus need nothing.
- `app.go` and its test: `style-src` (the security fix above) and `data:` in `img-src`.
- Two layout decisions: below `md` twelve 44 px items stand above the page; and the items
  arrive after the console's reads on every entry, pushing the menu's later items down.

## Security

- **The same realm, usually two origins.** The module runs in the host's page, in an open shadow
  root (spec 0015; `mfe.tsx:291`); kista's API is another origin (`ui.allowed_origins`) or
  proxied. The host mints every token and can read the console's DOM, so the console trusts its
  host entirely and the menu gives the host nothing more. Another script of the page can forge
  or hear `kista-sections`; it is in that realm too.
- **What the host is told**: ids, labels and headings are constants of kista's source; `path` is
  the host's `basePath` and a constant; `current` is what `onNavigate` already says; one number
  is the tenant's, the count of waiting decisions, which the host's token can read. The set of
  sections reflects the grants in the token the host minted. No name, document or key.
- **No right is decided by the host.** `menu` is compared with a constant; no string of the
  host's is rendered, stored or sent. `update({ path })` to a section not listed shows what the
  API answers; a path outside `basePath` goes to the default page (`mfe.tsx:69-76`). The host
  renders `label` as text and links only to a `path` below its own `basePath`.
- **A report's page**: a missing stylesheet is refused, not tolerated (above). The probe proves
  the page's policy admits the URL the frame's `meta` policy names; that the frame's inherited
  policy answers as the page's is held by the e2e in Chromium, and checked by hand in Firefox
  and Safari before the tag.

## Accessibility

The mount docs assign:

- **The host**: items are real links to `path` inside its navigation landmark. Exactly one item
  in the menu has `aria-current="page"`: the one whose `current` is true. While a section is
  current, the parent item (Enterest's Repository) is not the current page: it carries
  `aria-current="true"` or nothing (a router's `NavLink` would mark both). A group is a labelled
  group. A badge's accessible name is "`<label>`, `<n>` waiting". Items appear and disappear
  without moving focus.
- **The console**: the title for every section and the focus on the page's heading after a move
  the host asked for (above); it never moves focus when the list changes.

## Testing

**Unit** (`web/console`, Vitest):

- `mfe.test.tsx`, defaults: today's options draw the tabs and call nothing new; so do an unknown
  `menu`, `menu: 'host'` without `onSections`, and a server-level mount with both; `contract`
  is `1` (`:162`).
- `mfe.test.tsx`, host mode: no `nav`, the page drawn; a tenant administrator's calls ending in
  twelve ids in order with `catalogue` current, each a new object; a channel administrator's
  and an auditor's lists; a caller with nothing: no call; `current` by segment (`/channels/prod`
  yes, an unlisted route none); `update({ path })` to another section: the new `current`, no
  `onNavigate`, the focus on the `h1`; to the path already shown: no call, no focus move; the
  badge present, absent, told again when it changes; `update({ tenant })`: an empty list before
  it returns, nothing of the old tenant after; no call after `unmount()`; `onTitle` for each id.
- The element: `menu` attribute; `kista-sections` with `detail.sections`; the `onSections`
  property wins over the event and may be set before the element is defined (`mfe.tsx:366-373`
  gains the key); nothing dispatched after a disconnect; a moved element tells nothing again.
- **The contract fixture**, beside the `contract` assertion: the twelve ids and two group ids
  as a literal table; what `tenantSections` offers a tenant administrator has no id outside it
  and each known id at its section, so a rename fails and a new id must be added to the table.
- The frame (`screens/k4.test.tsx:419-431`): a third case, the host's menu, draws no links.
- `lib/report.test.tsx`: the probe's `error` shows no `iframe`, the text, and the download only
  for a downloadable page; `load` shows the frame; "Show the page again" probes again.

**End to end**:

- `e2e/mfe.spec.ts` with the test host's `?menu=host`: the tenant's sections are in the host's
  menu and not in the console; a click moves the address, the page, the one `aria-current` item
  and the focus; back moves them back; a reload on a deep path restores the current item;
  opening a channel keeps `channels` current; the server's console on the page keeps its tabs.
  The two existing tests run unchanged.
- `e2e/report-frame.spec.ts`, two more modes with the probe (taken from `lib/report.ts`, as the
  prefix is). **A strict host** in Enterest's shape (`default-src 'none'`, no `frame-src`,
  `style-src 'self' <kista>/<the assets path>/`, `img-src 'self'`): the probe loads, the frame is
  shown, the presentational-attributes and no-navigation cases pass, the `data:` image is not
  shown. **A refusing host** (`style-src 'self'`): the probe errors, no frame. The file's
  header is corrected: today's embedded mode admits kista's whole origin.
- `web/console/console_test.go` (skipped without `dist`): `mfe/assets/` holds exactly one
  `report-*.css`, the path the docs name.

**Enterest** (its repository): the menu from a fake module (an unknown id by its label, a module
that never tells, no items after the cleanup), its policy test, and a report's page on its bench.

## Docs and earlier specs

- `website/docs/console.md`, "Micro-frontend" (`:321-367`): the option, the callback and event,
  the members, the ids, the timing rules, going to a section, unknown ids, the element's edges,
  the two accessibility lists, and the policy requirements as security requirements; "A
  report's page" (`:229-262`): the probe and the refusal.
- `website/docs/compatibility.md` (`:148`, `:158-161`): the mount contract's "never" column
  gains "rename an id or give it to another section"; a host tolerates unknown ids and members.
- Spec 0015: a line in its contract section pointing here. Spec 0045: the probe.

## Delivery

One pull request. About 170 lines of console code (the option and the one place that tells, ids
on `NavItem`, the frame's third mode, the titles, the focus, the test host's menu), 30 for the
probe, 400 of tests (70 of them the probe's and the two e2e modes), 120 of docs.

## Alternatives considered

- **The host hardcodes the list.** It would repeat kista's rules for which grants show which
  section, miss new ones, and have no `current` or count.
- **An `iframe` of the standalone console.** The host could not draw the sections either, and
  the console refuses to be framed by default (`web/console/console.go:179-196`).
- **A second contract number.** Nothing breaks; a host that compares for equality, as spec 0046
  tells it to, would turn the console off.
- **A static list for the host's other pages.** The owner decided against it: it needs a token
  and requests outside a mount.
- **`badgeLabel`; the host owning the title and the focus; a docs-only rule for the report
  stylesheet.** Each leaves a host more to get wrong, and the last one the only host did get
  wrong, unseen.
- **The theme's `system` value.** Out of this release; a later release may add it.
