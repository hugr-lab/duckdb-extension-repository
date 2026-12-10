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
ALTER TABLE upstreams DROP COLUMN tenant_id
-- +statement
ALTER TABLE upstreams ADD CONSTRAINT ux_upstreams_name UNIQUE (name)
-- +statement
DROP INDEX ix_bundle_imports_tenant
-- +statement
ALTER TABLE bundle_imports DROP COLUMN tenant_id
-- +statement
CREATE INDEX ix_bundle_imports_started ON bundle_imports (started_at)
-- +statement
DROP INDEX ix_bundle_uploads_state
-- +statement
ALTER TABLE bundle_uploads DROP COLUMN tenant_id
-- +statement
CREATE INDEX ix_bundle_uploads_state ON bundle_uploads (state)
-- +statement
ALTER TABLE license_syncs DROP COLUMN tenant_id
-- +statement
DROP INDEX ix_sources_tenant
-- +statement
ALTER TABLE sources DROP COLUMN tenant_id
