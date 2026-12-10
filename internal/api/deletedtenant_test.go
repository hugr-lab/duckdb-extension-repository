package api_test

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5c-1 (the reviews' blocker): a deleted tenant's builds. On a tenant's routes every
// caller, a server administrator's token too, reads its entry, metadata and documents while the
// sources list names the deleted tenant (a build of it, not purged: store.ResolveListedSource; the
// coordinator's review: one resolution on a tenant's routes), by the label the list and the catalogue
// give it, tenant:<name>, and nothing once it is not listed (an empty list for the documents, as for
// the catalogue); a server administrator purges its builds at DELETE /api/v1/catalogue/builds/{id} and
// reads its documents on the server's routes always. The follow, rule, placement and decision routes
// keep "is no source".
func TestDeletedTenantBuilds(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	if _, err := m.env.ten.CreateTenant(ctx, admin, "gone", ""); err != nil {
		t.Fatal(err)
	}
	b, _, err := m.rel.AddToCatalogue(ctx, admin, "gone", bytes.NewReader(checked(t, "geo", 31, cpp("1.0"))), release.AddOptions{Name: "geo"})
	if err != nil {
		t.Fatal(err)
	}
	// the server's report about it, shown to acme by a visibility row
	report := reportDoc(1, b.BodyHash)
	rid := call(201, "POST", "/api/v1/catalogue/tenant:gone/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=report", sa, report,
		"Content-Type", attachment.Report, "Kista-Title", "Report").json(t)["id"].(string)
	call(201, "PUT", T+"/documents/tenant:gone/extensions/geo", sa, "")
	if _, err := m.env.ten.SetTenantState(ctx, admin, "gone", store.TenantSuspended, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.env.ten.Delete(ctx, admin, "gone", 0, 0); err != nil {
		t.Fatal(err)
	}

	const entry = T + "/catalogue/tenant:gone/extensions/geo"
	docs := func(tok string) []any {
		t.Helper()
		return call(200, "GET", T+"/extensions/geo/attachments?source=tenant:gone", tok, "").json(t)["attachments"].([]any)
	}
	listed := func(tok string) bool {
		t.Helper()
		for _, x := range call(200, "GET", T+"/catalogue/sources", tok, "").json(t)["sources"].([]any) {
			if x := x.(map[string]any); x["source"] == "tenant:gone" {
				return x["removed"] == true
			}
		}
		return false
	}
	// listed: a server administrator and acme's administrator read it by its name
	for who, tok := range map[string]string{"the server": sa, "acme": ta} {
		if !listed(tok) {
			t.Fatalf("%s: the deleted tenant not listed", who)
		}
		es := call(200, "GET", T+"/catalogue?source=tenant:gone", tok, "").json(t)["entries"].([]any)
		if len(es) != 1 || es[0].(map[string]any)["source"] != "tenant:gone" || es[0].(map[string]any)["name"] != "geo" {
			t.Fatalf("%s: the catalogue by its name: %v", who, es)
		}
		if all := call(200, "GET", T+"/catalogue", tok, "").json(t)["entries"].([]any); !slices.ContainsFunc(all, func(x any) bool {
			return x.(map[string]any)["source"] == "tenant:gone"
		}) {
			t.Fatalf("%s: the catalogue names it otherwise: %v", who, all)
		}
		if v := call(200, "GET", entry, tok, "").json(t); v["source"] != "tenant:gone" || len(v["versions"].([]any)) != 1 {
			t.Fatalf("%s: its entry: %v", who, v)
		}
		if v := call(200, "GET", entry+"/meta", tok, "").json(t); v["source"] != "tenant:gone" {
			t.Fatalf("%s: its metadata: %v", who, v)
		}
		if d := docs(tok); len(d) != 1 || d[0].(map[string]any)["source"] != "tenant:gone" || d[0].(map[string]any)["id"] != rid {
			t.Fatalf("%s: its documents: %v", who, d)
		}
		if r := call(200, "GET", T+"/extensions/geo/attachments/"+rid+"/content", tok, ""); string(r.body) != report {
			t.Fatalf("%s: the document's body: %s", who, r.body)
		}
	}
	// what places a release of it: still no source, the tenant being deleted
	if r := call(400, "PUT", T+"/channels/prod/follows/tenant:gone", ta, ""); !strings.Contains(string(r.body), "is no source") {
		t.Fatalf("a follow of a deleted tenant: %s", r.body)
	}
	call(400, "PUT", T+"/channels/prod/sources/geo", ta, `{"source":"tenant:gone","mode":"manual"}`)
	call(400, "POST", T+"/channels/prod/extensions/geo/releases/place", sa, `{"source":"tenant:gone","version":"1.0"}`)
	if r := call(400, "PUT", T+"/decisions", ta, `{"kind":"skip","channel":"prod","source":"tenant:gone","name":"geo","version":"1.0"}`); !strings.Contains(string(r.body), "is no source") {
		t.Fatalf("a decision of a deleted tenant: %s", r.body)
	}
	// purged by a server administrator: no caller of a tenant's route reaches it any more; the
	// server's routes read its documents (they stay, about the purged build's tombstone)
	call(404, "DELETE", "/api/v1/catalogue/builds/"+b.ID, ta, "")
	call(204, "DELETE", "/api/v1/catalogue/builds/"+b.ID, sa, "")
	if listed(ta) || listed(sa) {
		t.Fatal("a deleted tenant listed with its builds purged")
	}
	for _, tok := range []string{ta, sa} {
		call(404, "GET", entry, tok, "")
		call(404, "GET", entry+"/meta", tok, "")
		if d := docs(tok); len(d) != 0 {
			t.Fatalf("the documents by an unlisted name: %v", d)
		}
		if es := call(200, "GET", T+"/catalogue?source=tenant:gone", tok, "").json(t)["entries"].([]any); len(es) != 0 {
			t.Fatalf("the catalogue by an unlisted name: %v", es)
		}
	}
	d := call(200, "GET", "/api/v1/catalogue/tenant:gone/extensions/geo/attachments", sa, "").json(t)["attachments"].([]any)
	if len(d) != 1 || d[0].(map[string]any)["id"] != rid || d[0].(map[string]any)["build_purged"] != true {
		t.Fatalf("the server's routes read its documents: %v", d)
	}
}

// Spec 0053 phase 5c-1: an event's source is labelled from the source resolved, by the form that
// reaches it, whichever form the caller typed: a placement by hand (release.place), a decision
// (decision.set, and its answer), a follow set and cleared (follow.set, follow.clear, and the
// follow's answer) and a rule (source.set) naming a live upstream by its id are told as
// upstream:<name>; a follow is read by either form (the coordinator's review).
func TestEventSourcesLabelled(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	id := m.repoUpstream(t, "repo")
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.UpstreamSource(id), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("5", 64), Origin: store.OriginUpstream, Visibility: store.Public, Checked: true,
			CreatedBy: "system:upstream:repo"}
		if err := tx.FindOrInsertBuild(ctx, "", &b); err != nil {
			return err
		}
		return tx.SetLanded(ctx, b.ID)
	}); err != nil {
		t.Fatal(err)
	}
	typed := `"source":"upstream-id:` + id + `"`
	call(201, "POST", T+"/channels/prod/extensions/geo/releases/place", sa, `{`+typed+`,"version":"1.0"}`)
	// the entry read by the id form answers the label (the coordinator's review)
	if v := call(200, "GET", T+"/catalogue/upstream-id:"+id+"/extensions/geo", ta, "").json(t); v["source"] != "upstream:repo" {
		t.Errorf("the entry by the id form: %v", v)
	}
	d := call(201, "PUT", T+"/decisions", ta, `{"kind":"skip","channel":"prod",`+typed+`,"name":"geo","version":"1.0"}`).json(t)
	if d["source"] != "upstream:repo" {
		t.Fatalf("the decision's answer: %v", d)
	}
	for _, kind := range []string{"release.place", "decision.set"} {
		evs := call(200, "GET", T+"/events?kind="+kind+"&subject=channel:prod/ext:geo", ta, "").json(t)["events"].([]any)
		if len(evs) != 1 || evs[0].(map[string]any)["data"].(map[string]any)["source"] != "upstream:repo" {
			t.Errorf("%s: %v", kind, evs)
		}
	}
	// a follow by the id form: answered, read and told by the label
	F := T + "/channels/prod/follows/upstream-id:" + id
	if v := call(200, "PUT", F, ta, "").json(t); v["source"] != "upstream:repo" {
		t.Errorf("the follow's answer: %v", v)
	}
	if v := call(200, "GET", F, ta, "").json(t); v["source"] != "upstream:repo" {
		t.Errorf("the follow read by its id form: %v", v)
	}
	call(200, "PUT", T+"/channels/prod/sources/geo", ta, `{`+typed+`,"mode":"auto"}`)
	call(204, "DELETE", F, ta, "")
	call(404, "GET", F, ta, "")
	for kind, subject := range map[string]string{"follow.set": "channel:prod", "follow.clear": "channel:prod", "source.set": "channel:prod/ext:geo"} {
		evs := call(200, "GET", T+"/events?kind="+kind+"&subject="+subject, ta, "").json(t)["events"].([]any)
		if len(evs) == 0 || evs[0].(map[string]any)["data"].(map[string]any)["source"] != "upstream:repo" { // the newest first
			t.Errorf("%s: %v", kind, evs)
		}
	}
}

