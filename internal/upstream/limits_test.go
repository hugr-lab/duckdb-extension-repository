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
			return tx.PutEntryMeta(ctx, store.EntryMeta{TenantID: u.TenantID, PackageType: "duckdb_extension", Source: store.UpstreamSource(u.ID),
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
		if stale, err := en.st.StaleMirrorLanded(ctx); err != nil || len(stale) != 0 {
			t.Fatalf("the landed build is stale: %+v %v", stale, err)
		}
	})
}

// Spec 0038: a source's full catalogue (spec 0033: catalogue.max_bytes, the backlog counted) in a
// run: the cell (its build landed, fetched conditionally) is failed, not rejected, keeping the body it
// held, and the run ends failed; placing the build placed nowhere makes room.
func TestRunAtFullCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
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
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("2.0 landed: %+v", r)
		}
		landed := en.cell(t, "acl")
		used, err := en.st.SourceUsage(ctx, u.TenantID, store.UpstreamSource(u.ID))
		if err != nil || used == 0 {
			t.Fatalf("the backlog: %d %v", used, err)
		}
		// room for one body as long as 2.0's (3.0's is), not for two: 3.0 alone would fit, beside 2.0,
		// placed nowhere, it does not
		en.rel.MaxBytes = 2*used - 1
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("3.0", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		r := en.sync(t, false)
		if r.Counts[store.CellFailed] != 1 || !strings.Contains(r.Error, "the run failed") {
			t.Fatalf("the run: %+v", r)
		}
		if c := en.cell(t, "acl"); c.Outcome != store.CellFailed || !strings.Contains(c.Detail, "catalogue is full") || c.BodyHash != landed.BodyHash {
			t.Fatalf("the cell: %+v", c)
		}
		if rejected, _ := en.runEvents(t, u.TenantID, "upstream.rejected", "failed"); rejected != 0 {
			t.Fatalf("%d upstream.rejected events", rejected)
		}
		// placed by hand, 2.0 leaves the backlog: 3.0 lands under the same bound
		if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: v.Source, Version: "2.0"}); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || r.Error != "" {
			t.Fatalf("with room: %+v", r)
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
