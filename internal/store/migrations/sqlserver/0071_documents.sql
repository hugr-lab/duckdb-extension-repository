-- +min_reader 71
-- spec 0053 phase 5b-2: documents and their visibility. A document (spec 0011) is about a body of a
-- catalogue entry, (source, package type, name, body hash), with no tenant: written by its source (a
-- tenant writing its own source's, never a report) or by the server (any source, any kind), as
-- written_by says; a supersession stays within (source, type, name, body, kind, writer), and
-- visibility (administrators or readers) is its writer's. A tenant sees a document of its own
-- source, of an entry a server administrator made visible to it (tenant_documents, keyed by tenant,
-- package type, source and name), or written by an upstream source (an index brings them, 6b). The
-- feed's and the statement's columns, the tenant and origin go. The precheck (Go: liftClean, and
-- any attachment) refuses a store holding an upstream, a build, a row naming a source or a document
-- ("start from a fresh store"), so attachments is made again empty. An older replica reads documents
-- by tenant, so it no longer runs here.
DROP TABLE attachments
-- +statement
CREATE TABLE attachments (
	id            nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	source        nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	package_type  nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	name          nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	body_hash     nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	kind          nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL,
	media_type    nvarchar(100) COLLATE Latin1_General_100_BIN2 NOT NULL,
	title         nvarchar(200) COLLATE Latin1_General_100_BIN2 NOT NULL,
	size          bigint NOT NULL,
	content_hash  nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	summary       nvarchar(4000) COLLATE Latin1_General_100_BIN2 NOT NULL,
	written_by    nvarchar(8) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_attachments_written_by CHECK (written_by IN ('source', 'server')),
	attached_by   nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	visibility    nvarchar(16) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT ck_attachments_visibility CHECK (visibility IN ('administrators', 'readers')),
	supersedes    nvarchar(36) COLLATE Latin1_General_100_BIN2 NULL,
	version       bigint NOT NULL,
	created_at    datetime2(6) NOT NULL
)
-- +statement
CREATE INDEX ix_attachments_source ON attachments (source, package_type, name, body_hash)
-- +statement
CREATE INDEX ix_attachments_name ON attachments (package_type, name)
-- +statement
CREATE TABLE tenant_documents (
	tenant_id    nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	package_type nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	source       nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	name         nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	set_by       nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	set_at       datetime2(6) NOT NULL,
	PRIMARY KEY (tenant_id, package_type, source, name)
)
