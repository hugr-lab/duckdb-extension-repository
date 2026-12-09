package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations
var migrationFiles embed.FS

// migration is one embedded file: its version, name, the oldest binary schema level that can still
// work with the database after it, and its statements.
type migration struct {
	version    int
	name       string
	minReader  int
	statements []string
	// foreignKeysOff runs it, on SQLite, with foreign keys off on its connection and checks them before
	// it commits: SQLite's way to rebuild a table other tables reference ("-- +foreign_keys_off").
	foreignKeysOff bool
}

var (
	migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)
	minReaderLine = regexp.MustCompile(`(?m)^-- \+min_reader (\d+)\s*$`)
	statementLine = regexp.MustCompile(`(?m)^-- \+statement\s*$`)
	fkOffLine     = regexp.MustCompile(`(?m)^-- \+foreign_keys_off\s*$`)
	crlf          = strings.NewReplacer("\r\n", "\n")
)

// ErrSchemaTooNew is returned when the database needs a newer binary than this one.
var ErrSchemaTooNew = errors.New("store: the database needs a newer kista binary")

// ErrSchemaBehind is returned by Check when migrations are pending.
var ErrSchemaBehind = errors.New("store: the database has migrations to apply")

// ErrNotClean is a migration that changes meaning refused on a store holding what it would have to
// convert (spec 0053: clean stores only, no conversion). It is always wrapped, naming the migration.
var ErrNotClean = errors.New("start from a fresh store")

// prechecks are Go checks a migration makes, in its transaction, before its statements: a migration
// that changes meaning refuses a store it cannot convert (spec 0053).
var prechecks = map[int]func(ctx context.Context, tx *Tx) error{
	64: cleanStore,    // spec 0053 phase 4a
	67: oneDomain,     // spec 0053 phase 5a-2
	68: liftClean(68), // spec 0053 phase 5a-3
	69: liftClean(69), // spec 0053 phase 5a-4
	70: liftClean(70), // spec 0053 phase 5b-1
	71: liftClean(71), // spec 0053 phase 5b-2
	72: liftClean(72), // spec 0053 phase 5b-3
	73: liftClean(73), // spec 0053 phase 5b-4
	74: upstreamNames, // spec 0053 phase 5b-5
}

// upstreamNames refuses a store where live upstreams of two tenants share a name (spec 0053 phase
// 5b-5: an upstream's name is unique among the server's live upstreams), naming the first such name
// and its tenants: one of them is removed with the binary before this one (nothing else changes
// meaning, so no fresh store is needed). A removed upstream's row keeps its name and passes.
func upstreamNames(ctx context.Context, tx *Tx) error {
	var name sql.NullString
	if err := tx.queryRow(ctx, "SELECT MIN(name) FROM (SELECT name FROM sources WHERE kind = 'upstream' AND removed_at IS NULL "+
		"GROUP BY name HAVING COUNT(*) > 1) d").Scan(&name); err != nil || !name.Valid {
		return err
	}
	rows, err := tx.query(ctx, "SELECT t.name FROM sources so JOIN tenants t ON t.id = so.tenant_id "+
		"WHERE so.kind = 'upstream' AND so.removed_at IS NULL AND so.name = ? ORDER BY t.name", name.String)
	if err != nil {
		return err
	}
	tenants, err := scanStrings(rows)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: the upstream name %q is held by live upstreams of the tenants %s; an upstream's name is unique "+
		"across the server from this version (spec 0053 phase 5b-5): remove all but one of them with the binary before this one, then upgrade",
		ErrUpstreamNames, name.String, strings.Join(tenants, ", "))
}

// ErrUpstreamNames is migration 0074 refused on a store where live upstreams of two tenants share a
// name (spec 0053 phase 5b-5). It is always wrapped, naming the name and the tenants.
var ErrUpstreamNames = errors.New("an upstream's name is held by more than one tenant")

// oneDomain refuses a store with a tenant on a storage domain other than the default one (spec 0053
// phase 5a-2: one domain) that is not deleted: live, suspended or being deleted, the error naming the
// first such tenant and its domain. A deleted tenant's leftovers in the blob tables of another
// domain are deleted by the migration itself; their objects stay in a store kista no longer uses.
func oneDomain(ctx context.Context, tx *Tx) error {
	var name, domain string
	var deleting int
	err := tx.queryRow(ctx, "SELECT name, storage_domain, CASE WHEN deleting_at IS NULL THEN 0 ELSE 1 END FROM tenants "+
		"WHERE deleted_at IS NULL AND storage_domain <> ? ORDER BY name", DefaultDomain).Scan(&name, &domain, &deleting)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	// a tenant being deleted needs no fresh store: once the old binary's reaper has finished it, this
	// migration passes and deletes its leftovers
	wait := ""
	if deleting == 1 {
		wait = "; it is being deleted: upgrade once its deletion has finished, or"
	}
	return fmt.Errorf("tenant %s is on the storage domain %q, which this migration does not move to %q (spec 0053: one storage domain)%s: %w",
		name, domain, DefaultDomain, wait, ErrNotClean)
}

