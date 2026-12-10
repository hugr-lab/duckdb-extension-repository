package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 4b: migration 0065 makes the channel each upstream was made in follow it (auto), as
// adding one does now; a follow there already is kept as it is. Pinned at 66 (spec 0053 phase 5a-3).
func TestMigrationUpstreamFollows(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 64); err != nil {
			t.Fatal(err)
		}
		tn, ch := oldFixture(t, s)
		var ids []string
		for _, name := range []string{"core", "repo"} {
			// as the schema at that level has it (a home channel: until migration 0066)
			id := store.NewID()
			if err := store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, tenant_id, name, kind, channel_id, mode, visibility, state, version, "+
				"request_dry_run, created_at, created_by) VALUES (?, ?, ?, 'duckdb-core', ?, 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
				id, tn.ID, name, ch.ID, false, store.TimeArg(s, time.Now())); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		inTx(t, s, func(tx *store.Tx) error {
			_, _, err := tx.SetFollow(ctx, ch.ID, store.UpstreamSource(ids[1]), store.RuleManual, "os:1:t")
			if err != nil {
				return err
			}
			// cells recorded before: their outcomes become the catalogue's
			for i, o := range []string{"released", "yanked", "retired", "held", "shadowed", "other_source", "missing"} {
				if err := tx.PutCell(ctx, store.UpstreamCell{UpstreamID: ids[0], DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
					Name: fmt.Sprintf("n%d", i), Outcome: o, FetchedAt: time.Now()}); err != nil {
					return err
				}
			}
			return nil
		})
		if err := store.MigrateTo(ctx, s, 66); err != nil { // spec 0053 phase 5a-3: 0068 refuses a store holding upstreams
			t.Fatal(err)
		}
		outcomes := map[string]int{}
		inTx(t, s, func(tx *store.Tx) error {
			cells, err := tx.Cells(ctx, ids[0])
			for _, c := range cells {
				outcomes[c.Outcome]++
			}
			return err
		})
		if len(outcomes) != 2 || outcomes[store.CellUnchanged] != 4 || outcomes[store.CellMissing] != 1 {
			t.Fatalf("the cells' outcomes after 0065: %v", outcomes)
		}
		fs, err := s.Follows(ctx, ch.ID)
		if err != nil || len(fs) != 2 {
			t.Fatalf("the follows: %+v %v", fs, err)
		}
		for _, f := range fs {
			want := store.RuleAuto
			if f.Source == store.UpstreamSource(ids[1]) {
				want = store.RuleManual
			}
			if f.Mode != want || f.SetAt.IsZero() {
				t.Errorf("%s: %+v", f.Source, f)
			}
		}
	})
}

