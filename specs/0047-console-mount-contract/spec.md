# Spec 0047: The console's mount contract: the sections in the host's menu, and the theme

- **Status**: draft
- **Date**: 2026-11-19
- **Author**: vgsml, Claude

## Summary

kista's console is also a micro-frontend that a host page mounts (spec 0015, contract 1). From
`v0.2.0` the contract is frozen: a later release only adds to it (spec 0046). Two things a host
needs are missing and are added here, before the freeze. A host can draw the console's **sections
in its own menu**: the console tells it the sections the signed-in user has, with their labels,
order and the current one, tells it again when they change, and stops drawing its own tabs when the
host asks. And the **theme** takes a third value, `system`, which the console follows by itself;
the standalone console gets the same three choices. Both are optional additions: a host that passes
nothing new sees the console exactly as today, and `contract` stays `1`.

## Problem

Verified in the code at `f6ba7e6`, and in Enterest (the one host today) at `29f01fb`.

1. **The embedded console always draws its sections as tabs.** `Shell` returns `EmbeddedFrame` for
   an embedded mount (`web/console/src/screens/Shell.tsx:53-54`), which draws one `nav` of pill
   links per group above the content (`:186-218`). `mountKista` always renders
   `<FrameProvider embedded>` (`web/console/src/mfe.tsx:316`), and no option changes it
   (`KistaOptions`, `:26-47`).
2. **The host is told a title and a path, never the sections.** `onNavigate` gives the host's full
   path (`mfe.tsx:260-265`); `onTitle` gives a word by one of nine path patterns
   (`:78-82`, `:267-268`), and none for Upstreams, Groups, Access, Identity, Publishers, Blocks,
   Licences or Limits. The list itself lives only inside the console: each screen offers its
   sections to the frame (`web/console/src/lib/frame.tsx:73-79`), by the caller's grants
   (`web/console/src/screens/TenantArea.tsx:70-95`) or the server gate
   (`web/console/src/screens/Server.tsx:55-63`), with the count of decisions that wait
   (`TenantArea.tsx:34-36`, spec 0041).
3. **A host with a menu of its own shows two.** Enterest's area has a left menu
   (`enterest/web/app/src/screens/OrgLayout.tsx:45-54`, `:58-111`) with one item, Repository, for
   the whole console; a tenant's thirteen sections are a second row of tabs inside the page
   (`enterest/web/app/src/screens/Repository.tsx:136`). Its coming rework wants them in the left
   menu.
4. **The theme is `light` or `dark` only.** `Theme = 'light' | 'dark'` (`mfe.tsx:24`); anything
   else at the mount is `light` (`:297`), and the element ignores another value (`:406`, `:433`).
   The host **can** change it after the mount, without a remount: `update({ theme })` (`:326-336`,
   tested in `web/console/src/mfe.test.tsx:72-74`) and the element's `theme` attribute (`:356`,
   `:406`, `mfe.test.tsx:166-167`). What is missing is "follow the system": a host that wants it
   listens to `prefers-color-scheme` itself and calls `update`, as Enterest does
   (`Repository.tsx:9-10`, `:97-104`).
5. **The standalone console follows the system only at its first load.** `initialTheme` takes the
   stored choice, else the system's setting at that moment (`Shell.tsx:15-23`,
   `web/console/src/main.tsx:7`); a later change of the system's setting is not followed, and
   after one click of the switch (`Shell.tsx:25-39`, `:131-134`) the choice is stored for good:
   there is no way back to the system's.
6. **After `v0.2.0` none of this can change shape.** The mount contract's rule is "add optional
   options and exports; never change `contract`" (spec 0046,
   `specs/0046-forward-compatibility/spec.md:326`; `website/docs/compatibility.md:148`), held by a test (`mfe.test.tsx:162`). What is added now is
   added in its final shape.

## Design

### What is added

