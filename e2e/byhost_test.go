package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"os"
	"path/filepath"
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

// Spec 0051, the spike: what DuckDB v2.0.1 does with a repository registered by its host, on the
// harness of byhost_harness_test.go. The host's file is the harness's (kista serves none yet) and
// names a real channel of a kista the test starts, under the same host. Every statement and its
// exact answer is in the test's log (go test -v); the assertions hold what DuckDB was seen to do,
// and say where that is not what spec 0051 expected.
func TestByHost(t *testing.T) {
	b := needBuild(t)
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: idpKey}
	k := startKistaLicensed(t, b, &auth.Verifier{Fetch: idp}, true)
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
	token := idp.token(t, "alice", "api://kista-acme")
	k.release("httpfs", release.AddOptions{})
	k.release("loadable_extension_demo", release.AddOptions{})
	k.release("demo_capi", release.AddOptions{Private: true})
	// kista_demo, the SDK's licensed test extension, from a publisher marked as a source of licence
	// keys, and a licence for it (as TestSDKLicense)
	if st := k.publish(t, "kista_demo", k.publisherKey(t, "ci", true)); st != 201 {
		t.Fatalf("publishing kista_demo: %d", st)
	}
	signKey, err := vectors.LoadKey("../internal/license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	lic := vectors.Sign(signKey, vectors.Header(signKey), fmt.Sprintf(`{"v":1,"iss":"https://issuer.example","jti":"lic-pro","sub":"acme",`+
		`"holder":"Acme Test","ext":"kista_demo","plan":"pro","limits":{"max_attached_sources":5},"iat":%d,"exp":%d}`, now-60, now+30*86400))
	if _, err := k.licenses.Import(ctx, serveAdmin, "acme", "", "publisher:ci", lic, licenses.Create); err != nil {
		t.Fatal(err)
	}
	active := k.activeKey(t)
	pemKey := k.pem(t, active)

	bh := newByHost(t, k.addr)
	const hostFilePath = "/.well-known/duckdb-extension-repo.json"
	prefix := "https://" + byHostName + "/acme/prod"
	hostFile := `{"version":1,"repository_url":"` + prefix + `"}`
	bh.serveHostFile(hostFile)
	create := "CREATE EXTENSION REPOSITORY " + byHostName
	secret := func(scope string) string {
		return "CREATE SECRET s (TYPE http, BEARER_TOKEN " + sqlString(token) + ", SCOPE " + sqlString(scope) + ")"
	}
	flat := func(name string) string { return "/acme/prod" + b.flatPath(name) + ".gz" }
	installedDir := func(c *byHostClient) string {
		return filepath.Join(c.extDir, b.versionDir, b.platform, "repositories", byHostName)
	}
	// with returns the requests whose path is path
	with := func(qs []frontRequest, path string) []frontRequest {
		var out []frontRequest
		for _, q := range qs {
			if q.Path == path {
				out = append(out, q)
			}
		}
		return out
	}

	// Cases 1 and 2 of the spec's list: under the default setting, with no opt-in, the host is
	// registered, and an extension installs and loads from it.
	t.Run("register, install and load", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		mark := bh.mark()
		res := c.run(
			"SELECT current_setting('allow_extension_repositories')",
			// the default refuses a prefix, the host's own channel included
			"CREATE EXTENSION REPOSITORY byprefix WITH PREFIX "+sqlString(prefix)+" USING PUBLIC KEY "+sqlString(pemKey),
			create,
			"SELECT repository_name, prefix, type, host, key_fingerprints::VARCHAR AS fingerprints FROM duckdb_extension_repositories() WHERE repository_name = "+sqlString(byHostName),
			"INSTALL loadable_extension_demo FROM "+byHostName,
			"LOAD loadable_extension_demo FROM "+byHostName,
			"SELECT test_alias_hello()",
			"SELECT install_mode, installed_from, install_path FROM duckdb_extensions() WHERE extension_name = 'loadable_extension_demo' AND installed",
		)
		qs := bh.logRequests(mark)
		if got := res[0].Rows[0][0]; got != "hosts" {
			t.Fatalf("the default allow_extension_repositories is %v, want hosts", got)
		}
		mustFail(t, res[1], "allow_extension_repositories")
		mustOK(t, res[2:])
		// the statement answers name, prefix and fingerprints (a list, which the runner's C API
		// rendering leaves empty: the fingerprints are read from the table function below)
		if got := strings.Join(res[2].Columns, ","); got != "repository_name,prefix,key_fingerprints" {
			t.Fatalf("the statement's columns: %s", got)
		}
		if row := res[2].Rows[0]; row[0] != byHostName || row[1] != prefix {
			t.Fatalf("the statement's row: %v", row)
		}
		if column(t, res[3], "prefix") != prefix || column(t, res[3], "host") != byHostName || column(t, res[3], "type") != "USER_PROVIDED" ||
			column(t, res[3], "fingerprints") != "['"+active.Fingerprint+"']" {
			t.Fatalf("duckdb_extension_repositories(): %v, want prefix %s, host %s and kista's key %s", res[3].Rows, prefix, byHostName, active.Fingerprint)
		}
		if res[6].Rows[0][0] != "Hello Alias!" {
			t.Fatalf("the loaded extension: %v", res[6].Rows)
		}
		// the install is recorded under the host's name, in repositories/<host>/
		path := filepath.Join(installedDir(c), "loadable_extension_demo.duckdb_extension")
		if row := res[7].Rows[0]; row[0] != "REPOSITORY" || row[1] != byHostName || !sameFile(row[2].(string), path) {
			t.Fatalf("duckdb_extensions(): %v, want it from %s at %s", row, byHostName, path)
		}
		// and its .info records the prefix the host's file named: what the SDK builds the licence
		// URL from
		info, err := os.ReadFile(path + ".info")
		if err != nil || !bytes.Contains(info, []byte(prefix)) || bytes.Contains(info, []byte(k.addr)) {
			t.Fatalf("the install's .info does not record %s (or names kista's own address): %q %v", prefix, info, err)
		}
		// the requests: the host's file once, a GET with no HEAD; then the prefix's keys; then the
		// install. Every one for the host's name, through the proxy's tunnel.
		if len(qs) < 3 || qs[0].Method != "GET" || qs[0].Path != hostFilePath || qs[0].Status != 200 ||
			qs[1].Method != "GET" || qs[1].Path != "/acme/prod"+hostFilePath || qs[1].Status != 200 {
			t.Fatalf("the registration's requests: %v", qs)
		}
		if n := len(with(qs, hostFilePath)); n != 1 {
			t.Fatalf("the host's file was read %d times", n)
		}
		if got := with(qs, flat("loadable_extension_demo")); len(got) == 0 || got[len(got)-1].Method != "GET" {
			t.Fatalf("the install's requests: %v", qs)
		}
		for _, q := range qs {
			if q.Host != byHostName || q.Auth != "" {
				t.Fatalf("a request for another host, or with a token nobody gave: %+v", q)
			}
		}
		for _, p := range bh.proxied() {
			if p != "CONNECT "+byHostName+":443" {
				t.Fatalf("the proxy was asked for %q", p)
			}
		}

		// what DuckDB keeps: <name>.duckdb_extension.repo.json with the host beside the prefix
		stored, err := os.ReadFile(filepath.Join(c.opts["extension_repository_directory"], byHostName+".duckdb_extension.repo.json"))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("stored repository file: %s", stored)
		for _, want := range []string{`"host"`, byHostName, prefix, `"public_keys"`, `"version"`} {
			if !bytes.Contains(stored, []byte(want)) {
				t.Fatalf("the stored repository has no %s: %s", want, stored)
			}
		}

		// a later process, with no httpfs, no proxy and no CA: the host is not read again. The
		// repository is there, IF NOT EXISTS answers from the file, a plain CREATE is refused before
		// any request, and the extension loads.
		mark = bh.mark()
		res = c.bare(
			"CREATE EXTENSION REPOSITORY IF NOT EXISTS "+byHostName,
			create,
			"LOAD loadable_extension_demo FROM "+byHostName,
			"SELECT test_alias_hello()",
		)
		mustOK(t, res[:1])
		if row := res[0].Rows[0]; row[0] != byHostName || row[1] != prefix {
			t.Fatalf("IF NOT EXISTS: %v", row)
		}
		mustFail(t, res[1], "already exists")
		mustOK(t, res[2:])
		if qs := bh.logRequests(mark); len(qs) != 0 {
			t.Fatalf("requests of a later process: %v", qs)
		}

		// OR REPLACE resolves the host again; when that fails, the stored repository stays
		mark = bh.mark()
		mustOK(t, c.run("CREATE OR REPLACE EXTENSION REPOSITORY "+byHostName))
		if qs := bh.logRequests(mark); len(with(qs, hostFilePath)) != 1 || len(with(qs, "/acme/prod"+hostFilePath)) != 1 {
			t.Fatalf("OR REPLACE: %v", qs)
		}
		bh.answerHostFile(nil)
		defer bh.serveHostFile(hostFile)
		res = c.run(
			"CREATE OR REPLACE EXTENSION REPOSITORY "+byHostName,
			"SELECT prefix FROM duckdb_extension_repositories() WHERE repository_name = "+sqlString(byHostName),
			"LOAD loadable_extension_demo FROM "+byHostName,
		)
		if res[0].OK {
			t.Fatal("OR REPLACE succeeded without the host's file")
		}
		mustOK(t, res[1:])
		if len(res[1].Rows) != 1 || res[1].Rows[0][0] != prefix {
			t.Fatalf("after a failed OR REPLACE: %v", res[1].Rows)
		}
	})

	// What refuses a registration. Case 5 of the spec's list (no host's file) and case 7 (no
	// httpfs) are here; the messages are DuckDB's, held as seen.
	t.Run("refused", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		defer bh.serveHostFile(hostFile)
		refused := func(name string, a *hostFileAnswer, want string) {
			t.Helper()
			bh.answerHostFile(a)
			mark := bh.mark()
			res := c.run(create)
			qs := bh.logRequests(mark)
			if res[0].OK {
				t.Fatalf("%s: registered", name)
			}
			if !strings.Contains(strings.ToLower(res[0].Error), strings.ToLower(want)) {
				t.Errorf("%s: %q, expected it to say %q", name, res[0].Error, want)
			}
			if len(with(qs, "/acme/prod"+hostFilePath)) != 0 {
				t.Errorf("%s: the keys were asked for: %v", name, qs)
			}
		}
		// no file: one GET, a 404 is not retried, and the message names the way out
		bh.answerHostFile(nil)
		mark := bh.mark()
		res := c.run(create)
		if res[0].OK || !strings.Contains(res[0].Error, "HTTP 404") || !strings.Contains(res[0].Error, "WITH PREFIX") {
			t.Fatalf("no host's file: %+v", res[0])
		}
		if qs := bh.logRequests(mark); len(qs) != 1 || qs[0].Method != "GET" {
			t.Fatalf("no host's file: %v", qs)
		}
		refused("version 2", &hostFileAnswer{status: 200, body: `{"version":2,"repository_url":"` + prefix + `"}`}, "version")
		refused("no version", &hostFileAnswer{status: 200, body: `{"repository_url":"` + prefix + `"}`}, "version")
		refused("an http repository_url", &hostFileAnswer{status: 200, body: `{"version":1,"repository_url":"http://` + byHostName + `/acme/prod"}`}, "https")
		refused("no repository_url", &hostFileAnswer{status: 200, body: `{"version":1,"signature_keys":[` + fmt.Sprintf("%q", pemKey) + `]}`}, "repository_url")
		refused("over 64 KiB", &hostFileAnswer{status: 200, body: hostFile + strings.Repeat(" ", 64<<10)}, "larger than the 65536 bytes")
		bh.serveHostFile(hostFile)

		mark = bh.mark()
		res = c.run(
			// a key in the statement with a host: the keys are the repository's. The grammar has no
			// such statement, so it is a syntax error before the manager's own refusal
			create+" USING PUBLIC KEY "+sqlString(pemKey),
			// names that are no host: nothing is asked
			"CREATE EXTENSION REPOSITORY kista.localhost",
			"CREATE EXTENSION REPOSITORY localhost",
			"CREATE EXTENSION REPOSITORY kista",
			// a secret that switches verification off for the URL refuses the statement
			"CREATE SECRET nossl (TYPE http, VERIFY_SSL false, SCOPE 'https://"+byHostName+"/')",
			create,
			"SELECT count(*) FROM duckdb_extension_repositories() WHERE repository_name = "+sqlString(byHostName),
		)
		mustFail(t, res[0], "Parser Error")
		mustFail(t, res[1], "WITH PREFIX")
		mustFail(t, res[2], "WITH PREFIX")
		mustFail(t, res[3], "WITH PREFIX")
		mustOK(t, res[4:5])
		mustFail(t, res[5], "verif")
		if res[6].Rows[0][0] != "0" {
			t.Fatalf("a refused registration left a repository: %v", res[6].Rows)
		}
		if qs := bh.logRequests(mark); len(qs) != 0 {
			t.Fatalf("requests of refused statements: %v", qs)
		}

		// without httpfs (and no autoload) the statement fails before any request
		mark = bh.mark()
		res = c.bare(create)
		mustFail(t, res[0], "Missing Extension Error")
		mustFail(t, res[0], "httpfs")
		if qs := bh.logRequests(mark); len(qs) != 0 {
			t.Fatalf("requests without httpfs: %v", qs)
		}
	})

	// The host's file may redirect; DuckDB follows it (kista will send none).
	t.Run("a redirected host's file", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		defer bh.serveHostFile(hostFile)
		bh.answerHostFile(&hostFileAnswer{status: 302, header: map[string][]string{"Location": {"/acme/prod/-/moved-host-file"}}})
		mark := bh.mark()
		res := c.run(create)
		qs := bh.logRequests(mark)
		// the target is no route of kista's: what matters is that DuckDB asked for it
		if res[0].OK || len(with(qs, "/acme/prod/-/moved-host-file")) != 1 {
			t.Fatalf("a redirect of the host's file: %+v %v", res[0], qs)
		}
	})

	// Case 3: a private extension. The secret's scope is matched against the URLs DuckDB builds from
	// the stored prefix, the one the host's file named.
	t.Run("a private extension and the secret's scope", func(t *testing.T) {
		for _, tc := range []struct {
			name, scope string
			installs    bool
			hostFile    bool // the token goes with the host's file too
		}{
			{"the prefix and a slash", prefix + "/", true, false},
			{"the host and a slash", "https://" + byHostName + "/", true, true},
			{"the host alone", "https://" + byHostName, true, true},
			{"another form of the prefix", "https://" + byHostName + "/main/acme/prod/", false, false},
			{"kista's own address", k.httpsURL() + "/", false, false},
			{"no secret", "", false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := bh.newClient(b, k.httpURL(), pemKey)
				c.t = t
				stmts := []string{create, "INSTALL demo_capi FROM " + byHostName, "LOAD demo_capi FROM " + byHostName}
				if tc.scope != "" {
					stmts = append([]string{secret(tc.scope)}, stmts...)
				}
				mark := bh.mark()
				res := c.run(stmts...)
				qs := bh.logRequests(mark)
				n := len(res) - 2
				mustOK(t, res[:n])
				if res[n].OK != tc.installs {
					t.Fatalf("scope %q: installed %v, want %v (%s)", tc.scope, res[n].OK, tc.installs, res[n].Error)
				}
				gz := with(qs, flat("demo_capi"))
				if len(gz) == 0 {
					t.Fatalf("the install asked nothing: %v", qs)
				}
				for _, q := range gz {
					if (q.Auth == "Bearer "+token) != tc.installs {
						t.Fatalf("scope %q: %+v", tc.scope, q)
					}
					if !tc.installs && q.Status != 401 {
						t.Fatalf("scope %q: a private extension without a token answered %d, want 401", tc.scope, q.Status)
					}
				}
				// the token on the two public files: kista ignores it there
				if hf := with(qs, hostFilePath); len(hf) != 1 || (hf[0].Auth != "") != tc.hostFile {
					t.Fatalf("scope %q: the host's file: %+v", tc.scope, hf)
				}
				if keys := with(qs, "/acme/prod"+hostFilePath); len(keys) != 1 || (keys[0].Auth != "") != tc.installs || keys[0].Status != 200 {
					t.Fatalf("scope %q: the keys: %+v", tc.scope, keys)
				}
			})
		}
	})

	// Not by host, on the same harness: a prefix's keys (WITH PREFIX and no key in the statement)
	// are read through the database's file system. GLOBAL settings and the http secret apply to
	// that read; a session's SET does not. Spec 0001 said neither applied.
	t.Run("a prefix's keys", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		byPrefix := "CREATE EXTENSION REPOSITORY p WITH PREFIX " + sqlString(prefix)
		mark := bh.mark()
		res := c.allowed(append(c.prelude(), secret(prefix+"/"), byPrefix,
			"SELECT prefix, host, key_fingerprints::VARCHAR FROM duckdb_extension_repositories() WHERE repository_name = 'p'",
			"INSTALL demo_capi FROM p", "LOAD demo_capi FROM p")...)
		qs := bh.logRequests(mark)
		mustOK(t, res)
		if row := res[preludeLen+2].Rows[0]; row[0] != prefix || row[1] != nil || row[2] != "['"+active.Fingerprint+"']" {
			t.Fatalf("the repository by prefix: %v", row)
		}
		keys := with(qs, "/acme/prod"+hostFilePath)
		if len(keys) == 0 || len(with(qs, hostFilePath)) != 0 {
			t.Fatalf("the keys' requests: %v", qs)
		}
		for _, q := range keys {
			// a HEAD, then a ranged GET: httpfs's file system
			if q.Auth != "Bearer "+token || (q.Status != 200 && q.Status != 206) {
				t.Fatalf("the keys were read without the secret's token: %+v", q)
			}
		}
		// the CA in the session only: the read does not see it
		session := c.prelude()
		session[2] = strings.Replace(session[2], "SET GLOBAL ", "SET ", 1)
		res = c.allowed(append(session, "CREATE EXTENSION REPOSITORY q WITH PREFIX "+sqlString(prefix))...)
		mustOK(t, res[:preludeLen])
		mustFail(t, res[preludeLen], "certificate")
	})

	// Case 4, the licence question: the SDK asks <the install's repository_url>/-/licenses/<name>.
	// After a registration by host that is the prefix the host's file named, so the licence is
	// fetched at load with the secret scoped to that prefix.
	t.Run("a licensed extension", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		licenseRow := "SELECT status, plan, source, holder, license_id FROM kista_demo_license()"
		licencePath := "/acme/prod/-/licenses/kista_demo"
		file := filepath.Join(installedDir(c), "kista_demo.kista-license")
		mark := bh.mark()
		res := c.run(secret(prefix+"/"), create, "INSTALL kista_demo FROM "+byHostName, "LOAD kista_demo FROM "+byHostName,
			licenseRow, "SELECT * FROM kista_demo_use(3)")
		qs := bh.logRequests(mark)
		mustOK(t, res)
		if got := res[4].Rows[0]; got[0] != "valid" || got[1] != "pro" || got[2] != "repository" || got[3] != "Acme Test" || got[4] != "lic-pro" {
			t.Fatalf("the licence after a registration by host: %v", got)
		}
		if got := with(qs, licencePath); len(got) != 1 || got[0].Status != 200 || got[0].Auth != "Bearer "+token || got[0].Host != byHostName {
			t.Fatalf("the licence fetch: %+v (all: %v)", got, qs)
		}
		if got := with(qs, "/acme/prod/-/usage/kista_demo"); len(got) != 1 || got[0].Status != 204 {
			t.Fatalf("the usage report: %+v", got)
		}
		if data, err := os.ReadFile(file); err != nil || !strings.HasPrefix(string(data), "eyJ") {
			t.Fatalf("the licence beside the module, in repositories/%s: %q %v", byHostName, data, err)
		}

		// without a token the repository answers 401, which is not "no licence": the stored one is
		// used. The same with a secret whose scope is another form of the prefix.
		for name, sec := range map[string]string{"no secret": "SELECT 1", "a secret for another form": secret("https://" + byHostName + "/main/acme/prod/")} {
			mark = bh.mark()
			res = c.run(sec, "LOAD kista_demo FROM "+byHostName, licenseRow)
			qs = bh.logRequests(mark)
			mustOK(t, res)
			if got := res[2].Rows[0]; got[0] != "valid" || got[2] != "file" {
				t.Fatalf("%s: %v, want the stored licence", name, got)
			}
			if got := with(qs, licencePath); len(got) == 0 || got[0].Status != 401 || got[0].Auth != "" {
				t.Fatalf("%s: the licence fetch: %+v", name, got)
			}
		}
		// and with no stored one: missing, and the extension says so
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		res = c.run("LOAD kista_demo FROM "+byHostName, licenseRow, "SELECT * FROM kista_demo_use(1)")
		mustOK(t, res[:2])
		if got := res[1].Rows[0]; got[0] != "missing" {
			t.Fatalf("no token and no file: %v", got)
		}
		mustFail(t, res[2], "no licence for kista_demo")
	})

	// Case 8: UPDATE EXTENSIONS. On v2.0.1 the bare statement reaches installs from a user's
	// repository, a kista's included. It runs last: it releases a new version into the channel.
	t.Run("UPDATE EXTENSIONS", func(t *testing.T) {
		c := bh.newClient(b, k.httpURL(), pemKey)
		c.t = t
		built := "default-version" // loadable_extension_demo's version as built
		versions := "SELECT extension_name, extension_version, installed_from FROM duckdb_extensions() WHERE installed AND install_mode = 'REPOSITORY' ORDER BY extension_name"
		res := c.run(secret(prefix+"/"), create,
			"INSTALL loadable_extension_demo FROM "+byHostName+" VERSION "+sqlString(built),
			"INSTALL demo_capi FROM "+byHostName,
			versions)
		mustOK(t, res)
		if len(res[4].Rows) != 3 || res[4].Rows[2][1] != built {
			t.Fatalf("installed: %v", res[4].Rows)
		}

		// nothing new in the channel
		mark, kmark := bh.mark(), k.mark()
		res = c.run(secret(prefix+"/"), "UPDATE EXTENSIONS")
		qs := bh.logRequests(mark)
		mustOK(t, res)
		results := map[string][]any{}
		for _, row := range res[1].Rows {
			results[row[0].(string)] = row
		}
		t.Logf("UPDATE EXTENSIONS columns: %v", res[1].Columns)
		// every install from a repository is in the answer, under its repository's name
		for name, repo := range map[string]string{"demo_capi": byHostName, "loadable_extension_demo": byHostName, "httpfs": "boot"} {
			if row := results[name]; len(res[1].Rows) != 3 || row == nil || row[1] != repo || row[2] != "NO_UPDATE_AVAILABLE" {
				t.Fatalf("UPDATE EXTENSIONS: %v", res[1].Rows)
			}
		}
		// Spec 0051's case 8 expected "304 with the secret". What happens: an https prefix is
		// installed through httpfs's file system, which records no ETag, so the update sends no
		// If-None-Match and downloads every such extension again, whole, to find nothing new. Only
		// boot's httpfs, installed over plain http by the built-in client, has an ETag and gets a 304
		// (from kista itself, through the proxy's other tunnel).
		for _, q := range qs {
			if q.IfNoneMatch != "" || q.Status == 304 {
				t.Errorf("an update with If-None-Match or a 304 on an https prefix: spec 0051's case 8 holds after all, update this case: %+v", q)
			}
		}
		if got := k.statuses(b.flatPath("httpfs")+".gz", kmark); len(got) != 1 || got[0] != 304 {
			t.Fatalf("the update of boot's httpfs at kista: %v, want one 304", got)
		}
		if got := with(qs, flat("demo_capi")); len(got) == 0 || got[len(got)-1].Auth != "Bearer "+token || got[len(got)-1].Method != "GET" {
			t.Fatalf("the private extension's update: %v", qs)
		}
		// the install made with VERSION is asked at the flat path, never at its version's
		if got := with(qs, flat("loadable_extension_demo")); len(got) == 0 {
			t.Fatalf("the versioned install's update did not ask the flat path: %v", qs)
		}
		for _, q := range qs {
			if strings.Contains(q.Path, "/loadable_extension_demo/"+built+"/") {
				t.Fatalf("the update asked the versioned path: %+v", q)
			}
		}

		// a new version becomes the channel's current: the install made with VERSION is replaced by it
		f, err := os.Open(withVersion(t, b.extensions["loadable_extension_demo"], "9.0"))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = k.rel.Add(ctx, serveAdmin, "acme", "prod", f, release.AddOptions{Name: "loadable_extension_demo"})
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		res = c.run(secret(prefix+"/"), "UPDATE EXTENSIONS", versions,
			// the named form looks at the flat folder only: an install from a repository is not there
			"UPDATE EXTENSIONS (loadable_extension_demo)",
			"LOAD loadable_extension_demo FROM "+byHostName, "SELECT test_alias_hello()")
		mustOK(t, res[:3])
		if got := res[2].Rows[2]; got[0] != "loadable_extension_demo" || got[1] != "9.0" {
			t.Fatalf("after UPDATE EXTENSIONS the install made with VERSION %s is %v, want the channel's current 9.0", built, got)
		}
		mustFail(t, res[3], "not installed")
		mustOK(t, res[4:])
	})
}

// sameFile reports whether two paths name one file (the temporary directory is a symlink on macOS).
func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
