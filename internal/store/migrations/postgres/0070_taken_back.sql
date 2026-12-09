-- +min_reader 70
-- spec 0053 phase 5b-1: a tenant as a source. A take-back is a row of its own (taken_back), keyed by
-- (source, package type, name, version, platform, body hash) with no foreign key to a build, so it
-- outlives the build: a version's take-back writes a row for each of its builds and one with an
-- empty platform and body hash (no build of the version arrives again); only a server administrator
-- lifts it. A build's withdrawn_at stays, the mark of its row; its withdrawn_reason (the row's reason
-- now) and withdrawn_versions go. A remote's revocations are never read or applied (the owner's,
-- 2026-12-09): upstream_revocations, upstream_blocks, upstream_yanks and the upstream's switch
-- (revocations, revocations_etag) go; so does a build's revoked_at (a removed key's versions are
-- taken back instead). A build's purge keeps its row, a tombstone (purged_at, in the body index the
-- collector reads): its slot stays taken in its source, so another body of the version never
-- arrives, and the same body published again revives it. The grant verb publish goes from grants and
-- group grants: a grant left with no verb is deleted, and so is one that became the same as another
-- (the older stays). The precheck (Go, liftClean) refuses a store holding an upstream, a build or a row
-- naming a source ("start from a fresh store"). An older replica reads withdrawn_versions,
-- withdrawn_reason and the revocations' tables, so it no longer runs here.
CREATE TABLE taken_back (
	id              varchar(36) PRIMARY KEY,
	source          varchar(64) NOT NULL,
	package_type    varchar(32) NOT NULL,
	name            varchar(64) NOT NULL,
	package_version varchar(64) NOT NULL,
	platform        varchar(64) NOT NULL,
	body_hash       varchar(64) NOT NULL,
	taken_by        varchar(400) NOT NULL,
	reason          varchar(400) NOT NULL,
	taken_at        timestamptz NOT NULL,
	fanned_at       timestamptz NULL,
	CONSTRAINT ux_taken_back UNIQUE (source, package_type, name, package_version, platform, body_hash)
)
-- +statement
DROP TABLE withdrawn_versions
-- +statement
ALTER TABLE builds DROP COLUMN withdrawn_reason
-- +statement
ALTER TABLE builds DROP COLUMN revoked_at
-- +statement
ALTER TABLE builds ADD COLUMN purged_at timestamptz NULL
-- +statement
DROP INDEX ix_builds_body
-- +statement
CREATE INDEX ix_builds_body ON builds (body_hash) INCLUDE (body_len, source, landed, withdrawn_at, purged_at, id)
-- +statement
DROP TABLE upstream_revocations
-- +statement
DROP TABLE upstream_blocks
-- +statement
DROP TABLE upstream_yanks
-- +statement
ALTER TABLE upstreams DROP COLUMN revocations
-- +statement
ALTER TABLE upstreams DROP COLUMN revocations_etag
-- +statement
UPDATE grants SET verbs = TRIM(REPLACE(' ' || verbs || ' ', ' publish ', ' ')) WHERE ' ' || verbs || ' ' LIKE '% publish %'
-- +statement
UPDATE package_group_grants SET verbs = TRIM(REPLACE(' ' || verbs || ' ', ' publish ', ' ')) WHERE ' ' || verbs || ' ' LIKE '% publish %'
-- +statement
DELETE FROM grants WHERE verbs = ''
-- +statement
DELETE FROM package_group_grants WHERE verbs = ''
-- +statement
DELETE FROM grants WHERE EXISTS (SELECT 1 FROM grants o WHERE o.tenant_id = grants.tenant_id AND o.issuer_id = grants.issuer_id
AND o.kind = grants.kind AND o.value = grants.value AND COALESCE(o.channel_id, '') = COALESCE(grants.channel_id, '')
AND o.package_type = grants.package_type AND COALESCE(o.package, '') = COALESCE(grants.package, '') AND o.verbs = grants.verbs
AND (o.created_at < grants.created_at OR o.created_at = grants.created_at AND o.id < grants.id))
-- +statement
DELETE FROM package_group_grants WHERE EXISTS (SELECT 1 FROM package_group_grants o WHERE o.tenant_id = package_group_grants.tenant_id
AND o.group_id = package_group_grants.group_id AND o.issuer_id = package_group_grants.issuer_id AND o.kind = package_group_grants.kind
AND o.value = package_group_grants.value AND COALESCE(o.channel_id, '') = COALESCE(package_group_grants.channel_id, '')
AND o.verbs = package_group_grants.verbs
AND (o.created_at < package_group_grants.created_at OR o.created_at = package_group_grants.created_at AND o.id < package_group_grants.id))
