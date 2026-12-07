package upstream_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 4b: the upstream tests on rules. An upstream fills the catalogue; the channel it is
// made in follows it, and another channel takes it by a follow of its own.

// channelReleases lists a channel's releases of a name.
func (en *env) channelReleases(t *testing.T, channel, name string) []store.Candidate {
	t.Helper()
	rs, err := en.rel.List(ctx, admin, "acme", channel, name)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// A run lands its builds in the catalogue (cells landed, then unchanged), with the upstream's
// arrival events; the channel it was made in and another that follows it both place them at once.
// Unfollowed in its home channel, the upstream keeps filling the catalogue for the other.
func TestRunFillsCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"}))
		if err != nil {
			t.Fatal(err)
		}
		if f, err := en.rel.Follow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil || f.Mode != store.RuleAuto {
			t.Fatalf("the home channel's follow: %+v %v", f, err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || len(r.Problems) != 0 {
			t.Fatalf("the first run: %+v", r)
		}
		for _, ch := range []string{"prod", "other"} {
			rs := en.channelReleases(t, ch, "acl")
			if len(rs) != 1 || rs[0].Origin != store.OriginUpstream || rs[0].Source != store.UpstreamSource(u.ID) || rs[0].Seq == 0 ||
				!strings.Contains(rs[0].Provenance, `"placed":"auto"`) {
				t.Fatalf("%s: %+v", ch, rs)
			}
			v, err := en.rel.Source(ctx, admin, "acme", ch, "acl")
			if err != nil || v.Mode != store.RuleFollow {
				t.Fatalf("%s's rule: %+v %v", ch, v, err)
			}
		}
		evs, err := en.st.ListEvents(ctx, u.TenantID, store.EventFilter{Kind: "catalogue.arrival"})
		if err != nil || len(evs) != 1 {
			t.Fatalf("the arrival: %+v %v", evs, err)
		}
		var f map[string]any
		if err := json.Unmarshal([]byte(evs[0].Data), &f); err != nil || f["upstream"] != "acme-repo" || f["source"] != "upstream:acme-repo" ||
			f["trigger"] != "sync" || f["key"] == "" || !strings.HasSuffix(f["url"].(string), "/v2.0.0/linux_amd64/acl.duckdb_extension.gz") {
			t.Fatalf("the arrival's fields: %v %v", f, err)
		}
		if r := en.sync(t, false); r.Counts[store.CellUnchanged] != 1 {
			t.Fatalf("the run again: %+v", r)
		}
		// the home channel unfollows it: the next version reaches the other channel only
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run of 2.0: %+v", r)
		}
		if rs := en.channelReleases(t, "other", "acl"); len(rs) != 2 || rs[0].PackageVersion != "2.0" {
			t.Fatalf("other after 2.0: %+v", rs)
		}
		if rs := en.channelReleases(t, "prod", "acl"); len(rs) != 1 || rs[0].PackageVersion != "1.0" {
			t.Fatalf("prod, which follows it no more (its rule manual now): %+v", rs)
		}
	})
}

