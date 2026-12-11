# Spec 0015: Administration console

- **Status**: implemented (accepted 2026-10-10; phases 1a, 1b, 2a and 2b)
- **Changed by** [0036](../0036-entry-meta/spec.md) (phase 1): the catalogue and an entry's page show the entry's icon and summary, with an Edit… dialog on the tenant's own sources; an icon is shown from a `blob:` URL, so the CSP's `img-src` takes `blob:`.
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: the Reserved names screen, the Core extensions field, the entry's override and the Shadows list go.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: the console's parts for them go (a distributor's publisher, its effective hold and the tenant's minimum hold, the licence-key badge, a distributor's read-only licence entry, the expected holder in the server scope, the warnings notice, an upstream's usage forwarding and the credentials' forwarding).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: the Feeds section of the Upstreams page, the offer in the feed and its withdrawal, a document's expiry and feed origin, and the feeds' last success on "No report held" go.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 4d): the removal: the Home channel (New upstream, the list, the page), the Hold cards and held chips, the early checkbox and **Place early…**, the Skipped column, the queue's **Names a follow skips** and source holds, and the Signed request card go; **Promote…** places, through the place route, what the channel's previous channel serves.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-2): one storage domain and the channels limit: the tenants list and the new tenant form lose the storage domain; the Limits page shows channels only.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-3): the publishers become the tenant's keys: the Publishers screen becomes the tenant's **Publisher keys** (list, add, remove with purge held); the grant forms take no publisher principal; sources read `tenant:<tenant>`.
- **Changed by** [0051](../0051-single-tenant/spec.md) (2026-12-10, PR 2): `GET /api/v1/console` names a single-tenant server's tenant as `default_tenant` (absent on a multi-tenant server); the console does not read it yet (0051's PR 4).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-7): the server's Credentials page writes credential rows: **+ Credential** (not offered without the server's client key), a row's **Change…** (its name and prefix fixed, `If-Match`; a `412` not saved, the row shown as it is now), **Remove…** (the row read at the confirmation; a `409` naming the upstreams) and **Check now**, a saved row checked at once, each check's outcome in words with when the endpoint was asked, the page's own checks only (no check is stored); the page moves to `Credentials.tsx`. **New upstream** takes a source's paste block (`lib/paste.ts`): its prefix and keys fill the form, and with its token endpoint and client the block's row covering the prefix is named, none is made when the client, at that endpoint's host, has rows for other hosts only, or one **Add** makes the row (**Allow public releases** only when checked), the upstream naming it and the row's check. An upstream's last run and its cells say a credential row's outcome in words. Every list table's first column heads its row (`th scope="row"`).
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-8): the server's menu gains **Take-backs**: every source's take-backs, page by page, filtered by source and name, a version's rows as one line, **Lift…** and **Take back…** (any source's version, a type, a reason); an upstream's page lists the channels taking it (each opening the channel's Sources tab in its tenant), and the confirmations of its removal and of making it private or lazy count them; a server administrator in the server's view of a tenant attaches on any source's release, another source's on the server's route, the Reports card saying when the tenant does not list it.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-9): a tenant's twelve sections carry spec 0047's ids (`catalogue`, `decisions`, `channels`; `organisation`: `groups`, `access`, `identity`, `publisher-keys`, `blocks`, `licenses`, `limits`; `audit`: `events`, `stats`), **Publisher keys** listed while `publishers.tenant_keys` is on or the tenant holds a key (in a server administrator's view too, its page at its address); the Catalogue's source choice offers every source the tenant reads, one the home did not read read on demand, its rows offering **+ Rule…**; an entry's page says whether another source's documents are shown in the tenant (**Show its documents**, after a confirmation, and **Hide its documents**: a server administrator's); a channel's Sources tab searches the Follow suggestions and offers **+ Rule…** to its administrators; the tenant's Licences take a **Package type**.
- **Date**: 2026-10-10
- **Author**: vgsml, Claude

## Summary

A web console for kista's administrators. kista serves it itself at `/ui/`, so a deployment on its
own has a UI. The same build is also a **micro-frontend**: the hugr platform's shell, and
Enterest's, mount it beside other components (tresor-server's console among them), so a platform
user sees one interface. The mounting contract follows tresor-server's micro-frontend contract
(its spec 016, "contract, version 1"): one ES module and a custom element. The host owns sign-in,
navigation and the theme; the console asks the host for a token per audience. kista keeps its own
names and adds one option, the tenant, because its identities are per tenant. The console uses
only the management API (spec 0007), so it adds no authority of its own.

Delivery, each phase a pull request:

- **1a. Standalone console**:
  - serving at `/ui/` with a CSP per scope;
  - sign-in in both scopes;
  - issuer console clients (route, CLI, migration, events);
  - reads: tenants, channels, releases, keys, events, statistics;
  - release changes: yank, deprecate, activate, current, public/private, purge.
- **1b. Micro-frontend**:
  - the contract module and custom element, CORS for shells, the test host;
  - the frame and tokens of tresor-server's console, so the two read as one platform;
  - lists read page by page, with a name prefix searched by the API.
- **2a. Access and identity forms**:
  - access by principal, and who may use an extension; grants given and revoked;
  - extension groups (spec 0017): the list, a group's members and grants;
  - issuers and their console clients, audiences;
  - publishers, their GitHub credentials and API keys.
- **2b. Distribution forms**:
  - upstreams (entries, platforms, keys, credentials, sync, cells), shadows, blocks;
  - channels created, their DuckDB versions; key activation and retirement, a key added (server);
  - tenants and DuckDB versions (server administrators).

## Problem

- **Command line only.** Everything is done with `kista admin` on the server or with `curl`
  against the management API: yanking a release, reading events, granting `install` to a group,
  watching a re-sign. A tenant administrator of a hosted deployment has no shell on the server,
  and nobody should hand-write `If-Match` headers.
- **One platform.** The hugr platform shows its components in one shell. tresor-server already
  ships a console mountable there; kista must mount the same way, or the platform needs two
  integrations.
- **Per-tenant identities.** kista differs from tresor-server here, and it matters for the UI:
  - a tenant administrator's token is issued by the tenant's own issuer records, for the tenant's
    audience (spec 0006: the canonical `<public_url>/<tenant>` or an assigned one such as
    `api://kista-acme`);
  - a server administrator's token comes from the server issuers, for a server audience (spec
    0007).

  Spec 0007 makes a token one or the other, never both, so one sign-in cannot serve both.

