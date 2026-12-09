package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0038, amended 2026-10-31: the ceilings in force are the configuration's (SetCeilings), not
// constants. A lower channels ceiling refuses the next channel at it (a limit at its ceiling); a
// tenant value above it is invalid; the defaults' unlimited is that ceiling; the longest hold
// follows too. Not parallel: the ceilings are the process's.
func TestConfiguredCeilings(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s) // one channel: prod
		// a value stored under the old ceiling: capped by the lowered one
		inTx(t, s, func(tx *store.Tx) error {
			cur, err := tx.GetTenantForUpdate(ctx, "acme")
			if err != nil {
				return err
			}
			return tx.SetTenantLimits(ctx, &cur, map[string]int64{store.LimitChannels: 500})
		})
		c := store.DefaultCeilings()
		c.Channels, c.MaxHold = 2, time.Hour
		prev := store.CurrentCeilings()
		t.Cleanup(func() { store.SetCeilings(prev) })
		store.SetCeilings(c)
		if store.CurrentCeilings() != c {
			t.Fatalf("in force: %+v", store.CurrentCeilings())
		}
		channel := func(name string) error {
			ch := store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned}
			return s.InTenantTxForUpdate(ctx, tn.ID, nil, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &ch) })
		}
		if err := channel("dev"); err != nil {
			t.Fatal(err)
		}
		var le *store.LimitError
		if err := channel("qa"); !errors.As(err, &le) || le.Limit != store.LimitChannels || !le.AtCeiling {
			t.Fatalf("a channel past the configured ceiling, the stored 500 capped: %v", err)
		}
		got, err := s.GetTenant(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		if in := s.Effective(got.Limits); in.Channels != 2 {
			t.Fatalf("a stored value above the ceiling is capped: %+v", in)
		}
		if err := store.ValidLimit(store.LimitChannels, 3); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a limit above the ceiling: %v", err)
		}
		if in := s.Effective(store.DefaultLimits()); in.Channels != 2 {
			t.Fatalf("unlimited is the ceiling: %+v", in)
		}
		if err := store.ValidHold(2 * time.Hour); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a hold past the configured longest: %v", err)
		}
		if err := (store.Ceilings{}).Check(); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("zero ceilings: %v", err)
		}
	})
}

// initialCeilings are the ceilings in force before any test sets them: the package's own.
var initialCeilings = store.CurrentCeilings()

// The ceilings in force before a configuration sets them are DefaultCeilings (spec 0053 phase 5a-3,
// post-PR review: a default changed in one place and not the other is a ceiling that differs by
// whether the configuration was applied).
func TestCeilingsInForceAreTheDefaults(t *testing.T) {
	if initialCeilings != store.DefaultCeilings() {
		t.Fatalf("in force at start: %+v\nthe defaults: %+v", initialCeilings, store.DefaultCeilings())
	}
	if d := store.DefaultCeilings(); d.PublisherKeys != 100 {
		t.Fatalf("limits.ceilings.publisher_keys by default: %d", d.PublisherKeys)
	}
}
