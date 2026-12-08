package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"golang.org/x/crypto/ssh"
)

// ownLabel is acme's own source as answers and callers name it (spec 0053 phase 5a-3: what its keys
// publish, and its administrators' adds).
const ownLabel = "tenant:acme"

// publisherKey adds a publisher key to acme, titled title, and returns it (spec 0023; spec 0053
// phase 5a-3: the tenant's key, holding no grant: it publishes any name as the tenant, and its
// publications record their builds' licence keys for the tenant's own source).
func (k *kista) publisherKey(t *testing.T, title string) ssh.Signer {
	t.Helper()
	key := publisherSigner(t)
	k.addPublisherKey(t, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey())))+" "+title)
	return key
}

// addPublisherKey registers an OpenSSH line as one of acme's publisher keys, expiring in a day.
func (k *kista) addPublisherKey(t *testing.T, line string) {
	t.Helper()
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}}
	if _, err := adm.AddPublisherKey(context.Background(), serveAdmin, "acme", line, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// publisherSigner is a new Ed25519 publisher key.
func publisherSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, pk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(pk)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// authorizedKey is a key's OpenSSH line, as ssh-keygen writes it in the .pub file.
func authorizedKey(s ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) + " e2e"
}

// signRequest signs a request as a publisher does (spec 0023): its method, path and query as sent,
// and its body.
func signRequest(t *testing.T, req *http.Request, s ssh.Signer, body []byte) {
	t.Helper()
	st := auth.NewStatement(req.Method, req.URL.RequestURI(), body, time.Now())
	sig, err := auth.SignStatement(s, st)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(auth.StatementHeader, base64.StdEncoding.EncodeToString(st))
	req.Header.Set(auth.SignatureHeader, base64.StdEncoding.EncodeToString(sig))
}

// publish posts a built extension into acme's catalogue (spec 0008; spec 0053 phase 4d: the one
// publication route), signed with one of acme's publisher keys (spec 0023), private, and places it
// in prod by hand, as its publication on prod's route did: the catalogue's answer when it refused, else the
// placement's (201, 200 for one made before, 409 for a name prod serves from another source).
func (k *kista) publish(t *testing.T, name string, key ssh.Signer) int {
	t.Helper()
	return k.publishPlaced(t, name, key, nil)
}

// publishPlaced is publish with the publication's extra parameters.
func (k *kista) publishPlaced(t *testing.T, name string, key ssh.Signer, extra url.Values) int {
	t.Helper()
	st, body := k.publishAnswer(t, "acme", "catalogue/extensions/"+name+"/builds", k.b.extensions[name], key, extra)
	if st != 201 && st != 200 {
		return st
	}
	var b struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(body, &b); err != nil || b.Source == "" {
		t.Fatalf("the publication's answer: %s %v", body, err)
	}
	_, existed, err := k.rel.Place(context.Background(), serveAdmin, "acme", "prod", name, release.PlaceOptions{Source: b.Source,
		Version: footerOf(t, k.b.extensions[name]).ExtensionVersion})
	switch {
	case errors.Is(err, release.ErrOtherSource):
		return 409
	case err != nil:
		t.Fatalf("placing %s in prod: %v", name, err)
	case existed:
		return 200
	}
	return 201
}

