package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// requested is one request of kista's access log: its path and status.
type requested struct {
	Path   string
	Status int
}

// requests are the requests kista logged since mark whose path starts with prefix.
func (k *kista) requests(prefix string, mark int) []requested {
	k.access.mu.Lock()
	defer k.access.mu.Unlock()
	var out []requested
	for _, line := range strings.Split(k.access.buf.String()[mark:], "\n") {
		var e struct {
			Msg    string `json:"msg"`
			Path   string `json:"path"`
			Status int    `json:"status"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Msg == "request" && strings.HasPrefix(e.Path, prefix) {
			out = append(out, requested{e.Path, e.Status})
		}
	}
	return out
}

// Spec 0051: DuckDB at the pin against a single-tenant server over the short prefix,
// https://<host>/prod, the tenant acme's channel prod: registered, INSTALL and LOAD; a private
// extension with a secret scoped to the short prefix and one scoped to the host; a secret scoped to
// the long prefix sends no token there (401); a licensed extension's licence fetched under the short
// prefix; a bare UPDATE EXTENSIONS going back to it; and the long form answering the same bytes.
func TestShortPrefix(t *testing.T) {
	b := needBuild(t)
	ext, ok := b.extensions["kista_demo"]
	if !ok || ext == "" {
		t.Fatal("kista_demo is not built (make e2e-duckdb)")
	}
	signKey, err := vectors.LoadKey("../internal/license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: idpKey}
	k := startKistaOpts(t, b, kistaOpts{verifier: &auth.Verifier{Fetch: idp}, licensed: true, single: true})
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
	k.release("demo_capi", release.AddOptions{})
	k.release("loadable_extension_demo", release.AddOptions{Private: true})
	if st := k.publish(t, "kista_demo", k.publisherKey(t, "ci")); st != 201 {
		t.Fatalf("the licensed extension's publication: %d", st)
	}
	now := time.Now().Unix()
	lic := vectors.Sign(signKey, vectors.Header(signKey), fmt.Sprintf(`{"v":1,"iss":"https://issuer.example","jti":"lic-short","sub":"acme",`+
		`"holder":"Acme Test","ext":"kista_demo","plan":"pro","limits":{"max_attached_sources":5},"iat":%d,"exp":%d}`, now-60, now+30*86400))
	if _, err := k.licenses.Import(ctx, serveAdmin, "acme", "", ownLabel, lic, licenses.Create); err != nil {
		t.Fatal(err)
	}
	pemKey := k.pem(t, k.activeKey(t))
	token := idp.token(t, "alice", "api://kista-acme")
	base := "https://" + k.addr
	short, long := base+"/prod", base+"/acme/prod"
	secret := func(scope string) string {
		return "CREATE SECRET s (TYPE http, BEARER_TOKEN " + sqlString(token) + ", SCOPE " + sqlString(scope) + ")"
	}
	// boot reads httpfs over plain http at the short prefix; r is the short https prefix, its keys
	// from .well-known
	boot := []string{
		createRepo("boot", "http://"+k.addr+"/prod", pemKey),
		"INSTALL httpfs FROM boot",
		"LOAD httpfs FROM boot",
		"SET GLOBAL ca_cert_file = " + sqlString(testCA(t).caFile),
		createRepo("r", short),
	}
	// every session keeps its repositories in a directory of its own, not the caller's ~/.duckdb
	session := func(t *testing.T, opts map[string]string) *session {
		t.Helper()
		o := map[string]string{"extension_repository_directory": t.TempDir()}
		for k, v := range opts {
			o[k] = v
		}
		return newSession(t, b, o)
	}

	t.Run("register, install and load", func(t *testing.T) {
		mark := k.mark()
		res := session(t, nil).exec(append(boot, "INSTALL demo_capi FROM r", "LOAD demo_capi FROM r",
			"SELECT prefix FROM duckdb_extension_repositories() WHERE repository_name = 'r'")...)
		mustOK(t, res)
		if got := res[len(res)-1].Rows; len(got) != 1 || got[0][0] != short {
			t.Fatalf("the repository: %v", got)
		}
		if got := k.requests("/prod/.well-known/", mark); len(got) == 0 || got[0].Status != 200 {
			t.Fatalf("the keys at the short prefix: %v", got)
		}
		if got := k.requests("/prod/"+b.versionDir+"/", mark); len(got) == 0 {
			t.Fatalf("no install at the short prefix: %v", k.requests("/", mark))
		}
	})

	private := func(t *testing.T, scope string) (result, []requested) {
		t.Helper()
		mark := k.mark()
		res := session(t, nil).exec(append(boot, secret(scope), "INSTALL loadable_extension_demo FROM r")...)
		mustOK(t, res[:len(res)-1])
		return res[len(res)-1], k.requests("/prod/"+b.versionDir+"/"+b.platform+"/loadable_extension_demo", mark)
	}
	for _, scope := range []string{short + "/", base + "/"} {
		t.Run("a private extension, the secret scoped to "+strings.TrimPrefix(scope, base), func(t *testing.T) {
			r, qs := private(t, scope)
			if !r.OK || len(qs) == 0 {
				t.Fatalf("%s: %v", r.Error, qs)
			}
			for _, q := range qs {
				if q.Status != 200 && q.Status != 206 {
					t.Fatalf("with the token: %v", qs)
				}
			}
		})
	}
	t.Run("a secret scoped to the long prefix sends no token at the short one", func(t *testing.T) {
		r, qs := private(t, long+"/")
		if r.OK || len(qs) == 0 || qs[0].Status != 401 {
			t.Fatalf("installed %v: %v", r.OK, qs)
		}
	})

	t.Run("a licensed extension's licence", func(t *testing.T) {
		mark := k.mark()
		res := session(t, nil).exec(append(boot, secret(short+"/"), "INSTALL kista_demo FROM r", "LOAD kista_demo FROM r",
			"SELECT status, plan, source FROM kista_demo_license()")...)
		mustOK(t, res)
		if got := res[len(res)-1].Rows; len(got) != 1 || got[0][0] != "valid" || got[0][1] != "pro" || got[0][2] != "repository" {
			t.Fatalf("the licence: %v", got)
		}
		if got := k.requests("/prod/-/licenses/kista_demo", mark); len(got) != 1 || got[0].Status != 200 {
			t.Fatalf("the licence fetched at the short prefix: %v", got)
		}
	})

	t.Run("UPDATE EXTENSIONS", func(t *testing.T) {
		opts := map[string]string{"extension_directory": t.TempDir(), "extension_repository_directory": t.TempDir()}
		mustOK(t, session(t, opts).exec(append(boot, "INSTALL demo_capi FROM r")...))
		mark := k.mark()
		res := session(t, opts).exec("LOAD httpfs FROM boot", "SET GLOBAL ca_cert_file = "+sqlString(testCA(t).caFile),
			"UPDATE EXTENSIONS")
		mustOK(t, res)
		rows := map[string][]any{}
		for _, row := range res[2].Rows {
			rows[row[0].(string)] = row
		}
		if row := rows["demo_capi"]; row == nil || row[1] != "r" || row[2] != "NO_UPDATE_AVAILABLE" {
			t.Fatalf("UPDATE EXTENSIONS: %v", res[2].Rows)
		}
		if got := k.requests("/prod/"+b.versionDir+"/"+b.platform+"/demo_capi", mark); len(got) == 0 {
			t.Fatalf("the update did not go back to the short prefix: %v", k.requests("/", mark))
		}
	})

	t.Run("the long form answers the same bytes", func(t *testing.T) {
		pool := x509.NewCertPool()
		caPEM, _ := os.ReadFile(testCA(t).caFile)
		pool.AppendCertsFromPEM(caPEM)
		hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
		get := func(url string) (int, string, []byte) {
			req, _ := http.NewRequest("GET", url, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, resp.Header.Get("ETag"), body
		}
		for _, rest := range []string{"/.well-known/duckdb-extension-repo.json", b.flatPath("loadable_extension_demo") + ".gz",
			b.flatPath("demo_capi") + ".gz", "/-/licenses/kista_demo", "/-/index.info.json"} {
			sc, se, sb := get(short + rest)
			lc, le, lb := get(long + rest)
			if sc != 200 || sc != lc || se != le || string(sb) != string(lb) {
				t.Errorf("%s: the short form %d %s (%d bytes), the long form %d %s (%d bytes)", rest, sc, se, len(sb), lc, le, len(lb))
			}
		}
	})
}
