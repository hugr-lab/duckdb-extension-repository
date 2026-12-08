-- +min_reader 66
-- spec 0053 phase 4d: the home channel, the rule without a mode, publication and add into a channel,
-- promotion, source holds and follow skip rows are removed. An upstream fills the catalogue only and
-- has no home channel: channels follow it. A rule always has a mode: one without (an arrival's on a
-- channel's route, or a promotion's) becomes its follow's where the channel follows its source,
-- manual otherwise. A publisher's or an upstream's hold goes with the hold it set on each build
-- (builds.available_at): a channel's delay is the one delay. A name a follow loses is an event
-- (follow.skip), not a row, and the dismissals of a follow's skip go with the skips. An older
-- replica reads the dropped columns with every upstream, publisher and build, and writes the dropped
-- table, so it no longer runs here.
UPDATE channel_sources SET mode = CASE WHEN EXISTS (SELECT 1 FROM channel_follows f
	WHERE f.channel_id = channel_sources.channel_id AND f.source = channel_sources.source) THEN 'follow' ELSE 'manual' END
WHERE mode = ''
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
