package repoindex

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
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

// extensionOf is a small extension with the footer m, signed by s, and its body hash.
func extensionOf(t *testing.T, s signer.Signer, m extfile.Metadata, code string) (signed []byte, bodyHash string) {
	t.Helper()
	block, err := extfile.EncodeMetadata(m)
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

// extension is a C++ extension for DuckDB v2.0.0.
func extension(t *testing.T, s signer.Signer, platform, version, code string) (signed []byte, bodyHash string) {
	t.Helper()
	return extensionOf(t, s, extfile.Metadata{Platform: platform, DuckDBVersion: "v2.0.0", ExtensionVersion: version, ABI: extfile.ABICPP}, code)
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

func pngIcon(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// wellKnown is a .well-known file listing the signers' keys, as PEM.
func wellKnown(t *testing.T, member string, signers ...signer.Signer) []byte {
	t.Helper()
	var list []string
	for _, s := range signers {
		k, err := extfile.MarshalPublicKeyPEM(s.Public())
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, k)
	}
	data, err := json.Marshal(map[string][]string{member: list})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func opts(dir string, s signer.Signer) Options {
	return Options{Dir: dir, Signer: s, Limits: limits, MaxBody: 1 << 20, Now: func() time.Time { return t0 }}
}

// tree lays out the same repository in dir each time: acl 1.4.2 at the flat path (plain and .gz) and
// at its versioned path, acl 1.4.1 at its versioned path only, and otel for another platform in the
// flat layout as .gz alone. It answers the body hashes of acl 1.4.2 and 1.4.1.
func tree(t *testing.T, dir string, s signer.Signer) (newHash, oldHash string) {
	t.Helper()
	a2, newHash := extension(t, s, "linux_amd64", "1.4.2", "acl two")
	a1, oldHash := extension(t, s, "linux_amd64", "1.4.1", "acl one")
	o, _ := extension(t, s, "osx_arm64", "0.3.0", "otel")
	put(t, dir, "v2.0.0/linux_amd64/acl.duckdb_extension", a2)
	put(t, dir, "v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a2))
	put(t, dir, "acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a2))
	put(t, dir, "acl/1.4.1/v2.0.0/linux_amd64/acl.duckdb_extension.gz", gz(t, a1))
	put(t, dir, "v2.0.0/osx_arm64/otel.duckdb_extension.gz", gz(t, o))
	put(t, dir, "index.html", []byte("<p>extensions</p>")) // anything else is left alone
	return newHash, oldHash
}

func readRoot(t *testing.T, dir string, pub *rsa.PublicKey) info.Root {
	t.Helper()
	root, err := info.VerifyRoot(get(t, dir, info.RootPath), map[string]*rsa.PublicKey{extfile.Fingerprint(pub): pub})
	if err != nil {
		t.Fatal(err)
	}
	if !root.Complete() || root.PackageType != "duckdb_extension" || len(root.Issuers) != 0 {
		t.Fatalf("root: %+v", root)
	}
	return root
}

// verify reads an index as its reader does: the root by the key, each part by its hash in the root,
// each info by its hash in its part. It answers the parts by name.
func verify(t *testing.T, dir string, pub *rsa.PublicKey) (info.Root, map[string]info.Part) {
	t.Helper()
	root := readRoot(t, dir, pub)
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

// files reads every file under dir, by its path; a link is its target, anything else that is not a
// regular file its mode.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&os.ModeSymlink != 0:
			out[rel], err = os.Readlink(p)
			out[rel] = "-> " + out[rel]
		case !d.Type().IsRegular():
			out[rel] = d.Type().String()
		default:
			var data []byte
			data, err = os.ReadFile(p)
			out[rel] = string(data)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIndexBothLayouts(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	newHash, oldHash := tree(t, dir, s)
	// what is under the index's own directories is no extension of the tree, whatever its name
	put(t, dir, "-/v2.0.0/x.duckdb_extension", []byte("not one"))
	put(t, dir, "-/artifacts/acl/old", []byte("an old icon"))
	put(t, dir, ".well-known/v2.0.0/x.duckdb_extension.gz", []byte("nor this"))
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
	if !bytes.Equal(get(t, dir, WellKnownPath), wellKnown(t, "signature_keys", s)) {
		t.Fatalf("the written .well-known: %s", get(t, dir, WellKnownPath))
	}
	all := files(t, dir)
	if all["index.html"] != "<p>extensions</p>" || all["-/artifacts/acl/old"] != "an old icon" || all["-/v2.0.0/x.duckdb_extension"] != "not one" {
		t.Fatal("a file that is not this run's was touched")
	}
	for p := range all {
		if strings.Contains(p, tempPrefix) {
			t.Fatalf("a temporary file was left: %s", p)
		}
	}
}

// The tree may be named through a link: only what is inside it may not be one.
func TestDirThroughALink(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	link := filepath.Join(t.TempDir(), "site")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), opts(link, s)); err != nil {
		t.Fatal(err)
	}
	verify(t, dir, s.Public())
}

// A C API build is served under every DuckDB version that takes its C API: one build at two flat
// paths, whose DuckDB versions its footer does not name.
func TestCAPIBuildUnderTwoDuckDBVersions(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	ext, hash := extensionOf(t, s, extfile.Metadata{Platform: "linux_amd64", CAPIVersion: "v1.2.0", ExtensionVersion: "0.1.0", ABI: extfile.ABICStruct}, "capi")
	put(t, dir, "v2.0.1/linux_amd64/capi.duckdb_extension.gz", gz(t, ext))
	put(t, dir, "v2.0.0/linux_amd64/capi.duckdb_extension.gz", gz(t, ext))
	res, err := Run(context.Background(), opts(dir, s))
	if err != nil {
		t.Fatal(err)
	}
	_, parts := verify(t, dir, s.Public())
	want := info.Build{Version: "0.1.0", Platform: "linux_amd64", BodyHash: hash, Href: "v2.0.0/linux_amd64/capi.info.json"}
	if b := parts["capi"].Builds; len(b) != 1 || res.Builds != 1 {
		t.Fatalf("builds: %+v", b)
	} else if want.Info = b[0].Info; b[0] != want {
		t.Fatalf("build: %+v", b[0])
	}
	if !bytes.Equal(get(t, dir, "v2.0.0/linux_amd64/capi.info.json"), get(t, dir, "v2.0.1/linux_amd64/capi.info.json")) {
		t.Fatal("the info differs between its paths")
	}
}

// A second run from a clean checkout writes the same infos, parts and artifacts, and a root that
// says the same but for issued_at. A run over its own output writes the same again.
func TestSecondRunFromCleanCheckout(t *testing.T) {
	s := newSigner(t)
	metaDir := t.TempDir()
	put(t, metaDir, "acl.png", pngIcon(t, 64, 64))
	put(t, metaDir, "meta.yaml", []byte("extensions:\n  acl:\n    summary: Access control\n    icon: acl.png\n"))
	run := func(at time.Time) (string, map[string]string) {
		dir := t.TempDir()
		_, old := tree(t, dir, s)
		if err := os.RemoveAll(filepath.Join(dir, "acl/1.4.1")); err != nil {
			t.Fatal(err)
		}
		put(t, metaDir, "revoked.yaml", fmt.Appendf(nil, "revoked:\n- {name: acl, version: 1.4.1, platform: linux_amd64, body_hash: %q, state: yanked}\n", old))
		o := opts(dir, s)
		o.Meta, o.Revoked, o.Now = filepath.Join(metaDir, "meta.yaml"), filepath.Join(metaDir, "revoked.yaml"), func() time.Time { return at }
		if _, err := Run(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		return dir, files(t, dir)
	}
	dir, first := run(t0)
	dir2, second := run(t0.Add(48 * time.Hour))
	a, b := readRoot(t, dir, s.Public()), readRoot(t, dir2, s.Public())
	if a.IssuedAt != "2026-12-07T10:00:00Z" || b.IssuedAt != "2026-12-09T10:00:00Z" {
		t.Fatalf("issued_at: %s, %s", a.IssuedAt, b.IssuedAt)
	}
	if b.IssuedAt = a.IssuedAt; a.V != b.V || a.PackageType != b.PackageType || a.Partial != b.Partial || !slices.Equal(a.Names, b.Names) ||
		len(a.Issuers)+len(b.Issuers) != 0 {
		t.Fatalf("the roots say different things:\n%+v\n%+v", a, b)
	}
	whole := maps.Clone(first)
	delete(first, info.RootPath)
	delete(second, info.RootPath)
	if !maps.Equal(first, second) {
		t.Fatalf("two runs wrote different files:\n%v\n%v", slices.Sorted(maps.Keys(first)), slices.Sorted(maps.Keys(second)))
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
	if !maps.Equal(files(t, dir), whole) {
		t.Fatal("a run over its own output wrote something else")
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
	iconBytes := pngIcon(t, 64, 64)
	put(t, in, "icons/acl.png", iconBytes)
	put(t, in, "meta.yaml", []byte(`# what the repository says about its extensions
extensions:
  acl:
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
	put(t, in, "revoked.yaml", fmt.Appendf(nil, `revoked:
- name: tresor
  version: 2.0.0
  platform: linux_amd64
  body_hash: %s
  state: withdrawn
  reason: a leaked key
- {name: acl, version: 1.4.1, platform: linux_amd64, body_hash: %q, state: yanked}
- {name: acl, version: "1.10", platform: linux_amd64, body_hash: %s, state: blocked, reason: broken}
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
		{Version: "1.10", Platform: "linux_amd64", BodyHash: gone, State: "blocked", Reason: "broken"},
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

// A file that holds no document, or a list that holds nothing, lists nothing.
func TestEmptyInputs(t *testing.T) {
	s := newSigner(t)
	for _, c := range [][2]string{{"", ""}, {"# nothing yet\n", "# nothing yet\n"}, {"extensions: {}\n", "revoked: []\n"},
		{"extensions:\n  acl: {}\n  otel: {summary: \"\"}\n", "revoked: []\n"}} {
		dir, in := t.TempDir(), t.TempDir()
		tree(t, dir, s)
		put(t, in, "meta.yaml", []byte(c[0]))
		put(t, in, "revoked.yaml", []byte(c[1]))
		o := opts(dir, s)
		o.Meta, o.Revoked = filepath.Join(in, "meta.yaml"), filepath.Join(in, "revoked.yaml")
		if _, err := Run(context.Background(), o); err != nil {
			t.Fatalf("%q: %v", c, err)
		}
		_, parts := verify(t, dir, s.Public())
		if p := parts["acl"]; p.Meta != nil || len(p.Revoked) != 0 || len(p.Builds) != 2 {
			t.Fatalf("%q: %+v", c, p)
		}
	}
}

// refusal is a tree and its inputs that a run refuses: beside the one good file, x 1.0 for
// linux_amd64 at the flat path.
type refusal struct {
	name          string
	tree          map[string][]byte // files beside the good one
	links         map[string]string // links to make: path -> target
	noGood        bool
	maxBody       int64
	meta, revoked string
	want          string
}

func (c refusal) run(t *testing.T, s signer.Signer, good []byte, prepare func(dir string)) {
	t.Run(c.name, func(t *testing.T) {
		dir, in := t.TempDir(), t.TempDir()
		if !c.noGood {
			put(t, dir, flatX, good)
		}
		for rel, data := range c.tree {
			put(t, dir, rel, data)
		}
		for rel, target := range c.links {
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		}
		if prepare != nil {
			prepare(dir)
		}
		put(t, in, "bad.png", []byte("GIF89a"))
		put(t, in, "small.png", pngIcon(t, 16, 16))
		put(t, in, "wide.png", pngIcon(t, 128, 64))
		put(t, in, "big.png", append(pngIcon(t, 64, 64), make([]byte, 256<<10)...))
		o := opts(dir, s)
		if c.maxBody != 0 {
			o.MaxBody = c.maxBody
		}
		if c.meta != "" {
			put(t, in, "meta.yaml", []byte(c.meta))
			o.Meta = filepath.Join(in, "meta.yaml")
		}
		if c.revoked != "" {
			put(t, in, "revoked.yaml", []byte(c.revoked))
			o.Revoked = filepath.Join(in, "revoked.yaml")
		}
		before := files(t, dir)
		res, err := Run(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("got %v, want %q", err, c.want)
		}
		for _, internal := range []string{"store: invalid", "icon: refused", "extfile:"} {
			if strings.Contains(err.Error(), internal) {
				t.Errorf("the refusal carries %q: %v", internal, err)
			}
		}
		if after := files(t, dir); !maps.Equal(before, after) || len(res.Files) != 0 {
			t.Fatalf("a refused run changed the tree: %v, then %v (%v)", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)), res.Files)
		}
	})
}

const flatX = "v2.0.0/linux_amd64/x.duckdb_extension"

// Every refusal says why, names the file, and leaves the tree as it was.
func TestRefusals(t *testing.T) {
	s, other := newSigner(t), newSigner(t)
	ext, hash := extension(t, s, "linux_amd64", "1.0", "code")
	foreign, _ := extension(t, other, "linux_amd64", "1.0", "code")
	otherBuild, _ := extension(t, s, "linux_amd64", "1.0", "other code")
	large, _ := extension(t, s, "linux_amd64", "1.0", strings.Repeat("code", 500))
	fp := extfile.Fingerprint(s.Public())
	row := func(members string) string {
		return "revoked:\n- {name: x, platform: linux_amd64, state: yanked, " + members + "}\n"
	}
	quoted := `"` + hash + `"`
	other9 := row(`version: "0.9", body_hash: ` + quoted)
	cases := []refusal{
		// the files
		{name: "a signature of another key", tree: map[string][]byte{"v2.0.0/linux_amd64/y.duckdb_extension": foreign},
			want: "v2.0.0/linux_amd64/y.duckdb_extension: its signature does not verify by the key " + fp + " (this command signs no extension)"},
		{name: "a signature of another key, gzipped", noGood: true, tree: map[string][]byte{flatX + ".gz": gz(t, foreign)},
			want: flatX + ".gz: its signature does not verify by the key " + fp},
		{name: "an empty tree", noGood: true, want: "holds no extension file (<name>.duckdb_extension or <name>.duckdb_extension.gz) in either layout"},
		{name: "neither layout", tree: map[string][]byte{"linux_amd64/x.duckdb_extension": ext},
			want: "linux_amd64/x.duckdb_extension: it is in neither layout: <duckdb version>/<platform>/<name>.duckdb_extension or"},
		{name: "under a directory named -, below the top", tree: map[string][]byte{"a/-/x.duckdb_extension": ext}, want: `a/-/x.duckdb_extension: DuckDB version "a" is neither a release tag`},
		{name: "a versioned path of another name", tree: map[string][]byte{"y/1.0/v2.0.0/linux_amd64/x.duckdb_extension": ext},
			want: "y/1.0/v2.0.0/linux_amd64/x.duckdb_extension: it is in neither layout"},
		{name: "another platform's directory", tree: map[string][]byte{"v2.0.0/osx_arm64/x.duckdb_extension": ext},
			want: "v2.0.0/osx_arm64/x.duckdb_extension: its footer names the platform linux_amd64"},
		{name: "another version's directory", tree: map[string][]byte{"x/2.0/v2.0.0/linux_amd64/x.duckdb_extension": ext},
			want: "x/2.0/v2.0.0/linux_amd64/x.duckdb_extension: its footer names the version 1.0"},
		{name: "another DuckDB version's directory", tree: map[string][]byte{"v2.0.1/linux_amd64/x.duckdb_extension": ext},
			want: "v2.0.1/linux_amd64/x.duckdb_extension: its footer names DuckDB v2.0.0"},
		{name: "not a DuckDB version", tree: map[string][]byte{"latest/linux_amd64/x.duckdb_extension": ext},
			want: `latest/linux_amd64/x.duckdb_extension: DuckDB version "latest" is neither a release tag nor a 10-character source id`},
		{name: "a name DuckDB never requests", tree: map[string][]byte{"v2.0.0/linux_amd64/http.duckdb_extension": ext},
			want: `v2.0.0/linux_amd64/http.duckdb_extension: DuckDB never requests "http" under that name`},
		{name: "not an extension", tree: map[string][]byte{"v2.0.0/linux_amd64/y.duckdb_extension": []byte("text")},
			want: "v2.0.0/linux_amd64/y.duckdb_extension: not a valid DuckDB extension"},
		{name: "not gzip", tree: map[string][]byte{flatX + ".gz": ext}, want: flatX + ".gz: a malformed gzip file"},
		{name: "a file over the largest body", noGood: true, maxBody: 600, tree: map[string][]byte{flatX: large}, want: flatX + ": input exceeds the maximum size"},
		{name: "a .gz that inflates over the largest body", maxBody: 600, tree: map[string][]byte{flatX + ".gz": gz(t, large)},
			want: flatX + ".gz: input exceeds the maximum size"},
		{name: "two builds in one directory", tree: map[string][]byte{flatX + ".gz": gz(t, otherBuild)},
			want: flatX + ".gz: it is another build than x.duckdb_extension beside it"},

		// links: none is followed, wherever it is
		{name: "a linked extension", links: map[string]string{"v2.0.0/linux_amd64/y.duckdb_extension": "x.duckdb_extension"},
			want: "a link in the tree is not followed: v2.0.0/linux_amd64/y.duckdb_extension"},
		{name: "a linked directory", links: map[string]string{"v2.0.1": "v2.0.0"}, want: "a link in the tree is not followed: v2.0.1"},
		{name: "a linked file that is no extension", links: map[string]string{"readme": "/etc/hosts"}, want: "a link in the tree is not followed: readme"},
		{name: "a linked index directory", links: map[string]string{"-": "v2.0.0"}, want: "a link in the tree is not followed: -"},
		{name: "a linked parts directory", links: map[string]string{"-/index": "../v2.0.0"}, want: "a link in the tree is not followed: -/index"},
		{name: "a linked artifacts directory", links: map[string]string{"-/artifacts/x": "/tmp"}, want: "a link in the tree is not followed: -/artifacts/x"},
		{name: "a linked root", links: map[string]string{"-/index.info.json": "../index.html"}, want: "a link in the tree is not followed: -/index.info.json"},
		{name: "a linked .well-known", links: map[string]string{".well-known": "v2.0.0"}, want: "a link in the tree is not followed: .well-known"},
		{name: "a linked .well-known file", links: map[string]string{WellKnownPath: "/etc/hosts"}, want: "a link in the tree is not followed: " + WellKnownPath},

		// what is in the way of the output
		{name: "a file where the parts go", tree: map[string][]byte{"-/index": []byte("x")}, want: "-/index/x.info.json cannot be written: -/index is not a directory"},
		{name: "a file named -", tree: map[string][]byte{"-": []byte("x")}, want: "-/index.info.json cannot be written: - is not a directory"},
		{name: "a file named .well-known", tree: map[string][]byte{".well-known": []byte("x")}, want: WellKnownPath + " cannot be written: .well-known is not a directory"},
		{name: "a directory where the root goes", tree: map[string][]byte{"-/index.info.json/keep": []byte("x")},
			want: "-/index.info.json cannot be written: something that is not a regular file is in its place"},
		{name: "a directory where an info goes", tree: map[string][]byte{"v2.0.0/linux_amd64/x.info.json/keep": []byte("x")},
			want: "v2.0.0/linux_amd64/x.info.json cannot be written"},

		// .well-known: the key, and no other
		{name: "a .well-known of another key", tree: map[string][]byte{WellKnownPath: wellKnown(t, "signature_keys", other)},
			want: WellKnownPath + ": it lists another key, " + extfile.Fingerprint(other.Public())},
		{name: "a .well-known of two keys", tree: map[string][]byte{WellKnownPath: wellKnown(t, "signature_keys", s, other)},
			want: "it lists another key, " + extfile.Fingerprint(other.Public()) + ": one key signs a tree's extensions and its index"},
		{name: "a .well-known of no key", tree: map[string][]byte{WellKnownPath: []byte(`{"signature_keys": []}`)}, want: "it does not list the key " + fp},
		{name: "a .well-known that is not JSON", tree: map[string][]byte{WellKnownPath: []byte("keys")}, want: WellKnownPath + ": it is not one JSON object"},
		{name: "a .well-known with the member in another case", tree: map[string][]byte{WellKnownPath: wellKnown(t, "Signature_Keys", s)},
			want: WellKnownPath + ": it is not one JSON object of members in lowercase, each once"},
		{name: "a .well-known with the member twice", tree: map[string][]byte{WellKnownPath: fmt.Appendf(nil, `{"signature_keys": [], "signature_keys": %s}`,
			wellKnown(t, "k", s)[len(`{"k":`):len(wellKnown(t, "k", s))-1])}, want: "each once"},
		{name: "a .well-known without the member", tree: map[string][]byte{WellKnownPath: wellKnown(t, "keys", s)}, want: "signature_keys is a list of keys"},
		{name: "a .well-known whose member is no list", tree: map[string][]byte{WellKnownPath: []byte(`{"signature_keys": "key"}`)}, want: "signature_keys is a list of keys"},
		{name: "a .well-known with an entry that is no key", tree: map[string][]byte{WellKnownPath: []byte(`{"signature_keys": ["AAAA"]}`)},
			want: "signature_keys[0] is not a key DuckDB takes"},
		{name: "a .well-known over DuckDB's size", tree: map[string][]byte{WellKnownPath: append(wellKnown(t, "signature_keys", s), bytes.Repeat([]byte(" "), 64<<10)...)},
			want: WellKnownPath + " is larger than 65536 bytes"},
		{name: "a .well-known that is a directory", tree: map[string][]byte{WellKnownPath + "/keep": []byte("x")}, want: WellKnownPath + " is not a regular file"},

		// -meta: the format
		{name: "meta: an unknown member", meta: "extensions:\n  x:\n    summary: s\n    description: long\n", want: `line 4: x has no member "description"`},
		{name: "meta: an unknown top-level key", meta: "extensions: {}\ndefaults: {}\n", want: `line 2: the file has no member "defaults"`},
		{name: "meta: no wrapper", meta: "x: {summary: s}\n", want: `the file has no member "x"`},
		{name: "meta: an empty mapping", meta: "{}\n", want: "the file is a mapping with the one key extensions"},
		{name: "meta: extensions without a value", meta: "extensions:\n", want: "line 1: extensions has no value: for none, write extensions: {}"},
		{name: "meta: a YAML 1.2 directive", meta: "%YAML 1.2\n---\nextensions: {}\n", want: "meta.yaml: it is not YAML"},
		{name: "meta: malformed", meta: "extensions: [summary", want: "meta.yaml: it is not YAML"},
		{name: "meta: a list", meta: "- x\n", want: "line 1: the file is a mapping"},
		{name: "meta: an entry without a value", meta: "extensions:\n  x:\n", want: "line 2: x is a mapping"},
		{name: "meta: an alias", meta: "extensions:\n  x: &a\n    summary: s\n  y: *a\n", want: "anchors and aliases are not read"},
		{name: "meta: a merge key", meta: "extensions:\n  x:\n    <<: {summary: s}\n", want: "line 3: merge keys are not read"},
		{name: "meta: an explicit tag", meta: "extensions:\n  x:\n    summary: !!binary aGVsbG8=\n", want: "line 3: explicit tags (!!binary) are not read"},
		{name: "meta: a member twice", meta: "extensions:\n  x:\n    summary: s\n    summary: t\n", want: `line 4: x has "summary" twice`},
		{name: "meta: a name twice", meta: "extensions:\n  x: {summary: s}\n  x: {summary: t}\n", want: `line 3: extensions has "x" twice`},
		{name: "meta: a null key", meta: "extensions:\n  ~: {summary: s}\n", want: "line 2: a key of extensions is text: quote it"},
		{name: "meta: a number for a name", meta: "extensions:\n  1: {summary: s}\n", want: "a key of extensions is text: quote it"},
		{name: "meta: a number for a summary", meta: "extensions:\n  x: {summary: 123}\n", want: "x: summary: YAML reads 123 as int, not as text: quote it"},
		{name: "meta: a boolean for a licence", meta: "extensions:\n  x: {license: true}\n", want: "x: license: YAML reads true as bool, not as text: quote it"},
		{name: "meta: a member without a value", meta: "extensions:\n  x:\n    summary:\n", want: "x: summary has no value: leave the member out"},
		{name: "meta: a list for a summary", meta: "extensions:\n  x: {summary: [a, b]}\n", want: "x: summary is text"},
		{name: "meta: two documents", meta: "extensions: {}\n---\nextensions: {}\n", want: "the file is one YAML document"},
		// -meta: the values
		{name: "meta: a name the tree has not", meta: "extensions:\n  y: {summary: s}\n", want: "meta.yaml: y: the tree has no build of that name and -revoked no row"},
		{name: "meta: a long summary", meta: "extensions:\n  x: {summary: " + strings.Repeat("a", 161) + "}\n", want: "meta.yaml: x: the summary is at most 160 characters (this one has 161)"},
		{name: "meta: a summary of two lines", meta: "extensions:\n  x: {summary: \"a\\nb\"}\n", want: "x: the summary is plain text on one line"},
		{name: "meta: a long licence", meta: "extensions:\n  x: {license: " + strings.Repeat("a", 101) + "}\n", want: "x: the license is at most 100 characters"},
		{name: "meta: a link that is not https", meta: "extensions:\n  x: {homepage: \"http://example.org\"}\n",
			want: "x: homepage is an absolute https URL without credentials: it begins with https://"},
		{name: "meta: a link with credentials", meta: "extensions:\n  x: {docs: \"https://u:p@example.org\"}\n", want: "x: docs is an absolute https URL without credentials: it names a user"},
		{name: "meta: a long link", meta: "extensions:\n  x: {repository: \"https://example.org/" + strings.Repeat("a", 400) + "\"}\n", want: "x: repository is an absolute https URL without credentials: at most 400 bytes"},
		{name: "meta: an icon that is missing", meta: "extensions:\n  x: {icon: none.png}\n", want: "meta.yaml: x: icon: "},
		{name: "meta: an icon that is not a PNG", meta: "extensions:\n  x: {icon: bad.png}\n", want: "bad.png: "},
		{name: "meta: an icon too small", meta: "extensions:\n  x: {icon: small.png}\n", want: "small.png: the icon is square, 64 to 512 pixels a side (this one is 16x16)"},
		{name: "meta: an icon that is not square", meta: "extensions:\n  x: {icon: wide.png}\n", want: "wide.png: the icon is square, 64 to 512 pixels a side (this one is 128x64)"},
		{name: "meta: an icon over the size", meta: "extensions:\n  x: {icon: big.png}\n", want: "big.png is larger than 262144 bytes"},

		// -revoked: the format
		{name: "revoked: an unknown member", revoked: row(`version: "0.9", body_hash: ` + quoted + `, by: me`), want: `line 2: row 1 has no member "by"`},
		{name: "revoked: an unknown top-level key", revoked: "revoked: []\nextensions: {}\n", want: `the file has no member "extensions"`},
		{name: "revoked: no wrapper", revoked: "- {name: x}\n", want: "line 1: the file is a mapping"},
		{name: "revoked: a mapping for the list", revoked: "revoked: {}\n", want: "revoked is a list"},
		{name: "revoked: revoked without a value", revoked: "revoked:\n", want: "line 1: revoked has no value: for none, write revoked: []"},
		{name: "revoked: malformed", revoked: "revoked:\n- {name: x", want: "revoked.yaml: it is not YAML"},
		{name: "revoked: a bare row", revoked: "revoked:\n-\n", want: "line 2: row 1 is a mapping"},
		{name: "revoked: a null row", revoked: "revoked:\n- ~\n", want: "line 2: row 1 is a mapping"},
		{name: "revoked: an alias", revoked: "revoked:\n- &r {name: x}\n- *r\n", want: "anchors and aliases are not read"},
		{name: "revoked: a version YAML reads as a number", revoked: row(`version: 1.10, body_hash: ` + quoted),
			want: "row 1: version: YAML reads 1.10 as float, not as text: quote it"},
		{name: "revoked: no version", revoked: row(`body_hash: ` + quoted), want: "revoked.yaml: row 1: version is required"},
		{name: "revoked: no hash", revoked: row(`version: "0.9"`), want: "row 1: body_hash is required"},
		{name: "revoked: no state", revoked: "revoked:\n- {name: x, version: \"0.9\", platform: linux_amd64, body_hash: " + quoted + "}\n", want: "row 1: state is required"},
		// -revoked: the values
		{name: "revoked: an unknown state", revoked: "revoked:\n- {name: x, version: \"0.9\", platform: linux_amd64, body_hash: " + quoted + ", state: gone}\n",
			want: "row 1: state is withdrawn, blocked or yanked"},
		{name: "revoked: a hash that is not one", revoked: row(`version: "0.9", body_hash: ABC`), want: "row 1: body_hash: a body hash is 64 lowercase hex digits, as kista ext inspect prints it"},
		{name: "revoked: a platform outside the grammar", revoked: "revoked:\n- {name: x, version: \"0.9\", platform: Linux, body_hash: " + quoted + ", state: yanked}\n",
			want: `row 1: platform "Linux"`},
		{name: "revoked: a name outside the grammar", revoked: "revoked:\n- {name: X, version: \"0.9\", platform: linux_amd64, body_hash: " + quoted + ", state: yanked}\n",
			want: `row 1: extension name "X" must match`},
		{name: "revoked: a reason of two lines", revoked: row(`version: "0.9", body_hash: ` + quoted + `, reason: "a\nb"`), want: "row 1: reason is on one line"},
		{name: "revoked: a reason in a block scalar", revoked: "revoked:\n- name: x\n  version: \"0.9\"\n  platform: linux_amd64\n  state: yanked\n  body_hash: " + quoted + "\n  reason: |\n    broken\n",
			want: "row 1: reason is on one line (a block scalar written with | or > keeps a line break at its end: quote the text instead)"},
		{name: "revoked: a reason with a control character", revoked: row(`version: "0.9", body_hash: ` + quoted + `, reason: "a\tb"`), want: "row 1: reason is printable text of at most 400 bytes"},
		{name: "revoked: a long reason", revoked: row(`version: "0.9", body_hash: ` + quoted + `, reason: ` + strings.Repeat("r", 401)), want: "row 1: reason is printable text of at most 400 bytes"},
		{name: "revoked: a row twice", revoked: other9 + strings.TrimPrefix(other9, "revoked:\n"), want: "row 2: x 0.9 linux_amd64 (" + hash + ") is listed twice"},
		{name: "revoked: a build still in the tree", revoked: row(`version: "1.0", body_hash: ` + quoted),
			want: "x 1.0 linux_amd64 (" + hash + ") is revoked and still in the tree, in v2.0.0/linux_amd64: a build taken back is served at no path"},
		{name: "revoked: a body still in the tree under another version", revoked: other9,
			want: "x 0.9 linux_amd64 (" + hash + ") is revoked and still in the tree as 1.0 linux_amd64, in v2.0.0/linux_amd64"},
	}
	for _, c := range cases {
		c.run(t, s, ext, nil)
	}
}

// A .well-known that lists the key, and only it, is left as it is, in either form DuckDB takes.
func TestWellKnownKept(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	a, _ := extfile.MarshalPublicKeyPEM(s.Public())
	b, _ := extfile.MarshalPublicKeyBase64(s.Public())
	doc := fmt.Appendf(nil, `{"signature_keys": [%q, %q], "comment": "ours"}`, a, b)
	put(t, dir, WellKnownPath, doc)
	res, err := Run(context.Background(), opts(dir, s))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Files, WellKnownPath) || !bytes.Equal(get(t, dir, WellKnownPath), doc) {
		t.Fatal(".well-known was rewritten")
	}
}

// A -meta or -revoked path that is not a regular file is refused before it is opened: no size
// bounds either file, so this is what stands against a wrong path.
func TestInputsAreRegularFiles(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	before := files(t, dir)
	for _, p := range []string{t.TempDir(), os.DevNull} {
		for _, set := range []func(*Options){func(o *Options) { o.Meta = p }, func(o *Options) { o.Revoked = p }} {
			o := opts(dir, s)
			set(&o)
			if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), p+" is not a regular file") {
				t.Fatalf("%s: got %v", p, err)
			}
		}
	}
	if !maps.Equal(files(t, dir), before) {
		t.Fatal("a refused run changed the tree")
	}
}

// The format's sizes are refused, never cut: a part whose revoked rows do not fit is not written,
// and nothing else is.
func TestPartOverTheFormatsSize(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	rows := bytes.NewBufferString("revoked:\n")
	reason := strings.Repeat("r", 400)
	for i := range 9000 {
		fmt.Fprintf(rows, "- {name: acl, version: 0.0.%d, platform: linux_amd64, body_hash: \"%064x\", state: yanked, reason: %s}\n", i, i, reason)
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
	if !maps.Equal(files(t, dir), before) {
		t.Fatal("a refused run changed the tree")
	}
}

// An I/O error while the files are put in place: the run says which files it replaced, leaves no
// temporary file, and the next run writes the index whole.
func TestFailureWhileReplacing(t *testing.T) {
	s := newSigner(t)
	real := rename
	t.Cleanup(func() { rename = real })
	for _, failAt := range []int{1, 4} {
		dir := t.TempDir()
		tree(t, dir, s)
		before := files(t, dir)
		calls := 0
		rename = func(r *os.Root, from, to string) error {
			if calls++; calls == failAt {
				return errors.New("the disk is gone")
			}
			return real(r, from, to)
		}
		res, err := Run(context.Background(), opts(dir, s))
		after := files(t, dir)
		for p := range after {
			if strings.Contains(p, tempPrefix) {
				t.Fatalf("a temporary file was left: %s", p)
			}
		}
		if failAt == 1 {
			for _, d := range []string{".well-known", "-"} { // made by this run, for nothing
				if _, serr := os.Stat(filepath.Join(dir, d)); !os.IsNotExist(serr) {
					t.Fatalf("a failed run left the directory %s", d)
				}
			}
			if err == nil || !strings.Contains(err.Error(), "the disk is gone (nothing of the tree was replaced)") || len(res.Files) != 0 || !maps.Equal(before, after) {
				t.Fatalf("got %v, %v", err, res.Files)
			}
		} else {
			replaced := []string{WellKnownPath, "acl/1.4.1/v2.0.0/linux_amd64/acl.info.json", "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json"}
			want := "the disk is gone (already replaced: " + strings.Join(replaced, ", ") + "; the rest was not: run again)"
			if err == nil || !strings.Contains(err.Error(), want) || !slices.Equal(res.Files, replaced) || len(after) != len(before)+3 {
				t.Fatalf("got %v, %v", err, res.Files)
			}
			if _, has := after[info.RootPath]; has {
				t.Fatal("the root was written before what it names")
			}
		}
		rename = real
		if _, err := Run(context.Background(), opts(dir, s)); err != nil {
			t.Fatal(err)
		}
		verify(t, dir, s.Public())
	}
}

// countingSigner counts what its key was asked to sign.
type countingSigner struct {
	signer.Signer
	signed int
}

func (c *countingSigner) Sign(ctx context.Context, h extfile.BodyHash) ([]byte, error) {
	c.signed++
	return c.Signer.Sign(ctx, h)
}

// A refused run asks the key for nothing: the places of the output are checked before the root is
// signed. A run that writes signs once.
func TestRefusedRunSignsNothing(t *testing.T) {
	s := &countingSigner{Signer: newSigner(t)}
	dir := t.TempDir()
	tree(t, dir, s)
	s.signed = 0 // the extensions were signed with it
	put(t, dir, "-", []byte("in the way"))
	if _, err := Run(context.Background(), opts(dir, s)); err == nil || !strings.Contains(err.Error(), "- is not a directory") || s.signed != 0 {
		t.Fatalf("got %v, %d signatures", err, s.signed)
	}
	if err := os.Remove(filepath.Join(dir, "-")); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), opts(dir, s)); err != nil || s.signed != 1 {
		t.Fatalf("got %v, %d signatures", err, s.signed)
	}
}

// What a killed run left in the directories a run writes to is removed: files of the command's own
// prefix, and nothing else.
func TestLeftoverTemporaryFiles(t *testing.T) {
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	left := []string{"-/" + tempPrefix + "OLD", "-/index/" + tempPrefix + "OLD", "v2.0.0/linux_amd64/" + tempPrefix + "OLD", ".well-known/" + tempPrefix + "OLD"}
	for _, p := range left {
		put(t, dir, p, []byte("half a file"))
	}
	put(t, dir, "-/index/.kista-other", []byte("not ours"))
	put(t, dir, "docs/"+tempPrefix+"OLD", []byte("where this run writes nothing"))
	// a refused run removes nothing
	put(t, dir, "x/y.duckdb_extension", []byte("in neither layout"))
	before := files(t, dir)
	if _, err := Run(context.Background(), opts(dir, s)); err == nil || !maps.Equal(before, files(t, dir)) {
		t.Fatalf("got %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), opts(dir, s)); err != nil {
		t.Fatal(err)
	}
	after := files(t, dir)
	for _, p := range left {
		if _, has := after[p]; has {
			t.Errorf("%s was left", p)
		}
	}
	if after["-/index/.kista-other"] != "not ours" || after["docs/"+tempPrefix+"OLD"] != "where this run writes nothing" {
		t.Fatal("a file that is not a leftover of this run's directories was removed")
	}
	verify(t, dir, s.Public())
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
