package api_test

import (
	"strings"
	"testing"
)

// Spec 0053 phase 5b-1: the server's purge (DELETE /api/v1/catalogue/builds/{id}) is a server
// administrator's, of any source's build: a released one is 409, and releases=drop purges a
// taken-back build's dead releases first (a build not taken back keeps them: 409); releases is drop
// or absent (400); a tombstone is purged again by nobody (404). The tenant's purge of a released
// build is 409; of one no release holds 204, a tombstone keeping its slot: another body of the version
// is 409, the same body published again revives it.
func TestPurgeRoutes(t *testing.T) {
	m := newMgmt(t)
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	const S = "/api/v1/catalogue/builds/"
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	key := m.addKey(t, ta, "acme")
	const q = "?version=1.0&platform=linux_amd64"
	r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, key, built(t, "1.0", "geo_tools_duckdb_cpp_init"))
	if r.status != 201 {
		t.Fatalf("into the catalogue: %d %s", r.status, r.body)
	}
	build := r.json(t)["id"].(string)
	call(201, "POST", T+"/channels/prod/extensions/geo_tools/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`)

	call(404, "DELETE", S+build, ta, "") // a tenant's token on the server's route
	call(400, "DELETE", S+build+"?releases=keep", sa, "")
	if r := call(409, "DELETE", S+build, sa, ""); !strings.Contains(string(r.body), "a release holds the build") {
		t.Fatalf("a released build: %s", r.body)
	}
	call(409, "DELETE", S+build+"?releases=drop", sa, "") // not taken back: its releases are live
	call(409, "DELETE", T+"/catalogue/builds/"+build, ta, "")
	call(200, "POST", T+"/catalogue/extensions/geo_tools/versions/1.0/take-back", ta, `{"reason":"CVE-2026-0001"}`)
	call(409, "DELETE", T+"/catalogue/builds/"+build, ta, "")
	call(409, "DELETE", S+build, sa, "")
	call(204, "DELETE", S+build+"?releases=drop", sa, "")
	call(404, "DELETE", S+build+"?releases=drop", sa, "")
	if rels := call(200, "GET", T+"/channels/prod/extensions/geo_tools/releases", ta, "").json(t)["releases"].([]any); len(rels) != 0 {
		t.Fatalf("the dropped release listed: %v", rels)
	}
	for _, path := range []string{"/api/v1/events?kind=catalogue.purge", T + "/events?kind=catalogue.purge"} {
		tok := sa
		if strings.HasPrefix(path, T) {
			tok = ta
		}
		if r := call(200, "GET", path, tok, ""); !strings.Contains(string(r.body), build) || !strings.Contains(string(r.body), `"releases":1`) {
			t.Fatalf("the purge told (%s): %s", path, r.body)
		}
	}

	// the tenant's purge: a tombstone keeps the slot, the same body revives it
	tile := built(t, "1.0", "tile_duckdb_cpp_init")
	r = m.upload(t, T+"/catalogue/extensions/tile/builds"+q, key, tile)
	if r.status != 201 {
		t.Fatalf("tile: %d %s", r.status, r.body)
	}
	id := r.json(t)["id"].(string)
	call(404, "DELETE", T+"/catalogue/builds/"+id, m.toks["ext admin"], "")
	call(204, "DELETE", T+"/catalogue/builds/"+id, ta, "")
	call(404, "DELETE", T+"/catalogue/builds/"+id, ta, "")
	if r := m.upload(t, T+"/catalogue/extensions/tile/builds"+q, key, built(t, "1.0", "tile_duckdb_cpp_init", "x")); r.status != 409 {
		t.Fatalf("another body of a purged version: %d %s", r.status, r.body)
	}
	if r := m.upload(t, T+"/catalogue/extensions/tile/builds"+q, key, tile); r.status != 201 || r.json(t)["id"] != id {
		t.Fatalf("the same body revives it: %d %s", r.status, r.body)
	}
}

// Spec 0053 phase 5b-1: with publishers.tenant_keys off a tenant's administrators add and remove
// none of its publisher keys (403), a server administrator does; they still read them; a tenant
// principal's upload by hand is 403, a key's publication goes on; the tenant's administrators still
// write its entries' metadata and take back its versions. The tenant's answer says the setting
// (tenant_keys), for its administrators and the server's alike, so the console hides what is refused.
func TestTenantKeysOffRoutes(t *testing.T) {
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
	for _, tok := range []string{ta, sa} {
		if r := call(200, "GET", T, tok, ""); r.json(t)["tenant_keys"] != true {
			t.Fatalf("tenant_keys on: %s", r.body)
		}
	}
	m.apiRel.TenantKeysOff, m.adm.TenantKeysOff = true, true
	for _, tok := range []string{ta, sa} {
		if r := call(200, "GET", T, tok, ""); r.json(t)["tenant_keys"] != false {
			t.Fatalf("tenant_keys off: %s", r.body)
		}
	}
	if r := call(200, "GET", "/api/v1/tenants", sa, ""); !strings.Contains(string(r.body), `"tenant_keys":false`) {
		t.Fatalf("the tenants' list: %s", r.body)
	}
	k := newSigner(t)
	if r := call(403, "POST", T+"/publisher-keys", ta, `{"public_key":"`+k.authKey+`"}`); r.json(t)["type"] != "urn:kista:problem:forbidden" ||
		!strings.Contains(string(r.body), "tenant_keys") {
		t.Fatalf("a tenant administrator's key: %s", r.body)
	}
	call(404, "POST", T+"/publisher-keys", m.toks["install"], `{"public_key":"`+k.authKey+`"}`) // not an administrator: unknown
	key := m.addKey(t, sa, "acme")
	keyID := m.signers[key].id
	if keys := call(200, "GET", T+"/publisher-keys", ta, "").json(t)["keys"].([]any); len(keys) != 1 {
		t.Fatalf("the keys read: %v", keys)
	}
	const q = "?version=1.0&platform=linux_amd64"
	if r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, ta, built(t, "1.0", "geo_tools_duckdb_cpp_init")); r.status != 403 ||
		r.json(t)["type"] != "urn:kista:problem:forbidden" {
		t.Fatalf("a tenant administrator's upload by hand: %d %s", r.status, r.body)
	}
	if r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds"+q, key, built(t, "1.0", "geo_tools_duckdb_cpp_init")); r.status != 201 {
		t.Fatalf("a key's publication: %d %s", r.status, r.body)
	}
	call(200, "PUT", T+"/catalogue/tenant:acme/extensions/geo_tools/meta", ta, `{"summary":"Geography"}`)
	call(200, "POST", T+"/catalogue/extensions/geo_tools/versions/1.0/take-back", ta, `{"reason":"pulled"}`)
	call(403, "DELETE", T+"/publisher-keys/"+keyID, ta, "")
	call(204, "DELETE", T+"/publisher-keys/"+keyID, sa, "")
}
