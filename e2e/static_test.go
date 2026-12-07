package e2e

import (
	"bufio"
	"crypto/rsa"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

// A static repository with an index (spec 0050 phase 2): a tree of extensions signed by one key,
// indexed by kista repo index and served by a plain file server. DuckDB installs from it by its
// prefix, in both layouts, and reads the key from the .well-known file the command wrote; a reader
// of the index verifies the root by that key and finds every part and info bound by its hash.
func TestStaticRepositoryIndex(t *testing.T) {
	b := needBuild(t)
	tmp := t.TempDir()
	keyFile := filepath.Join(tmp, "key.pem")
	if err := signer.GenerateKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	s, err := signer.OpenFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	k := keyFrom(t, s)

	// the tree: a C++ extension at the flat and at its versioned path, a C API one at the flat path
	r := newRepo(t, b)
	const demo, capi = "loadable_extension_demo", "demo_capi"
	ext, _ := r.signed(demo, k)
	version := ext.Metadata.ExtensionVersion
	r.add(demo, k, "")
	r.add(demo, k, version)
	r.add(capi, k, "")

	metaFile, revokedFile := filepath.Join(tmp, "meta.yaml"), filepath.Join(tmp, "revoked.yaml")
	if err := os.WriteFile(metaFile, []byte("extensions:\n  "+demo+":\n    summary: DuckDB's demo extension\n    homepage: https://duckdb.org\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := strings.Repeat("0a", 32)
	if err := os.WriteFile(revokedFile, fmt.Appendf(nil, "revoked:\n- {name: %s, version: 0.0.1, platform: %s, body_hash: %q, state: yanked, reason: broken}\n",
		capi, b.platform, gone), 0o644); err != nil {
		t.Fatal(err)
	}

	// the command itself, built from this checkout
	kista := filepath.Join(tmp, "kista")
	if out, err := exec.Command("go", "build", "-o", kista, "../cmd/kista").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(kista, "repo", "index", "-dir", r.dir, "-key", keyFile, "-meta", metaFile, "-revoked", revokedFile).CombinedOutput()
	if err != nil {
		t.Fatalf("kista repo index: %v\n%s", err, out)
	}
	t.Logf("kista repo index:\n%s", out)

	// one address for the tree, as a real host has: plain HTTP and TLS on one port, because DuckDB
	// with httpfs reads .well-known at the prefix as written and downloads extensions over https
	prefix := serveBoth(t, r.dir)

	// DuckDB's built-in client, the key given: the flat layout, a C API build, the versioned layout
	res := newSession(t, b, nil).exec(
		createRepo("r", prefix, k.pem),
		"INSTALL "+demo+" FROM r",
		"LOAD "+demo+" FROM r",
		"SELECT test_alias_hello()",
		"INSTALL "+capi+" FROM r",
		"LOAD "+capi+" FROM r",
		"SELECT add_numbers_together(40, 2)",
	)
	mustOK(t, res)
	if got := res[6].Rows[0][0]; got != "42" {
		t.Fatalf("add_numbers_together: %v", got)
	}
	mustOK(t, newSession(t, b, nil).exec(
		createRepo("r", prefix, k.pem),
		"INSTALL "+demo+" FROM r VERSION "+sqlString(version),
		"LOAD "+demo+" FROM r",
		"SELECT test_alias_hello()",
	))
	// with httpfs, the repository is registered by its prefix alone: the key is the one the command
	// wrote into .well-known, and an install from it verifies by that key
	stmts := append(bootstrapHTTPFS(t, b, k),
		createRepo("r", prefix),
		"SELECT unnest(key_fingerprints) FROM duckdb_extension_repositories() WHERE repository_name = 'r'",
		"INSTALL "+demo+" FROM r",
		"LOAD "+demo+" FROM r",
		"SELECT test_alias_hello()",
	)
	res = newSession(t, b, nil).exec(stmts...)
	mustOK(t, res)
	if got := res[bootstrapLen+1].Rows[0][0]; got != k.fp {
		t.Fatalf("the repository's key is %v, want %s", got, k.fp)
	}

	// the index, fetched over HTTP and read with the format's own readers: the root by the pinned key,
	// each part by its hash in the root, each info by its hash in its part
	fetch := func(rel string) []byte {
		t.Helper()
		resp, err := http.Get(prefix + "/" + rel)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, info.MaxSize+1))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %s %v", rel, resp.Status, err)
		}
		return data
	}
	root, err := info.VerifyRoot(fetch(info.RootPath), map[string]*rsa.PublicKey{k.fp: s.Public()})
	if err != nil {
		t.Fatal(err)
	}
	if !root.Complete() || root.PackageType != "duckdb_extension" || root.IssuedAt == "" || len(root.Names) != 2 ||
		root.Names[0].Name != capi || root.Names[1].Name != demo {
		t.Fatalf("root: %+v", root)
	}
	if _, err := info.VerifyRoot(fetch(info.RootPath), map[string]*rsa.PublicKey{}); err == nil {
		t.Fatal("the root verified without its key pinned")
	}
	builds := 0
	for _, n := range root.Names {
		part, err := info.DecodePart(fetch(info.PartPath(n.Name)), n)
		if err != nil {
			t.Fatalf("part %s: %v", n.Name, err)
		}
		if part.Skipped.Total() != 0 || len(part.Builds) != 1 {
			t.Fatalf("part %s: %+v", n.Name, part)
		}
		for _, bd := range part.Builds {
			if bd.Platform != b.platform || bd.Info == "" {
				t.Fatalf("build: %+v", bd)
			}
			in, err := info.DecodeInfo(fetch(bd.Href), n.Name, bd)
			if err != nil {
				t.Fatalf("info %s: %v", bd.Href, err)
			}
			if len(in.Artifacts) != 0 || in.Skipped.Total() != 0 {
				t.Fatalf("info %s: %+v", bd.Href, in)
			}
			builds++
		}
		switch n.Name {
		case demo:
			// one build at two paths: listed once, by its versioned path, the same bytes at the flat one
			bd := part.Builds[0]
			flat := b.versionDir + "/" + b.platform + "/" + demo + info.Suffix
			if bd.Version != version || bd.Href != demo+"/"+version+"/"+flat || info.Sum(fetch(flat)) != bd.Info {
				t.Fatalf("build: %+v", bd)
			}
			if part.Meta == nil || part.Meta.Summary != "DuckDB's demo extension" || part.Meta.Homepage != "https://duckdb.org" {
				t.Fatalf("meta: %+v", part.Meta)
			}
		case capi:
			if len(part.Revoked) != 1 || part.Revoked[0] != (info.Revoked{Version: "0.0.1", Platform: b.platform, BodyHash: gone, State: "yanked", Reason: "broken"}) {
				t.Fatalf("revoked: %+v", part.Revoked)
			}
		}
	}
	if builds != 2 {
		t.Fatalf("%d builds", builds)
	}
}

// serveBoth serves a directory with the harness's plain file server on one port that answers both
// plain HTTP and TLS (by the test CA), and returns its http:// address.
func serveBoth(t *testing.T, dir string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs := &fileServer{root: dir}
	srv := &http.Server{Handler: http.HandlerFunc(fs.serve)}
	both := eitherListener{l, &tls.Config{Certificates: []tls.Certificate{testCA(t).leaf}}}
	go func() { _ = srv.Serve(both) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + l.Addr().String()
}

// eitherListener hands a connection that opens with a TLS handshake to TLS, and any other on as it
// is.
type eitherListener struct {
	net.Listener
	cfg *tls.Config
}

func (l eitherListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	p := peeked{c, bufio.NewReader(c)}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	first, err := p.r.Peek(1)
	_ = c.SetReadDeadline(time.Time{})
	if err == nil && first[0] == 0x16 { // a TLS handshake record
		return tls.Server(p, l.cfg), nil
	}
	return p, nil
}

type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p peeked) Read(b []byte) (int, error) { return p.r.Read(b) }
