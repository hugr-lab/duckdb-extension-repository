package main

import (
	"bytes"
	"crypto/rsa"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/app"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

// kista repo index over a tree of one signed extension: the files it prints are the ones to upload,
// in order, and the root verifies by the key.
func TestRepoIndex(t *testing.T) {
	ext, _ := writeExtension(t)
	key := filepath.Join(filepath.Dir(ext), "key.pem")
	tree := t.TempDir()
	data, err := os.ReadFile(ext)
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(tree, "v2.0.0", "linux_amd64")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, "x.duckdb_extension"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(t.TempDir(), "meta.yaml")
	if err := os.WriteFile(meta, []byte("extensions:\n  x: {summary: An extension, license: MIT}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"repo", "index", "-dir", tree, "-key", key, "-meta", meta}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := ".well-known/duckdb-extension-repo.json\nv2.0.0/linux_amd64/x.info.json\n-/index/x.info.json\n-/index.info.json\n"
	if stdout.String() != want {
		t.Fatalf("files:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "kista repo index: 1 build of 1 name, signed by sha256:") {
		t.Fatalf("summary: %s", stderr.String())
	}
	s, err := signer.OpenFile(key)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(tree, "-", "index.info.json"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := info.VerifyRoot(file, map[string]*rsa.PublicKey{extfile.Fingerprint(s.Public()): s.Public()})
	if err != nil || len(root.Names) != 1 || root.Names[0].Name != "x" {
		t.Fatalf("root %+v: %v", root, err)
	}
	part, err := os.ReadFile(filepath.Join(tree, "-", "index", "x.info.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := info.DecodePart(part, root.Names[0])
	if err != nil || p.Meta == nil || p.Meta.Summary != "An extension" || p.Meta.License != "MIT" {
		t.Fatalf("part %+v: %v", p, err)
	}

	// usage errors exit 2 and print the help with the upload order; a failure exits 1
	for _, c := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"repo"}, 2, "artifacts and infos, then parts, the root last"},
		{[]string{"repo", "index"}, 2, "kista repo index: -dir and -key are required\n\nusage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree}, 2, "kista repo index: -dir and -key are required\n\nusage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", key, "extra"}, 2, "kista repo index: unexpected argument \"extra\"\n\nusage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", key, "-sign"}, 2, "kista repo index: flag provided but not defined: -sign\n\nusage: kista repo index"},
		{[]string{"repo", "index", "-h"}, 2, "usage: kista repo index"},
		{[]string{"repo", "sign"}, 2, "usage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", "vault:acme/prod"}, 1, "give -config <file|env:NAME>"},
		{[]string{"repo", "index", "-dir", tree, "-key", filepath.Join(tree, "none.pem")}, 1, "kista repo index: signer:"},
		{[]string{"repo", "index", "-dir", filepath.Join(tree, "none"), "-key", key}, 1, "kista repo index:"},
		{[]string{"repo", "index", "-dir", tree, "-key", key, "-meta", filepath.Join(tree, "none.yaml")}, 1, "none.yaml"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(c.args, &stdout, &stderr); code != c.code || !strings.Contains(stderr.String(), c.out) || stdout.Len() != 0 {
			t.Errorf("%v: exit %d, want %d; stderr %q lacks %q; stdout %q", c.args, code, c.code, stderr.String(), c.out, stdout.String())
		}
	}
}

// With -config, -key is a signer reference resolved by the configuration's key sources, as a
// channel key's registration resolves one; no database is opened.
func TestRepoIndexSignerReference(t *testing.T) {
	ext, _ := writeExtension(t)
	keyDir := filepath.Dir(ext) // holds key.pem, the key that signed the extension
	tree := t.TempDir()
	data, err := os.ReadFile(ext)
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(tree, "v2.0.0", "linux_amd64")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, "x.duckdb_extension"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "none", "k.db") // never opened: its directory does not exist
	yaml := "profile: dev\nstore: { kind: sqlite, sqlite: { path: " + db + " } }\nsigners: { file_dir: " + keyDir + " }\n"
	cfg := filepath.Join(dir, "kista.yaml")
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, config := range []string{cfg, "env:REPO_INDEX_CONFIG"} {
		var stdout, stderr bytes.Buffer
		code := repoCmd([]string{"index", "-config", config, "-dir", tree, "-key", "file:key.pem"}, []string{"REPO_INDEX_CONFIG=" + yaml}, &stdout, &stderr)
		if code != 0 || !strings.HasSuffix(stdout.String(), "-/index.info.json\n") {
			t.Fatalf("%s: exit %d: %s%s", config, code, stdout.String(), stderr.String())
		}
	}
	s, err := signer.OpenFile(filepath.Join(keyDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(tree, "-", "index.info.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := info.VerifyRoot(file, map[string]*rsa.PublicKey{extfile.Fingerprint(s.Public()): s.Public()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(db)); !os.IsNotExist(err) {
		t.Fatal("the configuration's database was touched")
	}

	for _, c := range []struct {
		args []string
		out  string
	}{
		{[]string{"-config", cfg, "-key", "vault:acme/prod"}, `no source named "vault"`},
		{[]string{"-config", cfg, "-key", "file:none.pem"}, "none.pem"},
		{[]string{"-config", cfg, "-key", filepath.Join(keyDir, "key.pem")}, "keysource: reference not allowed"},
		{[]string{"-config", filepath.Join(dir, "none.yaml"), "-key", "file:key.pem"}, "config:"},
		{[]string{"-config", "env:REPO_INDEX_NONE", "-key", "file:key.pem"}, "REPO_INDEX_NONE is not set"},
	} {
		var stdout, stderr bytes.Buffer
		if code := repoCmd(append([]string{"index", "-dir", tree}, c.args...), nil, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), c.out) {
			t.Errorf("%v: exit %d, stderr %q lacks %q", c.args, code, stderr.String(), c.out)
		}
	}
}

// The configuration the docs show for -config (website/docs/static-repository.md) is a valid one,
// and its source takes the reference shown: only the vault itself is missing here.
func TestRepoIndexDocsConfig(t *testing.T) {
	yaml := `store: { kind: sqlite, sqlite: { path: /var/lib/kista/unused.db } }
signers:
  sources:
    - name: transit
      kind: vault
      allow: ["ext-"]
      vault:
        address: https://vault.example.org
        mount: transit
        software_keys: true
        auth: { kind: token_file, token_file: /run/secrets/vault-token }
`
	cfg, err := config.Load("env:REPO_INDEX_CONFIG", []string{"REPO_INDEX_CONFIG=" + yaml})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := app.KeySources(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Parse("transit:ext-prod:v1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Parse("transit:other:v1"); err == nil {
		t.Fatal("a key outside the allow list was taken")
	}
}
