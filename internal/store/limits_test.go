package store_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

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
