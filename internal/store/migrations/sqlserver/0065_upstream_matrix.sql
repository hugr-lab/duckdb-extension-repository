-- +min_reader 65
-- spec 0053 phase 4b: an upstream fills the catalogue. Its runs, its lazy and pull-through fetches
-- and bundle imports land builds as the upstream's entries; channels take them by their rules and
-- follows (an upstream made in a channel is an upstream and a follow there), never straight into
-- the upstream's home channel. Its eager matrix is the DuckDB versions registered on the server, or
-- its own list (this table), not its home channel's. An older replica would release a run's builds
-- straight into the home channel, so it no longer runs here. An upstream made before is followed in
-- the channel it was made in, as one made now is. A cell's outcome is the catalogue's now: what said
-- a release in the home channel (released, yanked, retired, held) is unchanged, and what said the
-- name was another source's there (shadowed, other_source) is fetched again. A build its upstream
-- yanked is read by its id (no channel places it until a lift).
CREATE TABLE upstream_duckdb_versions (
	upstream_id    nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES upstreams (id) ON DELETE CASCADE,
	duckdb_version nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	PRIMARY KEY (upstream_id, duckdb_version)
)
-- +statement
INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at)
SELECT u.channel_id, N'upstream:' + u.id, N'auto', N'system:migration', u.created_at FROM upstreams u
WHERE NOT EXISTS (SELECT 1 FROM channel_follows f WHERE f.channel_id = u.channel_id AND f.source = N'upstream:' + u.id)
-- +statement
UPDATE upstream_cells SET outcome = 'unchanged' WHERE outcome IN ('released', 'yanked', 'retired', 'held')
-- +statement
DELETE FROM upstream_cells WHERE outcome IN ('shadowed', 'other_source')
-- +statement
CREATE INDEX ix_upstream_revocations_build ON upstream_revocations (build_id)