## Design

### Stack

The stack is tresor-server's (one platform, one way of building consoles):

- React 18, TypeScript, Vite, Tailwind 3, react-router-dom 7 (6 has an open-redirect advisory), lucide-react, oidc-client-ts;
- Manrope and JetBrains Mono, self-hosted (`@fontsource`);
- **no component library**: dialogs are native `<dialog>`s (a library that injects `<style>`
  tags, like Radix's scroll lock, breaks the CSP below);
- a licence gate in CI: MIT, ISC, Apache-2.0, BSD and OFL dependencies only.

The source is in `web/console/`. Two Vite builds ship (a third, `vite.host.config.ts`, serves the
test platform only):

- **standalone**: `dist/app/index.html`, hashed assets under `dist/app/assets/`, no inline script
  (no module-preload polyfill), no `data:` fonts;
- **micro-frontend** (1b): one ES module `dist/mfe/kista.js` (a fixed name) with its own React,
  its CSS and dynamic imports inlined; only its fonts are files, under `dist/mfe/assets/`.

### Build and repository

- **Embedding.** `web/console/console.go` embeds `dist` (`//go:embed all:dist`); the builds go to
  `dist/app/` and `dist/mfe/` (both ignored), and only `dist/.gitkeep` is committed, so a build never changes a tracked
  file. A binary built without the console serves a placeholder page (in the Go source) that says
  so; `npm run build` makes both builds, and without `dist/app` the micro-frontend is not served
  either.
- **Make targets.** `make console` runs `npm ci && npm run build` in `web/console`. `make build`
  does not need Node, so Go contributors and the existing `go-linux`/`go-macos` jobs build with
  the placeholder. Every target keeps `GOWORK=off`.
- **CI.** `.github/workflows/ci.yml` gains two jobs:
  - `console`: `npm ci`, typecheck, unit tests, licences, `npm audit --omit=dev
    --audit-level=high` (what the console ships), build;
  - `console-e2e`: Playwright; screenshots of a failure as artifacts (traces stay off: they
    would record the run's passwords).
- **Releases.** A release build runs `make console` before `go build`. There is no release
  workflow or Dockerfile yet; the ones that come later build the console first (a Node stage).
- **Dependencies.** Dependabot covers `web/console` (`.github/dependabot.yml`).

### Serving

`ui` is already a reserved tenant name, so `/ui/` never shadows a DuckDB route. Only `GET` and
`HEAD` are allowed.

- **Paths:**
  - `/ui` redirects to `/ui/`;
  - under `/ui/`, a path without an extension gets `index.html` (the SPA fallback);
  - a missing file with an extension is `404`;
  - `index.html` carries `<base href="/ui/">`, so assets resolve from any SPA path
    (`/ui/t/acme/channels/prod`); `serve.public_url` has no path (spec 0006), so `/ui/` is always
    the console's root.
- **Three scopes, by path**, each its own document. Moving between them is a full page load,
  never an SPA navigation.
  - `/ui/` (and `/ui/index…`): the landing, which asks where to sign in;
  - `/ui/server/…`: the server scope;
  - `/ui/t/{tenant}/…`: a tenant's scope.
- **Callbacks**: `/ui/server/callback` and `/ui/t/{tenant}/callback`. The same document serves
  the redirect and the popup sign-in; both are registered at the IdP as the client's redirect
  URIs.
- **CSP, computed per scope** when `index.html` is served:
  - the policy: `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:
    blob:; font-src 'self'; connect-src 'self' <the scope's IdP origins> <ui.connect_src>;
    object-src 'none'; base-uri 'self'; form-action 'self' <the scope's IdP origins>;
    frame-ancestors <ui.frame_ancestors or 'none'>`;
  - the scope's IdP origins: none for the landing; the server console clients' issuers for the
    server scope; that tenant's issuers with a console client for a tenant scope. A tenant never
    adds an origin to another scope's policy;
  - an issuer's origins are those of its discovery document's `issuer`, `token_endpoint`,
    `revocation_endpoint`, `end_session_endpoint` and `userinfo_endpoint`, read through the
    scope's egress (the server issuers' or the tenants'), each a plain `scheme://host[:port]`
    (anything else, which could inject into the header, is dropped). They are cached an hour per
    egress and issuer, used at once when stale and read again in the background, one read at a
    time; an issuer not read yet contributes its own origin after a page's two-second budget, and
    an issuer whose discovery cannot be read keeps its own origin (its sign-in fails visibly).
- **Other headers**: `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`.
- **Cache**:
  - `assets/*` and `mfe/assets/*`: `public, max-age=31536000, immutable`;
  - `index.html` and `mfe/kista.js`: `no-cache` with a strong ETag (SHA-256 at start), so an
    upgrade is picked up at once.

### Sign-in configuration

**Server**: `GET /api/v1/console` (public, `no-store`, CORS in 1b):

```json
{"environment": "staging", "admin_token_max_age": 3600, "audience": "<auth.server_audiences[0]>",
 "issuers": [{"name": "ops", "issuer": "https://…", "client_id": "…", "scopes": ["openid", "…"],
              "audience_parameter": ""}]}
```

`audience` is always present, since an embedded console needs it even with no server client.
`issuers` lists `ui.server_clients` only.

**A tenant**: `GET /api/v1/tenants/{t}/console` (public, `no-store`) returns
`{"audience": "<public_url>/<tenant>", "issuers": [{name, issuer, client_id, scopes,
audience_parameter, audience}]}`:

- `audience` (1b) is the tenant's canonical audience, for an embedded console whose tenant has no
  console client yet;
- `issuers` lists the issuer records that have a console client;
- each entry has the audience its tokens must carry: the client's `audience` if it set one (Entra
  needs the assigned `api://…`), otherwise the canonical `<public_url>/<tenant>`;
- an unknown, suspended, deleting or deleted tenant answers `404`, like every tenant route (spec
  0007, spec 0019);
- listing an issuer here makes its URL public. That identifies the tenant's IdP (an Entra tenant
  id, an Okta domain), so the tenant opts in per record by setting a console client.

