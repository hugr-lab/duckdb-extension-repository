package release_test

import (
	"errors"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0038: a room check's failure to read the catalogue's use is ErrUsage (an upstream's cell
// failed, never rejected); its refusal, a full catalogue, stays as it is (spec 0053 phase 5a-2: the
// tenant's bytes limit is gone).
func TestUsageErr(t *testing.T) {
	read := errors.New("connection reset")
	if err := release.UsageErr(read); !errors.Is(err, release.ErrUsage) || !errors.Is(err, read) {
		t.Fatalf("a read error: %v", err)
	}
	if err := release.UsageErr(store.ErrCatalogueFull); err != store.ErrCatalogueFull {
		t.Fatalf("a refusal: %v", err)
	}
	if release.UsageErr(nil) != nil {
		t.Fatal("nil")
	}
}
