package api_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-5: every tenant reads every source. GET …/catalogue/sources (P24) lists the
// tenants and the upstreams, removed ones included, with a live upstream's kind, mode, fetch mode and
// visibility and nothing else of it: the catalogue's readers'. Another tenant's own source is followed
// and placed by hand, never another tenant's upstream (400, the interim); a release of another
// source's build shows only who placed it and how; another source's metadata is read without who
// wrote it, and not written (403).
func TestCatalogueSources(t *testing.T) {
	m := newMgmt(t)
	ta, oa, sa := m.toks["tenant admin"], m.toks["other admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, h ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, h...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	up := m.repoUpstream(t, "repo")
	gone := m.repoUpstream(t, "gone")
	if err := store.ExecRaw(ctx, m.st, "UPDATE sources SET removed_at = ? WHERE kind = 'upstream' AND id = ?", store.TimeArg(m.st, m.st.Now()), gone); err != nil {
		t.Fatal(err)
	}
	if err := store.ExecRaw(ctx, m.st, "DELETE FROM upstreams WHERE id = ?", gone); err != nil {
		t.Fatal(err)
	}
	sources := func(tok, tenant string) map[string]map[string]any {
		t.Helper()
		r := call(200, "GET", "/api/v1/tenants/"+tenant+"/catalogue/sources", tok, "")
		for _, hidden := range []string{"prefix", "credential", "https://", "keys"} {
			if strings.Contains(string(r.body), hidden) {
				t.Fatalf("the sources tell %s: %s", hidden, r.body)
			}
		}
		out := map[string]map[string]any{}
		for _, x := range r.json(t)["sources"].([]any) {
			out[x.(map[string]any)["source"].(string)] = x.(map[string]any)
		}
		return out
	}
	srcs := sources(oa, "other")
	if s := srcs["tenant:acme"]; s == nil || s["kind"] != "tenant" || s["name"] != "acme" || s["upstream"] != nil {
		t.Fatalf("acme's own source: %v", srcs)
	}
	if s := srcs["tenant:other"]; s == nil || s["kind"] != "tenant" {
		t.Fatalf("other's own source: %v", srcs)
	}
	if u, _ := srcs["upstream:repo"]["upstream"].(map[string]any); u == nil || srcs["upstream:repo"]["kind"] != "upstream" || u["kind"] != "repository" ||
		u["mode"] != "mirror" || u["fetch"] != "eager" || u["visibility"] != "public" {
		t.Fatalf("an upstream: %v", srcs["upstream:repo"])
	}
	if s := srcs["upstream-id:"+gone]; s == nil || s["removed"] != true || s["name"] != "gone" || s["upstream"] != nil {
		t.Fatalf("a removed upstream: %v", srcs)
	}
	if len(sources(ta, "acme")) != len(srcs) || len(sources(sa, "acme")) != len(srcs) {
		t.Fatal("the list differs by reader")
	}
	for _, who := range []string{"install", "ext admin", "channel adm"} {
		call(404, "GET", "/api/v1/tenants/acme/catalogue/sources", m.toks[who], "")
	}

	// other reads acme's entry, follows acme's own source and places from it; never acme's upstream
	if r := call(200, "GET", "/api/v1/tenants/other/catalogue?source=tenant:acme", oa, ""); !strings.Contains(string(r.body), `"name":"tresor"`) {
		t.Fatalf("other's catalogue of acme's source: %s", r.body)
	}
	call(200, "GET", "/api/v1/tenants/other/catalogue/tenant:acme/extensions/tresor", oa, "")
	if _, err := m.env.ten.CreateChannel(ctx, admin, "other", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetChannelVersions(ctx, admin, "other", "prod", []string{"v2.0.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(m.dir, "oprod.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.keys.Add(ctx, admin, "other", "prod", "file:oprod.pem", true); err != nil {
		t.Fatal(err)
	}
	const OC = "/api/v1/tenants/other/channels/prod"
	call(200, "PUT", OC+"/follows/tenant:acme", oa, "")
	for _, path := range []string{OC + "/follows/upstream:repo", OC + "/sources/json"} {
		body := ""
		if strings.HasSuffix(path, "/json") {
			body = `{"source":"upstream:repo","mode":"manual"}`
		}
		if r := call(400, "PUT", path, oa, body); !strings.Contains(string(r.body), "another tenant's upstream") {
			t.Fatalf("PUT %s: %s", path, r.body)
		}
	}
	call(201, "POST", OC+"/extensions/tresor/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`) // promote: not implied by admin
	rels := call(200, "GET", OC+"/extensions/tresor/releases", oa, "").json(t)["releases"].([]any)
	if len(rels) != 1 {
		t.Fatalf("other's releases: %v", rels)
	}
	rel := rels[0].(map[string]any)
	prov, _ := rel["provenance"].(map[string]any)
	keys := make([]string, 0, len(prov))
	for k := range prov {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if rel["source"] != "tenant:acme" || !slices.Equal(keys, []string{"placed", "placed_by"}) {
		t.Fatalf("a release of another tenant's build: %v", rel)
	}
	// metadata: other reads acme's without who wrote it, and writes none of it
	const meta = "/catalogue/tenant:acme/extensions/tresor/meta"
	call(200, "PUT", "/api/v1/tenants/acme"+meta, ta, `{"summary":"Secrets"}`)
	if r := call(200, "GET", "/api/v1/tenants/acme"+meta, ta, "").json(t); r["set_by"] == nil || r["summary"] != "Secrets" {
		t.Fatalf("acme reads its own: %v", r)
	}
	if r := call(200, "GET", "/api/v1/tenants/other"+meta, oa, "").json(t); r["set_by"] != nil || r["summary"] != "Secrets" {
		t.Fatalf("other reads acme's: %v", r)
	}
	if r := call(403, "PUT", "/api/v1/tenants/other"+meta, oa, `{"summary":"x"}`); r.json(t)["type"] != "urn:kista:problem:forbidden" {
		t.Fatalf("other writes acme's: %s", r.body)
	}
	_ = up
}
