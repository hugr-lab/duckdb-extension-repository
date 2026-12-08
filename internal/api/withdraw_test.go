package api_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// Spec 0033 phase B, as spec 0053 phase 2 leaves it: a server administrator withdraws a version from
// the tenant's own source (spec 0053 phase 5a-3, a publisher's before; another source is refused),
// with a reason; to a tenant administrator the route is not there. A withdrawn
// version is served nowhere, shown withdrawn, never made current or placed again, never purged, and
// its body never arrives again.
func TestWithdrawRoute(t *testing.T) {
	m := newMgmt(t)
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	problem := func(r resp, what string) {
		t.Helper()
		if r.status != 409 || r.json(t)["type"] != "urn:kista:problem:withdrawn" {
			t.Fatalf("%s: %d %s", what, r.status, r.body)
		}
	}

	// a key of the tenant publishes geo_tools into the catalogue (spec 0053 phase 5a-3: the tenant's
	// own source); placed into prod
	key := m.addKey(t, ta, "acme")
	const q = "?version=1.0&platform=linux_amd64"
	geo := built(t, "1.0", "geo_tools_duckdb_cpp_init")
	r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, key, geo)
	if r.status != 201 {
		t.Fatalf("into the catalogue: %d %s", r.status, r.body)
	}
	build := r.json(t)["id"].(string)
	call(201, "POST", T+"/channels/prod/extensions/geo_tools/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`)
	const geoPath = "/acme/prod/geo_tools/1.0/v2.0.0/linux_amd64/geo_tools.duckdb_extension.gz"
	if r := m.call(t, "GET", geoPath, m.toks["install"], ""); r.status != 200 {
		t.Fatalf("served before the withdrawal: %d", r.status)
	}

	// the withdrawal: a server administrator's, with a reason
	const W = T + "/catalogue/tenant:acme/extensions/geo_tools/versions/1.0/withdraw"
	call(404, "POST", W, ta, `{"reason":"CVE-2026-0001"}`)
	call(400, "POST", W, sa, `{"reason":""}`)
	// a withdrawal names the tenant's own source, never another one
	m.repoUpstream(t, "repo")
	call(400, "POST", T+"/catalogue/upstream:repo/extensions/geo_tools/versions/1.0/withdraw", sa, `{"reason":"x"}`)
	call(404, "POST", T+"/catalogue/tenant:other/extensions/geo_tools/versions/1.0/withdraw", sa, `{"reason":"x"}`)
	// a version the source does not have: withdrawn all the same (none of it ever arrives)
	if r := call(200, "POST", T+"/catalogue/tenant:acme/extensions/geo_tools/versions/9.9/withdraw", sa, `{"reason":"x"}`); r.json(t)["already"] != false ||
		len(r.json(t)["withdrawn"].([]any)) != 0 {
		t.Fatalf("a version not arrived: %s", r.body)
	}
	r = call(200, "POST", W, sa, `{"reason":"CVE-2026-0001"}`)
	var wd struct {
		Tenant, Version string
		Already         bool
		Withdrawn       []struct{ Build string }
	}
	if json.Unmarshal(r.body, &wd) != nil || wd.Tenant != "acme" || wd.Version != "1.0" || wd.Already || len(wd.Withdrawn) != 1 ||
		wd.Withdrawn[0].Build != build {
		t.Fatalf("withdrawn: %s", r.body)
	}
	if r := call(200, "POST", W, sa, `{"reason":"again"}`); r.json(t)["already"] != true {
		t.Fatalf("withdrawn again: %s", r.body)
	}
	if r := m.call(t, "GET", geoPath, m.toks["install"], ""); r.status != 404 {
		t.Fatalf("served after the withdrawal: %d", r.status)
	}
	if r := call(200, "GET", T+"/events?kind=catalogue.withdrawn", ta, ""); !strings.Contains(string(r.body), "CVE-2026-0001") {
		t.Fatalf("the tenant is told: %s", r.body)
	}

	// shown withdrawn: the release, the index's row and item, the catalogue and the entry
	rel := call(200, "GET", T+"/channels/prod/extensions/geo_tools/releases", ta, "").json(t)["releases"].([]any)[0].(map[string]any)
	if rel["withdrawn"] != true {
		t.Fatalf("the release shows it: %v", rel)
	}
	if r := call(200, "GET", T+"/channels/prod/extensions/geo_tools", ta, ""); !strings.Contains(string(r.body), `"withdrawn":true`) ||
		!strings.Contains(string(r.body), `"withdrawn_reason":"CVE-2026-0001"`) {
		t.Fatalf("the index's row: %s", r.body)
	}
	if r := call(200, "GET", T+"/channels/prod/extensions/geo_tools/versions/1.0?duckdb_version=v2.0.0&platform=linux_amd64", ta, ""); r.json(t)["status"] != "withdrawn" ||
		len(r.json(t)["withdrawn"].([]any)) != 1 {
		t.Fatalf("the index's item: %s", r.body)
	}
	if r := call(200, "GET", T+"/catalogue?name=geo_tools", ta, ""); !strings.Contains(string(r.body), `"withdrawn":["1.0"]`) {
		t.Fatalf("the catalogue shows it: %s", r.body)
	}
	if r := call(200, "GET", T+"/catalogue/tenant:acme/extensions/geo_tools", ta, ""); !strings.Contains(string(r.body), `"state":"withdrawn"`) ||
		!strings.Contains(string(r.body), `"withdrawn_reason":"CVE-2026-0001"`) {
		t.Fatalf("the entry shows it: %s", r.body)
	}

	// never current, placed or purged again; its body never arrives again
	problem(m.call(t, "POST", T+"/channels/prod/extensions/geo_tools/releases/"+rel["id"].(string)+"/current", ta, "", "If-Match", "*"), "made current")
	problem(m.call(t, "POST", T+"/channels/staging/extensions/geo_tools/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`),
		"placed again")
	problem(m.call(t, "DELETE", T+"/catalogue/builds/"+build, ta, ""), "purged")
	problem(m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, key, geo), "the body again")
}
