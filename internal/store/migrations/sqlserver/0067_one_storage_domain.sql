-- +min_reader 67
-- spec 0053 phase 5a-2: one storage domain, default, for bodies, icons, documents and upload chunks:
-- a tenant's domain goes, and with storage_domains the default domain's pin of its store (kind, store
-- id) moves into deployment (the row kista made before it pinned any domain). The precheck (Go)
-- refuses a store with a tenant on another domain that is not deleted ("start from a fresh store");
-- a deleted tenant's leftovers in the blob tables of another domain are deleted here, their objects
-- staying in a store kista no longer uses. The tenant limits bytes, upstreams and publishers go;
-- channels stays. An older replica reads the dropped columns with every tenant, so it no longer runs
-- here.
ALTER TABLE deployment ADD blob_kind nvarchar(16) COLLATE Latin1_General_100_BIN2 NULL
-- +statement
ALTER TABLE deployment ADD blob_store_id nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL
-- +statement
UPDATE deployment SET blob_kind = (SELECT kind FROM storage_domains WHERE name = 'default'),
	blob_store_id = (SELECT store_id FROM storage_domains WHERE name = 'default')
-- +statement
DELETE FROM blobs WHERE domain <> 'default'
-- +statement
DELETE FROM blob_claims WHERE domain <> 'default'
-- +statement
DELETE FROM blob_tombstones WHERE domain <> 'default'
-- +statement
DELETE FROM icon_claims WHERE domain <> 'default'
-- +statement
DELETE FROM icon_tombstones WHERE domain <> 'default'
-- +statement
DROP TABLE storage_domains
-- +statement
ALTER TABLE tenants DROP CONSTRAINT df_tenants_storage_domain
-- +statement
ALTER TABLE tenants DROP COLUMN storage_domain
-- +statement
ALTER TABLE tenants DROP COLUMN limit_bytes
-- +statement
ALTER TABLE tenants DROP COLUMN limit_upstreams
-- +statement
ALTER TABLE tenants DROP COLUMN limit_publishers
