package upstream_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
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

// Spec 0053 phase 5b-1 (review, blocker): a lift brings an upstream's version back. A version taken
// back before it arrived is refused at its cell (taken_back, with the source's ETag); once lifted, the
// next run fetches it again (the lift cleared the ETag) and lands it, and the rule places it.
func TestLiftRefetchesRefusedCell(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.TakeBack(ctx, admin, "", store.UpstreamSource(u.ID), "", "tresor", "1.0", "CVE-1"); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellTakenBack] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		if _, err := en.rel.LiftTakeBack(ctx, admin, store.UpstreamSource(u.ID), "", "tresor", "1.0"); err != nil {
			t.Fatal(err)
		}
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.ETag != "" {
			t.Fatalf("the refused cell keeps its ETag: %+v", rec)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run after the lift: %+v", r)
		}
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.Outcome != store.CellLanded {
			t.Fatalf("the cell after the lift: %+v", rec)
		}
		en.run.Once(ctx)
		if rs := en.releases(t, "tresor"); len(rs) != 1 {
			t.Fatalf("not placed after the lift: %+v", rs)
		}
	})
}

// Spec 0053 phase 5b-1 (review, blocker): a landed upstream build taken back, trimmed (a taken-back
// build is unlanded whatever keeps it) and collected comes back once lifted: the trim and the
// collector cleared the ETag of its cell (a cell never claims a body without a build), so the next run
// fetches it again, is refused while it is taken back, and lands it after the lift.
func TestLiftAfterCollect(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		sp := en.spec(store.UpstreamEntry{Name: "tresor"})
		sp.FollowIn = "" // placed nowhere: no release holds it
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		src := store.UpstreamSource(u.ID)
		if _, err := en.rel.TakeBack(ctx, admin, "", src, "", "tresor", "1.0", "CVE-1"); err != nil {
			t.Fatal(err)
		}
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 1 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.ETag != "" {
			t.Fatalf("the trimmed build's cell keeps its ETag: %+v", rec)
		}
		ids, err := en.st.DeadBuilds(ctx, time.Now().Add(time.Hour), "", 100)
		if err != nil || len(ids) != 1 {
			t.Fatalf("collectable: %v %v", ids, err)
		}
		if ok, err := en.st.DeleteBuild(ctx, ids[0], time.Now().Add(time.Hour)); err != nil || !ok {
			t.Fatalf("collected: %v %v", ok, err)
		}
		// taken back still: fetched again and refused
		if r := en.sync(t, false); r.Counts[store.CellTakenBack] != 1 {
			t.Fatalf("the run while taken back: %+v", r)
		}
		if _, err := en.rel.LiftTakeBack(ctx, admin, src, "", "tresor", "1.0"); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run after the lift: %+v", r)
		}
		if vs, err := en.st.SourceVersions(ctx, u.TenantID, "duckdb_extension"); err != nil || len(vs[[2]string{src, "tresor"}]) != 1 {
			t.Fatalf("the lifted version is not in the catalogue: %v %v", vs, err)
		}
	})
}

