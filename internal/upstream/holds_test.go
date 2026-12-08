package upstream_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033 phase A2, spec 0053 phase 4a (the one delay): an eager mirror's hold delays nothing (its
// home channel's follow places automatically, waiting for the channel's delay only); the home
// channel's delay keeps a new version in the catalogue (spec 0053 phase 4b: the cell landed) until it
// ends, when the placement pass places it there, the first arrival of a name included (its rule the
// follow's, written at once); a lazy mirror takes no hold.
func TestUpstreamHold(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		// a store clock half a day back: moved forward by hours, a blob commit's claim (until a
		// deadline on the real clock) stays live
		clock := time.Now().UTC().Add(-12 * time.Hour).Truncate(time.Second)
		en.st.Now = func() time.Time { return clock }
		pass := func() {
			(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
		}
		versions := func(name string) string {
			var vs []string
			for _, r := range en.releases(t, name) {
				vs = append(vs, r.PackageVersion)
			}
			return strings.Join(vs, " ")
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"})); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		u, err := en.up.SetHold(ctx, admin, "acme", "acme-repo", time.Hour, 0)
		if err != nil || u.Hold != time.Hour {
			t.Fatalf("the hold: %+v %v", u, err)
		}
		// the mirror's hold delays nothing: a new version is released at once
		clock = clock.Add(time.Minute)
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.5", "v2.0.0"), 5, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("a run with the mirror's hold: %+v", r)
		}
		if got := versions("acl"); got != "1.5 1.0" {
			t.Fatalf("released with the mirror's hold: %q", got)
		}
		if _, err := en.up.SetHold(ctx, admin, "acme", "acme-repo", 0, 0); err != nil {
			t.Fatal(err)
		}
		// the home channel's delay: a new version is held, in the catalogue, not in prod
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("a run into a channel with a delay: %+v", r)
		}
		pass()
		if got := versions("acl"); got != "1.5 1.0" {
			t.Fatalf("placed within the channel's delay: %q", got)
		}
		// a new name's first arrival is held too, and writes its rule
		if _, err := en.up.PutEntry(ctx, admin, "acme", "acme-repo", store.UpstreamEntry{Name: "geo"}); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("0.1", "v2.0.0"), 3, "geo_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("a first arrival within the channel's delay: %+v", r)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "geo"); err != nil || v.Source != "upstream:acme-repo" {
			t.Fatalf("the held first arrival's rule: %+v %v", v, err)
		}
		clock = clock.Add(61 * time.Minute)
		pass()
		if got := versions("acl") + "/" + versions("geo"); got != "2.0 1.5 1.0/0.1" {
			t.Fatalf("after the channel's delay: %q", got)
		}
		rs := en.releases(t, "acl")
		if rs[0].Origin != store.OriginUpstream || !strings.Contains(rs[0].Provenance, `"placed":"auto"`) {
			t.Fatalf("a held mirror build placed: %+v", rs[0])
		}
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", 0); err != nil {
			t.Fatal(err)
		}
		// a hold is an eager mirror's: a lazy one takes none, and a mirror with one is not made lazy
		if _, err := en.up.SetHold(ctx, admin, "acme", "acme-repo", time.Hour, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.SetFetchMode(ctx, admin, "acme", "acme-repo", store.FetchLazy, 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a mirror with a hold made lazy: %v", err)
		}
		if _, err := en.up.SetHold(ctx, admin, "acme", "acme-repo", 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.SetFetchMode(ctx, admin, "acme", "acme-repo", store.FetchLazy, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.SetHold(ctx, admin, "acme", "acme-repo", time.Hour, 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a lazy mirror's hold: %v", err)
		}
	})
}

// Spec 0033 phase A2, spec 0053 phase 4a (the one delay): a mirror's version waiting for its home
// channel's delay reaches the home channel when the delay ends whatever took it first, and whatever
// its cell holds by then: another channel's auto rule (its own delay shorter than the home channel's),
// a channel administrator's placement elsewhere, and an upstream that moves on faster than the delay
// (each version placed after its own delay, older first; the trim keeps it meanwhile).
func TestUpstreamHoldHome(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := time.Now().UTC().Add(-12 * time.Hour).Truncate(time.Second)
		en.st.Now = func() time.Time { return clock }
		pass := func(sweep bool) {
			(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, sweep)
		}
		versions := func(ch string) string {
			var vs []string
			for _, r := range en.releasesIn(t, ch, "acl") {
				vs = append(vs, r.PackageVersion)
			}
			return strings.Join(vs, " ")
		}
		put := func(v string, n int) {
			en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp(v, "v2.0.0"), n, "acl_duckdb_cpp_init"))
			if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("%s landed: %+v", v, r)
			}
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"})); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		// another channel's auto rule takes 2.0 first: prod's own delay is longer
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "other", time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "other", "acl", "upstream:acme-repo", "auto"); err != nil {
			t.Fatal(err)
		}
		put("2.0", 2)
		clock = clock.Add(61 * time.Minute)
		pass(false)
		if got := versions("other") + "/" + versions("prod"); got != "2.0/1.0" {
			t.Fatalf("after the other channel's delay: %q", got)
		}
		clock = clock.Add(time.Hour)
		pass(false)
		if got := versions("prod"); got != "2.0 1.0" {
			t.Fatalf("prod after its own delay, another channel first: %q", got)
		}
		// a channel administrator places 3.0 elsewhere: prod still takes it after its delay
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "other", "acl", "upstream:acme-repo", "manual"); err != nil {
			t.Fatal(err)
		}
		put("3.0", 3)
		if _, _, err := en.rel.Place(ctx, admin, "acme", "other", "acl", release.PlaceOptions{Source: "upstream:acme-repo", Version: "3.0", Early: true}); err != nil {
			t.Fatal(err)
		}
		pass(false)
		if got := versions("prod"); got != "2.0 1.0" {
			t.Fatalf("prod while held: %q", got)
		}
		clock = clock.Add(61 * time.Minute)
		pass(false)
		if got := versions("prod"); got != "3.0 2.0 1.0" {
			t.Fatalf("prod after its delay, placed elsewhere first: %q", got)
		}
		// the upstream moves on to 5.0 while 4.0 is held: the sweep keeps 4.0, placed when its delay
		// ends, then 5.0
		put("4.0", 4)
		clock = clock.Add(30 * time.Minute)
		put("5.0", 5)
		clock = clock.Add(31 * time.Minute)
		pass(true)
		if got := versions("prod"); got != "4.0 3.0 2.0 1.0" {
			t.Fatalf("prod after 4.0's delay, its cell moved on: %q", got)
		}
		clock = clock.Add(30 * time.Minute)
		pass(true)
		if got := versions("prod"); got != "5.0 4.0 3.0 2.0 1.0" {
			t.Fatalf("prod after 5.0's delay: %q", got)
		}
	})
}

