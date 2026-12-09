package upstream_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// fillCatalogue fills an upstream's catalogue (spec 0033: catalogue.max_bytes, the bytes of its
// builds placed nowhere and of its entries' icons): an entry's icon of n bytes, and the bound at
// them, so no new body has room.
func (en *env) fillCatalogue(t *testing.T, u store.Upstream, n int64) {
	t.Helper()
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, u.TenantID, store.EntryMeta{PackageType: "duckdb_extension", Source: store.UpstreamSource(u.ID),
				Name: "filler", IconSHA256: strings.Repeat("e", 64), IconWidth: 64, IconHeight: 64, IconBytes: n, SetBy: "os:1:t", SetAt: time.Now()})
		})
	})
	en.rel.MaxBytes = n
}

// runEvents counts the tenant's events of kind, and the upstream.run events whose error class is
// class.
func (en *env) runEvents(t *testing.T, tenantID, kind, class string) (kinds, runs int) {
	t.Helper()
	evs, err := en.st.ListEvents(ctx, tenantID, store.EventFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Kind == kind {
			kinds++
		}
		if e.Kind == "upstream.run" && strings.Contains(e.Data, `"error":"`+class+`"`) {
			runs++
		}
	}
	return kinds, runs
}

func (en *env) gets(name string) int {
	g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", name))
	return g
}

// Spec 0038: an upstream's catalogue full when a run starts (spec 0033: catalogue.max_bytes, its
// backlog counted): a cell whose record holds no body (missing, rejected, a conflict's) is skipped
// without a request, its record untouched, and counted skipped_at_limit, in a dry run too; a cell
// holding a body runs as ever (unchanged here), and a release's state (a yank) stays. The run is not
// failed; with room, the next run lands the skipped cells.
func TestRunAtFullCatalogueStart(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "pg", signed(t, en.key, cpp("1.0", "v2.0.0"), 4, "pg_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "bad", signed(t, nil, cpp("1.0", "v2.0.0"), 6, "bad_duckdb_cpp_init")) // unsigned: rejected
		en.repo.put("v2.0.0", "linux_amd64", "cf", signed(t, en.key, cpp("1.0", "v2.0.0"), 7, "cf_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.specOne(store.UpstreamEntry{Name: "tresor"}, store.UpstreamEntry{Name: "pg"},
			store.UpstreamEntry{Name: "acl"}, store.UpstreamEntry{Name: "geo"}, store.UpstreamEntry{Name: "bad"}, store.UpstreamEntry{Name: "cf"}))
		if err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 3 || r.Counts[store.CellMissing] != 2 || r.Counts[store.CellRejected] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		if c := en.cell(t, "bad"); c.ETag == "" {
			t.Fatalf("a refusal's record keeps the ETag of a body it did not take: %+v", c)
		}
		// another body for cf's version: a conflict, whose record names the body it did not take
		en.repo.put("v2.0.0", "linux_amd64", "cf", signed(t, en.key, cpp("1.0", "v2.0.0"), 8, "cf_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellConflict] != 1 {
			t.Fatalf("the conflict: %+v", r)
		}
		if c := en.cell(t, "cf"); c.BodyHash == "" || c.ETag == "" {
			t.Fatalf("a conflict's record: %+v", c)
		}
		en.repo.touch("v2.0.0", "linux_amd64", "cf") // its upstream's answer changes again
		en.fillCatalogue(t, u, 1000)
		rel := en.releases(t, "tresor")[0].Release
		if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		en.repo.touch("v2.0.0", "linux_amd64", "tresor") // a 200 with the body the source has
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "geo_duckdb_cpp_init"))
		before := map[string]int{"acl": en.gets("acl"), "geo": en.gets("geo"), "bad": en.gets("bad"), "cf": en.gets("cf")}
		want := map[string]string{"acl": store.CellMissing, "geo": store.CellMissing, "bad": store.CellRejected, "cf": store.CellConflict}

		if r := en.sync(t, true); r.Counts["skipped_at_limit"] != 4 || r.Counts["would_land"] != 0 || r.Error != "" {
			t.Fatalf("a dry run at the full catalogue: %+v", r)
		}
		r := en.sync(t, false)
		if r.Counts["skipped_at_limit"] != 4 || r.Counts[store.CellUnchanged] != 2 || // tresor yanked in prod: the catalogue's body unchanged
			r.Counts[store.CellFailed] != 0 || r.Error != "" {
			t.Fatalf("the run at the full catalogue: %+v", r)
		}
		for n, outcome := range want {
			if g := en.gets(n); g != before[n] {
				t.Fatalf("%s requested %d times", n, g-before[n])
			}
			if c := en.cell(t, n); c.Outcome != outcome {
				t.Fatalf("%s's record touched: %+v", n, c)
			}
		}
		if rs := en.releases(t, "tresor"); len(rs) != 1 || rs[0].State != store.ReleaseYanked {
			t.Fatalf("the yank: %+v", rs)
		}
		if rejected, failed := en.runEvents(t, u.TenantID, "upstream.rejected", "failed"); rejected != 2 || failed != 0 { // bad's and cf's, before it was full
			t.Fatalf("events: %d rejected, %d failed runs", rejected, failed)
		}
		en.rel.MaxBytes = 1 << 40
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 2 || r.Error != "" {
			t.Fatalf("with room: %+v", r)
		}
	})
}

