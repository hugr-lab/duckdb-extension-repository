---
title: Attachments
---

# Attachments

An **attachment** is a document about one extension binary: an SBOM, a vulnerability report, a
review, a provenance attestation, a report, or notes. It is bound to a catalogue entry's binary: the
entry's source, its package type and name, and the body hash (the file without its last 256 bytes,
as `kista ext inspect` prints it), so it never applies to another build. A document belongs to no
tenant: it is about the catalogue, which is the server's.

A document is **written** by one of two (its `written_by`):

- **the source** itself (`written_by: source`): a tenant writing about its own source's builds, by
  its administrators, or by its CI next to its build, signing with one of the tenant's publisher
  keys (SBOMs and provenance only; no grant carries `publish`). A tenant never writes a `report`,
  and never about another source's build;
- **the server** (`written_by: server`): a server administrator, about any source's build, any
  kind. A report is always the server's (Enterest's reports, for one, are posted this way).

kista takes a document on its source's word: no document carries a signed statement, and none
travels between kistas or in a bundle. Feeds, issuers' statements and attestation keys were removed
([spec 0053](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0053-one-catalogue/spec.md));
a mirror of a kista brings no documents until the index carries them. The design reasoning is in
[spec 0011](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0011-attachments/spec.md).

## Documents

### Bound to a body

An attachment names a source's body, not a release. Every release of that build in any channel
shows it, so a placement in another channel carries its documents along. Only a body the source holds
can take one: the source's entry named in the path must have a build of that body (a purged build,
a tombstone, holds nothing). When no build of the source's entry holds the body any more (its last
build is collected or purged, see [Storage](storage.md)), the collector removes its documents too,
a blocked body's included.

### Kinds and media types

