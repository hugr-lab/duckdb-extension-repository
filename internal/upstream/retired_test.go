package upstream_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// retire retires a release in prod as the retention pass does (spec 0042).
func (en *env) retire(t *testing.T, id string) {
	t.Helper()
	ch, err := en.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if err := en.st.InTx(ctx, "kista/channel/"+ch.ID, func(tx *store.Tx) error {
		r, err := tx.GetRelease(ctx, ch.ID, id)
		if err != nil {
			return err
		}
		if err := tx.RetireRelease(ctx, &r, "system:release-retention"); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID)
	}); err != nil {
		t.Fatal(err)
	}
}

// Spec 0042: a mirror's run finding its cell's release retired leaves it, as a yanked one (spec 0053
// phase 4b: the cell's outcome is the catalogue's, unchanged).
func TestMirrorRetired(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		if _, err := en.add(en.spec(store.UpstreamEntry{Name: "tresor"})); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		rels := en.releases(t, "tresor")
		en.retire(t, rels[0].ID)
		en.repo.touch("v2.0.0", "linux_amd64", "tresor")
		if r := en.sync(t, false); r.Counts[store.CellUnchanged] != 1 {
			t.Fatalf("a retired release: %+v", r)
		}
		if c := en.cell(t, "tresor"); c.Outcome != store.CellUnchanged {
			t.Fatalf("the cell: %+v", c)
		}
		if rs := en.releases(t, "tresor"); len(rs) != 1 || rs[0].State != store.ReleaseRetired {
			t.Fatalf("the run changed the retired release: %+v", rs)
		}
	})
}

// Spec 0042: a bundle's cell whose release is retired leaves it (the cell unchanged: spec 0053 phase 4b).
func TestImportRetired(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		bu := en.bundler(t)
		en.bundleUpstream(t, "air", "x")
		x1 := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "x_duckdb_cpp_init")
		data, _ := bu.make([]bcell{{v: "v2.0.0", name: "x", file: x1}}, nil)
		if tr := target(t, en.importB(t, bu, data, upstream.ImportOptions{}), "air"); tr.Result.Counts[store.CellLanded] != 1 {
			t.Fatalf("the first import: %+v", tr)
		}
		rs := en.releases(t, "x")
		en.retire(t, rs[0].ID)
		again, _ := bu.make([]bcell{{v: "v2.0.0", name: "x", file: x1}}, nil)
		if tr := target(t, en.importB(t, bu, again, upstream.ImportOptions{}), "air"); tr.Result.Counts[store.CellUnchanged] != 1 {
			t.Fatalf("a retired release: %+v", tr)
		}
		if c := en.cellOf(t, "air", "x", "v2.0.0"); c.Outcome != store.CellUnchanged {
			t.Fatalf("the cell: %+v", c)
		}
		if rs := en.releases(t, "x"); len(rs) != 1 || rs[0].State != store.ReleaseRetired {
			t.Fatalf("the import changed the retired release: %+v", rs)
		}
	})
}

// Spec 0042: a lazy mirror's fetch of an asked cell whose release is retired leaves it, as a run does
// (spec 0053 phase 5b-6, the coordinator's review: the cell holds its body, so the fetch places from
// the catalogue, which a retired release keeps out, and asks the source nothing).
func TestLazyFetchRetired(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		miss := release.Miss{TenantID: en.tenantID(t), UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "b",
			Principal: "user:alice", Lazy: true}
		p := en.puller()
		p.Offer(miss)
		p.Drain(ctx)
		rs := en.releases(t, "b")
		if len(rs) != 1 {
			t.Fatalf("b's releases: %+v", rs)
		}
		en.retire(t, rs[0].ID)
		en.repo.touch("v2.0.0", "linux_amd64", "b")
		before, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b"))
		p = en.puller()
		p.Offer(miss)
		p.Drain(ctx)
		if c := en.cellOf(t, "acme-repo", "b", "v2.0.0"); c.Outcome != store.CellLanded {
			t.Fatalf("the cell: %+v", c)
		}
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b")); g != before {
			t.Fatalf("the source asked %d times", g-before)
		}
		if rs := en.releases(t, "b"); len(rs) != 1 || rs[0].State != store.ReleaseRetired {
			t.Fatalf("the fetch changed the retired release: %+v", rs)
		}
	})
}
