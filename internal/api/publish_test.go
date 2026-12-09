package api_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// built is an extension file whose binary exports the given entry points (an x86-64 ELF), so it
// passes spec 0008's checks for linux_amd64.
func built(t *testing.T, version string, exports ...string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0",
		ExtensionVersion: version, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF(exports...), extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	return append(b, make([]byte, extfile.SignatureSize)...)
}

// upload POSTs a file to the publication route.
func (m *mgmt) upload(t *testing.T, path, token string, file []byte, hdr ...string) resp {
	t.Helper()
	req := httptest.NewRequest("POST", path, bytes.NewReader(file))
	req.Header.Set("Content-Type", "application/octet-stream")
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Content-Length" {
			req.ContentLength, _ = strconv.ParseInt(hdr[i+1], 10, 64)
			continue
		}
		req.Header.Set(hdr[i], hdr[i+1])
	}
	m.authorize(t, req, token, file)
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, serve.WithHTTPS(req))
	return resp{rec.Code, rec.Header(), rec.Body.Bytes()}
}

// Spec 0053 phase 4d: publication is into the catalogue only; a channel's publication route is
// gone (405). Phase 5b-1: the catalogue route takes a tenant administrator's upload by hand (admin on
// the tenant, never an extension's or a channel's administrator) or a publisher key's.
func TestPublication(t *testing.T) {
	m := newMgmt(t)
	const P = "/api/v1/tenants/acme/catalogue/extensions/"
	grant := func(sub, verb, channel, ext string) {
		if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|"+sub, []string{verb}, tenants.GrantOn{Channel: channel, Package: ext}); err != nil {
			t.Fatal(err)
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	grant("pat", "admin", "", "newext") // an extension's administrator, in every channel
	grant("cora", "admin", "", "")      // a tenant administrator
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	q := "/builds?version=1.0&platform=linux_amd64"

	// the channel's publication route is gone
	if r := m.upload(t, "/api/v1/tenants/acme/channels/prod/extensions/newext/releases?version=1.0&platform=linux_amd64", tok("cora"), file); r.status != 405 {
		t.Errorf("a channel's publication route: %d %s", r.status, r.body)
	}
	// who: a tenant administrator; an extension's administrator (pat on the name, eve in a channel), a
	// channel's and an installer are not
	for caller, want := range map[string]int{"": 401, "pat": 404, "ivan": 404, "carl": 404, "eve": 404} {
		token := ""
		switch caller {
		case "pat":
			token = tok("pat")
		case "":
		default:
			token = m.toks[map[string]string{"ivan": "install", "carl": "channel adm", "eve": "ext admin"}[caller]]
		}
		if r := m.upload(t, P+"newext"+q, token, file); r.status != want {
			t.Errorf("%s: %d, want %d", caller, r.status, want)
		}
	}
	// the request's checks before anything is read
	for name, tc := range map[string]struct {
		path string
		hdr  []string
		want int
	}{
		"unknown parameter": {P + "newext" + q + "&x=1", nil, 400},
		"no version":        {P + "newext/builds?platform=linux_amd64", nil, 400},
		"bad visibility":    {P + "newext" + q + "&visibility=world", nil, 400},
		"media type":        {P + "newext" + q, []string{"Content-Type", "application/json"}, 415},
		"no length":         {P + "newext" + q, []string{"Content-Length", "-1"}, 411},
		"too large":         {P + "newext" + q, []string{"Content-Length", strconv.Itoa(2 << 30)}, 413},
		"declared version":  {P + "newext/builds?version=9.9&platform=linux_amd64", nil, 400},
		"declared platform": {P + "newext/builds?version=1.0&platform=linux_arm64", nil, 400},
	} {
		if r := m.upload(t, tc.path, tok("cora"), file, tc.hdr...); r.status != tc.want {
			t.Errorf("%s: %d, want %d: %s", name, r.status, tc.want, r.body)
		}
	}
	// a binary built as another extension
	if r := m.upload(t, P+"newext"+q, tok("cora"), built(t, "1.0", "other_duckdb_cpp_init")); r.status != 400 ||
		!strings.Contains(string(r.body), "entry point") {
		t.Errorf("another binary: %d %s", r.status, r.body)
	}

	// published: 201, private by default, a publication
	r := m.upload(t, P+"newext"+q, tok("cora"), file)
	if r.status != 201 {
		t.Fatalf("publish: %d %s", r.status, r.body)
	}
	b := r.json(t)
	if b["visibility"] != "private" || b["origin"] != "publication" || b["source"] != "tenant:acme" {
		t.Fatalf("the build: %v", b)
	}
	if again := m.upload(t, P+"newext"+q, m.toks["tenant admin"], file); again.status != 200 || again.json(t)["id"] != b["id"] {
		t.Fatalf("publish again: %d %s", again.status, again.body)
	}
	// a stale token does not publish
	stale := m.keys.sign(t, idpURL, map[string]any{"sub": "cora", "aud": publicURL + "/acme", "iat": time.Now().Add(-2 * time.Hour).Unix()})
	if r := m.upload(t, P+"newext"+q, stale, built(t, "1.1", "newext_duckdb_cpp_init")); r.status != 401 {
		t.Errorf("stale: %d", r.status)
	}

	// spec 0052: no name narrows a tenant administrator's upload: httpfs, a name DuckDB has
	hf := built(t, "1.0", "httpfs_duckdb_cpp_init")
	if r := m.upload(t, P+"httpfs"+q+"&visibility=public", tok("cora"), hf); r.status != 201 || strings.Contains(string(r.body), "shadows") {
		t.Fatalf("httpfs by a tenant administrator: %d %s", r.status, r.body)
	}
	if r := m.upload(t, P+"httpfs"+strings.Replace(q, "1.0", "1.1", 1), tok("cora"), built(t, "1.1", "httpfs_duckdb_cpp_init")); r.status != 201 {
		t.Errorf("httpfs 1.1: %d %s", r.status, r.body)
	}
	// a placement likewise (spec 0053 phase 4d: what a promotion did): a channel-wide promote on prod
	// places httpfs as staging, prod's previous channel, serves it
	ta := m.toks["tenant admin"]
	if r := m.call(t, "PUT", "/api/v1/tenants/acme/channel-order", ta, `{"order":[{"channel":"staging","next":"prod"}]}`); r.status != 200 {
		t.Fatalf("the order: %d %s", r.status, r.body)
	}
	const SP, PP = "/api/v1/tenants/acme/channels/staging/extensions/httpfs/releases/place", "/api/v1/tenants/acme/channels/prod/extensions/httpfs/releases/place"
	body := `{"source":"tenant:acme","version":"1.0"}`
	if r := m.call(t, "POST", SP, m.toks["server admin"], body); r.status != 201 {
		t.Fatalf("httpfs placed in staging: %d %s", r.status, r.body)
	}
	grant("pro", "promote", "prod", "")
	grant("prx", "promote", "staging", "") // promote on another channel
	if r := m.call(t, "POST", PP, tok("prx"), body); r.status != 404 {
		t.Errorf("a placement of httpfs without promote on prod: %d", r.status)
	}
	if r := m.call(t, "POST", PP, tok("pro"), body); r.status != 201 || strings.Contains(string(r.body), "shadows") {
		t.Errorf("a channel-wide placement of httpfs: %d %s", r.status, r.body)
	}
	ix := m.call(t, "GET", "/api/v1/tenants/acme/channels/prod/extensions/httpfs", "", "")
	if row := ix.json(t)["releases"].([]any)[0].(map[string]any); row["origin"] != "placement" || strings.Contains(string(ix.body), "shadows") {
		t.Errorf("httpfs in the index: %s", ix.body)
	}
}

// Spec 0053 phase 4d: a promote holder places, by the place route, a version its channel's previous
// channel serves (what a promotion did); a block yanks both channels' releases and refuses the body.
func TestPlacementAndBlocks(t *testing.T) {
	m := newMgmt(t)
	grant := func(sub, verb, channel, ext string) {
		if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|"+sub, []string{verb}, tenants.GrantOn{Channel: channel, Package: ext}); err != nil {
			t.Fatal(err)
		}
	}
	tok := func(sub string) string {
		return m.keys.sign(t, idpURL, map[string]any{"sub": sub, "aud": publicURL + "/acme"})
	}
	ta := m.toks["tenant admin"]
	grant("ci", "install", "", "newext") // spec 0053 phase 5b-1: the tenant administrator uploads
	grant("rm", "promote", "prod", "newext")
	grant("rp", "promote", "staging", "newext") // promote, not on prod
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	const C = "/api/v1/tenants/acme/catalogue/extensions/newext/builds"
	r := m.upload(t, C+"?version=1.0&platform=linux_amd64&visibility=public", ta, file)
	if r.status != 201 {
		t.Fatalf("publish: %d %s", r.status, r.body)
	}
	hash := r.json(t)["body_hash"].(string)
	const PR = "/api/v1/tenants/acme/channels/prod/extensions/newext/releases/place"
	body := `{"source":"tenant:acme","version":"1.0"}`
	if r := m.call(t, "POST", PR, tok("rm"), body); r.status != 404 { // no order: prod has no previous channel
		t.Errorf("a placement without a previous channel: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", "/api/v1/tenants/acme/channel-order", ta, `{"order":[{"channel":"staging","next":"prod"}]}`); r.status != 200 {
		t.Fatalf("the order: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", PR, tok("rm"), body); r.status != 404 { // staging does not serve it
		t.Errorf("a placement of what staging does not serve: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", "/api/v1/tenants/acme/channels/staging/extensions/newext/releases/place", m.toks["server admin"], body); r.status != 201 {
		t.Fatalf("placed in staging: %d %s", r.status, r.body)
	}
	// staging's index shows it to anyone; the release manager places the version
	if got := m.call(t, "GET", "/api/v1/tenants/acme/channels/staging/extensions/newext", "", "").json(t)["releases"].([]any); len(got) != 1 {
		t.Fatalf("staging's index: %v", got)
	}
	if r := m.call(t, "POST", PR, tok("rp"), body); r.status != 404 {
		t.Errorf("place without promote on prod: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", PR, tok("ci"), body); r.status != 404 {
		t.Errorf("place without promote: %d", r.status)
	}
	if r := m.call(t, "POST", PR, tok("rm"), `{"source":"tenant:acme","version":"1.0","visibility":"public"}`); r.status != 400 {
		t.Errorf("widening visibility: %d", r.status)
	}
	if r := m.call(t, "POST", "/api/v1/tenants/acme/channels/prod/extensions/newext/releases/promote", tok("rm"),
		`{"from_channel":"staging","version":"1.0"}`); r.status != 405 {
		t.Errorf("the promotion route: %d", r.status)
	}
	r = m.call(t, "POST", PR, tok("rm"), body)
	if r.status != 201 {
		t.Fatalf("placed: %d %s", r.status, r.body)
	}
	rels := r.json(t)["releases"].([]any)
	if len(rels) != 1 || rels[0].(map[string]any)["origin"] != "placement" || rels[0].(map[string]any)["visibility"] != "public" {
		t.Fatalf("placed: %v", rels)
	}
	if r := m.call(t, "POST", PR, tok("rm"), body); r.status != 200 {
		t.Errorf("placed again: %d", r.status)
	}
	// the index: origin for everyone, provenance for the extension's publishers
	idx := "/api/v1/tenants/acme/channels/prod/extensions/newext"
	row := m.call(t, "GET", idx, "", "").json(t)["releases"].([]any)[0].(map[string]any)
	if row["origin"] != "placement" || row["provenance"] != nil {
		t.Errorf("anonymous row: %v", row)
	}
	if row := m.call(t, "GET", idx, tok("rm"), "").json(t)["releases"].([]any)[0].(map[string]any); row["provenance"] == nil {
		t.Errorf("rm's row: %v", row)
	}

	// block: the tenant administrator bans the body; both channels' releases are yanked
	const B = "/api/v1/tenants/acme/blocks"
	if r := m.call(t, "POST", B, tok("rm"), `{"body_hash":"`+hash+`","reason":"x"}`); r.status != 404 {
		t.Errorf("block by a publisher: %d", r.status)
	}
	r = m.call(t, "POST", B, ta, `{"body_hash":"`+hash+`","reason":"CVE-1"}`)
	if r.status != 201 || r.header.Get("Location") != B+"/"+hash {
		t.Fatalf("block: %d %v %s", r.status, r.header, r.body)
	}
	row = m.call(t, "GET", idx, "", "").json(t)["releases"].([]any)[0].(map[string]any)
	if row["state"] != "yanked" || row["blocked"] != true {
		t.Errorf("blocked row: %v", row)
	}
	if r := m.upload(t, C+"?version=1.0&platform=linux_amd64", ta, file); r.status != 409 {
		t.Errorf("publishing a blocked body: %d %s", r.status, r.body)
	}
	if got := m.call(t, "GET", B, ta, "").json(t)["blocks"].([]any); len(got) != 1 {
		t.Errorf("blocks: %v", got)
	}
	if r := m.call(t, "GET", B+"/"+hash, ta, ""); r.status != 200 || r.json(t)["reason"] != "CVE-1" {
		t.Errorf("get block: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", B+"/"+hash, ta, ""); r.status != 204 {
		t.Errorf("unblock: %d", r.status)
	}
	if r := m.call(t, "DELETE", B+"/"+hash, ta, ""); r.status != 404 {
		t.Errorf("unblock again: %d", r.status)
	}
}

// Uploads run at most publish.max_per_principal at once per principal.
func TestUploadConcurrency(t *testing.T) {
	m := newMgmt(t)
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|pat", []string{"admin"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	tok := m.keys.sign(t, idpURL, map[string]any{"sub": "pat", "aud": publicURL + "/acme"})
	const P = "/api/v1/tenants/acme/catalogue/extensions/"
	pr, pw := io.Pipe()
	done := make(chan int)
	started := make(chan struct{}, 1) // buffered: the reader may signal before the test waits
	go func() {
		req := httptest.NewRequest("POST", P+"a1/builds?version=1.0&platform=linux_amd64", io.TeeReader(pr, notify{started}))
		req.ContentLength = 4096
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, serve.WithHTTPS(req))
		done <- rec.Code
	}()
	_, _ = pw.Write([]byte{1})
	<-started
	r1 := make(chan int)
	pr2, pw2 := io.Pipe()
	started2 := make(chan struct{}, 1)
	go func() {
		req := httptest.NewRequest("POST", P+"a2/builds?version=1.0&platform=linux_amd64", io.TeeReader(pr2, notify{started2}))
		req.ContentLength = 4096
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, serve.WithHTTPS(req))
		r1 <- rec.Code
	}()
	_, _ = pw2.Write([]byte{1})
	<-started2
	// two uploads hold pat's slots: a third answers 429
	if r := m.upload(t, P+"a3/builds?version=1.0&platform=linux_amd64", tok, built(t, "1.0", "a3_duckdb_cpp_init")); r.status != http.StatusTooManyRequests ||
		r.header.Get("Retry-After") != "5" || r.json(t)["type"] != "urn:kista:problem:upload-slots" {
		t.Errorf("a third upload: %d", r.status)
	}
	_ = pw.Close()
	_ = pw2.Close()
	<-done
	<-r1
}

type notify struct{ c chan struct{} }

func (n notify) Write(p []byte) (int, error) {
	select {
	case n.c <- struct{}{}:
	default:
	}
	return len(p), nil
}
