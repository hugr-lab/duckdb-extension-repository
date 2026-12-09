-- +min_reader 71
-- spec 0053 phase 5b-2: documents and their visibility. A document (spec 0011) is about a body of a
-- catalogue entry, (source, package type, name, body hash), with no tenant: written by its source (a
-- tenant writing its own source's, never a report) or by the server (any source, any kind), as
-- written_by says; a supersession stays within (source, type, name, body, kind, writer), and
-- visibility (administrators or readers) is its writer's (and a server administrator's). A tenant sees a document of its own
-- source, of an entry a server administrator made visible to it (tenant_documents, keyed by tenant,
-- package type, source and name: the server's documents and the source's readers heads), or written
-- by an upstream source (an index brings them, 6b). Indexes: a source's entry's body (chains, the
-- collector), a name across sources (a tenant's read), a source's own documents (the ceiling's
-- count), one successor per document, and builds by name and body (the reads' build check). The
-- feed's and the statement's columns, the tenant and origin go. The precheck (Go: liftClean, and
-- any attachment) refuses a store holding an upstream, a build, a row naming a source or a document
-- ("start from a fresh store"), so attachments is made again empty. An older replica reads documents
-- by tenant, so it no longer runs here.
DROP TABLE attachments
-- +statement
CREATE TABLE attachments (
	id            TEXT PRIMARY KEY,
	source        TEXT NOT NULL,
	package_type  TEXT NOT NULL,
	name          TEXT NOT NULL,
	body_hash     TEXT NOT NULL,
	kind          TEXT NOT NULL,
	media_type    TEXT NOT NULL,
	title         TEXT NOT NULL,
	size          INTEGER NOT NULL,
	content_hash  TEXT NOT NULL,
	summary       TEXT NOT NULL,
	written_by    TEXT NOT NULL CHECK (written_by IN ('source', 'server')),
	attached_by   TEXT NOT NULL,
	visibility    TEXT NOT NULL CHECK (visibility IN ('administrators', 'readers')),
	supersedes    TEXT NULL,
	version       INTEGER NOT NULL,
	created_at    TEXT NOT NULL
)
-- +statement
CREATE INDEX ix_attachments_source ON attachments (source, package_type, name, body_hash)
-- +statement
CREATE INDEX ix_attachments_name ON attachments (package_type, name)
-- +statement
CREATE INDEX ix_attachments_writer ON attachments (source, written_by)
-- +statement
CREATE UNIQUE INDEX ux_attachments_supersedes ON attachments (supersedes) WHERE supersedes IS NOT NULL
-- +statement
CREATE INDEX ix_builds_name ON builds (package_type, name, body_hash)
-- +statement
CREATE TABLE tenant_documents (
	tenant_id    TEXT NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	package_type TEXT NOT NULL,
	source       TEXT NOT NULL,
	name         TEXT NOT NULL,
	set_by       TEXT NOT NULL,
	set_at       TEXT NOT NULL,
	PRIMARY KEY (tenant_id, package_type, source, name)
)
