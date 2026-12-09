-- +min_reader 69
-- +foreign_keys_off
-- spec 0053 phase 5a-4: the sources and the catalogue lifted. A source is a row of its own (sources:
-- its id the tenant's or the upstream's, its kind, its name; removed_at once the upstream is removed
-- or the tenant's deletion started; tenant_id the tenant whose source it is, until 5b), an upstream's
-- name unique among the tenant's live upstreams until 5b, a tenant's among live tenants. The catalogue (builds, build_license_keys,
-- entry_meta) is the server's: no tenant_id, a build's identity and slot within its source; a
-- release keeps its channel's tenant and points at its build by id alone, its source without a
-- default. The precheck (Go, liftClean) refuses a store holding an upstream, a build or a row naming
-- a source ("start from a fresh store"), so the catalogue's tables are made again empty; every
-- tenant gets its source row, removed for one deleting or deleted. An older replica reads builds by
-- tenant, so it no longer runs here.
CREATE TABLE sources (
	id         TEXT NOT NULL,
	kind       TEXT NOT NULL CHECK (kind IN ('upstream', 'tenant')),
	name       TEXT NOT NULL,
	removed_at TEXT NULL,
	tenant_id  TEXT NULL,
	PRIMARY KEY (kind, id)
)
-- +statement
CREATE UNIQUE INDEX ux_sources_upstream ON sources (tenant_id, name) WHERE kind = 'upstream' AND removed_at IS NULL
-- +statement
CREATE UNIQUE INDEX ux_sources_tenant ON sources (name) WHERE kind = 'tenant' AND removed_at IS NULL
-- +statement
CREATE INDEX ix_sources_tenant ON sources (tenant_id)
-- +statement
INSERT INTO sources (id, kind, name, removed_at, tenant_id)
SELECT id, 'tenant', name, COALESCE(deleting_at, deleted_at), id FROM tenants
-- +statement
DROP TABLE release_signatures
-- +statement
DROP TABLE releases
-- +statement
DROP TABLE build_license_keys
-- +statement
DROP TABLE builds
-- +statement
DROP TABLE entry_meta
-- +statement
CREATE TABLE builds (
	id               TEXT PRIMARY KEY,
	package_type     TEXT NOT NULL DEFAULT 'duckdb_extension',
	source           TEXT NOT NULL,
	name             TEXT NOT NULL,
	package_version  TEXT NOT NULL,
	platform         TEXT NOT NULL,
	abi              TEXT NOT NULL CHECK (abi IN ('cpp', 'c_struct', 'c_struct_unstable')),
	duckdb_version   TEXT,
	c_api_major      INTEGER,
	c_api_minor      INTEGER,
	c_api_patch      INTEGER,
	body_hash        TEXT NOT NULL,
	body_len         INTEGER NULL,
	origin           TEXT NOT NULL CHECK (origin IN ('admin', 'publication', 'upstream')),
	origin_signature BLOB,
	created_at       TEXT NOT NULL,
	created_by       TEXT NOT NULL,
	checked          INTEGER NOT NULL DEFAULT 0,
	used_at          TEXT,
	visibility       TEXT NOT NULL DEFAULT 'private',
	provenance       TEXT,
	landed           INTEGER NOT NULL DEFAULT 0,
	slot             TEXT NOT NULL,
	publisher_key_id TEXT,
	revoked_at       TEXT,
	withdrawn_at     TEXT NULL,
	withdrawn_reason TEXT NULL,
	CONSTRAINT ux_builds_source UNIQUE (package_type, source, name, body_hash)
)
-- +statement
CREATE UNIQUE INDEX ux_builds_slot ON builds (package_type, source, name, package_version, platform, slot)
-- +statement
CREATE INDEX ix_builds_body ON builds (body_hash, body_len, source, landed, withdrawn_at)
-- +statement
CREATE INDEX ix_builds_source_created ON builds (source, package_type, created_at)
-- +statement
CREATE INDEX ix_builds_source_name ON builds (source, package_type, name, created_at)
-- +statement
CREATE INDEX ix_builds_used ON builds (used_at)
-- +statement
CREATE TABLE build_license_keys (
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
CREATE TABLE entry_meta (
	package_type TEXT NOT NULL,
	source       TEXT NOT NULL,
	name         TEXT NOT NULL,
	summary      TEXT NULL,
	icon_sha256  TEXT NULL,
	icon_width   INTEGER NULL,
	icon_height  INTEGER NULL,
	icon_bytes   INTEGER NULL,
	set_by       TEXT NOT NULL,
	set_at       TEXT NOT NULL,
	signed_at    TEXT NULL,
	signed_body  TEXT NULL,
	docs         TEXT NULL,
	homepage     TEXT NULL,
	repository   TEXT NULL,
	license      TEXT NULL,
	PRIMARY KEY (package_type, source, name)
)
-- +statement
CREATE INDEX ix_entry_meta_icon ON entry_meta (icon_sha256)
-- +statement
CREATE INDEX ix_entry_meta_source ON entry_meta (source)
-- +statement
CREATE TABLE releases (
	id               TEXT PRIMARY KEY,
	tenant_id        TEXT NOT NULL,
	channel_id       TEXT NOT NULL,
	build_id         TEXT NOT NULL REFERENCES builds (id) ON DELETE NO ACTION,
	source           TEXT NOT NULL,
	name             TEXT NOT NULL,
	package_version  TEXT NOT NULL,
	platform         TEXT NOT NULL,
	slot             TEXT NOT NULL,
	state            TEXT NOT NULL CHECK (state IN ('active', 'deprecated', 'yanked', 'retired')),
	visibility       TEXT NOT NULL CHECK (visibility IN ('public', 'private')),
	seq              INTEGER,
	created_at       TEXT NOT NULL,
	created_by       TEXT NOT NULL,
	state_changed_at TEXT NOT NULL,
	state_changed_by TEXT NOT NULL,
	version          INTEGER NOT NULL,
	origin           TEXT NOT NULL DEFAULT 'admin',
	provenance       TEXT,
	origin_signature BLOB,
	retired_from     TEXT NULL,
	retired_at       TEXT NULL,
	FOREIGN KEY (channel_id, tenant_id) REFERENCES channels (id, tenant_id) ON DELETE NO ACTION,
	CONSTRAINT ux_releases_slot UNIQUE (channel_id, source, name, package_version, platform, slot),
	UNIQUE (id, channel_id)
)
-- +statement
CREATE INDEX ix_releases_build ON releases (build_id)
-- +statement
CREATE INDEX ix_releases_resolve ON releases (channel_id, name, platform, state, seq)
-- +statement
CREATE UNIQUE INDEX ux_releases_seq ON releases (channel_id, seq) WHERE seq IS NOT NULL
-- +statement
CREATE TABLE release_signatures (
	release_id TEXT NOT NULL,
	channel_id TEXT NOT NULL,
	key_id     TEXT NOT NULL,
	signature  BLOB NOT NULL CHECK (length(signature) = 256),
	created_at TEXT NOT NULL,
	PRIMARY KEY (release_id, key_id),
	FOREIGN KEY (release_id, channel_id) REFERENCES releases (id, channel_id) ON DELETE NO ACTION,
	FOREIGN KEY (key_id, channel_id) REFERENCES channel_keys (id, channel_id) ON DELETE NO ACTION
)
-- +statement
CREATE INDEX ix_release_signatures_key ON release_signatures (key_id)