**Issuer console clients.** Issuer records are immutable (spec 0007: their ETag is their id), so
a record's console client is a sub-resource, set and removed by a tenant administrator:

- **API.** `POST /api/v1/tenants/{t}/issuers/{name}/console {client_id, scopes,
  audience_parameter, audience}` sets or replaces it and answers `200` with it; `DELETE` answers
  `204`.
  - Both need `If-Match: "<issuer id>"`, the record's ETag, as removing the record does: a record
    removed and re-added under the same name never inherits a client meant for the old one.
  - `audience`, when set, must be one of the tenant's audiences (canonical or assigned); an
    assigned audience a console client asks for cannot be removed until the client changes.
  - The record's issuer may not be a server issuer: a tenant's console never signs in there (a
    tenant could otherwise lead a server administrator to act inside it).
- **CLI.** `kista admin issuer console <tenant> <name> -client-id <id> [-scopes …]
  [-audience …]`, and `-remove`.
- **Table.** `issuer_console_clients(issuer_id PRIMARY KEY, client_id, scopes,
  audience_parameter, audience, created_at, created_by)`, migration 0015; the client is removed
  with its record.
- **Limits.**
  - `client_id`: 1..200 printable characters;
  - `scopes`: up to 20 tokens without spaces, `openid` required;
  - `audience_parameter`: a parameter name or empty.
