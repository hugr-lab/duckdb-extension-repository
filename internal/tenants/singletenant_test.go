package tenants_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0051's names, on every engine: a single-tenant server makes one tenant, never deletes it while
// it is the default, and makes no channel with a tenant row's name (a tombstone's too); the words a
// later route at the root may take are refused for a new tenant or channel on any server, and a row
// made before with such a name keeps being valid where a name is read (an upstream's, a plan's
// tenant), as it keeps being served (the serve package's route tests).
func TestSingleTenantNames(t *testing.T) {
	ctx := context.Background()
	admin := authz.Actor{Kind: authz.ActorOS, ID: "1:t"}
	refusal := func(t *testing.T, err error, want string) {
		t.Helper()
		var rf *tenants.Refusal
		if !errors.As(err, &rf) || !strings.Contains(rf.Reason, want) {
			t.Fatalf("want a refusal %q, got %v", want, err)
		}
	}
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			st := e.Open(t)
			single := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}, DefaultTenant: "main"}
			multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
			// one tenant
			_, err := single.CreateTenant(ctx, admin, "acme", "")
			refusal(t, err, "single-tenant: its one tenant is main (serve.default_tenant)")
			if _, err := single.CreateTenant(ctx, admin, "main", "Main"); err != nil {
				t.Fatal(err)
			}
			// a tombstone, made as a multi-tenant server would have: suspended, then deleted
			gone, err := multi.CreateTenant(ctx, admin, "gone", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := multi.SetTenantState(ctx, admin, "gone", store.TenantSuspended, gone.Version); err != nil {
				t.Fatal(err)
			}
			if _, _, err := multi.Delete(ctx, admin, "gone", 0, -time.Hour); err != nil {
				t.Fatal(err)
			}
			// no channel named as a tenant: the tombstone's name, the tenant's own; a passthrough
			// channel neither
			u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, FetchMode: store.FetchEager,
				Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) }); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"gone", "main"} {
				_, err := single.CreateChannel(ctx, admin, "main", name, store.ChannelSigned, "")
				refusal(t, err, "the name is a tenant's")
				_, err = single.CreatePassthrough(ctx, admin, "main", name, "core")
				refusal(t, err, "the name is a tenant's")
			}
			if _, err := single.CreatePassthrough(ctx, admin, "main", "mirror", "core"); err != nil {
				t.Fatal(err)
			}
			if _, err := single.CreateChannel(ctx, admin, "main", "prod", store.ChannelSigned, ""); err != nil {
				t.Fatal(err)
			}
			// a multi-tenant server has no such rule
			if _, err := multi.CreateChannel(ctx, admin, "main", "gone", store.ChannelSigned, ""); err != nil {
				t.Fatal(err)
			}
			// the default tenant is not deleted while it is the default
			mt, err := st.GetTenant(ctx, "main")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := multi.SetTenantState(ctx, admin, "main", store.TenantSuspended, mt.Version); err != nil {
				t.Fatal(err)
			}
			_, _, err = single.Delete(ctx, admin, "main", 0, -time.Hour)
			refusal(t, err, "it is not deleted while it is the default")
			// the root's words: creation rules on any server
			for _, w := range []string{"livez", "v2", "auth", "oauth", "login", "assets"} {
				for _, svc := range []*tenants.Service{single, multi} {
					if _, err := svc.CreateChannel(ctx, admin, "main", w, store.ChannelSigned, ""); !errors.Is(err, store.ErrInvalid) {
						t.Fatalf("a channel %s: %v", w, err)
					}
				}
				if _, err := multi.CreateTenant(ctx, admin, w, ""); !errors.Is(err, store.ErrInvalid) {
					t.Fatalf("a tenant %s: %v", w, err)
				}
				// still a name where one is read: an upstream's, a plan's tenant, a path's segment
				p := bundle.Plan{Format: bundle.PlanFormat, CreatedAt: time.Now(), Tenant: w, BundleKeys: []string{"sha256:" + strings.Repeat("0", 64)}}
				if store.ValidName(w) != nil || store.ValidUpstreamName(w) != nil || p.Validate() != nil && strings.Contains(p.Validate().Error(), "tenant") {
					t.Fatalf("%s is no longer a valid name: %v", w, p.Validate())
				}
			}
		})
	}
}

