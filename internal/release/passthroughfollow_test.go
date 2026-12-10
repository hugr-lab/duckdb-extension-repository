package release_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P25, the coordinator's review): a passthrough channel follows a server's
// upstream that fits it (store.PassthroughUpstream), checked by SetFollow under the upstream's lock: a
// repository upstream is refused, and so is a pull-through duckdb-core one (its requests carry no
// token: no one could ask), nothing followed; a public eager duckdb-core mirror is followed.
func TestPassthroughFollowRefusals(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		upstreamOf(t, en, "repo") // a repository mirror, public, eager
		pt := store.Upstream{Name: "pt", Kind: store.UpstreamCore, Mode: store.ModePullThrough, Visibility: store.Public,
			State: store.UpstreamActive, CreatedBy: "os:1:t"}
		core := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, FetchMode: store.FetchEager,
			Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
		for _, u := range []*store.Upstream{&pt, &core} {
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, u) })
			})
		}
		for label, why := range map[string]string{
			"upstream:repo": "follows a duckdb-core upstream",
			"upstream:pt":   "no one could ask",
		} {
			if _, err := en.rel.SetFollow(ctx, admin, "acme", "mirror", label, ""); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), why) {
				t.Errorf("the passthrough channel follows %s: %v", label, err)
			}
		}
		if fs, err := en.rel.Follows(ctx, admin, "acme", "mirror"); err != nil || len(fs) != 0 {
			t.Fatalf("a refused follow was made: %+v %v", fs, err)
		}
		if v, err := en.rel.SetFollow(ctx, admin, "acme", "mirror", "upstream:core", ""); err != nil || v.Source != "upstream:core" {
			t.Fatalf("a fitting duckdb-core upstream: %+v %v", v, err)
		}
	})
}
