package upstream_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 5b-1: a mirror's cell records a take-back's refusal. A cell whose version is taken
// back from the upstream is refused at the intake and recorded taken_back with the source's ETag, a
// refusal (the run's problem, an upstream.rejected event, the cells filter's outcome); the next run
// asks conditionally and the source's 304 downloads nothing again; a new ETag downloads and checks
// again. A pull-through fetch records it as a run does.
func TestCellTakenBack(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		path := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		// the server takes the version back before any build of it arrived
		if _, err := en.rel.TakeBack(ctx, admin, "", store.UpstreamSource(u.ID), "", "tresor", "1.0", "CVE-1"); err != nil {
			t.Fatal(err)
		}
		r := en.sync(t, false)
		if r.Counts[store.CellTakenBack] != 1 || r.Counts[store.CellLanded] != 0 || !slices.ContainsFunc(r.Problems, func(p upstream.CellNote) bool {
			return p.Outcome == store.CellTakenBack && p.Name == "tresor" && strings.Contains(p.Detail, "taken back")
		}) {
			t.Fatalf("the run: %+v", r)
		}
		rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0")
		if rec.Outcome != store.CellTakenBack || rec.ETag == "" || len(rec.BodyHash) != 64 {
			t.Fatalf("the cell: %+v", rec)
		}
		if rs := en.releases(t, "tresor"); len(rs) != 0 {
			t.Fatalf("released: %+v", rs)
		}
		if evs := en.events(t, "upstream.rejected"); len(evs) != 1 || !strings.Contains(evs[0].Data, `"outcome":"taken_back"`) {
			t.Fatalf("the refusal's event: %+v", evs)
		}
		if cs, err := en.up.Cells(ctx, admin, "acme", "acme-repo", store.CellTakenBack, [3]string{}, 10); err != nil || len(cs) != 1 {
			t.Fatalf("the cells filter: %+v %v", cs, err)
		}

		// the next run asks with the recorded ETag: the 304 keeps the record, nothing is downloaded
		gets, conds := en.repo.count(path)
		r = en.sync(t, false)
		if g, c := en.repo.count(path); g != gets+1 || c != conds+1 || r.Counts[store.CellUnchanged] != 1 || r.Counts[store.CellTakenBack] != 0 {
			t.Fatalf("the next run: %+v (gets %d, conditional %d)", r, g-gets, c-conds)
		}
		if again := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); !again.FetchedAt.Equal(rec.FetchedAt) || again.ETag != rec.ETag ||
			again.Outcome != store.CellTakenBack {
			t.Fatalf("the record after a 304: %+v, was %+v", again, rec)
		}
		if evs := en.events(t, "upstream.rejected"); len(evs) != 1 {
			t.Fatalf("a refusal told again: %+v", evs)
		}

		// the source answers another ETag: downloaded and checked again, still taken back
		en.repo.touch("v2.0.0", "linux_amd64", "tresor")
		r = en.sync(t, false)
		if r.Counts[store.CellTakenBack] != 1 {
			t.Fatalf("a new ETag: %+v", r)
		}
		if again := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); again.ETag == rec.ETag || again.Outcome != store.CellTakenBack {
			t.Fatalf("the record after a new ETag: %+v", again)
		}

		// a pull-through fetch of a taken-back version records it as a run does
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "geo_duckdb_cpp_init"))
		pu, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "geo"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.TakeBack(ctx, admin, "", store.UpstreamSource(pu.ID), "", "geo", "2.0", "CVE-2"); err != nil {
			t.Fatal(err)
		}
		p := en.puller()
		p.Offer(release.Miss{TenantID: pu.TenantID, UpstreamID: pu.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0",
			Platform: "linux_amd64", Name: "geo"})
		p.Drain(ctx)
		if c := en.cellOf(t, "pull", "geo", "v2.0.0"); c.Outcome != store.CellTakenBack || c.ETag == "" {
			t.Fatalf("the pull-through cell: %+v", c)
		}
		if rs := en.releases(t, "geo"); len(rs) != 0 {
			t.Fatalf("pulled: %+v", rs)
		}
	})
}
