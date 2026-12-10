package stats_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/stats"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

func TestInstalls(t *testing.T) {
	s := &stats.Installs{Max: 2}
	if !s.First("p", "r", "c", "d") || s.First("p", "r", "c", "d") {
		t.Fatal("the first, then not")
	}
	if !s.First("p", "r", "c", "d2") || !s.First("q", "r", "c", "d") {
		t.Fatal("another day, another principal")
	}
	if !s.First("p", "r", "c", "d") {
		t.Fatal("the least recently seen is forgotten beyond Max")
	}
	// one principal's events a day are bounded: a flood of clients or releases makes no more
	a := &stats.Installs{MaxPerActor: 3}
	n := 0
	for i := range 10 {
		if a.First("p", "r", string(rune('a'+i)), "d") {
			n++
		}
	}
	if n != 3 || !a.First("q", "r", "c", "d") || !a.First("p", "r", "z", "d2") {
		t.Fatalf("per principal and day: %d", n)
	}
	// a late request of the day before (its counts are gone) never resets the new day's
	if !a.First("p", "r", "y", "d") || !a.First("p", "r", "x", "d2") || !a.First("p", "r", "w", "d2") || a.First("p", "r", "v", "d2") {
		t.Fatal("around midnight")
	}
	b := &stats.Installs{MaxActors: 2}
	if !b.First("p", "r", "c", "d") || !b.First("q", "r", "c", "d") || b.First("x", "r", "c", "d") || !b.First("p", "r2", "c", "d") {
		t.Fatal("principals a day")
	}
}

