---
title: Administration console
---

# Administration console

kista serves a web console for its administrators at `/ui/`. It does nothing the
[HTTP API](api.md) does not: every action is a management API call made with the signed-in user's
own token, authorised exactly as a `curl` request would be. The console's own checks only hide what
the user cannot do.

The same build is also a **micro-frontend**: the hugr platform's shell can mount it beside other
components. The design is in
[spec 0015](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0015-console/spec.md).

## Building it in

The console is a React application in `web/console/`, embedded in the `kista` binary at build time.

```bash
make console    # npm ci && npm run build in web/console (needs Node 22)
make build      # go build -o bin/kista ./cmd/kista, embedding web/console/dist
```

`make console` writes `web/console/dist/app/` (the standalone console) and `web/console/dist/mfe/`
(the micro-frontend module). Run it before `make build`. A binary built without it serves a
placeholder page at `/ui/` that says so, and no micro-frontend; everything else works.

Other targets:

| Target | What it does |
| --- | --- |
| `make console-test` | typecheck, unit tests, licence check |
| `make console-e2e` | Playwright against `kista serve` with Keycloak in Docker (run `make console` first) |

## How it is served

- `/ui/` is served on **https** listeners only, like the API; on http it answers `404`.
- `/ui` redirects to `/ui/`. A path without a file extension gets the application (it routes
  itself); a missing file with an extension is `404`. Only `GET` and `HEAD` are allowed.
- Three scopes, each its own page load:
  - `/ui/`: the landing page, which asks where to sign in;
  - `/ui/server/…`: server administration;
  - `/ui/t/{tenant}/…`: a tenant.
