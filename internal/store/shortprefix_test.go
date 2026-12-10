package store_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0076 and the short-prefix mark (spec 0051) on every dialect. The migration is additive:
// a level-75 binary keeps running here (min_reader stays 75) and a tenant's mark starts empty. The
// mark is set once, on the default tenant's live row; another row marked refuses it, naming that
// tenant, with nothing written; a tenant whose deletion started is not marked.
func TestShortPrefixMark(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s, at, id := level67(t, e) // acme, a bootstrapped tenant
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 75); err != nil {
			t.Fatalf("a level-75 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 76 AND min_reader = 75"); err != nil || n != 1 {
			t.Fatalf("migration 0076 keeps min_reader: %d %v", n, err)
		}
		acme, err := s.GetTenant(ctx, "acme")
		if err != nil || !acme.ShortPrefixAt.IsZero() {
			t.Fatalf("acme before: %+v %v", acme, err)
		}
		// a deleting tenant and a tenant not made yet: nothing marked
		if err := store.ExecRaw(ctx, s, "INSERT INTO tenants (id, name, display_name, state, created_at, version, deleting_at) "+
			"VALUES (?, 'gone', '', 'suspended', ?, 1, ?)", id("g"), at, at); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"gone", "main"} {
			if _, err := s.MarkShortPrefix(ctx, name); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if n, err := store.CountRaw(ctx, s, "tenants", "short_prefix_at IS NOT NULL"); err != nil || n != 0 {
			t.Fatalf("marked: %d %v", n, err)
		}
		// acme marked, once: the second start keeps the first time
		if _, err := s.MarkShortPrefix(ctx, "acme"); err != nil {
			t.Fatal(err)
		}
		first, err := s.GetTenant(ctx, "acme")
		if err != nil || first.ShortPrefixAt.IsZero() {
			t.Fatalf("acme marked: %+v %v", first, err)
		}
		if _, err := s.MarkShortPrefix(ctx, "acme"); err != nil {
			t.Fatal(err)
		}
		if again, _ := s.GetTenant(ctx, "acme"); !again.ShortPrefixAt.Equal(first.ShortPrefixAt) {
			t.Fatalf("marked again: %v, first %v", again.ShortPrefixAt, first.ShortPrefixAt)
		}
		// a server of another tenant: refused, naming acme, nothing written
		if err := store.ExecRaw(ctx, s, "INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'main', '', 'active', ?, 1)",
			id("m"), at); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MarkShortPrefix(ctx, "main"); !errors.Is(err, store.ErrShortPrefix) || !strings.Contains(err.Error(), "tenant acme") {
			t.Fatalf("another tenant marked: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "tenants", "short_prefix_at IS NOT NULL"); err != nil || n != 1 {
			t.Fatalf("marked after the refusal: %d %v", n, err)
		}
		// a tenant row's name, a deleting one's too
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			for name, want := range map[string]bool{"acme": true, "gone": true, "main": true, "prod": false} {
				if held, err := tx.TenantNamed(ctx, name); err != nil || held != want {
					t.Errorf("TenantNamed(%s) = %v %v", name, held, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// Spec 0051: the words a later route at the root may take are refused for a tenant or a channel the
// store makes, and ValidName still takes them (a row made before keeps being read and served).
func TestNewNameRule(t *testing.T) {
	s := storetest.SQLite(t)
	tn, _ := fixture(t, s)
	for _, w := range []string{"livez", "v2", "auth", "oauth", "login", "assets"} {
		if store.ValidName(w) != nil || !errors.Is(store.ValidNewName(w), store.ErrInvalid) {
			t.Fatalf("%s: ValidName %v, ValidNewName %v", w, store.ValidName(w), store.ValidNewName(w))
		}
		err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateTenant(ctx, &store.Tenant{Name: w}) })
		if !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a tenant %s: %v", w, err)
		}
		err = s.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.CreateChannel(ctx, &store.Channel{TenantID: tn.ID, Name: w, Kind: store.ChannelSigned})
		})
		if !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a channel %s: %v", w, err)
		}
	}
	for _, ok := range []string{"t", "server", "0123456789", "default", "main", "prod"} {
		if err := store.ValidNewName(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// Spec 0051's lock on every dialect: eight servers of eight tenants marking at once, five times, mark
// one row; the seven others are refused (ErrShortPrefix) with nothing written (the reviewer's probe:
// without the lock two marks pass).
func TestShortPrefixMarkConcurrent(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		for round := range 5 {
			s := e.Open(t)
			const n = 8
			for i := range n {
				if err := s.InTx(ctx, "", func(tx *store.Tx) error {
					return tx.CreateTenant(ctx, &store.Tenant{Name: fmt.Sprintf("t%d", i)})
				}); err != nil {
					t.Fatal(err)
				}
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			errs := make([]error, n)
			for i := range n {
				wg.Go(func() {
					<-start
					_, errs[i] = s.MarkShortPrefix(ctx, fmt.Sprintf("t%d", i))
				})
			}
			close(start)
			wg.Wait()
			ok, refused := 0, 0
			for _, err := range errs {
				switch {
				case err == nil:
					ok++
				case errors.Is(err, store.ErrShortPrefix):
					refused++
				default:
					t.Fatalf("round %d: %v", round, err)
				}
			}
			if m, err := store.CountRaw(ctx, s, "tenants", "short_prefix_at IS NOT NULL"); err != nil || m != 1 || ok != 1 || refused != n-1 {
				t.Fatalf("round %d: marked %d, ok %d, refused %d, %v", round, m, ok, refused, err)
			}
		}
	})
}

// Spec 0051 on every dialect: no tenant is made with the name of a channel of the tenant holding the
// short-prefix mark (<public_url>/<name> is that channel for good); a channel of a tenant that holds
// nothing, or a name no such channel has, is no conflict.
func TestShortPrefixChannelName(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		mk := func(name string) error {
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateTenant(ctx, &store.Tenant{Name: name}) })
		}
		channel := func(tenant, name string) {
			t.Helper()
			tn, err := s.GetTenant(ctx, tenant)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.CreateChannel(ctx, &store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned})
			}); err != nil {
				t.Fatal(err)
			}
		}
		for _, n := range []string{"main", "acme"} {
			if err := mk(n); err != nil {
				t.Fatal(err)
			}
		}
		channel("main", "prod")
		channel("acme", "beta")
		if err := mk("prod"); err != nil {
			t.Fatalf("before the mark: %v", err)
		}
		if _, err := s.MarkShortPrefix(ctx, "main"); err != nil {
			t.Fatal(err)
		}
		channel("main", "stage")
		if err := mk("stage"); !errors.Is(err, store.ErrShortPrefix) || !strings.Contains(err.Error(), "a channel of tenant main") {
			t.Fatalf("a tenant named as the holder's channel: %v", err)
		}
		if err := mk("beta"); err != nil {
			t.Fatalf("a channel of a tenant that holds nothing: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			for name, want := range map[string]string{"stage": "main", "beta": "", "nothing": ""} {
				if holder, err := tx.ShortPrefixChannel(ctx, name); err != nil || holder != want {
					t.Errorf("ShortPrefixChannel(%s) = %q %v", name, holder, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
