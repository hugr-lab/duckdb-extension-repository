package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-3: a server row (as the relay or a bundle writes one) in a repository upstream's
// entry. The tenant lists it with level server, and its own row of the entry with level tenant, which
// then wins; the tenant's removal or visibility change of a server row is 403 forbidden. The server's
// routes (GET /api/v1/licenses, DELETE …/{name}, POST …/{name}/public|private, ?source=upstream:<id>
// required on a write) are a server administrator's (a tenant's token 404), name the entry as
// upstream:<id>, and tell their writes at the server.
func TestServerLicenceRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T, S = "/api/v1/tenants/acme/licenses", "/api/v1/licenses"
	call := func(want int, method, path, tok, body string, h ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, h...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	up := m.repoUpstream(t, "relay")
	entry := store.UpstreamSource(up)
	put := func(tenantID, plan string) {
		t.Helper()
		l := store.License{TenantID: tenantID, Name: "tresor", Entry: entry, LicenseID: "lic-" + plan, Issuer: "https://issuer.example",
			HolderID: "acme", Plan: plan, Token: "t." + plan, Key: "kid", IssuedAt: 1, ExpiresAt: 4102444800, GraceUntil: 4103049600,
			Source: store.LicenseImport, Visibility: store.Private, Actor: "os:1:t"}
		if tenantID == "" {
			l.Source, l.UpstreamID = store.LicenseUpstream, up
		}
		if err := m.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) }); err != nil {
			t.Fatal(err)
		}
	}
	put("", "relayed")

	r := call(200, "GET", T, ta, "")
	ls := r.json(t)["licenses"].([]any)
	if len(ls) != 1 || ls[0].(map[string]any)["level"] != store.LevelServer || ls[0].(map[string]any)["entry"] != "upstream:relay" ||
		ls[0].(map[string]any)["upstream"] != "relay" || ls[0].(map[string]any)["plan"] != "relayed" {
		t.Fatalf("the tenant's list: %s", r.body)
	}
	if r := call(200, "GET", T+"/tresor", ta, ""); r.json(t)["level"] != store.LevelServer {
		t.Fatalf("the tenant's read: %s", r.body)
	}
	for _, c := range []struct{ method, path string }{{"DELETE", T + "/tresor?source=upstream:relay"},
		{"POST", T + "/tresor/public?source=upstream:relay"}} {
		if r := call(403, c.method, c.path, ta, "", "If-Match", "*"); r.json(t)["type"] != "urn:kista:problem:forbidden" ||
			!strings.Contains(string(r.body), "server row") {
			t.Fatalf("%s %s: %s", c.method, c.path, r.body)
		}
	}

	// the server's routes
	call(404, "GET", S, ta, "")
	call(404, "DELETE", S+"/tresor?source="+entry, ta, "", "If-Match", "*")
	r = call(200, "GET", S, sa, "")
	ls = r.json(t)["licenses"].([]any)
	if len(ls) != 1 || ls[0].(map[string]any)["entry"] != entry || ls[0].(map[string]any)["level"] != store.LevelServer {
		t.Fatalf("the server's list: %s", r.body)
	}
	if r := call(200, "GET", S+"?source="+entry, sa, ""); len(r.json(t)["licenses"].([]any)) != 1 {
		t.Fatalf("one entry's: %s", r.body)
	}
	if r := call(200, "GET", S+"?source=tenant:acme", sa, ""); len(r.json(t)["licenses"].([]any)) != 0 {
		t.Fatalf("the tenant's source holds no server row: %s", r.body)
	}
	call(400, "GET", S+"?source=upstream:nope", sa, "")
	call(400, "GET", S+"?type=nope", sa, "")
	call(428, "DELETE", S+"/tresor?source="+entry, sa, "")
	call(400, "DELETE", S+"/tresor", sa, "", "If-Match", "*")
	call(404, "DELETE", S+"/other?source="+entry, sa, "", "If-Match", "*")
	r = call(200, "POST", S+"/tresor/public?source="+entry, sa, "", "If-Match", versionTag(1))
	if r.json(t)["visibility"] != store.Public || r.json(t)["entry"] != entry {
		t.Fatalf("made public: %s", r.body)
	}
	call(412, "POST", S+"/tresor/private?source="+entry, sa, "", "If-Match", versionTag(1))

	// the tenant's own row of the entry wins in the tenant; the server's list keeps the server row
	put(m.tenantID(t), "own")
	r = call(200, "GET", T, ta, "")
	if ls := r.json(t)["licenses"].([]any); len(ls) != 1 || ls[0].(map[string]any)["level"] != store.LevelTenant ||
		ls[0].(map[string]any)["plan"] != "own" {
		t.Fatalf("the tenant's own row winning: %s", r.body)
	}
	call(204, "DELETE", S+"/tresor?source="+entry, sa, "", "If-Match", versionTag(2))
	call(404, "DELETE", S+"/tresor?source="+entry, sa, "", "If-Match", "*")
	if r := call(200, "GET", T+"/tresor", ta, ""); r.json(t)["level"] != store.LevelTenant {
		t.Fatalf("the tenant's row after the server row went: %s", r.body)
	}
	// the server's writes told at the server, naming the entry as its routes do
	evs, err := m.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Since: time.Now().Add(-time.Hour), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, ev := range evs {
		if strings.HasPrefix(ev.Kind, "license.") && strings.Contains(ev.Data, `"source":"`+entry+`"`) {
			kinds[ev.Kind] = true
		}
	}
	if !kinds["license.change"] || !kinds["license.remove"] {
		t.Fatalf("the server's events: %v", kinds)
	}
	if tevs, err := m.st.ListEvents(ctx, m.tenantID(t), store.EventFilter{Kind: "license.remove", Limit: 10}); err != nil || len(tevs) != 0 {
		t.Fatalf("a server row's removal told in the tenant: %+v %v", tevs, err)
	}
}
