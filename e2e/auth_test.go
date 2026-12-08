package e2e

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0006 phase 2: a private release over https with a Bearer token from an http secret.

const e2eIssuer = "https://idp.e2e.example"

type e2eIDP struct{ key *rsa.PrivateKey }

func (f *e2eIDP) Get(_ context.Context, url string) ([]byte, http.Header, error) {
	switch url {
	case e2eIssuer + "/.well-known/openid-configuration":
		return []byte(`{"issuer":"` + e2eIssuer + `","jwks_uri":"` + e2eIssuer + `/jwks"}`), http.Header{}, nil
	case e2eIssuer + "/jwks":
		b, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(f.key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.key.E)).Bytes())}}})
		return b, http.Header{}, nil
	}
	return nil, nil, errors.New("not found")
}

func (f *e2eIDP) token(t *testing.T, sub, aud string) string {
	t.Helper()
	return f.sign(t, map[string]any{"iss": e2eIssuer, "sub": sub, "aud": aud})
}

func (f *e2eIDP) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	now := time.Now()
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	claims["iat"], claims["exp"] = now.Unix(), now.Add(30*time.Minute).Unix()
	input := enc(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + enc(claims)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestServePrivate(t *testing.T) {
	b := needBuild(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: key}
	k := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	ctx := context.Background()
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + k.addr}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if err := adm.AddAudience(ctx, serveAdmin, "acme", "api://kista-acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}
	k.release("httpfs", release.AddOptions{})
	k.release("loadable_extension_demo", release.AddOptions{Private: true})
	pemKey := k.pem(t, k.activeKey(t))

	install := func(token string) result {
		stmts := []string{
			createRepo("boot", k.httpURL(), pemKey),
			"INSTALL httpfs FROM boot",
			"LOAD httpfs FROM boot",
			"SET ca_cert_file = " + sqlString(testCA(t).caFile),
			createRepo("r", k.httpsURL(), pemKey),
		}
		if token != "" {
			stmts = append(stmts, "CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(token)+", SCOPE "+sqlString(k.httpsURL()+"/")+")")
		}
		stmts = append(stmts, "INSTALL loadable_extension_demo FROM r")
		res := newSession(t, b, nil).exec(stmts...)
		mustOK(t, res[:len(res)-1])
		return res[len(res)-1]
	}
	// a second tenant with the same IdP and its own audience
	ten := &tenants.Service{Store: k.st, Authz: authz.ServerAdmin{}, HasDomain: func(d string) bool { return d == "default" }}
	if _, err := ten.CreateTenant(ctx, serveAdmin, "beta", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "beta", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if err := adm.AddAudience(ctx, serveAdmin, "beta", "api://kista-beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "beta", "subject:corp|alice", []string{"install"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	canonical := "https://" + k.addr + "/acme"
	for _, aud := range []string{"api://kista-acme", canonical} {
		if r := install(idp.token(t, "alice", aud)); !r.OK {
			t.Fatalf("granted token for %s: %s", aud, r.Error)
		}
	}
	file := "/loadable_extension_demo.duckdb_extension.gz"
	for name, c := range map[string]struct {
		tok  string
		want int
	}{
		"no token":           {"", 401},
		"no grant":           {idp.token(t, "bob", "api://kista-acme"), 404},
		"another tenant's":   {idp.token(t, "alice", "api://kista-beta"), 401},
		"another canonical":  {idp.token(t, "alice", "https://"+k.addr+"/beta"), 401},
		"not a token at all": {"garbage", 401},
	} {
		mark := k.mark()
		r := install(c.tok)
		if r.OK {
			t.Fatalf("%s: installed a private extension", name)
		}
		got := k.statuses(file, mark)
		if len(got) == 0 || got[0] != c.want {
			t.Fatalf("%s: statuses %v, want %d", name, got, c.want)
		}
	}
}

// The node agent's question (spec 0007): with the token its DuckDB secret uses, ask whether
// name@version is installable for the pinned DuckDB and platform, install it, then see a yank.
func TestAPIItemThenInstall(t *testing.T) {
	b := needBuild(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: key}
	k := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	ctx := context.Background()
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + k.addr}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	k.release("httpfs", release.AddOptions{})
	rel := k.release("loadable_extension_demo", release.AddOptions{Private: true})
	k.release("demo_capi", release.AddOptions{Private: true})
	tok := idp.token(t, "alice", "https://"+k.addr+"/acme")

	pool := x509.NewCertPool()
	pemBytes, _ := os.ReadFile(testCA(t).caFile)
	pool.AppendCertsFromPEM(pemBytes)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	get := func(path string) map[string]any {
		req, _ := http.NewRequest("GET", "https://"+k.addr+"/api/v1/tenants/acme/channels/prod/extensions/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %d %v", path, resp.StatusCode, err)
		}
		return m
	}
	ask := func() map[string]any {
		return get("loadable_extension_demo/versions/default-version?duckdb_version=" + b.versionDir + "&platform=" + b.platform)
	}
	// the C API build is current on this DuckDB, by the path DuckDB uses
	rows := get("demo_capi?duckdb_version=" + b.versionDir + "&platform=" + b.platform)["releases"].([]any)
	if len(rows) != 1 {
		t.Fatalf("demo_capi rows: %v", rows)
	}
	if cf := rows[0].(map[string]any)["current_for"].([]any); len(cf) != 1 || cf[0] != b.versionDir {
		t.Fatalf("demo_capi current_for: %v", rows[0])
	}
	if m := ask(); m["status"] != "available" || m["current"] != true {
		t.Fatalf("before install: %v", m)
	}
	pemKey := k.pem(t, k.activeKey(t))
	res := newSession(t, b, nil).exec(
		createRepo("boot", k.httpURL(), pemKey),
		"INSTALL httpfs FROM boot",
		"LOAD httpfs FROM boot",
		"SET ca_cert_file = "+sqlString(testCA(t).caFile),
		createRepo("r", k.httpsURL(), pemKey),
		"CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(tok)+", SCOPE "+sqlString(k.httpsURL()+"/")+")",
		"INSTALL loadable_extension_demo FROM r VERSION 'default-version'",
		"LOAD loadable_extension_demo FROM r",
	)
	mustOK(t, res)
	if _, err := k.rel.Apply(ctx, serveAdmin, "acme", "prod", "", rel.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	if m := ask(); m["status"] != "yanked" {
		t.Fatalf("after the yank: %v", m)
	}
	// and DuckDB cannot install it any more; the C API build still installs by the flat path
	res = newSession(t, b, nil).exec(
		createRepo("boot", k.httpURL(), pemKey),
		"INSTALL httpfs FROM boot",
		"LOAD httpfs FROM boot",
		"SET ca_cert_file = "+sqlString(testCA(t).caFile),
		createRepo("r", k.httpsURL(), pemKey),
		"CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(tok)+", SCOPE "+sqlString(k.httpsURL()+"/")+")",
		"FORCE INSTALL loadable_extension_demo FROM r VERSION 'default-version'",
		"INSTALL demo_capi FROM r",
	)
	mustOK(t, res[:6])
	mustFail(t, res[6], "failed to install")
	mustOK(t, res[7:])

	// spec 0016 phase 2: purged, it is gone for good: no longer listed, its slot not refilled, and
	// DuckDB still cannot install it
	if _, err := k.rel.Purge(ctx, serveAdmin, "acme", "prod", "", rel.ID, 0); err != nil {
		t.Fatal(err)
	}
	rs, err := k.rel.List(ctx, serveAdmin, "acme", "prod", "loadable_extension_demo")
	if err != nil || len(rs) != 0 {
		t.Fatalf("a purged release listed: %+v %v", rs, err)
	}
	f, err := os.Open(b.extensions["loadable_extension_demo"])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// its build is never placed again (spec 0053 phase 4d: placed by hand, nothing of it is found)
	if _, err := placeOwn(ctx, k.rel, "prod", f, "loadable_extension_demo", true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a purged slot refilled: %v", err)
	}
	res = newSession(t, b, nil).exec(
		createRepo("boot", k.httpURL(), pemKey),
		"INSTALL httpfs FROM boot",
		"LOAD httpfs FROM boot",
		"SET ca_cert_file = "+sqlString(testCA(t).caFile),
		createRepo("r", k.httpsURL(), pemKey),
		"CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(tok)+", SCOPE "+sqlString(k.httpsURL()+"/")+")",
		"FORCE INSTALL loadable_extension_demo FROM r VERSION 'default-version'",
	)
	mustOK(t, res[:6])
	mustFail(t, res[6], "failed to install")
}

