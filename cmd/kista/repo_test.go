package main

import (
	"bytes"
	"crypto/rsa"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if err := os.WriteFile(meta, []byte("x: {summary: An extension, license: MIT}\n"), 0o644); err != nil {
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
	if !strings.Contains(stderr.String(), "1 builds of 1 names, signed by sha256:") {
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
		{[]string{"repo", "index"}, 2, "usage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree}, 2, "usage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", key, "extra"}, 2, "usage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", key, "-sign"}, 2, "usage: kista repo index"},
		{[]string{"repo", "sign"}, 2, "usage: kista repo index"},
		{[]string{"repo", "index", "-dir", tree, "-key", "vault:acme/prod"}, 1, "a key source's reference is resolved by a server's signers configuration"},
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
