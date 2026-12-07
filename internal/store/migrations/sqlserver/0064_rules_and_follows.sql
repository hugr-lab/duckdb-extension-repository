-- +min_reader 64
-- spec 0053 phase 4a: rules and follows on the catalogue. A follow has a mode as a rule has (auto,
-- the default, or manual: its names wait for an administrator), the precedence of rules changes (a
-- rule of a name stays; the follow set first wins a name with no rule), a placement by hand is the
-- manual rule, the channel's delay is the one automatic placements honour, a passthrough channel is
-- a follow of its duckdb-core upstream, and a release is public only if its build is, unless the
-- tenant is the build's source. An older replica would place under a manual follow and by the old
-- precedence, so it no longer runs here. A follow may be due (due_at: a DuckDB version or a C API
-- maximum added to its channel, its mode changed), as a rule may. The first migration that changes
-- meaning: kista refuses a store that holds any upstream, publisher or build before it (no
-- conversion: start from a fresh store; internal/store/migrate.go, cleanStore).
ALTER TABLE channel_follows ADD mode nvarchar(8) COLLATE Latin1_General_100_BIN2 NOT NULL CONSTRAINT df_channel_follows_mode DEFAULT 'auto'
-- +statement
ALTER TABLE channel_follows ADD due_at datetime2(6) NULL
