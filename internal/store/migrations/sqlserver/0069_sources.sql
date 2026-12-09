-- +min_reader 69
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
	id         nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	kind       nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_sources_kind CHECK (kind IN ('upstream', 'tenant')),
	name       nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	removed_at datetime2(6) NULL,
	tenant_id  nvarchar(36) COLLATE Latin1_General_100_BIN2 NULL,
	CONSTRAINT pk_sources PRIMARY KEY (kind, id)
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
	id               nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	package_type     nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT df_builds_package_type DEFAULT 'duckdb_extension',
	source           nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	name             nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	package_version  nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	platform         nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	abi              nvarchar(24) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_builds_abi CHECK (abi IN ('cpp', 'c_struct', 'c_struct_unstable')),
	duckdb_version   nvarchar(64) COLLATE Latin1_General_100_BIN2,
	c_api_major      int,
	c_api_minor      int,
	c_api_patch      int,
	body_hash        nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	body_len         bigint NULL,
	origin           nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_builds_origin CHECK (origin IN ('admin', 'publication', 'upstream')),
	origin_signature varbinary(256),
	created_at       datetime2(6) NOT NULL,
	created_by       nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	checked          bit NOT NULL CONSTRAINT df_builds_checked DEFAULT 0,
	used_at          datetime2(6) NULL,
	visibility       nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT df_builds_visibility DEFAULT 'private',
	provenance       nvarchar(4000) NULL,
	landed           bit NOT NULL CONSTRAINT df_builds_landed DEFAULT 0,
	slot             nvarchar(72) COLLATE Latin1_General_100_BIN2 NOT NULL,
	publisher_key_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NULL,
	revoked_at       datetime2(6) NULL,
	withdrawn_at     datetime2(6) NULL,
	withdrawn_reason nvarchar(400) NULL,
	CONSTRAINT ux_builds_source UNIQUE (package_type, source, name, body_hash)
)
-- +statement
CREATE UNIQUE INDEX ux_builds_slot ON builds (package_type, source, name, package_version, platform, slot)
-- +statement
CREATE INDEX ix_builds_body ON builds (body_hash) INCLUDE (body_len, source, landed, withdrawn_at, id)
-- +statement
CREATE INDEX ix_builds_source_created ON builds (source, package_type, created_at)
-- +statement
CREATE INDEX ix_builds_source_name ON builds (source, package_type, name, created_at)
-- +statement
CREATE INDEX ix_builds_used ON builds (used_at)
-- +statement
CREATE TABLE build_license_keys (
	build_id    nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES builds (id) ON DELETE CASCADE,
	kid         nvarchar(71) COLLATE Latin1_General_100_BIN2 NOT NULL,
	pem         nvarchar(max) NOT NULL,
	source_kind nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_build_license_keys_source_kind CHECK (source_kind IN ('tenant', 'upstream')),
	source_id   nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	recorded_at datetime2(6) NOT NULL,
	PRIMARY KEY (build_id, kid, source_kind, source_id)
)
-- +statement
CREATE INDEX ix_build_license_keys_source ON build_license_keys (source_kind, source_id)
-- +statement
CREATE TABLE entry_meta (
	package_type nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	source       nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	name         nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	summary      nvarchar(2000) NULL,
	icon_sha256  nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL,
	icon_width   int NULL,
	icon_height  int NULL,
	icon_bytes   int NULL,
	set_by       nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	set_at       datetime2(6) NOT NULL,
	signed_at    datetime2(6) NULL,
	signed_body  nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL,
	docs         nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL,
	homepage     nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL,
	repository   nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL,
	license      nvarchar(2000) NULL,
	PRIMARY KEY (package_type, source, name)
)
-- +statement
CREATE INDEX ix_entry_meta_icon ON entry_meta (icon_sha256)
-- +statement
CREATE INDEX ix_entry_meta_source ON entry_meta (source)
-- +statement
CREATE TABLE releases (
	id               nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	tenant_id        nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	channel_id       nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	build_id         nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES builds (id) ON DELETE NO ACTION,
	source           nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	name             nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	package_version  nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	platform         nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	slot             nvarchar(72) COLLATE Latin1_General_100_BIN2 NOT NULL,
	state            nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_releases_state CHECK (state IN ('active', 'deprecated', 'yanked', 'retired')),
	visibility       nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_releases_visibility CHECK (visibility IN ('public', 'private')),
	seq              bigint,
	created_at       datetime2(6) NOT NULL,
	created_by       nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	state_changed_at datetime2(6) NOT NULL,
	state_changed_by nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	version          bigint NOT NULL,
	origin           nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT df_releases_origin DEFAULT 'admin',
	provenance       nvarchar(4000) NULL,
	origin_signature varbinary(256) NULL,
	retired_from     nvarchar(16) COLLATE Latin1_General_100_BIN2 NULL,
	retired_at       datetime2(6) NULL,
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
	release_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	channel_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	key_id     nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL,
	signature  varbinary(256) NOT NULL CHECK (datalength(signature) = 256),
	created_at datetime2(6) NOT NULL,
	PRIMARY KEY (release_id, key_id),
	FOREIGN KEY (release_id, channel_id) REFERENCES releases (id, channel_id) ON DELETE NO ACTION,
	FOREIGN KEY (key_id, channel_id) REFERENCES channel_keys (id, channel_id) ON DELETE NO ACTION
)
-- +statement
CREATE INDEX ix_release_signatures_key ON release_signatures (key_id)
