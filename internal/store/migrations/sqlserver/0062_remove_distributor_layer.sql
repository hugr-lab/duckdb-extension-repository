-- +min_reader 62
-- spec 0053 phase 2: the distributor layer, its statistics, the expected holder, the licence-key mark
-- and usage forwarding are removed. A publisher is the tenant's, every publisher's publication records
-- its build's licence keys, and no licence is refused for its holder. An older replica reads the
-- dropped columns with every tenant, publisher and upstream, and writes the dropped tables, so it no
-- longer runs here.
DROP TABLE removed_distributor_publishers
-- +statement
DROP TABLE distributor_weeks
-- +statement
DROP TABLE distributor_weeks_done
-- +statement
DROP TABLE usage_received
-- +statement
DROP TABLE usage_forwards
-- +statement
ALTER TABLE tenants DROP COLUMN holder_id
-- +statement
ALTER TABLE tenants DROP CONSTRAINT df_tenants_distributor_hold_seconds
-- +statement
ALTER TABLE tenants DROP COLUMN distributor_hold_seconds
-- +statement
ALTER TABLE publishers DROP COLUMN distributor
-- +statement
ALTER TABLE publishers DROP CONSTRAINT df_publishers_license_keys
-- +statement
ALTER TABLE publishers DROP COLUMN license_keys
-- +statement
ALTER TABLE upstreams DROP CONSTRAINT df_upstreams_usage
-- +statement
ALTER TABLE upstreams DROP COLUMN usage
