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

func TestReportRoutes(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	tom := m.toks["tenant admin"]
	body := tresorBody(t, func(p string) map[string]any { return m.call(t, "GET", p, "", "").json(t) })
	attach := func(q, mt, doc string) resp {
		return m.call(t, "POST", T+"/extensions/tresor/attachments?"+q, tom, doc, "Content-Type", mt, "Kista-Title", "Report")
	}
	// the kind: attached with its media type, summarised by its floor; refused when its body list
	// leaves the body out, or with another kind's media type
	r := attach("body_hash="+body+"&kind=report", attachment.Report, reportDoc(1, body))
	if r.status != 201 {
		t.Fatalf("attach a report: %d %s", r.status, r.body)
	}
	first := r.json(t)
	sum := first["summary"].(map[string]any)
	if first["kind"] != "report" || first["media_type"] != attachment.Report || sum["issue"] != 1.0 || sum["read"] != true || sum["bodies"] != 1.0 ||
		sum["depth"] != "static" || sum["html"] != nil {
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
	// a correction supersedes it
	r = attach("body_hash="+body+"&kind=report&supersedes="+first["id"].(string), attachment.Report, reportDoc(2, body))
	if r.status != 201 {
		t.Fatalf("a correction: %d %s", r.status, r.body)
	}
	second := r.json(t)["id"].(string)

	// the document is downloaded as its own type, sandboxed: kista never serves text/html
	got := m.call(t, "GET", T+"/extensions/tresor/attachments/"+second+"/content", tom, "")
	if got.status != 200 || got.header.Get("Content-Type") != attachment.Report || got.header.Get("Content-Security-Policy") != "sandbox" ||
		got.header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(got.header.Get("Content-Disposition"), "attachment;") ||
		string(got.body) != reportDoc(2, body) {
		t.Fatalf("content: %d %v", got.status, got.header)
	}

	// the list: by kind, and narrowed to a source's version and to chain heads
	source := ""
	for _, e := range m.call(t, "GET", T+"/catalogue?name=tresor", tom, "").json(t)["entries"].([]any) {
		source = e.(map[string]any)["source"].(string)
	}
	if source == "" {
		t.Fatal("no catalogue entry of tresor")
	}
	ids := func(q string) []string {
		t.Helper()
		r := m.call(t, "GET", T+"/extensions/tresor/attachments?"+q, tom, "")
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
		"kind=report":                                      2,
		"kind=report&head=true":                            1,
		"kind=report&head=false":                           2,
		"source=" + src + "&version=1.0":                   2,
		"source=" + src + "&version=1.0&head=true":         1,
		"source=" + src + "&version=9.9&head=true":         0,
		"version=1.0&head=true":                            1,
		"source=" + src + "&version=1.0&kind=sbom":         0,
		"source=" + src + "&version=1.0&body_hash=" + body: 2,
	} {
		if got := ids(q); len(got) != want {
			t.Errorf("?%s: %d documents, want %d", q, len(got), want)
		}
	}
	if got := ids("source=" + src + "&version=1.0&head=true"); len(got) != 1 || got[0] != second {
		t.Fatalf("the head: %v, want %s", got, second)
	}
	for _, q := range []string{"head=maybe", "source=upstream:nope", "source=elsewhere", "kind=nope", "version=" + strings.Repeat("9", 201)} {
		if r := m.call(t, "GET", T+"/extensions/tresor/attachments?"+q, tom, ""); r.status != 400 {
			t.Errorf("?%s: %d", q, r.status)
		}
	}
	// a caller who cannot read documents gets none of it
	if r := m.call(t, "GET", T+"/extensions/tresor/attachments?head=true", m.toks["install"], ""); r.status != 404 {
		t.Errorf("a reader lists documents: %d", r.status)
	}

}
