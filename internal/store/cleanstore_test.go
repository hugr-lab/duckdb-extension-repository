package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 4a: migration 0064, the first that changes meaning, refuses a store that holds any
// upstream, publisher or build ("start from a fresh store") and applies nothing; a freshly
// bootstrapped store, its tenants, channels and keys, passes.
func TestMigrationCleanStore(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		for _, c := range []struct {
			what string
			seed func(tx *store.Tx, tn store.Tenant, ch store.Channel) error
		}{
			{"", nil},
			{"an upstream", func(tx *store.Tx, tn store.Tenant, ch store.Channel) error {
				u := store.Upstream{TenantID: tn.ID, Name: "core", Kind: store.UpstreamCore, ChannelID: ch.ID, Mode: store.ModeMirror,
					FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
				return tx.InsertUpstream(ctx, &u)
			}},
			{"a publisher", func(tx *store.Tx, tn store.Tenant, _ store.Channel) error {
				return tx.InsertPublisher(ctx, &store.Publisher{TenantID: tn.ID, Name: "ci"})
			}},
			{"a build", func(tx *store.Tx, tn store.Tenant, _ store.Channel) error {
				b := cppBuild(tn, "acl", "1.0", "a")
				b.Source = store.SourceTenant
				return tx.FindOrInsertBuild(ctx, &b)
			}},
		} {
			s := e.Fresh(t, 1)[0]
			if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
				t.Fatal(err)
			}
			tn, ch := fixture(t, s)
			addKey(t, s, ch, "sha256:"+strings.Repeat("a", 64), store.KeyActive)
			if c.seed != nil {
				inTx(t, s, func(tx *store.Tx) error { return c.seed(tx, tn, ch) })
			}
			err := s.Migrate(ctx)
			if c.seed == nil {
				if err != nil {
					t.Fatalf("a bootstrapped store: %v", err)
				}
				if err := s.Check(ctx); err != nil {
					t.Fatalf("after the migrations: %v", err)
				}
				continue
			}
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0064_rules_and_follows") ||
				!strings.Contains(err.Error(), "holds "+c.what) || !strings.HasSuffix(err.Error(), "start from a fresh store") {
				t.Fatalf("a store holding %s: %v", c.what, err)
			}
			if err := store.CheckAs(ctx, s, store.LastBeforeClean); err != nil {
				t.Fatalf("a store holding %s after the refusal: %v", c.what, err)
			}
			if err := s.Check(ctx); !errors.Is(err, store.ErrSchemaBehind) {
				t.Fatalf("a store holding %s applied migration 0064: %v", c.what, err)
			}
		}
	})
}
