package api_test

import (
	"bytes"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Who reads documents through a channel's index (spec 0053 phase 5b-2, post-PR review), by the shape
// of the grant: install on the name in the channel, on it in every channel, through a group in the
// channel, channel-wide, on the tenant, a channel administrator, a channel-scoped extension
// administrator (admin implies install) read the list, the rows' summaries and the download; install
// on another name, or on the name in another channel, and no grant read none.
func TestIndexDocumentReaders(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	tom := m.toks["tenant admin"]
	body := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, "", "").json(t) })
	r := m.call(t, "POST", T+"/extensions/tresor/attachments?body_hash="+body+"&kind=notes", tom, "# n", "Content-Type", "text/markdown", "Kista-Title", "N")
	if r.status != 201 {
		t.Fatalf("attach: %d %s", r.status, r.body)
	}
	id := r.json(t)["id"].(string)
	if r := m.call(t, "POST", T+"/extensions/tresor/attachments/"+id+"/readers", tom, "", "If-Match", `"v1"`); r.status != 200 {
		t.Fatalf("readers: %d", r.status)
	}
	cli := m.env.adm
	if _, err := cli.CreatePackageGroup(ctx, admin, "acme", "grp", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cli.ChangePackageGroupMembers(ctx, admin, "acme", "grp", "", []string{"tresor"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct {
		sub string
		on  tenants.GrantOn
	}{{"xa", tenants.GrantOn{Package: "acl"}}, {"xs", tenants.GrantOn{Package: "tresor", Channel: "staging"}},
		{"xp", tenants.GrantOn{Package: "tresor", Channel: "prod"}}, {"xn", tenants.GrantOn{Package: "tresor"}},
		{"xg", tenants.GrantOn{PackageGroup: "grp", Channel: "prod"}}, {"xc", tenants.GrantOn{Channel: "prod"}}} {
		if _, err := cli.AddGrant(ctx, admin, "acme", "subject:corp|"+g.sub, []string{"install"}, g.on); err != nil {
			t.Fatal(err)
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	for who, c := range map[string]struct {
		tok   string
		reads bool
	}{
		"install on another name": {tok("xa"), false}, "install on the name in another channel": {tok("xs"), false},
		"install on the name in the channel": {tok("xp"), true}, "install on the name in every channel": {tok("xn"), true},
		"install through a group in the channel": {tok("xg"), true}, "install on the channel": {tok("xc"), true},
		"install on the tenant": {m.toks["install"], true}, "a channel administrator": {m.toks["channel adm"], true},
		"a channel-scoped extension administrator": {m.toks["ext admin"], true}, "no grant": {m.toks["no grants"], false},
	} {
		list := m.call(t, "GET", T+"/channels/prod/extensions/tresor/attachments", c.tok, "").json(t)["attachments"].([]any)
		rows := 0
		for _, x := range m.call(t, "GET", T+"/channels/prod/extensions/tresor", c.tok, "").json(t)["releases"].([]any) {
			if _, ok := x.(map[string]any)["attachments"]; ok {
				rows++
			}
		}
		dl := m.call(t, "GET", T+"/channels/prod/extensions/tresor/attachments/"+id, c.tok, "").status
		if c.reads != (len(list) == 1) || c.reads != (rows > 0) || c.reads != (dl == 200) || !c.reads && dl != 404 {
			t.Errorf("%s: list %d, rows with a summary %d, download %d; reads %v", who, len(list), rows, dl, c.reads)
		}
	}
}

// A purged build and its documents over the API (spec 0053 phase 5b-2, post-PR review): the purge
// takes the source's own documents of the body; the tombstone keeps the server's, which the server's
// routes list (build_purged) and remove, and which the tenant no longer lists.
func TestPurgedBuildDocuments(t *testing.T) {
	m := newMgmt(t)
	const T, S = "/api/v1/tenants/acme", "/api/v1/catalogue"
	tom, sa := m.toks["tenant admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	b, _, err := m.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(checked(t, "geo", 31, cpp("1.0"))), release.AddOptions{Name: "geo"})
	if err != nil {
		t.Fatal(err)
	}
	rid := call(201, "POST", S+"/tenant:acme/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=report", sa, reportDoc(1, b.BodyHash),
		"Content-Type", "application/vnd.kista.report+json", "Kista-Title", "R").json(t)["id"].(string)
	nid := call(201, "POST", T+"/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=notes", tom, "# n", "Content-Type", "text/markdown",
		"Kista-Title", "N").json(t)["id"].(string)
	call(204, "DELETE", S+"/builds/"+b.ID, sa, "")
	docs := call(200, "GET", S+"/tenant:acme/extensions/geo/attachments", sa, "").json(t)["attachments"].([]any)
	if len(docs) != 1 || docs[0].(map[string]any)["id"] != rid || docs[0].(map[string]any)["build_purged"] != true {
		t.Fatalf("the server's view of the tombstone: %v", docs)
	}
	if got := call(200, "GET", T+"/extensions/geo/attachments", tom, "").json(t)["attachments"].([]any); len(got) != 0 {
		t.Fatalf("the tenant's view of the tombstone: %v", got)
	}
	call(404, "GET", S+"/tenant:acme/extensions/geo/attachments/"+nid, sa, "")
	call(200, "GET", S+"/tenant:acme/extensions/geo/attachments/"+rid+"/content", sa, "")
	call(204, "DELETE", S+"/tenant:acme/extensions/geo/attachments/"+rid, sa, "")
	if got := call(200, "GET", S+"/tenant:acme/extensions/geo/attachments", sa, "").json(t)["attachments"].([]any); len(got) != 0 {
		t.Fatalf("after the server's removal: %v", got)
	}
}
