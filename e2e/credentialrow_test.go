package e2e

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// purposeFiles opens a key file for any purpose, as a key source opens a key made for it: the
// server's client key is never opened without its purpose (keys.PurposeOpener).
type purposeFiles struct{ signer.Resolver }

func (p purposeFiles) OpenPurpose(ctx context.Context, ref, _ string) (signer.Signer, error) {
	return p.Open(ctx, ref)
}

// tokenEndpoint is a bench OAuth 2.0 token endpoint taking private_key_jwt (RFC 7523) for the
// client_credentials grant: the client's registered public key verifies the assertion, whose iss and
// sub are the client id and whose aud is the endpoint's URL; it answers a token of the source's
// issuer for the principal the source grants install.
type tokenEndpoint struct {
	srv      *httptest.Server
	clientID string
	token    string
	mu       sync.Mutex
	key      *rsa.PublicKey // the client's registered key
	issued   int
	refused  []string
}

func newTokenEndpoint(t *testing.T, clientID, token string) *tokenEndpoint {
	t.Helper()
	te := &tokenEndpoint{clientID: clientID, token: token}
	te.srv = httptest.NewUnstartedServer(http.HandlerFunc(te.serve))
	te.srv.TLS = &tls.Config{Certificates: []tls.Certificate{testCA(t).leaf}}
	te.srv.StartTLS()
	t.Cleanup(te.srv.Close)
	return te
}

func (te *tokenEndpoint) url() string {
	_, port, _ := net.SplitHostPort(te.srv.Listener.Addr().String())
	return "https://localhost:" + port + "/oauth2/token"
}

// register registers a client's public key, in place of any before it.
func (te *tokenEndpoint) register(pub *rsa.PublicKey) {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.key = pub
}

