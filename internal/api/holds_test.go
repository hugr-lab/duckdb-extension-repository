package api_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0033 phase A2, spec 0053 phase 4d: a channel's administrators set its channel's hold (the one
// delay); a source's hold is gone: an upstream's and a publisher's hold routes are unknown, a
// publication into the catalogue is available at once.
func TestHoldRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, carl := m.toks["tenant admin"], m.toks["channel adm"]
	const T = "/api/v1/tenants/acme"
	sa := m.toks["server admin"]
	const U = "/api/v1/upstreams" // spec 0053 phase 5b-6: the server's
	if r := m.call(t, "POST", U, sa, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`); r.status != 201 {
		t.Fatalf("an upstream: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", U+"/core/hold", sa, `{"hold":"1h"}`); r.status != 404 {
		t.Fatalf("an upstream's hold: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", U+"/core", sa, ""); r.status != 200 || strings.Contains(string(r.body), `"hold"`) {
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
	if r := m.call(t, "GET", T+"/catalogue/tenant:acme/extensions/newext", ta, ""); !strings.Contains(string(r.body), id) {
		t.Fatalf("the entry's build: %s", r.body)
	}
}

// Spec 0053 phase 5b-1: a key's removal with take_back_since takes back every version of the
// tenant's own source with a build the key published at or after the time, wholly (the reason "its
// publisher key was removed", naming no key: the fingerprint is the removal's event's), and answers
// them; older versions and another key's are not taken back. Any other parameter is 400 (the
// generic "the parameter is take_back_since, once": spec 0053 phase 5c-1, P31, purge_held among
// them); a time that is not RFC 3339 is 400, and so is one in the future (the key stays).
func TestKeyRemovalTakesBack(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	ci, ci2 := m.addKey(t, ta, "acme"), m.addKey(t, ta, "acme")
	publish := func(signer, name, version string) string {
		t.Helper()
		r := m.upload(t, T+"/catalogue/extensions/"+name+"/builds?version="+version+"&platform=linux_amd64", signer,
			built(t, version, name+"_duckdb_cpp_init"))
		if r.status != 201 {
			t.Fatalf("%s %s: %d %s", name, version, r.status, r.body)
		}
		return r.json(t)["id"].(string)
	}
	older := publish(ci, "newext", "1.0")
	publish(ci, "newext", "1.1")
	publish(ci2, "otherext", "1.0")
	// 1.0 arrived before the time
	since := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if err := store.ExecRaw(ctx, m.st, "UPDATE builds SET created_at = ? WHERE id = ?", store.TimeArg(m.st, since.Add(-time.Hour)), older); err != nil {
		t.Fatal(err)
	}
	// placed in staging: the take-back serves it nowhere from then on
	if r := m.call(t, "POST", T+"/channels/staging/extensions/newext/releases/place", m.toks["server admin"],
		`{"source":"tenant:acme","version":"1.1"}`); r.status != 201 {
		t.Fatalf("place: %d %s", r.status, r.body)
	}
	key := m.signers[ci].id
	for q, want := range map[string]string{"?purge_held=true": "the parameter is take_back_since, once", "?take_back_since=yesterday": "RFC 3339",
		"?take_back_since=" + since.Format(time.RFC3339) + "&take_back_since=x": "once", "?x=1": "take_back_since",
		"?take_back_since=" + time.Now().UTC().Add(time.Hour).Format(time.RFC3339): "in the future"} {
		if r := m.call(t, "DELETE", T+"/publisher-keys/"+key+q, ta, ""); r.status != 400 || !strings.Contains(string(r.body), want) {
			t.Errorf("%s: %d %s", q, r.status, r.body)
		}
	}
	r := m.call(t, "DELETE", T+"/publisher-keys/"+key+"?take_back_since="+since.Format(time.RFC3339), ta, "")
	var ans struct {
		TakenBack []map[string]string `json:"taken_back"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &ans) != nil || len(ans.TakenBack) != 1 || ans.TakenBack[0]["name"] != "newext" ||
		ans.TakenBack[0]["version"] != "1.1" {
		t.Fatalf("the key's removal: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/whoami", ci, ""); r.status != 401 {
		t.Errorf("the removed key: %d", r.status)
	}
	// 1.1 taken back wholly (its build's row and the version's); 1.0 and the other key's version are
	// not
	var rows struct {
		TakeBacks []map[string]any `json:"take_backs"`
	}
	r = m.call(t, "GET", T+"/catalogue/take-backs", ta, "")
	if r.status != 200 || json.Unmarshal(r.body, &rows) != nil || len(rows.TakeBacks) != 2 {
		t.Fatalf("the take-backs: %d %s", r.status, r.body)
	}
	fp := m.signers[ci].fp
	for _, row := range rows.TakeBacks {
		if row["name"] != "newext" || row["version"] != "1.1" || row["reason"] != "its publisher key was removed" {
			t.Errorf("a row: %v", row)
		}
		if _, ok := row["written_by"]; ok {
			t.Errorf("a row names its writer: %v", row)
		}
	}
	if r := m.call(t, "GET", T+"/catalogue?name=newext", ta, ""); !strings.Contains(string(r.body), `"withdrawn":["1.1"]`) {
		t.Errorf("the catalogue: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/catalogue?name=otherext", ta, ""); strings.Contains(string(r.body), `"withdrawn"`) {
		t.Errorf("another key's version: %s", r.body)
	}
	// the removal's event and the take-back's act, in the tenant
	if r := m.call(t, "GET", T+"/events?kind=publisher.key.remove", ta, ""); !strings.Contains(string(r.body), `"taken_back":1`) ||
		!strings.Contains(string(r.body), `"take_back_since"`) {
		t.Errorf("the removal's event: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/events?kind=catalogue.withdrawn", ta, ""); !strings.Contains(string(r.body), `"version":"1.1"`) ||
		!strings.Contains(string(r.body), "its publisher key was removed") || strings.Contains(string(r.body), fp) {
		t.Errorf("the take-back's event: %s", r.body)
	}
	if r := m.call(t, "GET", T+"/events?kind=publisher.key.remove", ta, ""); !strings.Contains(string(r.body), fp) {
		t.Errorf("the removal's event names no fingerprint: %s", r.body)
	}
	// a key removed without it takes nothing back (204)
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+m.signers[ci2].id, ta, ""); r.status != 204 {
		t.Errorf("a routine removal: %d %s", r.status, r.body)
	}
}
