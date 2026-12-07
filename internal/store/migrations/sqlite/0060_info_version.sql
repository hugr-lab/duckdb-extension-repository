-- spec 0050 phase 2: what moves a channel's index beyond its snapshot. channels.info_version counts the
-- changes that touch a name's part or infos without touching a release (an entry's metadata, a
-- document shared, re-stated, withdrawn, removed or collected, an attestation key), and
-- channel_info_names marks, per name, the count at its last such change: a replica computes again
-- only the names marked since the count it holds. Additive: an older replica serves no index and
-- ignores both (the tenant reaper runs only on a binary at the database's schema level).
ALTER TABLE channels ADD COLUMN info_version INTEGER NOT NULL DEFAULT 0
-- +statement
CREATE TABLE channel_info_names (
	channel_id TEXT NOT NULL REFERENCES channels (id),
	name       TEXT NOT NULL,
	version    INTEGER NOT NULL,
	PRIMARY KEY (channel_id, name)
)
-- +statement
-- the names marked since a count
CREATE INDEX ix_channel_info_names_version ON channel_info_names (channel_id, version)