func (te *tokenEndpoint) serve(w http.ResponseWriter, r *http.Request) {
	te.mu.Lock()
	defer te.mu.Unlock()
	refuse := func(why string) {
		te.refused = append(te.refused, why)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
	}
	if r.Method != http.MethodPost || r.PostFormValue("grant_type") != "client_credentials" || r.PostFormValue("client_id") != te.clientID ||
		r.PostFormValue("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		refuse("the request")
		return
	}
	parts := strings.Split(r.PostFormValue("client_assertion"), ".")
	if len(parts) != 3 || te.key == nil {
		refuse("no assertion, or no key registered")
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(te.key, crypto.SHA256, h[:], sig) != nil {
		refuse("the signature")
		return
	}
	var hdr map[string]string
	var cl struct {
		Iss, Sub, Aud string
		Exp           int64
	}
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if json.Unmarshal(hb, &hdr) != nil || json.Unmarshal(cb, &cl) != nil || hdr["alg"] != "RS256" || cl.Iss != te.clientID ||
		cl.Sub != te.clientID || cl.Aud != "https://"+r.Host+r.URL.Path || cl.Exp <= time.Now().Unix() {
		refuse("the claims")
		return
	}
	te.issued++
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": te.token, "token_type": "Bearer", "expires_in": 300})
}

func (te *tokenEndpoint) counts() (int, []string) {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.issued, append([]string(nil), te.refused...)
}

// Spec 0049's end-to-end case (spec 0053 phase 5c-6, P52), in-process and hermetic: the bootstrap
// makes a credential row, signed by the server's client key (upstreams.client_key), and an upstream
// of another kista's private channel naming it; the upstream's first run asks the bench token
// endpoint for a token with the client key's private_key_jwt assertion, fetches the private release
// with it, and DuckDB at the pin installs and loads it from the mirror (the row allows public
// releases, so the mirror's is public). The endpoint's registered key is read from the client key's
// file, not from kista; a first run with another key registered there is refused, with no cell
// (the coordinator's review: the negative control).
func TestUpstreamCredentialRow(t *testing.T) {
	b := needBuild(t)
	ctx := context.Background()
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: idpKey}
	// the source: a private release of acme's prod, installed by the principal the token names
	src := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	adm := &tenants.AuthAdmin{Store: src.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + src.addr}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if err := adm.AddAudience(ctx, serveAdmin, "acme", "api://kista-acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|mirror", []string{"install"}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}
	src.release("loadable_extension_demo", release.AddOptions{Private: true})
	te := newTokenEndpoint(t, "kista-mirror", idp.token(t, "mirror", "api://kista-acme"))

	// the mirror: its client key, and the egress that reaches the source and the token endpoint
	dst := startKista(t, b)
	if err := signer.GenerateKeyFile(filepath.Join(dst.keyDir, "client.pem")); err != nil {
		t.Fatal(err)
	}
	cks := &keys.Service{Store: dst.st, Signers: purposeFiles{signer.Resolver{FileDir: dst.keyDir, AllowFile: true}}, Authz: authz.ServerAdmin{},
		Client: keys.NewServerClientKey("file:client.pem")}
	if _, err := cks.OpenClientKey(ctx); err != nil { // as a start does (app.StartCredentials)
		t.Fatal(err)
	}
	// the client key's public key, read from its file as an operator hands it to the provider
	sg, err := signer.Resolver{FileDir: dst.keyDir, AllowFile: true}.Open(ctx, "file:client.pem")
	if err != nil {
		t.Fatal(err)
	}
	clientPub := sg.Public()
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	te.register(&other.PublicKey) // first another key: the negative control
	var ports []uint16
	for _, a := range []string{src.addr, te.srv.Listener.Addr().String()} {
		_, port, _ := net.SplitHostPort(a)
		p, _ := strconv.Atoi(port)
		ports = append(ports, uint16(p))
	}
	eg, err := egress.New(egress.Config{OwnHost: "127.0.0.1", CAFile: testCA(t).caFile,
		Allow: []egress.Allow{{Prefix: netip.MustParsePrefix("127.0.0.1/32"), Ports: ports}, {Prefix: netip.MustParsePrefix("::1/128"), Ports: ports}}})
	if err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.DiscardHandler)
	// the rows' clock, moved past a failure's 30 seconds after the negative control: no real wait
	var skew atomic.Int64
	rows := &credential.Rows{Store: dst.st, Post: eg, Hosts: eg, Keys: cks, Log: discard,
		Now: func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }}
	resolver := &credential.Resolver{Rows: rows}
	dst.rel.MayPublish = resolver.MayPublish // as serve wires it: a row's allow_public decides
	creds := &credential.Service{Store: dst.st, Authz: authz.ServerAdmin{}, ClientKey: cks.ClientKeyConfigured, Hosts: eg, Rows: rows, Log: discard}
	up := &upstream.Service{Store: dst.st, Releases: dst.rel, Blob: dst.blob, Fetch: eg, Authz: authz.ServerAdmin{}, Credentials: resolver,
		MaxBody: 256 << 20, MaxIngests: 2, TempDir: t.TempDir(), Log: discard, Config: upstream.Config{Interval: 6 * time.Hour}}

	// the section: the row, the upstream naming it, prod following it
	_, port, _ := net.SplitHostPort(src.addr)
	key := dst.activeKey(t)
	section := config.Bootstrap{
		Tenant: config.BootstrapTenant{Name: "acme"},
		Channels: []config.BootstrapChannel{{Name: "prod", Kind: store.ChannelSigned, Versions: []string{b.versionDir}, Key: key.SignerRef,
			Follows: []config.BootstrapFollow{{Source: "upstream:src"}}}},
		Credentials: []config.BootstrapCredential{{Name: "src", Prefix: "https://localhost:" + port + "/acme/", TokenURL: te.url(),
			ClientID: "kista-mirror", AllowPublic: true}},
		Upstreams: []config.BootstrapUpstream{{Name: "src", Kind: store.UpstreamRepo, Prefix: "https://localhost:" + port + "/acme/prod",
			Keys: []string{src.activeKey(t).Fingerprint}, Platforms: []string{b.platform}, Visibility: store.Public, Credential: "src",
			Extensions: []config.BootstrapUpstreamEntry{{Name: "loadable_extension_demo"}}}},
	}
	d := bootstrap.Deps{Store: dst.st, Tenants: dst.ten, Auth: &tenants.AuthAdmin{Store: dst.st, Authz: authz.ServerAdmin{}},
		Keys: dst.keys, Upstreams: up, Releases: dst.rel, Credentials: creds, Log: discard}
	// the tenant exists (startKista made it): adopted, as kista admin bootstrap -adopt
	res, err := bootstrap.Run(ctx, d, section, bootstrap.Options{Actor: authz.Bootstrap, Holder: "e2e", Adopt: true, Retry: time.Minute})
	if err != nil || !res.Applied {
		t.Fatalf("the bootstrap: %+v %v", res, err)
	}
	if n, _ := te.counts(); n != 0 {
		t.Fatalf("the bootstrap asked for %d tokens: the plan reads the source's public .well-known only", n)
	}
	row, err := dst.st.GetCredential(ctx, "src")
	if err != nil || row.TokenURL != te.url() || !row.AllowPublic || row.CreatedBy != "system:bootstrap" {
		t.Fatalf("the row: %+v %v", row, err)
	}

	// the first run, another key registered at the endpoint: the client refused, no token, no cell
	(&upstream.Runner{Service: up, Holder: "e2e", Log: discard}).Once(ctx)
	cells, err := up.Cells(ctx, serveAdmin, "src", "", [3]string{}, 10)
	if err != nil || len(cells) != 0 {
		t.Fatalf("a run of a refused client: %+v %v", cells, err)
	}
	if n, refused := te.counts(); n != 0 || len(refused) == 0 || refused[0] != "the signature" {
		t.Fatalf("the token endpoint: %d tokens issued, refused %v", n, refused)
	}
	if u, err := up.Get(ctx, serveAdmin, "src"); err != nil || !strings.Contains(u.LastRun, "the client is refused") {
		t.Fatalf("the refused run: %+v %v", u.LastRun, err)
	}

	// the client key registered: the next run's token, the private release fetched with it, re-signed
	// and public in prod
	te.register(clientPub)
	skew.Store(int64(time.Minute))
	syncUpstream(ctx, t, dst, up, "src")
	cells, err = up.Cells(ctx, serveAdmin, "src", "", [3]string{}, 10)
	if err != nil || len(cells) != 1 || cells[0].Outcome != store.CellLanded {
		t.Fatalf("the run: %+v %v", cells, err)
	}
	if n, _ := te.counts(); n == 0 {
		t.Fatal("no token issued")
	}
	rels, err := dst.rel.List(ctx, serveAdmin, "acme", "prod", "loadable_extension_demo")
	if err != nil || len(rels) != 1 || rels[0].Origin != store.OriginUpstream || rels[0].Visibility != store.Public {
		t.Fatalf("the mirrored release: %+v %v", rels, err)
	}
	mustOK(t, newSession(t, b, nil).exec(
		createRepo("m", dst.httpURL(), dst.pem(t, key)),
		"INSTALL loadable_extension_demo FROM m",
		"LOAD loadable_extension_demo FROM m",
	))
}