// Spec 0038: a run meeting its upstream's full catalogue on its way (spec 0033: catalogue.max_bytes,
// its backlog counted; the upstream followed by no channel, so what it lands stays there): the cell
// with room lands, the first refusal fails its cell and stops new downloads (a cell holding no body
// after it is skipped without a request), a cell holding a body still runs and, refused, keeps the
// body it held; the run ends failed, not interrupted, so the next run comes at its time.
func TestRunMeetsFullCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.up.Config.Concurrency = 1 // the cells in the entries' order
		en.up.Config.Interval = time.Hour
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		sp := en.specOne(store.UpstreamEntry{Name: "acl"}, store.UpstreamEntry{Name: "geo"}, store.UpstreamEntry{Name: "tresor"}, store.UpstreamEntry{Name: "pg"})
		sp.FollowIn = ""
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		tresor := en.cell(t, "tresor")
		used, err := en.st.SourceUsage(ctx, u.TenantID, store.UpstreamSource(u.ID)) // tresor 1.0's body
		if err != nil || used == 0 || tresor.BodyHash == "" {
			t.Fatalf("the backlog: %d %v, tresor %+v", used, err, tresor)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "geo_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.1", "v2.0.0"), 5, "tresor_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "pg", signed(t, en.key, cpp("1.0", "v2.0.0"), 4, "pg_duckdb_cpp_init"))
		en.rel.MaxBytes = used + used*3/2 // room for one more body as long as tresor's (acl's is), not two
		pgBefore := en.gets("pg")
		start := time.Now()
		r := en.sync(t, false)
		if r.Counts[store.CellLanded] != 1 || r.Counts[store.CellFailed] != 2 || r.Counts["skipped_at_limit"] != 1 ||
			!strings.Contains(r.Error, "the run failed") || !strings.Contains(r.Error, "catalogue is full") {
			t.Fatalf("the run: %+v", r)
		}
		if c := en.cell(t, "acl"); c.Outcome != store.CellLanded {
			t.Fatalf("acl: %+v", c)
		}
		if g := en.gets("pg"); g != pgBefore {
			t.Fatalf("pg requested %d times after the refusal", g-pgBefore)
		}
		if c := en.cell(t, "pg"); c.Outcome != store.CellMissing {
			t.Fatalf("pg's record touched: %+v", c)
		}
		if c := en.cell(t, "geo"); c.Outcome != store.CellFailed || !strings.Contains(c.Detail, "catalogue is full") {
			t.Fatalf("geo: %+v", c)
		}
		if c := en.cell(t, "tresor"); c.Outcome != store.CellFailed || c.BodyHash != tresor.BodyHash || c.ETag != tresor.ETag {
			t.Fatalf("tresor's record: %+v, held %+v", c, tresor)
		}
		if rejected, failed := en.runEvents(t, u.TenantID, "upstream.rejected", "failed"); rejected != 0 || failed != 1 {
			t.Fatalf("events: %d rejected, %d failed runs", rejected, failed)
		}
		cur, err := en.up.Get(ctx, admin, "acme", "acme-repo")
		if err != nil || cur.NextRunAt.Before(start.Add(50*time.Minute)) {
			t.Fatalf("the next run (not an interrupted one's): %v %v", cur.NextRunAt, err)
		}
	})
}

