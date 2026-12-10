package release_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P22, the coordinator's review): an upstream's arrival is placed at once in
// the passthrough channels that follow it, of active tenants only: a suspended tenant's channel and
// one whose tenant's deletion started take nothing (the placement pass skips them too).
func TestArrivalSkipsSuspendedAndDeleting(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, FetchMode: store.FetchEager,
			Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		})
		ids := map[string]string{}
		for _, tn := range []string{"act", "sus", "del"} {
			must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, tn, ""); return err })
			must(t, func() error { _, err := en.ten.CreatePassthrough(ctx, admin, tn, "mirror", "core"); return err })
			must(t, func() error {
				_, err := en.ten.SetChannelVersions(ctx, admin, tn, "mirror", []string{"v2.0.0"}, nil)
				return err
			})
			ch, err := en.st.GetChannel(ctx, tn, "mirror")
			if err != nil {
				t.Fatal(err)
			}
			ids[tn] = ch.ID
		}
		must(t, func() error { _, err := en.ten.SetTenantState(ctx, admin, "sus", store.TenantSuspended, 0); return err })
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = created_at WHERE name = 'del'")
		})
		b := landUpstream(t, en, u, "json", "1.0", "v2.0.0")
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE builds SET origin_signature = ? WHERE id = ?", make([]byte, 256), b.ID)
		})
		if err := en.rel.PlaceArrivals(ctx, store.UpstreamSource(u.ID), []string{"json"}, ""); err != nil {
			t.Fatal(err)
		}
		for tn, want := range map[string]int{"act": 1, "sus": 0, "del": 0} {
			if rs, err := en.st.ListReleases(ctx, ids[tn], "json"); err != nil || len(rs) != want {
				t.Errorf("%s's passthrough channel at the arrival: %d releases, want %d (%v)", tn, len(rs), want, err)
			}
		}
	})
}
