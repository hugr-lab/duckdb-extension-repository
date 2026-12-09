package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0023, spec 0053 phase 5a-3: a tenant administrator registers the tenant's public SSH keys
// (publisher keys, no publisher's); a request one of them signs publishes as the tenant, any name,
// into its own source (tenant:<name>), and reaches only the publication's routes: the catalogue's
// publication, an entry's metadata and icon, a document's upload and whoami. It reads no release and
// places nothing; a publisher: principal is no grant's.
func TestSignedPublishing(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"

	// no publishers: their routes are gone, and a publisher: principal is refused
	if r := m.call(t, "POST", T+"/publishers", ta, `{"name":"acl-ci"}`); r.status != 404 {
		t.Errorf("a publisher: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", T+"/grants", ta, `{"principal":"publisher:acl-ci","verbs":["publish"],"extension":"newext"}`); r.status != 400 {
		t.Errorf("a publisher grant: %d %s", r.status, r.body)
	}
	// keys: an OpenSSH line of an Ed25519 or ECDSA P-256 key, unique in the tenant, expiring within a year
	k := newSigner(t)
	for name, body := range map[string]string{
		"not a key":   `{"public_key":"hello"}`,
		"rsa":         `{"public_key":"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC7 x"}`,
		"past":        `{"public_key":"` + k.authKey + `","expires_at":"2001-01-01T00:00:00Z"}`,
		"over a year": `{"public_key":"` + k.authKey + `","expires_at":"` + time.Now().Add(400*24*time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"not a time":  `{"public_key":"` + k.authKey + `","expires_at":"soon"}`,
	} {
		if r := m.call(t, "POST", T+"/publisher-keys", ta, body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	r := m.call(t, "POST", T+"/publisher-keys", ta, `{"public_key":"`+k.authKey+`"}`)
	if r.status != 201 || r.json(t)["fingerprint"] != k.fp || r.json(t)["title"] != "ci" || r.json(t)["type"] != "ssh-ed25519" ||
		!strings.HasPrefix(r.header.Get("Location"), T+"/publisher-keys/") {
		t.Fatalf("add key: %d %s", r.status, r.body)
	}
	k.id = r.json(t)["id"].(string)
	ci := m.hold(k)
	if r := m.call(t, "POST", T+"/publisher-keys", ta, `{"public_key":"`+k.authKey+`"}`); r.status != 409 {
		t.Errorf("the same key again: %d %s", r.status, r.body)
	}
	if g := m.call(t, "GET", T+"/publisher-keys/"+k.id, ta, ""); g.status != 200 || g.json(t)["public_key"] == nil {
		t.Errorf("get key: %d %s", g.status, g.body)
	}
	if g := m.call(t, "GET", T+"/publisher-keys", ta, "").json(t); len(g["keys"].([]any)) != 1 {
		t.Errorf("the tenant's keys: %v", g)
	}
	// the key's event targets the tenant, naming the key
	evs := m.call(t, "GET", T+"/events?kind=publisher.key.add", ta, "").json(t)["events"].([]any)
	if ev := evs[0].(map[string]any); len(evs) != 1 || ev["subject"] != "tenant:acme" || ev["data"].(map[string]any)["key"] != k.id ||
		ev["data"].(map[string]any)["fingerprint"] != k.fp {
		t.Errorf("the key's event: %v", evs)
	}
	// an issuer record cannot take GitHub Actions' URL
	if r := m.call(t, "POST", T+"/issuers", ta, `{"name":"gh","url":"`+auth.GitHubActionsIssuer+`","required_claims":{"repository_owner_id":"10"}}`); r.status != 400 ||
		!strings.Contains(string(r.body), "CI token issuer") {
		t.Errorf("an issuer record at GitHub's URL: %d %s", r.status, r.body)
	}

	C := T + "/catalogue/extensions/newext/builds?version=1.0&platform=linux_amd64"
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	r = m.upload(t, C, ci, file)
	if r.status != 201 || r.json(t)["source"] != "tenant:acme" || r.json(t)["publisher_id"] != nil {
		t.Fatalf("publish by a signed request: %d %s", r.status, r.body)
	}
	// the same request again (a replay, or a retry) is the existing build
	if r := m.upload(t, C, ci, file); r.status != 200 {
		t.Errorf("the same publication again: %d %s", r.status, r.body)
	}
	// any name of the tenant: a key holds no grant, and needs none
	if r := m.upload(t, T+"/catalogue/extensions/otherext/builds?version=1.1&platform=linux_amd64", ci,
		built(t, "1.1", "otherext_duckdb_cpp_init")); r.status != 201 {
		t.Errorf("publishing another name: %d %s", r.status, r.body)
	}
	// every key is one actor, the tenant's publisher; the arrival names the key's id
	byKey := 0
	for _, e := range m.call(t, "GET", T+"/events?kind=catalogue.arrival", ta, "").json(t)["events"].([]any) {
		if d := e.(map[string]any)["data"].(map[string]any); e.(map[string]any)["actor"] == "publisher:acme" && d["key"] == k.id && d["fingerprint"] == k.fp {
			byKey++
		}
	}
	if byKey != 2 {
		t.Errorf("the arrivals by the key: %d", byKey)
	}
	// placed in staging by an administrator: the release says its publication's key (to an administrator)
	body := `{"source":"tenant:acme","version":"1.0"}`
	r = m.call(t, "POST", T+"/channels/staging/extensions/newext/releases/place", m.toks["server admin"], body)
	if r.status != 201 {
		t.Fatalf("placed in staging: %d %s", r.status, r.body)
	}
	sr := r.json(t)["releases"].([]any)[0].(map[string]any)
	adm := m.call(t, "GET", T+"/channels/staging/extensions/newext/releases/"+sr["id"].(string), ta, "").json(t)
	if prov, _ := adm["provenance"].(map[string]any); prov["provider"] != "key" || len(prov["credentials"].([]any)) != 1 ||
		prov["credentials"].([]any)[0] != "key:"+k.fp || prov["actor"] != "publisher:acme" {
		t.Errorf("the publication's provenance: %v", adm)
	}
	// whoami: the tenant, the source it publishes into, the key
	w := m.call(t, "GET", T+"/whoami", ci, "").json(t)
	if key, _ := w["key"].(map[string]any); w["tenant"] != "acme" || w["source"] != "tenant:acme" || key["id"] != k.id ||
		key["fingerprint"] != k.fp || len(w) != 3 {
		t.Errorf("whoami: %v", w)
	}
	// the entry's metadata and icon, and a document, are its routes (the service decides by the source)
	E := T + "/catalogue/tenant:acme/extensions/newext"
	if r := m.call(t, "PUT", E+"/meta", ci, `{"summary":"New"}`); r.status != 200 {
		t.Errorf("the metadata's write: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", E+"/meta", ci, ""); r.status != 200 || r.json(t)["summary"] != "New" {
		t.Errorf("the metadata's read: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", E+"/icon", ci, ""); r.status != 404 || strings.Contains(string(r.body), "unauthorized") {
		t.Errorf("the icon (none): %d %s", r.status, r.body)
	}
	// nothing else: no release read, no placement, no management, no route without a tenant; the
	// index is the public view
	S := T + "/channels/prod/extensions/newext/releases"
	for _, c := range [][2]string{{"GET", S}, {"GET", S + "/" + sr["id"].(string)}, {"POST", S + "/place"}, {"GET", T + "/grants"},
		{"GET", T + "/publisher-keys"}, {"GET", T + "/catalogue"}, {"GET", "/api/v1/tenants"}} {
		b := ""
		if c[0] == "POST" {
			b = body
		}
		if r := m.call(t, c[0], c[1], ci, b); r.status != 401 {
			t.Errorf("%s %s: %d %s", c[0], c[1], r.status, r.body)
		}
	}
	m.events.Close(ctx) // auth.failure is the asynchronous writer's
	tn, err := m.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if evs, err := m.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "auth.failure"}); err != nil || len(evs) == 0 ||
		!strings.Contains(evs[0].Data, `"reason":"publisher_route"`) {
		t.Errorf("the refusals' reason: %+v %v", evs, err)
	}
	if r := m.call(t, "GET", T+"/channels/prod/extensions", ci, ""); r.status != 200 || r.header.Get("Cache-Control") != "public, no-cache" {
		t.Errorf("the index: %d %v", r.status, r.header)
	}
	if r := m.call(t, "DELETE", T+"/channels/prod/extensions/newext/releases/x", ci, "", "If-Match", "*"); r.status != 401 {
		t.Errorf("purge: %d", r.status)
	}
	// another tenant does not know the key
	if r := m.call(t, "GET", "/api/v1/tenants/other/whoami", ci, ""); r.status != 401 {
		t.Errorf("another tenant: %d", r.status)
	}
	// rotation: a second key works beside the first; removing the first stops it at once
	ci2 := m.addKey(t, ta, "acme")
	if r := m.call(t, "GET", T+"/whoami", ci2, ""); r.status != 200 {
		t.Errorf("the second key: %d", r.status)
	}
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+k.id, ta, ""); r.status != 204 {
		t.Fatalf("remove key: %d", r.status)
	}
	if r := m.call(t, "GET", T+"/whoami", ci, ""); r.status != 401 || !strings.Contains(string(r.body), k.fp) {
		t.Errorf("a removed key: %d %s", r.status, r.body)
	}
	evs = m.call(t, "GET", T+"/events?kind=publisher.key.remove", ta, "").json(t)["events"].([]any)
	if ev := evs[0].(map[string]any); len(evs) != 1 || ev["subject"] != "tenant:acme" || ev["data"].(map[string]any)["key"] != k.id ||
		ev["data"].(map[string]any)["take_back_since"] != nil {
		t.Errorf("the removal's event: %v", evs)
	}
	// another tenant's key id is not found under this one
	if r := m.call(t, "DELETE", "/api/v1/tenants/other/publisher-keys/"+m.signers[ci2].id, m.toks["other admin"], ""); r.status != 404 {
		t.Errorf("a key under another tenant: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/whoami", ci2, ""); r.status != 200 {
		t.Errorf("the second key after the first's removal: %d", r.status)
	}
}

// Spec 0023: what a signed request must be. A malformed one, or one that names another request, is
// 400; a key or a signature that is not accepted, or a stale signed-at, is 401, naming the key and
// kista's clock; a body that is not the signed one is 400, with nothing written.
func TestSignedRefusals(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	ci := m.addKey(t, ta, "acme")
	k := m.signers[ci]
	S := T + "/whoami" // a key's GET route (spec 0053 phase 5a-3: it reads no release)
	C := T + "/catalogue/extensions/newext/builds"
	pub := C + "?version=1.0&platform=linux_amd64"
	file := built(t, "1.0", "newext_duckdb_cpp_init")

	// headers signed for one request, sent with another
	signedFor := func(method, path string, body []byte) []string {
		st := auth.NewStatement(method, path, body, time.Now())
		sig, err := auth.SignStatement(k.s, st)
		if err != nil {
			t.Fatal(err)
		}
		return []string{auth.StatementHeader, base64.StdEncoding.EncodeToString(st), auth.SignatureHeader, base64.StdEncoding.EncodeToString(sig)}
	}
	send := func(method, path string, body io.Reader, length int64, hdr ...string) resp {
		req := httptest.NewRequest(method, path, body)
		req.ContentLength = length
		req.Header.Set("Content-Type", "application/octet-stream")
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Add(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, serve.WithHTTPS(req))
		return resp{rec.Code, rec.Header(), rec.Body.Bytes()}
	}
	none := func() io.Reader { return bytes.NewReader(nil) }
	pubHdr := signedFor("POST", pub, file)
	getHdr := signedFor("GET", S, nil)
	other := append(append([]byte{}, file...), 0) // one byte more: another hash
	for name, tc := range map[string]struct {
		method, path string
		body         []byte
		hdr          []string
		want         int
		detail       string
	}{
		// each would be accepted were the check missing: the request itself is a valid one
		"another path":       {"GET", S, nil, signedFor("GET", S+"?again", nil), 400, "path"},
		"another method":     {"GET", S, nil, signedFor("POST", S, nil), 400, "method"},
		"HEAD for GET":       {"HEAD", S, nil, getHdr, 400, "method"},
		"another order":      {"POST", C + "?platform=linux_amd64&version=1.0", file, pubHdr, 400, "path"},
		"another body":       {"POST", pub, other, pubHdr, 400, "not the signed one"},
		"no body":            {"POST", pub, nil, pubHdr, 400, "not the signed one"},
		"no signature":       {"GET", S, nil, getHdr[:2], 400, "once each"},
		"twice":              {"GET", S, nil, append(append([]string{}, getHdr...), getHdr[:2]...), 400, "once each"},
		"with Authorization": {"GET", S, nil, append(append([]string{}, getHdr...), "Authorization", "Bearer "+ta), 400, "no Authorization"},
		"not base64":         {"GET", S, nil, []string{auth.StatementHeader, "!!", auth.SignatureHeader, getHdr[3]}, 400, "base64"},
		"bad signature":      {"GET", S, nil, []string{getHdr[0], getHdr[1], getHdr[2], pubHdr[3]}, 401, "kista's clock"},
	} {
		r := send(tc.method, tc.path, bytes.NewReader(tc.body), int64(len(tc.body)), tc.hdr...)
		if r.status != tc.want || tc.method != "HEAD" && !strings.Contains(string(r.body), tc.detail) {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
		if tc.want == 401 && !strings.Contains(string(r.body), k.fp) {
			t.Errorf("%s: the 401 does not name the key: %s", name, r.body)
		}
	}
	// HEAD signed as HEAD is a GET's answer
	if r := send("HEAD", S, none(), 0, signedFor("HEAD", S, nil)...); r.status != 200 {
		t.Errorf("HEAD: %d %s", r.status, r.body)
	}
	// a GET whose statement names a body
	if r := send("GET", S, none(), 0, signedFor("GET", S, []byte("x"))...); r.status != 400 {
		t.Errorf("a GET with a body's hash: %d", r.status)
	}
	// nothing was written by the bodies that were not the signed ones
	if got := m.call(t, "GET", T+"/catalogue?name=newext", ta, "").json(t)["entries"].([]any); len(got) != 0 {
		t.Fatalf("a build from a body that is not the signed one: %v", got)
	}
	// Expect: 100-continue: a refused request is answered before its body is read
	read := &watchReader{}
	if r := send("POST", pub, read, int64(len(file)), "Expect", "100-continue", pubHdr[0], pubHdr[1], pubHdr[2], getHdr[3]); r.status != 401 || read.n > 0 {
		t.Errorf("100-continue: %d, %d bytes read", r.status, read.n)
	}
	// signed-at more than five minutes away, either way
	for _, d := range []time.Duration{-6 * time.Minute, 6 * time.Minute} {
		k.at = time.Now().Add(d)
		if r := m.call(t, "GET", S, ci, ""); r.status != 401 {
			t.Errorf("signed-at %v away: %d", d, r.status)
		}
	}
	k.at = time.Now().Add(-4 * time.Minute)
	if r := m.call(t, "GET", S, ci, ""); r.status != 200 {
		t.Errorf("signed-at four minutes ago: %d %s", r.status, r.body)
	}
	k.at = time.Time{}
	// an unknown key, and an expired one (written directly: the service refuses a past expiry)
	unknown := m.hold(newSigner(t))
	if r := m.call(t, "GET", S, unknown, ""); r.status != 401 {
		t.Errorf("an unknown key: %d", r.status)
	}
	exp := newSigner(t)
	tn, err := m.st.GetTenant(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.InTx(context.Background(), "", func(tx *store.Tx) error {
		return tx.InsertPublisherKey(context.Background(), &store.PublisherKey{TenantID: tn.ID, Type: "ssh-ed25519",
			PublicKey: strings.TrimSuffix(exp.authKey, " ci"), Fingerprint: exp.fp, ExpiresAt: time.Now().Add(-time.Minute), CreatedBy: "test"})
	}); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "GET", S, m.hold(exp), ""); r.status != 401 {
		t.Errorf("an expired key: %d", r.status)
	}
	// a retired API key is an invalid token on the API, and no token on the DuckDB routes
	if r := m.call(t, "GET", S, "kista_0a1b2c3d_aaaa", ""); r.status != 401 {
		t.Errorf("a retired API key on the API: %d", r.status)
	}
	const aclPath = "/acme/prod/acl/1.0/v2.0.0/linux_amd64/acl.duckdb_extension.gz"
	if r, a := m.call(t, "GET", aclPath, "kista_0a1b2c3d_aaaa", ""), m.call(t, "GET", aclPath, "", ""); r.status != a.status {
		t.Errorf("a retired API key on a DuckDB route: %d, anonymous: %d", r.status, a.status)
	}
	// the removed routes (spec 0053 phase 5a-3: a publisher's too)
	for _, path := range []string{T + "/publishers/ext-ci/github", T + "/publishers/ext-ci/github/x", T + "/publishers", T + "/publishers/ext-ci",
		T + "/publishers/ext-ci/keys"} {
		if r := m.call(t, "GET", path, ta, ""); r.status != 404 {
			t.Errorf("%s: %d", path, r.status)
		}
	}
}

// watchReader counts what is read of a body.
type watchReader struct{ n int }

func (w *watchReader) Read(p []byte) (int, error) {
	w.n += len(p)
	return 0, io.EOF
}

// Spec 0023: the same headers sent again (a replay within the five minutes) change nothing; an
// attachment's body is checked as a publication's. Spec 0053 phase 5a-3: a key places nothing (what
// a promotion did is a promote holder's placement, never a key's).
func TestSignedReplayPromotionAttachment(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	k := m.signers[m.addKey(t, ta, "acme")]
	S := T + "/channels/staging/extensions/newext/releases"
	C := T + "/catalogue/extensions/newext/builds"
	signedReq := func(method, path, ctype string, body []byte, hdr []string) resp {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		req.Header.Set("Kista-Title", "SBOM") // an attachment's; other routes ignore it
		if hdr == nil {
			st := auth.NewStatement(method, path, body, time.Now())
			sig, err := auth.SignStatement(k.s, st)
			if err != nil {
				t.Fatal(err)
			}
			hdr = []string{auth.StatementHeader, base64.StdEncoding.EncodeToString(st), auth.SignatureHeader, base64.StdEncoding.EncodeToString(sig)}
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, serve.WithHTTPS(req))
		return resp{rec.Code, rec.Header(), rec.Body.Bytes()}
	}
	headersOf := func(method, path string, body []byte) []string {
		st := auth.NewStatement(method, path, body, time.Now())
		sig, _ := auth.SignStatement(k.s, st)
		return []string{auth.StatementHeader, base64.StdEncoding.EncodeToString(st), auth.SignatureHeader, base64.StdEncoding.EncodeToString(sig)}
	}
	entry := func() string {
		return string(m.call(t, "GET", T+"/catalogue/tenant:acme/extensions/newext", ta, "").body)
	}
	// the same headers twice: 201, then the existing build, changing nothing
	f10 := built(t, "1.0", "newext_duckdb_cpp_init")
	h10 := headersOf("POST", C+"?version=1.0&platform=linux_amd64", f10)
	if r := signedReq("POST", C+"?version=1.0&platform=linux_amd64", "application/octet-stream", f10, h10); r.status != 201 {
		t.Fatalf("publish 1.0: %d %s", r.status, r.body)
	}
	if r := signedReq("POST", C+"?version=1.1&platform=linux_amd64", "application/octet-stream", built(t, "1.1", "newext_duckdb_cpp_init"), nil); r.status != 201 {
		t.Fatalf("publish 1.1: %d %s", r.status, r.body)
	}
	before := entry()
	if r := signedReq("POST", C+"?version=1.0&platform=linux_amd64", "application/octet-stream", f10, h10); r.status != 200 {
		t.Fatalf("the same headers again: %d %s", r.status, r.body)
	}
	if after := entry(); after != before {
		t.Fatalf("a replay changed the catalogue: %s, then %s", before, after)
	}
	// staging, prod's previous channel, serves both versions
	if r := m.call(t, "PUT", T+"/channel-order", ta, `{"order":[{"channel":"staging","next":"prod"}]}`); r.status != 200 {
		t.Fatalf("the order: %d %s", r.status, r.body)
	}
	for _, v := range []string{"1.0", "1.1"} {
		if r := m.call(t, "POST", S+"/place", m.toks["server admin"], `{"source":"tenant:acme","version":"`+v+`"}`); r.status != 201 {
			t.Fatalf("%s placed in staging: %d %s", v, r.status, r.body)
		}
	}
	// a placement by a key: refused, whatever its body, nothing placed
	P := T + "/channels/prod/extensions/newext/releases/place"
	signed10 := []byte(`{"source":"tenant:acme","version":"1.0"}`)
	if r := signedReq("POST", P, "application/json", signed10, headersOf("POST", P, signed10)); r.status != 401 {
		t.Fatalf("a key's placement: %d %s", r.status, r.body)
	}
	if got := m.call(t, "GET", T+"/channels/prod/extensions/newext/releases", ta, "").json(t)["releases"].([]any); len(got) != 0 {
		t.Fatalf("placed by a key: %v", got)
	}
	// an attachment: the document is the signed body
	var body string
	for _, x := range m.call(t, "GET", S, ta, "").json(t)["releases"].([]any) {
		if r := x.(map[string]any); r["version"] == "1.0" {
			body = r["body_hash"].(string)
		}
	}
	A := T + "/extensions/newext/attachments?body_hash=" + body + "&kind=sbom"
	sbom := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}`)
	ha := headersOf("POST", A, sbom)
	if r := signedReq("POST", A, "application/vnd.cyclonedx+json", []byte(`{"bomFormat":"CycloneDX","specVersion":"1.6","components":[]}`), ha); r.status != 400 ||
		!strings.Contains(string(r.body), "not the signed one") {
		t.Fatalf("an attachment that is not the signed one: %d %s", r.status, r.body)
	}
	if r := signedReq("POST", A, "application/vnd.cyclonedx+json", sbom, ha); r.status != 201 {
		t.Fatalf("attach by a signed request: %d %s", r.status, r.body)
	}
	if got := m.call(t, "GET", T+"/extensions/newext/attachments", ta, "").json(t)["attachments"].([]any); len(got) != 1 {
		t.Fatalf("attachments: %v", got)
	}
}
