package store_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0047 (spec 0038) on a level-46 database: a build's body_len is filled from its blob (none
// without one), every tenant has no limits of its own, and a level-46 binary no longer runs here.
func TestMigrationTenantLimits(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 46); err != nil {
			t.Fatal(err)
		}
		now := store.TimeArg(s, time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC))
		const tid = "t0000000-0000-0000-0000-000000000000"
		blob := blobRec("a", "1", 2<<20)
		if err := putBlob(t, s, &blob); err != nil {
			t.Fatal(err)
		}
		build := func(id, hash string) []any {
			return []any{"INSERT INTO builds (id, tenant_id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
				"created_at, created_by, checked) VALUES (?, ?, 'tenant', ?, '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, 'admin', ?, 'os:1:t', ?)",
				id, tid, "ext" + id[:1], strings.Repeat(hash, 64), now, true}
		}
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, storage_domain, created_at, version) VALUES (?, 'acme', '', 'active', 'default', ?, 1)", tid, now},
			build("a0000000-0000-0000-0000-000000000000", "a"),
			build("b0000000-0000-0000-0000-000000000000", "b"), // its blob is gone
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 47 AND min_reader = 47"); err != nil || n != 1 {
			t.Fatalf("migration 0047 needs a reader at 47: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "builds", "body_len = 3145728"); err != nil || n != 1 {
			t.Fatalf("the filled length: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "builds", "body_len IS NULL"); err != nil || n != 1 {
			t.Fatalf("a build without its blob: %d %v", n, err)
		}
		if tn, err := s.GetTenant(ctx, "acme"); err != nil || tn.Limits != store.DefaultLimits() {
			t.Fatalf("no limits of its own: %+v %v", tn.Limits, err)
		}
		if err := store.CheckAs(ctx, s, 46); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-46 binary on a level-47 database: %v", err)
		}
	})
}

// Spec 0038: a tenant's own value of its limit round-trips (default, unlimited, 0, a value), applies
// over the server's default, and refuses growth past it with a LimitError (the limit before the
// ceiling); a call WithoutLimits is never refused (spec 0053 phase 5a-2: channels is the one limit).
func TestTenantLimits(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		set := func(l map[string]int64) {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error {
				cur, err := tx.GetTenantForUpdate(ctx, "acme")
				if err != nil {
					return err
				}
				return tx.SetTenantLimits(ctx, &cur, l)
			})
		}
		set(map[string]int64{store.LimitChannels: 0})
		got, err := s.GetTenant(ctx, "acme")
		if err != nil || got.Limits != (store.Limits{Channels: 0}) {
			t.Fatalf("stored: %+v %v", got.Limits, err)
		}
		s.LimitDefaults = store.Limits{Channels: 7}
		if in := s.Effective(got.Limits); in != (store.Limits{Channels: 0}) {
			t.Fatalf("in force: %+v", in)
		}
		if in := s.Effective(store.DefaultLimits()); in != (store.Limits{Channels: 7}) {
			t.Fatalf("the default in force: %+v", in)
		}
		s.LimitDefaults = store.UnlimitedLimits()
		if in := s.Effective(store.DefaultLimits()); in != (store.Limits{Channels: 1000}) {
			t.Fatalf("the defaults' unlimited: %+v", in)
		}
		for _, bad := range []struct {
			n string
			v int64
		}{{store.LimitChannels, 1001}, {store.LimitChannels, -3}, {"bytes", 1}, {"upstreams", 1}, {"publishers", 1}} {
			if err := store.ValidLimit(bad.n, bad.v); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s %d: %v", bad.n, bad.v, err)
			}
		}

		// channels: none at all, then the limit; a NoLimits transaction past it
		channel := func(name string, lifted bool) error {
			c := store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned}
			cx := ctx
			if lifted {
				cx = store.WithoutLimits(ctx)
			}
			return s.InTenantTxForUpdate(cx, tn.ID, nil, func(tx *store.Tx) error { return tx.CreateChannel(cx, &c) })
		}
		var le *store.LimitError
		if err := channel("dev", false); !errors.As(err, &le) || le.Limit != store.LimitChannels || le.AtCeiling {
			t.Fatalf("a channel past 0: %v", err)
		}
		set(map[string]int64{store.LimitChannels: 2})
		if err := channel("dev", false); err != nil {
			t.Fatal(err)
		}
		if err := channel("qa", false); !errors.Is(err, store.ErrTenantLimit) {
			t.Fatalf("a channel past 2: %v", err)
		}
		// a name held already is that at the limit too, not the limit
		if err := channel("dev", false); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a channel held already, at the limit: %v", err)
		}
		if err := channel("qa", true); err != nil {
			t.Fatalf("the bootstrap's channel: %v", err)
		}
		set(map[string]int64{store.LimitChannels: store.LimitUnlimited})
		if err := channel("ops", false); err != nil {
			t.Fatal(err)
		}
	})
}

// Spec 0038: inserts at once at the last place: exactly one passes, on one store or two (replicas);
// a lowering change racing an insert leaves no more than the limit unless the insert committed first.
func TestTenantLimitsConcurrent(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		stores := e.Fresh(t, 2)
		for _, s := range stores {
			if err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}
		s := stores[0]
		tn, _ := fixture(t, s)
		set := func(l map[string]int64) {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error {
				cur, err := tx.GetTenantForUpdate(ctx, "acme")
				if err != nil {
					return err
				}
				return tx.SetTenantLimits(ctx, &cur, l)
			})
		}
		race := func(n int, f func(i int) error) (ok, refused int) {
			t.Helper()
			var mu sync.Mutex
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := f(i)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil:
						ok++
					case errors.Is(err, store.ErrTenantLimit):
						refused++
					default:
						t.Errorf("%d: %v", i, err)
					}
				}()
			}
			wg.Wait()
			return ok, refused
		}
		set(map[string]int64{store.LimitChannels: 2})
		if ok, refused := race(2, func(i int) error {
			c := store.Channel{TenantID: tn.ID, Name: []string{"dev", "qa"}[i], Kind: store.ChannelSigned}
			return stores[i].InTenantTxForUpdate(ctx, tn.ID, nil, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &c) })
		}); ok != 1 || refused != 1 {
			t.Fatalf("channels at the last place: %d passed, %d refused", ok, refused)
		}
		// a lowering change racing an insert: never more than the new limit, unless the insert came first
		set(map[string]int64{store.LimitChannels: store.LimitUnlimited})
		var inserted bool
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			err := stores[1].InTx(ctx, "", func(tx *store.Tx) error {
				cur, err := tx.GetTenantForUpdate(ctx, "acme")
				if err != nil {
					return err
				}
				return tx.SetTenantLimits(ctx, &cur, map[string]int64{store.LimitChannels: 2})
			})
			if err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			c := store.Channel{TenantID: tn.ID, Name: "late", Kind: store.ChannelSigned}
			err := s.InTenantTxForUpdate(ctx, tn.ID, nil, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &c) })
			if err != nil && !errors.Is(err, store.ErrTenantLimit) {
				t.Error(err)
			}
			inserted = err == nil
		}()
		wg.Wait()
		u, err := s.TenantUsage(ctx, tn.ID)
		if err != nil || inserted != (u.Channels == 3) || u.Channels > 3 {
			t.Fatalf("channels after the race: %d (inserted %v) %v", u.Channels, inserted, err)
		}
	})
}