// footerOf is an extension file's metadata.
func footerOf(t *testing.T, path string) extfile.Metadata {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ef, err := extfile.Open(bytes.NewReader(data), int64(len(data)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	return ef.Metadata
}

// publishTo posts a built extension to a publication route under acme (route: the path after
// /api/v1/tenants/acme/), signed with one of acme's publisher keys, with its version and platform and the
// extra parameters, and returns the answer's status.
func (k *kista) publishTo(t *testing.T, route, name string, key ssh.Signer, extra url.Values) int {
	t.Helper()
	return k.publishFile(t, route, k.b.extensions[name], key, extra)
}

// publishFile is publishTo with an extension file (withVersion's copy of a built one).
func (k *kista) publishFile(t *testing.T, route, path string, key ssh.Signer, extra url.Values) int {
	t.Helper()
	return k.publishFileIn(t, "acme", route, path, key, extra)
}

// publishFileIn is publishFile into another tenant (route: the path after /api/v1/tenants/<tenant>/).
func (k *kista) publishFileIn(t *testing.T, tenant, route, path string, key ssh.Signer, extra url.Values) int {
	t.Helper()
	st, _ := k.publishAnswer(t, tenant, route, path, key, extra)
	return st
}

// publishAnswer is publishFileIn answering the body too.
func (k *kista) publishAnswer(t *testing.T, tenant, route, path string, key ssh.Signer, extra url.Values) (int, []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ef, err := extfile.Open(bytes.NewReader(data), int64(len(data)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"version": {ef.Metadata.ExtensionVersion}, "platform": {ef.Metadata.Platform}}
	for p, vs := range extra {
		q[p] = vs
	}
	req, err := http.NewRequest("POST", "https://"+k.addr+"/api/v1/tenants/"+tenant+"/"+route+"?"+q.Encode(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	signRequest(t, req, key, data)
	pool := x509.NewCertPool()
	caPEM, _ := os.ReadFile(testCA(t).caFile)
	pool.AppendCertsFromPEM(caPEM)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Logf("publish %s to %s: %d %s", filepath.Base(path), route, resp.StatusCode, b)
	}
	return resp.StatusCode, b
}

// Spec 0023: the publishing page's commands, run as written against kista with OpenSSH and curl:
// whoami, then a publication into the catalogue (spec 0053 phase 4c: the developer kit's route),
// both signed with ssh-keygen with one of the tenant's keys; prod follows the tenant's own source
// (spec 0053 phase 5a-3), so its answer says prod placed it.
// Skipped without bash, ssh-keygen or curl.
func TestPublishRecipe(t *testing.T) {
	b := needBuild(t)
	for _, tool := range []string{"bash", "ssh-keygen", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	k := startKista(t, b)
	dir := t.TempDir()
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "e2e", "-f", filepath.Join(dir, "key")).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	pub, err := os.ReadFile(filepath.Join(dir, "key.pub"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	k.addPublisherKey(t, string(pub))
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "acme", "prod", ownLabel, ""); err != nil {
		t.Fatal(err)
	}
	// the page's block, pointed at this kista and the demo
	page, err := os.ReadFile("../website/docs/publishing.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(page), "### Publishing from CI")
	if ok {
		_, rest, ok = strings.Cut(rest, "```bash\n")
	}
	script, _, _ := strings.Cut(rest, "```")
	if !ok || script == "" {
		t.Fatal("no bash block under Publishing from CI")
	}
	data, err := os.ReadFile(k.b.extensions["kista_demo"])
	if err != nil {
		t.Fatal(err)
	}
	ef, err := extfile.Open(bytes.NewReader(data), int64(len(data)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{
		{"https://kista.example.com", "https://" + k.addr},
		{"build/release/extension/acl/acl.duckdb_extension", k.b.extensions["kista_demo"]},
		{"/catalogue/extensions/acl/builds?version=1.4.0&platform=linux_amd64",
			"/catalogue/extensions/kista_demo/builds?version=" + ef.Metadata.ExtensionVersion + "&platform=" + ef.Metadata.Platform},
	} {
		if !strings.Contains(script, r[0]) {
			t.Fatalf("the page's block no longer has %q", r[0])
		}
		script = strings.ReplaceAll(script, r[0], r[1])
	}
	cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "KISTA_PUBLISHER_KEY_FILE="+filepath.Join(dir, "key"), "CURL_CA_BUNDLE="+testCA(t).caFile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the page's commands: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"source":"tenant:acme"`) || !strings.Contains(string(out), `"origin":"publication"`) ||
		!strings.Contains(string(out), `"placed":[{"channel":"prod","state":"active"}]`) {
		t.Fatalf("whoami and the publication: %s", out)
	}
}
