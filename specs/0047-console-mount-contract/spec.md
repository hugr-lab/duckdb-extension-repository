# Spec 0047: The console's mount contract: a tenant's sections in the host's menu

- **Status**: draft
- **Date**: 2026-12-03
- **Author**: vgsml, Claude

## Summary

kista's console is also a micro-frontend that a host page mounts (spec 0015, contract 1). From
`v0.2.0` the contract only grows (spec 0046), so what a host needs is added before the tag. One
thing is added: a host can draw a tenant's **sections in its own menu**. With the mount option
`menu: 'host'` the console draws no tabs and tells the host the sections the signed-in user has
(`onSections`, or the `kista-sections` event of the element): a stable id, the console's label,
the host's path, the group, a count, and which one is shown. The sections exist for the host only
while the console is mounted. Nothing else changes; `contract` stays `1`.

The theme is **not** changed here: `light` stays the embedded default, and the value `system` and
a three-way standalone switch (the first draft's) are out of this release.

## Problem

Verified at `54b2569`, and in Enterest (the one host today) at `29f01fb`.

1. **The embedded console always draws its sections as tabs.** `Shell` returns `EmbeddedFrame` for
   an embedded mount (`web/console/src/screens/Shell.tsx:53-54`), which draws a `nav` of pill links
   above the content (`:186-218`). `mountKista` always renders `<FrameProvider embedded>`
   (`web/console/src/mfe.tsx:316`) and no option changes it (`KistaOptions`, `:26-47`).
2. **The host is told a path and a title, never the sections.** `onNavigate` gives the host's full
   path (`mfe.tsx:259-266`); `onTitle` a word by one of nine path patterns (`:78-82`, `:267-268`).
   The list lives inside the console: `tenantSections` builds it from the caller's grants
   (`web/console/src/screens/TenantArea.tsx:70-95`), with the count of decisions that wait
   (`:34-36`, spec 0041), and offers it to the frame (`web/console/src/lib/frame.tsx:73-79`).
3. **A host with a menu of its own shows two.** Enterest's area has a left menu
   (`enterest/web/app/src/screens/OrgLayout.tsx:45-54`, `:86-97`) with one item, Repository, for
   the whole console; the tenant's sections are a second row of tabs inside the page
   (`enterest/web/app/src/screens/Repository.tsx:136`). Its interface pass wants them in the left
   menu, under Repository.
4. **After `v0.2.0` the shape cannot change.** The rule for the mount contract is "add optional
   options and exports; never change `contract`" (`specs/0046-forward-compatibility/spec.md:326`,
   `website/docs/compatibility.md:148`), held by a test (`web/console/src/mfe.test.tsx:162`).

## Design

### What is added

```ts
export interface KistaSection {
  id: string        // a stable name from the table below: 'catalogue', 'channels', …
  label: string     // the console's own text, in the console's language: 'Catalogue'
  path: string      // the host's full path of the section, in the form onNavigate gives
  group?: { id: string; label: string }  // 'organisation' | 'audit', with the console's heading
  badge?: number    // a count beside the label (the decisions that wait); absent for 0
  current: boolean  // the section the console shows now
}

export interface KistaOptions {
  // … today's options, unchanged
  /** Who draws a tenant's sections: 'console' (the default: its tabs, as today) or 'host'. */
  menu?: 'console' | 'host'
  /** With menu 'host': the user's sections, whole and in the console's order; called again
   *  whenever the list, a badge or the current one changes. */
  onSections?: (sections: KistaSection[]) => void
}
```

- **One mechanism, the existing one.** `mountKista` takes the callback. The element takes
  `onSections` as a property and, without it, dispatches `kista-sections` with the list as
  `detail`: exactly how `onNavigate`, `onTitle` and `onUnauthorized` pair with their events today
  (`mfe.tsx:436-438`). The event is dispatched on the element and, like the others, neither
  bubbles nor is composed. The element reads the `menu` attribute when it mounts (not observed).
- **`KistaHandle` does not change.** No method to read the list, none to go to a section, no
  icons, no way to add, hide, rename or reorder a section.
- **`menu` is read at the mount**, not in `update`. A value other than `'host'` is `'console'`.

### `menu: 'host'`

