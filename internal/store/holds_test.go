package store_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0033 phase A2, spec 0053 (the one delay; phase 4d: a source's hold goes): a channel's hold
// is whole seconds up to MaxHold; an automatic placement waits until a build's arrival plus it; a
// channel with a hold asks no lazy mirror.
func TestChannelHold(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		lazy := store.Upstream{Name: "lazy", Kind: store.UpstreamRepo, Prefix: "https://lazy.example",
			Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchLazy,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "lazyx"}}}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &lazy) })
		for _, d := range []time.Duration{-time.Second, store.MaxHold + time.Second, 1500 * time.Millisecond} {
			if err := store.ValidHold(d); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("hold %s: %v", d, err)
			}
		}
		b := cppBuild(tn, "lazyx", "1.0", "a")
		b.Source = store.UpstreamSource(lazy.ID)
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, "", &b) })
		inTx(t, s, func(tx *store.Tx) error {
			before, err := tx.SetChannelHold(ctx, ch.ID, 5*time.Hour)
			if err == nil && before != 0 {
				t.Errorf("the channel's hold before: %s", before)
			}
			return err
		})
		c, err := s.GetChannel(ctx, "acme", "prod")
		if err != nil || c.Hold != 5*time.Hour {
			t.Fatalf("the channel's hold: %+v %v", c, err)
		}
		if at := b.DelayedIn(c.Hold); !at.Equal(b.CreatedAt.Add(5 * time.Hour)) {
			t.Fatalf("an automatic placement's wait: %s", at)
		}
		// a channel with a hold asks no lazy mirror (spec 0053 phase 4b: one it follows)
		inTx(t, s, func(tx *store.Tx) error {
			_, _, err := tx.SetFollow(ctx, ch.ID, store.UpstreamSource(lazy.ID), store.RuleAuto, "os:1:t")
			return err
		})
		if pt, _, err := s.ChannelPullThrough(ctx, ch.ID); err != nil || len(pt) != 0 {
			t.Fatalf("pull-through with a channel hold: %+v %v", pt, err)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.SetChannelHold(ctx, ch.ID, 0); return err })
		if pt, _, err := s.ChannelPullThrough(ctx, ch.ID); err != nil || len(pt) != 1 {
			t.Fatalf("pull-through without a channel hold: %+v %v", pt, err)
		}
	})
}

