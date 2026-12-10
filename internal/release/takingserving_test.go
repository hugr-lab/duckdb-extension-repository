package release_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (the coordinator's review): the channels taking an upstream's source, of any
// tenant (store.Tx.ChannelsTaking: what an upstream's change renews), and the tenants serving one of
// its entries (store.Tx.TenantsServing: where a server licence row's change is told), branch by
// branch: a channel that follows the source, one whose rule of the name names it, one that only
// holds a release of it (its rule cleared), and one that takes nothing of it; a tenant whose deletion
// started is left out of both.
func TestChannelsTakingServing(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := upstreamOf(t, en, "up")
		src := store.UpstreamSource(u.ID)
		ids, tenantIDs := map[string]string{}, map[string]string{}
		for _, tn := range []string{"bf", "br", "bl", "bx"} { // follows; a rule; a release only; nothing
			must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, tn, ""); return err })
			must(t, func() error {
				_, err := en.ten.CreateChannel(ctx, admin, tn, "prod", store.ChannelSigned, "")
				return err
			})
			must(t, func() error {
				_, err := en.ten.SetChannelVersions(ctx, admin, tn, "prod", []string{"v2.0.0"}, nil)
				return err
			})
			must(t, func() error { return signer.GenerateKeyFile(filepath.Join(en.dir, tn+".pem")) })
			must(t, func() error { _, err := en.keys.Add(ctx, admin, tn, "prod", "file:"+tn+".pem", true); return err })
			ch, err := en.st.GetChannel(ctx, tn, "prod")
			if err != nil {
				t.Fatal(err)
			}
			x, err := en.st.GetTenant(ctx, tn)
			if err != nil {
				t.Fatal(err)
			}
			ids[tn], tenantIDs[tn] = ch.ID, x.ID
		}
		must(t, func() error { _, err := en.rel.SetFollow(ctx, admin, "bf", "prod", "upstream:up", ""); return err })
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "br", "prod", "json", "upstream:up", store.RuleManual)
			return err
		})
		landUpstream(t, en, u, "json", "1.0", "v2.0.0")
		must(t, func() error {
			_, _, err := en.rel.Place(ctx, admin, "bl", "prod", "json", release.PlaceOptions{Source: "upstream:up", Version: "1.0"})
			return err
		})
		// bl's rule, which the placement by hand set, cleared: only its release takes the source
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "DELETE FROM channel_sources WHERE channel_id = ?", ids["bl"])
		})
		taking := func() []string {
			t.Helper()
			var out []string
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					out, err = tx.ChannelsTaking(ctx, src)
					return err
				})
			})
			return out
		}
		serving := func() []string {
			t.Helper()
			var out []string
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					out, err = tx.TenantsServing(ctx, pkgtype.Default, src, "json")
					return err
				})
			})
			return out
		}
		of := func(m map[string]string, names ...string) []string {
			var out []string
			for _, n := range names {
				out = append(out, m[n])
			}
			slices.Sort(out)
			return out
		}
		if got, want := taking(), of(ids, "bf", "br", "bl"); !slices.Equal(got, want) {
			t.Errorf("ChannelsTaking: %v, want %v (bf, br, bl)", got, want)
		}
		if got, want := serving(), of(tenantIDs, "bf", "br", "bl"); !slices.Equal(got, want) {
			t.Errorf("TenantsServing: %v, want %v (bf, br, bl)", got, want)
		}
		// bf's deletion started: left out of both
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = created_at WHERE name = 'bf'")
		})
		if got, want := taking(), of(ids, "br", "bl"); !slices.Equal(got, want) {
			t.Errorf("ChannelsTaking, bf deleting: %v, want %v", got, want)
		}
		if got, want := serving(), of(tenantIDs, "br", "bl"); !slices.Equal(got, want) {
			t.Errorf("TenantsServing, bf deleting: %v, want %v", got, want)
		}
	})
}
