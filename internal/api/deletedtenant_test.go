package api_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5c-1 (the reviews' blocker): a deleted tenant's builds. A server administrator
// reads its entry, metadata and documents in the server's view of any tenant (the tenant's routes
// with the server token: store.ResolveAnySource) and purges its builds at DELETE
// /api/v1/catalogue/builds/{id}; a tenant's principals read them while the sources list names the
// deleted tenant (a build of it, not purged: store.ResolveListedSource), by the label the list and the
// catalogue give it, tenant:<name>, and not once nothing of it is listed. The follow, rule, placement
// and decision routes keep "is no source".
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
	call(201, "POST", "/api/v1/catalogue/tenant:gone/extensions/geo/attachments?body_hash="+b.BodyHash+"&kind=report", sa, reportDoc(1, b.BodyHash),
		"Content-Type", attachment.Report, "Kista-Title", "Report")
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
		if d := docs(tok); len(d) != 1 || d[0].(map[string]any)["source"] != "tenant:gone" {
			t.Fatalf("%s: its documents: %v", who, d)
		}
	}
	// what places a release of it: still no source, the tenant being deleted
	if r := call(400, "PUT", T+"/channels/prod/follows/tenant:gone", ta, ""); !strings.Contains(string(r.body), "is no source") {
		t.Fatalf("a follow of a deleted tenant: %s", r.body)
	}
	call(400, "PUT", T+"/channels/prod/sources/geo", ta, `{"source":"tenant:gone","mode":"manual"}`)
	call(400, "POST", T+"/channels/prod/extensions/geo/releases/place", sa, `{"source":"tenant:gone","version":"1.0"}`)
	// purged by a server administrator: acme's principals no longer reach it; the server still
	// resolves it (its documents stay, about the purged build's tombstone)
	call(404, "DELETE", "/api/v1/catalogue/builds/"+b.ID, ta, "")
	call(204, "DELETE", "/api/v1/catalogue/builds/"+b.ID, sa, "")
	if listed(ta) || listed(sa) {
		t.Fatal("a deleted tenant listed with its builds purged")
	}
	call(404, "GET", entry, ta, "")
	call(404, "GET", entry+"/meta", ta, "")
	call(400, "GET", T+"/extensions/geo/attachments?source=tenant:gone", ta, "")
	if es := call(200, "GET", T+"/catalogue?source=tenant:gone", ta, "").json(t)["entries"].([]any); len(es) != 0 {
		t.Fatalf("acme's catalogue by the name: %v", es)
	}
	call(404, "GET", entry, sa, "") // no build of it
	docs(sa)
}

// Spec 0053 phase 5c-1: an event's source is labelled from the source resolved, by the form that
// reaches it, whichever form the caller typed: a placement by hand (release.place) and a decision
// (decision.set, and its answer) naming a live upstream by its id are told as upstream:<name>.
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
}