// Spec 0038: with the source's catalogue full when a run starts (spec 0033: catalogue.max_bytes, its
// backlog counted; spec 0053 phase 5a-2: the tenant's bytes limit is gone), a cell holding a body
// whose upstream sends no ETag runs as ever (fetched unconditionally; the body the source has passes),
// and a failed fetch keeps the body it holds: its landed build stays its cell's, never collected.
func TestRunAtLimitKeepsBodies(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		path := cellPath("v2.0.0", "linux_amd64", "acl")
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"}))
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "acl", v.Source, store.RuleManual); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.repo.noETag[path] = true
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("2.0 landed: %+v", r)
		}
		landed := en.cell(t, "acl")
		if landed.BodyHash == "" || landed.ETag != "" {
			t.Fatalf("a landed cell without an ETag: %+v", landed)
		}
		used, err := en.st.SourceUsage(ctx, u.TenantID, store.UpstreamSource(u.ID))
		if err != nil || used == 0 {
			t.Fatalf("the backlog: %d %v", used, err)
		}
		en.rel.MaxBytes = used // 2.0, placed nowhere, fills it: no room for a new body
		before := en.gets("acl")
		if r := en.sync(t, false); r.Counts[store.CellLanded]+r.Counts[store.CellUnchanged] != 1 || r.Error != "" || en.gets("acl") != before+1 {
			t.Fatalf("at the limit: %+v", r)
		}
		en.repo.busy[path], en.repo.retryAfter = 1, "" // a failure, retried by the next run
		if r := en.sync(t, false); r.Counts[store.CellFailed] != 1 {
			t.Fatalf("a failed fetch: %+v", r)
		}
		if c := en.cell(t, "acl"); c.BodyHash != landed.BodyHash {
			t.Fatalf("the failed record lost its body: %+v", c)
		}
		// spec 0053 phase 5b-1: the trim keeps the build its cell holds landed
		if _, err := en.rel.TrimLanded(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, en.st, "builds", "body_hash = ? AND landed = ?", landed.BodyHash, true); err != nil || n != 1 {
			t.Fatalf("the cell's landed build trimmed: %d %v", n, err)
		}
	})
}

// Spec 0038: a source's full catalogue (spec 0033: catalogue.max_bytes, the backlog counted) in a
// run: the cell (its build landed, fetched conditionally) is failed, not rejected, keeping the body it
// held, and the run ends failed. Spec 0053 phase 5b-1: the backlog is the stored bodies no release
// holds; once the trim lets 1.0 go (no cell holds it, no delay, not of the keep_landed newest), the
// intake refused for room evicts it (logged and counted) and tries again: 3.0 lands. A release takes
// its build out of the backlog: 2.0 placed by hand makes room for 4.0, nothing evicted.
func TestRunAtFullCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		sp := en.spec(store.UpstreamEntry{Name: "acl"})
		sp.FollowIn = "" // placed nowhere
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("2.0 landed: %+v", r)
		}
		landed := en.cell(t, "acl")
		used, err := en.st.SourceUsage(ctx, u.TenantID, store.UpstreamSource(u.ID))
		if err != nil || used == 0 {
			t.Fatalf("the backlog: %d %v", used, err)
		}
		// the backlog is 1.0 and 2.0 (landed, placed nowhere), bodies of one length: room for one more
		// is not left
		en.rel.MaxBytes = used*3/2 - 1
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("3.0", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		r := en.sync(t, false)
		if r.Counts[store.CellFailed] != 1 || !strings.Contains(r.Error, "the run failed") {
			t.Fatalf("the run: %+v", r)
		}
		if c := en.cell(t, "acl"); c.Outcome != store.CellFailed || !strings.Contains(c.Detail, "catalogue is full") || c.BodyHash != landed.BodyHash ||
			!strings.Contains(c.Detail, "catalogue.keep_landed") || !strings.Contains(c.Detail, "remove entries or platforms") ||
			strings.Contains(c.Detail, "yank") {
			t.Fatalf("the cell: %+v", c)
		}
		if rejected, _ := en.runEvents(t, u.TenantID, "upstream.rejected", "failed"); rejected != 0 {
			t.Fatalf("%d upstream.rejected events", rejected)
		}
		// the trim lets 1.0 go (keep 1: 2.0, its cell's, is the newest); the intake evicts it and 3.0
		// lands under the same bound
		en.rel.KeepLanded = 1
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 1 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		evicted := release.Evictions()
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || r.Error != "" {
			t.Fatalf("with room: %+v", r)
		}
		if n, err := store.CountRaw(ctx, en.st, "builds", "source = ? AND package_version = '1.0'", store.UpstreamSource(u.ID)); err != nil || n != 0 {
			t.Fatalf("1.0 not evicted: %d %v", n, err)
		}
		if release.Evictions() != evicted+1 {
			t.Fatalf("the eviction not counted: %d", release.Evictions()-evicted)
		}
		// 2.0 and 3.0 fill it again: 4.0 is refused, until 2.0's release takes it out of the backlog
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("4.0", "v2.0.0"), 4, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellFailed] != 1 {
			t.Fatalf("4.0 at the bound: %+v", r)
		}
		if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: "upstream:" + u.Name, Version: "2.0"}); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || r.Error != "" || release.Evictions() != evicted+1 {
			t.Fatalf("4.0 after 2.0's release: %+v", r)
		}
	})
}