// Spec 0008 (spec 0053 phase 4d: into the catalogue, then placed): CI publishes through the API, an
// administrator places the version in staging, a release manager holding promote on prod places it
// there from staging, its previous channel, and DuckDB installs and loads it; a name another source
// holds in a channel is refused there whatever the grant (spec 0052); a binary under another name is
// refused; a block stops installs.
func TestPublishPromoteInstall(t *testing.T) {
	b := needBuild(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: key}
	k := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	ctx := context.Background()
	aud := "https://" + k.addr + "/acme"
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: aud[:len(aud)-5]}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	// a staging channel with its own key
	if _, err := k.ten.CreateChannel(ctx, serveAdmin, "acme", "staging", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ten.SetChannelVersions(ctx, serveAdmin, "acme", "staging", []string{b.versionDir}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(k.keyDir, "s.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := k.keys.Add(ctx, serveAdmin, "acme", "staging", "file:s.pem", true); err != nil {
		t.Fatal(err)
	}
	// CI is a publisher that signs its requests with its key (spec 0023)
	if _, err := adm.AddPublisher(ctx, serveAdmin, "acme", "ci"); err != nil {
		t.Fatal(err)
	}
	ci := publisherSigner(t)
	if _, err := adm.AddPublisherKey(ctx, serveAdmin, "acme", "ci", authorizedKey(ci), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "publisher:ci", []string{"publish"}, tenants.GrantOn{}); err != nil { // tenant-wide
		t.Fatal(err)
	}
	if _, err := k.ten.SetChannelOrder(ctx, serveAdmin, "acme", "", []store.OrderEdge{{Channel: "staging", Next: "prod"}}, ""); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct{ sub, verb, channel, ext string }{
		{"cw", "publish", "", ""}, // a tenant principal: the source tenant
		{"rm", "promote", "prod", "loadable_extension_demo"},
		{"tom", "admin", "", ""},
		{"tom", "promote", "", ""},
	} {
		if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|"+g.sub, []string{g.verb}, tenants.GrantOn{Channel: g.channel, Package: g.ext}); err != nil {
			t.Fatal(err)
		}
	}
	pool := x509.NewCertPool()
	pemBytes, _ := os.ReadFile(testCA(t).caFile)
	pool.AppendCertsFromPEM(pemBytes)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	call := func(method, path, sub, ctype string, body []byte) (int, map[string]any) {
		req, _ := http.NewRequest(method, "https://"+k.addr+path, bytes.NewReader(body))
		if sub == "ci" {
			signRequest(t, req, ci, body)
		} else {
			req.Header.Set("Authorization", "Bearer "+idp.token(t, sub, aud))
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	file := func(name string) []byte {
		data, err := os.ReadFile(b.extensions[name])
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	q := "/builds?version=default-version&platform=" + b.platform + "&visibility=public"
	C := "/api/v1/tenants/acme/catalogue/extensions/"
	if st, m := call("POST", C+"loadable_extension_demo"+q, "ci", "application/octet-stream", file("loadable_extension_demo")); st != 201 {
		t.Fatalf("publish: %d %v", st, m)
	}
	// the demo's binary under another name: its entry point is not that name's
	if st, m := call("POST", C+"other_ext"+q, "ci", "application/octet-stream", file("loadable_extension_demo")); st != 400 ||
		!strings.Contains(fmt.Sprint(m["detail"]), "entry point") {
		t.Fatalf("another name: %d %v", st, m)
	}
	place := func(sub, channel, name, body string) (int, map[string]any) {
		return call("POST", "/api/v1/tenants/acme/channels/"+channel+"/extensions/"+name+"/releases/place", sub, "application/json", []byte(body))
	}
	if st, m := place("tom", "staging", "loadable_extension_demo", `{"source":"publisher:ci","version":"default-version"}`); st != 201 {
		t.Fatalf("placed in staging: %d %v", st, m)
	}
	// spec 0052: demo_capi, a name DuckDB's sources have, is published like any other name; placed in
	// staging from ci, staging's rule then refuses the tenant's own body of it (another source)
	capi := file("demo_capi")
	f, err := extfile.Open(bytes.NewReader(capi), int64(len(capi)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	capiPath := C + "demo_capi/builds?version=" + f.Metadata.ExtensionVersion + "&platform=" + b.platform + "&visibility=public"
	if st, m := call("POST", capiPath, "ci", "application/octet-stream", capi); st != 201 || m["shadows"] != nil {
		t.Fatalf("demo_capi from ci: %d %v", st, m)
	}
	if st, m := call("POST", capiPath, "cw", "application/octet-stream", capi); st != 201 || m["source"] != "tenant" {
		t.Fatalf("demo_capi from the tenant: %d %v", st, m)
	}
	capiBody := `{"source":"%s","version":"` + f.Metadata.ExtensionVersion + `"}`
	if st, m := place("tom", "staging", "demo_capi", fmt.Sprintf(capiBody, "publisher:ci")); st != 201 {
		t.Fatalf("demo_capi from ci in staging: %d %v", st, m)
	}
	if st, m := place("tom", "staging", "demo_capi", fmt.Sprintf(capiBody, "tenant")); st != 409 || m["type"] != "urn:kista:problem:source" {
		t.Fatalf("demo_capi from the tenant in staging, under another source's name: %d %v", st, m)
	}
	// the release manager places the version in prod, as staging serves it
	st, m := place("rm", "prod", "loadable_extension_demo", `{"source":"publisher:ci","version":"default-version"}`)
	if st != 201 {
		t.Fatalf("placed in prod: %d %v", st, m)
	}
	hash := m["releases"].([]any)[0].(map[string]any)["body_hash"].(string)
	pemKey := k.pem(t, k.activeKey(t))
	res := newSession(t, b, nil).exec(
		createRepo("p", k.httpURL(), pemKey),
		"INSTALL loadable_extension_demo FROM p",
		"LOAD loadable_extension_demo FROM p",
	)
	mustOK(t, res)
	// a block yanks it: DuckDB cannot install it any more
	if st, m := call("POST", "/api/v1/tenants/acme/blocks", "tom", "application/json",
		[]byte(`{"body_hash":"`+hash+`","reason":"e2e"}`)); st != 201 {
		t.Fatalf("block: %d %v", st, m)
	}
	res = newSession(t, b, nil).exec(
		createRepo("p", k.httpURL(), pemKey),
		"FORCE INSTALL loadable_extension_demo FROM p",
	)
	mustFail(t, res[1], "failed to download") // 401: as missing, to an anonymous client
}

// A grant on an extension group (spec 0017): the pinned DuckDB installs a private member with a
// token whose only grant is on the group, from the request after the name joins it; a grant on the
// group in another channel installs nothing here; a name that leaves the group is refused at the
// next request.
func TestServeGroupGrant(t *testing.T) {
	b := needBuild(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: key}
	k := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	ctx := context.Background()
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + k.addr}
	ten := &tenants.Service{Store: k.st, Authz: authz.ServerAdmin{}, HasDomain: func(d string) bool { return d == "default" }}
	if _, err := ten.CreateChannel(ctx, serveAdmin, "acme", "staging", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.CreatePackageGroup(ctx, serveAdmin, "acme", "demos", ""); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct{ sub, channel string }{{"carol", "prod"}, {"dave", "staging"}} {
		if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|"+g.sub, []string{"install"},
			tenants.GrantOn{Channel: g.channel, PackageGroup: "demos"}); err != nil {
			t.Fatal(err)
		}
	}
	k.release("httpfs", release.AddOptions{})
	k.release("loadable_extension_demo", release.AddOptions{Private: true})
	pemKey := k.pem(t, k.activeKey(t))
	aud := "https://" + k.addr + "/acme"
	install := func(sub string) result {
		res := newSession(t, b, nil).exec(
			createRepo("boot", k.httpURL(), pemKey),
			"INSTALL httpfs FROM boot",
			"LOAD httpfs FROM boot",
			"SET ca_cert_file = "+sqlString(testCA(t).caFile),
			createRepo("r", k.httpsURL(), pemKey),
			"CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(idp.token(t, sub, aud))+", SCOPE "+sqlString(k.httpsURL()+"/")+")",
			"INSTALL loadable_extension_demo FROM r",
		)
		mustOK(t, res[:len(res)-1])
		return res[len(res)-1]
	}
	file := "/loadable_extension_demo.duckdb_extension.gz"
	refused := func(name, sub string) {
		t.Helper()
		mark := k.mark()
		if r := install(sub); r.OK {
			t.Fatalf("%s: installed", name)
		}
		if got := k.statuses(file, mark); len(got) == 0 || got[0] != 404 {
			t.Fatalf("%s: statuses %v", name, got)
		}
	}
	refused("not yet a member", "carol")
	if _, _, err := adm.ChangePackageGroupMembers(ctx, serveAdmin, "acme", "demos", "", []string{"loadable_extension_demo"}, nil); err != nil {
		t.Fatal(err)
	}
	if r := install("carol"); !r.OK {
		t.Fatalf("a member at the next request: %s", r.Error)
	}
	refused("the group in another channel", "dave")
	if _, _, err := adm.ChangePackageGroupMembers(ctx, serveAdmin, "acme", "demos", "", nil, []string{"loadable_extension_demo"}); err != nil {
		t.Fatal(err)
	}
	refused("a name that left the group", "carol")
}
