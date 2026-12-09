package release_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5a-4: the trim groups landed builds by their source, so two tenants' sources sharing
// a name, a platform and a slot each keep their own newest catalogue.keep_landed versions.
func TestTrimLandedPerSource(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		landed := func(tn store.Tenant, ver, body string) {
			t.Helper()
			b := store.Build{Source: store.TenantSource(tn.ID), Name: "geo", PackageVersion: ver, Platform: "linux_amd64", ABI: store.ABICPP,
				DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat(body, 64), Origin: store.OriginPublication, CreatedBy: "os:1:t", Checked: true}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					if err := tx.FindOrInsertBuild(ctx, tn.ID, &b); err != nil {
						return err
					}
					return tx.SetLanded(ctx, b.ID)
				})
			})
		}
		var a, b store.Tenant
		for _, tn := range []*store.Tenant{&a, &b} {
			tn.Name = map[*store.Tenant]string{&a: "alpha", &b: "beta"}[tn]
			must(t, func() error { return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateTenant(ctx, tn) }) })
		}
		landed(a, "1.0", "1")
		landed(a, "2.0", "2")
		landed(b, "1.0", "1")
		landed(b, "2.0", "2")
		landed(b, "3.0", "3")
		en.rel.KeepLanded = 1
		// by source: alpha's 1.0, beta's 1.0 and 2.0 (across the sources, 1.0 and 2.0 of both: four)
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 3 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		for src, want := range map[string]int64{store.TenantSource(a.ID): 1, store.TenantSource(b.ID): 1} {
			if n, _ := store.CountRaw(ctx, en.st, "builds", "source = ? AND landed = ?", src, true); n != want {
				t.Errorf("%s keeps %d landed, want %d", src, n, want)
			}
		}
	})
}
