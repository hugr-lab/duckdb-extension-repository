---
title: Compatibility
---

# Compatibility

An installed kista is chained to a peer that will be newer than it: its organisation's tenant in a
hosted kista, a gateway, another kista it mirrors. This page says what a kista does with what it
does not know yet, and what a later release may change. The rules are in force from `v0.2.0`. They
hang on each format's own major, not on kista's release number. The design is in
[spec 0046](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0046-forward-compatibility/spec.md).

For the database schema between releases, see [Upgrading](administration/upgrading.md).

## The five rules

1. **A wire format has a major.** `api` on the dash routes (`-/names`, `-/revocations`), `format`
   in a bundle's plan and manifest, `v` in a licence and in each of the index's files, a document's
   media type, a report's `envelope`.
   Major 1 stays readable. It is retired only by the format's major 2, which is a new route or a
   new marker value, never a changed meaning under the old one.
2. **Within a major, unknown members are ignored.** A producer adds a member only when a reader
   that ignores it grants, serves and shows no more than a reader that understands it. A member
   that narrows, replaces or conditions a known one is a new major. A producer writes the lowest
   major that carries what it says.
3. **A higher major, or an unknown value of a known member, makes that one item wait.** It is not
   applied, not guessed at and not dropped; the rest goes on. Where the surface has a floor (below),
   the item falls to the floor instead.
4. **Verify first.** A signature is checked over the exact bytes before anything is read for
   meaning. A few members are frozen: the same name, type and meaning in every major, so a reader
   can file an item it cannot read.
