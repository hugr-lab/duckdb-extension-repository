package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// Spec 0051 at the command line: a configuration that says nothing is single-tenant. migrate makes
// main on a fresh store (once), no other tenant is made, main is not deleted while it is the
// default, and no channel is named as a tenant; with serve.default_tenant the tenant is that one.
func TestAdminSingleTenant(t *testing.T) {
	dir := t.TempDir()
	write := func(name, serve string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
			"tenants: { min_suspended: 0s }\n"+serve), 0o600)
		return p
	}
	single, acme := write("single.yaml", ""), write("acme.yaml", "serve: { default_tenant: acme }\n")
	run := func(cfg string, want int, args ...string) (string, string) {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return out.String(), errw.String()
	}
	if out, errs := run(single, 0, "migrate"); out != "schema ok\n" || !strings.Contains(errs, "admin tenant create main") ||
		!strings.Contains(errs, "by system:bootstrap") {
		t.Fatalf("migrate on a fresh store: %q %q", out, errs)
	}
	if _, errs := run(single, 0, "migrate"); strings.Contains(errs, "tenant create") {
		t.Fatalf("migrate again: %q", errs)
	}
	if out, _ := run(single, 0, "tenant", "list"); !strings.Contains(out, "main") {
		t.Fatalf("tenant list: %q", out)
	}
	if out, _ := run(single, 0, "tenant", "show", "main"); !strings.Contains(out, "short prefixes:") {
		t.Fatalf("tenant show: the mark: %q", out)
	}
	if _, errs := run(single, 1, "tenant", "create", "acme"); !strings.Contains(errs, "its one tenant is main (serve.default_tenant)") {
		t.Fatalf("a second tenant: %q", errs)
	}
	if _, errs := run(single, 1, "channel", "create", "main/main", "-kind", "signed"); !strings.Contains(errs, "the name is a tenant's") {
		t.Fatalf("a channel named as a tenant: %q", errs)
	}
	if _, errs := run(single, 1, "channel", "create", "main/assets", "-kind", "signed"); !strings.Contains(errs, "reserved") {
		t.Fatalf("a channel named as a root's word: %q", errs)
	}
	run(single, 0, "channel", "create", "main/prod", "-kind", "signed")
	run(single, 0, "tenant", "suspend", "main")
	if _, errs := run(single, 1, "tenant", "delete", "main", "-confirm", "main"); !strings.Contains(errs, "not deleted while it is the default") {
		t.Fatalf("the default tenant deleted: %q", errs)
	}
	// another default: its one tenant is acme (main, active, is for kista serve to refuse; kista
	// admin always runs)
	if _, errs := run(acme, 1, "tenant", "create", "beta"); !strings.Contains(errs, "its one tenant is acme") {
		t.Fatalf("a second tenant under acme: %q", errs)
	}
	if _, errs := run(acme, 0, "migrate"); strings.Contains(errs, "tenant create") {
		t.Fatalf("migrate on a store with tenants: %q", errs)
	}
}

// Spec 0051: kista admin bundle export on a single-tenant configuration takes a plan source's short
// prefix of the server's own channel (<public_url>/<channel>) as that channel, as it takes the long
// one.
func TestAdminBundleExportShort(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(keys, "a.pem")); err != nil {
		t.Fatal(err)
	}
	var kout, kerr bytes.Buffer
	if code := run([]string{"bundle", "keygen", "-o", filepath.Join(dir, "bundle-key.pem")}, &kout, &kerr); code != 0 {
		t.Fatal(kerr.String())
	}
	cfg := filepath.Join(dir, "kista.yaml")
	os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
		"rotation: { min_trusted: 0s, min_demoted: 0s }\nsigners: { file_dir: "+keys+" }\n"+
		"serve: { public_url: 'https://kista.example', default_tenant: acme }\n"+
		"upstreams: { bundle_keys: [{ fingerprint: '"+strings.TrimSpace(kout.String())+"' }] }\n"), 0o600)
	admin := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out.String(), errw.String())
		}
		return out.String() + errw.String()
	}
	admin(0, "migrate") // acme, the server's tenant
	admin(0, "version", "add", "v2.0.0", "-kind", "release", "-c-api", "v1.5.6")
	admin(0, "channel", "create", "acme/prod", "-kind", "signed")
	admin(0, "channel", "versions", "acme/prod", "-add", "v2.0.0")
	admin(0, "key", "add", "acme/prod", "-signer", "file:a.pem", "-active")
	block, _ := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: "1.0", ABI: extfile.ABICPP})
	body := append(append(symtest.ELF("x_duckdb_cpp_init"), extfile.MetadataPrefix...), block[:]...)
	ext := filepath.Join(dir, "x.duckdb_extension")
	os.WriteFile(ext, append(body, make([]byte, extfile.SignatureSize)...), 0o600)
	admin(0, "catalogue", "add", "acme", ext, "-name", "x")
	admin(0, "release", "place", "acme/prod", "-name", "x", "-source", "tenant:acme", "-version", "1.0")
	prodFP := ""
	for _, f := range strings.Fields(admin(0, "key", "list", "acme/prod")) {
		if strings.HasPrefix(f, "sha256:") {
			prodFP = f
		}
	}
	admin(0, "upstream", "add", "own", "-kind", "repository", "-mode", "bundle",
		"-platforms", "linux_amd64", "-extensions", "x", "-prefix", "https://kista.example/prod", "-keys", prodFP)
	plan := filepath.Join(dir, "plan.json")
	admin(0, "bundle", "plan", "-o", plan)
	if pd, _ := os.ReadFile(plan); !strings.Contains(string(pd), `"prefix": "https://kista.example/prod"`) {
		t.Fatalf("the plan: %s", pd)
	}
	got := admin(0, "bundle", "export", "-plan", plan, "-unsigned", "-o", filepath.Join(dir, "b.unsigned"))
	if !strings.Contains(got, "fetched 1") || !strings.Contains(got, "lists key "+prodFP) {
		t.Fatalf("export of the short prefix: %s", got)
	}
}
