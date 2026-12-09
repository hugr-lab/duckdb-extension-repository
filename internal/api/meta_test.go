package api_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

func pngIcon(t *testing.T, side int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 3)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func iconBody(summary string, data []byte) string {
	return `{"summary":"` + summary + `","icon":{"content_type":"image/png","data":"` + base64.StdEncoding.EncodeToString(data) + `"}}`
}

// Spec 0036 phase 1: the metadata and icon routes. Their access rule admits any verified caller of
// the tenant, a signed request by any of its publisher keys included, and the service decides by the
// entry's source (spec 0053 phase 5a-3: a key, the tenant's own source's entries, whichever key
// published them); every refusal is a 404. A write replaces the whole metadata; the icon is served
// with kista's own headers; the catalogue answers the metadata; the bounds, the body limit, stale
// and changed writes and a full catalogue each have their answer.
func TestEntryMetaRoutes(t *testing.T) {
	m := newMgmt(t)
	m.apiH.SetMetaRate(1e6, 1e6) // the actor's rate is tested at the end
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	key := m.addKey(t, sa, "acme")
	ownKey := m.addKey(t, sa, "acme")
	q := "?version=1.0&platform=linux_amd64"
	for _, x := range []struct{ path, handle, name string }{
		{T + "/catalogue/extensions/geo_tools/builds" + q, key, "geo_tools"},
		{T + "/catalogue/extensions/own_ext/builds" + q, ownKey, "own_ext"},
	} {
		if r := m.upload(t, x.path, x.handle, built(t, "1.0", x.name+"_duckdb_cpp_init")); r.status != 201 {
			t.Fatalf("publish %s: %d %s", x.name, r.status, r.body)
		}
	}
	own, geo := T+"/catalogue/tenant:acme/extensions/own_ext", T+"/catalogue/tenant:acme/extensions/geo_tools"

	// a key, signed, an entry of the tenant's own source: no set_by in its answer
	// (spec 0050: with a link and the licence text, under the same signed-write rule)
	r := call(200, "PUT", own+"/meta", ownKey, `{"summary":"Own tools","repository":"https://github.com/acme/own","license":"MIT"}`).json(t)
	if r["summary"] != "Own tools" || r["icon"] != nil || r["set_by"] != nil || r["signed_at"] == nil ||
		r["repository"] != "https://github.com/acme/own" || r["license"] != "MIT" || r["docs"] != nil {
		t.Fatalf("a publisher's write: %v", r)
	}
	// a tenant administrator: the tenant's source, with an icon; set_by answered
	ic := pngIcon(t, 64)
	r = call(200, "PUT", own+"/meta", ta, iconBody("Own tools", ic)).json(t)
	icon, _ := r["icon"].(map[string]any)
	if icon == nil || icon["width"] != float64(64) || icon["sha256"] == "" || r["set_by"] == nil ||
		r["repository"] != nil || r["license"] != nil { // replaced: the members it left out are cleared
		t.Fatalf("an administrator's write: %v", r)
	}
	sha := icon["sha256"].(string)
	if got := call(200, "GET", own+"/meta", ta, "").json(t); got["summary"] != "Own tools" || got["icon"] == nil {
		t.Fatalf("read back: %v", got)
	}
	// spec 0050: the answer carries the bounds a write is checked against (the metadata block's
	// settings), to a publisher too, so that no client holds them
	for _, tok := range []string{ta, ownKey} {
		lim, _ := call(200, "GET", own+"/meta", tok, "").json(t)["limits"].(map[string]any)
		for k, want := range map[string]float64{"summary_max": 160, "license_max": 100, "url_max": 400, "icon_max_size": 256 << 10,
			"icon_min_side": 64, "icon_max_side": 512} {
			if lim[k] != want {
				t.Fatalf("limits: %s is %v, want %v (%v)", k, lim[k], want, lim)
			}
		}
		if len(lim) != 6 {
			t.Fatalf("limits: %v", lim)
		}
	}
	// spec 0050: the links and the licence text, written through the same route under replace
	// semantics: a request carries the whole metadata, so a member left out is cleared
	keep := `"summary":"Own tools","icon":{"sha256":"` + sha + `"}`
	r = call(200, "PUT", own+"/meta", ta, `{`+keep+`,"docs":" https://docs.example/own ","homepage":"https://own.example",`+
		`"repository":"https://github.com/acme/own","license":" Apache-2.0 "}`).json(t)
	if r["docs"] != "https://docs.example/own" || r["homepage"] != "https://own.example" || r["repository"] != "https://github.com/acme/own" ||
		r["license"] != "Apache-2.0" || r["summary"] != "Own tools" || r["icon"] == nil {
		t.Fatalf("the links and the licence: %v", r)
	}
	for _, path := range []string{T + "/catalogue?name=own_ext", own} { // the catalogue's reads answer them
		got := call(200, "GET", path, ta, "").json(t)
		if es, ok := got["entries"].([]any); ok {
			got = es[0].(map[string]any)
		}
		if got["docs"] != "https://docs.example/own" || got["homepage"] != "https://own.example" ||
			got["repository"] != "https://github.com/acme/own" || got["license"] != "Apache-2.0" || got["summary"] != "Own tools" {
			t.Fatalf("%s: %v", path, got)
		}
	}
	// what a write leaves out is cleared, null too
	r = call(200, "PUT", own+"/meta", ta, `{`+keep+`,"docs":"https://docs.example/own","homepage":null}`).json(t)
	if r["docs"] != "https://docs.example/own" || r["homepage"] != nil || r["repository"] != nil || r["license"] != nil || r["icon"] == nil {
		t.Fatalf("replaced: %v", r)
	}
	if _, has := r["license"]; !has {
		t.Fatalf("a member with no value is answered null: %v", r)
	}
	if got := call(200, "GET", own, ta, "").json(t); got["docs"] != "https://docs.example/own" || got["homepage"] != nil || got["license"] != nil {
		t.Fatalf("the entry after the replace: %v", got)
	}
	call(200, "PUT", own+"/meta", ta, `{`+keep+`}`)
	// the icon: kista's type and headers, the bytes as sent
	ir := call(200, "GET", own+"/icon", ta, "")
	for h, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox", "Cross-Origin-Resource-Policy": "same-origin",
		"Content-Disposition": `inline; filename="icon.png"`, "Cache-Control": "private, no-store"} {
		if got := ir.header.Get(h); got != want {
			t.Errorf("%s: %q", h, got)
		}
	}
	if !bytes.Equal(ir.body, ic) {
		t.Fatal("the icon's bytes")
	}
	// the summary alone, the icon kept by its hash; a hash that changed is a conflict
	call(200, "PUT", own+"/meta", ta, `{"summary":"Own","icon":{"sha256":"`+sha+`"}}`)
	if r := call(409, "PUT", own+"/meta", ta, `{"summary":"Own","icon":{"sha256":"`+strings.Repeat("0", 64)+`"}}`); !strings.Contains(string(r.body), "problem:conflict") {
		t.Fatalf("a changed icon: %s", r.body)
	}

	// another key's entry: the tenant's administrators and a server administrator write it, as any of
	// the tenant's keys does
	call(200, "PUT", geo+"/meta", ta, `{"summary":"Restyled"}`)
	if r := call(200, "PUT", geo+"/meta", sa, iconBody("Geometry", ic)).json(t); r["distributor"] != nil || r["set_by"] == nil {
		t.Fatalf("a server administrator's write: %v", r)
	}
	// a token's write moved the mark to the server's clock: a request signed before it is stale, one
	// signed after it is not
	m.signers[key].at = time.Now().Add(-time.Second)
	if r := m.call(t, "PUT", geo+"/meta", key, `{"summary":"Geometry tools"}`); r.status != 409 || !strings.Contains(string(r.body), "problem:stale") {
		t.Fatalf("a request signed before the token's write: %d %s", r.status, r.body)
	}
	m.signers[key].at = time.Now().Add(2 * time.Second)
	call(404, "PUT", T+"/catalogue/tenant-id:"+m.tenantID(t)+"/extensions/geo_tools/meta", key, `{"summary":"x"}`) // spec 0053: no id form
	call(200, "PUT", geo+"/meta", key, `{"summary":"Geometry tools"}`)
	// the tenant's entry named by another source's label: refused, even where that label's source
	// has no entry of the name
	m.repoUpstream(t, "repo")
	for _, label := range []string{"upstream:repo", "tenant:other", "tenant", "publisher:own-ci"} {
		call(404, "PUT", T+"/catalogue/"+label+"/extensions/geo_tools/meta", key, `{"summary":"x"}`)
	}
	if r := call(200, "GET", geo+"/meta", key, "").json(t); r["summary"] != "Geometry tools" || r["icon"] != nil || r["set_by"] != nil {
		t.Fatalf("a signed read, the icon cleared by the write that named none: %v", r)
	}
	call(404, "GET", geo+"/icon", key, "")
	// another body in the same second is stale: each signed write signs later
	if r := m.call(t, "PUT", geo+"/meta", key, iconBody("Geometry tools", ic)); r.status != 409 || !strings.Contains(string(r.body), "problem:stale") {
		t.Fatalf("another body of the same second: %d %s", r.status, r.body)
	}
	m.signers[key].at = m.signers[key].at.Add(time.Second)
	call(200, "PUT", geo+"/meta", key, iconBody("Geometry tools", ic))
	if r := call(200, "GET", geo+"/icon", key, ""); !bytes.Equal(r.body, ic) {
		t.Fatal("a signed icon read")
	}
	// refusals: unknown entries and sources, callers without rights, anonymous
	call(404, "GET", T+"/catalogue/tenant:acme/extensions/nope/meta", ta, "")
	call(404, "GET", T+"/catalogue/upstream:nope/extensions/own_ext/meta", ta, "")
	call(404, "GET", own+"/meta", m.toks["no grants"], "")
	call(404, "GET", own+"/meta", m.toks["server user"], "")
	call(401, "GET", own+"/meta", "", "")
	call(401, "GET", "/api/v1/tenants/other/catalogue/tenant:other/extensions/own_ext/meta", ta, "") // not a token of that tenant

	// the bounds
	for name, body := range map[string]string{
		"a line break":     `{"summary":"two\nlines"}`,
		"161 characters":   `{"summary":"` + strings.Repeat("x", 161) + `"}`,
		"a filler":         `{"summary":"a` + "\xe3\x85\xa4" + `b"}`, // U+3164
		"not base64":       `{"icon":{"content_type":"image/png","data":"%%%"}}`,
		"a JPEG type":      `{"icon":{"content_type":"image/jpeg","data":"` + base64.StdEncoding.EncodeToString(ic) + `"}}`,
		"too small":        iconBody("x", pngIcon(t, 32)),
		"new and kept":     `{"icon":{"content_type":"image/png","data":"AA==","sha256":"` + sha + `"}}`,
		"an unknown field": `{"summary":"x","readme":"# Geo"}`,
		// spec 0050: the links and the licence text
		"http":               `{"docs":"http://docs.example/geo"}`,
		"credentials":        `{"homepage":"https://user:secret@example.com/"}`,
		"a relative link":    `{"repository":"/acme/geo"}`,
		"a link a number":    `{"docs":7}`,
		"a long link":        `{"docs":"https://docs.example/` + strings.Repeat("p", 400) + `"}`,
		"a long licence":     `{"license":"` + strings.Repeat("x", 101) + `"}`,
		"a licence of lines": `{"license":"MIT\nApache-2.0"}`,
		"SVG":                `{"icon":{"content_type":"image/png","data":"` + base64.StdEncoding.EncodeToString([]byte("<svg/>")) + `"}}`,
		"no content type":    `{"icon":{"data":"AA=="}}`,
	} {
		if r := m.call(t, "PUT", own+"/meta", ta, body); r.status != 400 || !strings.Contains(string(r.body), "problem:invalid") {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// the body's limit follows the icon's (metadata.icon_max_size): 256 KiB in base64, and the text
	big := `{"summary":"` + strings.Repeat("x", 420<<10) + `"}`
	if r := m.call(t, "PUT", own+"/meta", ta, big); r.status != 413 || !strings.Contains(string(r.body), "the body is at most 405 KiB") {
		t.Fatalf("over the body limit: %d %s", r.status, r.body)
	}
	// another route keeps 64 KiB
	if r := m.call(t, "POST", T+"/publisher-keys", ta, `{"public_key":"`+strings.Repeat("x", 70<<10)+`"}`); r.status != 413 ||
		!strings.Contains(string(r.body), "the body is at most 64 KiB") {
		t.Fatalf("another route's limit: %d %s", r.status, r.body)
	}

	// stale: a request signed before the entry's last signed write
	m.signers[key].at = time.Now().Add(-2 * time.Minute)
	if r := m.call(t, "PUT", geo+"/meta", key, `{"summary":"older"}`); r.status != 409 || !strings.Contains(string(r.body), "problem:stale") {
		t.Fatalf("a stale request: %d %s", r.status, r.body)
	}
	m.signers[key].at = time.Now().Add(10 * time.Second) // past every signed write above

	// a full catalogue: a key is bounded
	m.apiRel.MaxBytes = 1
	if r := m.call(t, "PUT", geo+"/meta", key, iconBody("Geometry tools", pngIcon(t, 96))); r.status != 429 ||
		!strings.Contains(string(r.body), "problem:catalogue-full") || r.header.Get("Retry-After") != "" {
		t.Fatalf("beyond the cap: %d %s", r.status, r.body)
	}
	call(200, "PUT", own+"/meta", ta, iconBody("Own", pngIcon(t, 96))) // an administrator is not bounded
	m.apiRel.MaxBytes = 0

	// the catalogue's reads answer the metadata, and name no distributor
	cat := call(200, "GET", T+"/catalogue", ta, "")
	var geoEntry, ownEntry map[string]any
	for _, e := range cat.json(t)["entries"].([]any) {
		switch x := e.(map[string]any); x["name"] {
		case "geo_tools":
			geoEntry = x
		case "own_ext":
			ownEntry = x
		}
	}
	if geoEntry["distributor"] != nil || geoEntry["summary"] != "Geometry tools" || geoEntry["icon"] == nil {
		t.Fatalf("a key's entry: %v", geoEntry)
	}
	if ownEntry["distributor"] != nil || ownEntry["summary"] != "Own" {
		t.Fatalf("the tenant's entry: %v", ownEntry)
	}
	if e := call(200, "GET", geo, ta, "").json(t); e["distributor"] != nil || e["summary"] != "Geometry tools" || e["icon"] == nil {
		t.Fatalf("the entry's read: %v", e)
	}
	call(401, "GET", geo, key, "") // spec 0053: no signed catalogue read

	// the events: the kind is listed; a signed write names its key, by its id and fingerprint
	if r := call(200, "GET", "/api/v1/event-kinds", "", ""); !strings.Contains(string(r.body), "catalogue.meta") {
		t.Fatal("event-kinds without catalogue.meta")
	}
	evs := call(200, "GET", T+"/events?kind=catalogue.meta", ta, "")
	if !strings.Contains(string(evs.body), `"key":"`+m.signers[key].id+`"`) ||
		!strings.Contains(string(evs.body), `"fingerprint":"`+m.signers[key].fp+`"`) {
		t.Fatalf("the events: %s", evs.body)
	}

	// the actor's rate: a burst of one, then 429 with Retry-After; a write refused before its body is
	// read takes none
	m.apiH.SetMetaRate(0.001, 1)
	call(404, "PUT", T+"/catalogue/tenant:acme/extensions/nope/meta", ta, `{"summary":"x"}`)
	call(200, "PUT", own+"/meta", ta, `{"summary":"Own"}`)
	if r := m.call(t, "PUT", own+"/meta", ta, `{"summary":"Own"}`); r.status != 429 || r.header.Get("Retry-After") == "" ||
		!strings.Contains(string(r.body), "problem:rate-limited") {
		t.Fatalf("over the actor's rate: %d %s", r.status, r.body)
	}
	// a captured request replayed (stale) spends none of its key's rate
	m.signers[key].at = time.Now().Add(-4 * time.Minute)
	for range 3 {
		call(409, "PUT", geo+"/meta", key, `{"summary":"replayed"}`)
	}
	m.signers[key].at = time.Now().Add(4 * time.Minute)
	call(200, "PUT", geo+"/meta", key, `{"summary":"Geometry tools"}`)
	m.signers[key].at = time.Now().Add(4*time.Minute + time.Second)
	call(429, "PUT", geo+"/meta", key, `{"summary":"Geometry tools, again"}`)
	// every key acts as publisher:acme, each with a rate of its own (spec 0053 phase 5a-3)
	m.signers[ownKey].at = time.Now().Add(4 * time.Minute)
	call(200, "PUT", own+"/meta", ownKey, `{"summary":"Own tools"}`)
	m.apiH.SetMetaRate(1e6, 1e6)

	// a row whose object is missing: the icon is not found (and logged), never served
	tn, err := m.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		return tx.PutEntryMeta(ctx, store.EntryMeta{TenantID: tn.ID, PackageType: "duckdb_extension", Source: store.TenantSource(tn.ID),
			Name: "own_ext", IconSHA256: strings.Repeat("e", 64), IconWidth: 64, IconHeight: 64, IconBytes: 10, SetBy: "os:1:t",
			SetAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	call(404, "GET", own+"/icon", ta, "")

	// a stale request is a refused event (written by the asynchronous writer, flushed by its close)
	m.events.Close(ctx)
	if evs := call(200, "GET", T+"/events?kind=catalogue.meta&outcome=refused", ta, ""); !strings.Contains(string(evs.body), `"reason":"stale"`) ||
		!strings.Contains(string(evs.body), `"key":"`+m.signers[key].id+`"`) || !strings.Contains(string(evs.body), `"fingerprint":"`+m.signers[key].fp+`"`) {
		t.Fatalf("the stale write's event: %s", evs.body)
	}
	// a key's refused request names the key (spec 0053 phase 5a-3: the writer coalesces per key)
	keyed := false
	for _, e := range call(200, "GET", T+"/events?kind=authz.refused", ta, "").json(t)["events"].([]any) {
		if e := e.(map[string]any); e["actor"] == "publisher:acme" && e["data"].(map[string]any)["key"] == m.signers[key].id {
			keyed = true
		}
	}
	if !keyed {
		t.Fatal("no refusal of the key names it")
	}
}
