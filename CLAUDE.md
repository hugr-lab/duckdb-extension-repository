# duckdb-extension-repository — Development Guidelines

The product is **kista** (open server, binary `kista`, env `KISTA_*`); **Enterest** is our hosted
service on top of it (closed, separate repository, `enterest.hugr-lab.com`).

A trusted repository for DuckDB extensions (Apache-2.0, Go). It serves what DuckDB 2.0's trusted
extension repositories expect - `CREATE EXTENSION REPOSITORY <name> WITH PREFIX 'https://…'`,
`INSTALL x FROM <name>` - and is the one place the hugr platform's nodes and people install from:

- **mirror** the official core / community binaries, verify DuckDB's signature at intake, and
  **re-sign with the channel's key** (the signature means "checked and allowed"); the one exception
  is a passthrough channel, which serves core byte-identical so DuckDB can autoload it;
- **publish** our own builds (duckdb-acl, acl-otel, tresor, hugr_node) into signed channels;
- **public and private extensions**: a public one is served to anyone, a private one only with a
  Bearer token (tresor-issued); `/.well-known/duckdb-extension-repo.json` (the signature keys) is
  always public.

Start with **specs/0001-architecture/spec.md**: the model, the URL layout, the open-core boundary,
and the DuckDB behaviour the design relies on (with source locations on the duckdb pin).

## Related repositories

- `hugr-lab/duckdb-acl` - the node's access-control extension; its spec 093 (cluster profile) names
  extensions by version and repository and installs them `FROM <repo>`. It is a consumer of kista,
  not a dependency: kista has its own DuckDB pin (`e2e/DUCKDB_PIN`, the v2.0.1 release `8d78114`).
- `hugr-lab/hugr-node` (next) - the node agent, installs only from here.
- `hugr-lab/tresor` - tokens for private extensions (an http secret with SCOPE on our prefix).

## Working process

- One lightweight spec per feature under `specs/NNNN-slug/spec.md` (`specs/TEMPLATE.md`): problem,
  design, security, tests, alternatives. Written and reviewed before code; status `implemented` when
  done. One branch per spec; a large spec may be delivered in phases (`NNNN-slug-phase`), each a PR
  with its own reviews, the spec saying which phase is implemented.
- Every feature lands with tests. Three adversarial review passes before a PR.
- Self-review the diff before every commit, and again after opening a PR (fix in a follow-up
  commit).
- The docs site is `website/` (Docusaurus, published to GitHub Pages from main by
  `.github/workflows/pages.yml`): a change in behaviour updates its page in the same PR.
- `design/` is local scratch (gitignored); specs and code are the record.
- `make test` and `make lint` for Go; `make e2e-build` (DuckDB at `e2e/DUCKDB_PIN`, minutes with
  ccache) then `make e2e` for the DuckDB end-to-end cases. All targets run with `GOWORK=off`.
- Everything in the repository and on GitHub is in English: code, comments, specs, commit
  messages, issues, PRs and reviews.
- Personal, untracked instructions go in `CLAUDE.local.md` (gitignored).
- Contributions: the DCO check (`.github/workflows/dco.yml`, `CONTRIBUTING.md`) fails an outside PR whose commits
  lack `Signed-off-by`; the maintainer's and bots' PRs are exempt.