// Spec 0053 phase 4b: what an upstream brought is the catalogue's: a version waiting for its home
// channel's delay is placed by the follow when the delay ends, whatever the upstream became meanwhile
// (paused, its allowlist narrowed, made lazy): the allowlist says what enters the catalogue, the
// channel's rules what leaves it; the trim keeps a version whose cell moved on while it waits.
func TestUpstreamHoldCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := time.Now().UTC().Add(-12 * time.Hour).Truncate(time.Second)
		en.st.Now = func() time.Time { return clock }
		pass := func(sweep bool) {
			(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, sweep)
		}
		versions := func() string {
			var vs []string
			for _, r := range en.releases(t, "acl") {
				vs = append(vs, r.PackageVersion)
			}
			return strings.Join(vs, " ")
		}
		put := func(v string, n int) {
			en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp(v, "v2.0.0"), n, "acl_duckdb_cpp_init"))
			if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("%s landed: %+v", v, r)
			}
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"}))
		if err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		if _, err := en.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		// 2.0 waits; the upstream moves on to 3.0 and is paused: the sweep keeps 2.0 within the delay
		put("2.0", 2)
		clock = clock.Add(30 * time.Minute)
		put("3.0", 3)
		if _, err := en.up.Set(ctx, admin, "acme", "acme-repo", "", store.UpstreamPaused, 0); err != nil {
			t.Fatal(err)
		}
		pass(true)
		bs, err := en.st.SourceBuilds(ctx, u.TenantID, "duckdb_extension", store.UpstreamSource(u.ID), "acl")
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if b.PackageVersion == "2.0" && !b.Landed {
				t.Fatalf("a version waiting for the delay trimmed: %+v", b)
			}
		}
		if got := versions(); got != "1.0" {
			t.Fatalf("placed within the delay: %q", got)
		}
		// the delay ends, the upstream still paused: placed
		clock = clock.Add(31 * time.Minute)
		pass(false)
		if got := versions(); got != "2.0 1.0" {
			t.Fatalf("after 2.0's delay, the upstream paused: %q", got)
		}
		// 3.0's delay ends with the allowlist narrowed away from it and the mirror made lazy: placed
		if _, err := en.up.Set(ctx, admin, "acme", "acme-repo", "", store.UpstreamActive, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.PutEntry(ctx, admin, "acme", "acme-repo", store.UpstreamEntry{Name: "acl", Versions: []string{"9.0"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.SetFetchMode(ctx, admin, "acme", "acme-repo", store.FetchLazy, 0); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(30 * time.Minute)
		pass(true)
		if got := versions(); got != "3.0 2.0 1.0" {
			t.Fatalf("after 3.0's delay: %q", got)
		}
	})
}

// Spec 0053 phase 4a: a mirror's run into a channel that follows it in manual mode treats the
// follow's rule as manual: a new version lands in the catalogue (cell landed) and is not released;
// with the follow made auto, the run releases the next one.
func TestUpstreamManualFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		versions := func() string {
			var vs []string
			for _, r := range en.releases(t, "acl") {
				vs = append(vs, r.PackageVersion)
			}
			return strings.Join(vs, " ")
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"})); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:acme-repo", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Mode != store.RuleFollow {
			t.Fatalf("the arrival's rule, the follow's: %+v %v", v, err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("a run under a manual follow's rule: %+v", r)
		}
		if got := versions(); got != "1.0" {
			t.Fatalf("released under a manual follow's rule: %q", got)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:acme-repo", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("3.0", "v2.0.0"), 3, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("a run under an auto follow's rule: %+v", r)
		}
		if got := versions(); !strings.HasPrefix(got, "3.0") {
			t.Fatalf("not released under an auto follow's rule: %q", got)
		}
	})
}
