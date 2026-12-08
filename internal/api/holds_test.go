package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0033 phase A2, spec 0053 phase 4d: a channel's administrators set its channel's hold (the one
// delay); a source's hold is gone: an upstream's and a publisher's hold routes are unknown, a
// publication into the catalogue is available at once; revoking a publisher key with purge_held
// purges what it published that no release holds (spec 0053 phase 5a-3: the tenant's key, its
// entries of the tenant's own source; an administrator's entry stays).
func TestHoldRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, carl := m.toks["tenant admin"], m.toks["channel adm"]
	const T = "/api/v1/tenants/acme"
	if r := m.call(t, "POST", T+"/upstreams", ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`); r.status != 201 {
		t.Fatalf("an upstream: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", T+"/upstreams/core/hold", ta, `{"hold":"1h"}`); r.status != 404 {
		t.Fatalf("an upstream's hold: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/upstreams/core", ta, ""); r.status != 200 || strings.Contains(string(r.body), `"hold"`) {
		t.Fatalf("the upstream: %d %s", r.status, r.body)
	}
	// a channel's hold, its administrators'
	for who, want := range map[string]int{"install": 404, "ext admin": 404, "channel adm": 200, "tenant admin": 200} {
		if r := m.call(t, "GET", T+"/channels/prod/hold", m.toks[who], ""); r.status != want {
			t.Errorf("%s reads prod's hold: %d", who, r.status)
		}
	}
	if r := m.call(t, "PUT", T+"/channels/prod/hold", carl, `{"hold":"2h"}`); r.status != 200 || r.json(t)["hold"] != "2h0m0s" {
		t.Fatalf("a channel's hold: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/channels/prod/hold", carl, ""); r.json(t)["hold"] != "2h0m0s" {
		t.Fatalf("the channel's hold read: %s", r.body)
	}
	for body, want := range map[string]int{`{"hold":"-1h"}`: 400, `{"hold":"x"}`: 400, `{}`: 400, `{"hold":"2200h"}`: 400, `{"hold":"1.5s"}`: 400} {
		if r := m.call(t, "PUT", T+"/channels/prod/hold", carl, body); r.status != want {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	if r := m.call(t, "PUT", T+"/channels/prod/hold", carl, `{"hold":"0"}`); r.status != 200 || r.json(t)["hold"] != "0s" {
		t.Fatalf("no hold: %d %s", r.status, r.body)
	}
	// a key: no hold; its publication is available at once
	ci := m.addKey(t, ta, "acme")
	if r := m.call(t, "PUT", T+"/publishers/ci/hold", ta, `{"hold":"1h"}`); r.status != 404 {
		t.Fatalf("a publisher's hold: %d %s", r.status, r.body)
	}
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	q := "?version=1.0&platform=linux_amd64"
	r := m.upload(t, T+"/catalogue/extensions/newext/builds"+q, ci, file)
	if b := r.json(t); r.status != 201 || b["state"] != "available" || b["available_at"] != nil {
		t.Fatalf("into the catalogue: %d %s", r.status, r.body)
	}
	id := r.json(t)["id"].(string)
	if r := m.call(t, "GET", T+"/catalogue?name=newext", ta, ""); strings.Contains(string(r.body), `"held"`) {
		t.Fatalf("the catalogue's entry: %s", r.body)
	}
	// placed by a channel administrator holding promote (admin does not imply it); early is no
	// member of the placement
	const P = T + "/channels/prod/extensions/newext/releases/place"
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|carl", []string{"promote"}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "POST", P, carl, `{"source":"tenant:acme","version":"1.0","early":true}`); r.status != 400 {
		t.Fatalf("early: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", P, carl, `{"source":"tenant:acme","version":"1.0"}`); r.status != 201 {
		t.Fatalf("placed: %d %s", r.status, r.body)
	}
	// revoking the key with purge_held purges what it published that no release holds (spec 0053);
	// an administrator's entry of the same source, placed nowhere, stays
	if r := m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.1&platform=linux_amd64", ci, built(t, "1.1", "newext_duckdb_cpp_init")); r.status != 201 {
		t.Fatalf("1.1: %d %s", r.status, r.body)
	}
	own := m.catalogueEntry(t, "newext", "1.2")
	key := m.signers[ci].id
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+key+"?purge_held=maybe", ta, ""); r.status != 400 {
		t.Fatalf("purge_held=maybe: %d %s", r.status, r.body)
	}
	// the answer lists what it purged, and the entry placed it kept, revoked, with its channels
	r = m.call(t, "DELETE", T+"/publisher-keys/"+key+"?purge_held=true", ta, "")
	var purge struct {
		Purged []struct{ Build, Version string } `json:"purged"`
		Kept   []struct {
			Build, Version string
			Channels       int
		} `json:"kept"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &purge) != nil || len(purge.Purged) != 1 || purge.Purged[0].Version != "1.1" ||
		len(purge.Kept) != 1 || purge.Kept[0].Build != id || purge.Kept[0].Channels != 1 {
		t.Fatalf("revoked: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/catalogue/tenant:acme/extensions/newext", ta, ""); strings.Contains(string(r.body), `"1.1"`) ||
		!strings.Contains(string(r.body), id) || !strings.Contains(string(r.body), `"revoked_at"`) || !strings.Contains(string(r.body), own.ID) {
		t.Fatalf("after the purge: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/catalogue?name=newext", ta, ""); !strings.Contains(string(r.body), `"revoked":["1.0"]`) {
		t.Fatalf("the catalogue after the purge: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/events?kind=publisher.key.remove", ta, ""); !strings.Contains(string(r.body), id) ||
		!strings.Contains(string(r.body), `"subject":"tenant:acme"`) || !strings.Contains(string(r.body), `"key":"`+key+`"`) {
		t.Fatalf("the key's removal event, with the entry kept: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/events?kind=catalogue.purge", ta, ""); !strings.Contains(string(r.body), "publisher.key.remove") ||
		!strings.Contains(string(r.body), `"key":"`+key+`"`) {
		t.Fatalf("the purge's event: %s", r.body)
	}
}
