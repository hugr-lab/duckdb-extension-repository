package api_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-5: every tenant reads every source. GET …/catalogue/sources (P24) lists the
// sources with a build in the catalogue (removed ones included), the reader's own source ("own": the
// owner's, 2026-12-10) and (phase 5b-6) every live upstream, the server's and no tenant's own, with a
// live upstream's kind, mode, fetch mode and visibility and nothing else of it: the catalogue's
// readers'. Another tenant's own source and any upstream are followed, ruled and placed by hand (phase
// 5b-6: 5b-5's 400 for another tenant's upstream gone); a release of another source's build shows only
// who placed it and how, in a list, a release, a placement's answer and an index row, its own
// tenant's all of it (the coordinator's review); another source's metadata is read without who wrote
// it, and not written (403); an upstream's is a server administrator's to write, at PUT
// /api/v1/catalogue/{source}/extensions/{ext}/meta (phase 5b-6), a tenant's write of it 403.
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
	landed := func(src, name, body string) {
		t.Helper()
		if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
			b := store.Build{Source: src, Name: name, PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
				DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat(body, 64), Origin: store.OriginUpstream, Visibility: store.Public, Checked: true,
				CreatedBy: "system:upstream:x"}
			if err := tx.FindOrInsertBuild(ctx, "", &b); err != nil { // an upstream's intake names no tenant
				return err
			}
			return tx.SetLanded(ctx, b.ID)
		}); err != nil {
			t.Fatal(err)
		}
	}
	landed(store.UpstreamSource(gone), "geo", "7") // a removed upstream with a build is listed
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
	// each tenant: acme's source (it has builds), its own source, the live upstream repo (no build yet:
	// the server's, followed before its first build) and the removed one with a build; no upstream is a
	// tenant's own
	for _, c := range []struct{ tok, tenant, other string }{{oa, "other", "tenant:acme"}, {ta, "acme", ""}, {sa, "acme", ""}} {
		srcs := sources(c.tok, c.tenant)
		if s := srcs["tenant:"+c.tenant]; s == nil || s["kind"] != "tenant" || s["own"] != true {
			t.Fatalf("%s's own source: %v", c.tenant, srcs)
		}
		if c.other != "" {
			if s := srcs[c.other]; s == nil || s["kind"] != "tenant" || s["name"] != "acme" || s["upstream"] != nil || s["own"] != nil {
				t.Fatalf("acme's source read by %s: %v", c.tenant, srcs)
			}
		}
		if upstreamOf(srcs["upstream:repo"]); srcs["upstream:repo"]["own"] != nil {
			t.Fatalf("an upstream is no tenant's own: %v", srcs["upstream:repo"])
		}
		if s := srcs["upstream-id:"+gone]; s == nil || s["removed"] != true || s["name"] != "gone" || s["upstream"] != nil || s["own"] != nil {
			t.Fatalf("a removed upstream: %v", srcs)
		}
		want := 3 // its own source, the live upstream, the removed one
		if c.other != "" {
			want++
		}
		if len(srcs) != want {
			t.Fatalf("%s's list: %v", c.tenant, srcs)
		}
	}
	// the removed upstream's entry: named by the form that reaches it, and read by it (spec 0053 phase
	// 5c-1: one label)
	for _, q := range []string{"", "?source=upstream-id:" + gone} {
		es := call(200, "GET", "/api/v1/tenants/acme/catalogue"+q, ta, "").json(t)["entries"].([]any)
		if !slices.ContainsFunc(es, func(x any) bool { return x.(map[string]any)["source"] == "upstream-id:"+gone }) {
			t.Fatalf("the catalogue%s names the removed upstream otherwise: %v", q, es)
		}
	}
	if v := call(200, "GET", "/api/v1/tenants/acme/catalogue/upstream-id:"+gone+"/extensions/geo", ta, "").json(t); len(v["versions"].([]any)) != 1 {
		t.Fatalf("the removed upstream's entry: %v", v)
	}
	// a build lands from the upstream: listed as before
	landed(store.UpstreamSource(up), "json", "6")
	if srcs := sources(oa, "other"); len(srcs) != 4 || srcs["upstream:repo"] == nil || srcs["upstream:repo"]["own"] != nil {
		t.Fatalf("other's list with the upstream's build: %v", srcs)
	}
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
	for _, who := range []string{"install", "ext admin"} {
		call(404, "GET", "/api/v1/tenants/acme/catalogue/sources", m.toks[who], "")
	}
	call(200, "GET", "/api/v1/tenants/acme/catalogue/sources", m.toks["channel adm"], "") // spec 0053 phase 5c-3 (P34)

	// other reads acme's entry, follows acme's own source and places from it; and any upstream (spec
	// 0053 phase 5b-6: the server's)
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
	call(200, "PUT", OC+"/follows/upstream:repo", oa, "")
	call(200, "PUT", OC+"/sources/json", oa, `{"source":"upstream:repo","mode":"manual"}`)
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
	// an upstream's metadata: a server administrator's to write, on the server's route (and on a
	// tenant's, as the server's write: the CLI's catalogue meta); read by every tenant without who wrote
	// it; a tenant's write 403
	const umeta = "/catalogue/upstream:repo/extensions/json/meta"
	for _, c := range []struct{ tok, tenant string }{{ta, "acme"}, {oa, "other"}} {
		if r := call(403, "PUT", "/api/v1/tenants/"+c.tenant+umeta, c.tok, `{"summary":"x"}`); r.json(t)["type"] != "urn:kista:problem:forbidden" ||
			!strings.Contains(string(r.body), "the server's") {
			t.Fatalf("a tenant's route writes an upstream's metadata: %s", r.body)
		}
	}
	for _, tok := range []string{ta, oa} {
		call(404, "PUT", "/api/v1"+umeta, tok, `{"summary":"x"}`)
	}
	if r := call(200, "PUT", "/api/v1/tenants/acme"+umeta, sa, `{"summary":"on acme's route"}`).json(t); r["summary"] != "on acme's route" {
		t.Fatalf("the server writes the upstream's on a tenant's route: %v", r)
	}
	if r := call(200, "PUT", "/api/v1"+umeta, sa, `{"summary":"JSON"}`).json(t); r["summary"] != "JSON" {
		t.Fatalf("the server writes the upstream's: %v", r)
	}
	for _, c := range []struct{ tok, tenant string }{{ta, "acme"}, {oa, "other"}} {
		if r := call(200, "GET", "/api/v1/tenants/"+c.tenant+umeta, c.tok, "").json(t); r["summary"] != "JSON" || r["set_by"] != nil {
			t.Fatalf("%s reads the upstream's: %v", c.tenant, r)
		}
	}
	call(404, "PUT", "/api/v1/catalogue/upstream:nosuch/extensions/json/meta", sa, `{"summary":"x"}`)
	// the server's route reads too (the coordinator's review of 5b-6), who wrote it shown; a tenant's
	// token is not found there
	if r := call(200, "GET", "/api/v1"+umeta, sa, "").json(t); r["summary"] != "JSON" || r["set_by"] == nil {
		t.Fatalf("the server reads the upstream's: %v", r)
	}
	for _, tok := range []string{ta, oa} {
		call(404, "GET", "/api/v1"+umeta, tok, "")
	}
	// and names a deleted tenant's source, which a tenant's route reads while the sources list names it
	// (spec 0053 phase 5c-1: TestDeletedTenantBuilds)
	gt, err := m.env.ten.CreateTenant(ctx, admin, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.TenantSource(gt.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("6", 64), Origin: "admin", Visibility: store.Public, Checked: true, CreatedBy: "os:1:t"}
		return tx.FindOrInsertBuild(ctx, gt.ID, &b)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetTenantState(ctx, admin, "gone", store.TenantSuspended, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.env.ten.Delete(ctx, admin, "gone", 0, 0); err != nil {
		t.Fatal(err)
	}
	const gmeta = "/catalogue/tenant:gone/extensions/geo/meta"
	if r := call(200, "PUT", "/api/v1"+gmeta, sa, `{"summary":"Kept"}`).json(t); r["summary"] != "Kept" {
		t.Fatalf("the server writes a deleted tenant's: %v", r)
	}
	if r := call(200, "GET", "/api/v1"+gmeta, sa, "").json(t); r["summary"] != "Kept" {
		t.Fatalf("the server reads a deleted tenant's: %v", r)
	}
	if r := call(200, "GET", "/api/v1/tenants/acme"+gmeta, ta, "").json(t); r["summary"] != "Kept" || r["source"] != "tenant:gone" || r["set_by"] != nil {
		t.Fatalf("acme reads a deleted tenant's listed entry: %v", r)
	}
	evs, err := m.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "catalogue.meta", Limit: 10})
	if err != nil || !slices.ContainsFunc(evs, func(e store.Event) bool { return strings.Contains(e.Data, `"source":"upstream:repo"`) }) {
		t.Fatalf("the server's catalogue.meta: %+v %v", evs, err)
	}
}
