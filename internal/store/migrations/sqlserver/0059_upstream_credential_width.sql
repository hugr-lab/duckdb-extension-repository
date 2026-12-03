-- spec 0049: an upstream names a tenant's credential as tenant:<name>, up to 39 characters: the
-- column is widened from 32 to 64. An older replica reads a longer value as it reads any name it
-- does not know (not configured), so min_reader stays.
ALTER TABLE upstreams ALTER COLUMN credential nvarchar(64) COLLATE Latin1_General_100_BIN2 NULL
