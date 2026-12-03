package info

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The package is the formats alone: the release service, the store and the configuration must be
// able to import it, so it imports none of them, nor anything that does (the attachment service,
// the blob service, an upstream). Its own packages are the statement's leaf, the extension file's
// and the signer's interface.
func TestImportsNoService(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", ".")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go list: %v", err) // no toolchain beside the test binary
	}
	const module = "github.com/hugr-lab/duckdb-extension-repository/internal/"
	allowed := map[string]bool{"info": true, "statement": true, "extfile": true, "signer": true}
	for _, pkg := range strings.Fields(string(out)) {
		if rest, ours := strings.CutPrefix(pkg, module); ours && !allowed[rest] {
			t.Errorf("internal/info imports internal/%s: it stays free of the store, the release service and the configuration", rest)
		}
		if pkg == "database/sql" {
			t.Error("internal/info reaches a database")
		}
	}
}
