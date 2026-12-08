-- +min_reader 67
-- spec 0053 phase 5a-2: one storage domain, default, for bodies, icons, documents and upload chunks:
-- a tenant's domain goes, and with storage_domains the default domain's pin of its store (kind, store
-- id) moves into deployment (the row inserted when there is none). The tenant limits bytes,
-- upstreams and publishers go; channels stays. The precheck (Go) refuses a store with a tenant that
-- is not deleted on another domain, or a blob row of another domain ("start from a fresh store").
-- An older replica reads the dropped columns with every tenant, so it no longer runs here.
ALTER TABLE deployment ADD COLUMN blob_kind TEXT NULL
-- +statement
ALTER TABLE deployment ADD COLUMN blob_store_id TEXT NULL
-- +statement
INSERT INTO deployment (one, id, created_at)
SELECT 1, lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)), 2) || '-' ||
		substr('89ab', 1 + abs(random()) % 4, 1) || substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6))), created_at
FROM storage_domains WHERE name = 'default' AND NOT EXISTS (SELECT 1 FROM deployment)
-- +statement
UPDATE deployment SET blob_kind = (SELECT kind FROM storage_domains WHERE name = 'default'),
	blob_store_id = (SELECT store_id FROM storage_domains WHERE name = 'default')
-- +statement
DROP TABLE storage_domains
-- +statement
ALTER TABLE tenants DROP COLUMN storage_domain
-- +statement
ALTER TABLE tenants DROP COLUMN limit_bytes
-- +statement
ALTER TABLE tenants DROP COLUMN limit_upstreams
-- +statement
ALTER TABLE tenants DROP COLUMN limit_publishers
