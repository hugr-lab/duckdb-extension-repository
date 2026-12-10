package api_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 5b-1: the tenant's administrators take back a version of its own source of which it
// holds a build, a purged build's tombstone included (POST
// …/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back), and list its source's rows; a
// server administrator takes back any source's version, one not arrived too (POST
// /api/v1/catalogue/{source}/…/take-back, tenant:<name>, upstream:<name> or upstream-id:<id>, a not-found hinting the
// forms), lists every take-back and alone lifts one (the tenant's lift route is gone). A second
// take-back gives the rows its reason and is served. A publisher key, an installer and another
// tenant's administrator are refused; the withdraw route is gone. The tenant's again over a take-back
// the server wrote is already (its rows unchanged), and who took back or lifted reads "server" to the
// tenant (its list, its events), as written at the server. A taken-back version is served
// nowhere, shown withdrawn with its reason wherever it is shown (never who took it back), never made
// current or placed again, purged by nobody while released (409), and its body never arrives again.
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
	// names (the take-backs' list too)
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|eve", []string{"admin"}, tenants.GrantOn{Package: "geo_tools"}); err != nil {
		t.Fatal(err)
	}
	call(404, "POST", W, m.toks["ext admin"], `{"reason":"CVE-2026-0001"}`)
	call(404, "GET", T+"/catalogue/take-backs", m.toks["ext admin"], "")
	call(400, "POST", W, ta, `{"reason":""}`)
	call(400, "POST", W+"?type=nope", ta, `{"reason":"x"}`)
	// the withdraw route is gone
	call(404, "POST", T+"/catalogue/tenant:acme/extensions/geo_tools/versions/1.0/withdraw", sa, `{"reason":"x"}`)
	// a version the source has no build of: not the tenant's to take back (the server's may)
	call(404, "POST", T+"/catalogue/extensions/geo_tools/versions/9.9/take-back", ta, `{"reason":"x"}`)
	r = call(200, "POST", W, ta, `{"reason":"CVE-2026-0001"}`)
	var tb struct {
		Source, Name, Version, Reason string
		Already                       bool
		Builds                        []string
		Rows                          []map[string]any
	}
	if json.Unmarshal(r.body, &tb) != nil || tb.Source != "tenant:acme" || tb.Version != "1.0" || tb.Already || len(tb.Builds) != 1 ||
		tb.Builds[0] != build || len(tb.Rows) != 2 || tb.Rows[0]["reason"] != "CVE-2026-0001" || tb.Rows[0]["source"] != "tenant:acme" {
		t.Fatalf("taken back: %s", r.body)
	}
	for _, gone := range []string{"written_by", "fanned"} {
		if _, ok := tb.Rows[0][gone]; ok {
			t.Fatalf("a row's %s: %s", gone, r.body)
		}
	}
	// the same reason again changes nothing
	if r := call(200, "POST", W, ta, `{"reason":"CVE-2026-0001"}`); r.json(t)["already"] != true || len(r.json(t)["rows"].([]any)) != 0 {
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
	if rel["withdrawn"] != true || rel["withdrawn_reason"] != "CVE-2026-0001" {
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
		!strings.Contains(string(r.body), `"withdrawn_at"`) || !strings.Contains(string(r.body), `"withdrawn_reason":"CVE-2026-0001"`) {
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

	// a purged build's tombstone is a build of its version: the tenant takes it back
	r = m.upload(t, T+"/catalogue/extensions/geo_tools/builds?version=1.1&platform=linux_amd64", key, built(t, "1.1", "geo_tools_duckdb_cpp_init"))
	if r.status != 201 {
		t.Fatalf("1.1: %d %s", r.status, r.body)
	}
	call(204, "DELETE", T+"/catalogue/builds/"+r.json(t)["id"].(string), ta, "")
	if r := call(200, "POST", T+"/catalogue/extensions/geo_tools/versions/1.1/take-back", ta, `{"reason":"x"}`); len(r.json(t)["rows"].([]any)) != 2 {
		t.Fatalf("a tombstone's version: %s", r.body)
	}

	// the tenant's list: its own source's rows, paged; never another's or an installer's
	const L = T + "/catalogue/take-backs"
	if rows := call(200, "GET", L, ta, "").json(t)["take_backs"].([]any); len(rows) != 4 {
		t.Fatalf("the tenant's take-backs: %v", rows)
	}
	if rows := call(200, "GET", L+"?name=geo_tools&version=1.0", ta, "").json(t)["take_backs"].([]any); len(rows) != 2 {
		t.Fatalf("a version's: %v", rows)
	}
	page := call(200, "GET", L+"?limit=3", ta, "").json(t)
	next, _ := page["next"].(string)
	if len(page["take_backs"].([]any)) != 3 || next == "" {
		t.Fatalf("a page: %v", page)
	}
	if rows := call(200, "GET", L+"?limit=3&cursor="+next, ta, "").json(t)["take_backs"].([]any); len(rows) != 1 {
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
	// spec 0053 phase 5b-5: an upstream named by its name (upstream:<id> is no name of it); the
	// not-found says the forms
	if r := call(404, "POST", S+"/upstream:"+upstream+"/extensions/json/versions/1.0/take-back", sa, `{"reason":"x"}`); !strings.Contains(r.json(t)["detail"].(string), "upstream:<name>") {
		t.Fatalf("an upstream by its stored form: %s", r.body)
	}
	if r := call(404, "GET", S+"/take-backs?source=upstream:nope", sa, ""); !strings.Contains(r.json(t)["detail"].(string), "upstream-id:<id>") {
		t.Fatalf("an unknown upstream's list: %s", r.body)
	}
	// the upstream's answer shows its id, which names its source once it is removed (upstream-id:<id>)
	if r := call(200, "GET", "/api/v1/upstreams/repo", sa, ""); r.json(t)["id"] != upstream {
		t.Fatalf("the upstream's id: %s", r.body)
	}
	// a version not arrived yet: the server's to take back
	if r := call(200, "POST", S+"/upstream:repo/extensions/json/versions/1.0/take-back", sa, `{"reason":"pulled"}`); r.json(t)["source"] != "upstream:repo" ||
		len(r.json(t)["rows"].([]any)) != 1 {
		t.Fatalf("the server's take-back of an upstream's: %s", r.body)
	}
	// the server takes back what the tenant took back: taken back again, the rows' reason its own,
	// served in the channel's snapshot from then on
	r = call(200, "POST", S+"/tenant:acme/extensions/geo_tools/versions/1.0/take-back", sa, `{"reason":"CVE-2026-0002"}`)
	if r.json(t)["already"] != true || len(r.json(t)["rows"].([]any)) != 2 || strings.Contains(string(r.body), "written_by") ||
		r.json(t)["rows"].([]any)[0].(map[string]any)["reason"] != "CVE-2026-0002" {
		t.Fatalf("the server's take-back: %s", r.body)
	}
	if r := call(200, "GET", T+"/channels/prod/extensions/geo_tools", ta, ""); !strings.Contains(string(r.body), `"withdrawn_reason":"CVE-2026-0002"`) {
		t.Fatalf("the index's row after the server's reason: %s", r.body)
	}
	// a take-back the server wrote stays the server's: the tenant's again is already, with the
	// server's reason, its rows unchanged (post-PR review)
	if r := call(200, "POST", W, ta, `{"reason":"superseded by 1.1"}`); r.json(t)["already"] != true || len(r.json(t)["rows"].([]any)) != 0 ||
		r.json(t)["reason"] != "CVE-2026-0002" {
		t.Fatalf("the tenant over the server's take-back: %s", r.body)
	}
	// who took it back: masked for the tenant (its list and its events), as the server wrote it at the
	// server
	const raw = "ops|root"
	if r := call(200, "GET", L+"?name=geo_tools&version=1.0", ta, ""); strings.Contains(string(r.body), raw) ||
		strings.Count(string(r.body), `"by":"server"`) != 2 {
		t.Fatalf("the tenant's rows taken by the server: %s", r.body)
	}
	if r := call(200, "GET", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", sa, ""); strings.Count(string(r.body), raw) != 2 {
		t.Fatalf("the server's rows: %s", r.body)
	}
	if r := call(200, "GET", T+"/events?kind=catalogue.withdrawn", ta, ""); strings.Contains(string(r.body), raw) ||
		!strings.Contains(string(r.body), `"by":"server"`) {
		t.Fatalf("the tenant's events of the server's take-back: %s", r.body)
	}
	if r := call(200, "GET", "/api/v1/events?kind=catalogue.withdrawn", sa, ""); !strings.Contains(string(r.body), `"by":"server:`+raw) {
		t.Fatalf("the server's events of its take-back: %s", r.body)
	}
	if rows := call(200, "GET", S+"/take-backs", sa, "").json(t)["take_backs"].([]any); len(rows) != 5 {
		t.Fatalf("every take-back: %v", rows)
	}
	for _, src := range []string{"upstream:repo", "upstream-id:" + upstream} {
		if rows := call(200, "GET", S+"/take-backs?source="+url.QueryEscape(src), sa, "").json(t)["take_backs"].([]any); len(rows) != 1 ||
			rows[0].(map[string]any)["source"] != "upstream:repo" {
			t.Fatalf("an upstream's take-backs by %s: %v", src, rows)
		}
	}

	// lifts: the server's alone (the tenant's route lifts nothing)
	call(405, "DELETE", L+"?name=geo_tools&version=1.1", ta, "")
	call(405, "DELETE", L+"?name=geo_tools&version=1.1", sa, "")
	call(400, "DELETE", S+"/take-backs?name=geo_tools&version=1.0", sa, "")
	call(400, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools", sa, "")
	if r := call(200, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.1", sa, ""); len(r.json(t)["lifted"].([]any)) != 2 {
		t.Fatalf("the server's lift of a tombstone's version: %s", r.body)
	}
	if r := call(200, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", sa, ""); len(r.json(t)["lifted"].([]any)) != 2 ||
		len(r.json(t)["builds"].([]any)) != 1 {
		t.Fatalf("the server's lift: %s", r.body)
	}
	call(404, "DELETE", S+"/take-backs?source=tenant:acme&name=geo_tools&version=1.0", sa, "")
	if r := m.call(t, "GET", geoPath, m.toks["install"], ""); r.status != 200 {
		t.Fatalf("served after the lift: %d", r.status)
	}
	if r := call(200, "GET", T+"/events?kind=catalogue.lift", ta, ""); strings.Contains(string(r.body), raw) ||
		strings.Count(string(r.body), `"by":"server"`) != 2 {
		t.Fatalf("the tenant's lift events: %s", r.body)
	}
	if r := call(200, "GET", "/api/v1/events?kind=catalogue.lift", sa, ""); strings.Count(string(r.body), `"by":"server:`+raw) != 2 {
		t.Fatalf("the server's lift events: %s", r.body)
	}
}
