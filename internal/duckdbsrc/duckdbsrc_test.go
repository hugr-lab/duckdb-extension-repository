package duckdbsrc_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/duckdbsrc"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
)

const commit = "d54cbbe0123456789abcdef0123456789abcdef0"

// tarball is a source tarball as git archive (GitHub's codeload) writes one: a pax global header
// naming the commit, then everything under one top directory.
func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}))
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if strings.HasSuffix(n, "/") {
			must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: n, Mode: 0o755}))
			continue
		}
		must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o644, Size: int64(len(files[n]))}))
		_, err := tw.Write([]byte(files[n]))
		must(err)
	}
	must(tw.Close())
	must(zw.Close())
	return buf.Bytes()
}

func TestReadBounds(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 20001; i++ { // directories kept count, though they hold nothing
		files[fmt.Sprintf("community-extensions-x/extensions/e%d/", i)] = ""
	}
	if _, _, err := duckdbsrc.Read(bytes.NewReader(tarball(t, files)), duckdbsrc.CommunityFiles); err == nil {
		t.Fatal("twenty thousand directories were kept")
	}
}

func TestCommunityNames(t *testing.T) {
	src, got, err := duckdbsrc.Read(bytes.NewReader(tarball(t, map[string]string{
		"community-extensions-main/extensions/h3/description.yml":         "extension:\n  name: h3\n  version: 1\n",
		"community-extensions-main/extensions/dir_x/description.yml":      "extension:\n  description: x\n  name: 'Other_Name'\n",
		"community-extensions-main/extensions/dir_x/docs/description.yml": "extension:\n  name: deep\n",
		"community-extensions-main/extensions/hy/description.yml":         "extension:\n  name: my-ext\n",
		"community-extensions-main/extensions/crlf/description.yml":       "extension:\r\n  name: crlf_name\r\n",
		"community-extensions-main/README.md":                             "",
	})), duckdbsrc.CommunityFiles)
	if err != nil || got != commit {
		t.Fatal(got, err)
	}
	names, err := duckdbsrc.CommunityNames(src)
	if want := []string{"crlf", "crlf_name", "dir_x", "h3", "hy", "other_name"}; err != nil || !slices.Equal(names, want) {
		t.Fatalf("%v %v, want %v", names, err, want)
	}
}

// TestCommunity streams the tarball through egress: the names and the commit; a failed download and a
// tarball without its commit are ErrFetch.
func TestCommunity(t *testing.T) {
	ctx := context.Background()
	body := tarball(t, map[string]string{
		"community-extensions-HEAD/extensions/h3/description.yml":   "extension:\n  name: h3\n",
		"community-extensions-HEAD/extensions/midi/description.yml": "extension:\n  name: duckdb_midi\n",
	})
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write(body)
	}))
	defer srv.Close()
	eg, err := egress.New(egress.Config{AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	names, got, err := duckdbsrc.Community(ctx, eg, srv.URL+"/tar.gz/HEAD")
	if want := []string{"duckdb_midi", "h3", "midi"}; err != nil || got != commit || !slices.Equal(names, want) {
		t.Fatalf("%v at %q: %v, want %v", names, got, err, want)
	}
	status = http.StatusBadGateway
	if _, _, err := duckdbsrc.Community(ctx, eg, srv.URL+"/tar.gz/HEAD"); !errors.Is(err, duckdbsrc.ErrFetch) {
		t.Fatalf("a 502: %v", err)
	}
	status = http.StatusOK
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	body = buf.Bytes()
	if _, _, err := duckdbsrc.Community(ctx, eg, srv.URL+"/tar.gz/HEAD"); !errors.Is(err, duckdbsrc.ErrFetch) {
		t.Fatalf("a tarball without its commit: %v", err)
	}
}

// TestCommunityNetwork reads the real duckdb/community-extensions (KISTA_TEST_NETWORK=1).
func TestCommunityNetwork(t *testing.T) {
	if os.Getenv("KISTA_TEST_NETWORK") != "1" {
		t.Skip("KISTA_TEST_NETWORK is not set")
	}
	eg, err := egress.New(egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	names, commit, err := duckdbsrc.Community(context.Background(), eg, duckdbsrc.CommunityTarball+"HEAD")
	if err != nil || len(commit) != 40 || len(names) < 300 || !slices.Contains(names, "h3") {
		t.Fatalf("read: %d names at %q: %v", len(names), commit, err)
	}
}
