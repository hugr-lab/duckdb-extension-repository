package api_test

import (
	"bytes"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 5c-3 (P34): a channel's administrators read the catalogue, its sources list, an
// entry, its metadata and its icon: every entry, source and build, with the rules and placements of
// the channels they administer only, whatever those channels' package type (a tenant-wide grant of
// one type administers that type's channels); by a subject or a role. An install-only principal, an
// auditor, a promote holder, an extension's administrator and an extension group's, on a channel's
// extension or group or on it in every channel, and one holding all of those, get on each of the
// reads the 404 any caller without a right gets.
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
	// a third channel of the default type, nightly, which takes acl (a placement by hand: its manual rule)
	if _, err := m.env.ten.CreateChannel(ctx, admin, "acme", "nightly", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetChannelVersions(ctx, admin, "acme", "nightly", []string{"v2.0.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(m.dir, "nightly.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.keys.Add(ctx, admin, "acme", "nightly", "file:nightly.pem", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.rel.Place(ctx, admin, "acme", "nightly", "acl", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); err != nil {
		t.Fatal(err)
	}
	// an extension group of acl, and a role-carrying issuer record (the ops IdP, as acme's)
	if _, err := m.env.adm.CreatePackageGroup(ctx, admin, "acme", "grp", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.env.adm.ChangePackageGroupMembers(ctx, admin, "acme", "grp", "", []string{"acl"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.adm.AddIssuer(ctx, admin, "acme", store.Issuer{Name: "ops", URL: opsURL,
		RequiredClaims: map[string]string{"tid": "t1"}, RolesClaim: []string{"roles"}}); err != nil {
		t.Fatal(err)
	}
	// more principals: administrators of prod and staging, of staging, of the drivers channel, of the
	// default type's channels (a tenant-wide grant of the type), of prod by a role; and those reading
	// none of it: an administrator of acl in every channel, of the group in every channel and in prod,
	// an auditor, a promote holder in prod
	for _, g := range []struct {
		principal string
		verb      string
		on        []tenants.GrantOn
	}{
		{"subject:corp|sam", "admin", []tenants.GrantOn{{Channel: "prod"}, {Channel: "staging"}}},
		{"subject:corp|stan", "admin", []tenants.GrantOn{{Channel: "staging"}}},
		{"subject:corp|dora", "admin", []tenants.GrantOn{{Channel: "drivers"}}},
		{"subject:corp|tyler", "admin", []tenants.GrantOn{{PackageType: pkgtype.DuckDBExtension}}},
		{"role:ops|prod-admins", "admin", []tenants.GrantOn{{Channel: "prod"}}},
		{"subject:corp|xavier", "admin", []tenants.GrantOn{{Package: "acl"}}},
		{"subject:corp|gus", "admin", []tenants.GrantOn{{PackageGroup: "grp"}}},
		{"subject:corp|gil", "admin", []tenants.GrantOn{{PackageGroup: "grp", Channel: "prod"}}},
		{"subject:corp|aud", "audit", []tenants.GrantOn{{}}},
		{"subject:corp|pete", "promote", []tenants.GrantOn{{Channel: "prod"}}},
		// every right in prod but its administration: tresor's administrator everywhere, the group's,
		// install and promote in prod
		{"subject:corp|ivy", "admin", []tenants.GrantOn{{Package: "tresor"}, {PackageGroup: "grp"}}},
		{"subject:corp|ivy", "install", []tenants.GrantOn{{Channel: "prod"}}},
		{"subject:corp|ivy", "promote", []tenants.GrantOn{{Channel: "prod"}}},
	} {
		for _, on := range g.on {
			if _, err := m.env.adm.AddGrant(ctx, admin, "acme", g.principal, []string{g.verb}, on); err != nil {
				t.Fatal(g.principal, err)
			}
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	role := m.keys.sign(t, opsURL, map[string]any{"sub": "rhea", "aud": publicURL + "/acme", "tid": "t1", "roles": []any{"prod-admins"}})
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

	// the rules of acl (prod, staging and nightly hold it, each under a manual rule), and where its
	// build is placed, as each reader reads them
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
	all := []string{"nightly", "prod", "staging"}
	for who, c := range map[string]struct {
		tok         string
		acl, tresor []string
	}{
		"a tenant administrator":                 {ta, all, []string{"prod"}},
		"a server administrator":                 {m.toks["server admin"], all, []string{"prod"}},
		"the default type's administrator":       {tok("tyler"), all, []string{"prod"}},
		"prod's administrator":                   {carl, []string{"prod"}, []string{"prod"}},
		"prod's administrator by a role":         {role, []string{"prod"}, []string{"prod"}},
		"staging's administrator":                {tok("stan"), []string{"staging"}, nil},
		"two channels' administrator":            {tok("sam"), []string{"prod", "staging"}, []string{"prod"}},
		"another type's channel's administrator": {tok("dora"), nil, nil},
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
		if e := call(200, "GET", acl, c.tok, "").json(t); e["summary"] != "Access control" || e["icon"] == nil || e["source"] != "tenant:acme" {
			t.Errorf("%s: acl's entry without its metadata: %v", who, e)
		}
		if r := call(200, "GET", acl+"/icon", c.tok, ""); !bytes.Equal(r.body, ic) {
			t.Errorf("%s: acl's icon", who)
		}
		if mt := call(200, "GET", T+"/catalogue/tenant:other/extensions/geo/meta", c.tok, "").json(t); mt["source"] != "tenant:other" {
			t.Errorf("%s: another tenant's entry's metadata %v", who, mt)
		}
		// the other type's catalogue too: none of its entries here
		if es := call(200, "GET", T+"/catalogue?type=test_package", c.tok, "").json(t)["entries"].([]any); len(es) != 0 {
			t.Errorf("%s: the other type's catalogue: %v", who, es)
		}
	}
	// a channel's administrator writes no metadata: the tenant's administrators' (and its keys')
	call(404, "PUT", acl+"/meta", carl, `{"summary":"x"}`)

	// the 404s: each read, to an install-only principal, an extension's administrator in a channel (eve:
	// prod's tresor) and in every channel (acl), a group's administrator in prod and in every channel,
	// an auditor, a promote holder in prod, and one holding every right in prod but its administration,
	// the same as to a caller without a grant
	reads := []string{T + "/catalogue", T + "/catalogue/sources", T + "/catalogue/tenant:acme/extensions/tresor",
		acl, acl + "/meta", acl + "/icon", T + "/catalogue/tenant:acme/extensions/tresor/meta"}
	for _, path := range reads {
		ref := m.call(t, "GET", path, m.toks["no grants"], "")
		if ref.status != 404 {
			t.Fatalf("%s without a grant: %d", path, ref.status)
		}
		for who, tk := range map[string]string{"install": m.toks["install"], "ext admin in a channel": m.toks["ext admin"],
			"ext admin everywhere": tok("xavier"), "group admin everywhere": tok("gus"), "group admin in a channel": tok("gil"),
			"auditor": tok("aud"), "promote holder": tok("pete"), "every right in prod but admin": tok("ivy")} {
			r := m.call(t, "GET", path, tk, "")
			if r.status != 404 || !bytes.Equal(r.body, ref.body) || !sameHeaders(r.header, ref.header) {
				t.Errorf("%s as %s: %d %s, want the 404 %s", path, who, r.status, r.body, ref.body)
			}
		}
	}
}
