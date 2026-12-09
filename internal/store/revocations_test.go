package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0048 (spec 0039) needs a reader at 48: a level-47 binary would take a body an upstream
// blocked from that upstream again.
func TestMigrationRevocations(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 47); err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 48 AND min_reader = 48"); err != nil || n != 1 {
			t.Fatalf("migration 0048 needs a reader at 48: %d %v", n, err)
		}
		if err := store.CheckAs(ctx, s, 47); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-47 binary on a level-48 database: %v", err)
		}
	})
}

// A reason is cleaned, never refused: printable, at most 400 bytes, cut at a rune.
func TestCleanReason(t *testing.T) {
	for in, want := range map[string]string{
		"CVE-2026\x00-1\n":       "CVE-2026 -1 ",
		strings.Repeat("é", 300): strings.Repeat("é", 200),
		"\xffbad":                " bad",
	} {
		if got := store.CleanReason(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