- **A tenant's mount only.** In a server-level mount (no `tenant`) the option does nothing: the
  console draws its tabs and tells no sections. The hosts that draw a menu mount a tenant; the
  server scope has a second level (an opened tenant) that this shape does not carry, and adding
  it later is an addition.
- **The console draws no section tabs**: the banners and the page only (`EmbeddedFrame` without
  its `nav`). Its pages, links inside them and `onNavigate`, `onTitle` are as today.
- **Only while mounted** (the owner's decision). There is no list before a mount and none
  outside it. The first call comes when the caller's grants are known (after the tenant's
  `whoami`); until then the host has no sections. `unmount` tells nothing: a host that unmounts
  removes the items itself. Enterest therefore shows them only inside its Repository area.
- **The list is whole, never a difference**, in the console's order, and is told again each
  time it differs from the last one told: the grants become known, the route moves to another
  section, the count changes, `update({ tenant })` (an empty list at once, then the new
  tenant's). An equal list is not told twice. A caller with nothing to administer, an unknown
  tenant or no token is an empty list or no call; the console says why in the page, as today.
- **A section the caller's grants do not include is not listed.** The list is what the console
  would draw as tabs for this caller (`TenantArea.tsx:70-95`): a channel administrator gets
  `channels` and `stats`, an auditor `events` and `stats`. The list only hides; the API decides.
- **`path`** is `basePath` plus the console's own path (`/catalogue`): a host's router link to it
  is a link to its own page.
- **`current`**: true for the section whose path the console's route is at or below (a release's
  page is below `channels`), the rule the tabs use today. At most one item is current; none on a
  path that is no section's.
- **`badge`**: today only `decisions` has one, the length of the decision queue the console
  already reads (`TenantArea.tsx:34-36`). It changes when the console re-reads the queue (after a
  decision made in it, on a reload), and the list is then told again. It is as fresh as the
  console's own tab was, not a live counter; the console makes no request for the host's sake.
- **Labels and group headings are the console's strings** in its language (English until
  `locale` is implemented). A host draws them as text and does not translate ids.

### Going to a section, and keeping `current` in step

Nothing new. The host navigates its own router to the item's `path` and passes the address on
with `update({ path })` (`navigate(path)` on the element), as it does for its back button today
(`mfe.tsx:253-256`, `:334`, `:416-418`; Enterest: `Repository.tsx:92-95`). The console follows,
does not echo that move through `onNavigate` (`:255`, `:262`), and tells the list again with the
new `current`. When the console itself moves (a link in a page), the host hears `onNavigate` and
then `onSections`. The host marks the current item from the list, never from its own guess: the
console is the one source, so the two cannot disagree for longer than one call. A host without
`onNavigate` (the console keeps the history) pushes its entry before `update({ path })`.

### The sections and their ids

A tenant has thirteen (the router and `tenantSections`, `TenantArea.tsx:41-61`, `:70-95`):

| Group | Ids, in the console's order |
| --- | --- |
| none | `catalogue`, `decisions`, `channels`, `upstreams` |
| `organisation` | `groups`, `access`, `identity`, `publishers`, `blocks`, `licenses`, `limits` |
| `audit` | `events`, `stats` |

- An id is the first segment of the section's path; it is an identifier, not a text (`licenses`
  is labelled "Licences", `decisions` "Needs a decision", `stats` "Statistics").
