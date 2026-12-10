package release_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (the coordinator's reviews of the fan-out): a pass looks at a follow or a rule
// again only for builds since its last look the channel serves and has no release of, so once an
// arrival is placed, or one arrives for a DuckDB version the channel does not serve, a pass looks at
// nothing; and an arrival kicks the pass, which places it in the channels that take it at once, not
// at its next interval, looking at the arriving source's follows and rules only.
func TestPassLooksAndKick(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := upstreamOf(t, en, "up")
		src := store.UpstreamSource(u.ID)
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:up", ""); err != nil {
			t.Fatal(err)
		}
		ch, err := en.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		landUpstream(t, en, u, "json", "1.0", "v2.0.0")
		due := func() (follows, rules bool) {
			t.Helper()
			fs, err := en.st.DueFollows(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			rs, err := en.st.DueRules(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(fs, func(f store.DueFollow) bool { return f.ChannelID == ch.ID && f.Source == src }),
				slices.ContainsFunc(rs, func(r store.DueRule) bool { return r.ChannelID == ch.ID && r.Source == src })
		}
		if f, _ := due(); !f {
			t.Fatal("the follow is not due for a new build")
		}
		p := &release.Placer{Service: en.rel, Holder: "test", Interval: time.Hour, Log: slog.New(slog.DiscardHandler)}
		p.Once(ctx, false)
		if rs, err := en.st.ListReleases(ctx, ch.ID, "json"); err != nil || len(rs) != 1 {
			t.Fatalf("placed: %+v %v", rs, err)
		}
		if f, r := due(); f || r {
			t.Fatalf("due once placed (within the look's skew): follow %v, rule %v", f, r)
		}
		landUpstream(t, en, u, "json", "1.0", "v9.9.9") // a DuckDB version prod does not serve
		if f, r := due(); f || r {
			t.Fatalf("due for a build prod cannot serve: follow %v, rule %v", f, r)
		}
		other := upstreamOf(t, en, "other")
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:other", ""); err != nil {
			t.Fatal(err)
		}
		// a kicked pass: the arrival placed at once where it is placed at once (nowhere here: prod is
		// signed), then in prod by the pass, long before its hour. Each pass of Run is awaited (its
		// hook), never a sleep: the timed first pass ends before geo lands, so only a kicked pass could
		// place it.
		passes := make(chan []string, 4)
		release.SetAfterPass(p, func(kicked []string) { passes <- kicked })
		next := func(what string) []string {
			t.Helper()
			select {
			case k := <-passes:
				return k
			case <-time.After(time.Minute):
				t.Fatalf("no %s", what)
				return nil
			}
		}
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stopped := make(chan struct{})
		go func() { defer close(stopped); p.Run(pctx) }()
		defer func() { cancel(); <-stopped }()
		en.rel.SetKick(p.Kick)
		defer en.rel.SetKick(nil)
		if k := next("first pass"); k != nil {
			t.Fatalf("the first pass was a kicked one: %v", k)
		}
		landUpstream(t, en, other, "geo", "1.0", "v2.0.0") // due, never kicked: the kicked pass leaves it
		landUpstream(t, en, u, "json", "1.1", "v2.0.0")
		if err := en.rel.PlaceArrivals(ctx, src, []string{"json"}, ""); err != nil {
			t.Fatal(err)
		}
		if k := next("kicked pass"); !slices.Equal(k, []string{src}) {
			t.Fatalf("the kicked pass's sources: %v", k)
		}
		rs, err := en.st.ListReleases(ctx, ch.ID, "json")
		if err != nil || !slices.ContainsFunc(rs, func(r store.Candidate) bool { return r.PackageVersion == "1.1" }) {
			t.Fatalf("the kicked pass did not place 1.1: %+v %v", rs, err)
		}
		if rs, err := en.st.ListReleases(ctx, ch.ID, "geo"); err != nil || len(rs) != 0 {
			t.Fatalf("the kicked pass looked at another source: %+v %v", rs, err)
		}
	})
}
