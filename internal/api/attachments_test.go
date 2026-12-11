package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Attachments over the API (spec 0011 phase 1a; spec 0053 phase 5b-2: the tenant's own source's):
// attached by a tenant administrator, refused to a channel-scoped one, readers-visible only on
// purpose, read through the index by a token whose install grant covers the name or a server
// administrator (the public view, a grantless token and a server token that is no administrator's
// read none), summarised on its index rows, downloaded as files.
func TestAttachmentRoutes(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	tom, eve, ivan, anon := m.toks["tenant admin"], m.toks["ext admin"], m.toks["install"], ""
	// tresor's public 1.0 in prod: its body hash from the index
	body := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, anon, "").json(t) })
	sbom := `{"bomFormat":"CycloneDX","specVersion":"1.5","components":[{"type":"library"},{"type":"library"}]}`
	attach := func(tok, ext, q, mt, doc string) resp {
		return m.call(t, "POST", T+"/extensions/"+ext+"/attachments?"+q, tok, doc, "Content-Type", mt, "Kista-Title", "SBOM%20%D1%81%D0%B1%D0%BE%D1%80%D0%BA%D0%B8")
	}
	// a channel-scoped extension administrator cannot attach: it would show in every channel
	if r := attach(eve, "tresor", "body_hash="+body+"&kind=sbom", "application/vnd.cyclonedx+json", sbom); r.status != 404 {
		t.Fatalf("eve: %d %s", r.status, r.body)
	}
	r := attach(tom, "tresor", "body_hash="+body+"&kind=sbom", "application/vnd.cyclonedx+json", sbom)
	if r.status != 201 || !strings.HasPrefix(r.header.Get("Location"), T+"/extensions/tresor/attachments/") {
		t.Fatalf("attach: %d %s", r.status, r.body)
	}
	doc := r.json(t)
	id, etag := doc["id"].(string), r.header.Get("ETag")
	if doc["visibility"] != "administrators" || doc["title"] != "SBOM сборки" || doc["summary"].(map[string]any)["components"] != 2.0 ||
		doc["source"] != "tenant:acme" || doc["written_by"] != "source" || doc["attached_by"] == nil || doc["origin"] != nil {
		t.Fatalf("attached: %v", doc)
	}
	for q, want := range map[string]int{
		"body_hash=" + body + "&kind=sbom&extra=1":            400,
		"body_hash=" + strings.Repeat("c", 64) + "&kind=sbom": 400, // not one of tresor's bodies
		"body_hash=" + body + "&kind=virus":                   400,
	} {
		if r := attach(tom, "tresor", q, "application/vnd.cyclonedx+json", sbom); r.status != want {
			t.Errorf("%s: %d %s", q, r.status, r.body)
		}
	}
	// readers see nothing until it is made readers-visible
	idx := T + "/channels/prod/extensions/tresor/attachments"
	if got := m.call(t, "GET", idx, ivan, "").json(t)["attachments"].([]any); len(got) != 0 {
		t.Fatalf("administrators-only shown to readers: %v", got)
	}
	if r := m.call(t, "POST", T+"/extensions/tresor/attachments/"+id+"/readers", tom, ""); r.status != 428 {
		t.Fatalf("without If-Match: %d", r.status)
	}
	if r := m.call(t, "POST", T+"/extensions/tresor/attachments/"+id+"/readers", eve, "", "If-Match", etag); r.status != 404 {
		t.Fatalf("eve changes visibility: %d", r.status)
	}
	if r := m.call(t, "POST", T+"/extensions/tresor/attachments/"+id+"/readers", tom, "", "If-Match", etag); r.status != 200 {
		t.Fatalf("readers: %d %s", r.status, r.body)
	}
	got := m.call(t, "GET", idx, ivan, "").json(t)["attachments"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["attached_by"] != nil || got[0].(map[string]any)["visibility"] != nil ||
		got[0].(map[string]any)["source"] != "tenant:acme" {
		t.Fatalf("readers' list: %v", got)
	}
	// the public view lists none (spec 0053 phase 5b-2), and downloads none; nor does a token without
	// an install grant covering the name, or a server token that is no administrator's; a server
	// administrator does
	for who, tok := range map[string]string{"the public view": anon, "no grants": m.toks["no grants"], "a server user": m.toks["server user"]} {
		if got := m.call(t, "GET", idx, tok, "").json(t)["attachments"].([]any); len(got) != 0 {
			t.Fatalf("%s lists documents: %v", who, got)
		}
		if r := m.call(t, "GET", idx+"/"+id, tok, ""); r.status != 404 {
			t.Fatalf("%s downloads a document: %d", who, r.status)
		}
	}
	if got := m.call(t, "GET", idx, m.toks["server admin"], "").json(t)["attachments"].([]any); len(got) != 1 {
		t.Fatalf("a server administrator's index: %v", got)
	}
	// the download: a file, never rendered
	dl := m.call(t, "GET", idx+"/"+id, ivan, "")
	if dl.status != 200 || string(dl.body) != sbom || dl.header.Get("Content-Type") != "application/vnd.cyclonedx+json" ||
		dl.header.Get("Content-Disposition") != `attachment; filename="`+id+`.json"` || dl.header.Get("X-Content-Type-Options") != "nosniff" ||
		dl.header.Get("Content-Security-Policy") != "sandbox" || dl.header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("download: %d %v", dl.status, dl.header)
	}
	// the index rows carry the summary per kind, for the body's rows only, in a token's view
	rowsOf := func(tok string) []any {
		return m.call(t, "GET", T+"/channels/prod/extensions/tresor", tok, "").json(t)["releases"].([]any)
	}
	seen := 0
	for _, x := range rowsOf(ivan) {
		r := x.(map[string]any)
		a, ok := r["attachments"].(map[string]any)
		if (r["body_hash"] == body) != ok {
			t.Fatalf("row %v: %v", r["version"], a)
		}
		if ok {
			seen++
			if s := a["sbom"].(map[string]any); s["count"] != 1.0 || s["latest"].(map[string]any)["components"] != 2.0 {
				t.Fatalf("summary: %v", s)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no row carried the summary")
	}
	for _, tok := range []string{anon, m.toks["no grants"], m.toks["server user"]} {
		for _, x := range rowsOf(tok) {
			if a, ok := x.(map[string]any)["attachments"]; ok {
				t.Fatalf("a row carries documents to a caller without install: %v", a)
			}
		}
	}
	// the management list: administrators (eve is channel-scoped: no)
	if r := m.call(t, "GET", T+"/extensions/tresor/attachments", eve, ""); r.status != 404 {
		t.Fatalf("eve lists: %d", r.status)
	}
	if r := m.call(t, "GET", T+"/extensions/tresor/attachments/"+id+"/content", tom, ""); r.status != 200 || string(r.body) != sbom {
		t.Fatalf("content: %d", r.status)
	}
	var list struct {
		Attachments []map[string]any `json:"attachments"`
	}
	if err := json.Unmarshal(m.call(t, "GET", T+"/extensions/tresor/attachments?kind=sbom&written_by=source", tom, "").body, &list); err != nil ||
		len(list.Attachments) != 1 || list.Attachments[0]["head"] != true || list.Attachments[0]["attached_by"] == nil {
		t.Fatalf("management list: %v %v", list, err)
	}
	for _, q := range []string{"written_by=tenant", "origin=tenant", "origin="} { // origin is gone: written_by
		if r := m.call(t, "GET", T+"/extensions/tresor/attachments?"+q, tom, ""); r.status != 400 {
			t.Errorf("?%s: %d", q, r.status)
		}
	}
	// removal: then readers see nothing, and the download is gone
	if r := m.call(t, "DELETE", T+"/extensions/tresor/attachments/"+id, tom, ""); r.status != http.StatusNoContent {
		t.Fatalf("remove: %d", r.status)
	}
	if r := m.call(t, "GET", idx+"/"+id, ivan, ""); r.status != 404 {
		t.Fatalf("a removed download: %d", r.status)
	}
}

// Spec 0053 phase 5b-2 over the API, with two tenants: a server administrator writes documents about
// any source's entry (a report too; on a tenant's route as the server), changes and removes any, and
// makes an entry's documents visible to a tenant; a tenant sees its own source's (the server's on its
// builds among them), an entry's it was made to see (the server's and the source's readers heads),
// and nothing else; it writes neither a report nor another source's document, and changes none the
// server wrote. The block routes of documents are gone.
func TestDocumentRoutes(t *testing.T) {
	m := newMgmt(t)
	const T, O, S = "/api/v1/tenants/acme", "/api/v1/tenants/other", "/api/v1/catalogue"
	tom, olga, ivan, sa := m.toks["tenant admin"], m.toks["other admin"], m.toks["install"], m.toks["server admin"]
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
	// other's own source holds geo 1.0
	b, _, err := m.rel.AddToCatalogue(ctx, admin, "other", bytes.NewReader(checked(t, "geo", 21, cpp("1.0"))), release.AddOptions{Name: "geo"})
	if err != nil {
		t.Fatal(err)
	}
	report := func(path, tok, body string, want int, q ...string) resp {
		t.Helper()
		return call(want, "POST", path+"?body_hash="+body+"&kind=report"+strings.Join(q, ""), tok, reportDoc(1, body), "Content-Type", attachment.Report,
			"Kista-Title", "Report")
	}
	// the server's report about other's build: other sees it (its source), acme does not
	r := report(S+"/tenant:other/extensions/geo/attachments", sa, b.BodyHash, 201).json(t)
	rid := r["id"].(string)
	if r["source"] != "tenant:other" || r["written_by"] != "server" || r["attached_by"] == nil {
		t.Fatalf("the server's report: %v", r)
	}
	if got := call(200, "GET", O+"/extensions/geo/attachments", olga, "").json(t)["attachments"].([]any); len(got) != 1 ||
		got[0].(map[string]any)["attached_by"] != "server" || got[0].(map[string]any)["written_by"] != "server" { // masked, as its events show the actor
		t.Fatalf("other's list: %v", got)
	}
	if got := ids(T+"/extensions/geo/attachments", tom); len(got) != 0 {
		t.Fatalf("acme sees other's documents without a row: %v", got)
	}
	// the server's routes: its administrators' only; a source named as they name it
	call(404, "GET", S+"/tenant:other/extensions/geo/attachments", olga, "")
	call(404, "GET", S+"/tenant:nope/extensions/geo/attachments", sa, "")
	call(400, "GET", S+"/tenant:other/extensions/geo/attachments?source=tenant:acme", sa, "")
	call(400, "POST", S+"/tenant:other/extensions/geo/attachments?body_hash="+strings.Repeat("e", 64)+"&kind=notes", sa, "# n",
		"Content-Type", "text/markdown", "Kista-Title", "N")
	if got := ids(S+"/tenant:other/extensions/geo/attachments", sa); len(got) != 1 || got[0] != rid {
		t.Fatalf("the server's list: %v", got)
	}
	call(200, "GET", S+"/tenant:other/extensions/geo/attachments/"+rid+"/content", sa, "")

	// a tenant writes no report, nothing about another source's body, and supersedes, removes or
	// changes nothing the server wrote
	tresor := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, "", "").json(t) })
	if r := report(T+"/extensions/tresor/attachments", tom, tresor, 403); !strings.Contains(string(r.body), "forbidden") {
		t.Fatalf("a tenant's report: %s", r.body)
	}
	call(400, "POST", T+"/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=notes", tom, "# n", "Content-Type", "text/markdown", "Kista-Title", "N")
	own := report(S+"/tenant:acme/extensions/tresor/attachments", sa, tresor, 201).json(t)
	oid := own["id"].(string)
	call(400, "POST", T+"/extensions/tresor/attachments?body_hash="+tresor+"&kind=notes&supersedes="+oid, tom, "# n", "Content-Type", "text/markdown",
		"Kista-Title", "N")
	call(403, "DELETE", T+"/extensions/tresor/attachments/"+oid, tom, "")
	call(403, "POST", T+"/extensions/tresor/attachments/"+oid+"/readers", tom, "", "If-Match", `"v1"`)
	// a server administrator on the tenant's route writes as the server, a report too; the tenant
	// changes none of it, and sees who attached it masked, as its events show the actor
	onTenant := report(T+"/extensions/tresor/attachments", sa, tresor, 201).json(t)
	if onTenant["written_by"] != "server" || onTenant["source"] != "tenant:acme" {
		t.Fatalf("the server on the tenant's route: %v", onTenant)
	}
	call(403, "DELETE", T+"/extensions/tresor/attachments/"+onTenant["id"].(string), tom, "")
	if got := call(200, "GET", T+"/extensions/tresor/attachments/"+onTenant["id"].(string), tom, "").json(t); got["attached_by"] != "server" {
		t.Fatalf("a server writer, as the tenant sees it: %v", got)
	}
	// the server changes and removes any document (moderation): the tenant's own notes
	notes := call(201, "POST", T+"/extensions/tresor/attachments?body_hash="+tresor+"&kind=notes", tom, "# n", "Content-Type", "text/markdown",
		"Kista-Title", "N").json(t)["id"].(string)
	call(200, "POST", S+"/tenant:acme/extensions/tresor/attachments/"+notes+"/readers", sa, "", "If-Match", `"v1"`)
	call(204, "DELETE", S+"/tenant:acme/extensions/tresor/attachments/"+notes, sa, "")
	// the block routes of documents are gone
	call(404, "GET", T+"/blocks/"+tresor+"/attachments", tom, "")
	// the server's own report, made readers': acme's install holders see it on tresor's rows, the public
	// view does not
	call(200, "POST", S+"/tenant:acme/extensions/tresor/attachments/"+oid+"/readers", sa, "", "If-Match", `"v1"`)
	if got := ids(T+"/channels/prod/extensions/tresor/attachments", ivan); len(got) != 1 || got[0] != oid {
		t.Fatalf("acme's readers: %v", got)
	}
	if got := ids(T+"/channels/prod/extensions/tresor/attachments", ""); len(got) != 0 {
		t.Fatalf("the public view: %v", got)
	}

	// visibility: a server administrator's, per tenant and entry; told in the tenant
	V := T + "/documents/tenant:other/extensions/geo"
	// one entry's row (spec 0053 phase 5c-9, P43): read by whoever reads the list, 404 without one
	call(201, "POST", T+"/grants", tom, `{"principal":"subject:corp|aud","verbs":["audit"]}`)
	aud := m.keys.sign(t, idpURL, map[string]any{"sub": "aud", "aud": publicURL + "/acme"})
	readers := map[string]string{"tenant admin": tom, "auditor": aud, "server admin": sa}
	none := call(404, "GET", V, tom, "").body
	for who, tok := range readers {
		if r := call(404, "GET", V, tok, ""); string(r.body) != string(none) {
			t.Fatalf("%s reads no row as: %s", who, r.body)
		}
	}
	call(404, "PUT", V, tom, "")
	call(404, "PUT", T+"/documents/tenant:nope/extensions/geo", sa, "")
	if v := call(201, "PUT", V, sa, "").json(t); v["source"] != "tenant:other" || v["name"] != "geo" {
		t.Fatalf("a row: %v", v)
	}
	call(200, "PUT", V, sa, "")
	for who, tok := range readers {
		v := call(200, "GET", V, tok, "").json(t)
		if v["source"] != "tenant:other" || v["name"] != "geo" || v["set_at"] == "" || v["set_by"] == nil || v["package_type"] != nil {
			t.Fatalf("%s reads the row as: %v", who, v)
		}
	}
	// the default type named; a type the server does not know; another name, an unknown source, a
	// source not in a form, another tenant's rows: none is this row
	call(200, "GET", V+"?type=duckdb_extension", tom, "")
	call(400, "GET", V+"?type=adbc_driver", tom, "")
	call(400, "GET", T+"/documents/other/extensions/geo", tom, "")
	call(404, "GET", O+"/documents/tenant:other/extensions/geo", olga, "")
	// no oracle (the coordinator's review): an unknown name, a tenant, an upstream or a removed
	// upstream's id that is none, each answers as no row does, byte for byte
	for _, p := range []string{"tenant:other/extensions/hex", "tenant:nope/extensions/geo", "upstream:nope/extensions/geo",
		"upstream-id:" + store.NewID() + "/extensions/geo"} {
		if r := call(404, "GET", T+"/documents/"+p, tom, ""); string(r.body) != string(none) {
			t.Fatalf("%s: %s, want %s", p, r.body, none)
		}
	}
	// nobody else of acme's reads it, each answered as no row is: an install holder, a channel's
	// administrator, an extension's administrator in a channel and one of geo itself (admin on geo, in
	// every channel), a server user
	call(201, "POST", T+"/grants", tom, `{"principal":"subject:corp|geoadm","verbs":["admin"],"extension":"geo"}`)
	geoAdmin := m.keys.sign(t, idpURL, map[string]any{"sub": "geoadm", "aud": publicURL + "/acme"})
	for who, tok := range map[string]string{"install": ivan, "channel adm": m.toks["channel adm"], "ext admin": m.toks["ext admin"],
		"geo's admin": geoAdmin, "server user": m.toks["server user"]} {
		if r := m.call(t, "GET", V, tok, ""); r.status != 404 || string(r.body) != string(none) {
			t.Fatalf("%s reads the row: %d %s", who, r.status, r.body)
		}
	}
	// another tenant's administrator: its token is not acme's (401)
	call(401, "GET", V, olga, "")
	if got := ids(T+"/extensions/geo/attachments", tom); len(got) != 1 || got[0] != rid {
		t.Fatalf("acme with a row: %v", got)
	}
	// other's own notes: kept to its administrators, acme sees none; shown to readers, acme sees them
	onotes := call(201, "POST", O+"/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=notes", olga, "# ours", "Content-Type", "text/markdown",
		"Kista-Title", "Ours").json(t)["id"].(string)
	if got := ids(T+"/extensions/geo/attachments", tom); len(got) != 1 {
		t.Fatalf("acme sees other's administrators' notes: %v", got)
	}
	call(200, "POST", O+"/extensions/geo/attachments/"+onotes+"/readers", olga, "", "If-Match", `"v1"`)
	if got := ids(T+"/extensions/geo/attachments", tom); len(got) != 2 {
		t.Fatalf("acme without other's readers' notes: %v", got)
	}
	if got := call(200, "GET", T+"/extensions/geo/attachments/"+onotes, tom, "").json(t); got["attached_by"] != nil {
		t.Fatalf("another source's principal shown: %v", got)
	}
	call(403, "DELETE", T+"/extensions/geo/attachments/"+rid, tom, "")
	for tok, want := range map[string]int{tom: 200, sa: 200, ivan: 404, olga: 401} {
		r := call(want, "GET", T+"/documents", tok, "")
		if want == 200 {
			if rows := r.json(t)["documents"].([]any); len(rows) != 1 || rows[0].(map[string]any)["source"] != "tenant:other" {
				t.Fatalf("acme's rows: %v", rows)
			}
		}
	}
	evs := call(200, "GET", T+"/events?kind=documents.set", tom, "").json(t)["events"].([]any)
	if len(evs) != 1 {
		t.Fatalf("documents.set: %v", evs)
	}
	// the source's tenant learns who sees its documents; the server too
	if got := call(200, "GET", O+"/events?kind=documents.set", olga, "").json(t)["events"].([]any); len(got) != 1 ||
		got[0].(map[string]any)["data"].(map[string]any)["tenant"] != "acme" {
		t.Fatalf("documents.set in the source's tenant: %v", got)
	}
	if got := call(200, "GET", "/api/v1/events?kind=documents.set", sa, "").json(t)["events"].([]any); len(got) != 1 {
		t.Fatalf("documents.set at the server: %v", got)
	}
	// the server's report told in its source's tenant (and the tenant's own notes too); the tenant's
	// own act is not the server's
	if got := call(200, "GET", O+"/events?kind=attachment.add", olga, "").json(t)["events"].([]any); len(got) != 2 {
		t.Fatalf("attachment.add in other: %v", got)
	}
	for _, e := range call(200, "GET", "/api/v1/events?kind=attachment.add", sa, "").json(t)["events"].([]any) {
		if strings.Contains(e.(map[string]any)["actor"].(string), "olga") || strings.Contains(e.(map[string]any)["actor"].(string), "tom") {
			t.Fatalf("a tenant's own act at the server: %v", e)
		}
	}
	// the rows page by the API's cursor
	for _, n := range []string{"hex", "zip"} {
		call(201, "PUT", T+"/documents/tenant:other/extensions/"+n, sa, "")
	}
	page1 := call(200, "GET", T+"/documents?limit=2", tom, "").json(t)
	page2 := call(200, "GET", T+"/documents?limit=2&cursor="+url.QueryEscape(page1["next"].(string)), tom, "").json(t)
	if len(page1["documents"].([]any)) != 2 || len(page2["documents"].([]any)) != 1 || page2["next"] != nil && page2["next"] != "" ||
		page2["documents"].([]any)[0].(map[string]any)["name"] != "zip" {
		t.Fatalf("pages: %v %v", page1, page2)
	}
	call(400, "GET", T+"/documents?cursor=bm9wZQ", tom, "")
	call(204, "DELETE", V, sa, "")
	call(404, "DELETE", V, sa, "")
	call(404, "GET", V, tom, "")
	if got := ids(T+"/extensions/geo/attachments", tom); len(got) != 0 {
		t.Fatalf("acme after the row: %v", got)
	}
	call(200, "GET", T+"/events?kind=documents.clear", tom, "")
	// the server removes any document of the entry
	call(204, "DELETE", S+"/tenant:other/extensions/geo/attachments/"+url.PathEscape(rid), sa, "")
	if got := ids(O+"/extensions/geo/attachments", olga); len(got) != 1 || got[0] != onotes {
		t.Fatalf("other after the removal: %v", got)
	}
	// a row of another type (spec 0034), as a later spec registers one: its own row, read with its type;
	// the default type's none
	unregister := pkgtype.RegisterForTest("test_package")
	defer unregister()
	call(404, "GET", V+"?type=test_package", tom, "")
	call(201, "PUT", V+"?type=test_package", sa, "")
	if v := call(200, "GET", V+"?type=test_package", tom, "").json(t); v["package_type"] != "test_package" || v["name"] != "geo" || v["source"] != "tenant:other" {
		t.Fatalf("a typed row: %v", v)
	}
	call(404, "GET", V, tom, "")
	call(204, "DELETE", V+"?type=test_package", sa, "")
	call(404, "GET", V+"?type=test_package", tom, "")
}
