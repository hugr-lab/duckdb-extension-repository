// Package storetest opens test stores on every available engine: SQLite always, PostgreSQL and SQL
// Server when KISTA_TEST_POSTGRES / KISTA_TEST_SQLSERVER name a server (a DSN without a password;
// the password comes from KISTA_TEST_POSTGRES_PASSWORD / KISTA_TEST_SQLSERVER_PASSWORD). With
// KISTA_TEST_REQUIRE_DBS=1 a missing server fails instead of skipping. KISTA_TEST_ENGINES, a
// comma-separated subset of sqlite,postgres,sqlserver, narrows the engines (CI runs one per job).
//
// Each package run creates one database per server and drops it at exit (Cleanup); tests empty the
// tables between them through Reset. A SQLite store is a file of the test's own, a copy of one
// database migrated once per package run.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Engine is one available engine. Tests using it must not call t.Parallel: they share one database
// per package run and empty it through Reset.
type Engine struct {
	Name string
	// Open opens a migrated, empty store; the test's cleanup closes it.
	Open func(t testing.TB) *store.Store
	// Fresh opens n stores (separate connection pools, like replicas) on one brand-new, unmigrated
	// database, for migration tests.
	Fresh func(t testing.TB, n int) []*store.Store
}

type server struct {
	once   sync.Once
	err    error
	dsn    string // the per-run database
	admin  string // the server's admin database DSN
	pwEnv  string
	open   func(ctx context.Context, dsn string, login store.Login) (*store.Store, error)
	create func(name string) string
	drop   func(name string) string
	dbs    []string
	mu     sync.Mutex
}

var (
	pg = &server{
		pwEnv: "KISTA_TEST_POSTGRES_PASSWORD",
		open: func(ctx context.Context, dsn string, l store.Login) (*store.Store, error) {
			return store.OpenPostgres(ctx, dsn, l, 4, nil)
		},
		create: func(n string) string { return "CREATE DATABASE " + n },
		drop:   func(n string) string { return "DROP DATABASE IF EXISTS " + n + " WITH (FORCE)" },
	}
	ms = &server{
		pwEnv: "KISTA_TEST_SQLSERVER_PASSWORD",
		open: func(ctx context.Context, dsn string, l store.Login) (*store.Store, error) {
			return store.OpenSQLServer(ctx, dsn, l, 4)
		},
		create: func(n string) string { return "CREATE DATABASE " + n },
		drop: func(n string) string {
			return "IF DB_ID('" + n + "') IS NOT NULL BEGIN ALTER DATABASE " + n +
				" SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE " + n + " END"
		},
	}
)

func randomName() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "kista_test_" + hex.EncodeToString(b)
}