// The eager matrix is the DuckDB versions registered on the server, or the upstream's own list: no
// channel drives it. A channel places the builds its own DuckDB versions serve.
func TestMatrixServer(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		for _, v := range []string{"v2.0.0", "v2.1.0"} {
			en.repo.put(v, "linux_amd64", "acl", signed(t, en.key, cpp("1.0", v), 1, "acl_duckdb_cpp_init"))
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "other", []string{"v2.1.0"}, nil)
			return err
		})
		sp := en.spec(store.UpstreamEntry{Name: "acl"})
		sp.DuckDBVersions = nil // the server's: v2.0.0 and v2.1.0
		if _, err := en.up.Add(ctx, admin, "acme", sp); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 2 {
			t.Fatalf("a run of the server's matrix: %+v", r)
		}
		if rs := en.channelReleases(t, "prod", "acl"); len(rs) != 1 || rs[0].Slot != "v2.0.0" {
			t.Fatalf("prod serves v2.0.0 only: %+v", rs)
		}
		if rs := en.channelReleases(t, "other", "acl"); len(rs) != 2 {
			t.Fatalf("other serves both: %+v", rs)
		}
		// its own list: one version, registered on the server; an unregistered one is refused
		own := en.spec(store.UpstreamEntry{Name: "geo"})
		own.Name, own.Channel, own.DuckDBVersions = "own", "other", []string{"v9.9.9"}
		if _, err := en.up.Add(ctx, admin, "acme", own); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("an unregistered version: %v", err)
		}
		own.DuckDBVersions = []string{"v2.1.0"}
		u, err := en.up.Add(ctx, admin, "acme", own)
		if err != nil || len(u.DuckDBVersions) != 1 {
			t.Fatalf("its own list: %+v %v", u, err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "geo_duckdb_cpp_init"))
		en.repo.put("v2.1.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.1.0"), 3, "geo_duckdb_cpp_init"))
		if _, err := en.up.Sync(ctx, admin, "acme", "own", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		cells, err := en.up.Cells(ctx, admin, "acme", "own", "", [3]string{}, 10)
		if err != nil || len(cells) != 1 || cells[0].DuckDBVersion != "v2.1.0" || cells[0].Outcome != store.CellLanded {
			t.Fatalf("its own matrix's cells: %+v %v", cells, err)
		}
	})
}

// A lazy mirror is asked from any channel that takes it: a follow of another channel; a channel
// whose rule of the name names another source, or that neither follows it nor has a rule naming
// it, asks nothing, and a miss offered for it fetches nothing.
func TestLazyAskThroughFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "b", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "b_duckdb_cpp_init"))
		sp := en.spec(store.UpstreamEntry{Name: "b"})
		sp.FetchMode = store.FetchLazy
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil {
			t.Fatal(err)
		}
		other, err := en.st.GetChannel(ctx, "acme", "other")
		if err != nil {
			t.Fatal(err)
		}
		miss := func(channelID string) release.Miss {
			return release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: channelID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
				Name: "b", Lazy: true}
		}
		// neither channel takes it: no snapshot offers it, and a miss fetches nothing
		for _, ch := range []string{"prod", "other"} {
			if pt := en.snapshot(t, ch).PullThroughFor("v2.0.0", "linux_amd64", "b"); pt != nil {
				t.Fatalf("%s offers to an upstream it does not take: %+v", ch, pt)
			}
		}
		p := en.puller()
		p.Offer(miss(other.ID))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b")); g != 0 {
			t.Fatalf("a miss in a channel that does not take the upstream fetched %d times", g)
		}
		// other follows it: its miss is an ask, fetched into the catalogue and placed there
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if pt := en.snapshot(t, "other").PullThroughFor("v2.0.0", "linux_amd64", "b"); pt == nil || pt.UpstreamID != u.ID || !pt.Lazy {
			t.Fatalf("other's snapshot: %+v", pt)
		}
		p = en.puller()
		p.Offer(miss(other.ID))
		p.Drain(ctx)
		if rs := en.channelReleases(t, "other", "b"); len(rs) != 1 || rs[0].Origin != store.OriginUpstream {
			t.Fatalf("other after its ask: %+v", rs)
		}
		if rs := en.channelReleases(t, "prod", "b"); len(rs) != 0 {
			t.Fatalf("prod, which follows it no more: %+v", rs)
		}
		if asks, _ := p.Asks(ctx); asks[upstream.AskFetched] != 1 {
			t.Fatalf("the asks: %v", asks)
		}
		// a rule of other naming another source wins the name: other asks the upstream nothing more
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "other", "b", store.SourceTenant, store.RuleManual)
			return err
		})
		if pt := en.snapshot(t, "other").PullThroughFor("v2.0.0", "linux_amd64", "b"); pt != nil {
			t.Fatalf("a rule naming another source: %+v", pt)
		}
	})
}