// Spec 0051: a single-tenant server's tenant is marked where it is made, in the same transaction, and
// not while another row holds the host's short prefixes; on any server no tenant is made with the
// name of one of the holder's channels, so <public_url>/<channel> stays the holder's for good.
func TestShortPrefixMade(t *testing.T) {
	ctx := context.Background()
	admin := authz.Actor{Kind: authz.ActorOS, ID: "1:t"}
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			st := e.Open(t)
			single := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}, DefaultTenant: "main"}
			multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
			// a multi-tenant server's tenant is not marked
			if _, err := multi.CreateTenant(ctx, admin, "acme", ""); err != nil {
				t.Fatal(err)
			}
			if a, _ := st.GetTenant(ctx, "acme"); !a.ShortPrefixAt.IsZero() {
				t.Fatal("a multi-tenant server's tenant is marked")
			}
			// the single-tenant server's is, where it is made
			if _, err := single.CreateTenant(ctx, admin, "main", ""); err != nil {
				t.Fatal(err)
			}
			m, err := st.GetTenant(ctx, "main")
			if err != nil || m.ShortPrefixAt.IsZero() {
				t.Fatalf("main is not marked where it is made: %+v %v", m, err)
			}
			if _, err := single.CreateChannel(ctx, admin, "main", "prod", store.ChannelSigned, ""); err != nil {
				t.Fatal(err)
			}
			// no tenant named as the holder's channel, on any server; another name, or a channel of a
			// tenant that holds nothing, is no conflict
			var rf *tenants.Refusal
			if _, err := multi.CreateTenant(ctx, admin, "prod", ""); !errors.As(err, &rf) || !strings.Contains(rf.Reason, "a channel of tenant main") {
				t.Fatalf("a tenant named as the holder's channel: %v", err)
			}
			if _, err := multi.CreateChannel(ctx, admin, "acme", "beta", store.ChannelSigned, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := multi.CreateTenant(ctx, admin, "beta", ""); err != nil {
				t.Fatalf("a channel of a tenant that holds nothing: %v", err)
			}
			// another default tenant is not marked while main holds the prefixes: refused, nothing made
			other := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}, DefaultTenant: "other"}
			if _, err := other.CreateTenant(ctx, admin, "other", ""); !errors.As(err, &rf) || !strings.Contains(rf.Reason, "tenant main holds them") {
				t.Fatalf("a second mark: %v", err)
			}
			if _, err := st.GetTenantAny(ctx, "other"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("the refused tenant was made: %v", err)
			}
		})
	}
}

// Spec 0051 (the post-PR review's probe), on every engine: a channel of the short-prefix holder and a
// tenant of the same name, made at once (a single-tenant server's channel, a multi-tenant
// configuration's tenant), never both: both take the short-prefix lock first, so one sees the other.
func TestShortPrefixChannelTenantRace(t *testing.T) {
	ctx := context.Background()
	admin := authz.Actor{Kind: authz.ActorOS, ID: "1:t"}
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			st := e.Open(t)
			single := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}, DefaultTenant: "main"}
			multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
			if _, err := single.CreateTenant(ctx, admin, "main", ""); err != nil {
				t.Fatal(err)
			}
			u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, FetchMode: store.FetchEager,
				Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) }); err != nil {
				t.Fatal(err)
			}
			for i := range 20 {
				for _, passthrough := range []bool{false, true} {
					name := fmt.Sprintf("x%d", i)
					if passthrough {
						name = fmt.Sprintf("p%d", i)
					}
					var wg sync.WaitGroup
					start := make(chan struct{})
					var cerr, terr error
					wg.Go(func() {
						<-start
						if passthrough {
							_, cerr = single.CreatePassthrough(ctx, admin, "main", name, "core")
						} else {
							_, cerr = single.CreateChannel(ctx, admin, "main", name, store.ChannelSigned, "")
						}
					})
					wg.Go(func() {
						<-start
						_, terr = multi.CreateTenant(ctx, admin, name, "")
					})
					close(start)
					wg.Wait()
					if (cerr == nil) == (terr == nil) {
						t.Fatalf("%s: the channel %v, the tenant %v: exactly one is made", name, cerr, terr)
					}
				}
			}
		})
	}
}
