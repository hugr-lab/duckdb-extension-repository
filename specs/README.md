# Specs

One lightweight spec per feature: `NNNN-slug/spec.md`, from `TEMPLATE.md`. A spec covers the
problem, the design, enforcement and security, tests, and the alternatives that were considered. It
is written and reviewed before the code. Its status becomes `implemented` when the work is done,
and it is superseded by a new spec when a decision changes.

| Spec | Title | Status |
| --- | --- | --- |
| [0001](0001-architecture/spec.md) | Architecture | accepted |
| [0002](0002-extfile-signer/spec.md) | Extension file format, file signer, DuckDB e2e harness | implemented |
| [0003](0003-store-tenants-keys/spec.md) | Store, tenants, channels, signing keys and rotation | implemented |
| [0004](0004-signer-backends/spec.md) | Signer backends: key sources for vaults and KMSs | implemented (phases 1-4) |
| [0005](0005-blob-storage/spec.md) | Blob storage for extension bodies | phases 1, 2, 3a and 3b implemented |
| [0006](0006-serve/spec.md) | Serving, tokens and grants | implemented |
| [0007](0007-api/spec.md) | The HTTP API: index and management | implemented |
| [0008](0008-publication/spec.md) | Publication and promotion | implemented; publisher credentials superseded by 0023 |
| [0009](0009-upstreams/spec.md) | Upstreams: mirror, passthrough, pull-through, private upstreams | implemented |
| [0010](0010-audit/spec.md) | Audit events, download statistics, metrics | implemented |
| [0011](0011-attachments/spec.md) | Attachments and the feed | implemented; phase 1b (the feed) superseded by 0053 |
| [0012](0012-licensing/spec.md) | Licensing and usage reports | implemented (phases 1a-1d, 2) |
| [0013](0013-deployment/spec.md) | Deployment: image, Helm chart, Azure | phase 1 implemented; phase 2 moved to 0020 |
| [0014](0014-bundles/spec.md) | Bundles for air-gapped sites | implemented (phases 1a, 1b, 2) |
| [0015](0015-console/spec.md) | Administration console, the micro-frontend contract | implemented |
| [0016](0016-storage-gc/spec.md) | Storage garbage collection, purging yanked releases | implemented |
| [0017](0017-extension-groups/spec.md) | Extension groups: grants on named sets of extensions | implemented |
| [0018](0018-blob-verify/spec.md) | Verifying stored bodies | implemented |
| [0019](0019-tenant-deletion/spec.md) | Deleting a tenant | implemented |
| [0020](0020-cloud-recipes/spec.md) | Cloud recipes: AWS and GCP in Terraform, Azure in Bicep | phases 0-3, 4a and 4b implemented; 4b's live run to come |
| [0021](0021-licence-keys/spec.md) | Licence keys in the build, and licences in bundles | implemented |
| [0022](0022-developer-kit/spec.md) | The developer kit: the extension-ci-tools fork with the SDK, the template, publishing from CI | implemented |
| [0023](0023-publisher-keys/spec.md) | Publisher keys: signed requests from any CI | implemented |
| [0024](0024-bootstrap-upstreams/spec.md) | The bootstrap's upstreams, and the chart in another namespace | implemented |
| [0025](0025-chart-umbrella/spec.md) | The chart in an umbrella: an egress NetworkPolicy and a templated config | implemented |
| [0026](0026-kubesecret-keys/spec.md) | Signing keys from a Kubernetes Secret, as an explicit opt-in | implemented; the kind run to come |
| [0027](0027-store-login-vault/spec.md) | The database password from Vault or OpenBao | phase 1 implemented; the kind run to come; phase 2 deferred |
| [0028](0028-expected-holder/spec.md) | An expected holder per tenant | superseded by 0053 |
| [0029](0029-licence-managers/spec.md) | Licence managers: a server-wide role for licences only | superseded by 0053 |
| [0030](0030-reserved-names/spec.md) | Reserved names as data, a distributor's names in a tenant, the distribution admins | superseded by 0052 |
| [0031](0031-channel-sources/spec.md) | A name's source in a channel: the selected source wins, set by the first arrival, switched by an administrator | implemented |
| [0032](0032-lazy-mirror/spec.md) | Lazy mirrors: cells fetched on first request, kept current, eager entries and fetch now | implemented |
| [0033](0033-catalogue/spec.md) | The catalogue: a tenant's builds of sources, taken by channels by rules | implemented (A1 part 3b deferred to the follow-ups) |
| [0034](0034-package-types/spec.md) | Package types: (type, name) in every key, one type per channel, the package vocabulary in the schema and the code | implemented |
| [0035](0035-licences-per-entry/spec.md) | Licences per catalogue entry: key owners removed, a warning for public licensed builds | implemented |
| [0036](0036-entry-meta/spec.md) | Entry metadata (an icon and a summary per catalogue entry) and a distributor's aggregated download statistics | implemented |
| [0037](0037-distributor-in-a-tenant/spec.md) | The distributor in a tenant: its licences and older ones refused, a narrower distribution admin (tenant reservations removed, a minimum hold), publisher ids, signed catalogue reads, `429` types | superseded by 0053 |
| [0038](0038-tenant-limits/spec.md) | Tenant limits: own catalogue bytes, channels, upstreams and publishers per tenant, set by server administrators; `catalogue-full` in an upstream run as a failed cell | implemented |
| [0039](0039-own-kista/spec.md) | An own kista mirroring a channel: `*` on a mirror of a kista (names from the remote's `-/names`), a remote's withdrawals and yanks downstream as the upstream's own liftable blocks and yanks (opt-in per upstream), online and in bundles | implemented |
| [0040](0040-audit-reads/spec.md) | An auditor reads a tenant's structure (issuers with their console clients, audiences, grants, extension groups, publishers with keys, upstreams) and follows its events (a `kind` list, a resume cursor, `pruned_through`) | implemented |
| [0041](0041-catalogue-home-decisions/spec.md) | The catalogue as the console's home and the decision queue: held versions' end in the catalogue's list, an event when a version waits under a manual rule, decisions (Skip and Dismiss) kept in kista, what a blocked body is | implemented |
| [0042](0042-channel-retention/spec.md) | Version retention in channels: the newest N versions per name and DuckDB version (a tenant default, overridden per channel), pins, a `retired` release state that a restore undoes, a retire and purge pass, retiring a DuckDB line | implemented |
| [0043](0043-channel-order/spec.md) | The channels' order: a channel's next channel (a chain), the console's pipeline (nightly, staging, prod) with Promote and the Report & licence panel | implemented |
| [0044](0044-egress-hosts/spec.md) | Egress hosts: a server-wide, file-only host allowlist for what kista fetches for tenants (exact names, wildcard subdomains, IP literals; ports stay with `egress.allow`), on with `egress.hosts_enforce`, checked by name before connecting, beside the address rules; `400 egress-host` as an audited refusal | implemented |
| [0045](0045-received-reports/spec.md) | Received reports: the `report` kind (one signed document: summary members and the issuer's HTML page, shown in an isolated frame; no verdict), the default feed offer over catalogue builds, received documents handed downstream online (the feed's `export`, the issuer's statements unchanged, `via` on the downstream's feed), vulnerabilities summaries that say what was not checked, the summary on a waiting version's row | superseded by 0053 but the `report` kind and its page |
| [0046](0046-forward-compatibility/spec.md) | Forward compatibility from v0.2.0: a wire format's own major, unknown members ignored, an unreadable item waits on its cursor and is taken again when the reader level rises, an unknown revocation state is a yank, a newer-format licence keeps the stored one, bundles ignore unknown members; the compatibility rules | implemented |
| [0047](0047-console-mount-contract/spec.md) | The console's mount contract before the freeze: a tenant's sections in the host's menu (`menu: 'host'`, told as `{ sections }` through `onSections` or `kista-sections` while the console is mounted; ids frozen in meaning, two groups, the console's labels, `current`, a badge; a server-level mount keeps its tabs for good), `onTitle` for every section, focus on the page's heading after a host's move; a report's page fails closed when the page's policy refuses kista's report stylesheet, and what a host's policy must admit; `contract` stays 1; the theme unchanged | accepted |
| [0049](0049-tenant-credentials/spec.md) | A tenant's credentials: a `client_credentials` row with `private_key_jwt`, written by a tenant's administrator (API, console), signed by the tenant's client key in a key source (made at install, registered by a server administrator; `kubesecret` opens it); named `tenant:<name>` on an upstream; public only with the server's `upstreams.tenant_credentials_public`; "check now"; the paste block's `token_url` and `client_id`; the configured credentials stay the server's | accepted; PRs 1 and 2 implemented; simplified by 0053 phase 5b-4 (credential rows at the server, one client key, `upstreams.client_key`) |
| [0050](0050-info-file/spec.md) | The info file: one ordinary upstream for every source; a signed index under the prefix (a root, a part per name with the entry's metadata and the revocations, an info next to each build with its documents); feeds, `-/names` and `-/revocations` removed; an outside issuer pushes documents through the API; metadata for community and core mirrors derived from DuckDB's sources; bundles carry the index | accepted; phase 1 implemented |
| [0051](0051-single-tenant/spec.md) | A single-tenant server and registration by host: one image; a server told nothing is single-tenant with the tenant `main`, and `https://<host>/<channel>` is an alias for its channels (both forms answered; a first segment that is a tenant's name is the long form, any other a channel of the default tenant); `serve.multi_tenant: true` for several tenants; the console without the tenant choice; `kista admin` with one grammar and `-tenant`; the API, audiences and issuer identities keep the tenant; `serve.host_repository` answers the host's `.well-known` for DuckDB v2.0.1's `CREATE EXTENSION REPOSITORY <host>`, and the statements are printed; the pin moves to v2.0.1; the serving URL layout and the default flavour join the compatibility rules | accepted |
| [0052](0052-remove-reserved-names/spec.md) | Reserved names and tenant shadows removed: no name lists (core, community, an administrator's), no community sync, no `allow_reserved`, no core names with a DuckDB version, no shadows; a channel's rule check is the only refusal; spec 0053's phase 1 | implemented |
| [0053](0053-one-catalogue/spec.md) | One catalogue: sources (the server's upstreams, and each tenant publishing as itself) into one catalogue per server, keyed by (source, name); the catalogue into a tenant's channels by rules only; licences and report visibility per tenant, carried to mirrors by the index; the distributor layer, licence managers, feeds, statements, the licence relay, per-tenant upstreams and credentials, an upstream's home channel, publication and promotion into a channel, and source holds removed; a clean store only; absorbs 0052 | accepted; phases 1 (0052), 2, 3, 4a-4d and 5a implemented; phase 5b in progress: 5b-1 to 5b-5 implemented |
