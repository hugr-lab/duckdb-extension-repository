package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 4b: migration 0065 makes the channel each upstream was made in follow it (auto), as
// adding one does now; a follow there already is kept as it is.
func TestMigrationUpstreamFollows(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 64); err != nil {
			t.Fatal(err)
		}
		tn, ch := fixture(t, s)
		var ids []string
		for _, name := range []string{"core", "repo"} {
			u := store.Upstream{TenantID: tn.ID, Name: name, Kind: store.UpstreamCore, ChannelID: ch.ID, Mode: store.ModeMirror,
				FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
			ids = append(ids, u.ID)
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
		if err := s.Migrate(ctx); err != nil {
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
		tn, ch := fixture(t, s)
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
			u := store.Upstream{TenantID: tn.ID, Name: name, Kind: kind, Prefix: "https://r.example", ChannelID: ch.ID, Mode: store.ModeMirror,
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
		// the tenant's cells: one entry and one platform each, times its matrix
		inTx(t, s, func(tx *store.Tx) error {
			n, err := tx.TenantCells(ctx, tn.ID, "")
			if err == nil && n != registered-1+registered+1 {
				t.Errorf("the tenant's cells: %d", n)
			}
			room, err := tx.DiscoveryRoom(ctx, got)
			if err == nil && room != store.MaxDiscoveredNames {
				t.Errorf("a one-version matrix's discovery room: %d", room)
			}
			return err
		})
		// registering a version makes the mirrors without a list of their own due, not the one with
		inTx(t, s, func(tx *store.Tx) error { return tx.MakeMatrixDue(ctx) })
		for _, c := range []struct {
			u   store.Upstream
			due bool
		}{{core, true}, {repo, true}, {own, false}} {
			inTx(t, s, func(tx *store.Tx) error {
				cur, err := tx.GetUpstreamByID(ctx, c.u.ID)
				if err == nil && cur.NextRunAt.IsZero() == c.due {
					t.Errorf("%s due: %v", c.u.Name, cur.NextRunAt)
				}
				return err
			})
		}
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
