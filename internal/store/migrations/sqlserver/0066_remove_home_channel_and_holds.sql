-- +min_reader 66
-- spec 0053 phase 4d: the home channel, the rule without a mode, publication and add into a channel,
-- promotion, source holds and follow skip rows are removed. An upstream fills the catalogue only and
-- has no home channel: channels follow it. A rule always has a mode: one without (an arrival's on a
-- channel's route, or a promotion's) becomes manual where it names a removed source, or where the
-- channel's releases of the name from the source all came by promotion or a placement by hand (a
-- promotion gate stays a gate); else its follow's where the channel follows its source, auto for a publisher or an upstream
-- (the channel served what landed), manual for the tenant (never automatic). A rule records the
-- removed source it replaced (replaced), whose releases the channel serves until the rule's source
-- has one of its own. A publisher's signed request kept on a release goes (the owner's: statements
-- removed, the source is trusted). A publisher's or an upstream's hold goes with the hold it set on each build
-- (builds.available_at): a channel's delay is the one delay. A name a follow loses is an event
-- (follow.skip), not a row, and the dismissals of a follow's skip go with the skips. An older
-- replica reads the dropped columns with every upstream, publisher and build, and writes the dropped
-- table, so it no longer runs here.
UPDATE channel_sources SET mode = CASE
	WHEN source LIKE 'upstream:%' AND NOT EXISTS (SELECT 1 FROM upstreams u WHERE channel_sources.source = 'upstream:' + u.id)
		OR source LIKE 'publisher:%' AND NOT EXISTS (SELECT 1 FROM publishers p WHERE channel_sources.source = 'publisher:' + p.id) THEN 'manual'
	WHEN EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = channel_sources.channel_id AND r.name = channel_sources.name
		AND r.source = channel_sources.source AND r.origin IN ('promotion', 'placement'))
		AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = channel_sources.channel_id AND r.name = channel_sources.name
		AND r.source = channel_sources.source AND r.origin NOT IN ('promotion', 'placement')) THEN 'manual'
	WHEN EXISTS (SELECT 1 FROM channel_follows f
	WHERE f.channel_id = channel_sources.channel_id AND f.source = channel_sources.source) THEN 'follow'
	WHEN source = 'tenant' THEN 'manual' ELSE 'auto' END
WHERE mode = ''
-- +statement
ALTER TABLE channel_sources ADD replaced nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT df_channel_sources_replaced DEFAULT ''
-- +statement
DELETE FROM decisions WHERE kind = 'dismiss' AND channel_id IS NOT NULL
-- +statement
DROP TABLE follow_skips
-- +statement
-- the home channel's foreign key, unnamed in migration 0008, has a generated name: found by its tables
DECLARE @n sysname = (SELECT name FROM sys.foreign_keys WHERE parent_object_id = OBJECT_ID('upstreams')
	AND referenced_object_id = OBJECT_ID('channels'));
IF @n IS NULL THROW 50000, 'migration 0066: the upstreams channel foreign key was not found', 1;
DECLARE @q nvarchar(300) = N'ALTER TABLE upstreams DROP CONSTRAINT ' + QUOTENAME(@n);
EXEC (@q)
-- +statement
DROP INDEX ix_upstreams_channel ON upstreams
-- +statement
ALTER TABLE upstreams DROP COLUMN channel_id
-- +statement
ALTER TABLE upstreams DROP CONSTRAINT df_upstreams_hold_seconds
-- +statement
ALTER TABLE upstreams DROP COLUMN hold_seconds
-- +statement
ALTER TABLE publishers DROP CONSTRAINT df_publishers_hold_seconds
-- +statement
ALTER TABLE publishers DROP COLUMN hold_seconds
-- +statement
ALTER TABLE builds DROP COLUMN available_at
-- +statement
ALTER TABLE releases DROP COLUMN publisher_statement
-- +statement
ALTER TABLE releases DROP COLUMN publisher_signature