5. **An unreadable item is not an absent one.** Where absence means "remove", an item the reader
   cannot read removes nothing it may name. A remote's removals (its withdrawals, take-backs,
   yanks and blocks) are never applied here, read or not
   ([a remote's revocations](upstreams.md#revocations-from-a-kista)).

Nothing unknown is ever applied or shown. What waits leaves a count and a reason word from a closed
list, to administrators.

## What a kista does, by surface

| It receives | What it does |
| --- | --- |
| `-/names` answering an `api` above 1 | the upstream's run fails with its reason; nothing is read or forgotten. Giving the upstream `*` is refused with the same reason. A remote's `-/revocations` is never read (spec 0053 phase 5b-1: [a remote's revocations](upstreams.md#revocations-from-a-kista) are never applied) |
| A [licence](licensing.md) of a higher `v` | refused (`v`). In the relay, the licence stored for its name stays until its own expiry and grace; a name left out is still removed |
| An SDK usage report with a `status` it does not know | counted under `other` |
| A [bundle](upstreams.md#bundle-mode)'s plan or manifest with a member it does not know | reads it as before; the member is ignored |
| A bundle's entries that its manifest does not name | read through, counted toward the cap on entries read through; nothing of them is taken |
| A plan or a manifest of a higher `format` | refused whole, saying that the kista reading it is the one to upgrade ("this kista is older than the bundle's writer"): the manifest binds every file |
| A bundle's source of a package type it does not know | left out with a problem, at an import and (a plan's) at an export; nothing of it is read, its entries are read through without counting toward the cap on entries read through (the bundle's whole size is bounded by `bundles.max_size`, for an upload and for what `bundle import` reads), and the rest is taken |
| A bundle's cell with an outcome it does not know | that cell's problem; what the cell holds stays. Of the cell only its file's name is read, to read that entry through |
| A bundle's licence of a higher `v`, at `kista bundle sign` | skipped by itself, named in a line; the bundle is signed |
| A `report` of an `envelope` version above 1, attached | stored and shown as `v1` is: the kind's read members are frozen for every version, and nothing else of the document is read ([The report format](attachments.md#the-report-format)) |

`.well-known`, the licence relay's answers, extension files, a bundle's tar and a licence's payload
members were tolerant before and need nothing.

### The member-name rule

In a plan, a manifest and the index's files, every member name at every depth is
`[a-z0-9_]{1,64}`, and none is twice in its object. This is what makes ignoring unknown members
safe: a JSON reader that matches names without regard to case, or keeps the last of two, would
otherwise read `Kind` beside `kind` differently from another reader. A plan or a manifest that
breaks the rule is refused.

### The frozen members of the index

A repository's index (a [static repository's](static-repository.md), and the one
[a kista serves](index-files.md)) is three formats, each with its own major `v`: the
signed **root** (`-/index.info.json`), a name's **part** (`-/index/<name>.info.json`) and a build's
**info** (`<name>.info.json` beside the build). These keep their name, type and meaning in every
major:

| File | Frozen |
| --- | --- |
| The root's wrapper | `payload`, `key`, `signature`: the payload's exact bytes in base64, the signing key's fingerprint, and the signature (RSA PKCS#1 v1.5 over SHA-256 of `kista-index-v1`, a zero byte and the payload) |
| The root's payload | `v`; `names`, each with `name` and `sha256` (of the part's bytes); RFC 8785's canonical form with integers only |
| A part | `v`, `name`, `revoked`; in a `revoked` row `version`, `platform`, `body_hash`, `state` |
| An info | `v`, `name`, `version`, `platform`, `body_hash` |

In every major, the member-name rule above holds for the three files at every depth, also inside
members a reader does not know, and a writer writes no `null`: a list that is required is `[]`,
anything else without a value is left out. A reader refuses a whole file only for its size (4 MiB),
its signature or its hash, a payload that is not its own canonical form, or a frozen member that is
missing, of the wrong type or another file's; everything else degrades item by item, so a `revoked`
row is never lost to an unrelated defect in the same file. A `revoked` row in a state a reader does
not know is a yank. The root's `v` is not expected to rise while a `v0.2.x` reader runs: the format
grows by members.

### The files of `kista repo index`

The command's two input files are an interface too: a later release reads every file this one
reads, with the same meaning.

| File | Format |
| --- | --- |
| `-meta` | a YAML mapping with the one key `extensions`: a mapping by extension name of `summary`, `docs`, `homepage`, `repository`, `license`, `icon` (a path), each optional text |
| `-revoked` | a YAML mapping with the one key `revoked`: a list of rows of `name`, `version`, `platform`, `body_hash`, `state` (`withdrawn`, `blocked`, `yanked`), each required text, and an optional `reason` |

A later release may add a top-level key beside `extensions` or `revoked`, and a member to an entry
or a row. It never renames or removes one, and never changes what a value means. The files are read
strictly, and stay so: an unknown key, a key twice, an entry, a row or a value that is null (a key
or a `-` without a value, or `~`), an anchor, an alias, a merge key, an explicit tag, and a value
YAML reads as anything but text (an unquoted `1.10`) refuse the run. What is empty but not null is
accepted and says nothing: `summary: ""`, an entry `{}`, `extensions: {}`, `revoked: []`, and a file
with no document at all. So a file written for a later release is refused by this one, not
half read: the command runs where its operator chose the release.

## What a later release may change

| Interface | A later release may | Never, within the major |
| --- | --- | --- |
| Wire and signed formats, bundles | add a member by rule 2; add a route; add a value where the reader waits or has a floor | change a frozen member, the canonical form or what is signed; narrow by an added member; drop major 1 |
| Admin API, CLI (`-json`, exit codes), events | add | remove, rename, change a meaning |
| Config file | add a key whose default keeps behaviour | rename or remove a key; accept an unknown one |
| Database schema | add migrations; raise `min_reader`, named in the [upgrade notes](administration/upgrading.md) | edit an applied migration |
| Console mount contract | add optional options and exports | change `contract` |
| Serving URL layout: `<host>/<tenant>/<channel>/…` on every server. On a single-tenant server a first segment that is a tenant's name is the long form, and any other first segment is a channel of the default tenant | add a route under a prefix, in both forms at once; add a top-level route under `/-/` or at a reserved word; admit more tenants on a single-tenant server; lift a reservation | change what an answered path means; give a short prefix to another tenant; stop answering the long form; reserve a name that was valid |
| The flavour ([spec 0051](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0051-single-tenant/spec.md)) | give `multi_tenant: true` with `default_tenant` a meaning | change the default: a configuration that says nothing is single-tenant, and its tenant is `main` |

- **A client of the API ignores unknown response members.** The server refuses unknown request
  members on its management routes, so a newer client fails loudly instead of dropping what was
  asked.
- **The config file stays strict.** A misspelt security key must not start a server without it.
  There is no version field: there is nothing to switch on.
- **The reserved first segments** are `api`, `ui`, `healthz`, `readyz` (routes), `admin`,
  `metrics`, `static` (reserved, unused), and, for a tenant or a channel made from `v0.2.0` on,
  `livez`, `v2`, `auth`, `oauth`, `login` and `assets`. `-` and `.well-known` are no names. A later
  top-level route is at a reserved word, under `/-/…` or under `/.well-known/`, never at a name a
  channel or a tenant may have.
- **Rule 2 is a promise, not a check.** A producer that narrowed by an added member in major 1
  would be over-applied by an older reader, and no reader can detect it.
- Each row is held by a test: the wire fixtures (`testdata/wire/1/`: what `v0.2.0`'s own producers
  wrote on the dash routes, the index and a bundle, which every later release reads and must still
  write every member of, but for a plan's and a manifest's `feeds`, removed by spec 0053), the strict config loader,
  `min_reader`, the console's `contract` constant, the route table run through both forms of a
  prefix, and the flavour's default (`internal/config`'s `TestServeFlavour`).

The trial tags `v0.1.0` to `v0.1.4` are outside these rules.
