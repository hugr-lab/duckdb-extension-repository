package upstream

import (
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
)

// Spec 0053 phase 5a: upstreams.pull_max_per_tenant bounds a tenant's fetches at once, never every
// worker: at most upstreams.concurrency - 1, at least 1. Phase 5b-6: the tenant is the asking one (a
// miss's), the upstream the server's: two tenants asking one upstream are each held to their own
// share.
func TestAdmitPerTenant(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		workers, perTenant, want int
	}{
		{8, 2, 2},  // the setting binds
		{8, 0, 4},  // its default
		{3, 4, 2},  // never every worker
		{1, 4, 1},  // at least one
		{0, 10, 3}, // upstreams.concurrency's default, 4
	} {
		p := &Puller{Service: &Service{Config: Config{Concurrency: c.workers}}, Limits: PullLimits{MaxPerTenant: c.perTenant}}
		p.init()
		// misses of one upstream, asked by two tenants
		acme := release.Miss{TenantID: "acme-id", UpstreamID: "u", Name: "a"}
		other := acme
		other.TenantID, other.Name = "other-id", "b"
		got := 0
		p.mu.Lock()
		for range 10 {
			if p.admit(acme.TenantID, now) {
				got++
			}
		}
		if p.admit(other.TenantID, now) != true {
			t.Errorf("%+v: another asking tenant was held back", c)
		}
		p.mu.Unlock()
		if got != c.want {
			t.Errorf("%+v: %d at once", c, got)
		}
	}
}

// Spec 0053 phase 5a: the host gates' sizes are settings (upstreams.max_per_host,
// upstreams.pull_max_per_host), their defaults the constants they replace.
func TestHostGates(t *testing.T) {
	if got := (Config{}).maxPerHost(); got != 2 {
		t.Errorf("max_per_host's default: %d", got)
	}
	if got := (Config{PerHost: 5}).maxPerHost(); got != 5 {
		t.Errorf("max_per_host: %d", got)
	}
	if got := (Config{}).lazyPerHost(); got != 1 {
		t.Errorf("pull_max_per_host's default: %d", got)
	}
	if got := (Config{LazyPerHost: 3}).lazyPerHost(); got != 3 {
		t.Errorf("pull_max_per_host: %d", got)
	}
}
