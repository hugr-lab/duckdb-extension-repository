-- spec 0050 phase 1: an entry's metadata gains its links and its licence text: docs, homepage and
-- repository (absolute https URLs) and license (plain text). The summary's and the new members'
-- lengths are settings now (metadata.summary_max, license_max, url_max), so the columns take the
-- settings' largest values: 1000 characters of text, 2000 bytes of an ASCII URL. Additive: an older
-- replica ignores the new columns (its write keeps them as they are) and reads a longer summary as
-- text.
ALTER TABLE entry_meta ALTER COLUMN summary TYPE varchar(1000)
-- +statement
ALTER TABLE entry_meta ADD COLUMN docs varchar(2000) NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN homepage varchar(2000) NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN repository varchar(2000) NULL
-- +statement
ALTER TABLE entry_meta ADD COLUMN license varchar(1000) NULL
