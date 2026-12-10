// Package store keeps kista's metadata on PostgreSQL, SQL Server or SQLite (spec 0003).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Errors. Callers test with errors.Is.
var (
	ErrNotFound = errors.New("store: not found")
	ErrExists   = errors.New("store: already exists")
	ErrConflict = errors.New("store: changed concurrently")
	ErrInvalid  = errors.New("store: invalid")
	// ErrBusy is a transaction that kept meeting lock timeouts or deadlocks: nothing changed, try
	// again later. It is an ErrConflict for callers that retry either.
	ErrBusy = fmt.Errorf("store: busy: %w", ErrConflict)
)

const maxAttempts = 8

// Tx is a transaction. Its methods are the store's writes; services compose them.
type Tx struct {
	s  *Store
	tx *sql.Tx
}

func (t *Tx) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, t.s.d.rebind(q), args...)
}

func (t *Tx) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, t.s.d.rebind(q), args...)
}

// queryFn runs a query (a Store's or a Tx's), with ? placeholders: reads shared by both.
type queryFn func(ctx context.Context, q string, args ...any) (*sql.Rows, error)

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.d.rebind(q), args...)
}

func (t *Tx) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, t.s.d.rebind(q), args...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.d.rebind(q), args...)
}

// Now is the store's clock.
func (t *Tx) Now() time.Time { return t.s.Now() }

// InTx runs fn in a transaction that first takes the lock lockKey (if not empty): exclusive, or
// shared when it is made by Shared. A
// retryable engine error (deadlock, serialization, lock timeout, SQLITE_BUSY) retries the whole
// function up to 8 times with jitter, so fn must read what it needs inside the transaction. Any
// other error, ErrConflict included, rolls back and returns: a compare-and-set against a stale
// version never succeeds by repeating it.
func (s *Store) InTx(ctx context.Context, lockKey string, fn func(*Tx) error) error {
	if lockKey == "" {
		return s.tx(ctx, nil, fn)
	}
	return s.tx(ctx, []string{lockKey}, fn)
}

// InTxLocks is InTx holding several lock keys, taken in the order given: callers that take the same
// keys take them in one order (spec 0009; spec 0053 phase 5b-6: an upstream's lock, then a channel's).
// A key made by Shared is taken shared.
func (s *Store) InTxLocks(ctx context.Context, lockKeys []string, fn func(*Tx) error) error {
	return s.tx(ctx, lockKeys, fn)
}

// sharedPrefix marks a lock key taken shared (Shared).
const sharedPrefix = "shared:"

// Shared is a lock key taken shared (spec 0053 phase 5b-6, the coordinator's review of the fan-out):
// many transactions hold it at once, and the key's exclusive lock waits for them all and holds them
// back. An upstream's lock is shared by what inserts its builds or reads it to follow it (an intake,
// a placement, a passthrough channel's follow of it) and exclusive for what changes what they read
// (its changes, a take-back, a lift, its removal).
func Shared(key string) string { return sharedPrefix + key }

func (s *Store) tx(ctx context.Context, lockKeys []string, fn func(*Tx) error) error {
	if h := txHook.Load(); h != nil {
		(*h)()
	}
	var err error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			d := time.Duration(1<<min(attempt, 6))*5*time.Millisecond + time.Duration(rand.IntN(20))*time.Millisecond
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
			}
		}
		err = s.once(ctx, lockKeys, fn)
		if err == nil {
			return nil
		}
		if !s.d.retryable(err) {
			return err
		}
	}
	if s.d.retryable(err) {
		return fmt.Errorf("%w: %v", ErrBusy, err)
	}
	return err
}

func (s *Store) once(ctx context.Context, lockKeys []string, fn func(*Tx) error) (err error) {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		// a panic must not leave the transaction (and its locks) open on a pooled connection
		if p := recover(); p != nil {
			_ = sqlTx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = sqlTx.Rollback()
		}
	}()
	if err = s.d.begin(ctx, sqlTx, s.LockTimeout); err != nil {
		return err
	}
	for _, k := range lockKeys {
		key, shared := strings.CutPrefix(k, sharedPrefix)
		if err = s.d.lock(ctx, sqlTx, key, shared, s.LockTimeout); err != nil {
			return err
		}
	}
	tx := &Tx{s: s, tx: sqlTx}
	if err = fn(tx); err != nil {
		return err
	}
	return sqlTx.Commit()
}

// mapErr turns engine constraint errors into store errors.
func (s *Store) mapErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case s.d.unique(err):
		return fmt.Errorf("%w: %s", ErrExists, what)
	case s.d.foreignKey(err):
		return fmt.Errorf("%w: %s refers to something that does not exist", ErrInvalid, what)
	}
	return err
}

