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
A tenant administrator's home, standalone or embedded (and a server administrator's in an opened tenant), is the
**Catalogue**, with **Needs a decision** under it and its count (spec 0041); anyone else's is
**Channels**. The sidebar (or the tabs, embedded) groups them: the work on the catalogue and the
channels first, then **Organisation**
(Groups, Access, Identity, Publishers, Blocks, Licences, Limits) and **Audit** (Events,
Statistics). Standalone, **Switch** beside the scope's name goes back to the landing, to sign in to
the server's administration or another tenant (each scope signs in on its own).

| Section | Who | What it does |
| --- | --- | --- |
| **Catalogue** | tenant administrators | the home (spec 0041): a matrix of every source and name of the [catalogue](catalogue.md) (its icon, summary and versions, held ones with their end of hold) against the tenant's signed channels (in [the channels' order](administration/tenants-and-channels.md#the-channels-order)'s sequence, then the others by name, on the entry page too), each column headed by the channel's follows and hold; a cell shows the channel's rule (its mode and current version), the version that waits (**→ waits**, less a skip), when the next automatic placement is while a hold lasts, a failed placement, "serves it from …" when the channel's rule names another source, a follow's skip with its reason, and **+ Rule…** (or **Set rule…** where the channel has one). Filtered by name prefix and source; "decisions wait" links to the queue. **Add a build…** (a caller with `publish` tenant-wide, which `admin` does not imply) [adds a build to the catalogue](publishing.md#publishing-into-the-catalogue) from a `.duckdb_extension` file: its name is taken from the file name and its version and platform from its footer, read in the browser (kista reads it again and decides; a field the file does not tell is left empty to type), private unless public is chosen. A compressed file (`.duckdb_extension.gz`) is not sent: upload the uncompressed extension; nor is a DuckDB-Wasm (`wasm_*`) build, which kista does not take. A build the catalogue holds already is said so |
| Entry page | tenant administrators | one name with every source of it side by side: its icon (64 px) and summary; **Rules**, each channel's rule for the name edited in place (its source and mode; the unsaved changes listed, one change per channel on **Save**), with the channel's downloads of it over 30 days, **Promote…** from the channel and **Clear…**; then per source its links (docs, homepage, repository: each opens in a new tab with `rel="noopener noreferrer"`, its host, and its port when it names one, shown beside it in ASCII form) and licence text, its licence and the licence keys its builds declare, **Edit…** of the metadata on the tenant's own sources (never a distributor's entry: the summary, the links, the licence text, a PNG file, or removing the icon). The dialog starts from the metadata as the API answers it when it opens, not from the page's copy, with the server's [`metadata`](configuration.md#metadata) bounds from the same answer; the write sends the whole metadata, the icon not changed by its hash. A write the API refuses leaves the dialog open with what was typed; when the icon changed meanwhile (`409`) the metadata is read again and the same **Save** goes through. Another writer's change of a text member made while the dialog is open is still overwritten, and each version's builds, their state (held until when, withdrawn and why, revoked), visibility and where each is placed. **Place…** places a version into a signed channel where the caller holds `promote` on the name (which `admin` does not imply), privately, not current, or early for a held version (a channel administrator's); **Purge…** deletes a build placed nowhere; a server administrator withdraws a distributor's version with **Withdraw…** and a reason. The name's **Reports** below. Version constraints in a rule are not offered: a spec of their own |
| **Needs a decision** | tenant administrators | the [decision queue](catalogue.md#know-what-waits) (spec 0041), filtered by channel: new versions under manual rules (**Promote…** from a channel that holds the version, the channel's previous stage in the order first, else **Place…**, either only with `promote` on the name; **Skip**; **Make auto**), holds ending within a day (**Place early…** and **Purge…** of the version the hold is of, as kista names it), names a follow skips (**Set rule…**, **Dismiss**), names in no channel or taken by some channels only (**Place…**, **Set rule…**, **Dismiss**, and a link to purge on the entry's page), placements that failed (**Open the block**, **Make manual**). Skip and Dismiss are decisions kept in kista, the same for every administrator; **Undo** removes the ones the page wrote (one another administrator changed since is left, and the page says so). **Set rule…** says what happens next: nothing by itself under `manual`, or under `auto` the newest version once the later of its source's and the channel's holds has passed. The row of a version that waits says what is held about it ([below](#a-waiting-versions-row)); **Report & licence** shows an item's licence and the name's reports; **Tell me of these…** says where `source.waiting` goes (kista sends it to no one itself) |
| **Channels** | any administrator | the channels; a new channel (tenant administrators); a channel's DuckDB versions added and removed (its administrators). A tenant administrator records [the channels' order](administration/tenants-and-channels.md#the-channels-order) with **Set the order…** (each signed channel names its next, or nothing) and, once it is set, switches between **List** and **Pipeline**; a channel's administrator sees the list of its own channels only |
| Channels: Pipeline | tenant administrators | the order (spec 0043) as stages, a chain after another: each stage's card (its follows, its rules counted by mode, "as it lands" included, its DuckDB versions, its hold and its names, its retention in force (spec 0042: `keep 3 · grace 720h`, or why there is none), and what waits for it: "N versions wait", while reading "Reading what waits…", or that it could not be read); under the cards, one matrix per chain, a row per name and a column per stage, so a name's progress reads in one row: in each stage its rule and current version, "serves it from …" when its rule names another source than the previous stage's, or "no rule", and what waits from the previous stage. A version waits in a cell (a DuckDB version of the stage and a platform), as the placement pass finds a rule's waiting version, when it is the previous stage's current there, the stage does not hold it already (an active release anywhere: the pass completes it), the stage never had it in that slot, and it is newer than everything the stage has or had on every cell its build serves (active, deprecated, yanked, withdrawn or purged); less a skip, the newest of the cells is offered. **Report & licence** opens the version's licence, the reports of its builds current in the waiting cells, each under its platform and slot (none for a build of no known body), a link to every report on the entry's page, then **Promote…** (K4's dialog, from the previous stage, the version filled in; with `promote` on the name in the stage and `publish` in the previous one, else the panel names the right missing), under a manual rule **Skip** (a decision, as in the queue), and **Not now**. **Edit the order…** changes it: the dialog lists the channels the order names too, the edges of channels it does not list are kept, and an order another administrator changed meanwhile is read again. The order is for display only: kista places and promotes as before |
| Channel: Extensions | channel administrators; an extension administrator sees its own extensions | the channel's extensions from the index, by name prefix, with the current version for a chosen DuckDB version and platform |
| Channel: All releases | channel administrators | every release, filtered by state (`retired` too) and name prefix, with its source, whether it is served, and whether its distributor withdrew it |
| Channel: Sources | channel administrators | each extension's [rule](catalogue.md): its [source](upstreams.md#a-names-source-in-a-channel) in the channel, the rule's mode (`auto`, `manual`, `follow`, or as it lands), the version the channel holds and what waits under the rule (**→ waits**: the newest version it could take that the channel has not had, spec 0041), or when newer the newest available in the catalogue, when the next automatic placement is while it waits for a hold, the placement pass's last outcome, who set it and when, the sources with releases of it. **Change…** switches the source (to a source with releases there, the tenant, or any `upstream:<name>` or `publisher:<name>` of the tenant) and the mode (never `auto` for the tenant; a switch without a mode keeps the rule's, but a switch to the tenant turns `auto` to `manual`, and a follow's rule moved to another source becomes `manual`; the dialog says which); **Place…** places a version of the source by hand (with `promote` on the name; early for a held version); **Clear…** removes the rule. In a signed channel, the channel's **hold** (`24h`, `2d`, `0` for none) and its **Follows**: each followed source with the names it skips and why (as of the placement pass's last look), followed and unfollowed there |
| Channel: Retention | channel administrators (a signed channel's) | [version retention](administration/tenants-and-channels.md#retention) (spec 0042): the rule in force, each field with where it comes from (the channel's own or the tenant's), the last and the next pass, and the channel's own rule (keep a number or `none`, the grace; empty for the tenant's); what is always kept; for tenant administrators and auditors each signed channel's rule in force, and the tenant's default (set by tenant administrators); the pins (**Pin** a version in one DuckDB version or every one, with a reason; **Unpin**); per name and DuckDB version the current, kept, next retired and retired versions; the next pass's plan: **Retire** (each version's DuckDB versions, platforms, bytes, why: the versions each line keeps, and whether a purge would free each body or who else holds it), **Purge** (past their grace, those a pin keeps marked) and **Retired, in the grace** with when each is purged and **Restore** (on a pinned purge row too, and on every row while nothing is purged; its confirmation says a restore holds until the next pass unless the rule or a pin keeps it; pin what must stay, a channel administrator's act); **Retire the line…** (a DuckDB version, served or no longer, and optionally one extension) |
| Channel: Events | a channel's administrators who are not auditors | the channel's events (spec 0041: its own and those under it, never the installers'), with the API's filters |
| Channel: Keys | channel administrators | trusted, active and serving keys, key events, re-sign progress; activate and retire a trusted key; a server administrator adds a key by signer reference: a channel's first key is active at once unless **active at once** is unticked, any later one starts trusted |
| Extension page | extension administrators | its releases, its **Reports**, and (tenant administrators) who may use it and through which grant. **Promote…** (a caller with `publish` on the name in this channel and `promote` on it in another signed channel of the same package type; shown only while this channel has an active release of it) [promotes](publishing.md#promotion) a version of it there: every active release of the version this channel serves, all or none, privately or not current if asked; a version the target holds already is said so, nothing changed |
| Release page | extension administrators | build, body hash, provenance, origin, state history (a retired release's retirement and the state it came from); yank, deprecate, activate, make current, public or private, restore (a retired release, until the next pass unless the rule or a pin keeps it: pin what must stay, a channel administrator's act), purge (typing the name to confirm); its Reports |
| **Upstreams** | tenant administrators | upstreams, each with its home channel and an eager mirror's [hold](upstreams.md#holds) (set on its page: `24h`, `2d`, `0` for none; only a mirror into a signed channel takes one, never a lazy mirror or a passthrough channel's): add, sync and dry run, pause, resume, public, private, remove; platforms, pinned keys, credential, allowlist (sync, dry run and the credential not for bundle mode, which shows its last bundle); a mirror's fetch mode, eager or [lazy](upstreams.md#lazy-mirrors), set when it is added and switched later, its entries' eager mark, and for a lazy mirror **Fetch now** (its whole matrix) and the cells not asked for yet; last run and cells; a repository upstream's usage forwarding (on or off) and its last run; the tenant's shadows; **Client keys** (spec 0049): the tenant's [client keys](signing-keys.md#client-keys), live or retired, each with its public key to copy for the source of a private upstream (the tenant's auditors read them through the API, not here), **Retire…**, and for a server administrator the signer reference, the protection tier and the form that registers a key by its reference; a tenant without a key reads that a server administrator registers one; **Feeds**; in the server scope, **Upload a bundle** |
| **Groups** | tenant administrators, group administrators (read only) | extension groups: members, description, grants, recent events, removal |
| **Access** | tenant administrators | principals with their grant counts; a principal's grants; grant and revoke |
| **Identity** | tenant administrators | issuer records and their console clients; the tenant's audiences (changed by a server administrator) |
| **Publishers** | tenant administrators | publishers, their keys (the public SSH keys their CI signs with: register, remove, last used), and what they may publish; each publisher's [hold](upstreams.md#holds) (for a [distributor's publisher](publishing.md#distributors-publishers), its effective hold), set on its page (a distributor's publisher's by a server administrator; a distribution administrator, who may set it too, does so with the API) and, for a distributor's publisher, its distributor (set with the CLI or the API). A publisher's page shows its `id` (spec 0037). The **Minimum hold for distributors' publishers** card shows and sets the tenant's [minimum](access.md#the-minimum-hold-for-distributors-publishers) (spec 0037; a caller who may not read it does not see it). A release made by a publisher shows its signed request |
| **Blocks** | tenant administrators | block a body by its hash with a reason (its releases are yanked in every channel); unblock; **What it is**: the tenant's catalogue builds of the body (spec 0041), "nothing in the catalogue" for one it holds nothing of |
| **Licences** | tenant administrators | the tenant's licences, each with its catalogue **Entry** (spec 0035) (expiring within 30 days flagged); a licence's claims and limits; import a file into an entry: the dialog reads the file's extension and key, lists the entries whose live keys include it, each with its kind and, for a distributor's publisher, the distributor, preselects one only when it is the only one, and lets another be named (kista's `400 kid_untrusted` is shown); the licence stored in that entry is replaced after a confirmation; public or private, remove. A distributor's publisher's licence is read-only to a caller who is not a server administrator (spec 0037: no Remove, Make public or Make private; its licence manager writes it), and the import dialog lists such an entry without letting them choose it ("a distributor's: its licence manager writes it"); a server administrator's console does not change; each relaying upstream's last run, refusals and **Sync now**; the licence keys of the tenant's live builds, each with its entries and their builds, with a licence that no live build of its entry declares flagged. A publisher marked as a source of licence keys is badged on **Publishers**. See [Licensing](licensing.md) |
| **Limits** | tenant administrators | the tenant's [limits](administration/tenants-and-channels.md#limits) (spec 0038), read only: for bytes, channels, upstreams and publishers, what is used, what applies (a reached limit marked) and what is set (`default`, `unlimited` or a value). A server administrator sets them with the CLI or the API |
| **Events** | auditors | the tenant's events with the API's filters, the kinds' families as chips (`release.*`, a list of them sent as one `kind`), and an event's detail |
| **Statistics** | administrators, auditors | **Downloads**: per day over 7, 30 or 90 days, and by extension, version or platform; **Usage**: the users per day, and users and events by day, extension or version, with use without a valid licence and counts received from downstream kistas apart; within the caller's grants |

**Reports** lists the documents attached to a release's body: kind, title, origin (the tenant, a
publisher, or a feed and its verified issuer), date, expiry, and summary. Administrators download a
document (saved as a file, never opened) and remove it, and attach one on a release's page; tenant
administrators also mark it `readers` or feedable. A vulnerabilities summary never reads "no
findings" while a component is unchecked or unmarked, but "N of M components checked"; a scan is
flagged stale after 30 days only when its statement carries no unexpired `valid_until`. **Feeds**,
on the Upstreams page, lists subscriptions with their status, last run and last
success; they are added (with `via`, for a feed taken through a relaying tenant), synced, paused,
resumed and removed there. **Hand on…** sets a feed's `export` ("Hand on: to bundles and to kistas
that take this tenant's feed"): the confirmation names the source and says that every holder of
`feed` on a channel will receive its documents; adding a feed with it set asks the same. A tenant
hands on one feed per source: while another feed of the same source hands it on, the change is
refused and the page shows the refusal, which names that feed. A feed
whose relayed answers end at a statement its pinned keys do not verify says so in a line. Changing a feed's credential,
keys, kinds or readers is done with the API or the CLI. See [Attachments and the feed](attachments.md).
A feed whose source sends what this kista is too old to read, and an upstream whose last run met a
revocation state or a route version it does not know, say so in a line ("This kista is older than
its source: …"); see [Compatibility](compatibility.md).

### A waiting version's row {#a-waiting-versions-row}

In **Needs a decision**, the row of a version that waits (under a manual rule, or held) says what
is held about that source's version, from one read
(`GET …/extensions/{ext}/attachments?source=&version=&head=true`):

- who stands behind each report, from kista's record, never from the document: "Report from
  `<issuer host>`, signature verified" (with "by `<publisher>` there" when a publisher stands
  behind it at the source), "A publisher's own report, attached by `<publisher>`", or "The
  tenant's own report, attached by `<principal>`". A feed's, a publisher's and the tenant's are
  separate lines;
- then its issue, date, depth, the points of attention by kind with their counts, the sections not
  `analysed`, its coverage of the version's builds as the catalogue holds them ("report held for N
  of M builds; K read"; for a version of one build, whether it was read), and its `valid_until` or
  "expired". The issuer's own words are quoted. No point of
  attention with nothing evaluated reads "not evaluated", never "no points of attention"; a summary
  kista could not read whole says "summary incomplete: open the report";
- the vulnerabilities line, by the rules above;
- "No report held", only after a successful empty read, with when the feeds last succeeded;
- nothing at all for a caller who may not read the name's documents.

A head its producer did not chain is listed after the higher issue, on the row and in the Reports
block. kista shows the issue, its
date, `valid_until` and the feeds' last success, and promises no more: a relay can withhold a
document, and a lower issue can show as current when the highest was withdrawn before this kista
first received the body's documents.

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
- The border around the frame names who the page is from, from the record ("`<issuer host>`'s
  page"; a publisher's or the tenant's own report says so). What the
  page says is the issuer's word, not kista's.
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
| **Tenants** | every tenant but deleted ones (name, state, storage domain, expected holder); create (optionally with an expected holder), suspend, resume, delete; set and clear a tenant's expected holder; open a tenant with every right |
| **DuckDB versions** | list and add DuckDB versions with their maximum C API per major; add a C API |
| **Reserved names** | the server's [reserved names](publishing.md#reserved-names), each with its kind and sources, by name prefix; reserve names (core or community; on a `409`, **force** is offered for the next try: the tenants' releases stay, and the answer names, by name, the tenants keeping them); remove a name administrators alone reserved |
| **Credentials** | the configured upstream credentials: name, kind, the tenants that may use each, its prefixes, whether its releases may be public, and the upstreams forwarding usage with it; never their settings |
| **Server events** | the server's own events |

**Warnings.** A change whose answer carries [warnings](api.md#warnings) (today, an entry holding a
licence served publicly: [Licensing](licensing.md#public-serving-of-licensed-entries)) went
through; the console shows the last change's warnings above the page, saying nothing was refused,
until **Dismiss** (the focus then goes to the page's heading) or the next change; a failed change
clears them. Only an administrator of what the change touched is shown them.

**Uploading a bundle.** In the server scope, a tenant's Upstreams page has **Upload a bundle**: a
file picker, an optional SHA-256 pasted from the export's output (the hex, or its `sha256 …` line),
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
**Recent uploads** lists the tenant's latest 100 uploads, with **Import again** for a failed one and
**Abort…** for one uploading, queued or failed. Uploads abandoned or failed count against
`bundles.max_uploads` until aborted or expired. See [Uploading a bundle](upstreams.md#uploading-a-bundle).

**A tenant's expected holder.** A tenant's page in the server scope shows the holder its licences
must name, or none. **Set holder…** (or **Change holder…**) asks for the holder id, a licence's
`sub` of 1 to 128 bytes; **Clear holder…** removes it after a confirmation. Both send the tenant's
`If-Match`. Setting it while the tenant holds a licence of another holder is refused, and the page
shows kista's message naming those licences: remove them first. The new tenant form takes an
optional expected holder too. See [An expected holder](licensing.md#an-expected-holder).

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
