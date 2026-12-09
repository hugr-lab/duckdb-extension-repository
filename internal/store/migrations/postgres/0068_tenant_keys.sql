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
	id           varchar(36) PRIMARY KEY,
	tenant_id    varchar(36) NOT NULL REFERENCES tenants (id),
	type         varchar(32) NOT NULL,
	public_key   varchar(400) NOT NULL,
	fingerprint  varchar(64) NOT NULL,
	title        varchar(100) NOT NULL,
	expires_at   timestamptz,
	created_at   timestamptz NOT NULL,
	created_by   varchar(400) NOT NULL,
	last_used_at timestamptz,
	UNIQUE (tenant_id, fingerprint)
)
-- +statement
DELETE FROM grants WHERE publisher_id IS NOT NULL
-- +statement
ALTER TABLE grants DROP CONSTRAINT ck_grants_principal
-- +statement
ALTER TABLE grants DROP CONSTRAINT fk_grants_publisher
-- +statement
ALTER TABLE grants DROP COLUMN publisher_id
-- +statement
ALTER TABLE grants DROP CONSTRAINT grants_kind_check
-- +statement
ALTER TABLE grants ADD CONSTRAINT ck_grants_kind CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer'))
-- +statement
ALTER TABLE grants ALTER COLUMN issuer_id SET NOT NULL
-- +statement
DELETE FROM package_group_grants WHERE publisher_id IS NOT NULL
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT ck_package_group_grants_principal
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT fk_package_group_grants_publisher
-- +statement
ALTER TABLE package_group_grants DROP COLUMN publisher_id
-- +statement
ALTER TABLE package_group_grants DROP CONSTRAINT ck_package_group_grants_kind
-- +statement
ALTER TABLE package_group_grants ADD CONSTRAINT ck_package_group_grants_kind CHECK (kind IN ('subject', 'role', 'group', 'client', 'issuer'))
-- +statement
ALTER TABLE package_group_grants ALTER COLUMN issuer_id SET NOT NULL
-- +statement
DROP TABLE publishers
-- +statement
DROP TABLE build_license_keys
-- +statement
CREATE TABLE build_license_keys (
	tenant_id   varchar(36) NOT NULL REFERENCES tenants (id),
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
CREATE INDEX ix_build_license_keys_tenant ON build_license_keys (tenant_id)
-- +statement
DROP INDEX ux_builds_slot
-- +statement
CREATE UNIQUE INDEX ux_builds_slot ON builds (tenant_id, package_type, source, name, package_version, platform, slot) WHERE NOT legacy_duplicate
