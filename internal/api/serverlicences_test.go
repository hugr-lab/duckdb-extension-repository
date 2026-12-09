package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-3: a server row (as the relay or a bundle writes one) in a repository upstream's
// entry. The tenant lists it with level server and the ETag "s<N>", and its own row of the entry beside
// it with "v<N>"; the tenant's removal or visibility change of a server row is 403 forbidden, and so is
// a tenant write with a server row's tag, which never touches the tenant's own row (the reviewers'
// probe); an import with one makes the tenant's own. The server's routes (GET /api/v1/licenses,
// DELETE …/{name}, POST …/{name}/public|private, ?source=upstream:<id> required on a write, "s<N>" or
// "*" in If-Match) are a server administrator's (a tenant's token 404), name the entry as
// upstream:<id> with the upstream and its tenant, and tell their writes at the server and in the
// tenant whose sources hold the entry. Another tenant lists none of it, and its writes naming the
// entry by id answer as for an entry that does not exist (no oracle).
func TestServerLicenceRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, sa, oa := m.toks["tenant admin"], m.toks["server admin"], m.toks["other admin"]
	const T, S, O = "/api/v1/tenants/acme/licenses", "/api/v1/licenses", "/api/v1/tenants/other/licenses"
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
			Visibility: store.Private, Actor: "os:1:t"}
		if err := m.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) }); err != nil {
			t.Fatal(err)
		}
	}
	put("", "relayed")
	field := func(r resp, i int, k string) any { return r.json(t)["licenses"].([]any)[i].(map[string]any)[k] }

	r := call(200, "GET", T, ta, "")
	if len(r.json(t)["licenses"].([]any)) != 1 || field(r, 0, "level") != store.LevelServer || field(r, 0, "entry") != "upstream:relay" ||
		field(r, 0, "upstream") != "relay" || field(r, 0, "plan") != "relayed" || field(r, 0, "etag") != `"s1"` || field(r, 0, "source") != "upstream" {
		t.Fatalf("the tenant's list: %s", r.body)
	}
	if r := call(200, "GET", T+"/tresor", ta, ""); r.json(t)["level"] != store.LevelServer || r.header.Get("ETag") != `"s1"` {
		t.Fatalf("the tenant's read: %s %s", r.header.Get("ETag"), r.body)
	}
	for _, c := range []struct{ method, path string }{{"DELETE", T + "/tresor?source=upstream:relay"},
		{"POST", T + "/tresor/public?source=upstream:relay"}} {
		for _, tag := range []string{"*", `"s1"`} {
			if r := call(403, c.method, c.path, ta, "", "If-Match", tag); r.json(t)["type"] != "urn:kista:problem:forbidden" ||
				!strings.Contains(string(r.body), "server row") {
				t.Fatalf("%s %s (%s): %s", c.method, c.path, tag, r.body)
			}
		}
	}

	// the server's routes
	call(404, "GET", S, ta, "")
	call(404, "DELETE", S+"/tresor?source="+entry, ta, "", "If-Match", "*")
	r = call(200, "GET", S, sa, "")
	if len(r.json(t)["licenses"].([]any)) != 1 || field(r, 0, "entry") != entry || field(r, 0, "level") != store.LevelServer ||
		field(r, 0, "upstream") != "relay" || field(r, 0, "upstream_tenant") != "acme" || field(r, 0, "etag") != `"s1"` {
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
	call(412, "POST", S+"/tresor/public?source="+entry, sa, "", "If-Match", versionTag(1)) // a tenant row's tag
	r = call(200, "POST", S+"/tresor/public?source="+entry, sa, "", "If-Match", `"s1"`)
	if r.json(t)["visibility"] != store.Public || r.json(t)["entry"] != entry || r.header.Get("ETag") != `"s2"` {
		t.Fatalf("made public: %s %s", r.header.Get("ETag"), r.body)
	}
	call(412, "POST", S+"/tresor/private?source="+entry, sa, "", "If-Match", `"s1"`)

	// the tenant's own row of the entry, beside the server row (its own first)
	put(m.tenantID(t), "own")
	r = call(200, "GET", T, ta, "")
	if len(r.json(t)["licenses"].([]any)) != 2 || field(r, 0, "level") != store.LevelTenant || field(r, 0, "etag") != `"v1"` ||
		field(r, 1, "level") != store.LevelServer || field(r, 1, "etag") != `"s2"` {
		t.Fatalf("the tenant's rows of one entry: %s", r.body)
	}
	// the probe: a DELETE with the server row's tag, whose number is the tenant's row's version too
	call(403, "DELETE", T+"/tresor?source=upstream:relay", ta, "", "If-Match", `"s1"`)
	if n, err := store.CountRaw(ctx, m.st, "licenses", "tenant_id = ?", m.tenantID(t)); err != nil || n != 1 {
		t.Fatalf("a server row's tag removed the tenant's row: %d %v", n, err)
	}
	call(204, "DELETE", T+"/tresor?source=upstream:relay", ta, "", "If-Match", `"v1"`)
	call(204, "DELETE", S+"/tresor?source="+entry, sa, "", "If-Match", `"s2"`)
	call(404, "DELETE", S+"/tresor?source="+entry, sa, "", "If-Match", "*")

	// the server's writes told at the server, naming the entry as its routes do, and in the tenant
	// whose sources hold it, as the tenant names it
	evs := func(tenantID string) map[string]bool {
		t.Helper()
		es, err := m.st.ListEvents(ctx, tenantID, store.EventFilter{Since: time.Now().Add(-time.Hour), Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, e := range es {
			for _, src := range []string{entry, "upstream:relay"} {
				if strings.HasPrefix(e.Kind, "license.") && strings.Contains(e.Data, `"source":"`+src+`"`) {
					out[e.Kind+" "+src] = true
				}
			}
		}
		return out
	}
	if got := evs(audit.ServerTenant); !got["license.change "+entry] || !got["license.remove "+entry] {
		t.Fatalf("the server's events: %v", got)
	}
	if got := evs(m.tenantID(t)); !got["license.change upstream:relay"] || !got["license.remove upstream:relay"] {
		t.Fatalf("the tenant's events: %v", got)
	}

	// another tenant: none of it listed; a write naming the entry by id answers as for no entry
	put("", "again")
	if r := call(200, "GET", O, oa, ""); len(r.json(t)["licenses"].([]any)) != 0 {
		t.Fatalf("another tenant lists the server row: %s", r.body)
	}
	probe := call(400, "DELETE", O+"/tresor?source=upstream-id:"+up, oa, "", "If-Match", "*")
	none := call(400, "DELETE", O+"/tresor?source=upstream-id:"+store.NewID(), oa, "", "If-Match", "*")
	if probe.json(t)["type"] != none.json(t)["type"] || !strings.Contains(string(probe.body), "holds no licence") ||
		!strings.Contains(string(none.body), "holds no licence") {
		t.Fatalf("an oracle: %s, for none %s", probe.body, none.body)
	}
}