// A pull-through upstream is asked from a channel whose rule of the name names it, without a follow:
// that name only.
func TestPullThroughByRule(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "geo_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "other", "tresor", "upstream:pull", store.RuleAuto)
			return err
		})
		snap := en.snapshot(t, "other")
		if pt := snap.PullThroughFor("v2.0.0", "linux_amd64", "tresor"); pt == nil || pt.UpstreamID != u.ID || pt.Lazy {
			t.Fatalf("the rule's name: %+v", pt)
		}
		if pt := snap.PullThroughFor("v2.0.0", "linux_amd64", "geo"); pt != nil {
			t.Fatalf("a name no rule names, the upstream not followed: %+v", pt)
		}
		other, err := en.st.GetChannel(ctx, "acme", "other")
		if err != nil {
			t.Fatal(err)
		}
		p := en.puller()
		p.Offer(release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: other.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
			Name: "tresor"})
		p.Drain(ctx)
		if rs := en.channelReleases(t, "other", "tresor"); len(rs) != 1 || rs[0].Source != store.UpstreamSource(u.ID) {
			t.Fatalf("other after the miss: %+v", rs)
		}
	})
}

// A passthrough channel made to follow an upstream of another channel (spec 0053 phase 4b): checked
// at its creation (a duckdb-core upstream, eager mirror or bundle, public), it takes its builds with
// DuckDB's signature; a change of the upstream that breaks it is refused.
func TestCreatePassthrough(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		h := en.passthrough(t, "json") // core, made in the passthrough channel mirror
		// a lazy core mirror, and a private one, made in prod
		lazy := upstream.Spec{Name: "lazy", Kind: store.UpstreamCore, Channel: "prod", Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}, FetchMode: store.FetchLazy, Visibility: store.Public}
		priv := upstream.Spec{Name: "priv", Kind: store.UpstreamCore, Channel: "prod", Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "inet"}}}
		pub := upstream.Spec{Name: "pub", Kind: store.UpstreamCore, Channel: "prod", Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "parquet"}}, Visibility: store.Public, DuckDBVersions: []string{"v2.0.0"}}
		for _, sp := range []upstream.Spec{lazy, priv, pub} {
			if _, err := en.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string]string{"lazy": "eager mirror", "priv": "public", "acme-nope": "not one of"} {
			if _, err := en.ten.CreatePassthrough(ctx, admin, "acme", "auto-"+name, name); !errors.Is(err, store.ErrInvalid) ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("a passthrough channel following %s: %v", name, err)
			}
		}
		ch, err := en.ten.CreatePassthrough(ctx, admin, "acme", "autoload", "pub")
		if err != nil || ch.Kind != store.ChannelPassthrough {
			t.Fatalf("a passthrough channel following pub: %+v %v", ch, err)
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "autoload", []string{"v2.0.0"}, nil)
			return err
		})
		if fs, err := en.rel.Follows(ctx, admin, "acme", "autoload"); err != nil || len(fs) != 1 || fs[0].Source != "upstream:pub" {
			t.Fatalf("its one follow: %+v %v", fs, err)
		}
		// what breaks it is refused while it follows pub
		if _, err := en.up.Set(ctx, admin, "acme", "pub", store.Private, "", 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("pub made private: %v", err)
		}
		if _, err := en.up.SetFetchMode(ctx, admin, "acme", "pub", store.FetchLazy, 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("pub made lazy: %v", err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", "upstream:core", ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a second follow: %v", err)
		}
		// its builds, placed with DuckDB's signature
		pq := signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "parquet_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "parquet", pq)
		if _, err := en.up.Sync(ctx, admin, "acme", "pub", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		code, body, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension")
		if code != 200 || string(body) != string(pq) {
			t.Fatalf("the passthrough channel serves %d (%d bytes)", code, len(body))
		}
	})
}
