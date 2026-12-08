package api_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0037 PR 1 named a publisher by its id in its answers, a signed whoami, a publication and its
// events; spec 0053 phase 5a-3 removes publishers: a key's publication and a tenant principal's are
// both the tenant's own source (tenant:acme), no answer names a publisher, its id or a distributor,
// and the event kinds publisher.add and publisher.remove are no kind any more (a filter of them is
// 400).
func TestPublisherIDs(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	clean := func(r resp, what string) {
		t.Helper()
		for _, member := range []string{"publisher", "distributor", "license_keys"} {
			if strings.Contains(string(r.body), member) {
				t.Fatalf("%s names %s: %s", what, member, r.body)
			}
		}
	}
	call(404, "GET", T+"/publishers", ta, "")
	ownKey := m.addKey(t, ta, "acme")
	clean(call(200, "GET", T+"/whoami", ownKey, ""), "a signed whoami")

	q := "?version=1.0&platform=linux_amd64"
	r := m.upload(t, T+"/catalogue/extensions/own_ext/builds"+q, ownKey, built(t, "1.0", "own_ext_duckdb_cpp_init"))
	if r.status != 201 || r.json(t)["source"] != "tenant:acme" {
		t.Fatalf("a key's publication: %d %s", r.status, r.body)
	}
	clean(r, "a key's publication")
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|tom", []string{"publish"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	r = m.upload(t, T+"/catalogue/extensions/tom_ext/builds"+q, ta, built(t, "1.0", "tom_ext_duckdb_cpp_init"))
	if r.status != 201 || r.json(t)["source"] != "tenant:acme" {
		t.Fatalf("a tenant principal's publication: %d %s", r.status, r.body)
	}
	clean(r, "a tenant principal's publication")

	for _, kind := range []string{"publisher.add", "publisher.remove"} {
		call(400, "GET", T+"/events?kind="+kind, ta, "")
	}
	if r := call(200, "GET", "/api/v1/event-kinds", "", ""); strings.Contains(string(r.body), `"publisher.add"`) ||
		strings.Contains(string(r.body), `"publisher.remove"`) || !strings.Contains(string(r.body), `"publisher.key.add"`) {
		t.Fatalf("the event kinds: %s", r.body)
	}
}
