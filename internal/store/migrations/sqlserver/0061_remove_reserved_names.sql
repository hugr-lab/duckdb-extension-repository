-- +min_reader 61
-- spec 0052: reserved names and tenant shadows are removed. No name narrows a grant, an upstream's
-- entry has no override, and a passthrough channel serves every name it holds. An older replica
-- reads reserved_version with every channel row, shadows for every passthrough snapshot, and writes
-- allow_reserved with every entry, so it no longer runs here.
DROP TABLE reserved_name_sources
-- +statement
DROP TABLE reserved_names
-- +statement
DROP TABLE reserved_version
-- +statement
DROP TABLE shadows
-- +statement
ALTER TABLE upstream_entries DROP COLUMN allow_reserved
-- +statement
ALTER TABLE tenants DROP CONSTRAINT df_tenants_shadows_backfilled
-- +statement
ALTER TABLE tenants DROP COLUMN shadows_backfilled
