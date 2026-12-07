package config

import (
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
)

// Spec 0050: the info block's defaults and ranges.
func TestInfoConfig(t *testing.T) {
	if maxInfoFile != info.MaxSize {
		t.Fatalf("the largest info.max_size is the format's size: %d, %d", maxInfoFile, info.MaxSize)
	}
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Info{MaxSize: 1 << 20, RootAge: 24 * time.Hour, RootCache: 64 << 20, IndexCache: 256 << 20}
	if i := cfg.InfoSettings(); i != want {
		t.Fatalf("defaults: %+v", i)
	}
	for name, c := range map[string]struct{ file, want string }{
		"an info too small":        {"info: { max_size: 1KiB }\n", "info.max_size"},
		"an info over the format":  {"info: { max_size: 5MiB }\n", "info.max_size"},
		"a root signed too often":  {"info: { root_age: 30s }\n", "info.root_age"},
		"a root signed too late":   {"info: { root_age: 721h }\n", "info.root_age"},
		"a negative age":           {"info: { root_age: -1h }\n", "info.root_age"},
		"a cache under one root":   {"info: { root_cache: 1MiB }\n", "info.root_cache"},
		"a cache too large":        {"info: { root_cache: 5GiB }\n", "info.root_cache"},
		"an index cache too small": {"info: { index_cache: 8MiB }\n", "info.index_cache"},
		"an index cache too large": {"info: { index_cache: 65GiB }\n", "info.index_cache"},
		"an unknown key":           {"info: { max_pass_size: 1MiB }\n", "max_pass_size"},
	} {
		if _, err := Load(write(t, base+c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	cfg, err = Load(write(t, base+"info: { max_size: 4MiB, root_age: 1m, root_cache: 4MiB, index_cache: 16MiB }\n"), nil)
	want = Info{MaxSize: 4 << 20, RootAge: time.Minute, RootCache: 4 << 20, IndexCache: 16 << 20}
	if err != nil || cfg.InfoSettings() != want {
		t.Fatalf("set: %+v %v", cfg.InfoSettings(), err)
	}
	// file-only, as the metadata's bounds
	if _, err := Load(write(t, base), []string{"KISTA_INFO__ROOT_AGE=1h"}); err == nil {
		t.Error("info from the environment")
	}
}
