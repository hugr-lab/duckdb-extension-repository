//go:build unix

package repoindex

import (
	"path/filepath"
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
