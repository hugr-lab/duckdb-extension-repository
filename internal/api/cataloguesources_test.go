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
// sources with a build in the catalogue and the reader's own (its source and its upstreams, removed
// ones included, "own": the owner's, 2026-12-10), with a live upstream's kind, mode, fetch mode and
// visibility and nothing else of it: the catalogue's readers'. Another tenant's own source is followed
// and placed by hand, never another tenant's upstream (400, the interim); a release of another
// source's build shows only who placed it and how, in a list, a release, a placement's answer and an
// index row, its own tenant's all of it (the coordinator's review); another source's metadata is read
// without who wrote it, and not written (403).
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
	upstreamOf := func(s map[string]any) map[string]any {
		u, _ := s["upstream"].(map[string]any)
		if u == nil || s["kind"] != "upstream" || u["kind"] != "repository" || u["mode"] != "mirror" || u["fetch"] != "eager" || u["visibility"] != "public" {
			t.Fatalf("an upstream: %v", s)
		}
		return u
	}
	// other: acme's source (it has builds), its own; neither of acme's upstreams (no build)
	srcs := sources(oa, "other")
	if s := srcs["tenant:acme"]; s == nil || s["kind"] != "tenant" || s["name"] != "acme" || s["upstream"] != nil || s["own"] != nil {
		t.Fatalf("acme's source: %v", srcs)
	}
	if s := srcs["tenant:other"]; s == nil || s["kind"] != "tenant" || s["own"] != true {
		t.Fatalf("other's own source: %v", srcs)
	}
	if len(srcs) != 2 {
		t.Fatalf("other's list: %v", srcs)
	}
	// acme: its own, its upstreams (removed too); not other's source (no build)
	srcs = sources(ta, "acme")
	if s := srcs["tenant:acme"]; s == nil || s["own"] != true {
		t.Fatalf("acme's own source: %v", srcs)
	}
	if upstreamOf(srcs["upstream:repo"]); srcs["upstream:repo"]["own"] != true {
		t.Fatalf("acme's upstream: %v", srcs["upstream:repo"])
	}
	if s := srcs["upstream-id:"+gone]; s == nil || s["removed"] != true || s["name"] != "gone" || s["upstream"] != nil || s["own"] != true {
		t.Fatalf("a removed upstream: %v", srcs)
	}
	if len(srcs) != 3 || len(sources(sa, "acme")) != 3 {
		t.Fatalf("acme's list: %v", srcs)
	}
	// a build lands from acme's upstream: other reads it, not its own
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.UpstreamSource(up), Name: "json", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("6", 64), Origin: store.OriginUpstream, Visibility: store.Public, Checked: true,
			CreatedBy: "system:upstream:acme/repo"}
		if err := tx.FindOrInsertBuild(ctx, m.tenantID(t), &b); err != nil {
			return err
		}
		return tx.SetLanded(ctx, b.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if srcs = sources(oa, "other"); len(srcs) != 3 || srcs["upstream:repo"] == nil || srcs["upstream:repo"]["own"] != nil {
		t.Fatalf("other's list with acme's upstream's build: %v", srcs)
	}
	upstreamOf(srcs["upstream:repo"])
	// a source whose builds are all purged (tombstones) is listed to no other tenant
	solo, err := m.env.ten.CreateTenant(ctx, admin, "solo", "")
	if err != nil {
		t.Fatal(err)
	}
	var soloBuild string
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.TenantSource(solo.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("5", 64), Origin: "admin", Visibility: store.Public, Checked: true, CreatedBy: "os:1:t"}
		err := tx.FindOrInsertBuild(ctx, solo.ID, &b)
		soloBuild = b.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sources(oa, "other")["tenant:solo"] == nil {
		t.Fatal("a source with a build is not listed")
	}
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, "", soloBuild); return err }); err != nil {
		t.Fatal(err)
	}
	if s := sources(oa, "other")["tenant:solo"]; s != nil {
		t.Fatalf("a source holding tombstones only: %v", s)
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
	// the build carries provenance: who published it, with what key, an upstream's credential and URL
	if err := store.ExecRaw(ctx, m.st, "UPDATE builds SET provenance = ? WHERE source = ? AND name = 'tresor' AND package_version = '1.0'",
		`{"actor":"os:1:pub","provider":"key","key":"SHA256:abc","credential":"open","upstream":"https://up.example/x"}`,
		store.TenantSource(m.tenantID(t))); err != nil {
		t.Fatal(err)
	}
	provKeys := func(where string, rel map[string]any) []string {
		t.Helper()
		prov, _ := rel["provenance"].(map[string]any)
		keys := make([]string, 0, len(prov))
		for k := range prov {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if prov["placed_by"] != rel["created_by"] && rel["created_by"] != nil {
			t.Errorf("%s: placed_by %v, created_by %v", where, prov["placed_by"], rel["created_by"])
		}
		return keys
	}
	only := []string{"placed", "placed_by"}
	all := []string{"actor", "credential", "key", "placed", "placed_by", "provider", "upstream"}
	// promote: not implied by admin
	placed := call(201, "POST", OC+"/extensions/tresor/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`).json(t)["releases"].([]any)
	if k := provKeys("other's placement", placed[0].(map[string]any)); !slices.Equal(k, only) {
		t.Errorf("other's placement of acme's build: %v", k)
	}
	rels := call(200, "GET", OC+"/extensions/tresor/releases", oa, "").json(t)["releases"].([]any)
	if len(rels) != 1 {
		t.Fatalf("other's releases: %v", rels)
	}
	rel := rels[0].(map[string]any)
	if k := provKeys("other's list", rel); rel["source"] != "tenant:acme" || !slices.Equal(k, only) {
		t.Fatalf("a release of another tenant's build: %v", rel)
	}
	// placed_by as created_by: a server identity masked for a tenant's administrator
	if sr := call(200, "GET", OC+"/extensions/tresor/releases", sa, "").json(t)["releases"].([]any)[0].(map[string]any); sr["created_by"] == rel["created_by"] ||
		rel["provenance"].(map[string]any)["placed_by"] == sr["provenance"].(map[string]any)["placed_by"] {
		t.Errorf("placed_by unmasked: %v, the server's %v", rel, sr)
	}
	if k := provKeys("other's release", call(200, "GET", OC+"/extensions/tresor/releases/"+rel["id"].(string), oa, "").json(t)); !slices.Equal(k, only) {
		t.Errorf("other's release of acme's build: %v", k)
	}
	if k := provKeys("other's index row", call(200, "GET", OC+"/extensions/tresor", oa, "").json(t)["releases"].([]any)[0].(map[string]any)); !slices.Equal(k, only) {
		t.Errorf("other's index row of acme's build: %v", k)
	}
	// acme's own channel: all of it
	const AS = "/api/v1/tenants/acme/channels/staging/extensions/tresor"
	placed = call(201, "POST", AS+"/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`).json(t)["releases"].([]any)
	if k := provKeys("acme's placement", placed[0].(map[string]any)); !slices.Equal(k, all) {
		t.Errorf("acme's placement of its build: %v", k)
	}
	rel = call(200, "GET", AS+"/releases", ta, "").json(t)["releases"].([]any)[0].(map[string]any)
	if k := provKeys("acme's list", rel); !slices.Equal(k, all) {
		t.Errorf("acme's list: %v", k)
	}
	if k := provKeys("acme's release", call(200, "GET", AS+"/releases/"+rel["id"].(string), ta, "").json(t)); !slices.Equal(k, all) {
		t.Errorf("acme's release: %v", k)
	}
	if k := provKeys("acme's index row", call(200, "GET", AS, ta, "").json(t)["releases"].([]any)[0].(map[string]any)); !slices.Equal(k, all) {
		t.Errorf("acme's index row: %v", k)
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
}
