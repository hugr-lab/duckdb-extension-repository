package upstream_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P23, the coordinator's review): limits.ceilings.upstreams counts the server's
// upstreams, and adds take store.UpstreamsAddLock one at a time, so concurrent adds of distinct names
// never pass the ceiling between them.
func TestUpstreamCeilingConcurrent(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		old := store.MaxUpstreams
		store.MaxUpstreams = 2
		defer func() { store.MaxUpstreams = old }()
		for round := range 5 {
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					sp := en.spec(store.UpstreamEntry{Name: "a"})
					sp.Name = fmt.Sprintf("r%d-u%d", round, i)
					_, _ = en.up.Add(ctx, admin, sp)
				}()
			}
			close(start)
			wg.Wait()
			if n, err := store.CountRaw(ctx, en.st, "upstreams", "1 = 1"); err != nil || n != 2 {
				t.Fatalf("round %d: %d upstreams under a ceiling of 2: %v", round, n, err)
			}
			us, err := en.up.List(ctx, admin)
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range us {
				if err := en.up.Remove(ctx, admin, u.Name, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}
