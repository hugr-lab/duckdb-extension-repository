package api_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0037 PR 1: the answers name a publisher by its id: every publisher answer, a signed whoami,
// a catalogue-only publication (the publisher that published, omitted for a tenant principal's
// publication), and the publisher.add and publisher.remove events. Spec 0053 phase 2: no answer names
// a distributor.
func TestPublisherIDs(t *testing.T) {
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
	idOf := func(r resp) string {
		t.Helper()
		id, _ := r.json(t)["id"].(string)
		if id == "" || strings.Contains(string(r.body), "distributor") || strings.Contains(string(r.body), "license_keys") {
			t.Fatalf("no id, or a removed member: %s", r.body)
		}
		return id
	}

	own := idOf(call(201, "POST", T+"/publishers", ta, `{"name":"own-ci"}`))
	for _, r := range []resp{
		call(200, "GET", T+"/publishers/own-ci", ta, ""),
		call(200, "PUT", T+"/publishers/own-ci/hold", ta, `{"hold":"0s"}`),
	} {
		if idOf(r) != own {
			t.Fatalf("the publisher's id: %s", r.body)
		}
	}
	if r := call(200, "GET", T+"/publishers", ta, ""); !strings.Contains(string(r.body), `"id":"`+own+`"`) {
		t.Fatalf("the list: %s", r.body)
	}
	// a distributor's publisher is no more: the member is not read, the routes are gone
	call(400, "POST", T+"/publishers", sa, `{"name":"enterest-ci","distributor":"enterest"}`)
	call(404, "PUT", T+"/publishers/own-ci/distributor", sa, `{"distributor":"enterest"}`)
	call(404, "POST", T+"/publishers/own-ci/license-keys", sa, "")

	// a signed whoami: the publisher with its id
	ownKey := m.addKey(t, ta, "acme", "own-ci")
	ps := call(200, "GET", T+"/whoami", ownKey, "").json(t)["publishers"].([]any)
	if p := ps[0].(map[string]any); len(ps) != 1 || p["id"] != own || p["publisher"] != "own-ci" || p["distributor"] != nil {
		t.Fatalf("the publisher's whoami: %v", ps)
	}

	// a catalogue-only publication names the publisher that published; a tenant principal's does not
	q := "?version=1.0&platform=linux_amd64"
	call(201, "POST", T+"/grants", ta, `{"principal":"publisher:own-ci","verbs":["publish"]}`)
	if b := m.upload(t, T+"/catalogue/extensions/own_ext/builds"+q, ownKey, built(t, "1.0", "own_ext_duckdb_cpp_init")).json(t); b["publisher_id"] != own ||
		b["distributor"] != nil {
		t.Fatalf("the publisher's publication: %v", b)
	}
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|tom", []string{"publish"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	if r := m.upload(t, T+"/catalogue/extensions/tom_ext/builds"+q, ta, built(t, "1.0", "tom_ext_duckdb_cpp_init")); r.status != 201 ||
		strings.Contains(string(r.body), "publisher_id") || strings.Contains(string(r.body), "distributor") {
		t.Fatalf("a tenant principal's publication: %d %s", r.status, r.body)
	}

	// the events carry the id
	call(204, "DELETE", T+"/publishers/own-ci", ta, "")
	for _, kind := range []string{"publisher.add", "publisher.remove"} {
		if r := call(200, "GET", T+"/events?kind="+kind, ta, ""); !strings.Contains(string(r.body), `"id":"`+own+`"`) {
			t.Fatalf("%s: %s", kind, r.body)
		}
	}
}
