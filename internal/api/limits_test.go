package api_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0038: a tenant's limit. Its administrators and server administrators read it (what is set,
// in force and used); only a server administrator sets it, a no-op writing nothing, If-Match
// honoured when sent; each change is a tenant.limits event; POST /tenants takes it; growth past it is
// 429 tenant-limit naming the limit, with no figures; a suspended tenant's limit is read and set.
// Spec 0053 phase 5a-2: channels is the one limit; bytes, upstreams and publishers are refused.
func TestTenantLimitsAPI(t *testing.T) {
	m := newMgmt(t)
	ta, sa, su := m.toks["tenant admin"], m.toks["server admin"], m.toks["server user"]
	const T = "/api/v1/tenants/acme"
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	limit := func(r resp, name string) map[string]any {
		t.Helper()
		return r.json(t)["limits"].(map[string]any)[name].(map[string]any)
	}
	r := call(200, "GET", T+"/limits", ta, "")
	if l := r.json(t)["limits"].(map[string]any); len(l) != 1 {
		t.Fatalf("the limits: %v", l)
	}
	if c := limit(r, "channels"); c["set"] != "default" || c["limit"] != 1000.0 || c["used"] != 2.0 {
		t.Fatalf("channels: %v", c)
	}
	tag := r.header.Get("ETag")
	if tag == "" || call(200, "GET", T+"/limits", ta, "", "If-None-Match", tag).status != 200 {
		t.Fatal("the ETag, and never a 304: what is used changes without it")
	}
	call(200, "GET", T+"/limits", sa, "")
	call(404, "GET", T+"/limits", su, "")
	call(404, "GET", T+"/limits", m.toks["no grants"], "")
	call(404, "PUT", T+"/limits", ta, `{"channels": 3}`)
	call(404, "PUT", T+"/limits", su, `{"channels": 3}`)

	// set, If-Match; a no-op writes nothing
	call(412, "PUT", T+"/limits", sa, `{"channels": 3}`, "If-Match", `"l0"`)
	r = call(200, "PUT", T+"/limits", sa, `{"channels": 3}`, "If-Match", tag)
	if c := limit(r, "channels"); c["set"] != 3.0 || c["limit"] != 3.0 {
		t.Fatalf("channels set: %v", c)
	}
	call(200, "PUT", T+"/limits", sa, `{"channels": 3}`)
	evs := call(200, "GET", T+"/events?kind=tenant.limits", sa, "").json(t)["events"].([]any)
	if len(evs) != 1 {
		t.Fatalf("the events (a no-op writes none): %v", evs)
	}
	data := evs[0].(map[string]any)["data"].(map[string]any)
	if ch, ok := data["channels"].(map[string]any); !ok || ch["old"] != "default" || ch["new"] != 3.0 || ch["limit"] != 3.0 || len(data) != 1 {
		t.Fatalf("the change's event: %v", data)
	}
	for _, bad := range []string{`{"channels": 1001}`, `{"channels": -1}`, `{"egress": 1}`, `{"bytes": "1GiB"}`, `{"upstreams": 0}`,
		`{"publishers": 0}`, `{"channels": "1GiB"}`, `{"channels": 1.5}`, `{"channels": true}`, `{"channels": null}`} {
		call(400, "PUT", T+"/limits", sa, bad)
	}
	// unlimited is the ceiling in force
	if r := call(200, "PUT", T+"/limits", sa, `{"channels": "unlimited"}`); limit(r, "channels")["set"] != "unlimited" ||
		limit(r, "channels")["limit"] != 1000.0 {
		t.Fatalf("unlimited: %s", r.body)
	}

	// growth past it: 429 tenant-limit, its limit named, no figures
	call(200, "PUT", T+"/limits", sa, `{"channels": 3}`)
	call(201, "POST", T+"/channels", ta, `{"name":"qa","kind":"signed"}`)
	r = call(429, "POST", T+"/channels", ta, `{"name":"dev2","kind":"signed"}`)
	if p := r.json(t); p["type"] != "urn:kista:problem:tenant-limit" || p["limit"] != "channels" || r.header.Get("Retry-After") != "" ||
		strings.ContainsAny(p["detail"].(string), "0123456789") {
		t.Fatalf("a channel past the limit: %v %v", p, r.header)
	}

	// a suspended tenant's limit: a server administrator's
	if r := m.call(t, "POST", T+"/suspend", sa, "", "If-Match", "*"); r.status >= 300 {
		t.Fatalf("suspend: %d %s", r.status, r.body)
	}
	call(200, "GET", T+"/limits", sa, "")
	call(404, "GET", T+"/limits", ta, "") // to its administrators a suspended tenant is unknown
	call(200, "PUT", T+"/limits", sa, `{"channels": 5}`)

	// created with its limit, recorded beside its creation
	call(201, "POST", "/api/v1/tenants", sa, `{"name":"beta","limits":{"channels":0}}`)
	if r = call(200, "GET", "/api/v1/tenants/beta/limits", sa, ""); limit(r, "channels")["set"] != 0.0 {
		t.Fatalf("beta's limits: %s", r.body)
	}
	if r := call(200, "GET", "/api/v1/events?kind=tenant.limits", sa, ""); !strings.Contains(string(r.body), `"subject":"tenant:beta"`) {
		t.Fatalf("the creation's limits event: %s", r.body)
	}
	call(400, "POST", "/api/v1/tenants", sa, `{"name":"gamma","limits":{"channels":"many"}}`)
	call(400, "POST", "/api/v1/tenants", sa, `{"name":"gamma","limits":{"bytes":"10GiB"}}`)
	call(400, "POST", "/api/v1/tenants", sa, `{"name":"gamma","storage_domain":"default"}`)
	if _, err := m.st.GetTenant(ctx, "gamma"); err == nil {
		t.Fatal("a tenant created with invalid limits")
	}
	// the services refuse a name that is no limit's (never a panic)
	if _, _, err := m.ten.SetTenantLimits(ctx, admin, "beta", map[string]int64{"egress": 1}, ""); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("an unknown limit: %v", err)
	}
	if _, err := m.ten.CreateTenantWithLimits(ctx, admin, "delta", "", map[string]int64{"bytes": 1}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("an unknown limit at creation: %v", err)
	}
}