- **Events.** `issuer.console.set` and `issuer.console.remove`, with `issuer`, `client_id` and
  `audience` (spec 0010's catalogue).
- **`If-Match: *` is refused** (`428`): the record's id is the point.
- **A new tenant.** Its first issuer record and that record's console client are added by a server
  administrator (API or CLI), or by the tenant administrator over the API.

### Configuration

```yaml
ui:                           # file-only
  enabled: true               # false: no /ui/, no console routes, no CORS; issuer console clients stay manageable
  environment: ""             # a badge in the console's header (e.g. "staging")
  allowed_origins: []         # shells on other origins (1b)
  frame_ancestors: []         # who may frame the standalone console; default none
  connect_src: []             # extra connect-src origins (an OTel collector, a proxy)
  server_clients:             # the console's clients at server issuers; none: no server sign-in
    - issuer: ops             # a server issuer's name
      client_id: "…"          # a public client (PKCE)
      scopes: [openid, profile, offline_access]
      audience_parameter: ""  # e.g. "audience" for IdPs that take it as a parameter
```

Validation:

- origins are `https://host[:port]`, no path, no `*`; `http` only for loopback;
- a server client's `issuer` must name a server issuer, with one client per issuer;
- `scopes` follow the tenant rules.

### Two scopes

- **Server**, under `/ui/server/…`: a server administrator, with a server token.
  - The gate: `GET /api/v1/whoami` answers `200` with `administrator: true`. A server token that
    is not an administrator's sees "not a server administrator".
  - The server scope shows every tenant and opens one under `/ui/server/tenants/{t}/…`, keeping
    the server token (a server administrator acts with every right on tenant routes, spec 0007).
  - It never calls tenant `whoami`, which answers a server token `404`, and shows every section.
- **Tenant**, under `/ui/t/{tenant}/…`: a token for that tenant, from one of its issuers.
  - The gate: `GET /api/v1/tenants/{t}/whoami` with `holds_admin` (an admin grant on the tenant,
    a channel, an extension or an extension group, spec 0017) or `holds_audit`.
  - The console shows what the grants allow:
    - tenant administrators see everything;
    - channel administrators see their channels;
    - extension administrators see their extensions, through
      `channels/{c}/extensions/{ext}/releases` (names from the grants);
    - auditors see events.
  - A token holding neither sees "nothing to administer here". Sections whose reads answer `404`
    are hidden.
- **Sessions.** A session belongs to one (scope, tenant, issuer). The API client binds the token
  to its scope's route prefix: a request outside it is a bug that fails in tests. Sign-out ends
  that session only. Leaving a scope is a full page load, so no token outlives its scope.

### Standalone sign-in (1a)

- **The landing.** `/ui/` offers a tenant name field and, when server clients exist, "Server
  administration". The last tenant typed is kept in `localStorage` (a convenience only).
- **Choosing an issuer.**
  - A scope with several issuers lets the user pick one, each shown with its IdP's host, never a
    name alone.
  - A tenant scope never redirects on its own, even with one issuer. A link to `/ui/t/evil` shows
    "Sign in at `login.example.org`" and waits for a click: kista's origin never sends a user to
    an unknown login page unannounced.
- **The flow.** Authorization Code with PKCE (oidc-client-ts), redirect to the scope's callback.
  The access and refresh tokens stay in memory (`InMemoryWebStorage`); only the PKCE state is in
  `sessionStorage`.
- **Renewal.** Management needs `iat` within `admin_token_max_age` (spec 0007).
  - The console renews at `min(exp - 60 s, iat + admin_token_max_age - 5 min)`, through the
    refresh token, never a hidden iframe.
  - When renewal fails, a banner offers a popup sign-in, so a form being edited is kept.
  - A reload signs in again through the IdP's session, with one click on the issuer.
- **Sign-out** revokes the refresh token where the IdP has a revocation endpoint, then ends the
  IdP session.

### API calls

- **Requests**: `Authorization: Bearer`, `credentials: 'omit'`, `cache: 'no-store'`. No cookies,
  so no CSRF surface.
- **Changes**: every change sends the `If-Match` it read (spec 0007). A `412` re-reads and tells
  the user the object changed.
- **Errors**:
  - a `401` starts one shared renewal and one retry; after that, the banner (standalone) or
    `onUnauthorized` (embedded), at most once per 30 seconds;
  - a `404` or `400` never starts a renewal: a `404` is "not there, or not yours" (spec 0007).
- **No polling** in the background. A view refreshes when opened and on demand. A running
  re-sign's progress refreshes every 10 seconds while its view is open.

### Screens (1a)

The visual system is the Hugr Lab design system (teal and navy, Manrope, JetBrains Mono, Lucide
icons, no shadows, pill buttons). Its tokens are copied into the console's Tailwind theme, as
tresor-server and hub do.

- **Tenant home**: the channels the caller administers, with kind and DuckDB versions; a
  channel's key summary (`keys`: active and serving key, `unsigned_by_active`, the re-signer) is
  on its Keys tab, for its administrators.
- **Channel**: releases from the management list (spec 0007: filtered by state; name and platform
  filtered over the loaded pages).
  - A release's page shows its build (ABI, DuckDB or C API version, body hash), provenance,
    origin, and state history (created, changed, by whom).
  - Its changes are yank, deprecate, activate, current, public, private and purge, each confirmed
    in a dialog. A purge says what stays (the slot) and asks for the release's name to be typed.
- **Keys** (read): trusted, active and serving keys, key events, re-sign progress.
- **Events**: the API's filters, a detail view, kinds from `event-kinds`; server events in the
  server scope. Event data, provenance and everything else from the API are rendered as text.
- **Statistics**: downloads per day over 7, 30 or 90 days (days without any shown as zero), and by
  extension, version or platform (spec 0010 phase 2a, within what the caller's grants cover).
- **Server scope**: the tenants list (name, state, storage domain), and a tenant opened inside.

Release signatures are not listed: the API has no field for them. The keys view shows which keys
sign the channel.

### Frame and lists (1b)

**The frame** is tresor-server's, so a platform that shows both consoles reads as one product:

- standalone: a navy sidebar (the hugr icon, "kista", the scope's sections with Lucide icons, the
  service's host and version at its foot), a top bar (the environment badge, a light/dark switch
  kept in `localStorage`, the signed-in user with a sign-out menu);
- embedded: no sidebar or top bar (the host has its own); the sections are tabs above the
  content;
- the sign-in page is a card with the hugr logo, one button per issuer naming its host;
- pages: a 24 px title with a line of context, tables in a bordered box with a soft header, names
  in JetBrains Mono, status chips.

The hugr logo and icon are the Hugr Lab design system's (`src/assets`, not tresor-server's files).

**Lists are read page by page** from the API's cursors, never whole: a tenant mirrors hundreds of
community extensions, and its channels hold thousands of releases.

- Every list has a page size (50, 100 or 200), previous and next. "Previous" replays the cursors
  already seen; nothing is loaded ahead.
- Name search is the API's: a **name prefix**, so a page never filters only what it happens to
  hold. 1b adds `prefix` to two routes:
  - the index's `GET …/channels/{c}/extensions[?prefix=]`: names starting with it (the cursor
    stays the last name);
  - the management list `GET …/channels/{c}/releases[?prefix=]` (extension names starting with
    it), beside `state`.
