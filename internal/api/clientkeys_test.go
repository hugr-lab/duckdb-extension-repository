package api_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A tenant's client keys over HTTP (spec 0049): a server administrator registers one, the tenant's
// administrators and auditors read them, its administrators retire one with If-Match; the signer
// reference and the protection tier are a server administrator's to see; the public key's exact form.
func TestClientKeyRoutes(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	tom, carl, root := m.toks["tenant admin"], m.toks["channel adm"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	call(201, "POST", T+"/grants", tom, `{"principal":"subject:corp|aud","verbs":["audit"]}`)
	aud := m.keys.sign(t, idpURL, map[string]any{"sub": "aud", "aud": publicURL + "/acme"})
	for _, f := range []string{"client.pem", "client2.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(m.dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	add := `{"signer_ref":"file:client.pem"}`

	// a tenant without a key
	if ks := call(200, "GET", T+"/client-keys", tom, "").json(t)["client_keys"].([]any); len(ks) != 0 {
		t.Fatalf("keys before any: %v", ks)
	}

	// registering: a server administrator's, with a body of the one member
	for who, tok := range map[string]string{"a tenant administrator": tom, "a channel administrator": carl, "an auditor": aud,
		"a licence manager": m.toks["server licence mgr"], "a server token without a role": m.toks["server user"]} {
		if r := m.call(t, "POST", T+"/client-keys", tok, add); r.status != 404 {
			t.Errorf("%s registers a signer: %d %s", who, r.status, r.body)
		}
	}
	call(401, "POST", T+"/client-keys", "", add)
	for name, body := range map[string]string{"an unknown member": `{"signer_ref":"file:client.pem","active":true}`,
		"no reference": `{}`, "a key that is not there": `{"signer_ref":"file:nope.pem"}`, "a path out of the directory": `{"signer_ref":"file:../client.pem"}`} {
		if r := m.call(t, "POST", T+"/client-keys", root, body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	call(404, "POST", "/api/v1/tenants/nobody/client-keys", root, add)
	r := call(201, "POST", T+"/client-keys", root, add)
	k := r.json(t)
	id, _ := k["id"].(string)
	if id == "" || k["retired"] != false || k["signer_ref"] != "file:client.pem" || k["protection"] != "file" ||
		len(k["credentials"].([]any)) != 0 || k["created_at"] == "" || k["retired_at"] != nil || r.header.Get("ETag") != k["etag"] {
		t.Fatalf("the registered key: %s (ETag %s)", r.body, r.header.Get("ETag"))
	}
	call(409, "POST", T+"/client-keys", root, add)                              // the same key twice
	call(409, "POST", "/api/v1/tenants/other/client-keys", root, add)           // nor another tenant's
	call(409, "POST", T+"/attestation-keys", root, add)                         // one key, one role
	call(409, "POST", T+"/channels/staging/keys", root, add)                    // one key, one role
	call(409, "POST", T+"/client-keys", root, `{"signer_ref":"file:prod.pem"}`) // a channel's key is no client key

	// the public key: one PKIX PEM block, nothing before or after it, the registered key's
	pemText, _ := k["public_key"].(string)
	blk, rest := pem.Decode([]byte(pemText))
	if blk == nil || blk.Type != "PUBLIC KEY" || len(rest) != 0 || len(blk.Headers) != 0 || !strings.HasPrefix(pemText, "-----BEGIN PUBLIC KEY-----\n") ||
		!strings.HasSuffix(pemText, "\n-----END PUBLIC KEY-----\n") || !bytes.Equal(pem.EncodeToMemory(blk), []byte(pemText)) {
		t.Fatalf("the public key's form: %q", pemText)
	}
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	sg, err := signer.Resolver{FileDir: m.dir, AllowFile: true}.Open(ctx, "file:client.pem")
	if err != nil {
		t.Fatal(err)
	}
	if !sg.Public().Equal(pub) || k["fingerprint"] != extfile.Fingerprint(sg.Public()) {
		t.Fatalf("not the registered key: %v", k["fingerprint"])
	}

	// reads: the tenant's administrators and auditors, byte for byte, without the reference
	ta, au := call(200, "GET", T+"/client-keys", tom, ""), call(200, "GET", T+"/client-keys", aud, "")
	if !bytes.Equal(ta.body, au.body) {
		t.Errorf("the auditor's answer differs:\n%s\n%s", au.body, ta.body)
	}
	mine := ta.json(t)["client_keys"].([]any)
	if len(mine) != 1 {
		t.Fatalf("the tenant's keys: %s", ta.body)
	}
	if got := mine[0].(map[string]any); got["signer_ref"] != nil || got["protection"] != nil || got["id"] != id || got["public_key"] != pemText ||
		got["etag"] != k["etag"] || strings.Contains(string(ta.body), "client.pem") {
		t.Errorf("a tenant administrator's view: %s", ta.body)
	}
	if got := call(200, "GET", T+"/client-keys", root, "").json(t)["client_keys"].([]any)[0].(map[string]any); got["signer_ref"] != "file:client.pem" ||
		got["protection"] != "file" {
		t.Errorf("a server administrator's view: %v", got)
	}
	for who, tok := range map[string]string{"a channel administrator": carl, "an installer": m.toks["install"], "a principal without grants": m.toks["no grants"],
		"a licence manager": m.toks["server licence mgr"], "a server token without a role": m.toks["server user"]} {
		if r := m.call(t, "GET", T+"/client-keys", tok, ""); r.status != 404 {
			t.Errorf("%s reads the keys: %d", who, r.status)
		}
	}
	call(401, "GET", T+"/client-keys", "", "")
	call(401, "GET", T+"/client-keys", m.toks["other admin"], "")
	call(401, "GET", T+"/client-keys", m.toks["stale admin"], "") // a management route: a fresh token
	if ks := call(200, "GET", "/api/v1/tenants/other/client-keys", m.toks["other admin"], "").json(t)["client_keys"].([]any); len(ks) != 0 {
		t.Errorf("another tenant sees the key: %v", ks)
	}

	// a second key, and the list in pages
	second := call(201, "POST", T+"/client-keys", root, `{"signer_ref":"file:client2.pem"}`).json(t)
	p1 := call(200, "GET", T+"/client-keys?limit=1", tom, "").json(t)
	next, _ := p1["next"].(string)
	if ks := p1["client_keys"].([]any); len(ks) != 1 || ks[0].(map[string]any)["id"] != id || next == "" {
		t.Fatalf("the first page: %v", p1)
	}
	if p2 := call(200, "GET", T+"/client-keys?limit=1&cursor="+next, tom, "").json(t); len(p2["client_keys"].([]any)) != 1 ||
		p2["client_keys"].([]any)[0].(map[string]any)["id"] != second["id"] || p2["next"] != nil {
		t.Fatalf("the second page: %v", p2)
	}

	// retiring: the tenant's administrators, with If-Match
	retire := T + "/client-keys/" + id + "/retire"
	tag := k["etag"].(string)
	for who, tok := range map[string]string{"an auditor": aud, "a channel administrator": carl} {
		if r := m.call(t, "POST", retire, tok, "", "If-Match", tag); r.status != 404 {
			t.Errorf("%s retires a key: %d", who, r.status)
		}
	}
	call(428, "POST", retire, tom, "")
	call(412, "POST", retire, tom, "", "If-Match", `"v99"`)
	call(404, "POST", T+"/client-keys/nosuch/retire", tom, "", "If-Match", "*")
	call(404, "POST", "/api/v1/tenants/other/client-keys/"+id+"/retire", root, "", "If-Match", "*") // through another tenant
	done := call(200, "POST", retire, tom, "", "If-Match", tag)
	if got := done.json(t); got["retired"] != true || got["retired_at"] == nil || got["signer_ref"] != nil || got["etag"] == tag ||
		done.header.Get("ETag") != got["etag"] {
		t.Fatalf("retired: %s", done.body)
	}
	call(412, "POST", retire, tom, "", "If-Match", tag) // the version moved
	if r := call(409, "POST", retire, tom, "", "If-Match", "*"); !strings.Contains(string(r.body), "retired already") {
		t.Errorf("retiring twice: %s", r.body)
	}
	call(409, "POST", T+"/client-keys", root, add) // a retired key is never registered again
	if ks := call(200, "GET", T+"/client-keys", aud, "").json(t)["client_keys"].([]any); len(ks) != 2 || ks[0].(map[string]any)["retired"] != true ||
		ks[1].(map[string]any)["retired"] != false {
		t.Errorf("a retired key stays listed: %v", ks)
	}

	// the events, and the catalogue of kinds
	evs := string(call(200, "GET", T+"/events?kind=client_key.add,client_key.retire", aud, "").body)
	if strings.Count(evs, `"kind":"client_key.add"`) != 2 || strings.Count(evs, `"kind":"client_key.retire"`) != 1 ||
		!strings.Contains(evs, `"subject":"client-key:`+id+`"`) || !strings.Contains(evs, `"protection":"file"`) || strings.Contains(evs, "client.pem") {
		t.Errorf("the events: %s", evs)
	}
	kinds := string(call(200, "GET", "/api/v1/event-kinds", "", "").body)
	for _, want := range []string{`"kind":"client_key.add"`, `"kind":"client_key.retire"`, `client-key:\u003cid\u003e`} {
		if !strings.Contains(kinds, want) {
			t.Errorf("event-kinds without %s", want)
		}
	}

	// retire by fingerprint, as a channel key's
	if got := call(200, "POST", T+"/client-keys/"+second["fingerprint"].(string)+"/retire", tom, "", "If-Match", second["etag"].(string)).json(t); got["id"] != second["id"] ||
		got["retired"] != true {
		t.Fatalf("retired by fingerprint: %v", got)
	}

	// the set's ceiling counts live keys only: with two retired keys and a ceiling of 1, one more is
	// registered and the next is refused
	was := store.CurrentCeilings()
	c := was
	c.SigningKeys = 1
	store.SetCeilings(c)
	t.Cleanup(func() { store.SetCeilings(was) })
	for _, f := range []string{"client3.pem", "client4.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(m.dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	call(201, "POST", T+"/client-keys", root, `{"signer_ref":"file:client3.pem"}`)
	// a ceiling answers 400, as every other ceiling does
	if r := call(400, "POST", T+"/client-keys", root, `{"signer_ref":"file:client4.pem"}`); !strings.Contains(string(r.body), "at most 1 live client keys") {
		t.Errorf("over the ceiling: %s", r.body)
	}
}

// sourceOpener is a key source that answers err to every open.
type sourceOpener struct{ err error }

func (o sourceOpener) Open(context.Context, string) (signer.Signer, error) { return nil, o.err }
func (o sourceOpener) OpenPurpose(context.Context, string, string) (signer.Signer, error) {
	return nil, o.err
}

// Registering a client key: a reference not allowed or a key the source refuses is the caller's,
// 400; a key source that fails is 503 with Retry-After, to be tried again. Neither answer carries
// the backend's words.
func TestClientKeySourceFailure(t *testing.T) {
	m := newMgmt(t)
	root := m.toks["server admin"]
	const secret = "arn:aws:kms:eu-central-1:123456789012:key/abc"
	for name, c := range map[string]struct {
		err  error
		want int
	}{
		"a reference not allowed":  {fmt.Errorf("%w: %s", keysource.ErrReference, secret), 400},
		"a key the source refuses": {fmt.Errorf("%w: %s lacks the tag", keysource.ErrKey, secret), 400},
		"a throttled backend":      {errors.New("awskms: ThrottlingException for " + secret), 503},
		"a timeout":                {context.DeadlineExceeded, 503},
	} {
		m.keySvc.Signers = sourceOpener{c.err}
		r := m.call(t, "POST", "/api/v1/tenants/acme/client-keys", root, `{"signer_ref":"kms:abc"}`)
		if r.status != c.want || strings.Contains(string(r.body), "arn:") || strings.Contains(string(r.body), "Throttling") ||
			(c.want == 503) != (r.header.Get("Retry-After") != "") {
			t.Errorf("%s: %d %s (Retry-After %q)", name, r.status, r.body, r.header.Get("Retry-After"))
		}
	}
	// the channel and attestation key routes keep their one answer (a follow-up of spec 0049)
	m.keySvc.Signers = sourceOpener{errors.New("awskms: ThrottlingException")}
	if r := m.call(t, "POST", "/api/v1/tenants/acme/attestation-keys", root, `{"signer_ref":"kms:abc"}`); r.status != 400 {
		t.Errorf("the attestation key route: %d", r.status)
	}
}