// Spec 0053 phase 5b-1: a dry run at a full catalogue evicts nothing: it counts the bodies a run
// would evict as freed (the cell would land), deletes no build and so drops no decision (tile's
// only build, its entry removed, is evictable and has one).
func TestDryRunEvictsNothing(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		sp := en.spec(store.UpstreamEntry{Name: "acl"}, store.UpstreamEntry{Name: "tile"})
		sp.FollowIn = ""
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "tile", signed(t, en.key, cpp("1.0", "v2.0.0"), 5, "tile_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.sync(t, false)
		src := store.UpstreamSource(u.ID)
		if _, _, err := en.rel.SetDecision(ctx, admin, "acme", release.DecisionInput{Kind: "skip", Channel: "prod", Source: "upstream:" + u.Name,
			Name: "tile", Version: "1.0"}); err != nil {
			t.Fatal(err)
		}
		if err := en.up.RemoveEntry(ctx, admin, "acme", u.Name, "tile"); err != nil {
			t.Fatal(err)
		}
		en.rel.KeepLanded = 1
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 2 { // acl 1.0, and tile's (its entry removed)
			t.Fatalf("trim: %d %v", n, err)
		}
		used, err := en.st.SourceUsage(ctx, u.TenantID, src)
		if err != nil {
			t.Fatal(err)
		}
		en.rel.MaxBytes = used // full: acl 1.0 and tile 1.0 evictable, acl 2.0 its cell's
		count := func(table string) int64 {
			n, err := store.CountRaw(ctx, en.st, table, "source = ?", src)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		builds, decisions, evicted := count("builds"), count("decisions"), release.Evictions()
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("3.0", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		r := en.sync(t, true)
		if count("builds") != builds || count("decisions") != decisions || decisions != 1 || release.Evictions() != evicted {
			t.Fatalf("a dry run evicted: builds %d -> %d, decisions %d -> %d: %+v", builds, count("builds"), decisions, count("decisions"), r)
		}
		if r.Counts["would_land"] != 1 {
			t.Fatalf("the dry run would not land 3.0 once the evictable builds are gone: %+v", r)
		}
	})
}

// Spec 0038 with spec 0032: a lazy mirror's first request at its full catalogue (spec 0033:
// catalogue.max_bytes) is not fetched, and its cell is recorded failed, so the request is answered
// 404 (not coming) rather than 503 forever, past the ask's window too.
func TestLazyAskAtFullCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		en.fillCatalogue(t, u, 1000)
		miss := release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "b",
			Principal: "user:alice", Lazy: true}
		p := en.puller()
		if coming, err := p.Ask(ctx, true, miss); err != nil || !coming {
			t.Fatalf("a first ask: %v %v", coming, err)
		}
		before := en.gets("b")
		p.Offer(miss)
		p.Drain(ctx)
		if g := en.gets("b"); g != before {
			t.Fatalf("fetched past the limit: %d", g-before)
		}
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE upstream_asks SET asked_at = ? WHERE upstream_id = ?", store.TimeArg(en.st, time.Now().Add(-time.Hour)), u.ID)
		})
		if coming, err := p.Ask(ctx, true, miss); err != nil || coming {
			t.Fatalf("an ask past the window at the limit: %v %v", coming, err)
		}
		cs, err := en.up.Cells(ctx, admin, "acme", u.Name, "", [3]string{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		recorded := false
		for _, c := range cs {
			if c.Name == "b" && c.DuckDBVersion == "v2.0.0" {
				recorded = c.Outcome == store.CellFailed && strings.Contains(c.Detail, "catalogue is full")
			}
		}
		if !recorded {
			t.Fatalf("b's cell: %+v", cs)
		}
	})
}

// Spec 0038: a pull-through fetch of a cell holding no body, at its upstream's full catalogue (spec
// 0033: catalogue.max_bytes), is not requested nor recorded, and is remembered for NegativeTTL (here a
// nanosecond: offered again once there is room, it is fetched).
func TestPullAtFullCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		en.fillCatalogue(t, u, 1000)
		p := en.puller()
		p.NegativeTTL = time.Nanosecond
		miss := release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "tresor"}
		p.Offer(miss)
		p.Drain(ctx)
		if g := en.gets("tresor"); g != 0 || len(en.releases(t, "tresor")) != 0 {
			t.Fatalf("fetched past the limit: %d", g)
		}
		if cs, err := en.up.Cells(ctx, admin, "acme", "pull", "", [3]string{}, 10); err != nil || len(cs) != 0 {
			t.Fatalf("recorded: %+v %v", cs, err)
		}
		en.rel.MaxBytes = 1000 + 1<<20 // room for one body
		time.Sleep(time.Millisecond)
		p.Offer(miss)
		p.Drain(ctx)
		if rs := en.releases(t, "tresor"); len(rs) != 1 {
			t.Fatalf("pulled with room: %+v", rs)
		}
	})
}
