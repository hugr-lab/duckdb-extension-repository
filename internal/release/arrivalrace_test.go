package release_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 4c (review): two arrivals racing. A look chooses 1.0 for prod's auto rule; before
// its insert, 1.1 arrives and is placed; the insert, under prod's lock, finds the newer version live
// and makes nothing, so 1.0 never becomes prod's current, and the pass after places nothing more.
func TestArrivalRaceNewerLive(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "publisher:ci", "auto"); err != nil {
			t.Fatal(err)
		}
		p.publish(t, cpp("1.0"))
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		src := store.PublisherSource(p.ci.ID)
		var once sync.Once
		release.SetBeforeInsert(p.rel, func(name string, vs []string) {
			if name != "tresor" || !slices.Equal(vs, []string{"1.0"}) {
				return
			}
			once.Do(func() { // another arrival, placed meanwhile
				p.publish(t, cpp("1.1"))
				if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
					t.Error(err)
				}
			})
		})
		defer release.SetBeforeInsert(p.rel, nil)
		if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
			t.Fatal(err)
		}
		if got := p.prod(t); got != "1.1@v2.0.0:active" {
			t.Fatalf("prod after the race: %q", got)
		}
		p.pass(t, true)
		if got := p.prod(t); got != "1.1@v2.0.0:active" {
			t.Fatalf("prod after a pass: %q", got)
		}
	})
}