// Spec 0053 phase 5b-1 (review): a removed upstream's builds are trimmed to none, as before 5b-1:
// none is among the newest kept, and the collector takes them after its grace.
func TestRemovedUpstreamTrimmed(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		sp := en.spec(store.UpstreamEntry{Name: "acl"})
		sp.FollowIn = ""
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.sync(t, false)
		if err := en.up.Remove(ctx, admin, "acme", "acme-repo", 0); err != nil {
			t.Fatal(err)
		}
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 2 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		src := store.UpstreamSource(u.ID)
		if n, err := store.CountRaw(ctx, en.st, "builds", "source = ? AND landed = ?", src, true); err != nil || n != 0 {
			t.Fatalf("a removed upstream's builds landed: %d %v", n, err)
		}
		if dead, err := en.st.DeadBuilds(ctx, time.Now().Add(48*time.Hour), "", 100); err != nil || len(dead) != 2 {
			t.Fatalf("collectable: %v %v", dead, err)
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): a lift while a run's conditional request for the refused
// cell is in flight is not undone: the source's 304 does not write the run's start-of-run record back
// (its ETag the one the lift cleared), so the next run fetches the lifted version and lands it.
func TestLiftDuringRun(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		path := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.specOne(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		src := store.UpstreamSource(u.ID)
		if _, err := en.rel.TakeBack(ctx, admin, "", src, "", "tresor", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellTakenBack] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		gate := make(chan struct{})
		en.repo.mu.Lock()
		en.repo.gate[path] = gate
		en.repo.mu.Unlock()
		if _, err := en.up.Sync(ctx, admin, "acme", "acme-repo", false); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); en.run.Once(ctx) }()
		<-en.repo.hit // the conditional request is in flight
		if _, err := en.rel.LiftTakeBack(ctx, admin, src, "", "tresor", "1.0"); err != nil {
			t.Fatal(err)
		}
		en.repo.mu.Lock()
		delete(en.repo.gate, path)
		en.repo.mu.Unlock()
		close(gate)
		<-done
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.ETag != "" {
			t.Fatalf("the 304 wrote the cleared ETag back: %+v", rec)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run after the lift: %+v", r)
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): the intake refuses a taken-back version's body before its
// slot, its room and its storage: a dry run reports it taken_back (a problem), and at a full
// backlog its arrival evicts nothing and stores no body; the run before the download evicts nothing
// either (it counts what the intake may evict).
func TestTakenBackBeforeIntake(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		sp := en.specOne(store.UpstreamEntry{Name: "acl"}, store.UpstreamEntry{Name: "tresor"})
		sp.FollowIn = ""
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		src := store.UpstreamSource(u.ID)
		if _, err := en.rel.TakeBack(ctx, admin, "", src, "", "tresor", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		r := en.sync(t, true)
		if r.Counts[store.CellTakenBack] != 1 || r.Counts["would_land"] != 1 || !slices.ContainsFunc(r.Problems, func(p upstream.CellNote) bool {
			return p.Name == "tresor" && p.Outcome == store.CellTakenBack
		}) {
			t.Fatalf("the dry run: %+v", r)
		}
		en.sync(t, false)
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.sync(t, false)
		en.rel.KeepLanded = 1
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 1 {
			t.Fatalf("trim: %d %v", n, err)
		}
		used, err := en.st.SourceUsage(ctx, u.TenantID, src)
		if err != nil {
			t.Fatal(err)
		}
		en.rel.MaxBytes = used // full; acl 1.0 evictable
		en.repo.touch("v2.0.0", "linux_amd64", "tresor")
		builds, _ := store.CountRaw(ctx, en.st, "builds", "source = ?", src)
		bodies, _ := store.CountRaw(ctx, en.st, "blobs", "1 = 1")
		if r := en.sync(t, false); r.Counts[store.CellTakenBack] != 1 {
			t.Fatalf("the run at a full backlog: %+v", r)
		}
		if n, _ := store.CountRaw(ctx, en.st, "builds", "source = ?", src); n != builds {
			t.Fatalf("a taken-back arrival evicted: builds %d -> %d", builds, n)
		}
		if n, _ := store.CountRaw(ctx, en.st, "blobs", "1 = 1"); n != bodies {
			t.Fatalf("a taken-back body stored: bodies %d -> %d", bodies, n)
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): a landed upstream build taken back costs one download when
// the trim lets it go (its cell held the body: fetched again, refused, recorded taken_back with its
// ETag), and none when the collector takes it (a refusal's record keeps its ETag).
func TestTakenBackNotRefetched(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		path := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		sp := en.specOne(store.UpstreamEntry{Name: "tresor"})
		sp.FollowIn = ""
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		if _, err := en.rel.TakeBack(ctx, admin, "", store.UpstreamSource(u.ID), "", "tresor", "1.0", "CVE-1"); err != nil {
			t.Fatal(err)
		}
		full := func() int { g, c := en.repo.count(path); return g - c }
		downloads := func(want int, outcome string) {
			t.Helper()
			before := full()
			r := en.sync(t, false)
			if got := full() - before; got != want || r.Counts[outcome] != 1 {
				t.Fatalf("downloads %d, want %d; counts %v", got, want, r.Counts)
			}
		}
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 1 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		downloads(1, store.CellTakenBack)
		downloads(0, store.CellUnchanged)
		ids, err := en.st.DeadBuilds(ctx, time.Now().Add(time.Hour), "", 100)
		if err != nil || len(ids) != 1 {
			t.Fatalf("collectable: %v %v", ids, err)
		}
		if ok, err := en.st.DeleteBuild(ctx, ids[0], time.Now().Add(time.Hour)); err != nil || !ok {
			t.Fatalf("collected: %v %v", ok, err)
		}
		downloads(0, store.CellUnchanged)
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.Outcome != store.CellTakenBack || rec.ETag == "" {
			t.Fatalf("the cell: %+v", rec)
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): a body refused as taken back is checked again when its
// record is written, under the upstream's lock a lift takes: refused before a lift that came before
// the record, it is recorded without its ETag (the next run fetches the lifted version and lands
// it); still taken back, with it.
func TestRefusalRecordedAfterLift(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.specOne(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		src := store.UpstreamSource(u.ID)
		if _, err := en.rel.TakeBack(ctx, admin, "", src, "", "tresor", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		refused := en.cellOf(t, "acme-repo", "tresor", "v2.0.0")
		if refused.Outcome != store.CellTakenBack || refused.ETag == "" {
			t.Fatalf("the refusal: %+v", refused)
		}
		// still taken back: recorded with its ETag
		if ok, err := en.up.RecordCell(ctx, u.TenantID, refused, refused, "1.0"); err != nil || !ok {
			t.Fatalf("recorded: %v %v", ok, err)
		}
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.ETag != refused.ETag {
			t.Fatalf("a standing refusal lost its ETag: %+v", rec)
		}
		// a fetch that started from the record before, refused at the intake, and recorded after a lift
		// (which found nothing of its to clear: say the record had no ETag yet)
		prev := refused
		prev.ETag = ""
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE upstream_cells SET etag = NULL WHERE upstream_id = ?", u.ID)
		})
		if _, err := en.rel.LiftTakeBack(ctx, admin, src, "", "tresor", "1.0"); err != nil {
			t.Fatal(err)
		}
		if ok, err := en.up.RecordCell(ctx, u.TenantID, refused, prev, "1.0"); err != nil || !ok {
			t.Fatalf("recorded: %v %v", ok, err)
		}
		if rec := en.cellOf(t, "acme-repo", "tresor", "v2.0.0"); rec.ETag != "" || rec.Outcome != store.CellTakenBack {
			t.Fatalf("a refusal recorded after the lift keeps its ETag: %+v", rec)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run after the lift: %+v", r)
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): a bundle-mode upstream's cell refused as taken back is held
// by its plans while it keeps its ETag (the exporter sends the body no more); once lifted (its ETag
// cleared) the plan asks for the body again, and the next bundle brings the lifted version in.
func TestBundleLiftRefetches(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			g := newGateway(t, e)
			g.put(t, "tresor", "1.0", 1)
			if _, err := g.up.Add(ctx, admin, "acme", g.spec(store.UpstreamEntry{Name: "tresor"})); err != nil {
				t.Fatal(err)
			}
			g.sync(t, false)
			sp := g.bundleSpec("air", "tresor")
			sp.Prefix = g.repo.srv.URL
			air, err := g.up.Add(ctx, admin, "site", sp)
			if err != nil {
				t.Fatal(err)
			}
			src := store.UpstreamSource(air.ID)
			if _, err := g.rel.TakeBack(ctx, admin, "", src, "", "tresor", "1.0", "CVE"); err != nil {
				t.Fatal(err)
			}
			cell := func() store.UpstreamCell {
				t.Helper()
				cs, err := g.up.Cells(ctx, admin, "site", "air", "", [3]string{}, 10)
				if err != nil || len(cs) != 1 {
					t.Fatalf("air's cells: %+v %v", cs, err)
				}
				return cs[0]
			}
			held := func() string {
				t.Helper()
				for _, c := range g.plan(t).Sources[0].Cells {
					if c.Name == "tresor" {
						return c.BodyHash
					}
				}
				return ""
			}
			private := upstream.ExportOptions{Private: []string{g.plan(t).Sources[0].Prefix}} // the gateway's mirror is private
			_, data := g.export(t, g.plan(t), private)
			g.importSite(t, data)
			refused := cell()
			if refused.Outcome != store.CellTakenBack || refused.ETag == "" {
				t.Fatalf("the import's refusal: %+v", refused)
			}
			if h := held(); h != refused.BodyHash {
				t.Fatalf("a standing refusal not held: %q", h)
			}
			if _, err := g.rel.LiftTakeBack(ctx, admin, src, "", "tresor", "1.0"); err != nil {
				t.Fatal(err)
			}
			if h := held(); h != "" {
				t.Fatalf("a lifted refusal held: %q", h)
			}
			_, data = g.export(t, g.plan(t), private)
			g.importSite(t, data)
			if c := cell(); c.Outcome != store.CellLanded {
				t.Fatalf("the import after the lift: %+v", c)
			}
		})
	}
}
