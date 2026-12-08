package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
)

// inFlight starts a signed POST of body whose first byte is read before it returns; finish sends
// the rest and answers the response.
func (m *mgmt) inFlight(t *testing.T, path, ctype, handle string, body []byte, hdr ...string) (finish func() *httptest.ResponseRecorder) {
	t.Helper()
	pr, pw := io.Pipe()
	started := make(chan struct{}, 1)
	done := make(chan *httptest.ResponseRecorder, 1)
	req := httptest.NewRequest("POST", path, io.TeeReader(pr, notify{started}))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", ctype)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	m.authorize(t, req, handle, body)
	go func() {
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, serve.WithHTTPS(req))
		done <- rec
	}()
	_, _ = pw.Write(body[:1])
	<-started
	return func() *httptest.ResponseRecorder {
		_, _ = pw.Write(body[1:])
		_ = pw.Close()
		return <-done
	}
}

// Spec 0053 phase 5a-3: a key's document is refused when its key is removed while it is in flight,
// as a publication is (the attachment's transaction checks the key under the tenant's auth lock), and
// attachment.add names the key that attached, by its id and fingerprint.
func TestKeyAttachmentRemovedInFlight(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	h1, h2 := m.addKey(t, ta, "acme"), m.addKey(t, ta, "acme")
	r := m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.0&platform=linux_amd64", h1, built(t, "1.0", "newext_duckdb_cpp_init"))
	if r.status != 201 {
		t.Fatalf("publish: %d %s", r.status, r.body)
	}
	bh := r.json(t)["body_hash"].(string)
	// held by a release, the build outlives its key's removal with purge_held
	if r := m.call(t, "POST", T+"/channels/staging/extensions/newext/releases/place", m.toks["server admin"],
		`{"source":"tenant:acme","version":"1.0"}`); r.status != 201 {
		t.Fatalf("place: %d %s", r.status, r.body)
	}
	A := T + "/extensions/newext/attachments?body_hash=" + bh + "&kind=sbom"
	sbom := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}`)
	finish := m.inFlight(t, A, "application/vnd.cyclonedx+json", h1, sbom, "Kista-Title", "SBOM")
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+m.signers[h1].id+"?purge_held=true", ta, ""); r.status != 200 {
		t.Fatalf("remove the key: %d %s", r.status, r.body)
	}
	if rec := finish(); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the document in flight when its key was removed: %d %s", rec.Code, rec.Body)
	}
	if got := m.call(t, "GET", T+"/extensions/newext/attachments", ta, "").json(t)["attachments"].([]any); len(got) != 0 {
		t.Fatalf("attached after its key's removal: %v", got)
	}
	// another key of the tenant attaches to the tenant's body; the event names that key
	if r := m.upload(t, A, h2, sbom, "Content-Type", "application/vnd.cyclonedx+json", "Kista-Title", "SBOM"); r.status != 201 {
		t.Fatalf("attach by the other key: %d %s", r.status, r.body)
	}
	evs := m.call(t, "GET", T+"/events?kind=attachment.add", ta, "").json(t)["events"].([]any)
	if len(evs) != 1 {
		t.Fatalf("attachment.add: %v", evs)
	}
	if e := evs[0].(map[string]any); e["actor"] != "publisher:acme" || e["data"].(map[string]any)["key"] != m.signers[h2].id ||
		e["data"].(map[string]any)["fingerprint"] != m.signers[h2].fp {
		t.Fatalf("attachment.add: %v", e)
	}
}

// Spec 0053 phase 5a-3: every key acts as publisher:<tenant>, each with upload slots of its own
// (publish.max_per_principal): one key's uploads in flight do not hold up another key's.
func TestKeysUploadSlots(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const P = "/api/v1/tenants/acme/catalogue/extensions/"
	k1, k2 := m.addKey(t, ta, "acme"), m.addKey(t, ta, "acme")
	hold := func(name string) func() *httptest.ResponseRecorder {
		return m.inFlight(t, P+name+"/builds?version=1.0&platform=linux_amd64", "application/octet-stream", k1,
			built(t, "1.0", name+"_duckdb_cpp_init"))
	}
	f1, f2 := hold("a1"), hold("a2")
	// the first key's slots are taken: its third upload waits; the other key's goes in
	if r := m.upload(t, P+"a3/builds?version=1.0&platform=linux_amd64", k1, built(t, "1.0", "a3_duckdb_cpp_init")); r.status != http.StatusTooManyRequests {
		t.Errorf("the first key's third upload: %d %s", r.status, r.body)
	}
	if r := m.upload(t, P+"a4/builds?version=1.0&platform=linux_amd64", k2, built(t, "1.0", "a4_duckdb_cpp_init")); r.status != 201 {
		t.Errorf("the other key's upload: %d %s", r.status, r.body)
	}
	for i, f := range []func() *httptest.ResponseRecorder{f1, f2} {
		if rec := f(); rec.Code != 201 || !strings.Contains(rec.Body.String(), `"source":"tenant:acme"`) {
			t.Errorf("held upload %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
}