// withDB returns the DSN with the database replaced.
func withDB(kind, dsn, db string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		panic(err)
	}
	if kind == "postgres" {
		u.Path = "/" + db
	} else {
		q := u.Query()
		q.Set("database", db)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func (s *server) login() store.Login { return store.PasswordLogin{Env: s.pwEnv} }

// adminDB opens the server's admin database with database/sql directly.
func (s *server) exec(kind, q string) error {
	st, err := s.open(context.Background(), s.admin, s.login())
	if err != nil {
		return err
	}
	defer st.Close()
	return store.ExecRaw(context.Background(), st, q)
}

// newDB creates a database and returns its DSN.
func (s *server) newDB(kind string) (string, error) {
	name := randomName()
	if err := s.exec(kind, s.create(name)); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.dbs = append(s.dbs, name)
	s.mu.Unlock()
	return withDB(kind, s.admin, name), nil
}

// selected reports whether KISTA_TEST_ENGINES (all when unset) names the engine.
func selected(t testing.TB, kind string) bool {
	v := os.Getenv("KISTA_TEST_ENGINES")
	if v == "" {
		return true
	}
	names := strings.Split(v, ",")
	for _, n := range names {
		if !slices.Contains([]string{"sqlite", "postgres", "sqlserver"}, n) {
			t.Fatalf("KISTA_TEST_ENGINES: unknown engine %q", n)
		}
	}
	return slices.Contains(names, kind)
}

func (s *server) engine(t testing.TB, kind, env string) (Engine, bool) {
	if !selected(t, kind) {
		return Engine{}, false
	}
	dsn := os.Getenv(env)
	if dsn == "" {
		if os.Getenv("KISTA_TEST_REQUIRE_DBS") == "1" {
			t.Fatalf("%s is not set and KISTA_TEST_REQUIRE_DBS=1", env)
		}
		return Engine{}, false
	}
	s.once.Do(func() {
		s.admin = dsn
		s.dsn, s.err = s.newDB(kind)
		if s.err != nil {
			return
		}
		st, err := s.open(context.Background(), s.dsn, s.login())
		if err != nil {
			s.err = err
			return
		}
		defer st.Close()
		s.err = st.Migrate(context.Background())
	})
	if s.err != nil {
		t.Fatalf("%s: %v", kind, s.err)
	}
	open := func(t testing.TB) *store.Store {
		t.Helper()
		st, err := s.open(context.Background(), s.dsn, s.login())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if err := Reset(context.Background(), st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	fresh := func(t testing.TB, n int) []*store.Store {
		t.Helper()
		dsn, err := s.newDB(kind)
		if err != nil {
			t.Fatal(err)
		}
		var out []*store.Store
		for i := 0; i < n; i++ {
			st, err := s.open(context.Background(), dsn, s.login())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			out = append(out, st)
		}
		return out
	}
	return Engine{Name: kind, Open: open, Fresh: fresh}, true
}

// sqliteMigrated is a migrated, empty SQLite database, made once per package run and kept in
// memory: Open copies it rather than migrating each test's store (under -race the migrations take
// seconds a store, most of a package's run).
var sqliteMigrated sqliteTemplate

type sqliteTemplate struct {
	once    sync.Once
	err     error
	db, wal []byte // the database file, and its write-ahead log if the close left one
}

// copyTo writes the migrated database at path (a new file).
func (s *sqliteTemplate) copyTo(path string) error {
	s.once.Do(func() { s.db, s.wal, s.err = migrateSQLite() })
	if s.err != nil {
		return s.err
	}
	if err := os.WriteFile(path, s.db, 0o600); err != nil {
		return err
	}
	if s.wal != nil {
		return os.WriteFile(path+"-wal", s.wal, 0o600)
	}
	return nil
}

// migrateSQLite migrates a new database in a directory of its own and reads its files back.
func migrateSQLite() (db, wal []byte, err error) {
	dir, err := os.MkdirTemp("", "kista-storetest-")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "kista.db")
	st, err := store.OpenSQLite(context.Background(), path)
	if err != nil {
		return nil, nil, err
	}
	if err := st.Migrate(context.Background()); err != nil {
		st.Close()
		return nil, nil, err
	}
	if err := st.Close(); err != nil { // the last connection's close checkpoints the log
		return nil, nil, err
	}
	if db, err = os.ReadFile(path); err != nil {
		return nil, nil, err
	}
	switch wal, err = os.ReadFile(path + "-wal"); {
	case errors.Is(err, fs.ErrNotExist) || err == nil && len(wal) == 0:
		return db, nil, nil
	case err != nil:
		return nil, nil, err
	}
	return db, wal, nil
}

func sqliteOpen(t testing.TB, path string) *store.Store {
	t.Helper()
	st, err := store.OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// SQLite opens a migrated, empty SQLite store of the test's own, a copy of the database migrated
// once per package run, whatever KISTA_TEST_ENGINES selects; the test's cleanup closes it. Tests
// that need a SQLite store rather than every engine use it instead of migrating a new database.
func SQLite(t testing.TB) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kista.db")
	if err := sqliteMigrated.copyTo(path); err != nil {
		t.Fatalf("sqlite: %v", err)
	}
	st := sqliteOpen(t, path)
	if err := st.Migrate(context.Background()); err != nil { // the copy is current: a check
		t.Fatal(err)
	}
	return st
}

// Engines returns every available engine. SQLite is always there unless KISTA_TEST_ENGINES leaves
// it out.
func Engines(t testing.TB) []Engine {
	t.Helper()
	var out []Engine
	if selected(t, "sqlite") {
		out = append(out, Engine{
			Name: "sqlite",
			Open: SQLite,
			Fresh: func(t testing.TB, n int) []*store.Store {
				path := filepath.Join(t.TempDir(), "kista.db")
				var out []*store.Store
				for i := 0; i < n; i++ {
					out = append(out, sqliteOpen(t, path))
				}
				return out
			},
		})
	}
	if e, ok := pg.engine(t, "postgres", "KISTA_TEST_POSTGRES"); ok {
		out = append(out, e)
	}
	if e, ok := ms.engine(t, "sqlserver", "KISTA_TEST_SQLSERVER"); ok {
		out = append(out, e)
	}
	if len(out) == 0 {
		t.Skip("KISTA_TEST_ENGINES selects no available engine")
	}
	return out
}

// Cleanup drops the databases created by this package run; call it from TestMain.
func Cleanup() {
	for _, s := range []*server{pg, ms} {
		for _, db := range s.dbs {
			kind := "postgres"
			if s == ms {
				kind = "sqlserver"
			}
			if err := s.exec(kind, s.drop(db)); err != nil {
				fmt.Fprintf(os.Stderr, "storetest: dropping %s: %v\n", db, err)
			}
		}
	}
}

// Reset empties every table, children first.
func Reset(ctx context.Context, st *store.Store) error {
	if err := store.ExecRaw(ctx, st, "UPDATE channels SET serving_key_id = NULL"); err != nil {
		return err
	}
	for _, table := range []string{"events", "event_pruned", "event_sinks", "download_counts", "download_installers", "usage_counts", "usage_users", "purged_slots", "license_syncs", "licenses", "upstream_names", "upstream_asks", "upstream_cells", "upstream_versions", "upstream_entries", "upstream_platforms", "upstream_keys", "upstreams", "bundle_upload_chunks", "bundle_uploads", "bundle_imports", "blocks", "attachments", "tenant_documents", "package_group_grants", "package_group_members", "package_groups", "grants", "publisher_keys", "taken_back", "entry_meta", "icon_claims", "icon_tombstones", "issuers", "tenant_audiences", "decisions", "channel_next", "retention_pins", "channel_sources", "channel_follows", "channel_info_names", "release_signatures", "releases", "build_license_keys", "builds", "key_events", "channel_keys", "tenant_credentials", "client_keys",
		"key_fingerprints", "channel_duckdb_versions", "duckdb_version_c_apis", "channels", "duckdb_versions",
		"tenant_deletions", "sources", "tenants", "blobs", "deployment", "leases", "bootstrap"} {
		if err := store.ExecRaw(ctx, st, "DELETE FROM "+table); err != nil {
			return err
		}
	}
	return nil
}