- **Channel** (1b): its extensions from the index route, by name: the current version for a
  chosen DuckDB version and platform, and visibility. Its releases (every extension, with the
  state filter) are a second tab; an extension's own page lists its releases from
  `…/extensions/{ext}/releases`. 1a's channel page read up to 10,000 releases at once; it goes.
- The tenants list (server scope) and events are paged the same way.

Phase 2's forms (grants, upstream allowlists, extension groups) follow the same rule; the routes
they need without paging today (an upstream's allowlist, an extension's index rows) gain it there.

### Access and identity (2a)

The tenant's sections become Channels, Groups, Access, Identity, Publishers, then Events and
Statistics. Groups are listed for a group's administrators too (read only); the others are a tenant
administrator's. Every form sends what the API takes and shows the API's own message on a `400`.

- **Access**, by principal, as tresor-server's Access screen:
  - left, the tenant's principals with their grant counts, paged with a prefix search, from a new
    route `GET …/grants/principals[?prefix=&cursor=&limit=]` (tenant admin; rows `principal`,
    `grants`; by principal, cursor the last one; issuer-wide and publisher principals included). A
    `subject:` principal is marked "a person": grants go to roles and groups, a person or a client
    only as an exception, and the page says so;
  - right, the chosen principal's grants (`?principal=`, paged): on what, in which channel, the
    verbs, and revoke (confirmed);
  - a form to grant to a principal, typed or chosen: on the tenant, a channel, an extension or an
    extension group, in every channel or one, with the verbs. `admin` on a group says it manages
    the members' releases and never the members; `audit` is offered only on the tenant.
- **Who may use an extension** (its page in a channel, tenant administrators): the grants that
  reach it (`?extension=`), those of other channels left out, each with how it reaches it (`via`)
  and the verbs that apply (`verbs_on_extension`). Only a grant on the extension itself is
  revoked there; the others say where they are changed.
- **Extension groups**: the list (paged, prefix; members and grant counts), a new group; a group's
  page with its description (edited with `If-Match`), its members (paged, prefix; added as names
  separated by commas or spaces, at most 100 at a time, and removed one by one, each confirmed with
  what it changes: who gains or loses the name), its grants (`?extension_group=`) with a link to
  grant on it, the group's recent events (`subject=extension-group:<name>`, kept exact: the API's
  filter is a prefix; shown to those who may read the tenant's events), and removal (refused by the
  API while a grant names it, which the page explains). A group's administrator sees the page
  without its forms, grants or events.
- **Identity**: the issuer records (name, URL, algorithms, required claims, claim paths, the
  console client; at most 16 per tenant, so read in one page), a new record (the API fetches its discovery document and JWKS, so a failure is
  shown as the API words it), removal (with the record's ETag, warning that its grants go with it),
  and its console client set or removed. The tenant's audiences are listed; adding and removing
  one is a server administrator's.
- **Publishers**: the list, a new publisher, removal (its grants and credentials go with it); a
  publisher's page with its GitHub credentials (added with owner and repository ids, workflow, ref
  pattern, environment; removed) and API keys (issued with an expiry, the key shown once and never
  again; revoked), and its grants (`?principal=publisher:<name>`).

### Distribution (2b)

The tenant's sections gain Upstreams and Blocks (a tenant administrator's); the server's gain
DuckDB versions.

