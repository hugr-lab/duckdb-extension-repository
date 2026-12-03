-- spec 0050 phase 1: an entry's metadata gains its links and its licence text: docs, homepage and
-- repository (absolute https URLs) and license (plain text). The summary's and the new members'
-- lengths are settings now (metadata.summary_max, license_max, url_max); SQLite's TEXT has no
-- length. Additive: an older replica ignores the new columns (its write keeps them as they are).
ALTER TABLE entry_meta ADD COLUMN docs TEXT NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN homepage TEXT NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN repository TEXT NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN license TEXT NULL
