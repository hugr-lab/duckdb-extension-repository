package upstream_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// placePass runs one placement pass, a sweep.
func placePass(en *env) {
	(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
}

// addUp adds an upstream of the test repository by a name, following a channel ("": none).
func addUp(t *testing.T, en *env, name, follow string, platforms []string, entries ...store.UpstreamEntry) store.Upstream {
	t.Helper()
	sp := en.spec(entries...)
	sp.Name = name
	if platforms != nil {
		sp.Platforms = platforms
	}
	u, err := en.addIn(sp, follow)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// syncUp syncs an upstream by name, runs it, and runs one placement pass (spec 0053 phase 5b-6,
// P22: a run places at once in the passthrough channels only).
func syncUp(t *testing.T, en *env, name string) {
	t.Helper()
	if _, err := en.up.Sync(ctx, admin, name, false); err != nil {
		t.Fatal(err)
	}
	en.run.Once(ctx)
	placePass(en)
}

// Spec 0053 phase 4d (post-PR review): a removed source places nothing. An auto rule naming a
// removed upstream does not place its leftover 2.0 once the delay it landed within passes, nor the
// rest of a version the channel holds (1.0 on another platform).
func TestRemovedSourcePlacesNothing(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		musl := "linux_amd64_musl"
		muslOf := func(ver string) []byte {
			m := cpp(ver, "v2.0.0")
			m.Platform = musl
			return signed(t, en.key, m, 3, "acl_duckdb_cpp_init")
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		addUp(t, en, "r-repo", "prod", []string{"linux_amd64", musl}, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r-repo")
		if rs := en.releases(t, "acl"); len(rs) != 1 {
			t.Fatalf("1.0: %+v", rs)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "acl", "upstream:r-repo", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		en.repo.put("v2.0.0", musl, "acl", muslOf("1.0"))
		syncUp(t, en, "r-repo")
		if rs := en.releases(t, "acl"); len(rs) != 1 {
			t.Fatalf("placed within the delay: %+v", rs)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Waiting != "2.0" || v.WaitsUntil.IsZero() {
			t.Fatalf("2.0 waits for the delay while its source is live: %+v %v", v, err)
		}
		r, err := en.up.Get(ctx, admin, "r-repo")
		if err != nil {
			t.Fatal(err)
		}
		if err := en.up.Remove(ctx, admin, "r-repo", 0); err != nil {
			t.Fatal(err)
		}
		// spec 0053 phase 5c-1: the rule names the removed source by its id, and its leftovers wait for
		// nothing (the sources view reads Removed, no longer the labels' membership)
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Source != "upstream-id:"+r.ID || v.Waiting != "" ||
			!v.WaitsUntil.IsZero() {
			t.Fatalf("a removed source's leftovers wait: %+v %v", v, err)
		}
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", 0); err != nil {
			t.Fatal(err)
		}
		placePass(en)
		if rs := en.releases(t, "acl"); len(rs) != 1 || rs[0].PackageVersion != "1.0" || rs[0].Platform != "linux_amd64" {
			t.Fatalf("a removed upstream's builds placed after its removal: %+v", rs)
		}
		// the rule naming the removed source counts as none for a miss too (the snapshot's Gone): a
		// pull-through upstream the channel follows is offered the name
		p, err := en.add(en.pullSpec(store.UpstreamEntry{Name: "acl"}))
		if err != nil {
			t.Fatal(err)
		}
		if got := ptID(en.snapshot(t, "prod").PullThroughFor("v2.0.0", "linux_amd64", "acl")); got != p.ID {
			t.Fatalf("a miss of a name a removed source's rule names: offered to %q, want the followed pull-through %s", got, p.ID)
		}
	})
}

// Spec 0053 phase 5c-1: a follow's look at a source removed while the follow still stood (the removal
// drops it in its transaction; a look begun before reads it) takes no name: its source's label says
// Removed, and the look stops before any rule is written.
func TestRemovedFollowTakesNothing(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u := addUp(t, en, "r-repo", "prod", nil, store.UpstreamEntry{Name: "acl"})
		if _, err := en.up.Sync(ctx, admin, "r-repo", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx) // landed in the catalogue; no pass has looked yet
		if err := store.ExecRaw(ctx, en.st, "UPDATE sources SET removed_at = ? WHERE kind = 'upstream' AND id = ?",
			store.TimeArg(en.st, en.st.Now()), u.ID); err != nil {
			t.Fatal(err)
		}
		placePass(en)
		if sel, err := en.st.ChannelSources(ctx, en.chID(t, "prod"), "acl"); err != nil || len(sel) != 0 {
			t.Fatalf("a removed source's name taken by its follow: %+v %v", sel, err)
		}
		if rs := en.releases(t, "acl"); len(rs) != 0 {
			t.Fatalf("placed: %+v", rs)
		}
	})
}

// servedAcl is what prod serves of acl for v2.0.0 on linux_amd64.
func servedAcl(t *testing.T, en *env) *store.Candidate {
	t.Helper()
	return en.snapshot(t, "prod").Flat("v2.0.0", "linux_amd64", "acl", release.Everything)
}

// Spec 0053 phase 4d (post-PR review): a follow taking a removed upstream's name records the source
// it replaced: the channel serves that one's releases (listed as selected) until the new source has a
// release of the name, and stops for good at its first: a yank or a purge of the new source's
// release does not bring the removed source back.
func TestReplacedSourceServedOnce(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		r := addUp(t, en, "r-repo", "prod", nil, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r-repo")
		if err := en.up.Remove(ctx, admin, "r-repo", 0); err != nil {
			t.Fatal(err)
		}
		// b, followed manual, takes the name and places nothing: r's 1.0 is still served, as selected
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		b := addUp(t, en, "b-repo", "", nil, store.UpstreamEntry{Name: "acl"})
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:b-repo", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		syncUp(t, en, "b-repo")
		placePass(en)
		sel, err := en.st.ChannelSources(ctx, en.chID(t, "prod"), "acl")
		if err != nil || sel["acl"].Source != store.UpstreamSource(b.ID) {
			t.Fatalf("the rule: %+v %v", sel["acl"], err)
		}
		if rep, err := en.st.ChannelReplaced(ctx, en.chID(t, "prod")); err != nil || rep["acl"] != store.UpstreamSource(r.ID) {
			t.Fatalf("the source the rule replaced: %v %v", rep, err)
		}
		if c := servedAcl(t, en); c == nil || c.PackageVersion != "1.0" || c.Source != store.UpstreamSource(r.ID) {
			t.Fatalf("r's 1.0 not served while b has no release: %+v", c)
		}
		rs := en.releases(t, "acl")
		if len(rs) != 1 || !selectedIn(t, en, rs[0].ID) {
			t.Fatalf("r's 1.0 not listed as selected: %+v", rs)
		}
		// the sources view tells the removed source served, by its id (spec 0053 phase 5c-1), and its
		// current version
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Serving != "upstream-id:"+r.ID || v.Current != "1.0" ||
			v.Source != "upstream:b-repo" {
			t.Fatalf("the sources view while r's 1.0 is served: %+v %v", v, err)
		}
		// b's first release: r's is served no more
		placed, _, err := en.rel.Place(ctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: "upstream:b-repo", Version: "2.0"})
		if err != nil || len(placed) != 1 {
			t.Fatalf("b's 2.0 placed: %+v %v", placed, err)
		}
		if c := servedAcl(t, en); c == nil || c.Source != store.UpstreamSource(b.ID) {
			t.Fatalf("b's 2.0 not served: %+v", c)
		}
		if selectedIn(t, en, rs[0].ID) {
			t.Fatal("r's 1.0 still listed as selected")
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Serving != "" || v.Current != "2.0" {
			t.Fatalf("the sources view once b's 2.0 is served: %+v %v", v, err)
		}
		if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "acl", placed[0].ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		if c := servedAcl(t, en); c != nil {
			t.Fatalf("served after the yank: %+v", c)
		}
		if _, err := en.rel.Purge(ctx, admin, "acme", "prod", "acl", placed[0].ID, 0); err != nil {
			t.Fatal(err)
		}
		if c := servedAcl(t, en); c != nil {
			t.Fatalf("served after the purge: %s from %s", c.PackageVersion, c.Source)
		}
	})
}