- **Upstreams**: the list (name, kind, the channel it feeds, mode, state, visibility, the last
  run's counts, whether a run is requested or running), a new upstream (kind; channel; mode;
  visibility; platforms as chips; for a repository its prefix and pinned key fingerprints; the
  first allowlist entries; a configured credential by name), and an upstream's page:
  - sync and dry run; pause or resume, public or private, and removal (its releases stay) with
    its `If-Match`; each confirmed;
  - for a repository, its credential set or cleared (the configured names are a server
    administrator's to list, so the name is typed) and its pinned keys added and removed (a key in
    the path as is: `sha256:…`, since the API refuses escaped paths);
  - platforms added and removed, each removal confirmed;
  - the allowlist, page by page with a prefix, from `GET …/upstreams/{name}/extensions`, which gains
    `?prefix=&cursor=&limit=` (by name; without `limit`, the whole allowlist as before); an entry
    added or replaced (name, versions, the reserved-name override) and removed;
  - the last run: when, dry or not, counts by outcome, the first problems and an error;
  - the cells, page by page, filtered by outcome.
  - The tenant's shadows (core names it replaced) are listed under Upstreams, paged, each removable.
- **Blocks**: the tenant's blocked bodies (hash, reason, when, who), a body blocked by its hash
  with a reason (confirmed: its releases are yanked in every channel), and unblocked.
- **Channels**: a tenant administrator creates one (name, kind); a channel's administrator adds
  and removes its DuckDB versions on its page. On the Keys tab a channel's administrator activates
  a trusted key and retires a trusted one (with the key's `If-Match`, confirmed, the API's refusal
  shown as worded); a server administrator also adds a key by signer reference and may force.
- **Server**: tenants created (name, display name, storage domain) and suspended or resumed (with
  the tenant's `If-Match`, confirmed). Spec 0019: a suspended tenant has **Delete…**, enabled from
  its `deletable_at` (before then a note says when). Its dialog says what goes and what stays, says
  to retire the keys in their key sources, and asks for the tenant's name typed in full; it sends
  the tenant's `If-Match`. A deleting or deleted tenant shows a deletion view instead of its
  screens (which would all answer `404`): the state, when and by whom it started, the rows
  deleted, the passes, the table reached, the last error, the next attempt, and the keys to
  retire. DuckDB versions listed and added (name, kind, a maximum C API
  per major), and a C API added to one.

### The micro-frontend contract (1b; kista's contract version 1)

This is tresor-server's contract with kista's names, plus `tenant`. kista's contract number is
its own; a shell checks each module's. An adapter that also passes `tenant` to tresor-server is
safe, since tresor ignores unknown options.

```js
const m = await import(`${apiBase}/ui/mfe/kista.js`)   // exports contract (= 1), mountKista, KistaConsole
const h = m.mountKista(el, {
  apiBase,            // kista's origin or the shell's proxy prefix, no trailing slash
  getToken,           // (audience, {renew}?) => Promise<string>
  tenant,             // optional: a tenant scope; absent: the server scope
  audience,           // optional: overrides the audience kista names
  basePath,           // the host path the console lives under
  theme,              // "light" | "dark"
  locale,             // reserved: "en" only
  onNavigate,         // (path, {replace}) => void
  onTitle,            // (title) => void
  onUnauthorized,     // () => void
})
h.update({ theme, path, locale, tenant })
h.unmount()
```

- **Audience.**
  - The console reads it from `/api/v1/console` or the tenant's `console` route (the first
    issuer's), unless `audience` overrides it, and calls `getToken(audience)` with the raw `aud`
    value.
  - The host maps it to what its IdP needs: an Entra `api://kista-acme/.default` scope, a ZITADEL
    project, a Keycloak audience mapper.
  - The host issues tokens only for audiences it knows, never whatever a component names. A
    tenant's console client can name only an audience of that tenant (its canonical one, or one a
    server administrator assigned), but the host's allowlist is what keeps a component from
    obtaining a token for another service.
  - `getToken` does not say which scope asks: a host that passes `audience` and changes `tenant`
    keeps them consistent itself.
