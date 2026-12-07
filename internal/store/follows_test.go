package store_test

import (
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0033: a follow is due when its source has a build made since its last look; a look begun
// before the follow was set again is not recorded; removing a source removes its follows.
func TestDueFollows(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fullTenant(t, s, "acme", "1")
		p := store.Publisher{TenantID: tn.ID, Name: "dist"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
		src := store.PublisherSource(p.ID)
		build := func(ver, hash string) {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source = src
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
		}
		due := func() int {
			fs, err := s.DueFollows(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			return len(fs)
		}
		build("1.0", "a")
		inTx(t, s, func(tx *store.Tx) error { _, _, err := tx.SetFollow(ctx, ch.ID, src, "", "os:1:t"); return err })
		if due() != 1 { // the fixture's follow names no source with builds
			t.Fatal("a new follow is due")
		}
		f := store.DueFollow{TenantID: tn.ID, ChannelID: ch.ID, Source: src}
		clock = clock.Add(time.Minute)
		look := clock
		if err := s.FollowLook(ctx, f, look, look, map[string]string{"x": "reserved"}); err != nil {
			t.Fatal(err)
		}
		if due() != 0 {
			t.Fatal("due after its look")
		}
		if skips, err := s.FollowSkips(ctx, ch.ID, src); err != nil || skips["x"] != "reserved" {
			t.Fatalf("skips: %v %v", skips, err)
		}
		clock = clock.Add(time.Minute)
		build("1.1", "b")
		if due() != 1 {
			t.Fatal("not due after a new build")
		}
		// a look begun before the follow was set (again) is not recorded
		if err := s.FollowLook(ctx, f, look.Add(-time.Hour), look.Add(time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		if due() != 1 {
			t.Fatal("an older look recorded")
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.DeletePublisher(ctx, tn.ID, "dist") })
		if mode, err := s.FollowMode(ctx, ch.ID, src); err != nil || mode != "" {
			t.Fatalf("a removed source's follow: %q %v", mode, err)
		}
	})
}

// Spec 0053 phase 4a: a follow has a mode, auto by default; changing it keeps when the follow was
// set (its place in the order) and makes the follow and its rules due again; the follows' order is
// the first set first; a follow's look reads when it last looked, and the names its source brought
// builds of since; a source's followers.
func TestFollowModes(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fullTenant(t, s, "acme", "1")
		var srcs []string
		for _, n := range []string{"b-dist", "a-dist"} {
			p := store.Publisher{TenantID: tn.ID, Name: n}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
			srcs = append(srcs, store.PublisherSource(p.ID))
		}
		set := func(src, mode string) (bool, string) {
			t.Helper()
			var created bool
			var before string
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				created, before, err = tx.SetFollow(ctx, ch.ID, src, mode, "os:1:t")
				return err
			})
			return created, before
		}
		if created, before := set(srcs[0], ""); !created || before != "" {
			t.Fatalf("a new follow: %v %q", created, before)
		}
		clock = clock.Add(time.Second)
		if created, _ := set(srcs[1], store.RuleManual); !created {
			t.Fatal("the second follow")
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			_, _, err := tx.SetFollow(ctx, ch.ID, srcs[0], store.RuleFollow, "os:1:t")
			return err
		}); err == nil {
			t.Fatal("a follow's mode is auto or manual")
		}
		if mode, err := s.FollowMode(ctx, ch.ID, srcs[0]); err != nil || mode != store.RuleAuto {
			t.Fatalf("the default mode: %q %v", mode, err)
		}
		// the order: the first set first, whatever the sources' names
		var order []store.Follow
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			order, err = tx.FollowsTx(ctx, ch.ID)
			return err
		})
		mine := func() []store.Follow { // the fixture follows a source of its own, set before
			var out []store.Follow
			for _, f := range order {
				if f.Source == srcs[0] || f.Source == srcs[1] {
					out = append(out, f)
				}
			}
			return out
		}
		if o := mine(); len(o) != 2 || o[0].Source != srcs[0] || o[1].Source != srcs[1] || o[1].Mode != store.RuleManual {
			t.Fatalf("the order: %+v", order)
		}
		// a look, and a rule of the follow's
		b := cppBuild(tn, "geo", "1.0", "a")
		b.Source = srcs[0]
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetChannelRule(ctx, ch.ID, "geo", srcs[0], store.RuleFollow, "system:placement")
			return err
		})
		f := store.DueFollow{TenantID: tn.ID, ChannelID: ch.ID, Source: srcs[0]}
		clock = clock.Add(time.Minute)
		if err := s.FollowLook(ctx, f, clock, clock, nil); err != nil {
			t.Fatal(err)
		}
		rules, err := s.DueRules(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			if r.Name == "geo" {
				if err := s.SetRuleChecked(ctx, r, clock, clock, "", time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
		}
		dueRule := func() bool {
			rs, err := s.DueRules(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				if r.Name == "geo" {
					return true
				}
			}
			return false
		}
		if dueRule() {
			t.Fatal("the follow's rule is due after its look")
		}
		fs, err := s.DueFollows(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range fs {
			if x.Source == srcs[0] && !x.CheckedAt.Equal(clock) {
				t.Fatalf("the follow's last look: %v", x.CheckedAt)
			}
		}
		// the same mode again changes nothing; another makes the follow and its rules due, keeping its place
		if created, before := set(srcs[0], store.RuleAuto); created || before != store.RuleAuto || dueRule() {
			t.Fatalf("the same mode: %v %q", created, before)
		}
		clock = clock.Add(time.Minute)
		if created, before := set(srcs[0], store.RuleManual); created || before != store.RuleAuto {
			t.Fatalf("a mode changed: %v %q", created, before)
		}
		if !dueRule() {
			t.Fatal("the follow's rule is not due after its mode changed")
		}
		lookedAt := clock.Add(-time.Minute)
		if fs, err := s.DueFollows(ctx, false); err != nil || len(fs) != 1 || fs[0].Source != srcs[0] || !fs[0].CheckedAt.Equal(lookedAt) {
			t.Fatalf("the follow is due again, its last look kept: %+v %v", fs, err)
		}
		// its look clears the due; one begun before it was made due does not
		f0 := store.DueFollow{TenantID: tn.ID, ChannelID: ch.ID, Source: srcs[0]}
		if err := s.FollowLook(ctx, f0, clock.Add(-time.Second), clock, nil); err != nil {
			t.Fatal(err)
		}
		if fs, err := s.DueFollows(ctx, false); err != nil || len(fs) != 1 {
			t.Fatalf("a look begun before the due cleared it: %+v %v", fs, err)
		}
		if err := s.FollowLook(ctx, f0, clock, clock, nil); err != nil {
			t.Fatal(err)
		}
		if fs, err := s.DueFollows(ctx, false); err != nil || len(fs) != 0 {
			t.Fatalf("due after its look: %+v %v", fs, err)
		}
		// a DuckDB version added to the channel makes its follows due
		clock = clock.Add(time.Minute)
		v := store.DuckDBVersion{Name: "v9.9.9", Kind: "release"}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.AddDuckDBVersion(ctx, &v); err != nil {
				return err
			}
			return tx.AddChannelVersion(ctx, ch.ID, v.ID)
		})
		fs, err = s.DueFollows(ctx, false)
		if err != nil || len(fs) != 3 {
			t.Fatalf("follows due after a DuckDB version was added: %+v %v", fs, err)
		}
		// and a C API maximum added to a DuckDB version it serves
		clock = clock.Add(time.Minute)
		for _, f := range fs {
			if err := s.FollowLook(ctx, f, clock, clock, nil); err != nil {
				t.Fatal(err)
			}
		}
		if fs, err := s.DueFollows(ctx, false); err != nil || len(fs) != 0 {
			t.Fatalf("due after their looks: %+v %v", fs, err)
		}
		clock = clock.Add(time.Minute)
		inTx(t, s, func(tx *store.Tx) error { return tx.BumpChannelsServing(ctx, v.ID) })
		if fs, err := s.DueFollows(ctx, false); err != nil || len(fs) != 3 {
			t.Fatalf("follows due after a C API maximum was added: %+v %v", fs, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			order, err = tx.FollowsTx(ctx, ch.ID)
			return err
		})
		if o := mine(); o[0].Source != srcs[0] || o[0].Mode != store.RuleManual {
			t.Fatalf("the order after a mode changed: %+v", order)
		}
		// the names a source brought builds of since a time
		clock = clock.Add(time.Minute)
		since := clock
		clock = clock.Add(time.Second)
		b2 := cppBuild(tn, "tiles", "1.0", "b")
		b2.Source = srcs[0]
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b2) })
		if names, err := s.SourceNamesSince(ctx, tn.ID, b.PackageType, srcs[0], since); err != nil || len(names) != 1 || !names["tiles"] {
			t.Fatalf("names since: %v %v", names, err)
		}
		var followers []store.Channel
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			followers, err = tx.Followers(ctx, srcs[1])
			return err
		})
		if len(followers) != 1 || followers[0].ID != ch.ID {
			t.Fatalf("followers: %+v", followers)
		}
	})
}