- Each scope gets its own **Content Security Policy**: no inline script, `connect-src` and
  `form-action` limited to kista and that scope's identity providers, `frame-src 'none'` (the one
  frame the console builds, [a report's page](#a-reports-page), is never navigated to a URL), and
  `frame-ancestors` from `ui.frame_ancestors` (none by default). A tenant's identity provider never appears in another
  scope's policy.
- `Referrer-Policy: no-referrer` and `X-Content-Type-Options: nosniff` on every answer. Hashed assets
  are cached for a year; `index.html` and the micro-frontend module are `no-cache` with a strong
  ETag, so an upgrade is picked up at once.

`ui.enabled: false` turns off `/ui/`, the console's API routes and CORS.

## Configuration

```yaml title="kista.yaml"
ui:                           # file-only
  enabled: true               # default true
  environment: staging        # a badge in the header; at most 32 characters
  allowed_origins: []         # shells on other origins that mount the micro-frontend
  frame_ancestors: []         # who may frame the standalone console; default none
  connect_src: []             # extra connect-src origins (a proxy, an OTel collector)
  server_clients:             # the console's clients at server issuers; none: no server sign-in
    - issuer: ops             # a name from auth.server_issuers
      client_id: kista-console
      scopes: [openid, profile, offline_access]   # the default
      audience_parameter: ""  # e.g. "audience" for an IdP that takes it as a parameter
```

| Setting | Meaning |
| --- | --- |
| `ui.enabled` | serve the console (default `true`) |
| `ui.environment` | a badge in the console's header |
| `ui.allowed_origins` | exact origins (`https://host[:port]`, `http` only on loopback, no path, no `*`) allowed by CORS on `/ui/mfe/*` and `/api/v1/*` |
| `ui.frame_ancestors` | origins that may frame the standalone console |
| `ui.connect_src` | extra origins the console may connect to |
| `ui.server_clients` | one public (PKCE) client per server issuer, for server sign-in |

A server client's `scopes` must include `openid` (at most 20 scopes). See
[Configuration](configuration.md) for the rest of the file.

## Sign-in

The console signs in with OpenID Connect, Authorization Code with PKCE, as a public client. kista
has two kinds of identity, and a token is one or the other (see [Access](access.md)), so the two
scopes sign in separately.

### Server scope

1. Configure `auth.server_issuers`, `auth.server_admins` and `auth.server_audiences`.
2. Register a public client at the server issuer with the redirect URI
   `https://<public host>/ui/server/callback`, and list it in `ui.server_clients`.
3. Open `/ui/`, choose **Server administration**, pick the issuer.

The console asks for a token for the server audience (the first of `auth.server_audiences`). It
opens only for a token whose `GET /api/v1/whoami` says `administrator: true`; another server token
sees "not a server administrator".

### Tenant scope

A tenant's administrators sign in through the tenant's own issuer records. A record offers console
sign-in once it has a **console client**:

1. Register a public client at the tenant's identity provider with the redirect URI
   `https://<public host>/ui/t/<tenant>/callback`.
2. Attach it to the issuer record:

   ```bash
   kista admin -config kista.yaml issuer console acme corp-idp -client-id kista-console
   # [-scopes openid,profile,offline_access] [-audience api://kista-acme] [-audience-parameter audience]
   kista admin -config kista.yaml issuer console acme corp-idp -remove
   ```

   Over the API: `POST /api/v1/tenants/{t}/issuers/{name}/console` with
   `{client_id, scopes, audience_parameter, audience}` and `If-Match: "<issuer id>"`; `DELETE` removes
   it. The issuer's answer (`GET …/issuers/{name}`, to its administrators and auditors) carries it
   as `console`, with `created_at` and `created_by` (spec 0040), and its `id`.
3. Open `/ui/`, type the tenant's name, and pick the issuer.

`audience`, when set, must be one of the tenant's audiences; otherwise tokens are requested for the
canonical `<public_url>/<tenant>`. Setting a console client makes the issuer's URL public through
`GET /api/v1/tenants/{t}/console`. A server issuer cannot be a tenant's console issuer.

The console opens for a token whose tenant `whoami` shows `holds_admin` (an `admin` grant on the
tenant, a channel, an extension or an extension group) or `holds_audit`. A token holding neither
sees "Nothing to administer here".

### Sessions

- The landing page never redirects to an identity provider on its own: it shows the provider's host
  and waits for a click.
- Access and refresh tokens are kept in memory only; only the PKCE state is in `sessionStorage`.
- Management needs a token issued within `auth.admin_token_max_age`. The console renews through the
  refresh token before that, and before the token expires. If renewal fails, a banner offers a
  popup sign-in, so a form being edited is kept.
- A `401` triggers one renewal and one retry. A `404` means "not there, or not yours".
- Every change sends the `If-Match` it read; a `412` re-reads and says the object changed.
- A `429 tenant-limit` or `catalogue-full` is shown with its detail (which limit, or the source's
  cap) and never retried: waiting does not clear it (spec 0038). Other `429`s (a busy server) are
  retried after their `Retry-After` where the console retries (a bundle's chunks).
- Sign-out revokes the refresh token where the provider supports it, then ends the provider session.

## Screens

The tenant's sections appear according to the caller's grants: tenant administrators see all of
them; channel and extension administrators see their channels and extensions; auditors see events.
A tenant administrator's home, standalone or embedded (and a server administrator's in an opened
tenant), is the **Catalogue**, with **Needs a decision** under it and its count (spec 0041); anyone
else's is **Channels**, a channel's administrator's too, though it reads the
[catalogue](catalogue.md) with its channels' rules. The sidebar (or the tabs, embedded) groups them:
the work on the catalogue and the channels first, then **Organisation** (Groups, Access, Identity,
Publisher keys, Blocks, Licences, Limits) and **Audit** (Events, Statistics). A tenant has these
twelve sections, each with a stable id that is neither its label nor its path
([spec 0047](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0047-console-mount-contract/spec.md)):
`catalogue`, `decisions`, `channels`; in `organisation`, `groups`, `access`, `identity`,
`publisher-keys`, `blocks`, `licenses`, `limits`; in `audit`, `events`, `stats`. A channel's
administrator has Channels and Statistics, an auditor Events and Statistics, an extension group's
administrator Channels, Groups and Statistics. **Publisher keys** is listed while
[`publishers.tenant_keys`](configuration.md#publishers) is on (the tenant's answer's
`tenant_keys`) or the tenant holds a key, in a server administrator's view of a tenant too; with
the setting off and no key its page stays at its address, `…/publisher-keys`, where a server
administrator adds one (or `kista admin tenant publisher-key add`). Standalone,
**Switch** beside the scope's name goes back to the landing, to sign in to the server's
administration or another tenant (each scope signs in on its own).

| Section | Who | What it does |
| --- | --- | --- |
| **Catalogue** | tenant administrators | the home (spec 0041): the [catalogue](catalogue.md), as the tenant reads it, a matrix of every name from the sources the tenant has to do with: its own source (the [sources list](catalogue.md#the-sources-a-tenant-reads)'s `own`) and those its channels rule or follow (spec 0053 phase 5b-5; the queue's "In no channel" covers those only); the source choice offers every source the tenant reads (the sources list, a removed one as "`<name>` (removed)"), and one the home did not read is read when chosen (`GET …/catalogue?source=`), its rows offering **+ Rule…** as the others do (once a rule names it, the home reads it), (its icon, summary and versions, taken-back ones marked) against the tenant's signed channels (in [the channels' order](administration/tenants-and-channels.md#the-channels-order)'s sequence, then the others by name, on the entry page too), each column headed by the channel's follows and hold; a cell shows the channel's rule (its mode and current version), the version that waits (**→ waits**, less a skip), when the next automatic placement is while a hold lasts, a failed placement, "serves it from …" when the channel's rule names another source, and **+ Rule…** (or **Set rule…** where the channel has one). Filtered by name prefix and source; "decisions wait" links to the queue. **Add a build…** (a tenant administrator, never an extension's: spec 0053 phase 5b-1; not shown to the tenant's principals while [`publishers.tenant_keys`](configuration.md#publishers) is off, which the tenant's answer says as `tenant_keys`) [adds a build to the catalogue](publishing.md#publishing-into-the-catalogue) from a `.duckdb_extension` file: its name is taken from the file name and its version and platform from its footer, read in the browser (kista reads it again and decides; a field the file does not tell is left empty to type), private unless public is chosen. A compressed file (`.duckdb_extension.gz`) is not sent: upload the uncompressed extension; nor is a DuckDB-Wasm (`wasm_*`) build, which kista does not take. A build the catalogue holds already is said so |
| Entry page | tenant administrators; a channel's administrator reaches it by its URL, seeing its channels' rules and placements only (no Place… on a removed source, nothing the tenant's administrators edit, purge or take back) | one name with every source of it side by side, a removed one's too, shown as "`<name>` (removed)" (a removed upstream's entry, `upstream-id:<id>`, and a deleted tenant's, `tenant:<name>`, have a page as any entry has; while the sources list is being read, or its read failed, **Place…**, the licence panel and the purge of a removed source's build are not offered): its icon (64 px) and summary; **Rules**, each channel's rule for the name edited in place (its source and mode; the unsaved changes listed, one change per channel on **Save**), with the channel's downloads of it over 30 days, **Promote…** from the channel (a placement in another channel from this channel's source of the name, spec 0053 phase 4d) and **Clear…**; then per source its links (docs, homepage, repository: each opens in a new tab with `rel="noopener noreferrer"`, its host, and its port when it names one, shown beside it in ASCII form) and licence text, its licence (the tenant's own and the server's, the server's marked `server` and, of two, the one served marked) and the licence keys its builds declare, whether its [documents](attachments.md#who-sees-a-document) are shown in the tenant, for a source not the tenant's own (on this page its row is read by tenant administrators, an auditor who also administers a channel, and a server administrator; a server administrator in the server's view of the tenant shows them with **Show its documents**, after a confirmation naming the tenant and the source and saying that what the tenant's members read cannot be taken back by a later hide, and hides them at once with **Hide its documents**; the focus then on the line saying the state, and the page's **Reports** read again), **Edit…** of the metadata on the tenant's own source (the [sources list](catalogue.md#the-sources-a-tenant-reads)'s `own`), never on another source's, another tenant's or an upstream's (the API refuses it, `403`; a server administrator writes an upstream's) (the summary, the links, the licence text, a PNG file, or removing the icon). The dialog starts from the metadata as the API answers it when it opens, not from the page's copy, with the server's [`metadata`](configuration.md#metadata) bounds from the same answer; the write sends the whole metadata, the icon not changed by its hash. A write the API refuses leaves the dialog open with what was typed; when the icon changed meanwhile (`409`) the metadata is read again and the same **Save** goes through. Another writer's change of a text member made while the dialog is open is still overwritten, and each version's builds, their state (taken back, and when), visibility and where each is placed; a taken-back version shows its reason, of any source (the builds' `withdrawn_reason`), and the tenant's own source's a **Take-backs** card, its take-back rows paged, each with when and who took it back. **Place…** places an available version into a signed channel where the caller holds `promote` on the name (which `admin` does not imply), privately or not current, at once (a channel's delay holds automatic placements only); **Purge…** deletes a build no release holds, a taken-back one too (its row stays a tombstone), offered on the tenant's own source's builds (the tenant's route) and, to a server administrator in the server's view of the tenant, on a removed source's build (a deleted tenant's, a removed upstream's) through `DELETE /api/v1/catalogue/builds/{id}`, its dialog saying that a build another tenant's channel holds is refused until the version is taken back and a server administrator drops its releases (to a server administrator it names `kista admin catalogue take-back …`, then `kista admin catalogue purge <id> -drop-releases`); the tenant's administrators take back a version of the tenant's own source with **Take back…** and a reason; a taken-back version says that a server administrator lifts it, which the server's **Take-backs** page does. The name's **Reports** below. Version constraints in a rule are not offered: a spec of their own |
| **Needs a decision** | tenant administrators | the [decision queue](catalogue.md#know-what-waits) (spec 0041), filtered by channel: new versions under manual rules, a `manual` follow's rules too, each named so ("under tenant:acme's manual follow", with a link to the channel's follows; spec 0053) (**Place…**, only with `promote` on the name; **Skip**; **Make *name* auto in *channel***, a named `auto` rule of the name, the follow left as it is), a channel's delays ending within a day (**Place…** and **Purge…** of the version that waits, as kista names it), names in no channel or taken by some channels only, of the sources the home reads (**Place…**, **Set rule…**, **Dismiss**, and a link to purge on the entry's page), placements that failed (**Open the block**, **Make *name* manual in *channel***). Skip and Dismiss are decisions kept in kista, the same for every administrator; **Undo** removes the ones the page wrote (one another administrator changed since is left, and the page says so). **Set rule…** says what happens next: nothing by itself under `manual`, or under `auto` the newest version once the channel's hold has passed (spec 0053: the one delay; a source has no hold). The row of a version that waits says what is held about it ([below](#a-waiting-versions-row)); **Report & licence** shows an item's licence and the name's reports; **Tell me of these…** says where `source.waiting` goes (kista sends it to no one itself) |
| **Channels** | any administrator | the channels; a new channel (tenant administrators: a passthrough one follows a DuckDB core upstream chosen in **Follows upstream**, public, eager or bundle mode, from the server's upstreams of the [sources list](catalogue.md#the-sources-a-tenant-reads), or one followed later from its Sources tab; spec 0053 phase 4c; when none fits, the form says so and why, each upstream with its reason, or that the server has none); a channel's DuckDB versions added and removed (its administrators). A tenant administrator records [the channels' order](administration/tenants-and-channels.md#the-channels-order) with **Set the order…** (each signed channel names its next, or nothing) and, once it is set, switches between **List** and **Pipeline**; a channel's administrator sees the list of its own channels only |
| Channels: Pipeline | tenant administrators | the order (spec 0043) as stages, a chain after another: each stage's card (its follows, a `manual` one marked so, its rules counted by mode, its DuckDB versions, its hold and its names, its retention in force (spec 0042: `keep 3 · grace 720h`, or why there is none), and what waits for it: "N versions wait", while reading "Reading what waits…", or that it could not be read); under the cards, one matrix per chain, a row per name and a column per stage, so a name's progress reads in one row: in each stage its rule and current version, "serves it from …" when its rule names another source than the previous stage's, or "no rule", and what waits from the previous stage. A version waits in a cell (a DuckDB version of the stage and a platform), as the placement pass finds a rule's waiting version, when it is the previous stage's current there, the stage does not hold it already (an active release anywhere: the pass completes it), the stage never had it in that slot, and it is newer than everything the stage has or had on every cell its build serves (active, deprecated, yanked, taken back or purged); less a skip, the newest of the cells is offered. **Report & licence** opens the version's licence, the reports of its builds current in the waiting cells, each under its platform and slot (none for a build of no known body), a link to every report on the entry's page, then **Promote…** (K4's dialog: the place route, from the previous stage's source of the name, the version filled in; with `promote` on the name in the stage, else the panel names the right missing), under a manual rule **Skip** (a decision, as in the queue), and **Not now**. **Edit the order…** changes it: the dialog lists the channels the order names too, the edges of channels it does not list are kept, and an order another administrator changed meanwhile is read again. Besides display, kista reads the order in one place: a holder of `promote` who does not administer a stage places by hand only what the previous stage serves (spec 0053) |
| Channel: Extensions | channel administrators; an extension administrator sees its own extensions | the channel's extensions from the index, by name prefix, with the current version for a chosen DuckDB version and platform |
| Channel: All releases | channel administrators | every release, filtered by state (`retired` too) and name prefix, with its source, whether it is served, and whether its build was taken back, with the take-back's reason |
| Channel: Sources | channel administrators | each extension's [rule](catalogue.md): its [source](upstreams.md#a-names-source-in-a-channel) in the channel (with **serving** and the removed source it replaced while that one's releases are served), the rule's mode (`auto`, `manual` or `follow`), the version the channel holds and what waits under the rule (**→ waits**: the newest version it could take that the channel has not had, spec 0041), or when newer the newest available in the catalogue, when the next automatic placement is while it waits for the channel's hold, the placement pass's last outcome, who set it and when, the sources with releases of it. **Change…** switches the source (to a source with releases there, any tenant's own (`tenant:<tenant>`), or any `upstream:<name>`, the server's; the dialog names the three forms) and the mode (a new rule is `manual` unless another mode is chosen; a switch without a mode keeps the rule's, but a follow's rule moved to another source becomes `manual`; the dialog says which); **Place…** places a version of the source by hand (with `promote` on the name); **Clear…** removes the rule. In a signed channel, its administrators (a tenant administrator, or a channel's) add a rule with **+ Rule…**: a live source of the sources list, one of its names in the catalogue (read when the source is chosen; another may be typed) and a mode (`manual` unless `auto` is chosen); a rule the channel has for the name is replaced, and the dialog says so. In a signed channel, the channel's **hold**, its delay (`24h`, `2d`, `0` for none), and its **Follows**: each followed source with its mode (`auto` or `manual`, spec 0053), an upstream too (an upstream is made in no channel: a channel follows it here), followed there (**Follow a source** suggests to the channel's administrators the live tenants of the [sources list](catalogue.md#the-sources-a-tenant-reads) (`tenant:<tenant>`, those with builds and its own) and every live upstream (a tenant not listed is typed by name), and the sources the channel's rules name; **Find a source to follow** searches them, whatever the case, for a server of many tenants, and a source found fills the form) in a **Follow mode** (left as it is, the default: an existing follow keeps its mode, a new one is `auto`), its mode changed with **Make manual…** or **Make auto…** (the follow keeps its place; the home's reads are read again), unfollowed there; a follow's rule under a `manual` follow is marked `follow (manual)`; a passthrough channel's one follow, its upstream's, shown and never changed (while a server administrator's change leaves the upstream private or lazy it serves nothing and takes nothing; once the upstream fits again it serves, and the placement pass places what arrived meanwhile, with the upstream's visibility then), and when it has none (none chosen at its creation, or its upstream removed) the form to follow a fit DuckDB core upstream, a tenant administrator's (offered once its follows are read) |
| Channel: Retention | channel administrators (a signed channel's) | [version retention](administration/tenants-and-channels.md#retention) (spec 0042): the rule in force, each field with where it comes from (the channel's own or the tenant's), the last and the next pass, and the channel's own rule (keep a number or `none`, the grace; empty for the tenant's); what is always kept; for tenant administrators and auditors each signed channel's rule in force, and the tenant's default (set by tenant administrators); the pins (**Pin** a version in one DuckDB version or every one, with a reason; **Unpin**); per name and DuckDB version the current, kept, next retired and retired versions; the next pass's plan: **Retire** (each version's DuckDB versions, platforms, bytes, why: the versions each line keeps, and whether a purge would free each body or who else holds it), **Purge** (past their grace, those a pin keeps marked) and **Retired, in the grace** with when each is purged and **Restore** (on a pinned purge row too, and on every row while nothing is purged; its confirmation says a restore holds until the next pass unless the rule or a pin keeps it; pin what must stay, a channel administrator's act); **Retire the line…** (a DuckDB version, served or no longer, and optionally one extension) |
| Channel: Events | a channel's administrators who are not auditors | the channel's events (spec 0041: its own and those under it, never the installers'), with the API's filters |
| Channel: Keys | channel administrators | trusted, active and serving keys, key events, re-sign progress; activate and retire a trusted key; a server administrator adds a key by signer reference: a channel's first key is active at once unless **active at once** is unticked, any later one starts trusted |
| Extension page | extension administrators | its releases, its **Reports**, and (tenant administrators) who may use it and through which grant. **Promote…** (a caller with `promote` on the name in another signed channel of the same package type; shown only while this channel has an active or deprecated release of it) [places](publishing.md#placing-from-the-catalogue) a version of it there, an active or deprecated one of this channel, from the source of the selected release (disabled, saying why, while the channel serves a removed source's releases of it, which no one places elsewhere) (the place route: a holder of `promote` alone places only what the target's previous channel in the order serves, a channel administrator of the target any version): every build of the version the target serves, all or none, privately or not current if asked; a version the target holds already is said so, nothing changed. It offers a target the caller administers, or whose previous channel in the order is this one; when the caller cannot read the order (neither an auditor nor a channel administrator), every signed channel where it holds `promote`, and kista decides: a `404` reads that the target places only what its previous channel in the order serves |
| Release page | extension administrators | build, body hash, provenance, origin, whether its build was taken back and the take-back's reason, state history (a retired release's retirement and the state it came from); yank, deprecate, activate, make current, public or private, restore (a retired release, until the next pass unless the rule or a pin keeps it: pin what must stay, a channel administrator's act), purge (typing the name to confirm); its Reports |
| **Groups** | tenant administrators, group administrators (read only) | extension groups: members, description, grants, recent events, removal |
| **Access** | tenant administrators | principals with their grant counts; a principal's grants; grant and revoke (the form offers `install`, `promote`, `admin` and, on the tenant, `audit`: `publish` is a publisher key's alone) |
| **Identity** | tenant administrators | issuer records and their console clients; the tenant's audiences (changed by a server administrator) |
| **Publisher keys** | tenant administrators | the tenant's [publisher keys](publishing.md#publisher-keys), the public SSH keys its CI signs with: each with its fingerprint, title, expiry and last use; **+ Key** registers one (its public key line, and an expiry of 90, 180 or 365 days, or none); **Remove…** removes one, optionally taking back what it published since a time, for a stolen key (it then lists the versions taken back; a server administrator lifts a take-back). While [`publishers.tenant_keys`](configuration.md#publishers) is off (the tenant's answer's `tenant_keys`), **+ Key** and **Remove…** are not shown to the tenant's principals, and the card says that a server administrator manages the keys; a server administrator still sees both. The section is listed then only while the tenant holds a key, in a server administrator's view too ([above](#screens)); its page stays at its address. A key holds no grant: it publishes any name as the tenant |
| **Blocks** | tenant administrators | block a body by its hash with a reason (its releases are yanked in every channel); unblock; **What it is**: the builds of the body from every source (spec 0041; spec 0053 phase 5b-5), "nothing in the catalogue" for one it holds nothing of |
| **Licences** | tenant administrators | of a **Package type** (the default when empty: the list, the licence keys, a licence's changes and an import all of that type), the licences the tenant may serve, each with its **Entry** in the catalogue (spec 0035) (expiring within 30 days flagged), its own or the server's (a [server row](licensing.md#server-rows), marked `server` with its upstream: relayed or brought by a bundle; spec 0053), an entry's two side by side, its own served while it counts; a licence's claims and limits; import a file into an entry: the dialog reads the file's extension and key, lists the entries whose live keys include it, each with its kind, preselects one only when it is the only one, and lets another be named (kista's `400 kid_untrusted` is shown); the tenant's own licence stored in that entry is replaced after a confirmation, and over a server row it says the import takes precedence in the tenant; public or private, remove, on its own licences only (a server row's page says a server administrator changes it); the licence keys of the tenant's live builds, each with its entries and their builds, with a licence that no live build of its entry declares flagged. See [Licensing](licensing.md) |
| **Limits** | tenant administrators | the tenant's [limit](administration/tenants-and-channels.md#limits) (spec 0038), read only: for channels, what is used, what applies (a reached limit marked) and what is set (`default`, `unlimited` or a value). A server administrator sets it with the CLI or the API |
| **Events** | auditors | the tenant's events with the API's filters, the kinds' families as chips (`release.*`, a list of them sent as one `kind`), and an event's detail |
| **Statistics** | administrators, auditors | **Downloads**: per day over 7, 30 or 90 days, and by extension, version or platform; **Usage**: the users per day, and users and events by day, extension or version, with use without a valid licence apart; within the caller's grants |

**Reports** lists the documents the tenant sees about the name's bodies (a release's page: its
source's body): kind, title, who wrote it ("the server", or "`<source>` itself": the tenant's own
source's, written by its administrators or its keys, with who attached it; a server administrator
sees the server's writer by name), date and summary (spec 0053 phase 5b-2). Administrators download
a document (saved as a file, never opened), remove the tenant's own source's documents and attach
one on a release of the tenant's own source (never a report: the server writes reports); tenant
administrators also mark the tenant's own source's documents `readers`. A document the server wrote
is shown and downloaded only, to the tenant's principals; a server administrator in the server's
view of a tenant changes and removes any document, and attaches on a release of any source, a report
among the kinds, as the server: the tenant's own source's on the tenant's route, another source's on
the server's (`POST /api/v1/catalogue/{source}/extensions/{ext}/attachments`). A server's document
about another source's build is on that source's entry for the whole server: seen by the source's
own tenant (a tenant's source, while it lives) and by every tenant shown that source's documents of
the name; this tenant sees it only through its own [visibility
row](attachments.md#who-sees-a-document). The form says so, and when the list read after the attach
does not hold it the card says so too, naming **Show its documents** on the entry's page and the
command, either of which writes the row. A vulnerabilities summary never reads "no findings" while a
component is unchecked or unmarked, but "N of M components checked"; a scan is flagged stale after
30 days. See [Attachments](attachments.md). An upstream whose last run met a route version it does
not know says so in a line ("This kista is older than its source: …"); see
[Compatibility](compatibility.md).

### A waiting version's row {#a-waiting-versions-row}

In **Needs a decision**, the row of a version that waits (under a manual rule, or for a channel's delay) says what
is held about that source's version, from one read
(`GET …/extensions/{ext}/attachments?source=&version=&head=true`):

- who stands behind each report, from kista's record, never from the document: "The server's
  report" (a server administrator wrote it, spec 0053 phase 5b-2; to a server administrator, with who
  attached it), or "`<source>`'s own report" (an upstream source's, as its index brings it). The
  server's and a source's are separate lines;
- then its issue, date, depth, the points of attention by kind with their counts, the sections not
  `analysed`, and its coverage of the version's builds as the catalogue holds them ("report held
  for N of M builds; K read"; for a version of one build, whether it was read). The issuer's own
  words are quoted. No point of
  attention with nothing evaluated reads "not evaluated", never "no points of attention"; a summary
  kista could not read whole says "summary incomplete: open the report";
- the vulnerabilities line, by the rules above;
- "No report held", only after a successful empty read;
- nothing at all for a caller who may not read the name's documents.

A head its producer did not chain is listed after the higher issue, on the row and in the Reports
block. kista shows the issue and its date, and promises no more.

### A report's page {#a-reports-page}

A `report` document holds its issuer's page. **View page**, in the Reports block, shows it:

- The console takes `html` from the document it downloads and puts it, unparsed, after a fixed
  prefix in the `srcdoc` of an `iframe` with an **empty `sandbox`**: no script runs, no form
  submits, a `meta` refresh does nothing, and the page has an origin of its own.
- The prefix names the console's theme on the root element, carries a `meta` policy
  (`default-src 'none'; style-src <kista's report stylesheet>; img-src data:; form-action 'none';
  base-uri 'none'`) and links kista's one report stylesheet. Nothing else loads: no image but a
  `data:` one, no font, no style of the page's own (the console's `style-src 'self'` blocks inline
  styles in the frame too). The page looks as kista's stylesheet makes it, light or dark with the
  console.
- The console's `frame-src 'none'` stops a link in the page from navigating the frame: its target
  is never requested, and the frame then shows the browser's blocked page; **Show the page again**
  builds the frame anew. Links to the top or to a new window are stopped by the sandbox.
- HTML's presentational attributes (`bgcolor`, `text`, a `font` element's `color`) are not styles
  to a policy; kista's stylesheet states the colours and backgrounds of the body, tables
  (rows, cells, columns, column groups, captions), `font`, `hr` and `marquee` so that none of them
  hides or recolours text.
- The border around the frame names who wrote the page, from the record ("The server's report's
  page", or "The page of `<source>`'s own report"). What the page says is its author's word, not
  kista's.
- **Download the page** is the print path (a framed page cannot print itself): a file with the same
  prefix, kista's stylesheet inlined and `style-src 'unsafe-inline'`, then the `html`. Opened, it
  loads nothing, runs no script and submits no form. It is a document of its own, outside any
  sandbox, so the browser follows a link in it.
- **A page whose html contains `http-equiv` or `srcdoc` has no download.** A downloaded file would
  follow an `http-equiv` instruction (a `meta` refresh to another address), which no policy inside
  the file can stop, and a nested frame's `srcdoc` can carry one entity-encoded. The console looks
  for the two words in the raw html, in any letter case, without parsing it, so a page that only
  mentions one loses its download too, and says why in place of the button. The
  page is still shown in the frame, where the sandbox stops the refresh. Such a page cannot be
  printed: the console has no print of its own, and printing is the download's job.

Every other kind is downloaded only. kista never serves a document as `text/html`.

The server scope adds:

| Section | What it does |
| --- | --- |
| **Tenants** | every tenant but deleted ones (name, state); create, suspend, resume, delete; open a tenant with every right |
| **DuckDB versions** | list and add DuckDB versions with their maximum C API per major; add a C API |
| **Upstreams** | the server's [upstreams](upstreams.md), in no channel (**New upstream** has no channel field; a channel of any tenant follows an upstream from its Sources tab): add, sync and dry run, pause, resume, public, private, remove (each dialog saying what a passthrough channel following it does; the removal's, making it private's and making it lazy's count the channels taking it, every page read when the dialog opens, in one status line, the button waiting for the count; a count that failed is said, and the change may still be confirmed: the count only informs); its **Channels** ([who takes it](upstreams.md#who-takes-an-upstream)), page by page: each channel of any tenant, by `tenant/channel`, that follows it (the follow's mode), has rules of its own naming it, or holds its releases, with the counts, opening the channel's Sources tab in the server's view of its tenant; its **Id**, `upstream-id:<id>` (what names its source once it is removed; a live one is `upstream:<name>`); platforms, pinned keys, credential, allowlist (sync, dry run and the credential not for bundle mode, which shows its last bundle); its own **DuckDB versions**, chosen when it is added and changed on its page (a development build offered to a repository upstream only), none chosen being the server's release versions (a repository's: every registered one), the card saying what the upstream does with them by its mode, and a refusal staying shown; a mirror's fetch mode, eager or [lazy](upstreams.md#lazy-mirrors), set when it is added and switched later, its entries' eager mark, and for a lazy mirror **Fetch now** (its whole matrix) and the cells not asked for yet; last run and cells (filtered by outcome, `taken back` among them), a credential row's outcome in the run's reason or a cell's detail said in words with what to do; the credential field names a server credential, a file entry or a credential row; **New upstream** takes a source's [paste block](upstreams.md#the-paste-block) (**Paste block**, then **Fill**: the source another repository, its prefix and pinned keys the block's), and with the block's token endpoint and client names the block's credential row that covers the prefix, makes none when the block's client at that endpoint's host has rows for other hosts only (saying why), or makes one: one **Add** makes the row (named as the upstream when that is a credential's name no row or file entry has, else as typed; **Allow public releases** only when checked), the upstream naming it and the row's check, and shows each, the check pending in the card at once; a refused name (`409`) asks for another and makes nothing else, and a row whose upstream failed stays, its prefix and visibility fixed, named by the next **Add** (**Fill** again, or another kind or mode, starts over and says the row stays); a relaying upstream's **Licence relay** (a repository upstream with a credential, not in bundle mode): its last run with its refusals, and **Sync licences** |
| **Bundle uploads** | a bundle uploaded for the server's bundle-mode upstreams (below) |
| **Credentials** | the server's credentials (spec 0053 phase 5b-4): the configuration file's entries and the [credential rows](upstreams.md#credential-rows), each with its name, where it is defined (**the file** or **a row**), its kind, its prefixes, whether its releases may be public, and a row's upstreams (**Used by**); never a secret. **+ Credential** adds a row (name, prefix, token URL, client id, scope, audience, **Allow public releases**; not offered without a client key, which the page says); a row's **Change…** (every member but its name and prefix, which never change, with its ETag), **Remove…** (refused while an upstream names it, the refusal naming them) and **Check now**. A saved row is checked at once. A check's outcome is said in words with what to do, and when the token endpoint was asked, or that it was not asked again and the earlier answer stands (within 30 seconds of the last request); the checks shown are this page's own, none is stored. A file entry offers none: it is the configuration file's. A change that met another (`412`) is not saved, and the form shows the row as it is now. The **Client key** card: the server's [client key](signing-keys.md#the-client-key)'s fingerprint and public key with **Copy**, or that `upstreams.client_key` names none |
| **Take-backs** | every source's [take-backs](upstreams.md#take-backs), page by page, filtered by **Source** (any of [its forms](api.md#a-sources-forms)) and **Extension** (a whole name): a version's rows (one per build, and the version's own) as one line, with its builds' platforms, the reason, when and who took it back (as written); **Lift…** lifts every row of the version (the dialog saying that its builds are served again wherever their releases are, in every tenant; that a live source's rules and follows place them where they never did, an upstream fetching the version again at its next run (a bundle-mode one from its next bundle, a paused one once resumed) and a tenant able to publish it again; and that a removed upstream, or a deleted tenant, places and brings nothing), the focus moving to the line saying what was done, and a page the lift emptied giving way to the one before (shown loading meanwhile); **Take back…** takes back a version of any source, one that has not arrived yet too (source, extension, version, a package type when not the default, a reason of at most 400 bytes; a version taken back already takes the new reason), the dialog staying open while its call runs (**Cancel** or Escape then aborts the call, the dialog saying so and keeping what was typed: a take-back the server received before the abort stands, and the list, read again, shows it) and keeping what was typed when the server refuses it. What each did is said in a line that stays, naming the package type when it is not the default |
| **Licences** | the [server rows](licensing.md#server-rows) (spec 0053) of a **Package type** (the default when empty): each with its type, its entry (`upstream:<name>`, a removed upstream's `upstream-id:<id>`; the upstream's name), plan, holder, visibility, expiry and status; **Make public** or **Make private** in every tenant that serves it, and **Remove…**, each after a confirmation naming the entry, with its `"s<N>"` ETag |
| **Server events** | the server's own events |

**Uploading a bundle.** The server scope's **Bundle uploads** sends a bundle to the server, which
imports it into its bundle-mode upstreams as `kista admin bundle import` does, with the pinned
bundle keys: a file picker, an optional SHA-256 pasted from the export's output (the hex, or its `sha256 …` line),
the upstreams to import into and a dry run. The file is sent in chunks, three at once, with a
progress bar. A chunk the server is busy for is sent again when its `Retry-After` says; one the
network drops, that times out or that the server could not read whole is sent again a few times; the
session's token is renewed as the upload goes. **Stop**, or leaving the page, ends sending at once.
This browser keeps the upload's id: on the page again (after a reload too), it says how many chunks
the server has, and picking the same file (name, size and date) resumes it with the options it
started with, sending only the chunks missing; **Abort it…** gives it up. An upload completed
meanwhile is followed instead, never sent twice. Once every chunk is there, the page follows the
import to its end and shows its state, each target's outcome and counts, the licences the bundle
carried (stored, replaced, unchanged, refused, with each refusal's rule), or why it stopped.
**Recent uploads** lists the server's latest 100 uploads, with **Import again** for a failed one and
**Abort…** for one uploading, queued or failed. Uploads abandoned or failed count against
`bundles.max_uploads` until aborted or expired. See [Uploading a bundle](upstreams.md#uploading-a-bundle).

**Deleting a tenant.** A suspended tenant's page has **Delete…**, enabled once the tenant has been
suspended for `tenants.min_suspended` (until then a note says from when). The dialog says what is
removed and what stays, reminds you to retire the tenant's keys in their key sources, and asks for
the tenant's name typed in full. A deleting or deleted tenant's page shows its deletion instead of
its screens: when and by whom it started, the rows deleted and the passes, the table the reaper
reached, the last error, the next attempt, and the keys to retire (kind, fingerprint, signer
reference). **Refresh** reloads it. See
[Deleting a tenant](administration/tenants-and-channels.md#deleting-a-tenant).

Lists are read page by page (50, 100 or 200 rows) from the API's cursors. Name search is a prefix
search done by the API; the catalogue and a channel's Sources, which the API answers whole, are
filtered in the page. Nothing refreshes in the background, except a running re-sign's progress
every 10 seconds while its view is open, and a completed bundle upload's state every 2 seconds
until its import ends. Event data, provenance and documents are rendered as text; the one document
shown as its issuer wrote it is a report's page, in its isolated frame.

## Micro-frontend

A shell on another page can mount the console. It loads one ES module from kista and either calls
`mountKista` or uses the `<kista-console>` custom element. The contract is version 1 (the module
exports `contract = 1`).

```js
const m = await import(`${apiBase}/ui/mfe/kista.js`)
const h = m.mountKista(el, {
  apiBase,         // kista's origin or the shell's proxy prefix, no trailing slash
  getToken,        // (audience, {renew}?) => Promise<string>
  tenant,          // optional: a tenant scope; absent: the server scope
  audience,        // optional: overrides the audience kista names
  basePath,        // the host path the console lives under
  theme,           // "light" | "dark"
  locale,          // reserved: "en" only
  onNavigate,      // (path, {replace}) => void
  onTitle,         // (title) => void
  onUnauthorized,  // () => void
})
h.update({ theme, path, locale, tenant })
h.unmount()
```

- **The host owns sign-in.** The console calls `getToken(audience)` before each request and keeps no
  token. `{renew: true}` asks for a newly issued token with a fresh `iat`. The audience comes from
  `/api/v1/console` or the tenant's `console` route unless `audience` overrides it; the host should
  issue tokens only for audiences it knows.
- **Routing.** The console's paths are below `basePath`; `onNavigate` receives the host's full path.
  Without `onNavigate`, the console pushes to `window.history` itself. At `basePath` alone a tenant's
  console opens on the caller's home, as standalone (spec 0041: a tenant administrator's catalogue,
  anyone else's channels), and the host is told that path.
- **The custom element** `<kista-console api-base tenant audience base-path theme locale>` takes
  `getToken` and the callbacks as properties (never attributes); without a callback it emits the
  matching `kista-navigate`, `kista-title` or `kista-unauthorized` event instead.
- **Rendering** goes into an open shadow root with constructed stylesheets, so the host's CSP needs
  no `'unsafe-inline'`. The theme follows the host's CSS variables (`--surface`, `--ink`, `--brand`,
  …). The minimum width is 960 px.

**Delivery.** The simplest setup is for the shell to proxy kista under its own origin, which needs no
CORS. Otherwise list the shell's origin in `ui.allowed_origins`, and allow kista's origin in the
shell's `script-src`, `font-src`, `connect-src` and `style-src` (for [a report's
page](#a-reports-page), whose one stylesheet is kista's). In the embedded mount the host's policy
applies to the report's frame, not kista's: set **`frame-src 'none'`** in it (or one that admits no
navigation of that frame), so that a link in an issuer's page cannot navigate it, and keep inline
styles blocked. `npm run host` in `web/console` serves a test
shell on another origin.
