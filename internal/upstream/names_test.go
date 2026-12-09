package upstream_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

func (en *env) discovered(t *testing.T) []string {
	t.Helper()
	u, err := en.up.Get(ctx, admin, "acme", "acme-repo")
	if err != nil {
		t.Fatal(err)
	}
	return u.Discovered
}

// kista makes the remote a kista (spec 0039): its -/names answers kista's shape, with no name until
// a test lists some. Spec 0053 phase 5b-1: its -/revocations is never read.
func (en *env) kista() {
	en.repo.mu.Lock()
	defer en.repo.mu.Unlock()
	if en.repo.names == nil {
		en.repo.names = []string{}
	}
}

// Spec 0039 PR 2: "*" on a mirror of a kista channel takes the names the remote's -/names lists,
// DuckDB's among them (spec 0052), except what a pull-through "*" never takes (an alias, a bad
// name) and what it lists itself (a name another source of the tenant holds or another upstream lists
// is taken too, spec 0053 phases 4b and 4d: the channel's rule decides); they join the matrix as
// listed names and are fetched.
// A failed or cut listing deletes nothing; a complete one removes a name that left, its releases
// kept. "*" is refused on a mirror whose remote is not a kista, and its removal forgets the names.
func TestDiscovery(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		// not a kista: "*" refused
		if _, err := en.up.Add(ctx, admin, "acme", en.specOne(store.UpstreamEntry{Name: "*"})); !errors.Is(err, store.ErrInvalid) ||
			!strings.Contains(err.Error(), "not a kista") {
			t.Fatalf("a mirror of no kista with *: %v", err)
		}
		en.kista()
		for _, n := range []string{"tresor", "geo", "httpfs"} {
			en.repo.put("v2.0.0", "linux_amd64", n, signed(t, en.key, cpp("1.0", "v2.0.0"), len(n), n+"_duckdb_cpp_init"))
		}
		// the tenant's own build of "own"; another upstream of the channel lists "other"
		if _, _, err := placeOwn(en.rel, "prod", signed(t, nil, cpp("1.0", "v2.0.0"), 9, "own_duckdb_cpp_init"), "own"); err != nil {
			t.Fatal(err)
		}
		other := en.specOne(store.UpstreamEntry{Name: "other"})
		other.Name = "second"
		if _, err := en.up.Add(ctx, admin, "acme", other); err != nil {
			t.Fatal(err)
		}
		en.repo.mu.Lock()
		en.repo.names, en.repo.namesPage = []string{"tresor", "geo", "zzz", "http", "httpfs", "own", "other", "Bad"}, 2
		en.repo.mu.Unlock()
		u, err := en.up.Add(ctx, admin, "acme", en.specOne(store.UpstreamEntry{Name: "*"}))
		if err != nil || !u.RemoteKista || !u.AnyMirror() {
			t.Fatalf("add: %+v %v", u, err)
		}
		r := en.sync(t, false)
		if r.Counts["discovered"] != 6 || r.Counts[store.CellLanded] != 3 || r.Counts[store.CellMissing] != 3 {
			t.Fatalf("run: %+v", r)
		}
		if got := en.discovered(t); !slices.Equal(got, []string{"geo", "httpfs", "other", "own", "tresor", "zzz"}) {
			t.Fatalf("discovered: %v", got)
		}
		if rs := en.releases(t, "own"); len(rs) != 1 || rs[0].Source != en.own(t) {
			t.Fatalf("own, the tenant's rule in prod: %+v", rs)
		}
		if len(en.releases(t, "geo")) != 1 || len(en.releases(t, "tresor")) != 1 || len(en.releases(t, "httpfs")) != 1 {
			t.Fatalf("releases: %v %v %v", en.releases(t, "geo"), en.releases(t, "tresor"), en.releases(t, "httpfs"))
		}
		// the matrix's cells count the discovered names
		var cells int
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			cells, err = tx.TenantCells(ctx, en.tenantID(t), "")
			return err
		}); err != nil || cells != 6+1 {
			t.Fatalf("tenant cells: %d %v", cells, err)
		}
		// another upstream listing a discovered name: no collision (spec 0053 phase 4d: a channel's rule
		// decides)
		if _, err := en.up.PutEntry(ctx, admin, "acme", "second", store.UpstreamEntry{Name: "geo"}); err != nil {
			t.Fatalf("listing a discovered name: %v", err)
		}
		if err := en.up.RemoveEntry(ctx, admin, "acme", "second", "geo"); err != nil {
			t.Fatal(err)
		}

		// a failed listing, and a cut one, delete nothing
		en.repo.mu.Lock()
		en.repo.namesStatus = http.StatusBadGateway
		en.repo.mu.Unlock()
		if r := en.sync(t, false); !hasProblem(r, "names") || !slices.Equal(en.discovered(t), []string{"geo", "httpfs", "other", "own", "tresor", "zzz"}) {
			t.Fatalf("a failed listing: %+v %v", r, en.discovered(t))
		}
		// a complete listing without geo removes it; its release stays
		en.repo.mu.Lock()
		en.repo.namesStatus, en.repo.names = 0, []string{"tresor", "zzz", "httpfs"}
		en.repo.mu.Unlock()
		if r := en.sync(t, false); r.Counts["discovered"] != 3 || !slices.Equal(en.discovered(t), []string{"httpfs", "tresor", "zzz"}) {
			t.Fatalf("geo left: %+v %v", r, en.discovered(t))
		}
		if len(en.releases(t, "geo")) != 1 {
			t.Fatalf("geo's release kept: %v", en.releases(t, "geo"))
		}
		// the API names them; "*" removed forgets them
		if _, err := en.up.Get(ctx, admin, "acme", "acme-repo"); err != nil {
			t.Fatal(err)
		}
		if err := en.up.RemoveEntry(ctx, admin, "acme", "acme-repo", "*"); err != nil {
			t.Fatal(err)
		}
		if got := en.discovered(t); len(got) != 0 {
			t.Fatalf("after * removed: %v", got)
		}
	})
}