```ts
export type Theme = 'light' | 'dark' | 'system'          // + 'system'

export interface KistaSection {
  id: string        // a stable name: 'catalogue', 'channels', … (the table below)
  label: string     // kista's own text, in the console's language: 'Catalogue'
  path: string      // the host's full path of the section, as onNavigate gives paths
  heading?: string  // the heading the item stands under: 'Organisation', 'Audit', 'Tenant acme'
  badge?: number    // a count beside the label (the decisions that wait); absent for 0
  current: boolean  // the section the console shows now
}

export interface KistaOptions {
  // … today's options, unchanged
  theme?: Theme
  /** Who draws the sections: 'console' (the default: tabs above the content, as today) or
   *  'host' (the console draws none). */
  menu?: 'console' | 'host'
  /** The sections of the signed-in user, in the console's order; called again whenever the list,
   *  a badge or the current one changes. */
  onSections?: (sections: KistaSection[]) => void
}
```

`KistaHandle` does not change: `update({ theme })` takes the third value, and `update({ path })`
is how a host goes to a section. Nothing else is added: no icons, no method to ask for the list,
no way to add, hide or reorder a section.

### The sections

- **The list is what the console would draw**, in the same order, for the same caller: the
  sections `tenantSections` and the server scope offer to the frame today. So it depends on the
  caller's grants, and on anything a later release makes a section depend on (what the tenant
  has), without a change here. It is flat: an item names the heading it stands under, and items
  with the same heading in a row are one run, as the console draws them (`frame.tsx:21-29`).
- **`path`** is `basePath` plus the console's own path of the section: the same form as
  `onNavigate`'s, so a host's router link to it is a link to its own page.
- **`current`** is true for the section whose path the console's route is at or below (a release's
  page is below Channels), by the rule the tabs use today. In a tenant's mount at most one item is
  current. In the server scope with a tenant opened, Tenants and the opened tenant's section are
  both current, as both rows of tabs show today.
- **`heading`**: `Organisation` and `Audit` in a tenant. In the server scope the opened tenant's
  first items stand under `Tenant <name>` (`Server.tsx:191`), its later ones under `Organisation`
  and `Audit`; the server's own five have none.
