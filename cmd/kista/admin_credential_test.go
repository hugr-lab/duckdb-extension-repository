package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5c-4 (P36): the credential commands against the credential service, as the API's
// /api/v1/credentials routes: the file's entries read beside the rows, a row added, changed (a flag left
// out keeping its value), checked and removed; the server's client key.
func TestAdminCredential(t *testing.T) {
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(keyDir, "client.pem")); err != nil {
		t.Fatal(err)
	}
	// a token endpoint on loopback TLS, reached through egress (allowlisted, its CA trusted): it gives a
	// token, or refuses the client, its clock right or two minutes behind this one
	var refuse, behind atomic.Bool
	var asked atomic.Int32
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if behind.Load() {
			w.Header().Set("Date", time.Now().Add(-2*time.Minute).UTC().Format(http.TimeFormat))
		}
		if refuse.Load() || r.PostFormValue("client_assertion") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"tok-1","token_type":"Bearer","expires_in":300}`))
	}))
	defer idp.Close()
	caFile := filepath.Join(dir, "idp-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "k.db")
	base := "profile: dev\nstore: { kind: sqlite, sqlite: { path: " + db + " } }\nsigners: { file_dir: " + keyDir + " }\n" +
		"egress: { ca_file: " + caFile + ", allow: [{ cidr: 127.0.0.1/32, ports: [" + strconv.Itoa(idp.Listener.Addr().(*net.TCPAddr).Port) + "] }] }\n" +
		"upstreams: { credentials: [{ name: src, prefixes: ['https://files.example/'], kind: token_file, token_file: " +
		filepath.Join(dir, "token") + " }]"
	noKey, withKey := filepath.Join(dir, "nokey.yaml"), filepath.Join(dir, "kista.yaml")
	if err := os.WriteFile(noKey, []byte(base+" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(withKey, []byte(base+", client_key: 'file:client.pem' }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := func(cfg string, want int, args ...string) (string, string) {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out.String(), errw.String())
		}
		return out.String(), errw.String()
	}
	run := func(want int, args ...string) string { t.Helper(); o, _ := exec(withKey, want, args...); return o }
	runErr := func(want int, args ...string) string { t.Helper(); _, e := exec(withKey, want, args...); return e }
	run(0, "migrate")
	tokenURL := idp.URL + "/oauth2/token"
	add := []string{"credential", "add", "hub", "-prefix", "https://source.example/acme", "-token-url", tokenURL, "-client-id", "client-1",
		"-scope", "repo.read"}

	// no client key: none to read, and no row written
	if _, got := exec(noKey, 1, "credential", "client-key"); !strings.Contains(got, "no client key: upstreams.client_key") {
		t.Fatalf("client-key without one: %q", got)
	}
	if _, got := exec(noKey, 1, add...); !strings.Contains(got, "upstreams.client_key") {
		t.Fatalf("a row without a client key: %q", got)
	}

	// the client key: the PEM block of its public key alone on standard output, its fingerprint and
	// protection (a file key's: file) on standard error
	got, info := exec(withKey, 0, "credential", "client-key")
	pk, err := signer.Resolver{FileDir: keyDir, AllowFile: true}.Open(context.Background(), "file:client.pem")
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode([]byte(got))
	if block == nil || block.Type != "PUBLIC KEY" || !strings.HasPrefix(got, "-----BEGIN PUBLIC KEY-----\n") || len(rest) != 0 ||
		!strings.HasSuffix(info, "\nfingerprint: "+extfile.Fingerprint(pk.Public())+"\nprotection: file\n") {
		t.Fatalf("credential client-key: %q %q", got, info)
	}
	if pub, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil || !pk.Public().Equal(pub) {
		t.Fatalf("the client key's public key: %v", err)
	}

	// a row: added, shown, listed beside the file's entry
	if got := run(0, add...); !strings.Contains(got, "name: hub\norigin: row\nkind: client_credentials\ntoken_url: "+tokenURL+"\n"+
		"client_id: client-1\nscope: repo.read\naudience: -\nprefix: https://source.example/acme\nallow_public: false\nused_by: -\n") ||
		!strings.Contains(got, "version: 1\n") {
		t.Fatalf("credential add: %q", got)
	}
	run(1, add...) // the name is taken
	// a row's every member from its add: -audience and -allow-public
	if got := run(0, "credential", "add", "hub-2", "-prefix", "https://source.example/beta", "-token-url", tokenURL, "-client-id", "client-b",
		"-audience", "api://kista-b", "-allow-public"); !strings.Contains(got, "scope: -\naudience: api://kista-b\n") ||
		!strings.Contains(got, "allow_public: true\n") {
		t.Fatalf("credential add -audience -allow-public: %q", got)
	}
	if got := run(0, "credential", "set", "hub-2", "-audience", ""); !strings.Contains(got, "audience: -\n") ||
		!strings.Contains(got, "allow_public: true\n") || !strings.Contains(got, "version: 2\n") {
		t.Fatalf("credential set -audience '': %q", got)
	}
	run(0, "credential", "remove", "hub-2")
	if got := runErr(1, append([]string{"credential", "add", "src"}, add[3:]...)...); !strings.Contains(got, "configuration file") {
		t.Fatalf("a file entry's name: %q", got)
	}
	run(2, "credential", "add", "x", "-prefix", "https://source.example/x", "-client-id", "c") // no -token-url
	run(1, "credential", "add", "x", "-prefix", "http://source.example/x", "-token-url", tokenURL, "-client-id", "c")
	if got := run(0, "credential", "show", "src"); got != "name: src\norigin: file\nkind: token_file\nprefixes: https://files.example/\nallow_public: false\n" {
		t.Fatalf("a file entry: %q", got)
	}
	run(1, "credential", "show", "nope")
	listed := run(0, "credential", "list")
	host := strings.TrimPrefix(idp.URL, "https://")
	if !strings.Contains(listed, "NAME") || !strings.Contains(listed, "src") || !strings.Contains(listed, "ROW") ||
		!strings.Contains(listed, "hub  https://source.example/acme  "+host+"  false   -") || strings.Contains(listed, "client-1") {
		t.Fatalf("credential list: %q", listed)
	}

	// set: a flag left out keeps its value; -scope '' clears it; allow_public both ways
	show := func() string { t.Helper(); return run(0, "credential", "show", "hub") }
	if got := run(0, "credential", "set", "hub", "-audience", "api://kista"); !strings.Contains(got, "scope: repo.read\naudience: api://kista\n") ||
		!strings.Contains(got, "client_id: client-1\n") || !strings.Contains(got, "version: 2\n") {
		t.Fatalf("credential set -audience: %q", got)
	}
	run(0, "credential", "set", "hub", "-scope", "", "-allow-public")
	if got := show(); !strings.Contains(got, "scope: -\naudience: api://kista\n") || !strings.Contains(got, "allow_public: true\n") ||
		!strings.Contains(got, "token_url: "+tokenURL+"\n") || !strings.Contains(got, "version: 3\n") {
		t.Fatalf("credential set -scope '' -allow-public: %q", got)
	}
	run(0, "credential", "set", "hub", "-client-id", "client-2") // allow_public left out: kept
	if got := show(); !strings.Contains(got, "allow_public: true\n") || !strings.Contains(got, "client_id: client-2\n") ||
		!strings.Contains(got, "version: 4\n") {
		t.Fatalf("credential set -client-id keeps allow_public: %q", got)
	}
	run(0, "credential", "set", "hub", "-allow-public=false", "-scope", "repo.read", "-client-id", "client-1")
	if got := show(); !strings.Contains(got, "allow_public: false\n") || !strings.Contains(got, "scope: repo.read\n") ||
		!strings.Contains(got, "audience: api://kista\n") || !strings.Contains(got, "version: 5\n") {
		t.Fatalf("credential set -allow-public=false: %q", got)
	}
	// a set that changes nothing writes nothing
	if got := runErr(0, "credential", "set", "hub", "-client-id", "client-1", "-allow-public=false"); !strings.Contains(got, "nothing changed") ||
		strings.Contains(got, "admin credential set") {
		t.Fatalf("a set that changes nothing: %q", got)
	}
	if got := show(); !strings.Contains(got, "version: 5\n") {
		t.Fatalf("a set that changes nothing wrote: %q", got)
	}
	if got := run(0, "events", "list", "-server", "-kind", "credential.change"); strings.Count(got, `"name":"hub",`) != 4 ||
		!strings.Contains(got, `"changed":["audience"]`) || !strings.Contains(got, `"changed":["scope","allow_public"]`) ||
		!strings.Contains(got, `"changed":["client_id"]`) || !strings.Contains(got, `"changed":["client_id","scope","allow_public"]`) {
		t.Fatalf("credential.change: %q", got)
	}
	run(2, "credential", "set", "hub")                                           // nothing stated
	run(2, "credential", "set", "hub", "-prefix", "https://source.example/acme") // the prefix never changes
	run(1, "credential", "set", "hub", "-token-url", "http://idp.example/token") // not https
	run(1, "credential", "set", "nope", "-client-id", "c")                       // no row
	if got := runErr(1, "credential", "set", "src", "-client-id", "c"); !strings.Contains(got, "configuration file") {
		t.Fatalf("set of a file entry: %q", got)
	}

	// check: a token now; the endpoint refusing the client is the outcome, and exit 1
	if got := run(0, "credential", "check", "hub"); !strings.HasPrefix(got, "outcome: ok\nchecked_at: ") || asked.Load() != 1 {
		t.Fatalf("credential check: %q (asked %d)", got, asked.Load())
	}
	refuse.Store(true)
	out, errw := exec(withKey, 1, "credential", "check", "hub")
	if !strings.HasPrefix(out, "outcome: client\nstatus: 401\nerror: invalid_client\nchecked_at: ") ||
		!strings.Contains(errw, "the check's outcome is client") {
		t.Fatalf("a refused check: %q %q", out, errw)
	}
	// a refusal whose answer's Date is two minutes behind: the clock, with the skew
	behind.Store(true)
	if out, _ := exec(withKey, 1, "credential", "check", "hub"); !strings.HasPrefix(out, "outcome: clock\nstatus: 401\nerror: invalid_client\n") ||
		!strings.Contains(out, "\nclock_skew_seconds: 1") {
		t.Fatalf("a check across a clock skew: %q", out)
	}
	behind.Store(false)
	// no client key: the row's check says the key is missing, and asks nothing
	before := asked.Load()
	if out, _ := exec(noKey, 1, "credential", "check", "hub"); !strings.HasPrefix(out, "outcome: key\nkey_state: missing\n") ||
		asked.Load() != before {
		t.Fatalf("a check without a client key: %q", out)
	}
	if got := runErr(1, "credential", "check", "src"); !strings.Contains(got, "upstreams.credentials' entry") {
		t.Fatalf("check of a file entry: %q", got)
	}
	run(1, "credential", "check", "nope")

	// set over a change made between its read and its write: refused, the other change kept
	t.Cleanup(func() { credentialSetRead = nil })
	credentialSetRead = func() {
		ctx := context.Background()
		st, err := store.OpenSQLite(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
			c, err := tx.GetCredential(ctx, "hub")
			if err != nil {
				return err
			}
			c.ClientID = "other"
			return tx.UpdateCredential(ctx, &c, c.Version, "os:1:other")
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := runErr(1, "credential", "set", "hub", "-scope", "x"); !strings.Contains(got, "changed concurrently") {
		t.Fatalf("set over a concurrent change: %q", got)
	}
	credentialSetRead = nil
	if got := show(); !strings.Contains(got, "client_id: other\n") || !strings.Contains(got, "scope: repo.read\n") {
		t.Fatalf("the other writer's change: %q", got)
	}

	// remove: refused while an upstream names it, then removed
	upstreamNaming(t, db, "private-mirror", "hub")
	if got := show(); !strings.Contains(got, "used_by: private-mirror\n") {
		t.Fatalf("used_by: %q", got)
	}
	if got := runErr(1, "credential", "remove", "hub"); !strings.Contains(got, "private-mirror") {
		t.Fatalf("remove of a row in use: %q", got)
	}
	run(0, "upstream", "credential", "private-mirror", "-")
	run(0, "credential", "remove", "hub")
	run(1, "credential", "remove", "hub")
	run(1, "credential", "show", "hub")
	if got := runErr(1, "credential", "remove", "src"); !strings.Contains(got, "configuration file") {
		t.Fatalf("remove of a file entry: %q", got)
	}
	if got := run(0, "events", "list", "-server", "-subject", "credential:hub"); !strings.Contains(got, "credential.add") ||
		!strings.Contains(got, "credential.remove") {
		t.Fatalf("the row's events: %q", got)
	}

	// usage: a flag or an argument a command does not take
	for _, args := range [][]string{{"credential"}, {"credential", "list", "hub"}, {"credential", "list", "-scope", "x"},
		{"credential", "show"}, {"credential", "show", "hub", "-client-id", "c"}, {"credential", "remove", "hub", "-scope", "x"},
		{"credential", "check", "hub", "extra"}, {"credential", "client-key", "x"}, {"credential", "client-key", "-prefix", "x"},
		{"credential", "add", "hub"}, {"credential", "rename", "hub", "x"}} {
		run(2, args...)
	}
}

// upstreamNaming writes an upstream, the server's, that names a credential, straight in the store (an
// upstream's add reads its source's .well-known).
func upstreamNaming(t *testing.T, db, name, credential string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
		u := store.Upstream{Name: name, Kind: store.UpstreamRepo, Prefix: "https://source.example/acme/prod", Mode: store.ModeMirror,
			Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: credential}
		return tx.InsertUpstream(ctx, &u)
	}); err != nil {
		t.Fatal(err)
	}
}