The list is closed (the code's: six kinds). A document must parse as its media type says; kista computes a summary from it
once, at intake, and the summary is what lists, the index and the console show. A document whose
summary cannot be computed is refused with `400`.

| Kind | Media types | Summary |
| --- | --- | --- |
| `sbom` | `application/vnd.cyclonedx+json` (CycloneDX JSON), `application/spdx+json` (SPDX 2.x JSON) | components, licences, crypto assets |
| `vulnerabilities` | `application/vnd.cyclonedx+json` (VDR or VEX), `application/openvex+json`, `application/sarif+json`, `application/json; profile=osv-scanner` | findings by severity, `informational` and not-affected counts, `scanned_at`; for CycloneDX also `components`, `checked`, `not_checked` ([below](#vulnerabilities-summaries)) |
| `review` | `application/vnd.kista.review.v1+json` | verdict, `analysed_at`, analyser |
| `provenance` | `application/vnd.dev.sigstore.bundle.v0.3+json`, `application/vnd.dsse.envelope.v1+json` | predicate type, builder, source repository and ref, as claimed (not verified) |
| `notes` | `text/markdown` (UTF-8) | first line |
| `report` | `application/vnd.kista.report+json` ([below](#the-report-format)) | the report's id, issue, date, depth, points of attention, sections, the number of bodies and whether this one was read |

JSON documents are limited to 32 levels of nesting. A summary is at most 4,000 bytes. A title is 1
to 200 bytes of printable UTF-8.

A provenance document's subject is the file CI built, last 256 bytes included; kista binds to the
body hash and re-signs, so the attestation's subject digest is not the body hash. kista shows what
the attestation claims and does not verify it against the uploaded file yet.

### The review format

`review` documents use kista's open schema, `kista.review.v1`. Unknown fields are refused (a typo
must fail), and so is a verdict kista does not know.

```json title="review.json"
{
  "schema": "kista.review.v1",
  "verdict": "approved",
  "analysed_at": "2026-10-01T12:00:00Z",
  "analyser": "Example Review Service",
  "capabilities": ["reads files"],
  "network": [],
  "files": ["$HOME/.duckdb"],
  "processes": [],
  "licences": ["MIT"],
  "findings": [{"severity": "low", "title": "…", "detail": "…"}],
  "text": "Markdown text"
}
```

- `verdict` is `approved`, `conditional` or `rejected`; `analysed_at` is RFC 3339; `analyser` is 1
  to 200 bytes.
- `capabilities`, `network`, `files`, `processes` and `licences` each hold at most 1,000 entries of
  at most 400 bytes; a finding's title is at most 400 bytes and its detail 8,000; `text` is at most
  1 MiB.

### The report format

A `report` is what an analyser found in a build, in the analyser's own words: one JSON object with a
few summary members kista reads and the issuer's page, `html`, which kista never parses. It carries
no verdict and kista computes none ([spec 0045](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0045-received-reports/spec.md)).

```json title="report.json"
{
  "envelope": "kista.report.v1",
  "report": "rep-2026-0042",
  "issue": 2,
  "issued_at": "2026-11-16T10:00:00Z",
  "depth": "static",
  "subject": {"bodies": [{"hash": "<64 hex>", "read": true}]},
  "attention": [{"kind": "network", "count": 3}],
  "kinds_evaluated": 12,
  "sections": [{"name": "imports", "status": "analysed"}],
  "html": "<h1>…</h1><p>…</p>"
}
```

| Member | Type and bound | Read for |
| --- | --- | --- |
| `envelope` | `kista.report.v<N>`, N 1 to 2^31 | the version, shown |
| `report` | 1 to 128 bytes of `[A-Za-z0-9._:-]` | the report's id at its issuer |
| `issue` | integer, 0 to 2^31 | shown; sorts heads a producer did not chain |
| `issued_at` | RFC 3339 | shown |
| `depth` | 1 to 32 bytes of `[a-z0-9_.-]` | how far the analysis went |
| `subject.bodies` | 1 to 1,000 of `{hash: 64 lowercase hex, read: boolean}` | the body attached to must be listed; whether it was read |
| `attention` | at most 32 of `{kind: 1 to 32 bytes of [a-z0-9_.-], count: 0 to 2^31}` | points of attention by kind |
| `kinds_evaluated` | integer, 0 to 2^31, optional | "none" differs from "not evaluated" |
| `sections` | at most 16 of `{name, status}`, each 1 to 32 bytes of `[a-z0-9_.-]`, optional | coverage |
| `html` | string | the issuer's page |

- **These members are frozen for every envelope version.** kista reads nothing else and interprets
  no version: a report of a later envelope is stored and shown exactly as `v1` is
  ([Compatibility](compatibility.md)).
- **Strict members**: `envelope`, `report`, `issue`, `issued_at`, `depth`, `subject.bodies` and
  `html`. A document that breaks one is refused with `400`, and so is one whose `subject.bodies`
  does not list the body it is attached to.
- **Everything else is carried unread.** Members are read by exact name; a document that repeats a
  read member, in any letter case, is refused, and so is one that holds a second JSON value after
  the object. Integers are written without a fraction or exponent.
- **A summary list that breaks its rule does not lose the report.** An `attention` or `sections`
  entry outside its grammar or bounds, or a `kinds_evaluated` that is not such an integer, drops
  that member from the summary and sets `incomplete`; so does one of the three spelled only in
  another letter case (`Attention` without `attention`), which is not read; the console's row then says "summary
  incomplete: open the report".
- **`html`** is semantic HTML only: headings, paragraphs, lists, tables, code, `details`; no style,
  no script, no external resource, and not the text `http-equiv` or `srcdoc` anywhere in it: a page that
  contains either (in any letter case, even in prose) is shown in the console but cannot be downloaded
  from it, and so not printed. kista checks only that it is a string; its size is the
  document's, within `attachments.max_size`. The console shows it in an isolated frame under kista's
  own stylesheet ([Console](console.md#a-reports-page)); the API serves a report as any document,
  as a file of its own type, never as `text/html`.
- **The summary** is those members without `html`, with `bodies` (their number) and `read` (this
  body's) in place of `subject`.

**Issues.** A report's issues are a chain: each issue `supersedes` the previous issue's document of
the same body, and the head is what is shown. A correction is a **higher issue**.

### Vulnerabilities summaries

- `info` and `none` are `informational`: counted apart, outside `findings`. A vulnerability is
  informational only when every rating it carries is `info` or `none`; one that also has an
  unrated or unknown rating stays a finding.
- In a CycloneDX document a component is **checked** only when it carries the property
  `kista:vulnerabilities:check` exactly once with the value `checked`; one that carries it exactly
  once with `not_checked` is counted as marked not checked. The summary has `components` (all of
  them), `checked` and `not_checked`. A property of another shape (a value that is not a string)
  leaves its component unmarked; it does not refuse the document.
- The console never says "no findings" while a component is unchecked or unmarked, but "N of M
  components checked"; a count that reached the list bound (100,000) says "at least", and a
  document at that bound is never read as fully checked ("N of at least M components checked").
- The console flags a scan older than 30 days.

A producer whose own marks differ maps them onto these; the mapping is the producer's job.

### Who sees a document

A tenant sees a document when:

1. the tenant **is the document's source** (a developer sees the server's report about its own build);
2. a server administrator **made the entry's documents visible to the tenant**: a row per (tenant,
   package type, source, name), written with `PUT /api/v1/tenants/{t}/documents/{source}/extensions/{ext}`
   and removed with `DELETE` on the same path; or
3. the document was **written by an upstream source** (a remote's index filtered what it brings;
   kista brings none yet).

Nothing else of another source's documents reaches a tenant. A source's removal keeps the rows
that name it; a tenant's deletion removes its own rows.

### Visibility

A document's visibility is its writer's to set: the source's own documents a tenant administrator
sets, the server's a server administrator. Every document starts as `administrators`. A tenant that
sees a document by any of the three rules shows its `readers` heads, through the index, to its
install holders who may see a release of the body in the channel asked about, and every head to its
administrators and auditors under the extension. **The public view of the index lists no document**
(an anonymous caller, or a public release read without a token). Readers never see who attached a
document or what it supersedes.

### Versions

A document may name an earlier one of the same source's entry, body, kind and writer in
`supersedes`, forming a chain: a tenant never supersedes the server's document, nor the server a
source's. A publisher key supersedes only what the tenant's keys wrote (every key of the tenant is
one publisher, `publisher:<tenant>`, so a key supersedes what another key wrote).

- Readers see only the head of a chain, and only if it is `readers`. They never see an older version
  in its place.
- A tenant's administrators see the whole chain of its own source's documents and the heads of the
  others'; a server administrator every chain. List rows carry `head`.
- Removing a document links its successor to its predecessor; removing a head makes its predecessor
  the head again.
- A version superseded more than a year ago is removed by the storage collector.

### Limits

| Limit | Value |
| --- | --- |
| Document size | 4 MiB, `attachments.max_size` (64 KiB to 16 MiB); a kista that takes reports usually sets it higher |
| Chain heads per (source, type, name, body, kind, writer) | 20 (`limits.ceilings.attachment_heads`) |
| Documents a source writes of its own | 100,000 (`limits.ceilings.attachments`); the server's are bounded by its operator |
| Documents held in memory while read and sent | `attachments.max_reads` (default 8) |

Attaching over the API takes an upload slot, as publishing does. The quota counts documents, not
bytes.

### Who attaches and removes

- A tenant administrator, or an administrator of the extension (or of an extension group that
  includes it) whose grant has no channel: any kind but `report` (`403` with the problem type
  `forbidden`), about a body of the tenant's own source's build of the extension; any other body is
  `400`. With `publishers.tenant_keys` off it still writes its own source's documents.
- One of the tenant's publisher keys (any extension): `sbom` and `provenance` only, and only for a
  body of a build the tenant's keys published into the catalogue. A key removed while its attachment
  is in flight fails it (`401`), and the document is not stored; a key's attachment takes one of its
  upload slots (`publish.max_per_principal`).
- A server administrator: any kind, about any source's build (`/api/v1/catalogue/{source}/…`).
- Removing: on a tenant's routes, a tenant administrator or the extension's administrator with no
  channel scope, of the tenant's own source's documents only (the server's: `403`); a server
  administrator removes any document of the entry.
- Making a document `readers` or `administrators`: its writer's: tenant administrators for the
  tenant's own source's, server administrators for the server's (another writer's: `403`).

A channel-scoped grant neither attaches nor removes: an attachment shows in every channel.

## Managing documents

### CLI

```bash
kista admin -config kista.yaml attachment add acme httpfs sbom.cdx.json \
  -body-hash <hash> -kind sbom -media-type application/vnd.cyclonedx+json -title "SBOM 1.2.0"
kista admin -config kista.yaml attachment list acme httpfs [-body-hash <hash>]
kista admin -config kista.yaml attachment show acme httpfs <id> [-content]
kista admin -config kista.yaml attachment readers|administrators acme httpfs <id>
kista admin -config kista.yaml attachment remove acme httpfs <id>
```

`add` reads the document from a file, or from stdin with `-`. `-body-hash`, `-kind`, `-media-type`
and `-title` are required; `-supersedes <id>` makes it a new version. It prints the new document's
id. These commands act on the tenant's routes: `add` writes a document of the tenant's own source
(never a report), `list` shows what the tenant sees, with each document's `SOURCE` and `WRITTEN BY`,
and `readers`, `administrators` and `remove` change only the tenant's own source's documents. The
server's documents and a tenant's visibility rows are the API's until the CLI gains them.

### API

Management routes take a fresh token (see [API](api.md)). The document is the raw request body:

```bash
curl -X POST "https://repo.example.com/api/v1/tenants/acme/extensions/httpfs/attachments?body_hash=<hash>&kind=sbom" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/vnd.cyclonedx+json" \
  -H "Kista-Title: SBOM%201.2.0" \
  --data-binary @sbom.cdx.json
```

- Query parameters: `body_hash`, `kind`, and optionally `supersedes`, each once.
- `Content-Type` is the media type; `Content-Length` is required.
- `Kista-Title` is the title, percent-encoded UTF-8.
- The answer is `201` with `Location` and the record's ETag (`"v<version>"`).

A tenant's routes:

| Route | Who |
| --- | --- |
| `GET /api/v1/tenants/{t}/extensions/{ext}/attachments[?body_hash=&kind=&written_by=&source=&version=&head=&cursor=&limit=]` | the extension's administrators, the tenant's auditors: the documents the tenant sees. `written_by` is `source` or `server`; `source` (one of the tenant's: `tenant:<tenant>`, `upstream:<name>`) and `version` narrow the list to the documents about that source's builds of that version; `head=true` to chain heads: together, what is held about a version that waits for a decision |
| `GET …/extensions/{ext}/attachments/{id}` | the same: the record, with its ETag |
| `GET …/extensions/{ext}/attachments/{id}/content` | the same: the document, as a download |
| `POST …/extensions/{ext}/attachments?body_hash=&kind=[&supersedes=]` | administrators; the tenant's publisher keys too: a document of the tenant's own source, never a report |
| `POST …/extensions/{ext}/attachments/{id}/readers`, `/administrators` (`If-Match`) | tenant administrators, of the tenant's own source's documents |
| `DELETE …/extensions/{ext}/attachments/{id}` | tenant administrators, the extension's administrators, of the tenant's own source's documents |
| `GET /api/v1/tenants/{t}/blocks/{hash}/attachments`, `DELETE …/attachments/{id}` | tenant administrators: the documents of a blocked body of the tenant's own source (a removal: those it wrote) |
| `GET /api/v1/tenants/{t}/documents[?cursor=&limit=]` | server administrators, the tenant's administrators and auditors: the entries whose documents the tenant sees beyond its own source's (`source`, `name`, `package_type` when not the default, `set_by`, `set_at`) |

The server's routes, a server administrator's; `{source}` is `tenant:<name>` or `upstream:<id>` (an
upstream's `id`, which its answer and `kista admin upstream show` give):

| Route | What |
| --- | --- |
| `POST /api/v1/catalogue/{source}/extensions/{ext}/attachments?body_hash=&kind=[&supersedes=&type=]` | a document of the server's, any kind, about a body of the source's build of `{ext}` |
| `GET …/{ext}/attachments[?body_hash=&kind=&written_by=&version=&head=&cursor=&limit=]` | every document of the source's entry, whoever wrote it |
| `GET …/{ext}/attachments/{id}`, `GET …/{id}/content` | the record, the document |
| `POST …/{ext}/attachments/{id}/readers`, `/administrators` (`If-Match`) | the server's documents' visibility |
| `DELETE …/{ext}/attachments/{id}` | any document of the entry |
| `PUT /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=]` | the tenant sees the entry's documents: `201` (a new row) or `200`; `documents.set` in the tenant |
| `DELETE /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=]` | no longer: `204`, `404` without a row; `documents.clear` in the tenant |

A document's answer names its `source` (as the caller names sources) and `written_by`; `attached_by`
only to its writer (a tenant for its own source's documents, a server administrator for every one).

Readers read through the index, in their view of a channel:

| Route | Answer |
| --- | --- |
| `GET /api/v1/tenants/{t}/channels/{c}/extensions/{name}/attachments[?body_hash=&kind=&cursor=&limit=]` | the `readers` heads the tenant sees of the extension's bodies that the caller may see in `{c}`, each of its release's source; with a token only: the public view answers none |
| `GET …/channels/{c}/extensions/{name}/attachments/{id}` | one of those, as a download |

The index's extension and version rows (`…/extensions/{name}`, `…/versions/{v}`) carry
`attachments`: per kind, the count and the latest summary the caller may read, in a token's view
only. The paged `extensions` list does not.

Downloads are served with:

- the stored media type;
- `Content-Disposition: attachment; filename="<id>.json"` (or `.md`), never the title;
- `X-Content-Type-Options: nosniff` and `Content-Security-Policy: sandbox`;
- `Cache-Control: private, no-store`.

Every read checks the content against its recorded SHA-256 before sending anything.

### Console

The extension and release pages show a **Reports** block: kind, title, who wrote it (the server, or
the source itself), date and summary of each document the tenant sees; a release's block shows its
source's. Administrators download documents there, remove the tenant's own source's and attach one
from a release of the tenant's own source (never a report); tenant administrators also mark the
tenant's own source's documents `readers`. See [Console](console.md).

## Configuration

```yaml title="kista.yaml"
attachments:            # file-only
  max_size: 4194304     # bytes (4 MiB); 65536..16777216
  max_reads: 8          # documents held in memory at once while read and sent; 0..256
```

| Setting | Default | Range |
| --- | --- | --- |
| `attachments.max_size` | 4 MiB | bytes, 64 KiB to 16 MiB (0: the default) |
| `attachments.max_reads` | 8 | 1 to 256 (0: the default) |

The block is file-only: there are no `KISTA_ATTACHMENTS_*` variables. See
[Configuration](configuration.md).

## Events

| Kind | Subject | When |
| --- | --- | --- |
| `attachment.add`, `attachment.change`, `attachment.remove` | `ext:<name>/attachment:<id>`; `block:<body hash>/attachment:<id>` for a removal through a block | a document attached (its `source`, `written_by`; a publisher key's names the key: `key`, its id, and `fingerprint`), its visibility changed, removed. A tenant's own source's are told in the tenant and at the server; the server's at the server and in the source's tenant |
| `documents.set`, `documents.clear` | `ext:<name>` | a server administrator made an entry's documents visible to the tenant (`source`, `name`), or no longer; told in the tenant |
