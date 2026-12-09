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
	id         varchar(36) NOT NULL,
	kind       varchar(16) NOT NULL CONSTRAINT ck_sources_kind CHECK (kind IN ('upstream', 'tenant')),
	name       varchar(64) NOT NULL,
	removed_at timestamptz NULL,
	tenant_id  varchar(36) NULL,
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
	id               varchar(36) PRIMARY KEY,
	package_type     varchar(32) NOT NULL DEFAULT 'duckdb_extension',
	source           varchar(64) NOT NULL,
	name             varchar(64) NOT NULL,
	package_version  varchar(64) NOT NULL,
	platform         varchar(64) NOT NULL,
	abi              varchar(24) NOT NULL CHECK (abi IN ('cpp', 'c_struct', 'c_struct_unstable')),
	duckdb_version   varchar(64),
	c_api_major      integer,
	c_api_minor      integer,
	c_api_patch      integer,
	body_hash        varchar(64) NOT NULL,
	body_len         bigint NULL,
	origin           varchar(16) NOT NULL CHECK (origin IN ('admin', 'publication', 'upstream')),
	origin_signature bytea,
	created_at       timestamptz NOT NULL,
	created_by       varchar(400) NOT NULL,
	checked          boolean NOT NULL DEFAULT false,
	used_at          timestamptz,
	visibility       varchar(16) NOT NULL DEFAULT 'private',
	provenance       varchar(4000),
	landed           boolean NOT NULL DEFAULT false,
	slot             varchar(72) NOT NULL,
	publisher_key_id varchar(36),
	revoked_at       timestamptz,
	withdrawn_at     timestamptz NULL,
	withdrawn_reason varchar(400) NULL,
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
	build_id    varchar(36) NOT NULL REFERENCES builds (id) ON DELETE CASCADE,
	kid         varchar(71) NOT NULL,
	pem         text NOT NULL,
	source_kind varchar(16) NOT NULL CONSTRAINT ck_build_license_keys_source_kind CHECK (source_kind IN ('tenant', 'upstream')),
	source_id   varchar(36) NOT NULL,
	recorded_at timestamptz NOT NULL,
	PRIMARY KEY (build_id, kid, source_kind, source_id)
)
-- +statement
CREATE INDEX ix_build_license_keys_source ON build_license_keys (source_kind, source_id)
-- +statement
CREATE TABLE entry_meta (
	package_type varchar(32) NOT NULL,
	source       varchar(64) NOT NULL,
	name         varchar(64) NOT NULL,
	summary      varchar(1000) NULL,
	icon_sha256  varchar(64) NULL,
	icon_width   integer NULL,
	icon_height  integer NULL,
	icon_bytes   integer NULL,
	set_by       varchar(400) NOT NULL,
	set_at       timestamptz NOT NULL,
	signed_at    timestamptz NULL,
	signed_body  varchar(64) NULL,
	docs         varchar(2000) NULL,
	homepage     varchar(2000) NULL,
	repository   varchar(2000) NULL,
	license      varchar(1000) NULL,
	PRIMARY KEY (package_type, source, name)
)
-- +statement
CREATE INDEX ix_entry_meta_icon ON entry_meta (icon_sha256)
-- +statement
CREATE INDEX ix_entry_meta_source ON entry_meta (source)
-- +statement
CREATE TABLE releases (
	id               varchar(36) PRIMARY KEY,
	tenant_id        varchar(36) NOT NULL,
	channel_id       varchar(36) NOT NULL,
	build_id         varchar(36) NOT NULL REFERENCES builds (id) ON DELETE NO ACTION,
	source           varchar(64) NOT NULL,
	name             varchar(64) NOT NULL,
	package_version  varchar(64) NOT NULL,
	platform         varchar(64) NOT NULL,
	slot             varchar(72) NOT NULL,
	state            varchar(16) NOT NULL CHECK (state IN ('active', 'deprecated', 'yanked', 'retired')),
	visibility       varchar(16) NOT NULL CHECK (visibility IN ('public', 'private')),
	seq              bigint,
	created_at       timestamptz NOT NULL,
	created_by       varchar(400) NOT NULL,
	state_changed_at timestamptz NOT NULL,
	state_changed_by varchar(400) NOT NULL,
	version          bigint NOT NULL,
	origin           varchar(16) NOT NULL DEFAULT 'admin',
	provenance       varchar(4000),
	origin_signature bytea,
	retired_from     varchar(16) NULL,
	retired_at       timestamptz NULL,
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
	release_id varchar(36) NOT NULL,
	channel_id varchar(36) NOT NULL,
	key_id     varchar(36) NOT NULL,
	signature  bytea NOT NULL CHECK (octet_length(signature) = 256),
	created_at timestamptz NOT NULL,
	PRIMARY KEY (release_id, key_id),
	FOREIGN KEY (release_id, channel_id) REFERENCES releases (id, channel_id) ON DELETE NO ACTION,
	FOREIGN KEY (key_id, channel_id) REFERENCES channel_keys (id, channel_id) ON DELETE NO ACTION
)
-- +statement
CREATE INDEX ix_release_signatures_key ON release_signatures (key_id)
