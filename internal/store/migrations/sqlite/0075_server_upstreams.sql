-- +min_reader 75
-- spec 0053 phase 5b-6: upstreams and bundles at the server. An upstream is the server's, its name
-- unique (a removed upstream's row is deleted; its source's row stays, marked removed), and a bundle's
-- uploads and imports are the server's: upstreams, bundle_imports, bundle_uploads and license_syncs
-- lose tenant_id, and so does sources (a tenant's source is its tenant by its id; an upstream's is
-- no tenant's). An upstream's children are unchanged. The precheck (Go, liftClean) refuses a store
-- holding an upstream, a bundle's upload or import, a build or a row naming a source ("start from a
-- fresh store"), as every migration of phase 5 that changes meaning does, so the tables changed here
-- are empty but sources, which holds the tenants' rows. An older replica reads an upstream, an upload
-- or an import by its tenant, so it no longer runs here.
-- SQLite drops no column under a foreign key or a UNIQUE constraint: the four tables, empty, are
-- made again (their children's foreign keys name them, and find them again).
DROP TABLE license_syncs
-- +statement
CREATE TABLE license_syncs (
	upstream_id  TEXT PRIMARY KEY REFERENCES upstreams (id) ON DELETE CASCADE,
	requested_at TEXT NULL,
	last_run_at  TEXT NULL,
	last_result  TEXT NULL
)
-- +statement
DROP TABLE upstreams
-- +statement
CREATE TABLE upstreams (
	id                     TEXT PRIMARY KEY,
	name                   TEXT NOT NULL,
	kind                   TEXT NOT NULL CHECK (kind IN ('duckdb-core', 'duckdb-community', 'repository')),
	prefix                 TEXT,
	mode                   TEXT NOT NULL CHECK (mode IN ('mirror', 'pull-through', 'bundle')),
	visibility             TEXT NOT NULL CHECK (visibility IN ('public', 'private')),
	state                  TEXT NOT NULL CHECK (state IN ('active', 'paused')),
	version                INTEGER NOT NULL,
	requested_at           TEXT,
	request_dry_run        INTEGER NOT NULL,
	next_run_at            TEXT,
	last_run_at            TEXT,
	last_run               TEXT,
	created_at             TEXT NOT NULL,
	created_by             TEXT NOT NULL,
	credential             TEXT NULL,
	bundle_id              TEXT NULL,
	bundle_created_at      TEXT NULL,
	bundle_manifest_sha256 TEXT NULL,
	fetch_mode             TEXT NOT NULL DEFAULT 'eager',
	remote_kista           INTEGER NOT NULL DEFAULT 0,
	CONSTRAINT ux_upstreams_name UNIQUE (name)
)
-- +statement
DROP TABLE bundle_imports
-- +statement
CREATE TABLE bundle_imports (
	id                  TEXT PRIMARY KEY,
	manifest_id         TEXT NOT NULL,
	manifest_created_at TEXT NOT NULL,
	manifest_sha256     TEXT NOT NULL,
	exporter            TEXT NOT NULL,
	bundle_key          TEXT NOT NULL,
	input_sha256        TEXT,
	dry_run             INTEGER NOT NULL,
	state               TEXT NOT NULL CHECK (state IN ('running', 'done', 'failed')),
	counts              TEXT NOT NULL,
	started_at          TEXT NOT NULL,
	finished_at         TEXT,
	actor               TEXT NOT NULL
)
-- +statement
CREATE INDEX ix_bundle_imports_started ON bundle_imports (started_at)
-- +statement
DROP TABLE bundle_uploads
-- +statement
CREATE TABLE bundle_uploads (
	id            TEXT PRIMARY KEY,
	size          INTEGER NOT NULL,
	sha256        TEXT,
	chunk_size    INTEGER NOT NULL,
	options       TEXT NOT NULL,
	state         TEXT NOT NULL CHECK (state IN ('uploading', 'queued', 'importing', 'imported', 'failed', 'aborted', 'expired')),
	import_id     TEXT,
	input_sha256  TEXT,
	attempts      INTEGER NOT NULL,
	error         TEXT,
	created_by    TEXT NOT NULL,
	completed_by  TEXT,
	created_at    TEXT NOT NULL,
	last_chunk_at TEXT,
	updated_at    TEXT NOT NULL
)
-- +statement
CREATE INDEX ix_bundle_uploads_state ON bundle_uploads (state)
-- +statement
DROP INDEX ix_sources_tenant
-- +statement
ALTER TABLE sources DROP COLUMN tenant_id
