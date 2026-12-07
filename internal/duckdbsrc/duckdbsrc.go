// Package duckdbsrc reads duckdb/community-extensions' extension names from its sources: a source
// tarball streamed into memory. It parses text only, and never executes what it read. Nothing calls
// it since spec 0052 removed the reserved names: spec 0050's phase 6 (the community metadata pass)
// reads the tarball with it.
package duckdbsrc

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
)

// CommunityTarball is GitHub's (codeload) tarball of duckdb/community-extensions; a ref (a tag, a
// branch or a commit) follows.
const CommunityTarball = "https://codeload.github.com/duckdb/community-extensions/tar.gz/"

var (
	nameRE    = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	commitRE  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ymlNameRE = regexp.MustCompile(`(?m)^extension:[ \t]*\r?\n(?:[ \t]+.*\n)*?  name:[ \t]*["']?([A-Za-z0-9_]+)["']?[ \t]*\r?$`)
)

// maxNames bounds a list read: DuckDB has some hundreds of community extensions.
const maxNames = 2000

// CommunityNames reads duckdb/community-extensions' extension names: each extensions/<dir>, and the
// name its description.yml gives.
func CommunityNames(fsys fs.FS) ([]string, error) {
	set := map[string]bool{}
	dirs, err := fs.ReadDir(fsys, "extensions")
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		if n := strings.ToLower(d.Name()); nameRE.MatchString(n) {
			set[n] = true
		}
		y, err := fs.ReadFile(fsys, path.Join("extensions", d.Name(), "description.yml"))
		if err != nil {
			continue
		}
		if m := ymlNameRE.FindStringSubmatch(string(y)); m != nil {
			if n := strings.ToLower(m[1]); nameRE.MatchString(n) {
				set[n] = true
			}
		}
	}
	if len(set) == 0 {
		return nil, errors.New("no community extensions found")
	}
	if len(set) > maxNames {
		return nil, fmt.Errorf("%d community extensions read: more than this kista takes", len(set))
	}
	return sorted(set), nil
}

// CommunityFiles says which of duckdb/community-extensions' paths CommunityNames reads.
func CommunityFiles(p string, dir bool) bool {
	parts := strings.Split(p, "/")
	if dir {
		return len(parts) == 2 && parts[0] == "extensions"
	}
	return len(parts) == 3 && parts[0] == "extensions" && parts[2] == "description.yml"
}

// Bounds of a read: the files kept (each entry counts at least minEntry), the entries kept, and
// the tarball inflated.
const (
	maxKept     = 64 << 20
	maxFile     = 16 << 20
	minEntry    = 512
	maxEntries  = 20000
	maxInflated = 8 << 30
)

// Bounds of a download: the tarball (the repository is a few MB) and its pace.
const (
	maxTarball = 256 << 20
	timeout    = 10 * time.Minute
	minRate    = 16 << 10
)

// ErrFetch is a tarball that could not be read.
var ErrFetch = errors.New("duckdbsrc: the tarball could not be read")

// Community streams the gzip tarball of duckdb/community-extensions at url through egress and
// returns its extension names and the commit git archive wrote, which is required.
func Community(ctx context.Context, fetch *egress.Client, url string) ([]string, string, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := fetch.Download(ctx, url, egress.DownloadOptions{MaxBytes: maxTarball, Timeout: timeout, MinRate: minRate}, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	src, commit, err := Read(pr, CommunityFiles)
	if err == nil {
		_, _ = io.Copy(io.Discard, pr) // the stream's tail (padding after the archive's end)
	}
	pr.CloseWithError(errors.New("duckdbsrc: read ended")) // a download still writing stops
	if derr := <-done; derr != nil && err == nil {
		err = derr
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s: %w", ErrFetch, url, err)
	}
	if commit == "" {
		return nil, "", fmt.Errorf("%w: %s names no commit (a tarball git archive wrote does)", ErrFetch, url)
	}
	names, err := CommunityNames(src)
	if err != nil {
		return nil, "", err
	}
	return slices.Compact(names), commit, nil
}

// Read reads a gzip tarball and keeps in memory the files and directories keep takes (by their path
// below the tarball's top directory). It returns them and the commit the tarball was made from (the
// pax comment git archive writes; "" when there is none).
func Read(r io.Reader, keep func(p string, dir bool) bool) (fs.FS, string, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, "", err
	}
	tr := tar.NewReader(&capped{r: zr, left: maxInflated})
	out := fstest.MapFS{}
	var commit string
	kept, entries := 0, 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if c := h.PAXRecords["comment"]; commitRE.MatchString(c) {
				commit = c
			}
			continue
		}
		_, p, ok := strings.Cut(strings.TrimSuffix(h.Name, "/"), "/")
		if !ok || p == "" || !fs.ValidPath(p) {
			continue
		}
		dir := h.Typeflag == tar.TypeDir
		if !dir && h.Typeflag != tar.TypeReg || !keep(p, dir) {
			continue
		}
		entries++
		kept += max(int(h.Size), minEntry)
		if entries > maxEntries || h.Size > maxFile || kept > maxKept {
			return nil, "", fmt.Errorf("%s: more than this kista reads", p)
		}
		switch {
		case dir:
			out[p] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		default:
			b, err := io.ReadAll(io.LimitReader(tr, h.Size))
			if err != nil {
				return nil, "", err
			}
			out[p] = &fstest.MapFile{Data: b, Mode: 0o644}
		}
	}
	return out, commit, nil
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// capped fails a read past its bound, where a LimitReader would end the tarball quietly.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errors.New("the tarball inflates past what this kista reads")
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}
