package upstream_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P22, the coordinator's review): the placement pass places a server upstream's
// arrival in every tenant's channel that takes it, but a suspended tenant's: gamma's follow and
// delta's auto rule of the name take nothing while their tenants are suspended, acme's channel does.
func TestPassSkipsSuspended(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.tenant(t, "gamma") // follows the upstream
		en.tenant(t, "delta") // an auto rule of its name
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.add(en.specOne(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "gamma", "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "delta", "prod", "tresor", store.SourceUpstreamPrefix+u.Name, store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		for _, tn := range []string{"gamma", "delta"} {
			if _, err := en.ten.SetTenantState(ctx, admin, tn, store.TenantSuspended, 0); err != nil {
				t.Fatal(err)
			}
		}
		en.sync(t, false) // the run, then a pass
		if rs := en.releases(t, "tresor"); len(rs) != 1 {
			t.Fatalf("acme's prod: %+v", rs)
		}
		for _, tn := range []string{"gamma", "delta"} {
			if rs, err := en.st.ListReleases(ctx, en.chIDIn(t, tn, "prod"), "tresor"); err != nil || len(rs) != 0 {
				t.Errorf("suspended %s's channel placed: %d %v", tn, len(rs), err)
			}
		}
	})
}
