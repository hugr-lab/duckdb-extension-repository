package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0067 (spec 0053 phase 5a-2) on a level-66 store: the default domain's pin moves into
// deployment (the row inserted when there is none, dated as the pin), storage_domains and a tenant's
// domain go, and so do the limits bytes, upstreams and publishers, channels staying; a deleted
// tenant of another domain passes. A store with a tenant that is not deleted on another domain, or a
// blob row of another domain, is refused ("start from a fresh store") with nothing applied. A
// level-66 binary no longer runs here (min_reader 67).
func TestMigrationOneStorageDomain(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		storeID := strings.Repeat("a", 64)
		level66 := func(t *testing.T, deployment bool) *store.Store {
			t.Helper()
			s := e.Fresh(t, 1)[0]
			if err := store.MigrateTo(ctx, s, 66); err != nil {
				t.Fatal(err)
			}
			at := store.TimeArg(s, now)
			rows := [][]any{
				{"INSERT INTO tenants (id, name, display_name, state, created_at, version, limit_bytes, limit_channels, limit_upstreams, limit_publishers) " +
					"VALUES (?, 'acme', '', 'active', ?, 1, 1073741824, 5, 3, 2)", id("t"), at},
				{"INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version, deleting_at, deleted_at) " +
					"VALUES (?, 'gone', '', 'suspended', 'eu', ?, 1, ?, ?)", id("g"), at, at, at},
				{"INSERT INTO storage_domains (name, kind, store_id, created_at) VALUES ('default', 'fs', ?, ?)", storeID, at},
				{"INSERT INTO storage_domains (name, kind, store_id, created_at) VALUES ('eu', 's3', ?, ?)", strings.Repeat("b", 64), at},
			}
			if deployment {
				rows = append(rows, []any{"INSERT INTO deployment (one, id, created_at) VALUES (1, ?, ?)", id("d"), at})
			}
			for _, q := range rows {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			return s
		}
		pin := func(t *testing.T, s *store.Store) (string, store.BlobPin) {
			t.Helper()
			var d string
			var p store.BlobPin
			if err := s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				if d, err = tx.DeploymentID(ctx); err != nil {
					return err
				}
				p, err = tx.GetBlobPin(ctx)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return d, p
		}

		s := level66(t, true)
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if d, p := pin(t, s); d != id("d") || p != (store.BlobPin{Kind: "fs", StoreID: storeID}) {
			t.Fatalf("the pin in deployment: %s %+v", d, p)
		}
		tables, err := store.Tables(ctx, s)
		if err != nil || slices.Contains(tables, "storage_domains") {
			t.Fatalf("storage_domains stays: %v %v", tables, err)
		}
		for _, col := range []string{"storage_domain", "limit_bytes", "limit_upstreams", "limit_publishers"} {
			var n int
			if err := store.QueryRowRaw(ctx, s, "SELECT COUNT("+col+") FROM tenants", &n); err == nil {
				t.Errorf("tenants.%s stays", col)
			}
		}
		if tn, err := s.GetTenant(ctx, "acme"); err != nil || tn.Limits != (store.Limits{Channels: 5}) {
			t.Fatalf("the channels limit: %+v %v", tn.Limits, err)
		}
		if gone, err := s.GetTenantAny(ctx, "gone"); err != nil || gone.DeletedAt.IsZero() {
			t.Fatalf("the deleted tenant: %+v %v", gone, err)
		}
		if err := store.CheckAs(ctx, s, 66); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-66 binary: %v", err)
		}

		// a pin without a deployment row: the row is made with it
		s = level66(t, false)
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if d, p := pin(t, s); d == "" || p.StoreID != storeID {
			t.Fatalf("the deployment row made with the pin: %q %+v", d, p)
		}

		// refused, nothing applied: a live tenant on another domain, a blob row of another domain
		for what, seed := range map[string]string{
			"a tenant": "INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version) " +
				"VALUES ('e0000000-0000-0000-0000-000000000000', 'eu-co', '', 'active', 'eu', ?, 1)",
			"blobs rows": "INSERT INTO blobs (domain, body_hash, stream_hash, body_len, body_crc32, stream_len, stream_chunks, created_at, committed_at) " +
				"VALUES ('eu', '" + strings.Repeat("c", 64) + "', '" + strings.Repeat("d", 64) + "', 1, 1, 1, ?, ?, ?)",
		} {
			s := level66(t, true)
			at := store.TimeArg(s, now)
			args := []any{at}
			if what == "blobs rows" {
				args = []any{make([]byte, 32), at, at}
			}
			if err := store.ExecRaw(ctx, s, seed, args...); err != nil {
				t.Fatal(err)
			}
			err := s.Migrate(ctx)
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0067_one_storage_domain") ||
				!strings.Contains(err.Error(), what) || !strings.HasSuffix(err.Error(), "start from a fresh store") {
				t.Fatalf("a store holding %s of another domain: %v", what, err)
			}
			if err := store.CheckAs(ctx, s, 66); err != nil {
				t.Fatalf("%s: applied: %v", what, err)
			}
		}
	})
}