// cleanStore refuses a store that holds any upstream, publisher or build (spec 0053: a freshly
// bootstrapped store, its tenants and channels, passes).
func cleanStore(ctx context.Context, tx *Tx) error {
	for _, t := range [][2]string{{"upstreams", "an upstream"}, {"publishers", "a publisher"}, {"builds", "a build"}} {
		var n int
		if err := tx.queryRow(ctx, "SELECT COUNT(*) FROM "+t[0]).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("the store holds %s, which this migration does not convert (spec 0053: clean stores only): %w", t[1], ErrNotClean)
		}
	}
	return nil
}

// liftClean refuses a store a migration of spec 0053's phases 5a and 5b cannot lift (the owner's:
// clean stores only, no conversion), naming the first thing it holds: cleanStore's (an upstream, a
// publisher while that table is there, a build), or a row naming a source (a channel's rule or
// follow, a decision, a purged slot, an entry's metadata, a licence, a withdrawn version until 0070
// or a take-back from it on, download statistics of a source, a document from 0071 on and a
// document's visibility after it, a tenant's credential at 0073, which drops them). A freshly
// bootstrapped store (tenants, channels, keys, issuers, grants and groups, a tenant's client key,
// but no upstream) passes.
func liftClean(migration int) func(ctx context.Context, tx *Tx) error {
	return func(ctx context.Context, tx *Tx) error {
		held := [][2]string{{"upstreams", "an upstream"}}
		if migration <= 68 { // 0068 drops publishers
			held = append(held, [2]string{"publishers", "a publisher"})
		}
		held = append(held, [][2]string{{"builds", "a build"}, {"channel_sources", "a channel's rule"},
			{"channel_follows", "a channel's follow"}, {"decisions", "a decision"}, {"purged_slots", "a purged slot"},
			{"entry_meta", "an entry's metadata"}, {"licenses", "a licence"}}...)
		if migration <= 70 { // 0070 drops withdrawn_versions (spec 0053 phase 5b-1: taken_back)
			held = append(held, [2]string{"withdrawn_versions", "a withdrawn version"})
		} else {
			held = append(held, [2]string{"taken_back", "a take-back"})
		}
		held = append(held, [][2]string{{"download_counts WHERE source <> ''", "download counts of a source"},
			{"download_installers WHERE source <> ''", "download installers of a source"}}...)
		if migration >= 71 { // 0071 makes attachments again, a document a source's (spec 0053 phase 5b-2)
			held = append(held, [2]string{"attachments", "a document"})
		}
		if migration > 71 {
			held = append(held, [2]string{"tenant_documents", "a document's visibility"})
		}
		if migration == 73 { // 0073 drops tenant_credentials (spec 0053 phase 5b-4: credentials at the server)
			held = append(held, [2]string{"tenant_credentials", "a tenant's credential"})
		}
		for _, t := range held {
			var n int
			if err := tx.queryRow(ctx, "SELECT COUNT(*) FROM "+t[0]).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return fmt.Errorf("the store holds %s, which this migration does not convert (spec 0053: clean stores only): %w", t[1], ErrNotClean)
			}
		}
		return nil
	}
}

func loadMigrations(dialect string) ([]migration, error) {
	return parseMigrations(migrationFiles, path.Join("migrations", dialect))
}

// parseMigrations reads NNNN_name.sql files from dir: each file's statements are separated by
// "-- +statement" lines, and "-- +min_reader N" sets the level from that file on (a file without it
// keeps the previous level). Files must be numbered 1..n.
func parseMigrations(fsys fs.FS, dir string) ([]migration, error) {
	dialect := path.Base(dir)
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []migration
	minReader := 0
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("store: unexpected migration file %s/%s", dialect, e.Name())
		}
		raw, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		body := crlf.Replace(string(raw))
		v, _ := strconv.Atoi(m[1])
		if r := minReaderLine.FindStringSubmatch(body); r != nil {
			minReader, _ = strconv.Atoi(r[1])
		}
		fkOff := fkOffLine.MatchString(body)
		var stmts []string
		for _, s := range statementLine.Split(body, -1) {
			s = strings.TrimSpace(fkOffLine.ReplaceAllString(minReaderLine.ReplaceAllString(s, ""), ""))
			if s != "" {
				stmts = append(stmts, s)
			}
		}
		out = append(out, migration{version: v, name: m[2], minReader: minReader, statements: stmts, foreignKeysOff: fkOff})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("store: %s migrations are not numbered 1..n", dialect)
		}
	}
	return out, nil
}