- **An id names a section, never a card inside one.** That keeps the list stable across the two
  accepted specs that change these screens. Feeds are a block of the Upstreams screen
  (`web/console/src/screens/Upstreams.tsx:10`, `:195`), not a section: spec 0050 replaces it with
  a short list of document issuers on the same screen, and `upstreams` stays ("one ordinary
  upstream for every source"). Spec 0049's Credentials card is on the Upstreams screen too
  (`specs/0049-tenant-credentials/spec.md:439-443`). Neither adds, removes or renames an id, and
  no id is named after feeds, issuers or credentials.
- Items of one group are next to each other; ungrouped items come first.

### Compatibility: `contract` stays 1

Both members are optional additions in the sense of spec 0046's row. The four combinations:

| Host | Console | What happens |
| --- | --- | --- |
| old | old | Today's. |
| old | new | The host passes no `menu`: the default `'console'` draws the tabs and calls nothing new. |
| new | old | The console reads only the options it knows (`mfe.tsx:287-323`) and the element ignores a `menu` attribute (`:356`, `:427-439`): it draws its tabs and never tells sections. The host has no items to add to its menu and shows the console as before. |
| new | new | The host's menu, no tabs. |

So a host **never waits for sections**: until the first call, and with a console that never
calls, its menu has no kista items and the console is complete by itself. `contract` cannot say
any of this better: Enterest mounts a module only when `contract === 1`
(`enterest/web/app/src/kista.ts:32`, `Repository.tsx:48`), so a `2` would switch the page off.

**Frozen from `v0.2.0`**: `menu` and its two values, the default; `onSections`, `kista-sections`;
the members `id`, `label`, `path`, `group.id`, `group.label`, `badge`, `current`; the thirteen
ids and the two group ids, each naming its section for good. **Removing or renaming an id is a
breaking change.**

**A later release may** add a section (a new id) or a group, change a label, the order or which
grants show a section, add a badge to another section, add a member, list the server scope. So
a host:

- draws the list as it comes; **an id or a group it does not know is drawn by its `label`**
  (without an icon of the host's), and a member it does not know is ignored;
- uses a known id only to attach what is its own (an icon), never requires a particular id to
  be present, and never reads the list as a permission.

### Not in this spec

- **The theme.** `Theme` stays `'light' | 'dark'` (`mfe.tsx:24`); a mount without `theme`, or with
  another value, is light (`:297`, `:433`). A host that follows the system listens itself and
  calls `update({ theme })`, which needs no remount (Enterest: `Repository.tsx:97-104`). The
  standalone switch (`Shell.tsx:15-39`) is unchanged.
- **`onTitle`** keeps its nine patterns; a host with the sections has the current label.
- **`locale`** stays reserved; when it is implemented labels follow it and ids do not change.

### What Enterest then builds (not normative)

Its Repository page mounts with `menu: 'host'` and lifts the list to `OrgLayout`, which draws the
items under Repository while that page is mounted and drops them on unmount. It keeps comparing
`contract` with 1, and adds kista's stylesheet to its policy (below).

## Security

- **The same realm, usually two origins.** The module is imported into the host's page and runs
  there, in an open shadow root (spec 0015; `mfe.tsx:291`); kista's API is another origin
  (`ui.allowed_origins`) or proxied under the host's. The host mints every token and can read the
  console's DOM: the console trusts its host entirely, and this spec gives the host nothing more.
- **What the host is told**: ids, labels and group headings are constants of kista's source;
  `path` is the host's own `basePath` and a constant; `current` is what `onNavigate` already
  says. One number comes from the tenant: the count of waiting decisions, which the tab showed in
  the page and which the host's token can read from the API. The set of sections reflects the
  caller's grants, which are in the token the host minted. No name, document or key is in it.
- **No right is decided by the host.** The host chooses who draws the menu, a closed choice
  compared with a constant; no string of the host's is rendered, stored or sent. It cannot add or
  hide a section in the console. `update({ path })` to a section not listed shows what the API
  answers for that caller; a path outside `basePath` goes to the default page (`mfe.tsx:69-76`).
- **The host renders `label` as text**, never as markup.
- **A report's page in the embedded console** (spec 0045). The frame is an `iframe` with an empty
  `sandbox` and a `srcdoc` (`web/console/src/screens/ReportPage.tsx:65`) whose prefix links
  kista's one report stylesheet under a `meta` policy (`web/console/src/lib/report.ts:9-11`,
  `:27-31`). A `srcdoc` frame is not a navigation, so a host policy with `frame-src 'none'` (or
  `default-src 'none'` and no `frame-src`) still shows it: the embedded cases of
  `web/console/e2e/report-frame.spec.ts` (`:40-41`, `:167`) run under exactly that. But the frame
  inherits the host's policy, so the stylesheet loads only if the host's **`style-src` admits
  it**. The mount docs already require this (`website/docs/console.md:360-366`); they gain the
  precise source, the module's assets directory. Enterest's policy today has `style-src 'self'`
  alone (`enterest/web/app/app.go:39-41`): there the page shows **unstyled** (and its `data:`
  images are refused by `img-src 'self'`), not blank. Enterest adds `<kista>/ui/mfe/assets/` to
  `style-src`, the path it already allows in `font-src`. This is independent of the menu and is
  **to verify on Enterest's bench**; kista's side needs no change.

## Accessibility

In host mode the console draws no `nav`, so the host's menu is the only one. The mount docs state
what the host owes the user, which the console's tabs did before (`Shell.tsx:194-213`):

- items are real links to `path` (a new tab works) inside the host's navigation landmark;
- the current item carries `aria-current="page"`, taken from `current`, not colour alone;
- a group is a labelled group (its `label` as the heading);
- a badge has a text for screen readers (the console's was "`, 3 waiting`"), not a bare number;
- the items appear and disappear without moving focus (the console does not take it either).

## Testing

**Unit** (`web/console`, Vitest):

- `mfe.test.tsx`, the default mode: today's options draw the tabs and nothing new is called; an
  unknown `menu` value is the default; `contract` is `1` (the assertion at `:162` stays).
- `mfe.test.tsx`, `menu: 'host'`: no `nav` in the shadow root and the page still drawn; a tenant
  administrator's list (thirteen ids in order, labels, paths under `basePath`, groups,
  `catalogue` current); a channel administrator's and an auditor's shorter lists;
  `update({ path })` to another section: one more call, `current` moved, no `onNavigate`; a move
  inside a section: no call; the badge present, absent for none, told again when it changes;
  `update({ tenant })`: an empty list, then the new one; a server-level mount with
  `menu: 'host'`: tabs, no call.
- The element: the `menu` attribute, `kista-sections` with the list as `detail`, `onSections` set
  before the element is defined (`mfe.tsx:366-373` gains the key).
- **The contract fixture.** The repository keeps wire fixtures for formats (`testdata/wire/1/`)
  and a constant's assertion for the mount contract; a test beside it holds the thirteen ids and
  the two group ids against what `tenantSections` offers a tenant administrator, so a renamed or
  dropped id fails as a changed `contract` would. Adding an id means adding it to the test.
- The frame (`screens/k4.test.tsx:419-431`): a third case, the host's menu, draws no links.

**End to end** (`web/console/e2e/mfe.spec.ts`; the test host `mfe-host` on another origin):

- with `?menu=host` the test host mounts the tenant's element with `menu="host"` and draws a
  list from `kista-sections`: the sections are in the host's menu and not in the console; a
  click moves the address, the console's page and the item with `aria-current`; the browser's
  back button moves all three back; opening a channel from the page keeps `channels` current;
  the server's console on the same page keeps its tabs;
- the two existing tests run unchanged, without the parameter.

**Enterest** (its repository): the menu from a fake module (an unknown id drawn by its label, a
module that never tells: no items), and on its bench a report's page styled under its policy.

## Docs and earlier specs

- `website/docs/console.md`, "Micro-frontend" (`:321-367`): the option, the callback and event, a
  section's members, the table of ids, how a host goes to a section, what it does with an
  unknown id, the accessibility list, and the report stylesheet's source for `style-src`.
- `website/docs/compatibility.md` (`:148`, `:158-161`): the ids are part of the mount contract; a
  host tolerates unknown ids and members.
- Spec 0015: a line in its contract section pointing here.

## Delivery

One pull request: the option and callback in `mfe.tsx`, an `id` and a group id on `NavItem`, the
frame's third mode, the test host's menu, tests, docs. About 150 lines of code, 300 of tests, 80
of docs.

## Alternatives considered

- **The host hardcodes the list.** It would repeat kista's rules for which grants show which
  section, show sections a newer console dropped for the caller and miss new ones, and have no
  `current` or count. Every console release would need a host release.
- **An `iframe` of the standalone console.** The host could not draw the sections either; it
  breaks one address bar, the host's sign-in (`getToken`) and theme, and the console refuses to
  be framed by default (`web/console/console.go:179-196`).
- **A second contract number.** Nothing breaks, so the number has nothing to say; and a host
  that compares for equality, as spec 0046 tells it to, would turn the console off.
- **A static list for the host's other pages** (sections before a mount). Decided against by the
  owner: it needs a token and requests outside a mount.
- **The theme's `system` value.** Out of this release (the owner's decision); a later release
  may add it.

## Follow-ups

- The server scope's sections for a host (the platform shell), when one needs them.
