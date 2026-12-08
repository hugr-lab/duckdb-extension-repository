-- +min_reader 68
-- +foreign_keys_off
-- spec 0053 phase 5a-3: the publishers become the tenant's keys. A publisher goes (publishers dropped): a
-- tenant publishes as itself, its source tenant:<id>, signing with its keys (publisher_keys, made
-- again without publisher_id; a fingerprint unique in the tenant). A grant names an issuer's
-- principal only: the kind publisher and publisher_id go from grants and package_group_grants,
-- issuer_id becomes required (issuer and group grants kept). The tenant's source is licensable
-- (build_license_keys.source_kind tenant or upstream, made again empty) and immutable per version
-- as every source is (ux_builds_slot covers it: a second body of a version is refused). The
-- precheck (Go, liftClean) refuses a store holding an upstream, a publisher, a build or a row naming
-- a source ("start from a fresh store"). An older replica reads publishers and their grants, so it
-- no longer runs here.
DROP TABLE publisher_keys
-- +statement
CREATE TABLE publisher_keys (
	id           TEXT PRIMARY KEY,
	tenant_id    TEXT NOT NULL REFERENCES tenants (id),
	type         TEXT NOT NULL,
	public_key   TEXT NOT NULL,
	fingerprint  TEXT NOT NULL,
	title        TEXT NOT NULL,
	expires_at   TEXT,
	created_at   TEXT NOT NULL,
	created_by   TEXT NOT NULL,
	last_used_at TEXT,
	UNIQUE (tenant_id, fingerprint)
)
-- +statement
CREATE TABLE grants_new (
	id           TEXT PRIMARY KEY,
	tenant_id    TEXT NOT NULL,
	issuer_id    TEXT NOT NULL,
	kind         TEXT NOT NULL CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer')),
	value        TEXT NOT NULL,
	channel_id   TEXT,
	package_type TEXT NOT NULL,
	package      TEXT,
	verbs        TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	created_by   TEXT NOT NULL,
	CONSTRAINT ck_grants_package_type CHECK (package IS NULL OR package_type <> '*'),
	FOREIGN KEY (issuer_id, tenant_id) REFERENCES issuers (id, tenant_id) ON DELETE NO ACTION,
	FOREIGN KEY (channel_id, tenant_id) REFERENCES channels (id, tenant_id) ON DELETE NO ACTION
)
-- +statement
INSERT INTO grants_new (id, tenant_id, issuer_id, kind, value, channel_id, package_type, package, verbs, created_at, created_by)
SELECT id, tenant_id, issuer_id, kind, value, channel_id, package_type, package, verbs, created_at, created_by FROM grants
WHERE publisher_id IS NULL
-- +statement
DROP TABLE grants
-- +statement
ALTER TABLE grants_new RENAME TO grants
-- +statement
CREATE INDEX ix_grants_tenant ON grants (tenant_id)
-- +statement
CREATE INDEX ix_grants_issuer ON grants (issuer_id)
-- +statement
CREATE TABLE package_group_grants_new (
	id         TEXT PRIMARY KEY,
	tenant_id  TEXT NOT NULL,
	group_id   TEXT NOT NULL,
	issuer_id  TEXT NOT NULL,
	kind       TEXT NOT NULL,
	value      TEXT NOT NULL,
	channel_id TEXT,
	verbs      TEXT NOT NULL,
	created_at TEXT NOT NULL,
	created_by TEXT NOT NULL,
	CONSTRAINT ck_package_group_grants_kind CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer')),
	CONSTRAINT fk_package_group_grants_group FOREIGN KEY (group_id, tenant_id) REFERENCES package_groups (id, tenant_id) ON DELETE NO ACTION,
	CONSTRAINT fk_package_group_grants_issuer FOREIGN KEY (issuer_id, tenant_id) REFERENCES issuers (id, tenant_id) ON DELETE CASCADE,
	CONSTRAINT fk_package_group_grants_channel FOREIGN KEY (channel_id, tenant_id) REFERENCES channels (id, tenant_id) ON DELETE NO ACTION
)
-- +statement
INSERT INTO package_group_grants_new (id, tenant_id, group_id, issuer_id, kind, value, channel_id, verbs, created_at, created_by)
SELECT id, tenant_id, group_id, issuer_id, kind, value, channel_id, verbs, created_at, created_by FROM package_group_grants
WHERE publisher_id IS NULL
-- +statement
DROP TABLE package_group_grants
-- +statement
ALTER TABLE package_group_grants_new RENAME TO package_group_grants
-- +statement
CREATE INDEX ix_package_group_grants_tenant ON package_group_grants (tenant_id)
-- +statement
CREATE INDEX ix_package_group_grants_group ON package_group_grants (group_id)
-- +statement
CREATE INDEX ix_package_group_grants_issuer ON package_group_grants (issuer_id)
-- +statement
DROP TABLE publishers
-- +statement
DROP TABLE build_license_keys
-- +statement
CREATE TABLE build_license_keys (
	tenant_id   TEXT NOT NULL REFERENCES tenants (id),
	build_id    TEXT NOT NULL REFERENCES builds (id) ON DELETE CASCADE,
	kid         TEXT NOT NULL,
	pem         TEXT NOT NULL,
	source_kind TEXT NOT NULL CHECK (source_kind IN ('tenant', 'upstream')),
	source_id   TEXT NOT NULL,
	recorded_at TEXT NOT NULL,
	PRIMARY KEY (build_id, kid, source_kind, source_id)
)
-- +statement
CREATE INDEX ix_build_license_keys_source ON build_license_keys (source_kind, source_id)
-- +statement
CREATE INDEX ix_build_license_keys_tenant ON build_license_keys (tenant_id)
-- +statement
DROP INDEX ux_builds_slot
-- +statement
CREATE UNIQUE INDEX ux_builds_slot ON builds (tenant_id, package_type, source, name, package_version, platform, slot) WHERE legacy_duplicate = 0