// Spec 0039 PR 2: "*" keeps at most 1,000 names, counted after the checks: an alias past the
// thousandth costs nothing. A complete listing over the cap keeps the names kept, removes those that
// left and fills the room by name; a cut one adds within the room and removes nothing.
func TestDiscoveryCap(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.kista()
		names := []string{"http"} // an alias: skipped before the count
		for i := range store.MaxDiscoveredNames {
			names = append(names, fmt.Sprintf("x%04d", i))
		}
		en.repo.mu.Lock()
		en.repo.names = names
		en.repo.mu.Unlock()
		sp := en.spec(store.UpstreamEntry{Name: "*"})
		sp.FetchMode = store.FetchLazy // nothing asked: nothing fetched
		if _, err := en.up.Add(ctx, admin, "acme", sp); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts["discovered"] != store.MaxDiscoveredNames || hasProblem(r, "names") {
			t.Fatalf("1,000 after the checks: %+v", r)
		}
		// x0000 leaves, two new names come: x0000 goes, y0000 takes its room, y0001 is past the cap
		en.repo.mu.Lock()
		en.repo.names = append(slices.Clone(names[2:]), "y0000", "y0001")
		en.repo.mu.Unlock()
		r := en.sync(t, false)
		got := en.discovered(t)
		if !hasProblem(r, "names") || len(got) != store.MaxDiscoveredNames || slices.Contains(got, "x0000") ||
			!slices.Contains(got, "y0000") || slices.Contains(got, "y0001") {
			t.Fatalf("over the cap: %+v, %d names", r, len(got))
		}
		// a cut listing with more new names adds none past the cap
		en.repo.mu.Lock()
		en.repo.names, en.repo.namesPage, en.repo.namesCut = append([]string{"a0", "a1"}, en.repo.names...), 500, "error"
		en.repo.mu.Unlock()
		en.sync(t, false)
		if got := en.discovered(t); len(got) != store.MaxDiscoveredNames || slices.Contains(got, "a0") {
			t.Fatalf("a cut listing over the cap: %d names", len(got))
		}
	})
}

func hasProblem(r upstream.Result, outcome string) bool {
	return slices.ContainsFunc(r.Problems, func(p upstream.CellNote) bool { return p.Outcome == outcome })
}
