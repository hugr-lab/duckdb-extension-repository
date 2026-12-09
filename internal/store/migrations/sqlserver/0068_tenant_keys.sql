-- +min_reader 68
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
	id           nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	tenant_id    nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	type         nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	public_key   nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	fingerprint  nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	title        nvarchar(100) NOT NULL,
	expires_at   datetime2(6) NULL,
	created_at   datetime2(6) NOT NULL,
	created_by   nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	last_used_at datetime2(6) NULL,
	CONSTRAINT uq_publisher_keys_fingerprint UNIQUE (tenant_id, fingerprint)
)
-- +statement
DELETE FROM grants WHERE publisher_id IS NOT NULL
-- +statement
ALTER TABLE grants DROP CONSTRAINT ck_grants_principal
-- +statement
ALTER TABLE grants DROP CONSTRAINT fk_grants_publisher
-- +statement
DROP INDEX ix_grants_publisher ON grants
-- +statement
ALTER TABLE grants DROP COLUMN publisher_id
-- +statement
ALTER TABLE grants DROP CONSTRAINT ck_grants_kind
-- +statement
ALTER TABLE grants ADD CONSTRAINT ck_grants_kind CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer'))
-- +statement
-- issuer_id becomes required: its index and foreign key are made again around the change
ALTER TABLE grants DROP CONSTRAINT fk_grants_issuer
-- +statement
DROP INDEX ix_grants_issuer ON grants
-- +statement
ALTER TABLE grants ALTER COLUMN issuer_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL
-- +statement
CREATE INDEX ix_grants_issuer ON grants (issuer_id)
-- +statement
ALTER TABLE grants ADD CONSTRAINT fk_grants_issuer FOREIGN KEY (issuer_id, tenant_id) REFERENCES issuers (id, tenant_id) ON DELETE NO ACTION
-- +statement
DELETE FROM package_group_grants WHERE publisher_id IS NOT NULL
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT ck_package_group_grants_principal
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT fk_package_group_grants_publisher
-- +statement
DROP INDEX ix_package_group_grants_publisher ON package_group_grants
-- +statement
ALTER TABLE package_group_grants DROP COLUMN publisher_id
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT ck_package_group_grants_kind
-- +statement
ALTER TABLE package_group_grants ADD CONSTRAINT ck_package_group_grants_kind CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer'))
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT fk_package_group_grants_issuer
-- +statement
DROP INDEX ix_package_group_grants_issuer ON package_group_grants
-- +statement
ALTER TABLE package_group_grants ALTER COLUMN issuer_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL
-- +statement
CREATE INDEX ix_package_group_grants_issuer ON package_group_grants (issuer_id)
-- +statement
ALTER TABLE package_group_grants ADD CONSTRAINT fk_package_group_grants_issuer FOREIGN KEY (issuer_id, tenant_id)
	REFERENCES issuers (id, tenant_id) ON DELETE CASCADE
-- +statement
DROP TABLE publishers
-- +statement
DROP TABLE build_license_keys
-- +statement
CREATE TABLE build_license_keys (
	tenant_id   nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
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
CREATE INDEX ix_build_license_keys_tenant ON build_license_keys (tenant_id)
-- +statement
DROP INDEX ux_builds_slot ON builds
-- +statement
CREATE UNIQUE INDEX ux_builds_slot ON builds (tenant_id, package_type, source, name, package_version, platform, slot) WHERE legacy_duplicate = 0
