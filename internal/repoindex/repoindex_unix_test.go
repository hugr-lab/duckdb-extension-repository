//go:build unix

package repoindex

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// An extension file that is not a regular file is refused by its type, never opened: opening a FIFO
// would wait for a writer.
func TestRefusalsOfSpecialFiles(t *testing.T) {
	s := newSigner(t)
	ext, _ := extension(t, s, "linux_amd64", "1.0", "code")
	fifo := func(rel string) func(string) {
		return func(dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, filepath.FromSlash(rel)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	refusal{name: "a FIFO for an extension", want: "v2.0.0/linux_amd64/y.duckdb_extension.gz: it is not a regular file"}.
		run(t, s, ext, fifo("v2.0.0/linux_amd64/y.duckdb_extension.gz"))
	refusal{name: "a FIFO where an info goes", want: "v2.0.0/linux_amd64/x.info.json cannot be written: something that is not a regular file is in its place"}.
		run(t, s, ext, fifo("v2.0.0/linux_amd64/x.info.json"))
}

// A directory the run cannot write into: the error says that nothing was replaced, and the
// directories the run made for its other files are gone again.
func TestFailureBeforeReplacing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	s := newSigner(t)
	dir := t.TempDir()
	tree(t, dir, s)
	locked := filepath.Join(dir, "v2.0.0", "osx_arm64")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	before := files(t, dir)
	res, err := Run(context.Background(), opts(dir, s))
	if err == nil || !strings.Contains(err.Error(), "writing v2.0.0/osx_arm64/otel.info.json: ") ||
		!strings.Contains(err.Error(), "(nothing of the tree was replaced)") || len(res.Files) != 0 {
		t.Fatalf("got %v, %v", err, res.Files)
	}
	if !maps.Equal(before, files(t, dir)) {
		t.Fatal("a failed run changed the tree")
	}
	for _, d := range []string{".well-known", "-"} {
		if _, err := os.Stat(filepath.Join(dir, d)); !os.IsNotExist(err) {
			t.Fatalf("a failed run left the directory %s", d)
		}
	}
}
