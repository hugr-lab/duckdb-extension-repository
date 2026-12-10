package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// Spec 0012: kista admin license, with the vectors' test-only key declared by a build of the name
// (spec 0021).
func TestAdminLicense(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(keys, "a.pem")); err != nil {
		t.Fatal(err)
	}
	k, err := vectors.LoadKey("../../internal/license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, _ := extfile.MarshalPublicKeyPEM(&k.PublicKey)
	keyFile := filepath.Join(dir, "lic.pem")
	if err := os.WriteFile(keyFile, []byte(pubPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "k.db")
	cfg := filepath.Join(dir, "kista.yaml")
	if err := os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+db+" } }\nsigners: { file_dir: "+keys+" }\n"+
		"serve: { multi_tenant: true }\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	run := func(want int, in string, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		old := stdin
		stdin = strings.NewReader(in)
		defer func() { stdin = old }()
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return out.String()
	}
	now := time.Now().Unix()
	sign := func(plan string) string {
		return vectors.Sign(k, vectors.Header(k), fmt.Sprintf(
			`{"v":1,"iss":"https://issuer.example","jti":"lic-%s","sub":"acme","ext":"tresor","plan":%q,"limits":{"sources":5},"iat":%d,"exp":%d}`,
			plan, plan, now-60, now+86400))
	}
	run(0, "", "migrate")
	run(0, "", "tenant", "create", "acme")
	run(0, "", "version", "add", "v2.0.0", "-kind", "release", "-c-api", "v1.5.6")
	run(0, "", "channel", "create", "acme/prod", "-kind", "signed")
	run(0, "", "channel", "versions", "acme/prod", "-add", "v2.0.0")
	run(0, "", "key", "add", "acme/prod", "-signer", "file:a.pem", "-active")
	file := filepath.Join(dir, "tresor.duckdb_extension")
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: "1.0", ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	body := append(append(symtest.ELF("tresor_duckdb_cpp_init"), extfile.MetadataPrefix...), block[:]...)
	if err := os.WriteFile(file, append(body, make([]byte, extfile.SignatureSize)...), 0o600); err != nil {
		t.Fatal(err)
	}
	run(0, "", "catalogue", "add", "acme", file, "-name", "tresor")
	run(0, "", "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0")
	lic := filepath.Join(dir, "tresor.lic")
	_ = os.WriteFile(lic, []byte(sign("pro")+"\n"), 0o600)
	// spec 0053 phase 5a-3: no publisher; the tenant's own source records its builds' keys, its keys'
	// publications and its administrators' adds alike
	run(2, "", "publisher", "add", "acme", "ci")
	keyID := strings.TrimSpace(run(0, publisherKeyLine, "tenant", "publisher-key", "add", "acme", "-"))
	run(0, "", "tenant", "publisher-key", "remove", "acme", keyID)
	// spec 0035: a write names its entry, refused before any call without one
	for _, sub := range [][]string{{"import", "acme", lic}, {"remove", "acme", "tresor"}, {"public", "acme", "tresor"}, {"private", "acme", "tresor"}} {
		run(2, "", append([]string{"license"}, sub...)...)
	}
	run(1, "", "license", "import", "acme", lic, "-source", "tenant:acme") // no live build of tresor declares a key
	run(2, "", "license", "import", "acme", lic, "-source", "tenant")      // malformed (spec 0053 phase 5c-4: a usage error)
	if got := run(0, "", "license", "keys", "acme"); strings.Contains(got, "tresor") {
		t.Fatalf("keys before any were recorded: %q", got)
	}
	// a trusted intake of a body declaring the key, as a publication with one of the tenant's keys
	// records it
	st, err := store.OpenSQLite(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := st.GetTenant(context.Background(), "acme")
	if err == nil {
		_, err = storetest.LicenseKey(context.Background(), st, tn.ID, "tresor", store.KeySourceTenant, "", &k.PublicKey)
	}
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	// spec 0035: each key with the entries it is live for, and their builds declaring it
	if got := run(0, "", "license", "keys", "acme", "tresor"); !strings.Contains(got, vectors.Kid(&k.PublicKey)) ||
		!strings.Contains(got, "tenant:acme (builds 1)") || !strings.Contains(got, "SOURCES") || strings.Contains(got, "OWNER") {
		t.Fatalf("keys: %q", got)
	}
	if got := run(0, "", "license", "keys", "acme", "-source", "tenant:acme"); !strings.Contains(got, vectors.Kid(&k.PublicKey)) {
		t.Fatalf("one entry's keys: %q", got)
	}
	run(1, "", "license", "keys", "acme", "-source", "upstream:nope")
	run(2, "", "license", "owner", "acme", "tresor", vectors.Kid(&k.PublicKey), "tenant:acme") // gone
	stderrOf := func(want int, in string, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		old := stdin
		stdin = strings.NewReader(in)
		defer func() { stdin = old }()
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return errw.String()
	}
	// tresor of tenant:acme is released public in prod: the import succeeds, and nothing warns (spec
	// 0053 phase 2: spec 0035 phase 2's warnings are removed)
	if got := stderrOf(0, "", "license", "import", "acme", lic, "-source", "tenant:acme"); strings.Contains(got, "warning:") {
		t.Fatalf("the import: %q", got)
	}
	run(1, "", "license", "import", "acme", "-", "-replace", "-source", "tenant:acme") // nothing on stdin
	run(1, sign("max"), "license", "import", "acme", "-", "-source", "tenant:acme")    // a licence is stored: -replace replaces it
	run(0, sign("max"), "license", "import", "acme", "-", "-replace", "-source", "tenant:acme")
	// spec 0037, narrowed by spec 0053: a licence older than the one its entry holds, from its issuer
	// for its holder, is refused by the rule older
	older := vectors.Sign(k, vectors.Header(k), fmt.Sprintf(
		`{"v":1,"iss":"https://issuer.example","jti":"lic-older","sub":"acme","ext":"tresor","plan":"older","iat":%d,"exp":%d}`, now-600, now+86400))
	if got := stderrOf(1, older, "license", "import", "acme", "-", "-replace", "-source", "tenant:acme"); !strings.Contains(got, "the licence is refused (older)") ||
		!strings.Contains(got, "a later licence of tresor") {
		t.Fatalf("an older licence: %q", got)
	}
	if got := run(0, "", "license", "list", "acme"); !strings.Contains(got, "tresor") || !strings.Contains(got, "max") ||
		!strings.Contains(got, "tenant:acme") || !strings.Contains(got, "ENTRY") || !strings.Contains(got, "LEVEL") ||
		!strings.Contains(got, " tenant ") {
		t.Fatalf("list: %q", got)
	}
	// spec 0053 phase 5b-3: the server rows (none here: only the relay and a bundle write them)
	if got := run(0, "", "license", "list", "-server"); !strings.Contains(got, "LEVEL") || strings.Contains(got, "tresor") {
		t.Fatalf("the server rows: %q", got)
	}
	run(2, "", "license", "remove", "-server", "tresor")                             // no -source
	run(1, "", "license", "remove", "-server", "tresor", "-source", "upstream:nope") // no such source
	run(1, "", "license", "public", "-server", "tresor", "-source", "tenant:acme")   // no server row there
	run(2, "", "license", "list", "acme", "-server")                                 // the server's list takes no tenant
	if got := run(0, "", "license", "show", "acme", "tresor"); !strings.Contains(got, "level: tenant") {
		t.Fatalf("show: %q", got)
	}
	if got := run(0, "", "license", "list", "acme", "-source", "upstream:x"); strings.Contains(got, "tresor") {
		t.Fatalf("list of another source: %q", got)
	}
	if got := run(0, "", "license", "show", "acme", "tresor"); !strings.Contains(got, "status: valid") || !strings.Contains(got, "limit: sources = 5") ||
		!strings.Contains(got, "entry: tenant:acme") {
		t.Fatalf("show: %q", got)
	}
	run(0, "", "license", "show", "acme", "tresor", "-source", "tenant:acme")
	run(1, "", "license", "show", "acme", "tresor", "-source", "tenant:other")
	if got := run(0, "", "license", "token", "acme", "tresor"); strings.TrimSpace(got) != sign("max") {
		t.Fatalf("token: %q", got)
	}
	// spec 0053 phase 2: made public, nothing warns
	if got := stderrOf(0, "", "license", "public", "acme", "tresor", "-source", "tenant:acme"); strings.Contains(got, "warning") {
		t.Fatalf("made public: %q", got)
	}
	// spec 0053 phase 2: no expected holder: another holder's licence replaces the stored one
	other := vectors.Sign(k, vectors.Header(k), fmt.Sprintf(
		`{"v":1,"iss":"https://issuer.example","jti":"lic-other","sub":"org-2","ext":"tresor","plan":"other","iat":%d,"exp":%d}`, now-60, now+86400))
	run(0, other, "license", "import", "acme", "-", "-replace", "-source", "tenant:acme")
	run(0, sign("max"), "license", "import", "acme", "-", "-replace", "-source", "tenant:acme")

	if got := run(0, "", "license", "verify", lic, "-key", keyFile); !strings.Contains(got, `"plan": "pro"`) || !strings.Contains(got, "status: valid") {
		t.Fatalf("verify: %q", got)
	}
	run(1, "", "license", "verify", filepath.Join(dir, "nope"), "-key", keyFile)
	run(1, "", "license", "verify", lic) // no -key
	run(0, "", "license", "remove", "acme", "tresor", "-source", "tenant:acme")
	run(1, "", "license", "show", "acme", "tresor")
}
