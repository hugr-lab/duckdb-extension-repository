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
	id            varchar(36) PRIMARY KEY,
	source        varchar(64) NOT NULL,
	package_type  varchar(32) NOT NULL,
	name          varchar(64) NOT NULL,
	body_hash     varchar(64) NOT NULL,
	kind          varchar(16) NOT NULL,
	media_type    varchar(100) NOT NULL,
	title         varchar(200) NOT NULL,
	size          bigint NOT NULL,
	content_hash  varchar(64) NOT NULL,
	summary       varchar(4000) NOT NULL,
	written_by    varchar(8) NOT NULL CHECK (written_by IN ('source', 'server')),
	attached_by   varchar(400) NOT NULL,
	visibility    varchar(16) NOT NULL CHECK (visibility IN ('administrators', 'readers')),
	supersedes    varchar(36) NULL,
	version       bigint NOT NULL,
	created_at    timestamptz NOT NULL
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
	tenant_id    varchar(36) NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	package_type varchar(32) NOT NULL,
	source       varchar(64) NOT NULL,
	name         varchar(64) NOT NULL,
	set_by       varchar(400) NOT NULL,
	set_at       timestamptz NOT NULL,
	PRIMARY KEY (tenant_id, package_type, source, name)
)
