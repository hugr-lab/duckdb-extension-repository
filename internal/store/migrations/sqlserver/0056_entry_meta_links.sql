-- spec 0050 phase 1: an entry's metadata gains its links and its licence text: docs, homepage and
-- repository (absolute https URLs) and license (plain text). The summary's and the new members'
-- lengths are settings now (metadata.summary_max, license_max, url_max), so the columns take the
-- settings' largest values: 1000 characters of text, which are code points (nvarchar counts UTF-16
-- units, two for a character beyond the Basic Multilingual Plane, so the column takes 2000), and
-- 2000 bytes of an ASCII URL. Additive: an older replica ignores the new columns (its write keeps
-- them as they are) and reads a longer summary as text.
ALTER TABLE entry_meta ALTER COLUMN summary nvarchar(2000) NULL
-- +statement
ALTER TABLE entry_meta ADD docs nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL
-- +statement
ALTER TABLE entry_meta ADD homepage nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL
-- +statement
ALTER TABLE entry_meta ADD repository nvarchar(2000) COLLATE Latin1_General_100_BIN2 NULL
-- +statement
ALTER TABLE entry_meta ADD license nvarchar(2000) NULL
