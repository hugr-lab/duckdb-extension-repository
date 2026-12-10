package api_test

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 5c-3 (P34): a channel's administrators read the catalogue, its sources list, an
// entry, its metadata and its icon: every entry, source and build, with the rules and placements of
// the channels they administer only, of the read's package type (a channel's administrator of
// another type reads the sources list, and none of this type's catalogue). An install-only
// principal and an extension's administrator, on a channel's extension or on the extension in every
// channel, get on each of the five reads the 404 any caller without a right gets.
func TestCatalogueChannelAdmins(t *testing.T) {
	m := newMgmt(t)
	m.apiH.SetMetaRate(1e6, 1e6)
	const T = "/api/v1/tenants/acme"
	ta := m.toks["tenant admin"]
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	// a second type, and a channel of it
	unregister := pkgtype.RegisterForTest("test_package")
	defer func() { unregister() }()
	call(201, "POST", T+"/channels", ta, `{"name":"drivers","kind":"signed","package_type":"test_package"}`)
	// more principals: administrators of prod and staging, of staging, of the drivers channel, of acl in
	// every channel
	for _, g := range []struct {
		sub string
		on  []tenants.GrantOn
	}{
		{"sam", []tenants.GrantOn{{Channel: "prod"}, {Channel: "staging"}}}, {"stan", []tenants.GrantOn{{Channel: "staging"}}},
		{"dora", []tenants.GrantOn{{Channel: "drivers"}}}, {"xavier", []tenants.GrantOn{{Package: "acl"}}},
	} {
		for _, on := range g.on {
			if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|"+g.sub, []string{"admin"}, on); err != nil {
				t.Fatal(err)
			}
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	sam, stan, dora, xavier := tok("sam"), tok("stan"), tok("dora"), tok("xavier")
	carl := m.toks["channel adm"]
	// another tenant's source has an entry, read by every catalogue reader
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		other, err := m.st.GetTenant(ctx, "other")
		if err != nil {
			return err
		}
		b := store.Build{Source: store.TenantSource(other.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("7", 64), Origin: "admin", Visibility: store.Public, Checked: true, CreatedBy: "os:1:t"}
		return tx.FindOrInsertBuild(ctx, other.ID, &b)
	}); err != nil {
		t.Fatal(err)
	}
	// acl's metadata, with an icon (a tenant administrator's write)
	acl := T + "/catalogue/tenant:acme/extensions/acl"
	ic := pngIcon(t, 64)
	call(200, "PUT", acl+"/meta", ta, iconBody("Access control", ic))

	// the rules of acl (prod and staging hold it, each under a manual rule), and where its build is
	// placed, as each reader reads them
	rulesOf := func(tok, name string) []string {
		t.Helper()
		es := call(200, "GET", T+"/catalogue?name="+name, tok, "").json(t)["entries"].([]any)
		if len(es) != 1 {
			t.Fatalf("%s: %v", name, es)
		}
		return slices.Sorted(maps.Keys(es[0].(map[string]any)["rules"].(map[string]any)))
	}
	placedOf := func(tok, name string) []string {
		t.Helper()
		var out []string
		for _, v := range call(200, "GET", T+"/catalogue/tenant:acme/extensions/"+name, tok, "").json(t)["versions"].([]any) {
			for _, b := range v.(map[string]any)["builds"].([]any) {
				for _, p := range b.(map[string]any)["placed"].([]any) {
					out = append(out, p.(map[string]any)["channel"].(string))
				}
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	for who, c := range map[string]struct {
		tok         string
		acl, tresor []string
	}{
		"a tenant administrator":       {ta, []string{"prod", "staging"}, []string{"prod"}},
		"a server administrator":       {m.toks["server admin"], []string{"prod", "staging"}, []string{"prod"}},
		"prod's administrator":         {carl, []string{"prod"}, []string{"prod"}},
		"staging's administrator":      {stan, []string{"staging"}, nil},
		"both channels' administrator": {sam, []string{"prod", "staging"}, []string{"prod"}},
	} {
		if got := rulesOf(c.tok, "acl"); !slices.Equal(got, c.acl) {
			t.Errorf("%s: acl's rules %v, want %v", who, got, c.acl)
		}
		if got := placedOf(c.tok, "acl"); !slices.Equal(got, c.acl) {
			t.Errorf("%s: acl placed in %v, want %v", who, got, c.acl)
		}
		if got := rulesOf(c.tok, "tresor"); !slices.Equal(got, c.tresor) {
			t.Errorf("%s: tresor's rules %v, want %v", who, got, c.tresor)
		}
		if got := placedOf(c.tok, "tresor"); !slices.Equal(got, c.tresor) {
			t.Errorf("%s: tresor placed in %v, want %v", who, got, c.tresor)
		}
		// every entry and every source, each build of an entry (tresor's four versions, whatever the
		// reader's channels hold), its metadata and icon
		es := call(200, "GET", T+"/catalogue", c.tok, "").json(t)["entries"].([]any)
		var keys []string
		for _, e := range es {
			keys = append(keys, e.(map[string]any)["source"].(string)+"/"+e.(map[string]any)["name"].(string))
		}
		if want := []string{"tenant:acme/acl", "tenant:acme/demo", "tenant:acme/tresor", "tenant:other/geo"}; !slices.Equal(keys, want) {
			t.Errorf("%s: entries %v, want %v", who, keys, want)
		}
		if vs := call(200, "GET", T+"/catalogue/tenant:acme/extensions/tresor", c.tok, "").json(t)["versions"].([]any); len(vs) != 4 {
			t.Errorf("%s: tresor's versions %v", who, vs)
		}
		call(200, "GET", T+"/catalogue/tenant:other/extensions/geo", c.tok, "")
		srcs := call(200, "GET", T+"/catalogue/sources", c.tok, "").json(t)["sources"].([]any)
		if len(srcs) != 2 || srcs[0].(map[string]any)["source"] != "tenant:acme" || srcs[0].(map[string]any)["own"] != true {
			t.Errorf("%s: sources %v", who, srcs)
		}
		if mt := call(200, "GET", acl+"/meta", c.tok, "").json(t); mt["summary"] != "Access control" || mt["icon"] == nil || mt["set_by"] == nil {
			t.Errorf("%s: acl's metadata %v", who, mt)
		}
		if e := call(200, "GET", acl, c.tok, "").json(t); e["summary"] != "Access control" || e["icon"] == nil {
			t.Errorf("%s: acl's entry without its metadata: %v", who, e)
		}
		if r := call(200, "GET", acl+"/icon", c.tok, ""); !bytes.Equal(r.body, ic) {
			t.Errorf("%s: acl's icon", who)
		}
		if mt := call(200, "GET", T+"/catalogue/tenant:other/extensions/geo/meta", c.tok, "").json(t); mt["source"] != "tenant:other" {
			t.Errorf("%s: another tenant's entry's metadata %v", who, mt)
		}
	}
	// a channel's administrator writes no metadata: the tenant's administrators' (and its keys')
	call(404, "PUT", acl+"/meta", carl, `{"summary":"x"}`)

	// a channel's administrator of another type reads the sources list (they have no type), and of the
	// catalogue its type's only
	call(200, "GET", T+"/catalogue/sources", dora, "")
	if es := call(200, "GET", T+"/catalogue?type=test_package", dora, "").json(t)["entries"].([]any); len(es) != 0 {
		t.Errorf("the other type's catalogue: %v", es)
	}

	// the 404s: each of the five reads, to an install-only principal, an extension's administrator in a
	// channel (eve: prod's tresor) and in every channel (xavier: acl), and to a channel's administrator
	// of another type (but the sources list), the same as to a caller without a grant
	reads := []string{T + "/catalogue", T + "/catalogue/sources", T + "/catalogue/tenant:acme/extensions/tresor",
		acl, acl + "/meta", acl + "/icon", T + "/catalogue/tenant:acme/extensions/tresor/meta"}
	for _, path := range reads {
		ref := m.call(t, "GET", path, m.toks["no grants"], "")
		if ref.status != 404 {
			t.Fatalf("%s without a grant: %d", path, ref.status)
		}
		for who, tk := range map[string]string{"install": m.toks["install"], "ext admin in a channel": m.toks["ext admin"],
			"ext admin everywhere": xavier, "another type's channel admin": dora} {
			if who == "another type's channel admin" && strings.HasSuffix(path, "/sources") {
				continue
			}
			r := m.call(t, "GET", path, tk, "")
			if r.status != 404 || !bytes.Equal(r.body, ref.body) || !sameHeaders(r.header, ref.header) {
				t.Errorf("%s as %s: %d %s, want the 404 %s", path, who, r.status, r.body, ref.body)
			}
		}
	}
}
