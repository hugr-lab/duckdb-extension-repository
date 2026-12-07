-- spec 0050 phase 2: what moves a channel's index beyond its snapshot. channels.info_version counts the
-- changes that touch a name's part or infos without touching a release (an entry's metadata, a
-- document shared, re-stated, withdrawn, removed or collected, an attestation key), and
-- channel_info_names marks, per name, the count at its last such change: a replica computes again
-- only the names marked since the count it holds. Additive: an older replica serves no index and
-- ignores both (the tenant reaper runs only on a binary at the database's schema level).
ALTER TABLE channels ADD info_version bigint NOT NULL CONSTRAINT df_channels_info_version DEFAULT 0
-- +statement
CREATE TABLE channel_info_names (
	channel_id nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES channels (id),
	name       nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
	version    bigint NOT NULL,
	PRIMARY KEY (channel_id, name)
)
-- +statement
-- the names marked since a count
CREATE INDEX ix_channel_info_names_version ON channel_info_names (channel_id, version)