// Spec 0038's amendment: under a lowered ceiling, a tenant's stored value above it is sent again
// unchanged (Enterest PUTs every limit) without a refusal and without an event; a new value above
// it is refused 400, by the API and the service alike; an issuer's max token lifetime is checked
// against the issuer_token_lifetime ceiling in force. Not parallel: the ceilings are the process's.
func TestLoweredCeilings(t *testing.T) {
	m := newMgmt(t)
	sa := m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	if r := m.call(t, "PUT", T+"/limits", sa, `{"channels": 500}`); r.status != 200 {
		t.Fatalf("set: %d %s", r.status, r.body)
	}
	prev := store.CurrentCeilings()
	t.Cleanup(func() { store.SetCeilings(prev) })
	c := prev
	c.Channels, c.IssuerTokenLifetime = 10, 12*time.Hour
	store.SetCeilings(c)
	events := func() int {
		r := m.call(t, "GET", T+"/events?kind=tenant.limits", sa, "")
		return len(r.json(t)["events"].([]any))
	}
	before := events()
	r := m.call(t, "PUT", T+"/limits", sa, `{"channels": 500}`)
	if r.status != 200 {
		t.Fatalf("an unchanged value above a lowered ceiling sent again: %d %s", r.status, r.body)
	}
	if ch := r.json(t)["limits"].(map[string]any)["channels"].(map[string]any); ch["set"] != 500.0 || ch["limit"] != 10.0 {
		t.Fatalf("kept, and capped in force: %v", ch)
	}
	if events() != before {
		t.Fatal("an unchanged value wrote an event")
	}
	if r := m.call(t, "PUT", T+"/limits", sa, `{"channels": 600}`); r.status != 400 {
		t.Fatalf("a new value above the ceiling: %d %s", r.status, r.body)
	}
	if _, _, err := m.ten.SetTenantLimits(ctx, admin, "acme", map[string]int64{store.LimitChannels: 500}, ""); err != nil {
		t.Fatalf("the service, an unchanged value: %v", err)
	}
	if _, _, err := m.ten.SetTenantLimits(ctx, admin, "acme", map[string]int64{store.LimitChannels: 11}, ""); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("the service, a new value above the ceiling: %v", err)
	}
	// the issuer token lifetime ceiling in force: 12h
	if _, err := m.adm.AddIssuer(ctx, admin, "acme", store.Issuer{Name: "long", URL: "https://long.example", MaxTokenLifetime: 13 * time.Hour}); !errors.Is(err, store.ErrInvalid) ||
		!strings.Contains(err.Error(), "issuer_token_lifetime") {
		t.Fatalf("an issuer past the lowered ceiling: %v", err)
	}
	if _, err := m.adm.AddIssuer(ctx, admin, "acme", store.Issuer{Name: "short", URL: opsURL, RequiredClaims: map[string]string{"tid": "t1"}, MaxTokenLifetime: 12 * time.Hour}); err != nil {
		t.Fatalf("an issuer at the ceiling: %v", err)
	}
}

// Spec 0053 phase 5a-2: the upstreams a tenant holds are bounded by the server's ceiling only
// (limits.ceilings.upstreams; the tenant limits are gone), and (phase 5a-3) its publisher keys by
// limits.ceilings.publisher_keys, per tenant, expired ones not counted: under a ceiling of 1 the
// second add is refused 400, not 429 tenant-limit, while another tenant still adds its first key. Not
// parallel: the ceilings are the process's.
func TestUpstreamAndKeyCeilings(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	prev := store.CurrentCeilings()
	t.Cleanup(func() { store.SetCeilings(prev) })
	c := prev
	c.Upstreams, c.PublisherKeys = 1, 1
	store.SetCeilings(c)
	key := func() string { return `{"public_key":"` + newSigner(t).authKey + `"}` }
	// spec 0053 phase 5b-6: limits.ceilings.upstreams counts the server's upstreams, a server
	// administrator's
	for _, add := range [][4]string{
		{"/api/v1/upstreams", `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`,
			`{"name":"core2","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`, m.toks["server admin"]},
		{T + "/publisher-keys", key(), key(), ta},
	} {
		if r := m.call(t, "POST", add[0], add[3], add[1]); r.status != 201 {
			t.Fatalf("the first of %s: %d %s", add[0], r.status, r.body)
		}
		r := m.call(t, "POST", add[0], add[3], add[2])
		if p := r.json(t); r.status != 400 || p["type"] == "urn:kista:problem:tenant-limit" || !strings.Contains(p["detail"].(string), "at most 1") {
			t.Fatalf("the second of %s: %d %s", add[0], r.status, r.body)
		}
	}
	if r := m.call(t, "POST", "/api/v1/tenants/other/publisher-keys", m.toks["other admin"], key()); r.status != 201 {
		t.Fatalf("another tenant's first key: %d %s", r.status, r.body)
	}
}