// Spec 0033 phase A2: the placement pass looks at a rule again when the channel's delay it waits for
// ends; a look begun before a recheck does not record itself over it, and a look that failed leaves
// the rule due.
func TestDueRulesHolds(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		serveVersion(t, s, ch.ID, "v2.0.0") // the builds' (spec 0053 phase 5b-6: a due look's servable builds)
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example",
			Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "geo"}}}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		src := store.UpstreamSource(u.ID)
		due := func() []store.DueRule {
			rs, err := s.DueRules(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			return rs
		}
		b := cppBuild(tn, "geo", "1.0", "a")
		b.Source = src
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		inTx(t, s, func(tx *store.Tx) error { return tx.SetLanded(ctx, b.ID) })
		if rs := due(); len(rs) != 0 {
			t.Fatalf("no rule, an entry landed: %+v", rs)
		}
		// a rule placing automatically: the pass's
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetChannelRule(ctx, ch.ID, "geo", src, store.RuleAuto, "os:1:t")
			return err
		})
		rs := due()
		if len(rs) != 1 || rs[0].ChannelID != ch.ID || rs[0].Mode != store.RuleAuto {
			t.Fatalf("an auto rule with a new build: %+v", rs)
		}
		// looked at, waiting for a hold an hour away: not due until then
		clock = clock.Add(time.Minute)
		if err := s.SetRuleChecked(ctx, rs[0], clock, clock, "", clock.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 0 {
			t.Fatalf("due before the hold ends: %+v", rs)
		}
		clock = clock.Add(time.Hour)
		if rs := due(); len(rs) != 1 {
			t.Fatalf("not due when the hold ends: %+v", rs)
		}
		if err := s.SetRuleChecked(ctx, rs[0], clock, clock, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 0 {
			t.Fatalf("due after the look that waits for nothing: %+v", rs)
		}
		// a look begun before the channel's rules were made to be looked at again records nothing
		start := clock
		clock = clock.Add(time.Second)
		inTx(t, s, func(tx *store.Tx) error { return tx.RecheckRules(ctx, ch.ID) })
		if err := s.SetRuleChecked(ctx, rs[0], start, start, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 1 {
			t.Fatalf("a recheck after a look began, overwritten by it: %+v", rs)
		}
		// a look that failed records its outcome and leaves the rule due
		if err := s.SetRuleOutcome(ctx, rs[0], clock, "boom"); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 1 {
			t.Fatalf("a failed look: %+v", rs)
		}
		if cs, err := s.ChannelSources(ctx, ch.ID); err != nil || cs["geo"].Outcome != "boom" {
			t.Fatalf("a failed look's outcome: %+v %v", cs["geo"], err)
		}
		// a look begun in the recheck's microsecond does not record itself; one begun after it does
		if err := s.SetRuleChecked(ctx, rs[0], clock, clock, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 1 {
			t.Fatalf("a look begun at the recheck: %+v", rs)
		}
		clock = clock.Add(time.Microsecond)
		if err := s.SetRuleChecked(ctx, rs[0], clock, clock, "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if rs := due(); len(rs) != 0 {
			t.Fatalf("due after a look begun after the recheck: %+v", rs)
		}
	})
}

// Spec 0053 phase 5b-1: the versions a publisher key's removal with take_back_since takes back: those
// of the source with a build the key published at or after the time, once each, by type, name and
// version; another key's, an administrator's (no key) and older ones are not.
func TestKeyVersions(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, _ := fixture(t, s)
		src := store.TenantSource(tn.ID)
		k1, k2 := "k1000000-0000-0000-0000-000000000000", "k2000000-0000-0000-0000-000000000000"
		since := clock
		build := func(ver, hash, platform, key string, at time.Time) {
			clock = at // its arrival
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Platform, b.PublisherKeyID = src, platform, key
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		}
		build("0.9", "a", "linux_amd64", k1, since.Add(-time.Second)) // before the time
		build("1.0", "b", "linux_amd64", k1, since)                   // at the time
		build("1.0", "c", "osx_arm64", k1, since.Add(time.Minute))    // the same version again
		build("1.1", "d", "linux_amd64", k2, since.Add(time.Minute))  // another key's
		build("1.2", "e", "linux_amd64", "", since.Add(time.Minute))  // an administrator's
		build("1.3", "f", "linux_amd64", k1, since.Add(time.Minute))
		var got []store.SourceVersion
		inTx(t, s, func(tx *store.Tx) (err error) {
			got, err = tx.KeyVersions(ctx, src, k1, since)
			return err
		})
		want := []store.SourceVersion{{PackageType: "duckdb_extension", Name: "geo", Version: "1.0"},
			{PackageType: "duckdb_extension", Name: "geo", Version: "1.3"}}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("the key's versions: %+v", got)
		}
		inTx(t, s, func(tx *store.Tx) (err error) {
			got, err = tx.KeyVersions(ctx, store.UpstreamSource(store.NewID()), k1, since)
			return err
		})
		if len(got) != 0 {
			t.Fatalf("another source's: %+v", got)
		}
	})
}

// Spec 0033 phase A2: an arrival from a removed source fails closed (a removed upstream brings
// nothing), and a publication signed with a key removed meanwhile is refused (spec 0053 phase 5a-3:
// on the key's id; the tenant's own source is always there).
func TestSourceGone(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		k := testKey(tn.ID, 1)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &k) })
		gone := func(source string) {
			t.Helper()
			b := cppBuild(tn, "geo", "1.0", "a")
			b.Source = source
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) }); !errors.Is(err, store.ErrSourceGone) {
				t.Fatalf("a build of %s: %v", source, err)
			}
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.SourceLive(ctx, source); return err }); !errors.Is(err, store.ErrSourceGone) {
				t.Fatalf("%s live: %v", source, err)
			}
		}
		gone(store.UpstreamSource("00000000-0000-0000-0000-000000000000"))
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			owner, err := tx.SourceLive(ctx, store.TenantSource(tn.ID))
			if err == nil && owner != tn.ID {
				err = fmt.Errorf("attributed to %q", owner)
			}
			return err
		}); err != nil {
			t.Fatalf("the tenant's own source: %v", err)
		}
		live := func(keyID string) error {
			return s.InTx(ctx, store.PublisherAuthLock(tn.ID), func(tx *store.Tx) error { return tx.PublicationLive(ctx, keyID) })
		}
		if err := live(""); err != nil {
			t.Fatalf("no key: %v", err)
		}
		if err := live(k.ID); err != nil {
			t.Fatalf("a live key: %v", err)
		}
		if err := live("k1000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("an unknown key: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.DeletePublisherKey(ctx, tn.ID, k.ID); return err })
		if err := live(k.ID); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("a removed key: %v", err)
		}
	})
}