// Spec 0053 phase 4b: an upstream's matrix is the DuckDB versions registered on the server (a
// development build's only for a repository upstream), or its own list; the tenant's cells count it
// so, and registering a version makes the mirrors without a list of their own due.
func TestMatrixVersions(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		fixture(t, s)
		inTx(t, s, func(tx *store.Tx) error {
			for _, v := range []store.DuckDBVersion{{Name: "v2.1.0", Kind: "release"}, {Name: "v9.9.9-dev", Kind: "dev"}} {
				if err := tx.AddDuckDBVersion(ctx, &v); err != nil {
					return err
				}
			}
			return nil
		})
		all, err := s.ListDuckDBVersions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		registered := len(all) // the fixture's, and the two above
		mk := func(name, kind string, own []string) store.Upstream {
			u := store.Upstream{Name: name, Kind: kind, Prefix: "https://r.example", Mode: store.ModeMirror,
				FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t",
				Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "geo"}}, DuckDBVersions: own}
			if kind != store.UpstreamRepo {
				u.Prefix = ""
			}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
			return u
		}
		core := mk("core", store.UpstreamCore, nil)
		repo := mk("repo", store.UpstreamRepo, nil)
		own := mk("own", store.UpstreamRepo, []string{"v2.1.0"})
		var got store.Upstream
		inTx(t, s, func(tx *store.Tx) error { var err error; got, err = tx.GetUpstreamByID(ctx, own.ID); return err })
		if len(got.DuckDBVersions) != 1 || got.DuckDBVersions[0] != "v2.1.0" {
			t.Fatalf("its own list read back: %+v", got.DuckDBVersions)
		}
		for _, c := range []struct {
			u    store.Upstream
			want int
		}{{core, registered - 1}, {repo, registered}, {got, 1}} {
			vs, err := s.MatrixVersions(ctx, c.u)
			if err != nil || len(vs) != c.want {
				t.Errorf("%s's matrix: %v %v, want %d versions", c.u.Name, vs, err, c.want)
			}
			if c.u.Kind == store.UpstreamCore && contains(vs, "v9.9.9-dev") {
				t.Errorf("a core mirror's matrix holds a development build: %v", vs)
			}
		}
		// an upstream's cells: one entry and one platform, times its matrix (spec 0053 phase 5b-6, P23:
		// per upstream, no tenant's sum)
		inTx(t, s, func(tx *store.Tx) error {
			for u, want := range map[string]int{core.ID: registered - 1, repo.ID: registered, own.ID: 1} {
				if n, err := tx.UpstreamCells(ctx, u); err != nil || n != want {
					t.Errorf("an upstream's cells: %d %v, want %d", n, err, want)
				}
			}
			room, err := tx.DiscoveryRoom(ctx, got)
			if err == nil && room != store.MaxDiscoveredNames {
				t.Errorf("a one-version matrix's discovery room: %d", room)
			}
			return err
		})
		// registering a version makes the mirrors without a list of their own due, not the one with; a
		// development build, the repository mirrors only (it joins no other matrix)
		due := func(when string, want map[string]bool) {
			for _, u := range []store.Upstream{core, repo, own} {
				inTx(t, s, func(tx *store.Tx) error {
					cur, err := tx.GetUpstreamByID(ctx, u.ID)
					if err == nil && cur.NextRunAt.IsZero() == want[u.Name] {
						t.Errorf("%s, %s due: %v", when, u.Name, cur.NextRunAt)
					}
					return err
				})
			}
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.MakeMatrixDue(ctx, true) })
		due("a development build", map[string]bool{"repo": true})
		inTx(t, s, func(tx *store.Tx) error { return tx.MakeMatrixDue(ctx, false) })
		due("a release", map[string]bool{"core": true, "repo": true})
	})
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Spec 0053 phase 4b: an arrival reads the arriving names only: the channels taking a source's names
// (its follows, and rules of those names), and a channel's rules of those names; phase 5b-6 (P22): an
// upstream's arrival is placed at once in the asking channel only (and passthrough followers), every
// other channel by the placement pass.
func TestArrivalReads(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror,
			FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		src := store.UpstreamSource(u.ID)
		inTx(t, s, func(tx *store.Tx) error {
			for _, n := range []string{"a", "b", "c"} {
				if _, err := tx.SetChannelRule(ctx, ch.ID, n, src, store.RuleAuto, "os:1:t"); err != nil {
					return err
				}
			}
			return nil
		})
		channels := func(names []string, only string) []string {
			t.Helper()
			var chans []string
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				chans, err = tx.SourceChannels(ctx, src, names, only)
				return err
			})
			return chans
		}
		if chans := channels([]string{"b", "zz"}, ch.ID); len(chans) != 1 || chans[0] != ch.ID {
			t.Fatalf("the asking channel taking b: %v", chans)
		}
		if chans := channels([]string{"b", "zz"}, ""); len(chans) != 0 {
			t.Fatalf("a run's arrival in a signed channel, the pass's: %v", chans)
		}
		if chans := channels([]string{"zz"}, ch.ID); len(chans) != 0 {
			t.Fatalf("the channels taking zz: %v", chans)
		}
		// the tenant's own source's publication: its channels
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetChannelRule(ctx, ch.ID, "own", store.TenantSource(tn.ID), store.RuleAuto, "os:1:t")
			return err
		})
		inTx(t, s, func(tx *store.Tx) error {
			chans, err := tx.SourceChannels(ctx, store.TenantSource(tn.ID), []string{"own"}, "")
			if err == nil && (len(chans) != 1 || chans[0] != ch.ID) {
				t.Errorf("a publication's channels: %v", chans)
			}
			return err
		})
		sel, err := s.ChannelSources(ctx, ch.ID, "a", "c", "zz")
		if err != nil || len(sel) != 2 || sel["a"].Source != src || sel["c"].Source != src {
			t.Fatalf("the rules of a and c: %+v %v", sel, err)
		}
		if all, err := s.ChannelSources(ctx, ch.ID); err != nil || len(all) != 4 {
			t.Fatalf("every rule: %+v %v", all, err)
		}
	})
}
