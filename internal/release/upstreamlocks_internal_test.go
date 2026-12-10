package release

import (
	"slices"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (the coordinator's review): an insert's upstream locks are its items'
// upstreams', each once, sorted (every insert takes them in one order, before the channel's), and
// shared (placements into many channels do not wait for each other; an upstream's change takes its
// lock exclusive); a tenant's own source takes none.
func TestUpstreamLocks(t *testing.T) {
	items := []item{{b: store.Build{Source: store.UpstreamSource("b")}}, {b: store.Build{Source: store.TenantSource("t")}},
		{b: store.Build{Source: store.UpstreamSource("a")}}, {b: store.Build{Source: store.UpstreamSource("b")}}}
	want := []string{store.Shared(store.UpstreamLock("a")), store.Shared(store.UpstreamLock("b"))}
	if got := upstreamLocks(items); !slices.Equal(got, want) {
		t.Fatalf("upstreamLocks: %v, want %v", got, want)
	}
	if got := upstreamLocks([]item{{b: store.Build{Source: store.TenantSource("t")}}}); len(got) != 0 {
		t.Fatalf("a tenant's own source's insert: %v", got)
	}
}
