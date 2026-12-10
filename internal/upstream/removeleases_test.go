package upstream_test

import (
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 5b-6 (the coordinator's review): an upstream's removal deletes its leases' rows in
// its transaction, held or not (its runs', its cells' and its relay's); another upstream's stay.
func TestRemoveDeletesLeases(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u, err := en.add(en.spec(store.UpstreamEntry{Name: "a"}))
		if err != nil {
			t.Fatal(err)
		}
		sp := en.spec(store.UpstreamEntry{Name: "a"})
		sp.Name = "other"
		o, err := en.up.Add(ctx, admin, sp)
		if err != nil {
			t.Fatal(err)
		}
		mine := []string{store.UpstreamLock(u.ID), upstream.CellLease(u.ID, "v2.0.0", "linux_amd64", "a"), store.LicenseRelayLease(u.ID)}
		theirs := []string{store.UpstreamLock(o.ID), upstream.CellLease(o.ID, "v2.0.0", "linux_amd64", "a"), store.LicenseRelayLease(o.ID)}
		for _, l := range append(append([]string{}, mine...), theirs...) {
			if ok, err := en.st.AcquireLease(ctx, l, "holder", time.Hour); err != nil || !ok {
				t.Fatalf("%s: %v %v", l, ok, err)
			}
		}
		if err := en.up.Remove(ctx, admin, u.Name, 0); err != nil {
			t.Fatal(err)
		}
		for _, l := range mine {
			if _, _, found, err := en.st.LeaseState(ctx, l); err != nil || found {
				t.Errorf("the removed upstream's lease %s: found %v %v", l, found, err)
			}
		}
		for _, l := range theirs {
			if _, _, found, err := en.st.LeaseState(ctx, l); err != nil || !found {
				t.Errorf("another upstream's lease %s: found %v %v", l, found, err)
			}
		}
	})
}