// SchemaLevel is the newest migration this binary knows for the store's dialect.
func (s *Store) SchemaLevel() (int, error) {
	ms, err := loadMigrations(s.d.Name)
	if err != nil {
		return 0, err
	}
	return len(ms), nil
}

func (s *Store) bootstrapSQL() string {
	switch s.d.Name {
	case "sqlserver":
		// unqualified, like every other statement: it resolves in the login's default schema
		return `IF OBJECT_ID(N'schema_migrations', N'U') IS NULL
CREATE TABLE schema_migrations (
	version    int NOT NULL PRIMARY KEY,
	name       nvarchar(200) NOT NULL,
	min_reader int NOT NULL,
	applied_at datetime2(6) NOT NULL
)`
	case "postgres":
		return `CREATE TABLE IF NOT EXISTS schema_migrations (
	version int NOT NULL PRIMARY KEY, name varchar(200) NOT NULL, min_reader int NOT NULL,
	applied_at timestamptz NOT NULL)`
	}
	return `CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER NOT NULL PRIMARY KEY, name TEXT NOT NULL, min_reader INTEGER NOT NULL,
	applied_at TEXT NOT NULL)`
}

// Migrate applies pending migrations. Every run holds the migration lock first, then creates the
// bookkeeping table if needed and re-reads what is applied, so concurrent replicas never apply a
// migration twice. It refuses a database whose min_reader exceeds this binary's schema level.
func (s *Store) Migrate(ctx context.Context) error {
	ms, err := loadMigrations(s.d.Name)
	if err != nil {
		return err
	}
	for {
		next, err := s.migrateOne(ctx, ms)
		if err != nil {
			return err
		}
		if !next {
			return nil
		}
	}
}

// errMigratePath is a migration that needs the other path (with or without SQLite's foreign keys)
// than the one chosen before the lock: another process applied one in between. migrateOne chooses
// again.
var errMigratePath = errors.New("store: the next migration needs the other path")

// migrateOne applies the first pending migration in its own transaction; it reports whether one was
// applied.
func (s *Store) migrateOne(ctx context.Context, ms []migration) (bool, error) {
	for try := 0; ; try++ {
		applied, err := s.migrateOnce(ctx, ms)
		if !errors.Is(err, errMigratePath) || try == 3 {
			return applied, err
		}
	}
}

func (s *Store) migrateOnce(ctx context.Context, ms []migration) (bool, error) {
	if s.d.Name == "sqlite" {
		current, err := s.sqliteState(ctx)
		if err != nil {
			return false, err
		}
		if current < len(ms) && ms[current].foreignKeysOff {
			return s.migrateForeignKeysOff(ctx, ms)
		}
	}
	applied := false
	err := s.tx(ctx, []string{"kista/migrate"}, func(tx *Tx) error {
		var err error
		applied, err = s.applyNext(ctx, tx, ms, false)
		return err
	})
	return applied, err
}

// sqliteState makes the bookkeeping table and reads the applied level outside a transaction, to
// choose the path (with or without foreign keys). Another process migrating holds SQLite's write
// lock for a whole migration, which can outlast the busy timeout (a table rebuild under -race on a
// slow runner), so a busy database is waited for again, as a transaction's retry would.
func (s *Store) sqliteState(ctx context.Context) (int, error) {
	for try := 0; ; try++ {
		_, err := s.db.ExecContext(ctx, s.bootstrapSQL())
		if err != nil {
			err = fmt.Errorf("store: creating schema_migrations: %w", err)
		} else {
			var current int
			current, _, err = s.schemaState(ctx, s.db)
			if err == nil {
				return current, nil
			}
		}
		if !s.d.retryable(err) || try == 7 {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(try+1) * 250 * time.Millisecond):
		}
	}
}