// selectedIn reports whether the release list marks a release of prod's acl as selected (served).
func selectedIn(t *testing.T, en *env, id string) bool {
	t.Helper()
	c, err := en.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	sel, err := en.st.ChannelSources(ctx, c.ID, "acl")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := en.st.ChannelReplaced(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	labels, err := en.st.SourceLabelsOf(ctx, sel["acl"].Source, rep["acl"])
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range en.releases(t, "acl") {
		if r.ID == id {
			x, ruled := sel["acl"]
			return ruled && store.Served(x.Source, rep["acl"], labels) == r.Source
		}
	}
	return false
}

// Spec 0053 phase 4d (post-PR review): only one removed source is ever served. r1's name goes to r2,
// which places 2.0; r2 is removed and r3 takes the name placing nothing: r2's 2.0 is served, never
// r1's 1.0 with it.
func TestOneRemovedSourceServed(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		addUp(t, en, "r1", "prod", nil, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r1")
		if err := en.up.Remove(ctx, admin, "r1", 0); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		r2 := addUp(t, en, "r2", "prod", nil, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r2")
		placePass(en)
		if err := en.up.Remove(ctx, admin, "r2", 0); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("3.0", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		addUp(t, en, "r3", "", nil, store.UpstreamEntry{Name: "acl"})
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:r3", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		syncUp(t, en, "r3")
		placePass(en)
		snap := en.snapshot(t, "prod")
		if c := snap.Versioned("v2.0.0", "linux_amd64", "acl", "1.0", release.Everything); c != nil {
			t.Fatalf("r1's 1.0 served: %+v", c)
		}
		if c := snap.Versioned("v2.0.0", "linux_amd64", "acl", "2.0", release.Everything); c == nil || c.Source != store.UpstreamSource(r2.ID) {
			t.Fatalf("r2's 2.0 not served: %+v", c)
		}
	})
}

// Spec 0053 phase 4d (post-PR review): a follow taking a removed source's name renews the channel's
// snapshot: a snapshot cached before serves the follow's own release at once, not the removed
// source's.
func TestTakeNameRenewsSnapshot(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		addUp(t, en, "f-repo", "prod", nil, store.UpstreamEntry{Name: "acl", Versions: []string{"1.0"}})
		syncUp(t, en, "f-repo")
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		addUp(t, en, "r-repo", "", nil, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r-repo")
		if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "acl", "upstream:r-repo", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		placePass(en)
		snaps := &release.Snapshots{Store: en.st}
		served := func() string {
			t.Helper()
			c, err := en.st.GetChannel(ctx, "acme", "prod")
			if err != nil {
				t.Fatal(err)
			}
			s, err := snaps.Get(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if x := s.Flat("v2.0.0", "linux_amd64", "acl", release.Everything); x != nil {
				return x.PackageVersion
			}
			return ""
		}
		if v := served(); v != "2.0" {
			t.Fatalf("r's 2.0 not served: %q", v)
		}
		if err := en.up.Remove(ctx, admin, "r-repo", 0); err != nil {
			t.Fatal(err)
		}
		if v := served(); v != "2.0" {
			t.Fatalf("after r's removal: %q", v)
		}
		// f's follow takes acl back; f had a current release, so nothing of r's is served
		syncUp(t, en, "f-repo")
		placePass(en)
		if v := served(); v != "1.0" {
			t.Fatalf("the cached snapshot after f took the name: %q, want f's 1.0", v)
		}
	})
}

// Spec 0053 phase 4d (post-PR review): only the new source's first current release ends a
// replacement; a not-current placement leaves the removed source's release served.
func TestNotCurrentKeepsReplacement(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		addUp(t, en, "r-repo", "prod", nil, store.UpstreamEntry{Name: "acl"})
		syncUp(t, en, "r-repo")
		if err := en.up.Remove(ctx, admin, "r-repo", 0); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		b := addUp(t, en, "b-repo", "", nil, store.UpstreamEntry{Name: "acl"})
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:b-repo", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		syncUp(t, en, "b-repo")
		placePass(en)
		if c := servedAcl(t, en); c == nil || c.PackageVersion != "1.0" {
			t.Fatalf("r's 1.0 not served: %+v", c)
		}
		if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: "upstream:b-repo", Version: "2.0", NotCurrent: true}); err != nil {
			t.Fatal(err)
		}
		if c := servedAcl(t, en); c == nil || c.PackageVersion != "1.0" {
			t.Fatalf("a not-current placement ended the replacement: %+v", c)
		}
		if rep, err := en.st.ChannelReplaced(ctx, en.chID(t, "prod")); err != nil || rep["acl"] == "" {
			t.Fatalf("the replacement after a not-current placement: %v %v", rep, err)
		}
		// b's current release ends it
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.1", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		syncUp(t, en, "b-repo")
		if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: "upstream:b-repo", Version: "2.1"}); err != nil {
			t.Fatal(err)
		}
		if c := servedAcl(t, en); c == nil || c.Source != store.UpstreamSource(b.ID) || c.PackageVersion != "2.1" {
			t.Fatalf("b's current 2.1 not served: %+v", c)
		}
	})
}
