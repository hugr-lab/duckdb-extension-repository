package api_test

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// The review's probes of spec 0053 phase 5b-2, held: two tenants whose own sources hold one body.
// Neither reads the other's documents of it (index, list, record, content, events), changes them or
// supersedes them (the same answer as for a document that does not exist); a visibility row shows
// the server's documents and the source's readers heads only, in the management list (the tenant's
// index rows are its own source's builds); a row names an existing source; the block routes of
// documents are gone.
func TestDocumentProbes(t *testing.T) {
	m := newMgmt(t)
	const T, O, S = "/api/v1/tenants/acme", "/api/v1/tenants/other", "/api/v1/catalogue"
	tom, olga, sa := m.toks["tenant admin"], m.toks["other admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	ids := func(path, tok string) []string {
		t.Helper()
		var out []string
		for _, a := range call(200, "GET", path, tok, "").json(t)["attachments"].([]any) {
			out = append(out, a.(map[string]any)["id"].(string))
		}
		return out
	}
	body := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, "", "").json(t) })
	// other's own source holds the very bytes of acme's tresor 1.0, placed in its prod, with an install
	// holder
	b, _, err := m.rel.AddToCatalogue(ctx, admin, "other", bytes.NewReader(checked(t, "tresor", 2, cpp("1.0"))), release.AddOptions{Name: "tresor"})
	if err != nil || b.BodyHash != body {
		t.Fatalf("other's build of the body: %s %v", b.BodyHash, err)
	}
	if _, err := m.env.ten.CreateChannel(ctx, admin, "other", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetChannelVersions(ctx, admin, "other", "prod", []string{"v2.0.0", "v1.9.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(m.dir, "oprod.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.keys.Add(ctx, admin, "other", "prod", "file:oprod.pem", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.rel.Place(ctx, admin, "other", "prod", "tresor", release.PlaceOptions{Source: "tenant:other", Version: "1.0"}); err != nil {
		t.Fatal(err)
	}
	cli := m.env.adm
	cli.Fetch = m.keys
	if _, err := cli.AddGrant(ctx, admin, "other", "subject:corp|oskar", []string{"install"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	oskar := m.keys.sign(t, otherIdPURL, map[string]any{"sub": "oskar", "aud": publicURL + "/other"})

	// acme's own notes, readers'; its SBOM, its administrators'; the server's report on acme's build, readers'
	attach := func(path, tok, kind, mt, doc string) string {
		t.Helper()
		return call(201, "POST", path+"?body_hash="+body+"&kind="+kind, tok, doc, "Content-Type", mt, "Kista-Title", "D").json(t)["id"].(string)
	}
	aid := attach(T+"/extensions/tresor/attachments", tom, "notes", "text/markdown", "# acme's notes")
	call(200, "POST", T+"/extensions/tresor/attachments/"+aid+"/readers", tom, "", "If-Match", `"v1"`)
	hid := attach(T+"/extensions/tresor/attachments", tom, "sbom", "application/vnd.cyclonedx+json", `{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}`)
	sid := attach(S+"/tenant:acme/extensions/tresor/attachments", sa, "report", "application/vnd.kista.report+json", reportDoc(1, body))
	call(200, "POST", S+"/tenant:acme/extensions/tresor/attachments/"+sid+"/readers", sa, "", "If-Match", `"v1"`)

	// other sees none of them: index, rows, list, record, content, download; changes none
	oidx := O + "/channels/prod/extensions/tresor/attachments"
	if got := ids(oidx, oskar); len(got) != 0 {
		t.Fatalf("other's index: %v", got)
	}
	for _, x := range call(200, "GET", O+"/channels/prod/extensions/tresor", oskar, "").json(t)["releases"].([]any) {
		if a, ok := x.(map[string]any)["attachments"]; ok {
			t.Fatalf("other's row carries acme's documents: %v", a)
		}
	}
	if got := ids(O+"/extensions/tresor/attachments", olga); len(got) != 0 {
		t.Fatalf("other's list: %v", got)
	}
	for _, id := range []string{aid, hid, sid} {
		call(404, "GET", O+"/extensions/tresor/attachments/"+id, olga, "")
		call(404, "GET", O+"/extensions/tresor/attachments/"+id+"/content", olga, "")
		call(404, "GET", oidx+"/"+id, oskar, "")
		call(404, "DELETE", O+"/extensions/tresor/attachments/"+id, olga, "")
		call(404, "POST", O+"/extensions/tresor/attachments/"+id+"/administrators", olga, "", "If-Match", `"v2"`)
	}
	// superseding acme's: the same answer as a document that does not exist
	sup := func(id string) resp {
		return call(400, "POST", O+"/extensions/tresor/attachments?body_hash="+body+"&kind=notes&supersedes="+id, olga, "# o", "Content-Type",
			"text/markdown", "Kista-Title", "O")
	}
	if a, n := sup(aid), sup(strings.Repeat("z", len(aid))); string(a.body) != string(n.body) {
		t.Fatalf("superseding acme's tells it apart: %s / %s", a.body, n.body)
	}
	// other's own notes: acme sees none, names none
	oid := attach(O+"/extensions/tresor/attachments", olga, "notes", "text/markdown", "# other's")
	if got := ids(T+"/extensions/tresor/attachments", tom); slices.Contains(got, oid) {
		t.Fatalf("acme sees other's: %v", got)
	}
	// spec 0053 phase 5b-5: ?source= names any source; the three rules decide what acme sees of it
	if got := ids(T+"/extensions/tresor/attachments?source=tenant:other", tom); len(got) != 0 {
		t.Fatalf("acme reads other's by naming it: %v", got)
	}
	call(404, "GET", T+"/extensions/tresor/attachments/"+oid, tom, "")
	// events: nothing of acme's documents in other's stream
	if evs := call(200, "GET", O+"/events", olga, ""); strings.Contains(string(evs.body), aid) || strings.Contains(string(evs.body), sid) {
		t.Fatalf("other's events name acme's documents: %s", evs.body)
	}

	// a row of acme's tresor for other: the server's report and acme's readers notes, never acme's
	// administrators' SBOM; other's index shows none of them (its rows are its own source's)
	call(201, "PUT", O+"/documents/tenant:acme/extensions/tresor", sa, "")
	got := ids(O+"/extensions/tresor/attachments", olga)
	if !slices.Contains(got, sid) || !slices.Contains(got, aid) || slices.Contains(got, hid) || !slices.Contains(got, oid) {
		t.Fatalf("other's list with a row: %v", got)
	}
	if got := ids(oidx, oskar); len(got) != 0 {
		t.Fatalf("other's index with a row: %v", got)
	}
	// a row names an existing source
	call(404, "PUT", O+"/documents/upstream:"+strings.Repeat("a", 26)+"/extensions/tresor", sa, "")
	call(201, "PUT", O+"/documents/tenant:other/extensions/tresor", sa, "")
	call(400, "PUT", O+"/documents/x/extensions/tresor", sa, "")
	// the block routes of documents are gone
	call(201, "POST", T+"/blocks", tom, `{"body_hash":"`+body+`","reason":"x"}`)
	call(404, "GET", T+"/blocks/"+body+"/attachments", tom, "")
	call(404, "DELETE", T+"/blocks/"+body+"/attachments/"+aid, tom, "")
}
