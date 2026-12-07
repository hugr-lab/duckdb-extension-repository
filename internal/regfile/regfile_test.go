package regfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// /dev/stdin redirected from a regular file is read: the path names a device node on some systems
// (macOS), the opened file is the regular one.
func TestReadStdin(t *testing.T) {
	if os.Getenv("REGFILE_READ_STDIN") != "" {
		data, err := Read("/dev/stdin", 64)
		fmt.Printf("%q %v", data, err)
		return
	}
	if _, err := os.Stat("/dev/stdin"); err != nil {
		t.Skip("no /dev/stdin here")
	}
	file := filepath.Join(t.TempDir(), "key.pub")
	if err := os.WriteFile(file, []byte("a key"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		size int
		want string
	}{{5, `"a key" <nil>`}, {65, "is larger than 64 bytes"}} {
		if err := os.WriteFile(file, []byte("a key"+strings.Repeat("!", c.size-5)), 0o644); err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestReadStdin$")
		cmd.Env = append(os.Environ(), "REGFILE_READ_STDIN=1")
		cmd.Stdin = in
		out, err := cmd.Output()
		in.Close()
		if err != nil || !strings.Contains(string(out), c.want) {
			t.Fatalf("%d bytes: %s %v", c.size, out, err)
		}
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l")
	if err := os.Symlink("f", link); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for _, max := range []int64{-1, 5, 6} {
		if data, err := Read(file, max); err != nil || string(data) != "12345" {
			t.Fatalf("max %d: %q %v", max, data, err)
		}
		if data, err := ReadIn(root, "f", max); err != nil || string(data) != "12345" {
			t.Fatalf("in a root, max %d: %q %v", max, data, err)
		}
	}
	// the operator's own file may be a link; a file of a tree may not
	if data, err := Read(link, -1); err != nil || string(data) != "12345" {
		t.Fatalf("a link: %q %v", data, err)
	}
	for name, got := range map[string]func() ([]byte, error){
		"over its bound":           func() ([]byte, error) { return Read(file, 4) },
		"over its bound in a root": func() ([]byte, error) { return ReadIn(root, "f", 4) },
		"a directory":              func() ([]byte, error) { return Read(dir, -1) },
		"a directory in a root":    func() ([]byte, error) { return ReadIn(root, ".", -1) },
		"a device":                 func() ([]byte, error) { return Read(os.DevNull, -1) },
		"a link in a root":         func() ([]byte, error) { return ReadIn(root, "l", -1) },
		"a missing file":           func() ([]byte, error) { return Read(filepath.Join(dir, "none"), -1) },
	} {
		data, err := got()
		if err == nil || data != nil {
			t.Errorf("%s: read %q", name, data)
			continue
		}
		want := "is not a regular file"
		switch {
		case strings.HasPrefix(name, "over"):
			want = "is larger than 4 bytes"
		case name == "a missing file":
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
