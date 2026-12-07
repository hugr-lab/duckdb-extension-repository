package repoindex

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

var limits = release.MetaLimits{SummaryMax: 160, LicenseMax: 100, URLMax: 400,
	Icon: icon.Limits{MaxBytes: 256 << 10, MinSide: 64, MaxSide: 512}}

func newSigner(t *testing.T) signer.Signer {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key.pem")
	if err := signer.GenerateKeyFile(p); err != nil {
		t.Fatal(err)
	}
	s, err := signer.OpenFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// extension is a small extension signed by s, and its body hash.
func extension(t *testing.T, s signer.Signer, platform, version, code string) (signed []byte, bodyHash string) {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: platform, DuckDBVersion: "v2.0.0", ExtensionVersion: version, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	body := append(append([]byte(code), extfile.MetadataPrefix...), block[:]...)
	h, _, err := extfile.HashBody(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := s.Sign(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	return append(body, sig...), h.String()
}

func gz(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func put(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, root, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func pngIcon(t *testing.T, side int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, side, side))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func opts(dir string, s signer.Signer) Options {
	return Options{Dir: dir, Signer: s, Limits: limits, MaxBody: 1 << 20, Now: func() time.Time { return t0 }}
}

// tree lays out the same repository in dir each time: acl 1.4.2 at the flat path (plain and .gz) and
// at its versioned path, acl 1.4.1 at its versioned path only, and otel for another platform in the
// flat layout as .gz alone. It answers the body hashes of acl 1.4.2 and 1.4.1.
func tree(t *testing.T, dir string, s signer.Signer) (new, old string) {
	t.Helper()
	a2, new := extension(t, s, "linux_amd64", "1.4.2", "acl two")
	a1, old := extension(t, s, "linux_amd64", "1.4.1", "acl one")
	o, _ := extension(t, s, "osx_arm64", "0.3.0", "otel")
	put(t, dir, "v2.0.0/linux_amd64/acl.duckdb_extension", a2)
	put(t, dir, "v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a2))
	put(t, dir, "acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a2))
	put(t, dir, "acl/1.4.1/v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a1))
	put(t, dir, "v2.0.0/osx_arm64/otel.duckdb_extension.gz", gz(t, o))
	put(t, dir, "index.html", []byte("<p>extensions</p>")) // anything else is left alone
	return new, old
}

// verify reads an index as a mirror does: the root by the key, each part by its hash in the root,
// each info by its hash in its part. It answers the parts by name.
func verify(t *testing.T, dir string, pub *rsa.PublicKey) (info.Root, map[string]info.Part) {
	t.Helper()
	root, err := info.VerifyRoot(get(t, dir, info.RootPath), map[string]*rsa.PublicKey{extfile.Fingerprint(pub): pub})
	if err != nil {
		t.Fatal(err)
	}
	if !root.Complete() || root.PackageType != "duckdb_extension" || len(root.Issuers) != 0 {
		t.Fatalf("root: %+v", root)
	}
	parts := map[string]info.Part{}
	for _, n := range root.Names {
		p, err := info.DecodePart(get(t, dir, info.PartPath(n.Name)), n)
		if err != nil {
			t.Fatalf("part %s: %v", n.Name, err)
		}
		if p.Skipped.Total() != 0 {
			t.Fatalf("part %s: skipped %+v", n.Name, p.Skipped)
		}
		for _, b := range p.Builds {
			i, err := info.DecodeInfo(get(t, dir, b.Href), n.Name, b)
			if err != nil {
				t.Fatalf("info %s: %v", b.Href, err)
			}
			if len(i.Artifacts) != 0 || i.Skipped.Total() != 0 {
				t.Fatalf("info %s: %+v", b.Href, i)
			}
		}
		parts[n.Name] = p
	}
	return root, parts
}

func TestIndexBothLayouts(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	newHash, oldHash := tree(t, dir, s)
	res, err := Run(context.Background(), opts(dir, s))
	if err != nil {
		t.Fatal(err)
	}
	root, parts := verify(t, dir, s.Public())
	if root.IssuedAt != "2026-12-07T10:00:00Z" || len(root.Names) != 2 || root.Names[0].Name != "acl" || root.Names[1].Name != "otel" {
		t.Fatalf("root: %+v", root)
	}
	if res.Names != 2 || res.Builds != 3 || res.Key != extfile.Fingerprint(s.Public()) {
		t.Fatalf("result: %+v", res)
	}

	// one build is one row, wherever it sits: 1.4.2 is at two paths, its part names the versioned one
	acl := parts["acl"]
	want := []info.Build{
		{Version: "1.4.1", Platform: "linux_amd64", BodyHash: oldHash, Href: "acl/1.4.1/v2.0.0/linux_amd64/acl.info.json"},
		{Version: "1.4.2", Platform: "linux_amd64", BodyHash: newHash, Href: "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json"},
	}
	for i := range want {
		want[i].Info = acl.Builds[i].Info
	}
	if !slices.Equal(acl.Builds, want) || len(acl.Revoked) != 0 || acl.Meta != nil || acl.Icon != nil {
		t.Fatalf("acl: %+v", acl)
	}
	// and its info is the same bytes at each
	flat, versioned := get(t, dir, "v2.0.0/linux_amd64/acl.info.json"), get(t, dir, "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json")
	if !bytes.Equal(flat, versioned) || info.Sum(flat) != acl.Builds[1].Info {
		t.Fatalf("the info differs between its paths:\n%s\n%s", flat, versioned)
	}
	if otel := parts["otel"]; len(otel.Builds) != 1 || otel.Builds[0].Href != "v2.0.0/osx_arm64/otel.info.json" {
		t.Fatalf("otel: %+v", otel)
	}

	// .well-known was missing: written with the key, and first; then infos, parts, the root last
	wantFiles := []string{WellKnownPath,
		"acl/1.4.1/v2.0.0/linux_amd64/acl.info.json", "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json",
		"v2.0.0/linux_amd64/acl.info.json", "v2.0.0/osx_arm64/otel.info.json",
		"-/index/acl.info.json", "-/index/otel.info.json", "-/index.info.json"}
	if !slices.Equal(res.Files, wantFiles) {
		t.Fatalf("files: %q", res.Files)
	}
	if _, err := checkWellKnown(dir, s.Public(), res.Key); err != nil {
		t.Fatalf("the written .well-known: %v", err)
	}
	if string(get(t, dir, "index.html")) != "<p>extensions</p>" {
		t.Fatal("a file that is not the index's was touched")
	}
}

// files reads every regular file under dir, by its path.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A second run from a clean checkout writes the same infos, parts and artifacts: only the root's
// issued_at moves. A run over its own output writes the same again.
func TestSecondRunFromCleanCheckout(t *testing.T) {
	s := newSigner(t)
	metaDir := t.TempDir()
	put(t, metaDir, "acl.png", pngIcon(t, 64))
	put(t, metaDir, "meta.yaml", []byte("acl:\n  summary: Access control\n  icon: acl.png\n"))
	run := func(at time.Time) (string, map[string]string) {
		dir := t.TempDir()
		_, old := tree(t, dir, s)
		if err := os.RemoveAll(filepath.Join(dir, "acl/1.4.1")); err != nil {
			t.Fatal(err)
		}
		put(t, metaDir, "revoked.yaml", fmt.Appendf(nil, "- {name: acl, version: 1.4.1, platform: linux_amd64, body_hash: %s, state: yanked}\n", old))
		o := opts(dir, s)
		o.Meta, o.Revoked, o.Now = filepath.Join(metaDir, "meta.yaml"), filepath.Join(metaDir, "revoked.yaml"), func() time.Time { return at }
		if _, err := Run(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		return dir, files(t, dir)
	}
	dir, first := run(t0)
	_, second := run(t0.Add(48 * time.Hour))
	if first[info.RootPath] == second[info.RootPath] {
		t.Fatal("the root did not move with issued_at")
	}
	delete(second, info.RootPath)
	for p, data := range first {
		if p != info.RootPath && second[p] != data {
			t.Errorf("%s differs between two runs", p)
		}
		delete(second, p)
	}
	if len(second) != 0 {
		t.Fatalf("the second run wrote other files: %v", second)
	}
	// over its own output, at the same time: every byte again, the root included
	o := opts(dir, s)
	o.Meta, o.Revoked = filepath.Join(metaDir, "meta.yaml"), filepath.Join(metaDir, "revoked.yaml")
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Files, WellKnownPath) {
		t.Fatal(".well-known was written again")
	}
	if again := files(t, dir); len(again) != len(first) {
		t.Fatalf("%d files, then %d", len(first), len(again))
	} else {
		for p, data := range first {
			if again[p] != data {
				t.Errorf("%s differs over its own output", p)
			}
		}
	}
}

func TestMetaAndRevoked(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	_, old := tree(t, dir, s)
	if err := os.RemoveAll(filepath.Join(dir, "acl/1.4.1")); err != nil { // taken back: served at no path
		t.Fatal(err)
	}
	in := t.TempDir()
	iconBytes := pngIcon(t, 64)
	put(t, in, "icons/acl.png", iconBytes)
	put(t, in, "meta.yaml", []byte(`acl:
  summary: "  Access control for DuckDB  "
  docs: https://example.org/acl/docs
  homepage: https://example.org/acl
  repository: https://example.org/src/acl
  license: Apache-2.0
  icon: icons/acl.png
otel:
  summary: Traces
`))
	gone := strings.Repeat("ab", 32)
	put(t, in, "revoked.yaml", fmt.Appendf(nil, `- name: tresor
  version: 2.0.0
  platform: linux_amd64
  body_hash: %s
  state: withdrawn
  reason: a leaked key
- {name: acl, version: 1.4.1, platform: linux_amd64, body_hash: %s, state: yanked}
- {name: acl, version: 1.4.0, platform: linux_amd64, body_hash: %s, state: blocked, reason: broken}
`, gone, old, gone))
	o := opts(dir, s)
	o.Meta, o.Revoked = filepath.Join(in, "meta.yaml"), filepath.Join(in, "revoked.yaml")
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	root, parts := verify(t, dir, s.Public())
	if len(root.Names) != 3 || res.Builds != 2 {
		t.Fatalf("root %+v, result %+v", root, res)
	}
	acl := parts["acl"]
	if *acl.Meta != (info.Meta{Summary: "Access control for DuckDB", Docs: "https://example.org/acl/docs", Homepage: "https://example.org/acl",
		Repository: "https://example.org/src/acl", License: "Apache-2.0"}) {
		t.Fatalf("meta: %+v", acl.Meta)
	}
	sum := info.Sum(iconBytes)
	if acl.Icon == nil || *acl.Icon != (info.Ref{Href: "-/artifacts/acl/" + sum, SHA256: sum, Size: int64(len(iconBytes))}) {
		t.Fatalf("icon: %+v", acl.Icon)
	}
	if !bytes.Equal(get(t, dir, acl.Icon.Href), iconBytes) {
		t.Fatal("the artifact is not the icon")
	}
	if res.Files[1] != acl.Icon.Href { // after .well-known, before the infos
		t.Fatalf("files: %q", res.Files)
	}
	wantRevoked := []info.Revoked{
		{Version: "1.4.0", Platform: "linux_amd64", BodyHash: gone, State: "blocked", Reason: "broken"},
		{Version: "1.4.1", Platform: "linux_amd64", BodyHash: old, State: "yanked"},
	}
	if !slices.Equal(acl.Revoked, wantRevoked) || len(acl.Builds) != 1 {
		t.Fatalf("acl: %+v", acl)
	}
	if otel := parts["otel"]; otel.Meta.Summary != "Traces" || otel.Icon != nil {
		t.Fatalf("otel: %+v", otel)
	}
	// a name with nothing left but what was taken back still has a part: it only takes away
	tresor := parts["tresor"]
	if len(tresor.Builds) != 0 || len(tresor.Revoked) != 1 || tresor.Revoked[0].State != "withdrawn" || tresor.Revoked[0].Reason != "a leaked key" {
		t.Fatalf("tresor: %+v", tresor)
	}
}

// Every refusal names the file and writes nothing.
func TestRefusals(t *testing.T) {
	s, other := newSigner(t), newSigner(t)
	ext, hash := extension(t, s, "linux_amd64", "1.0", "code")
	foreign, _ := extension(t, other, "linux_amd64", "1.0", "code")
	otherBuild, _ := extension(t, s, "linux_amd64", "1.0", "other code")
	const flat = "v2.0.0/linux_amd64/x.duckdb_extension"
	wellKnown := func(sg signer.Signer) []byte {
		data, err := checkWellKnown(t.TempDir(), sg.Public(), extfile.Fingerprint(sg.Public()))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	notPNG := []byte("GIF89a")
	cases := []struct {
		name          string
		tree          map[string][]byte // beside or instead of the one good file
		noGood        bool
		meta, revoked string
		want          string
	}{
		{name: "a signature of another key", tree: map[string][]byte{"v2.0.0/linux_amd64/y.duckdb_extension": foreign},
			want: "v2.0.0/linux_amd64/y.duckdb_extension: its signature does not verify by the key sha256:"},
		{name: "a signature of another key, gzipped", noGood: true, tree: map[string][]byte{flat + ".gz": gz(t, foreign)},
			want: flat + ".gz: its signature does not verify"},
		{name: "a .well-known without the key", tree: map[string][]byte{WellKnownPath: wellKnown(other)},
			want: "duckdb-extension-repo.json does not list the key sha256:"},
		{name: "a .well-known that is not JSON", tree: map[string][]byte{WellKnownPath: []byte("keys")}, want: "is not valid"},
		{name: "an empty tree", noGood: true, want: "holds no extension file"},
		{name: "neither layout", tree: map[string][]byte{"linux_amd64/x.duckdb_extension": ext}, want: "linux_amd64/x.duckdb_extension: it is in neither layout"},
		{name: "a versioned path of another name", tree: map[string][]byte{"y/1.0/v2.0.0/linux_amd64/x.duckdb_extension": ext}, want: "neither layout"},
		{name: "another platform's directory", tree: map[string][]byte{"v2.0.0/osx_arm64/x.duckdb_extension": ext}, want: "its footer names the platform linux_amd64"},
		{name: "another version's directory", tree: map[string][]byte{"x/2.0/v2.0.0/linux_amd64/x.duckdb_extension": ext}, want: "its footer names the version 1.0"},
		{name: "not a DuckDB version", tree: map[string][]byte{"latest/linux_amd64/x.duckdb_extension": ext}, want: "latest/linux_amd64/x.duckdb_extension: "},
		{name: "a name DuckDB never requests", tree: map[string][]byte{"v2.0.0/linux_amd64/http.duckdb_extension": ext}, want: "http.duckdb_extension: "},
		{name: "not an extension", tree: map[string][]byte{"v2.0.0/linux_amd64/y.duckdb_extension": []byte("text")}, want: "y.duckdb_extension: "},
		{name: "not gzip", tree: map[string][]byte{flat + ".gz": ext}, want: flat + ".gz: a malformed gzip file"},
		{name: "two builds in one directory", tree: map[string][]byte{flat + ".gz": gz(t, otherBuild)}, want: flat + ".gz: it is another build than x.duckdb_extension beside it"},

		{name: "meta: an unknown key", meta: "x:\n  summary: s\n  description: long\n", want: "field description not found"},
		{name: "meta: malformed", meta: "x: [summary", want: "not in the file's format"},
		{name: "meta: a list", meta: "- x\n", want: "not in the file's format"},
		{name: "meta: an alias", meta: "x: &a\n  summary: s\ny: *a\n", want: "anchors and aliases are not read"},
		{name: "meta: a merge key", meta: "x:\n  <<: {summary: s}\n", want: "merge keys are not read"},
		{name: "meta: a key twice", meta: "x:\n  summary: s\n  summary: t\n", want: "already defined"},
		{name: "meta: a name twice", meta: "x: {summary: s}\nx: {summary: t}\n", want: "already defined"},
		{name: "meta: two documents", meta: "x: {summary: s}\n---\nx: {summary: t}\n", want: "one YAML document"},
		{name: "meta: a name the tree has not", meta: "y: {summary: s}\n", want: "y: the tree has no build of that name"},
		{name: "meta: a long summary", meta: "x: {summary: " + strings.Repeat("a", 161) + "}\n", want: "x: store: invalid: the summary is at most 160 characters"},
		{name: "meta: a summary of two lines", meta: "x: {summary: \"a\\nb\"}\n", want: "plain text on one line"},
		{name: "meta: a long licence", meta: "x: {license: " + strings.Repeat("a", 101) + "}\n", want: "the license is at most 100"},
		{name: "meta: a link that is not https", meta: "x: {homepage: \"http://example.org\"}\n", want: "homepage is an absolute https URL"},
		{name: "meta: a link with credentials", meta: "x: {docs: \"https://u:p@example.org\"}\n", want: "docs is an absolute https URL"},
		{name: "meta: an icon that is missing", meta: "x: {icon: none.png}\n", want: "x: icon: "},
		{name: "meta: an icon that is not a PNG", meta: "x: {icon: bad.png}\n", want: "bad.png: icon: refused"},
		{name: "meta: an icon too small", meta: "x: {icon: small.png}\n", want: "64 to 512 pixels"},

		{name: "revoked: an unknown key", revoked: "- {name: x, version: 0.9, platform: linux_amd64, body_hash: " + hash + ", state: yanked, by: me}\n", want: "field by not found"},
		{name: "revoked: malformed", revoked: "- {name: x", want: "not in the file's format"},
		{name: "revoked: a map", revoked: "revoked: []\n", want: "not in the file's format"},
		{name: "revoked: an alias", revoked: "- &r {name: x, version: 0.9, platform: linux_amd64, body_hash: " + hash + ", state: yanked}\n- *r\n", want: "anchors and aliases are not read"},
		{name: "revoked: no state", revoked: "- {name: x, version: 0.9, platform: linux_amd64, body_hash: " + hash + "}\n", want: "row 1: state is withdrawn, blocked or yanked"},
		{name: "revoked: an unknown state", revoked: "- {name: x, version: 0.9, platform: linux_amd64, body_hash: " + hash + ", state: gone}\n", want: "state is withdrawn, blocked or yanked"},
		{name: "revoked: a hash that is not one", revoked: "- {name: x, version: 0.9, platform: linux_amd64, body_hash: ABC, state: yanked}\n", want: "body_hash is 64 lowercase hex"},
		{name: "revoked: no version", revoked: "- {name: x, platform: linux_amd64, body_hash: " + hash + ", state: yanked}\n", want: "row 1: store: invalid: extension version"},
		{name: "revoked: a name outside the grammar", revoked: "- {name: X, version: 0.9, platform: linux_amd64, body_hash: " + hash + ", state: yanked}\n", want: "extension name"},
		{name: "revoked: a reason of two lines", revoked: "- {name: x, version: 0.9, platform: linux_amd64, body_hash: " + hash + ", state: yanked, reason: \"a\\nb\"}\n", want: "reason is printable text"},
		{name: "revoked: a row twice", revoked: strings.Repeat("- {name: x, version: 0.9, platform: linux_amd64, body_hash: "+hash+", state: yanked}\n", 2), want: "row 2: x 0.9 linux_amd64"},
		{name: "revoked: a build still in the tree", revoked: "- {name: x, version: \"1.0\", platform: linux_amd64, body_hash: " + hash + ", state: yanked}\n",
			want: "is revoked and still in the tree, in v2.0.0/linux_amd64"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, in := t.TempDir(), t.TempDir()
			if !c.noGood {
				put(t, dir, flat, ext)
			}
			for rel, data := range c.tree {
				put(t, dir, rel, data)
			}
			put(t, in, "bad.png", notPNG)
			put(t, in, "small.png", pngIcon(t, 16))
			o := opts(dir, s)
			if c.meta != "" {
				put(t, in, "meta.yaml", []byte(c.meta))
				o.Meta = filepath.Join(in, "meta.yaml")
			}
			if c.revoked != "" {
				put(t, in, "revoked.yaml", []byte(c.revoked))
				o.Revoked = filepath.Join(in, "revoked.yaml")
			}
			before := files(t, dir)
			_, err := Run(context.Background(), o)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if after := files(t, dir); len(after) != len(before) {
				t.Fatalf("a refused run wrote: %d files, then %d", len(before), len(after))
			}
		})
	}
}

// A -meta or -revoked path that is not a regular file is refused, not read: no size bounds either
// file, so this is what stands against a wrong path.
func TestInputsAreRegularFiles(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	for _, p := range []string{t.TempDir(), os.DevNull} {
		for _, set := range []func(*Options){func(o *Options) { o.Meta = p }, func(o *Options) { o.Revoked = p }} {
			o := opts(dir, s)
			set(&o)
			if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), p+" is not a regular file") {
				t.Fatalf("%s: got %v", p, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "-")); !os.IsNotExist(err) {
		t.Fatal("a refused run wrote the index")
	}
}

// A .well-known that lists the key, among others, is left as it is.
func TestWellKnownKept(t *testing.T) {
	s, other := newSigner(t), newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	a, _ := extfile.MarshalPublicKeyPEM(other.Public())
	b, _ := extfile.MarshalPublicKeyBase64(s.Public())
	doc := fmt.Appendf(nil, `{"signature_keys": [%q, %q]}`, a, b)
	put(t, dir, WellKnownPath, doc)
	res, err := Run(context.Background(), opts(dir, s))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Files, WellKnownPath) || !bytes.Equal(get(t, dir, WellKnownPath), doc) {
		t.Fatal(".well-known was rewritten")
	}
}

// The format's sizes are refused, never cut: a part whose revoked rows do not fit is not written,
// and nothing else is.
func TestPartOverTheFormatsSize(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	var rows bytes.Buffer
	reason := strings.Repeat("r", 400)
	for i := range 9000 {
		fmt.Fprintf(&rows, "- {name: acl, version: 0.0.%d, platform: linux_amd64, body_hash: %064x, state: yanked, reason: %s}\n", i, i, reason)
	}
	in := t.TempDir()
	put(t, in, "revoked.yaml", rows.Bytes())
	o := opts(dir, s)
	o.Revoked = filepath.Join(in, "revoked.yaml")
	before := files(t, dir)
	_, err := Run(context.Background(), o)
	if !errors.Is(err, info.ErrSize) || !strings.Contains(err.Error(), "-/index/acl.info.json") {
		t.Fatalf("got %v", err)
	}
	if after := files(t, dir); len(after) != len(before) {
		t.Fatal("a refused run wrote files")
	}
}

// The path a part names for a build at several: a versioned one before a flat one, then byte order.
func TestCompareHref(t *testing.T) {
	hrefs := []string{"v2.0.1/p/x.info.json", "x/1.0/v2.0.1/p/x.info.json", "v2.0.0/p/x.info.json", "x/1.0/v2.0.0/p/x.info.json"}
	if got := slices.MinFunc(hrefs, compareHref); got != "x/1.0/v2.0.0/p/x.info.json" {
		t.Fatal(got)
	}
	if got := slices.MinFunc(hrefs[:1:1], compareHref); got != hrefs[0] {
		t.Fatal(got)
	}
	if got := slices.MinFunc([]string{hrefs[0], hrefs[2]}, compareHref); got != hrefs[2] {
		t.Fatal(got)
	}
}
