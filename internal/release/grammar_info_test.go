package release_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
)

// The index's files (internal/info, spec 0050) name extensions, versions and platforms by a copy of
// this package's grammars, since info imports no service. The two must agree: a revoked row of a
// build this kista holds must never be left out of a part as "outside the grammar". The intended
// differences are written here: a reader of the files is no stricter than a writer of releases, so
// info takes the names DuckDB never requests and the wasm platforms, which release refuses.
func TestInfoGrammarsAreReleases(t *testing.T) {
	long := strings.Repeat("a", 64)
	for _, s := range []string{"acl", "duckdb_acl", "a", "0", "_", long, long + "a", "", "ACL", "a-b", "a.b", "a b", "a/b", "../a", "h3", "con", "http", "nul",
		"lpt1", "é", "a\x00"} {
		refused := map[string]bool{"con": true, "http": true, "nul": true, "lpt1": true}[s]
		if got, want := info.ValidName(s), release.ValidName(s) == nil || refused; got != want {
			t.Errorf("name %q: info %v, release %v (a name DuckDB never requests: %v)", s, got, release.ValidName(s) == nil, refused)
		}
	}
	for _, s := range []string{"1.4.2", "v1.0.0-rc.1+build", "1_0", "a", long, long + "a", "", ".", "..", "...", "1/2", "1 2", "1:2", "1%2", "é", "1\n"} {
		if got, want := info.ValidVersion(s), release.ValidExtVersion(s) == nil; got != want {
			t.Errorf("version %q: info %v, release %v", s, got, want)
		}
	}
	for _, s := range []string{"linux_amd64", "osx_arm64", "windows_amd64_mingw", "a", long, long + "a", "", "Linux", "linux-amd64", "linux/amd64", "linux amd64",
		"wasm_eh", "wasm_mvp", "wasm"} {
		wasm := strings.HasPrefix(s, "wasm")
		if got, want := info.ValidPlatform(s), release.ValidPlatform(s) == nil || wasm; got != want {
			t.Errorf("platform %q: info %v, release %v (wasm: %v)", s, got, release.ValidPlatform(s) == nil, wasm)
		}
	}
}