func TestCounterAndDaily(t *testing.T) {
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "kista.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn := store.Tenant{Name: "acme", DisplayName: "Acme"}
	ch := store.Channel{Name: "prod", Kind: store.ChannelSigned}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.CreateTenant(ctx, &tn); err != nil {
			return err
		}
		ch.TenantID = tn.ID
		return tx.CreateChannel(ctx, &ch)
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return now }
	c := stats.Downloads(st, slog.New(slog.DiscardHandler))
	k := store.DownloadKey{TenantID: tn.ID, ChannelID: ch.ID, Name: "acl", PackageVersion: "1.0", Platform: "linux_amd64",
		DuckDBVersion: "v2.0.0", Day: "2026-10-08"}
	for range 3 {
		c.Add(k)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	c.Flush(gone) // the store refuses: the counts are kept
	c.Add(k)
	c.Flush(ctx)
	// installs of 2026-10-08: alice twice, bob once (two releases' worth of keys: one)
	now = time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
	for _, who := range []string{"principal:acme/i|alice", "principal:acme/i|alice", "principal:acme/i|bob"} {
		e, err := st.NewEvent(ctx, tn.ID, who, "install", audit.OK, "channel:prod/ext:acl/release:r1",
			map[string]any{"release": "r1", "name": "acl", "version": "1.0", "platform": "linux_amd64"})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.InsertEvents(ctx, []store.Event{e}); err != nil {
			t.Fatal(err)
		}
	}
	// usage of 2026-10-08 (spec 0012 phase 1b): alice twice and bob on 1.0, alice on 1.1
	for _, u := range [][2]string{{"principal:acme/i|alice", "1.0"}, {"principal:acme/i|alice", "1.0"}, {"principal:acme/i|bob", "1.0"},
		{"principal:acme/i|alice", "1.1"}} {
		e, err := st.NewEvent(ctx, tn.ID, u[0], "extension.use", audit.OK, "channel:prod/ext:acl", map[string]any{"version": u[1]})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.InsertEvents(ctx, []store.Event{e}); err != nil {
			t.Fatal(err)
		}
	}
	// within the hour after the day ends: not yet (the replicas' writers may hold its events)
	now = time.Date(2026, 10, 9, 0, 30, 0, 0, time.UTC)
	d := &stats.Daily{Store: st, Holder: "test", Retention: 365 * 24 * time.Hour, EventRetention: 30 * 24 * time.Hour,
		Log: slog.New(slog.DiscardHandler)}
	d.Once(ctx)
	if done, _ := st.StatisticsDayDone(ctx, "2026-10-08"); done {
		t.Fatal("a day counted within the grace")
	}
	now = time.Date(2026, 10, 9, 1, 30, 0, 0, time.UTC)
	d.Once(ctx)
	rows, err := st.DownloadRows(ctx, tn.ID, store.StatsFilter{From: "2026-10-01", To: "2026-10-09"}, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	var count, installers int64
	for _, r := range rows {
		count, installers = count+r.Count, installers+r.Installers
	}
	if count != 4 || installers != 2 {
		t.Fatalf("counts and installers: %+v", rows)
	}
	urows, err := st.UsageRows(ctx, tn.ID, store.StatsFilter{From: "2026-10-08", To: "2026-10-08"}, 100, nil)
	users := map[string]int64{}
	for _, r := range urows {
		users[r.PackageVersion] += r.Users
	}
	if err != nil || users["1.0"] != 2 || users["1.1"] != 1 || len(urows) != 2 {
		t.Fatalf("usage users: %+v %v", urows, err)
	}
	if done, _ := st.StatisticsDayDone(ctx, "2026-10-02"); !done {
		t.Fatal("a week of days counted (none had installs)")
	}
	// again: nothing new, the day is done and keeps its installers
	d.Once(ctx)
	rows, _ = st.DownloadRows(ctx, tn.ID, store.StatsFilter{From: "2026-10-01", To: "2026-10-09"}, 100, nil)
	if len(rows) != 2 || rows[1].Installers != 2 {
		t.Fatalf("a second pass: %+v", rows)
	}
	// days whose first events the buffer no longer holds are not counted (nor marked)
	d2 := &stats.Daily{Store: st, Holder: "test", EventRetention: 48 * time.Hour, Days: 10, Log: slog.New(slog.DiscardHandler)}
	d2.Once(ctx)
	if done, _ := st.StatisticsDayDone(ctx, "2026-09-29"); done {
		t.Fatal("a day beyond the events' retention was marked")
	}
	// statistics past their retention go
	now = time.Date(2027, 10, 9, 1, 30, 0, 0, time.UTC)
	d.Once(ctx)
	if rows, _ := st.DownloadRows(ctx, tn.ID, store.StatsFilter{From: "2026-01-01", To: "2027-12-31"}, 100, nil); len(rows) != 0 {
		t.Fatalf("after the retention: %+v", rows)
	}
}

// A counter's budget is its own: a report whose new keys would go beyond it is dropped whole and
// counted; counts of keys already waiting are still added.
func TestCountsBudget(t *testing.T) {
	var written map[string]int64
	c := &stats.Counts[string]{Max: 4, Log: slog.New(slog.DiscardHandler), What: "test",
		Write: func(_ context.Context, m map[string]int64) ([]string, error) { written = m; return nil, nil }}
	if !c.AddAll(map[string]int64{"a": 1, "b": 2, "c": 3}) {
		t.Fatal("within the budget")
	}
	if c.AddAll(map[string]int64{"a": 1, "d": 1, "e": 1}) || c.Dropped() != 1 {
		t.Fatalf("beyond the budget: dropped %d", c.Dropped())
	}
	if !c.AddAll(map[string]int64{"a": 1, "d": 1}) {
		t.Fatal("up to the budget")
	}
	for range 2 {
		if !c.AddAll(map[string]int64{"c": stats.MaxCount}) {
			t.Fatal("adding to a key waiting")
		}
	}
	c.Flush(ctx)
	if written["c"] != stats.MaxCount {
		t.Fatalf("a sum saturates: %d", written["c"])
	}
	if written["a"] != 2 || written["d"] != 1 || written["e"] != 0 || len(written) != 4 {
		t.Fatalf("written: %v", written)
	}
}

// Spec 0036 phase 2: the daily pass counts an install under its release's source; spec 0053 phase
// 5c-1 (the coordinator's review): the release's stored source, read by the release's id, so an
// install and its download are one source: an upstream's install event names the source by its label
// (a 63-character name, longer than the stored column takes, on every engine), and grouped by source
// its installers and its download are one row; a release gone counts under the event's label resolved
// back to its source, "" when the event names none or the label resolves to none; a release's own
// source wins over its event's label (a removed upstream whose name another took since), a purged
// release's too, as its purged slot keeps it (the coordinator's post-PR review).
func TestDailySources(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			st := e.Open(t)
			tn := store.Tenant{Name: "acme"}
			ch := store.Channel{Name: "prod", Kind: store.ChannelSigned}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error {
				if err := tx.CreateTenant(ctx, &tn); err != nil {
					return err
				}
				ch.TenantID = tn.ID
				return tx.CreateChannel(ctx, &ch)
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
			st.Now = func() time.Time { return now }
			at := store.TimeArg(st, now)
			long := strings.Repeat("u", 63) // the longest upstream name: its label is 72 characters
			for _, q := range [][]any{
				{"INSERT INTO sources (id, kind, name) VALUES ('u', 'upstream', ?)", long},
				// w, removed, its name "core" taken since by v: an install labelled upstream:core while w
				// was live counts under w, its release's, never under v, which the label names now
				{"INSERT INTO sources (id, kind, name, removed_at) VALUES ('w', 'upstream', 'core', ?)", at},
				{"INSERT INTO sources (id, kind, name) VALUES ('v', 'upstream', 'core')"},
				{"INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
					"created_at, created_by, checked) VALUES ('b5', 'upstream:w', 'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, " +
					"'upstream', ?, 'os:1:t', ?)", strings.Repeat("5", 64), at, true},
				{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, " +
					"created_at, created_by, state_changed_at, state_changed_by, version, origin, source) VALUES ('r5', ?, ?, 'b5', 'acl', '1.0', " +
					"'linux_amd64', 'v2.0.0', 'yanked', 'public', 2, ?, 'os:1:t', ?, 'os:1:t', 1, 'upstream', 'upstream:w')", tn.ID, ch.ID, at, at},
				// r6, w's release purged since: its purged slot keeps its source (the coordinator's post-PR review)
				{"INSERT INTO purged_slots (channel_id, source, name, package_version, platform, slot, abi, body_hash, seq, release_id, purged_at) " +
					"VALUES (?, 'upstream:w', 'acl', '1.1', 'linux_amd64', 'v2.0.0', 'cpp', ?, 3, 'r6', ?)", ch.ID, strings.Repeat("6", 64), at},
				{"INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
					"created_at, created_by, checked) VALUES ('b2', 'upstream:u', 'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, " +
					"'upstream', ?, 'os:1:t', ?)", strings.Repeat("2", 64), at, true},
				{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, " +
					"created_at, created_by, state_changed_at, state_changed_by, version, origin, source) VALUES ('r2', ?, ?, 'b2', 'acl', '1.0', " +
					"'linux_amd64', 'v2.0.0', 'active', 'public', 1, ?, 'os:1:t', ?, 'os:1:t', 1, 'upstream', 'upstream:u')", tn.ID, ch.ID, at, at},
			} {
				if err := store.ExecRaw(ctx, st, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			for _, src := range []string{"upstream:u", "upstream:w"} {
				if _, err := st.AddDownloadCounts(ctx, map[store.DownloadKey]int64{{TenantID: tn.ID, ChannelID: ch.ID, Source: src, Name: "acl",
					PackageVersion: "1.0", Platform: "linux_amd64", DuckDBVersion: "v2.0.0", Day: "2026-10-08", Authenticated: true}: 1}); err != nil {
					t.Fatal(err)
				}
			}
			for _, ev := range []struct {
				who  string
				data map[string]any
			}{
				{"principal:acme/i|alice", map[string]any{"release": "r2", "source": "upstream:" + long, "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|bob", map[string]any{"release": "r2", "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|carol", map[string]any{"release": "r1", "source": "tenant:acme", "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|dave", map[string]any{"release": "r3", "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|erin", map[string]any{"release": "r4", "source": "upstream:nope", "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|fay", map[string]any{"release": "r5", "source": "upstream:core", "name": "acl", "version": "1.0", "platform": "linux_amd64"}},
				{"principal:acme/i|gil", map[string]any{"release": "r6", "source": "upstream:core", "name": "acl", "version": "1.1", "platform": "linux_amd64"}},
			} {
				e, err := st.NewEvent(ctx, tn.ID, ev.who, "install", audit.OK, "channel:prod/ext:acl/release:"+ev.data["release"].(string), ev.data)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.InsertEvents(ctx, []store.Event{e}); err != nil {
					t.Fatal(err)
				}
			}
			now = time.Date(2026, 10, 9, 1, 30, 0, 0, time.UTC)
			(&stats.Daily{Store: st, Holder: "test", EventRetention: 30 * 24 * time.Hour, Log: slog.New(slog.DiscardHandler)}).Once(ctx)
			rows, err := st.DownloadRows(ctx, tn.ID, store.StatsFilter{From: "2026-10-08", To: "2026-10-08"}, 100, nil)
			if err != nil {
				t.Fatal(err)
			}
			type sum struct{ count, installers int64 }
			got := map[string]sum{}
			for _, r := range rows {
				g := got[r.Source]
				g.count, g.installers = g.count+r.Count, g.installers+r.Installers
				got[r.Source] = g
			}
			if len(got) != 4 || got["upstream:u"] != (sum{1, 2}) || got["upstream:w"] != (sum{1, 2}) || got[store.TenantSource(tn.ID)] != (sum{0, 1}) ||
				got[""] != (sum{0, 2}) {
				t.Fatalf("by source: %+v (rows %+v)", got, rows)
			}
		})
	}
}
