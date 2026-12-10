package config

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0038: the default limit: left out it is unlimited, 0 is none, a count above its ceiling (or a
// value that is none of these) refuses to start; the bootstrap's tenant's limits are checked the same
// way. Spec 0053 phase 5a-2: bytes, upstreams and publishers are no limits any more.
func TestLimits(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := cfg.LimitSettings(); err != nil || l != store.UnlimitedLimits() {
		t.Fatalf("none set: %+v %v", l, err)
	}
	cfg, err = Load(write(t, base+"limits: { channels: 0 }\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := cfg.LimitSettings(); err != nil || l != (store.Limits{Channels: 0}) {
		t.Fatalf("set: %+v %v", l, err)
	}
	for _, bad := range []string{"limits: { channels: 1001 }\n", "limits: { channels: -1 }\n", "limits: { channels: lots }\n",
		"limits: { channels: default }\n", "bootstrap: { tenant: { name: acme, limits: { channels: 5000 } } }\n"} {
		if _, err := Load(write(t, base+bad), nil); err == nil || !strings.Contains(err.Error(), "limits") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, gone := range []string{"limits: { bytes: 50GiB }\n", "limits: { upstreams: 3 }\n", "limits: { publishers: 3 }\n",
		"bootstrap: { tenant: { name: acme, limits: { bytes: 1GiB } } }\n"} {
		if _, err := Load(write(t, base+gone), nil); err == nil {
			t.Errorf("%s was taken", gone)
		}
	}
}

// Spec 0038, amended 2026-10-31: the server's ceilings are configured (limits.ceilings), each left
// out at its default; a tenant default above the default ceiling is accepted under a higher
// configured one; a negative ceiling, a default above its ceiling, or ceilings in the bootstrap
// tenant's limits refuse to start.
func TestCeilings(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Limits.Ceilings.Settings(); got != store.DefaultCeilings() || got.PublisherKeys != 100 {
		t.Fatalf("none set: %+v", got)
	}
	if got := Default().Limits.Ceilings.Settings(); got != store.DefaultCeilings() {
		t.Fatalf("the default configuration's: %+v", got)
	}
	cfg, err = Load(write(t, base+"limits: { channels: 1500, ceilings: { channels: 2000, issuers: 4, max_hold: 240h } }\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Limits.Ceilings.Settings()
	if c.Channels != 2000 || c.Issuers != 4 || c.MaxHold.Hours() != 240 || c.Upstreams != store.DefaultCeilings().Upstreams {
		t.Fatalf("set: %+v", c)
	}
	if l, err := cfg.LimitSettings(); err != nil || l.Channels != 1500 {
		t.Fatalf("a default under a raised ceiling: %+v %v", l, err)
	}
	// an issuer's max token lifetime is checked against the configuration's own ceiling as it loads,
	// before it is in force
	long := "serve: { public_url: https://kista.example }\nauth: { server_issuers: [ { name: ops, url: 'https://login.example', required_claims: { tid: t1 }, max_token_lifetime: 240h } ] }\n"
	if _, err := Load(write(t, base+long), nil); err == nil || !strings.Contains(err.Error(), "issuer_token_lifetime") {
		t.Errorf("a 10-day server issuer under the default ceiling: %v", err)
	}
	if _, err := Load(write(t, base+long+"limits: { ceilings: { issuer_token_lifetime: 360h } }\n"), nil); err != nil {
		t.Errorf("a 10-day server issuer under a raised ceiling: %v", err)
	}
	if _, err := Load(write(t, base+"serve: { public_url: https://kista.example }\nauth: { server_issuers: [ { name: ops, url: 'https://login.example', required_claims: { tid: t1 } } ] }\n"+
		"limits: { ceilings: { issuer_token_lifetime: 1h } }\n"), nil); err == nil || !strings.Contains(err.Error(), "issuer_token_lifetime") {
		t.Errorf("the 24h default over a lowered ceiling: %v", err)
	}
	for _, bad := range []string{"limits: { ceilings: { grants: -1 } }\n", "limits: { ceilings: { max_hold: -1h } }\n", "limits: { ceilings: { blocks: 0 } }\n",
		"limits: { channels: 30, ceilings: { channels: 20 } }\n",
		"bootstrap: { tenant: { name: acme, limits: { ceilings: { channels: 5 } } } }\n"} {
		if _, err := Load(write(t, base+bad), nil); err == nil || !strings.Contains(err.Error(), "limits") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// spec 0053 phase 5a-3: publishers are gone, and their ceiling with them; a tenant's publisher keys
	// keep theirs
	if _, err := Load(write(t, base+"limits: { ceilings: { publishers: 3 } }\n"), nil); err == nil {
		t.Error("limits.ceilings.publishers was taken")
	}
	if cfg, err := Load(write(t, base+"limits: { ceilings: { publisher_keys: 3 } }\n"), nil); err != nil || cfg.Limits.Ceilings.Settings().PublisherKeys != 3 {
		t.Errorf("limits.ceilings.publisher_keys: %v", err)
	}
	// spec 0053 phase 5b-6 (P23): a matrix's cap is per upstream, the server's; no tenant's sum
	if _, err := Load(write(t, base+"limits: { ceilings: { tenant_cells: 3 } }\n"), nil); err == nil || !strings.Contains(err.Error(), "tenant_cells") {
		t.Errorf("limits.ceilings.tenant_cells was taken: %v", err)
	}
	if cfg, err := Load(write(t, base+"limits: { ceilings: { upstream_cells: 3 } }\n"), nil); err != nil || cfg.Limits.Ceilings.Settings().UpstreamCells != 3 {
		t.Errorf("limits.ceilings.upstream_cells: %v", err)
	}
}
