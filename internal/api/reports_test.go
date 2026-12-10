package api_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
)

// Spec 0045 over the API: the kind report and the attachments list narrowed to a waiting version.

// tresorBody is the body of tresor 1.0 in acme's prod, read through the index API.
func tresorBody(t *testing.T, call func(path string) map[string]any) string {
	t.Helper()
	for _, x := range call("/api/v1/tenants/acme/channels/prod/extensions/tresor")["releases"].([]any) {
		if r := x.(map[string]any); r["version"] == "1.0" {
			return r["body_hash"].(string)
		}
	}
	t.Fatal("no tresor 1.0")
	return ""
}

func reportDoc(issue int, bodies ...string) string {
	var listed []any
	for _, b := range bodies {
		listed = append(listed, map[string]any{"hash": b, "read": true})
	}
	b, _ := json.Marshal(map[string]any{"envelope": "kista.report.v1", "report": "rep-1", "issue": issue, "issued_at": "2026-11-16T10:00:00Z",
		"depth": "static", "subject": map[string]any{"bodies": listed}, "attention": []any{map[string]any{"kind": "network", "count": 2}},
		"kinds_evaluated": 4, "html": "<h1>Report</h1><script>alert(1)</script>"})
	return string(b)
}

// Spec 0045 and spec 0053 phase 5b-2: a report is the server's to write, about a source's body; the
// source's tenant reads its heads, narrowed to a waiting version.
func TestReportRoutes(t *testing.T) {
	m := newMgmt(t)
	const T, S = "/api/v1/tenants/acme", "/api/v1/catalogue/tenant:acme"
	tom, sa := m.toks["tenant admin"], m.toks["server admin"]
	body := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, "", "").json(t) })
	attach := func(q, mt, doc string) resp {
		return m.call(t, "POST", S+"/extensions/tresor/attachments?"+q, sa, doc, "Content-Type", mt, "Kista-Title", "Report")
	}
	// the kind: attached with its media type, summarised by its floor; refused when its body list
	// leaves the body out, or with another kind's media type
	r := attach("body_hash="+body+"&kind=report", attachment.Report, reportDoc(1, body))
	if r.status != 201 || !strings.HasPrefix(r.header.Get("Location"), S+"/extensions/tresor/attachments/") {
		t.Fatalf("attach a report: %d %s", r.status, r.body)
	}
	first := r.json(t)
	sum := first["summary"].(map[string]any)
	if first["kind"] != "report" || first["media_type"] != attachment.Report || sum["issue"] != 1.0 || sum["read"] != true || sum["bodies"] != 1.0 ||
		sum["depth"] != "static" || sum["html"] != nil || first["written_by"] != "server" || first["source"] != "tenant:acme" {
		t.Fatalf("attached: %v", first)
	}
	for name, r := range map[string]resp{
		"a report about another body": attach("body_hash="+body+"&kind=report", attachment.Report, reportDoc(1, strings.Repeat("e", 64))),
		"a report as a review":        attach("body_hash="+body+"&kind=report", attachment.Review, reportDoc(1, body)),
		"html of another type":        attach("body_hash="+body+"&kind=report", attachment.Report, strings.Replace(reportDoc(1, body), `"html":"`, `"html":["`, 1)),
	} {
		if r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// the tenant writes none (spec 0053 phase 5b-2)
	if r := m.call(t, "POST", T+"/extensions/tresor/attachments?body_hash="+body+"&kind=report", tom, reportDoc(1, body), "Content-Type",
		attachment.Report, "Kista-Title", "Report"); r.status != 403 {
		t.Fatalf("a tenant's report: %d %s", r.status, r.body)
	}
	// a correction supersedes it
	r = attach("body_hash="+body+"&kind=report&supersedes="+first["id"].(string), attachment.Report, reportDoc(2, body))
	if r.status != 201 {
		t.Fatalf("a correction: %d %s", r.status, r.body)
	}
	second := r.json(t)["id"].(string)

	// the document is downloaded as its own type, sandboxed: kista never serves text/html
	for _, path := range []string{T + "/extensions/tresor/attachments/" + second + "/content", S + "/extensions/tresor/attachments/" + second + "/content"} {
		got := m.call(t, "GET", path, map[bool]string{true: sa, false: tom}[strings.HasPrefix(path, S)], "")
		if got.status != 200 || got.header.Get("Content-Type") != attachment.Report || got.header.Get("Content-Security-Policy") != "sandbox" ||
			got.header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(got.header.Get("Content-Disposition"), "attachment;") ||
			string(got.body) != reportDoc(2, body) {
			t.Fatalf("%s: %d %v", path, got.status, got.header)
		}
	}

	// the tenant's list: the server's heads (every head to its administrators), by kind, and narrowed
	// to a source's version; the server's list holds the chain
	source := ""
	for _, e := range m.call(t, "GET", T+"/catalogue?name=tresor", tom, "").json(t)["entries"].([]any) {
		source = e.(map[string]any)["source"].(string)
	}
	if source == "" {
		t.Fatal("no catalogue entry of tresor")
	}
	ids := func(base, tok, q string) []string {
		t.Helper()
		r := m.call(t, "GET", base+"/extensions/tresor/attachments?"+q, tok, "")
		if r.status != 200 {
			t.Fatalf("%s: %d %s", q, r.status, r.body)
		}
		var out []string
		for _, a := range r.json(t)["attachments"].([]any) {
			out = append(out, a.(map[string]any)["id"].(string))
		}
		return out
	}
	src := url.QueryEscape(source)
	for q, want := range map[string]int{
		"kind=report":                                      1,
		"kind=report&head=true":                            1,
		"kind=report&head=false":                           1,
		"written_by=server":                                1,
		"written_by=source":                                0,
		"source=" + src + "&version=1.0":                   1,
		"source=" + src + "&version=1.0&head=true":         1,
		"source=" + src + "&version=9.9&head=true":         0,
		"version=1.0&head=true":                            1,
		"source=" + src + "&version=1.0&kind=sbom":         0,
		"source=" + src + "&version=1.0&body_hash=" + body: 1,
	} {
		if got := ids(T, tom, q); len(got) != want {
			t.Errorf("?%s: %d documents, want %d", q, len(got), want)
		}
	}
	if got := ids(T, tom, "source="+src+"&version=1.0&head=true"); len(got) != 1 || got[0] != second {
		t.Fatalf("the head: %v, want %s", got, second)
	}
	if got := ids(S, sa, "kind=report"); len(got) != 2 {
		t.Fatalf("the server's chain: %v", got)
	}
	if got := ids(S, sa, "kind=report&head=true"); len(got) != 1 || got[0] != second {
		t.Fatalf("the server's head: %v", got)
	}
	for _, q := range []string{"head=maybe", "kind=nope", "version=" + strings.Repeat("9", 201)} {
		if r := m.call(t, "GET", T+"/extensions/tresor/attachments?"+q, tom, ""); r.status != 400 {
			t.Errorf("?%s: %d", q, r.status)
		}
	}
	// spec 0053 phase 5c-1 (the coordinator's review): a source that names none the caller reads names
	// no document, as the catalogue's ?source= does: an empty list, never an oracle of a name
	for _, q := range []string{"source=upstream:nope", "source=elsewhere"} {
		if got := ids(T, tom, q); len(got) != 0 {
			t.Errorf("?%s: %v", q, got)
		}
	}
	// a caller who cannot read documents gets none of it
	if r := m.call(t, "GET", T+"/extensions/tresor/attachments?head=true", m.toks["install"], ""); r.status != 404 {
		t.Errorf("a reader lists documents: %d", r.status)
	}
}