// NewID returns a UUIDv7 in canonical lowercase form.
func NewID() string { return uuid.Must(uuid.NewV7()).String() }

var nameRule = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var reservedNames = map[string]bool{
	"api": true, "admin": true, "healthz": true, "readyz": true, "metrics": true, "static": true, "ui": true,
}

// ValidName checks a tenant or channel name: a URL path segment [a-z0-9][a-z0-9-]{0,62}, not reserved.
func ValidName(name string) error {
	if !nameRule.MatchString(name) {
		return fmt.Errorf("%w: name %q must match [a-z0-9][a-z0-9-]{0,62}", ErrInvalid, name)
	}
	if reservedNames[name] {
		return fmt.Errorf("%w: name %q is reserved", ErrInvalid, name)
	}
	return nil
}

// reservedFirstSegments are first path segments reserved for routes a later release may add at the
// root (spec 0051, reviewed once for the major): a probe's, a container registry's, an identity
// flow's and a web bundle's. A creation rule only: ValidName takes them, so a row made before keeps
// being served, and an upstream's or a bundle's tenant of the name stays valid.
var reservedFirstSegments = map[string]bool{
	"livez": true, "v2": true, "auth": true, "oauth": true, "login": true, "assets": true,
}

// ValidNewName is ValidName for a tenant or a channel being made (spec 0051): a name a later route
// at the root may take is refused too.
func ValidNewName(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	if reservedFirstSegments[name] {
		return fmt.Errorf("%w: name %q is reserved for a route at the server's root", ErrInvalid, name)
	}
	return nil
}

var versionRule = regexp.MustCompile(`^(v\d+\.\d+\.\d+(-[a-z0-9.]+)?|[0-9a-f]{10})$`)

// ValidDuckDBVersion checks a DuckDB version name: a release tag (v2.0.0) or a 10-character source id.
func ValidDuckDBVersion(name string) error {
	if !versionRule.MatchString(name) {
		return fmt.Errorf("%w: DuckDB version %q is neither a release tag nor a 10-character source id", ErrInvalid, name)
	}
	return nil
}

// ExecRaw runs one statement outside a transaction. It exists for test fixtures (creating and
// emptying databases) and is never used by kista's own code paths.
func ExecRaw(ctx context.Context, s *Store, q string, args ...any) error {
	_, err := s.db.ExecContext(ctx, s.d.rebind(q), args...)
	return err
}

// QueryRowRaw runs one query outside a transaction and scans one row; for test fixtures only.
func QueryRowRaw(ctx context.Context, s *Store, q string, dest ...any) error {
	return s.db.QueryRowContext(ctx, s.d.rebind(q)).Scan(dest...)
}

// Backup writes a consistent copy of a SQLite store to a new file at path (VACUUM INTO), created
// with mode 0600 first; it never overwrites. Other engines use their own backups.
func (s *Store) Backup(ctx context.Context, path string) error {
	if s.d.Name != "sqlite" {
		return fmt.Errorf("%w: backup is for SQLite; use the database's own backups", ErrInvalid)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	f.Close()
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// txHook runs before every transaction begins; for tests only (spec 0019: a deletion that starts
// between a service's checks and its transaction).
var txHook atomic.Pointer[func()]

// SetTxHook sets (nil: clears) the hook every transaction runs before it begins; for tests only.
func SetTxHook(f func()) {
	if f == nil {
		txHook.Store(nil)
		return
	}
	txHook.Store(&f)
}

// CountQueries makes the store count every statement it sends into n, until it is closed; for
// tests only (spec 0041: a read whose statements do not grow with its rows). Call it before the
// store is used concurrently.
func CountQueries(s *Store, n *atomic.Int64) {
	d := *s.d
	rebind := d.rebind
	d.rebind = func(q string) string {
		n.Add(1)
		return rebind(q)
	}
	s.d = &d
}

// TimeArg is a timestamp argument in the store's dialect; for test fixtures only.
func TimeArg(s *Store, t time.Time) any { return s.d.timeArg(t) }

// Tables lists the database's tables (spec 0019's completeness test).
func Tables(ctx context.Context, s *Store) ([]string, error) {
	q := "SELECT name FROM sqlite_master WHERE type = 'table'"
	switch s.d.Name {
	case "postgres":
		q = "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'"
	case "sqlserver":
		q = "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_TYPE = 'BASE TABLE'"
	}
	return s.ids(ctx, q)
}

// CountRaw counts the rows matching a condition; for tests only.
func CountRaw(ctx context.Context, s *Store, table, where string, args ...any) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM "+table+" WHERE "+where), args...).Scan(&n)
	return n, err
}
