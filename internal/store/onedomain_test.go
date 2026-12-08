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
// deployment, storage_domains and a tenant's domain go, and so do the limits bytes, upstreams and
// publishers, channels staying; a deleted tenant of another domain passes, its leftovers in the five
// blob tables deleted and the default domain's rows kept. A store with a tenant on another domain
// that is live, suspended or being deleted is refused ("start from a fresh store"), the error naming
// the tenant and its domain, with nothing applied. A level-66 binary no longer runs here (min_reader
// 67).
func TestMigrationOneStorageDomain(t *testing.T) {
	tables := []string{"blobs", "blob_claims", "blob_tombstones", "icon_claims", "icon_tombstones"}
	each(t, func(t *testing.T, e storetest.Engine) {
		now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		storeID := strings.Repeat("a", 64)
		level66 := func(t *testing.T) *store.Store {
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
				{"INSERT INTO deployment (one, id, created_at) VALUES (1, ?, ?)", id("d"), at},
				{"INSERT INTO storage_domains (name, kind, store_id, created_at) VALUES ('default', 'fs', ?, ?)", storeID, at},
				{"INSERT INTO storage_domains (name, kind, store_id, created_at) VALUES ('eu', 's3', ?, ?)", strings.Repeat("b", 64), at},
			}
			// a row of each blob table in each domain
			for _, domain := range []string{store.DefaultDomain, "eu"} {
				h := strings.Repeat("c", 64)
				rows = append(rows,
					[]any{"INSERT INTO blobs (domain, body_hash, stream_hash, body_len, body_crc32, stream_len, stream_chunks, created_at, committed_at) " +
						"VALUES (?, ?, ?, 1, 1, 1, ?, ?, ?)", domain, h, h, make([]byte, 32), at, at},
					[]any{"INSERT INTO blob_claims (domain, stream_hash, claim_id, expires_at) VALUES (?, ?, 'c1', ?)", domain, h, at},
					[]any{"INSERT INTO blob_tombstones (domain, stream_hash, since, state) VALUES (?, ?, ?, 'marked')", domain, h, at},
					[]any{"INSERT INTO icon_claims (domain, sha256, claim_id, expires_at) VALUES (?, ?, 'c1', ?)", domain, h, at},
					[]any{"INSERT INTO icon_tombstones (domain, sha256, since, state) VALUES (?, ?, ?, 'marked')", domain, h, at})
			}
			for _, q := range rows {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			return s
		}

		s := level66(t)
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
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
		if d != id("d") || p != (store.BlobPin{Kind: "fs", StoreID: storeID}) {
			t.Fatalf("the pin in deployment: %s %+v", d, p)
		}
		all, err := store.Tables(ctx, s)
		if err != nil || slices.Contains(all, "storage_domains") {
			t.Fatalf("storage_domains stays: %v %v", all, err)
		}
		for _, col := range []string{"storage_domain", "limit_bytes", "limit_upstreams", "limit_publishers"} {
			var n int
			if err := store.QueryRowRaw(ctx, s, "SELECT COUNT("+col+") FROM tenants", &n); err == nil {
				t.Errorf("tenants.%s stays", col)
			}
		}
		for _, table := range tables {
			var n, other int
			if err := store.QueryRowRaw(ctx, s, "SELECT COUNT(*) FROM "+table, &n); err != nil {
				t.Fatal(err)
			}
			if err := store.QueryRowRaw(ctx, s, "SELECT COUNT(*) FROM "+table+" WHERE domain <> 'default'", &other); err != nil {
				t.Fatal(err)
			}
			if n != 1 || other != 0 {
				t.Errorf("%s: %d rows, %d of another domain; want the default domain's row only", table, n, other)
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

		// refused, nothing applied: a tenant on another domain that is live, suspended or being deleted
		for state, seed := range map[string]string{
			"live": "INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version) " +
				"VALUES ('e0000000-0000-0000-0000-000000000000', 'eu-live', '', 'active', 'eu', ?, 1)",
			"suspended": "INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version, suspended_at) " +
				"VALUES ('e0000000-0000-0000-0000-000000000000', 'eu-suspended', '', 'suspended', 'eu', ?, 1, ?)",
			"deleting": "INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version, suspended_at, deleting_at) " +
				"VALUES ('e0000000-0000-0000-0000-000000000000', 'eu-deleting', '', 'suspended', 'eu', ?, 1, ?, ?)",
		} {
			s := level66(t)
			at := store.TimeArg(s, now)
			args := []any{at}
			for range strings.Count(seed, "?") - 1 {
				args = append(args, at)
			}
			if err := store.ExecRaw(ctx, s, seed, args...); err != nil {
				t.Fatal(err)
			}
			err := s.Migrate(ctx)
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0067_one_storage_domain") ||
				!strings.Contains(err.Error(), `tenant eu-`+state+` is on the storage domain "eu"`) ||
				!strings.HasSuffix(err.Error(), "start from a fresh store") {
				t.Fatalf("a %s tenant on another domain: %v", state, err)
			}
			if waits := strings.Contains(err.Error(), "upgrade once its deletion has finished"); waits != (state == "deleting") {
				t.Fatalf("a %s tenant: the wait for its deletion told: %v", state, err)
			}
			if err := store.CheckAs(ctx, s, 66); err != nil {
				t.Fatalf("%s: applied: %v", state, err)
			}
			var n int
			if err := store.QueryRowRaw(ctx, s, "SELECT COUNT(*) FROM blobs WHERE domain = 'eu'", &n); err != nil || n != 1 {
				t.Fatalf("%s: the other domain's rows deleted: %d %v", state, n, err)
			}
		}
	})
}