- **`id`** is fixed per section and unique in a list:

  | Scope | Ids, in the console's order |
  | --- | --- |
  | a tenant | `catalogue`, `decisions`, `channels`, `upstreams`, `groups`, `access`, `identity`, `publishers`, `blocks`, `licenses`, `limits`, `events`, `stats` |
  | the server | `tenants`, `versions`, `reserved`, `credentials`, `server-events` (then an opened tenant's, as above) |

  A host uses an id to attach what is its own (an icon, a translation); it draws an id it does not
  know by its `label`.
- **When the host is told.** The console calls `onSections` with the whole list (never a
  difference) each time the list differs from the one it told last: when the caller's sections are
  first known (after the scope's `whoami`), when the route moves to another section, when the count
  of waiting decisions changes, when the server scope opens or leaves a tenant. An equal list is
  not told again. Before the first call the host has no sections. An empty list is told when
  there stop being any: after `update({ tenant })`, until the new tenant's are known, and when the
  scope turns out to offer nothing. `unmount` tells nothing: the host that unmounts drops its own
  menu items. The last list told is kept per mount, not per router, so a tenant change is seen.
- **Going to a section** needs nothing new. The host navigates to the item's `path` in its own
  router and passes it on with `update({ path })` (`navigate(path)` on the element), as it does for
  its back button today (`mfe.tsx:253-256`; Enterest: `Repository.tsx:92-95`). The console follows,
  does not report that move back through `onNavigate`, and tells the new current section through
  `onSections`. A host that left the history to the console (no `onNavigate`) pushes the entry
  itself before `update({ path })`.
- **`menu: 'host'`** makes the embedded frame draw no tabs: the banners and the page only. It is
  read at the mount and is not part of `update`: a host that draws the menu draws it for the life
  of the mount. Another value is `console`. `onSections` is called in either mode (a host may want
  the current section for a breadcrumb and keep the tabs).
- **`onTitle`** is unchanged, gaps included: a host that draws the menu has the current item's
  label.
- **A scope with nothing to show** (not an administrator, no such tenant, no token) is as today: the
  console says so in the page; the host's list is empty.

### The theme

- **`system`** in `theme` at the mount, in `update({ theme })` and in the element's `theme`
  attribute: the console follows `prefers-color-scheme`, at once and whenever it changes, with one
  `matchMedia` listener per mount, removed on `unmount` and when the host names `light` or `dark`.
- **`data-kista-theme` on the host element stays `light` or `dark`**: the theme in force, never
  `system`. The stylesheet (`web/console/src/styles.css:39-58`), a report's frame, which reads and
  watches that attribute (`web/console/src/screens/ReportPage.tsx:31-41`), and the host's own
  styles keyed on it need no change.
- **The default stays `light`**: a mount without `theme` is light, as today (`mfe.tsx:297`). A
  value the console does not know is `light` at the mount and is ignored in `update` and in the
  attribute (today `update` would write it to the element as it came, `:334`, `:302`).
- **A change needs no remount**: `update` re-renders the same tree (`mfe.tsx:334-336`); what a
  person was editing is kept. This is today's behaviour, now stated and tested.
- **A host that follows the system itself** by calling `update` with `light` or `dark` keeps
  working; with `system` it can drop its listener.
- **The host's colours** are as before: the variables set on the element win in either theme
  (`styles.css:15-16`).

### The standalone console

The same three choices, so that "follow the system" means the same in both:

- the choice is `system` unless the person chose `light` or `dark` here before; `system` follows
  the system's setting while the page is open, not only at its load;
- the top bar's switch becomes a choice of three (system, light, dark) in place of the toggle;
- `localStorage`'s `kista.theme` holds `light` or `dark` as today, and no entry means `system`: a
  stored choice is kept as it is, and choosing `system` removes the entry;
- the sign-in card's logo (`Shell.tsx:222`) follows the theme in force.

One small function, shared by `main.tsx` and `mfe.tsx`, resolves a choice to `light` or `dark`,
writes `data-kista-theme` and listens while the choice is `system`.

### The custom element

`<kista-console … theme menu>`:

- `theme` takes `system` too; it stays an observed attribute;
- `menu` is read when the element mounts (it is not observed);
- `onSections` is a property like the other callbacks, set before or after the element is
  upgraded (`mfe.tsx:366-373`); without it the element dispatches `kista-sections`, its `detail`
  the list.

### Compatibility: `contract` stays 1

- **A host written against today's shape keeps working unchanged.** It passes neither `menu` nor
  `onSections`, so the console draws its tabs and calls nothing new; its `theme` is `light` or
  `dark`, which mean what they meant; `update`, `unmount`, the events and `data-contract` are as
  they were. Enterest at `29f01fb` is such a host: it mounts a module only when `contract === 1`
  (`enterest/web/app/src/kista.ts:32`, `Repository.tsx:48`), so a `2` would turn the page off in
  every Enterest that has not been rebuilt.
- **Everything here is an optional addition** in the sense of spec 0046's row for the mount
  contract: one optional option, one optional callback (and its event), one more value where the
  host chooses. 0046 forbids changing `contract`, and nothing here needs it.
- **The product is unreleased**: `v0.1.x` are owed nothing (spec 0046), so there is no installed
  host to keep. The number stays 1 because nothing breaks, not because something old must run.
  Contract 1, as frozen, is the shape `v0.2.0` ships: spec 0015's plus this spec's.

**Frozen from `v0.2.0`**, besides what spec 0015 fixed:

- the names and meanings of `menu` (`console`, `host`), `onSections` and `kista-sections`, and the
  default: no `menu` means the console's own tabs;
- a section's members `id`, `label`, `path`, `heading`, `badge` and `current`, their types and
  meanings; the list being whole, in the console's order;
- each id in the table: it names that section for good and is never given to another;
- `theme`'s three values, `light` as the default, and `data-kista-theme` being `light` or `dark`.

**A later release may**: add a section (a new id), drop one from a caller's list, reorder them,
change a label or a heading (they are text for people), add a member to a section, add an option
or a callback. So a host:

- draws the list as it comes, an unknown id by its label, and ignores a member it does not know;
- never waits for a particular id, and never treats the list as a permission: the API decides;
- reads a module that never calls `onSections` (none after `v0.2.0`; a trial build before this
  spec) as "no sections": that console draws its own tabs.

## Security

- **The trust between the host and the console today.** The module is imported into the host's
  page and runs in its realm, with no frame between them (spec 0015). The host mints every token
  the console uses (`getToken`), can read and change the console's open shadow root
  (`mfe.tsx:291`), and decides what the page loads. The console therefore trusts its host
  entirely: a hostile host needs none of this contract. The host trusts kista's module with its
  page and with tokens for the audiences it chooses to issue (Enterest: one,
  `enterest/web/app/src/kista.ts:53`), and lets the module in by path in its policy
  (`enterest/web/app/app.go:40`). This spec changes neither side.
- **What the host can do through the new surface**: choose who draws the tabs, and one of three
  themes. Both are closed choices compared with constants; an unknown value falls back to the
  default. No string of the host's is rendered, stored or put in a request by them. Going to a
  section is `update({ path })`, which exists: a path outside `basePath` goes to the scope's
  default page (`innerPath`, `mfe.tsx:69-76`), and a path the caller may not open shows what the
  API answers.
- **What the host cannot do**: add, rename, hide or reorder a section inside the console, reach a
  page the caller's token does not open, or learn anything from kista: the console makes no new
  request for this, and the server is not changed at all.
- **What the host is told**: `id`, `label` and `heading` are constants in kista's source
  (`TenantArea.tsx:75-93`, `Server.tsx:57-61`); `path` is the host's own `basePath` and the
  console's route; `current` is where the console is, which `onNavigate` already says. Two things
  come from the tenant, and the host has both already: the opened tenant's name in the server
  scope's `heading` and `path` (it is in the paths `onNavigate` gives), and `badge`, the number of
  decisions that wait, which the tab in the shadow root shows today and which the host's own
  token for the tenant can read from the API. The set of sections follows the caller's grants,
  which the host put in the token it minted.
- **The list is not authorisation.** As in the console, it only hides (`lib/context.tsx:13-14`):
  a host that shows a link the caller may not use shows a page that says so.
- **A host renders `label` and `heading` as text**, never as markup: they are plain strings, and
  the server scope's heading carries a name from the address.
- **The theme** reads `prefers-color-scheme` in the person's own browser and sends nothing. The
  standalone console's stored choice is read as one of two words, as today (`Shell.tsx:17-18`).
- **Fail closed** has nothing to guard here: every fallback (an unknown `menu`, an unknown theme,
  no `onSections`) is today's behaviour.

## Testing

**Unit** (`web/console`, Vitest):

- `mfe.test.tsx`, the default: a mount with today's options draws the tabs, calls no new callback
  it was not given, and `contract` is `1` (the existing assertion stays).
- `mfe.test.tsx`, the sections:
  - a tenant administrator's list: the ids in order, labels, paths under `basePath`, headings,
    `catalogue` current; a channel administrator's shorter list with `channels` current; an
    auditor's;
  - `menu: 'host'`: no navigation in the shadow root, the page still drawn; an unknown `menu`
    value draws the tabs;
  - `update({ path })` to another section's path: one more call, the current one moved, no
    `onNavigate` for it; a move within a section: no call;
  - the badge: a count when decisions wait, absent for none, a new call when it changes;
  - `update({ tenant })`: an empty list, then the new tenant's; a tenant with nothing to
    administer: an empty list;
  - the server scope: the five ids; with a tenant opened, both current items and the
    `Tenant <name>` heading;
  - the element: the `menu` attribute, `kista-sections` with the list as its detail, `onSections`
    set before the element is defined.
- A test that holds the frozen ids: the table above against what the two scopes offer, so a
  renamed id fails as the `contract` constant would.
- `mfe.test.tsx`, the theme: `system` with `matchMedia` stubbed dark and light; a change of the
  system's setting moves `data-kista-theme` with the mounted tree kept (an input's typed value is
  still there); `update` from `system` to `dark` removes the listener, and `unmount` does; an
  unknown value is light at the mount and ignored in `update` and in the attribute; no `theme` is
  light.
- The frame (`screens/k4.test.tsx`, beside the embedded and standalone cases at `:419-431`): with
  the host's menu, no links and no headings are drawn.
- The standalone theme: no stored entry follows the system and its changes; a stored `dark` stays
  dark whatever the system says; choosing `system` removes the entry; storage refused still
  switches for the page. A report's frame takes the theme in force when the choice is `system`
  (`lib/report.test.tsx`).

**End to end** (`web/console/e2e/mfe.spec.ts`, the test host `mfe-host` on another origin):

- the test host draws a menu from `kista-sections` when asked (`?menu=host` on the tenant's
  console; the server's keeps its tabs, so one page shows both modes): the tenant administrator's
  sections are in the host's menu and not in the console; a click on one moves the address, the
  console's page and the current item; the browser's back button moves all three back; opening a
  channel from the page keeps Channels current;
- the theme: the host's control sets `system`; Playwright's `emulateMedia({ colorScheme })` turns
  the console dark and light with no remount; the existing light and dark case stays;
- the existing two tests run unchanged, without `?menu=host`: today's shape.
- `e2e/console.spec.ts`: the standalone switch's three choices, and `system` following
  `emulateMedia`.

**Enterest's side** (in its repository, with its change):

- unit, against a fake module: the sections it is told appear in its menu in the order told, with
  the current one marked; a click navigates and calls `update({ path })`; an empty list and a
  module that never tells any leave the menu with the one Repository item; an id it does not know
  is drawn by its label and an unknown member is ignored; leaving the page and an unmount remove
  the items; `contract` is still compared for equality with 1;
- unit, the theme: its choice of three is kept for the person and passed as `theme` at the mount
  and by `update`, never by a remount;
- end to end on its bench, with kista at a pin that has this spec: a person's way through the
  menu into two of kista's sections and back, the accessibility check on the page with the
  host's menu, and both themes.

## Changes to earlier specs and docs

- **Spec 0015**: its contract block and "Frame and lists" gain a line pointing here (`menu`,
  `onSections`, `system`); the standalone switch is of three.
- **`website/docs/console.md`**, "Micro-frontend": the two options, a section's members, the ids,
  `kista-sections`, `system`, and how a host goes to a section; "Screens": the host's menu beside
  "the tabs, embedded"; the standalone theme's three choices.
- **`website/docs/compatibility.md`**: under the mount contract's row, what is frozen and what a
  host must tolerate (the two lists above).

## Alternatives considered

- **Contract 2.** Nothing breaks, so the number has nothing to say; it would switch the console
  off in every host that compares for equality, which spec 0046 tells hosts to do.
- **`onSections` alone, its presence turning the tabs off.** The element always has a way to
  report (an event), so presence means nothing there; and a host may want the current section
  while keeping the tabs. One explicit option costs a line.
- **A method to go to a section (`go(id)`).** A second way to navigate beside `update({ path })`,
  with the same questions about the host's history answered twice.
- **A method to read the sections (`handle.sections()`).** The list arrives after `whoami`, so a
  getter is empty when a host would first call it; the callback tells when there is something.
- **The sections before the mount** (a function that reads `whoami` and returns them, so a host
  lists them on its other pages). It needs a token and requests outside a mount, and a second
  place that decides what a caller sees. A host that wants them there keeps the console mounted.
- **Groups of sections as a tree.** The console has two levels (a scope's group, a heading in
  it); a flat list with a heading per item draws the same menu and is one type.
- **Icons in the list.** kista's are components of its own icon library; a host has its own set
  and maps them by id.
- **The host passes its menu's labels, or hides sections.** That is configuration of the console
  from outside; a host that wants other words maps ids to its own texts.
- **`system` as the default of the embedded theme.** A host written against today's shape that
  passes no theme would change from light to the system's.
- **The theme left to the host** (it listens and calls `update`, as Enterest does). It works, and
  stays allowed; but each host writes the same listener, and "system" would not be a value the
  host can store and pass as it is.
- **`data-kista-theme="system"` with a media query in the stylesheet.** Every reader of the
  attribute (the stylesheet, a report's frame, a host's styles) would need the query too.

## Follow-ups

- **Localisation**: `locale` is still reserved (spec 0015); labels are English until then, and a
  host that needs another language maps ids.
- **The platform shell** (hugr) mounts the server scope too: it reads the same list, with the
  opened tenant's sections under their heading.
- **`onTitle`'s gaps** (no title for eight of a tenant's sections, nor three of the server's): a
  host with the sections does not need it; filling the table is an addition any release may make.
