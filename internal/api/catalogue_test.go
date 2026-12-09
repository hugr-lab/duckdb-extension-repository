package api_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0033: publishing into the catalogue only (spec 0053 phase 5b-1: a tenant administrator's
// upload by hand, never an extension's or a channel's administrator's) answers the build (201, 200
// for the same body), refuses current, and another body of the version (409; spec 0053 phase 5a-3:
// the tenant's own source's too); a tenant administrator purges an entry no release holds (a
// tombstone, purged again 404).
func TestCatalogueRoutes(t *testing.T) {
	m := newMgmt(t)
	const P = "/api/v1/tenants/acme/catalogue/extensions/"
	for sub, on := range map[string]tenants.GrantOn{"wide": {Package: "newext"}, "chan": {Channel: "prod", Package: "newext"}} {
		if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|"+sub, []string{"admin"}, on); err != nil {
			t.Fatal(err)
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	ta := m.toks["tenant admin"]
	// spec 0053 phase 5b-1: publish is no grant's verb
	if r := m.call(t, "POST", "/api/v1/tenants/acme/grants", ta, `{"principal":"subject:corp|ci","verbs":["publish"]}`); r.status != 400 ||
		!strings.Contains(string(r.body), "publish is no grant verb") {
		t.Fatalf("a publish grant: %d %s", r.status, r.body)
	}
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	q := "/builds?version=1.0&platform=linux_amd64"
	for who, token := range map[string]string{"a channel's extension administrator": tok("chan"), "the extension's administrator": tok("wide"),
		"a channel's administrator": m.toks["channel adm"]} {
		if r := m.upload(t, P+"newext"+q, token, file); r.status != 404 {
			t.Fatalf("%s: %d %s", who, r.status, r.body)
		}
	}
	if r := m.upload(t, P+"newext"+q+"&current=false", ta, file); r.status != 400 {
		t.Fatalf("current: %d %s", r.status, r.body)
	}
	r := m.upload(t, P+"newext"+q, ta, file)
	if r.status != 201 || r.json(t)["visibility"] != "private" || r.json(t)["slot"] != "v2.0.0" {
		t.Fatalf("published: %d %s", r.status, r.body)
	}
	id, _ := r.json(t)["id"].(string)
	if r := m.upload(t, P+"newext"+q, ta, file); r.status != 200 {
		t.Fatalf("again: %d %s", r.status, r.body)
	}
	// spec 0053 phase 5a-3: the tenant's own source is one version, one body, as every source's
	if r := m.upload(t, P+"newext"+q, ta, built(t, "1.0", "newext_duckdb_cpp_init", "x")); r.status != 409 {
		t.Fatalf("another body from the tenant's source: %d %s", r.status, r.body)
	}
	const D = "/api/v1/tenants/acme/catalogue/builds/"
	if r := m.call(t, "DELETE", D+id, tok("wide"), ""); r.status != 404 {
		t.Fatalf("an extension's administrator purges: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", D+id, ta, ""); r.status != 204 {
		t.Fatalf("purged: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", D+id, ta, ""); r.status != 404 {
		t.Fatalf("purged again: %d %s", r.status, r.body)
	}
}
