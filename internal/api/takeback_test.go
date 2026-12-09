package api_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 5b-1: the tenant's administrators take back a version of its own source (POST
// …/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back), list and lift what it took back;
// a server administrator takes back any source's (POST /api/v1/catalogue/{source}/…/take-back,
// tenant:<name> or upstream:<id>), lists every take-back and lifts any. A publisher key, an
// installer and another tenant's administrator are refused; the withdraw route is gone. A
// taken-back version is served nowhere, shown withdrawn with its reason, never made current or
// placed again, purged by nobody while released (spec 0053 phase 5b-1: 409), and its body never
// arrives again.
func TestTakeBackRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	const S = "/api/v1/catalogue"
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

	// a key of the tenant publishes geo_tools into the catalogue (the tenant's own source); placed
	// into prod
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
		t.Fatalf("served before the take-back: %d", r.status)
	}

	// the tenant's route: its administrators', never a key's, an installer's or another tenant's
	const W = T + "/catalogue/extensions/geo_tools/versions/1.0/take-back"
	call(401, "POST", W, key, `{"reason":"CVE-2026-0001"}`)
	call(404, "POST", W, m.toks["install"], `{"reason":"CVE-2026-0001"}`)
	call(404, "POST", W, m.toks["no grants"], `{"reason":"CVE-2026-0001"}`)
	call(401, "POST", W, m.toks["other admin"], `{"reason":"CVE-2026-0001"}`) // another tenant's token is none here
	// an extension administrator of the name is no tenant administrator: refused, whatever the route
	// names (the take-backs' list and lift too)
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|eve", []string{"admin"}, tenants.GrantOn{Package: "geo_tools"}); err != nil {
		t.Fatal(err)
	}
	call(404, "POST", W, m.toks["ext admin"], `{"reason":"CVE-2026-0001"}`)
	call(404, "GET", T+"/catalogue/take-backs", m.toks["ext admin"], "")
	call(404, "DELETE", T+"/catalogue/take-backs?name=geo_tools&version=1.0", m.toks["ext admin"], "")
	call(400, "POST", W, ta, `{"reason":""}`)
	call(400, "POST", W+"?type=nope", ta, `{"reason":"x"}`)
	// the withdraw route is gone
	call(404, "POST", T+"/catalogue/tenant:acme/extensions/geo_tools/versions/1.0/withdraw", sa, `{"reason":"x"}`)
	// a version the source does not have: its row, and none of it ever arrives
	if r := call(200, "POST", T+"/catalogue/extensions/geo_tools/versions/9.9/take-back", ta, `{"reason":"x"}`); r.json(t)["already"] != false ||
		len(r.json(t)["rows"].([]any)) != 1 || len(r.json(t)["builds"].([]any)) != 0 {
		t.Fatalf("a version not arrived: %s", r.body)
	}
	r = call(200, "POST", W, ta, `{"reason":"CVE-2026-0001"}`)
	var tb struct {
		Source, Name, Version, Reason string
		Already                       bool
		Builds                        []string
		Rows                          []struct {
			ID, Source, Platform, By, Reason string
			WrittenBy                        string `json:"written_by"`
			BodyHash                         string `json:"body_hash"`
			Fanned                           bool
		}
	}
	if json.Unmarshal(r.body, &tb) != nil || tb.Source != "tenant:acme" || tb.Version != "1.0" || tb.Already || len(tb.Builds) != 1 ||
		tb.Builds[0] != build || len(tb.Rows) != 2 || tb.Rows[0].WrittenBy != "source" || tb.Rows[0].Reason != "CVE-2026-0001" ||
		tb.Rows[0].Source != "tenant:acme" || !tb.Rows[0].Fanned {
		t.Fatalf("taken back: %s", r.body)
	}
	if r := call(200, "POST", W, ta, `{"reason":"again"}`); r.json(t)["already"] != true {
		t.Fatalf("taken back again: %s", r.body)
	}
	if r := m.call(t, "GET", geoPath, m.toks["install"], ""); r.status != 404 {
		t.Fatalf("served after the take-back: %d", r.status)
	}
	if r := call(200, "GET", T+"/events?kind=catalogue.withdrawn", ta, ""); !strings.Contains(string(r.body), "CVE-2026-0001") {
		t.Fatalf("the tenant is told: %s", r.body)
	}
	if r := call(200, "GET", "/api/v1/events?kind=catalogue.withdrawn", sa, ""); !strings.Contains(string(r.body), "CVE-2026-0001") {
		t.Fatalf("the server is told: %s", r.body)
	}

	// shown withdrawn with its reason: the release, the index's row and item, the catalogue and the
	// entry (whose build shows when, the take-back why)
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
		!strings.Contains(string(r.body), `"withdrawn_at"`) || strings.Contains(string(r.body), `withdrawn_reason`) {
		t.Fatalf("the entry shows it: %s", r.body)
	}

	// never current or placed again, not purged while released; its body never arrives again
	problem(m.call(t, "POST", T+"/channels/prod/extensions/geo_tools/releases/"+rel["id"].(string)+"/current", ta, "", "If-Match", "*"), "made current")
	problem(m.call(t, "POST", T+"/channels/staging/extensions/geo_tools/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`),
		"placed again")
	if r := m.call(t, "DELETE", T+"/catalogue/builds/"+build, ta, ""); r.status != 409 || r.json(t)["type"] != "urn:kista:problem:conflict" {
		t.Fatalf("a released build purged: %d %s", r.status, r.body)
	}
	problem(m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, key, geo), "the body again")

	// the tenant's list: its own source's rows, paged; never another's or an installer's
	const L = T + "/catalogue/take-backs"
	if rows := call(200, "GET", L, ta, "").json(t)["take_backs"].([]any); len(rows) != 3 {
		t.Fatalf("the tenant's take-backs: %v", rows)
	}
	if rows := call(200, "GET", L+"?name=geo_tools&version=1.0", ta, "").json(t)["take_backs"].([]any); len(rows) != 2 {
		t.Fatalf("a version's: %v", rows)
	}
	page := call(200, "GET", L+"?limit=2", ta, "").json(t)
	next, _ := page["next"].(string)
	if len(page["take_backs"].([]any)) != 2 || next == "" {
		t.Fatalf("a page: %v", page)
	}
	if rows := call(200, "GET", L+"?limit=2&cursor="+next, ta, "").json(t)["take_backs"].([]any); len(rows) != 1 {
		t.Fatalf("the next page: %v", rows)
	}
	call(404, "GET", L, m.toks["install"], "")
	if rows := call(200, "GET", "/api/v1/tenants/other/catalogue/take-backs", m.toks["other admin"], "").json(t)["take_backs"].([]any); len(rows) != 0 {
		t.Fatalf("another tenant's take-backs: %v", rows)
	}

	// the server's routes: a server administrator's, any source; a tenant's token is refused
	upstream := m.repoUpstream(t, "repo")
	call(404, "POST", S+"/tenant:acme/extensions/geo_tools/versions/2.0/take-back", ta, `{"reason":"x"}`)
	call(404, "GET", S+"/take-backs", ta, "")
	call(404, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", ta, "")
	call(404, "POST", S+"/tenant:nope/extensions/geo_tools/versions/2.0/take-back", sa, `{"reason":"x"}`)
	call(400, "POST", S+"/publisher:ci/extensions/geo_tools/versions/2.0/take-back", sa, `{"reason":"x"}`)
	if r := call(200, "POST", S+"/upstream:"+upstream+"/extensions/json/versions/1.0/take-back", sa, `{"reason":"pulled"}`); r.json(t)["source"] != "upstream:"+upstream {
		t.Fatalf("the server's take-back of an upstream's: %s", r.body)
	}
	// the server's take-back of what the tenant took back: the server's from then on
	r = call(200, "POST", S+"/tenant:acme/extensions/geo_tools/versions/1.0/take-back", sa, `{"reason":"CVE-2026-0002"}`)
	if r.json(t)["already"] != false || !strings.Contains(string(r.body), `"written_by":"server"`) {
		t.Fatalf("the server's take-back: %s", r.body)
	}
	if rows := call(200, "GET", S+"/take-backs", sa, "").json(t)["take_backs"].([]any); len(rows) != 4 {
		t.Fatalf("every take-back: %v", rows)
	}
	if rows := call(200, "GET", S+"/take-backs?source="+url.QueryEscape("upstream:"+upstream), sa, "").json(t)["take_backs"].([]any); len(rows) != 1 ||
		rows[0].(map[string]any)["source"] != "upstream:"+upstream {
		t.Fatalf("an upstream's take-backs: %v", rows)
	}

	// lifts: the tenant's of what it took back (never the server's); the server's of any
	call(400, "DELETE", L+"?name=geo_tools", ta, "")
	call(404, "DELETE", L+"?name=geo_tools&version=1.0", ta, "")
	call(404, "DELETE", "/api/v1/tenants/other/catalogue/take-backs?name=geo_tools&version=9.9", m.toks["other admin"], "")
	if r := call(200, "DELETE", L+"?name=geo_tools&version=9.9", ta, ""); len(r.json(t)["lifted"].([]any)) != 1 {
		t.Fatalf("the tenant's lift: %s", r.body)
	}
	call(400, "DELETE", S+"/take-backs?name=geo_tools&version=1.0", sa, "")
	if r := call(200, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", sa, ""); len(r.json(t)["lifted"].([]any)) != 2 ||
		len(r.json(t)["builds"].([]any)) != 1 {
		t.Fatalf("the server's lift: %s", r.body)
	}
	call(404, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", sa, "")
	if r := m.call(t, "GET", geoPath, m.toks["install"], ""); r.status != 200 {
		t.Fatalf("served after the lift: %d", r.status)
	}
}