// Spec 0053 phase 5c-1 (the coordinator's review, from the reviews' probe): deletion history is not
// read by typing names: a deleted tenant with no build (gone1) or with its builds purged (gonep)
// answers every tenant route taking a source exactly as an unknown name (none1) does, byte for byte
// (the names swapped), its headers too, to each of a tenant's principals.
func TestDeletedTenantAsUnknownName(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	for _, name := range []string{"gone1", "gonep"} {
		if _, err := m.env.ten.CreateTenant(ctx, admin, name, ""); err != nil {
			t.Fatal(err)
		}
	}
	// gonep: a build, purged after the deletion
	b, _, err := m.rel.AddToCatalogue(ctx, admin, "gonep", bytes.NewReader(checked(t, "geo", 31, cpp("1.0"))), release.AddOptions{Name: "geo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gone1", "gonep"} {
		if _, err := m.env.ten.SetTenantState(ctx, admin, name, store.TenantSuspended, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.env.ten.Delete(ctx, admin, name, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if r := m.call(t, "DELETE", "/api/v1/catalogue/builds/"+b.ID, m.toks["server admin"], ""); r.status != 204 {
		t.Fatalf("purge: %d %s", r.status, r.body)
	}
	routes := []struct{ method, path, body string }{
		{"GET", T + "/catalogue?source=%s", ""},
		{"GET", T + "/catalogue/%s/extensions/geo", ""},
		{"GET", T + "/catalogue/%s/extensions/geo/meta", ""},
		{"GET", T + "/catalogue/%s/extensions/geo/icon", ""},
		{"PUT", T + "/catalogue/%s/extensions/geo/meta", `{"summary":"x"}`},
		{"GET", T + "/extensions/geo/attachments?source=%s", ""},
		{"GET", T + "/channels/prod/follows/%s", ""},
		{"PUT", T + "/channels/prod/follows/%s", ""},
		{"DELETE", T + "/channels/prod/follows/%s", ""},
		{"PUT", T + "/channels/prod/sources/geo", `{"source":"%s","mode":"manual"}`},
		{"POST", T + "/channels/prod/extensions/geo/releases/place", `{"source":"%s","version":"1.0"}`},
		{"PUT", T + "/decisions", `{"kind":"skip","channel":"prod","source":"%s","name":"geo","version":"1.0"}`},
		{"GET", T + "/licenses?source=%s", ""},
		{"GET", T + "/license-keys/geo?source=%s", ""},
		{"GET", T + "/licenses/geo?source=%s", ""},
		{"GET", T + "/catalogue/take-backs?source=%s", ""},
		{"GET", T + "/stats/downloads?source=%s", ""},
		{"GET", "/api/v1/tenants/acme/channels/prod/sources?source=%s", ""},
	}
	for _, who := range []string{"tenant admin", "channel adm", "ext admin", "install"} {
		tok := m.toks[who]
		for _, gone := range []string{"gone1", "gonep"} {
			for _, rt := range routes {
				do := func(name string) resp {
					p, body := rt.path, rt.body
					if strings.Contains(p, "%s") {
						p = fmt.Sprintf(p, "tenant:"+name)
					} else {
						body = fmt.Sprintf(body, "tenant:"+name)
					}
					hdr := []string{}
					if rt.method == http.MethodPut && strings.HasSuffix(p, "/meta") {
						hdr = []string{"If-None-Match", "*"}
					}
					return m.call(t, rt.method, p, tok, body, hdr...)
				}
				a, n := do(gone), do("none1")
				ab := strings.ReplaceAll(string(a.body), gone, "none1")
				if a.status != n.status || ab != string(n.body) {
					t.Errorf("%s %s %s (%s): deleted %d %s | unknown %d %s", who, rt.method, rt.path, gone, a.status, a.body, n.status, n.body)
				}
				for k := range a.header {
					if k == "Date" {
						continue
					}
					if strings.ReplaceAll(a.header.Get(k), gone, "none1") != n.header.Get(k) {
						t.Errorf("%s %s %s: header %s: %q vs %q", who, rt.method, rt.path, k, a.header.Get(k), n.header.Get(k))
					}
				}
			}
		}
	}
}
