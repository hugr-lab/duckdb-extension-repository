-- +min_reader 72
-- spec 0053 phase 5b-3: server licence rows. A licence (spec 0012) belongs to a catalogue entry
-- (package type, name, entry source) and to a level: a tenant's row (tenant_id set: an import by its
-- administrators or a server administrator) or a server row (tenant_id NULL: written by an upstream's
-- relay or a bundle's import only), which every tenant whose channel serves the entry serves, a
-- tenant's own row of the entry winning there while it counts. How a row arrived is its level (an
-- import, or an upstream's) and the upstream it came through is its entry, so source and upstream_id
-- go with their index. An id is the key, and one row per entry and level: two filtered unique
-- indexes, the server's leading with the entry (an upstream's rows are read by it). The precheck
-- (Go: liftClean) refuses a store holding an upstream, a build or a row naming a source, a licence
-- among them ("start from a fresh store"), so licenses is made again empty. An older replica reads a
-- licence by its tenant alone, so it no longer runs here.
DROP TABLE licenses
-- +statement
CREATE TABLE licenses (
	id           varchar(36) PRIMARY KEY,
	tenant_id    varchar(36) NULL REFERENCES tenants (id),
	package_type varchar(32) NOT NULL,
	name         varchar(64) NOT NULL,
	entry_source varchar(64) NOT NULL,
	license_id   varchar(64) NOT NULL,
	issuer       varchar(256) NOT NULL,
	holder_id    varchar(128) NOT NULL,
	holder       varchar(200) NOT NULL,
	plan_name    varchar(32) NOT NULL,
	token        text NOT NULL,
	key_fp       varchar(71) NOT NULL,
	issued_at    bigint NOT NULL,
	expires_at   bigint NOT NULL,
	grace_until  bigint NOT NULL,
	visibility   varchar(8) NOT NULL CHECK (visibility IN ('private', 'public')),
	actor        varchar(400) NOT NULL,
	updated_at   timestamptz NOT NULL,
	version      bigint NOT NULL
)
-- +statement
CREATE UNIQUE INDEX ux_licenses_tenant ON licenses (tenant_id, package_type, name, entry_source) WHERE tenant_id IS NOT NULL
-- +statement
CREATE UNIQUE INDEX ux_licenses_server ON licenses (entry_source, package_type, name) WHERE tenant_id IS NULL