// applyNext applies the first pending migration in tx, which holds the migration lock: it creates
// the bookkeeping table if needed and re-reads what is applied. checkKeys checks SQLite's foreign
// keys before the migration is recorded (it ran with them off).
func (s *Store) applyNext(ctx context.Context, tx *Tx, ms []migration, checkKeys bool) (bool, error) {
	if _, err := tx.tx.ExecContext(ctx, s.bootstrapSQL()); err != nil {
		return false, fmt.Errorf("store: creating schema_migrations: %w", err)
	}
	current, minReader, err := s.schemaState(ctx, tx.tx)
	if err != nil {
		return false, err
	}
	if minReader > len(ms) {
		return false, ErrSchemaTooNew
	}
	if current >= len(ms) {
		return false, nil
	}
	m := ms[current]
	if s.d.Name == "sqlite" && m.foreignKeysOff != checkKeys {
		return false, errMigratePath
	}
	if check := prechecks[m.version]; check != nil {
		if err := check(ctx, tx); err != nil {
			return false, fmt.Errorf("store: migration %04d_%s: %w", m.version, m.name, err)
		}
	}
	for i, stmt := range m.statements {
		if _, err := tx.tx.ExecContext(ctx, stmt); err != nil {
			return false, fmt.Errorf("store: migration %04d_%s, statement %d: %w", m.version, m.name, i+1, err)
		}
	}
	if checkKeys {
		// the whole database's: a violation found names its first row
		var table, parent string
		var rowid sql.NullInt64
		var fk int
		err := tx.tx.QueryRowContext(ctx, "PRAGMA foreign_key_check").Scan(&table, &rowid, &parent, &fk)
		switch {
		case err == nil:
			return false, fmt.Errorf("store: migration %04d_%s: a row of %s (rowid %d) refers to a missing row of %s",
				m.version, m.name, table, rowid.Int64, parent)
		case !errors.Is(err, sql.ErrNoRows):
			return false, err
		}
	}
	if _, err := tx.exec(ctx, "INSERT INTO schema_migrations (version, name, min_reader, applied_at) VALUES (?, ?, ?, ?)",
		m.version, m.name, m.minReader, s.d.timeArg(s.Now())); err != nil {
		return false, err
	}
	return true, nil
}

// migrateForeignKeysOff applies a SQLite migration that rebuilds a table other tables reference: on
// a connection of its own with foreign keys off (a pragma a transaction cannot change), checking them
// before it commits. The connection is never given back to the pool, whatever happens, so none
// serves later queries with foreign keys off.
func (s *Store) migrateForeignKeysOff(ctx context.Context, ms []migration) (applied bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn }) // discarded, not pooled
		_ = conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return false, err
	}
	sqlTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() {
		// a panic or an error must not leave the transaction open on the connection
		if p := recover(); p != nil {
			_ = sqlTx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = sqlTx.Rollback()
		}
	}()
	if applied, err = s.applyNext(ctx, &Tx{s: s, tx: sqlTx}, ms, true); err != nil {
		return false, err
	}
	return applied, sqlTx.Commit()
}

func (s *Store) schemaState(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (current, minReader int, err error) {
	var cur, mr sql.NullInt64
	err = q.QueryRowContext(ctx, "SELECT MAX(version), MAX(min_reader) FROM schema_migrations").Scan(&cur, &mr)
	return int(cur.Int64), int(mr.Int64), err
}

// Check verifies, without changing anything, that this binary can work with the database:
// ErrSchemaTooNew if the database needs a newer binary, ErrSchemaBehind if migrations are pending.
func (s *Store) Check(ctx context.Context) error {
	ms, err := loadMigrations(s.d.Name)
	if err != nil {
		return err
	}
	return s.checkLevel(ctx, len(ms))
}

// checkLevel is Check for a binary whose schema level is level (the migrations it knows).
func (s *Store) checkLevel(ctx context.Context, level int) error {
	current, minReader, err := s.schemaState(ctx, s.db)
	if err != nil {
		if missing, merr := s.migrationsTableMissing(ctx); merr == nil && missing {
			return ErrSchemaBehind
		}
		return fmt.Errorf("store: reading schema_migrations: %w", err)
	}
	if minReader > level {
		return ErrSchemaTooNew
	}
	if current < level {
		return ErrSchemaBehind
	}
	return nil
}

func (s *Store) migrationsTableMissing(ctx context.Context) (bool, error) {
	var q string
	switch s.d.Name {
	case "postgres":
		q = "SELECT COUNT(*) FROM pg_catalog.pg_tables WHERE tablename = 'schema_migrations' AND schemaname = ANY (current_schemas(false))"
	case "sqlserver":
		q = "SELECT CASE WHEN OBJECT_ID(N'schema_migrations', N'U') IS NULL THEN 0 ELSE 1 END"
	default:
		q = "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'"
	}
	var n int
	if err := s.db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		return false, err
	}
	return n == 0, nil
}

// Ready pings the database and checks the schema.
func (s *Store) Ready(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("store: %w", sanitize(err))
	}
	return s.Check(ctx)
}

// SchemaCurrent reports whether the database is at exactly this binary's schema level: neither
// behind nor ahead (spec 0019: an older binary never reaps a schema with tables it does not know).
func (s *Store) SchemaCurrent(ctx context.Context) (bool, error) {
	level, err := s.SchemaLevel()
	if err != nil {
		return false, err
	}
	current, _, err := s.schemaState(ctx, s.db)
	return err == nil && current == level, err
}