- **`getToken`.**
  - The console keeps no token: it calls `getToken` before each request (the host caches).
  - `{renew: true}` means a **newly issued** token with a fresh `iat` (MSAL's `forceRefresh`),
    not another cached one. The console checks `iat` against `admin_token_max_age` and asks
    `renew` before the API would refuse the token.
  - A rejected `getToken` shows "no token for audience X" and does not call `onUnauthorized`.
- **Routing.** The console's own paths, below `basePath`:
  - with `tenant`, the tenant's paths (`/channels/prod`), default `/channels`;
  - without it, the server scope's paths (`/tenants`, `/tenants/acme/channels/prod`), default
    `/tenants`;
  - standalone adds `/server` or `/t/{tenant}`.

  Inside, a memory router. As in tresor-server, the host sees **its own full paths**:
  - the first route is read from `window.location` below `basePath` (another path: the default);
  - `onNavigate` receives `basePath` + the console's path and query;
  - `update({path})` takes a host path the same way (the host's back button);
  - without `onNavigate`, the console pushes those paths to `window.history` and ignores
    `popstate` outside its `basePath`, so two consoles do not reset each other. Embedded,
    `onNavigate` is recommended.
- **`update`.**
  - A changed `tenant` remounts: a new router, the default route, answers in flight dropped. With
    `path` in the same call, `tenant` applies first.
  - An unknown tenant shows "no such tenant" (the `console` route's `404`).
  - A server-scope mount with a tenant token gets `400` from `/api/v1/whoami` and shows "not a
    server administrator".
- **Custom element** `<kista-console api-base tenant audience base-path theme locale>`:
  - observed attributes: `tenant`, `theme`, `locale`;
  - `getToken` and the callbacks are properties, set before or after the element is upgraded; a
    token is never an attribute. The element mounts once `getToken` is set;
  - events: `kista-navigate` (detail `{path, replace}`), `kista-title` (detail the title),
    `kista-unauthorized`; the element always reports its moves (as its `onNavigate` property or
    the event), so a host using it keeps the address bar itself;
  - a `navigate(path)` method, a `data-contract` attribute, and `data-kista-theme` for the dark
    defaults.
- **Rendering.**
  - Into the element's open shadow root, one console per element.
  - Styles are constructed stylesheets (`adoptedStyleSheets`), so the host's CSP needs no
    `'unsafe-inline'`. A browser without them would need it; kista supports none.
  - `@font-face` is added to the document once, skipping a family `document.fonts` already has,
    so a platform that also loads tresor's console downloads Manrope once.
  - A minimum width of 960 px; below that, it scrolls.
- **Theme.** tresor-server's CSS variables, on the host element and unprefixed, with its values
  and its format (whole colours, `--brand: #338a86`, not channel triplets): `--surface,
  --surface-soft, --ink, --ink-muted, --border, --brand, --brand-strong, --on-brand, --navy,
  --focus, --success(-soft), --warning(-soft), --danger(-soft), --row`. A platform sets them once
  for both consoles; host values win. The dark defaults apply under the host's
  `data-kista-theme="dark"`.
- **Entry gating.** The shell decides whether to show the kista entry with the token it would
  pass in, by the scope's gate above. The platform knows which tenant a user works in: by design,
  kista has no route listing the tenants a token administers (spec 0007: no customer
  enumeration).
- **Versioning.** Additions keep `contract = 1`; a breaking change is 2.
- **Delivery to a shell.**
  - Recommended: the shell proxies kista under its own origin (`/kista/…`), which needs no CORS.
  - Otherwise: `ui.allowed_origins`, and the shell's CSP allows kista's origin in `script-src`,
    `font-src` and `connect-src`.
  - CORS (1b) on `/ui/mfe/*` and `/api/v1/*`, exact origins only:
    - allowed headers: `Authorization, Content-Type, If-Match, If-None-Match, traceparent`;
    - exposed headers: `ETag, Location`;
    - `Access-Control-Max-Age: 600`, `Vary: Origin`, no credentials;
    - a preflight (`OPTIONS`) from an allowed origin is answered before the rate limiter and the
      method check; any other preflight gets `403`;
    - `ui.enabled: false` serves no console, so `allowed_origins` then gives no CORS either.
- **Test host.** `npm run host` serves a page on another origin that mounts the console as a
  shell would.

**The platform.** The hugr platform's shell (and Enterest's) lists its components; tresor-server
and kista are two entries, each loaded from its own service by the contracts above. Each also runs
on its own at `/ui/` with its own sign-in. Nothing in kista depends on the platform. The shell's
own spec settles:

- proxying;
- the IdP client that issues tokens for both services' audiences;
- navigation between components.

### Package layout

```text
web/console/                   the console: src/main.tsx (standalone), src/mfe.tsx (contract, 1b), e2e/
web/console/console.go         embed, /ui/ serving, the per-scope CSP
internal/config                + ui:
web/console/mfe-host/          the test platform (1b): npm run host, vite.host.config.ts
internal/api                   + /api/v1/console, tenants/{t}/console, issuers/{name}/console, prefix (1b),
                               grants/principals (2a)
internal/serve                 + /ui/ routing, CORS for shells (1b)
internal/store, migrations/*/0015_console.sql   + issuer_console_clients
internal/tenants, internal/audit, cmd/kista     + console clients, their events, kista admin issuer console
Makefile, .github/workflows/ci.yml               + make console; console, console-e2e jobs
```

## Security

- **No new authority.** Every action is a management API call with the user's own token,
  authorized by the API exactly as `curl` is. The console's checks only hide things.
- **Tokens**:
  - in memory only;
  - never in `localStorage`, a URL or an attribute;
  - one session per scope, tenant and issuer;
  - embedded, the host holds them.
- **XSS containment.** An XSS could still use a live token, so:
  - the CSP is strict and per scope: no inline script, no `eval`, `connect-src` limited to kista
    and that scope's IdPs, and a tenant cannot widen another scope's policy;
  - no third-party scripts;
  - React's escaping, no `dangerouslySetInnerHTML`.
- **Phishing.** kista's origin never redirects to a tenant's IdP without showing its host first.
- **Scopes cannot mix.** A server token is used only in the server scope, a tenant token only
  under its tenant's prefix. The API refuses the other way round anyway (spec 0007).
- **Public routes.** `/api/v1/console` names the server sign-in clients. A tenant's `console`
  route follows spec 0007's `404` for unknown and suspended tenants and lists only issuers whose
  administrators opted in. Public client ids are not secrets.
- **Framing** is refused unless `ui.frame_ancestors` allows it. **CORS** allows only configured
  origins, without credentials.
- **Supply chain**: a lockfile (`npm ci`), the licence gate, `npm audit`, Dependabot.

## Testing

- **Go**:
  - `/ui/` serving: the fallback, `404` for missing assets, methods, `<base href>`, cache headers,
    the ETag;
  - the per-scope CSP: a tenant's issuer origin never appears in another tenant's or the server's
    policy, and discovery endpoints on other hosts are included;
  - `/api/v1/console`, and a tenant's `console` route (`404` for unknown and suspended, the
    per-client audience);
  - issuer console clients:
    - the shared store suite on three dialects (set, replace, removed with the record);
    - the API: `If-Match` with the issuer id, and a re-added record not inheriting;
    - the CLI and the events coverage test;
  - CORS and preflight (1b); the `ui:` validation;
  - `prefix` on the extensions index and the releases list, with cursors (1b);
  - `grants/principals`: counts over both grant tables, prefix and cursors, tenant administrators
    only (2a);
  - an upstream's allowlist paged with a prefix (2b).
- **Unit** (Vitest, jsdom, Testing Library):
  - the API client: If-Match, one renewal per `401`, none on `404` or `400`, the throttle, the
    token bound to its scope prefix;
  - the renewal schedule;
  - the contract (1b): `mountKista`, the element, `update` with `tenant`, events, routing under
    `basePath`, `popstate` outside it ignored, a rejected `getToken`;
  - the forms' rules (2a): a grant's request body, the verbs offered (audit on the tenant only,
    install only to an issuer-wide principal, a publisher's), member names, required claims and
    claim paths, group grants in `Perms`;
  - (2b) an upstream's request body (a repository's prefix, keys and credential only), allowlist
    names, a run's counts, a key's path segment.
- **e2e** (Playwright, Chromium, against `kista serve`, with Keycloak in docker as tresor-server
  does):
  - sign-in in both scopes;
  - a tenant administrator yanks and purges a release;
  - an extension administrator sees only its extension;
  - a token without admin or audit sees nothing to administer;
  - `/ui/t/other` shows the IdP host and does not redirect;
  - an expired session's popup sign-in keeps a form;
  - (1b) the micro-frontend in the test host on another origin, two instances on one page: the
    token per audience, `renew` semantics, theme, `onUnauthorized`, navigation;
  - (2a) a tenant administrator adds a name to an extension group, grants install on it to a
    principal, is told why the granted group cannot be deleted, sees the grant on the extension's
    page and, searching by prefix, in Access, and revokes it; a group's administrator sees the group
    without forms; an issuer record and a publisher with an API key are added and removed;
  - (2b) a tenant administrator adds a core upstream, adds and finds an allowlist entry, requests a
    dry run and removes the upstream; blocks and unblocks a body; creates a channel and gives it a
    DuckDB version; a server administrator creates a tenant, suspends and resumes it, adds a DuckDB
    version, and adds a key to the channel by signer reference and activates it.

## Alternatives considered

- **A server-rendered UI with a cookie session**: CSRF, a session store across replicas, and no
  micro-frontend.
- **Module federation** couples the host's and kista's build versions. **An iframe**: sizing,
  navigation and the token cross a frame by `postMessage`, which is more contract, not less.
  tresor-server rejected both. The ES module plus custom element can move to federation later
  without a contract change.
- **One sign-in for both scopes**: spec 0007 makes a token one or the other by design.
- **One CSP for all of `/ui/`**:
  - every tenant's IdP origins would be public;
  - the header would grow with the tenants;
  - any tenant could widen the policy the server administrators' console runs under.
- **Tenant console clients in server config**: a hosted deployment's tenants bring their own IdP,
  and only they can register a client there.
- **A component library** (Radix, shadcn): its injected styles need `'unsafe-inline'`.

## Follow-ups

- **The platform shell's spec**, outside this repository: proxying, its IdP client, navigation
  between components.
- **A shared Hugr Lab design-token package**, replacing the copies once there is a third console.
- **Localisation**: `locale` is reserved.
- **Release signatures in the API**, if a release's page should list them.
- **Enterest's cabinet views** mount beside this console by the same contract; they live in
  Enterest's repository.
