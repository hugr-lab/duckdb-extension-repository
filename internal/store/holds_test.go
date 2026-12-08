package store_test

import (
	"errors"
	"strings"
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
		lazy := store.Upstream{TenantID: tn.ID, Name: "lazy", Kind: store.UpstreamRepo, Prefix: "https://lazy.example",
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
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
		u := store.Upstream{TenantID: tn.ID, Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example",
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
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

// Spec 0033 phase A2, spec 0053 phase 4a: revoking a key purges every entry it published that no
// release holds (a stolen key's builds go); one released stays, revoked, and another key's stays;
// removing the publisher purges every entry of it no release holds.
func TestPurgeHeld(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		addKey(t, s, ch, "sha256:"+strings.Repeat("a", 64), store.KeyActive)
		p := store.Publisher{TenantID: tn.ID, Name: "ci"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
		src := store.PublisherSource(p.ID)
		build := func(ver, hash, key string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.PublisherKeyID = src, key
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
			return b
		}
		k1, k2 := "k1000000-0000-0000-0000-000000000000", "k2000000-0000-0000-0000-000000000000"
		available, availableK2 := build("0.9", "a", k1), build("0.8", "e", k2)
		heldK1, heldK2, released := build("1.0", "b", k1), build("1.1", "c", k2), build("1.2", "d", k1)
		if heldK1.PublisherKeyID != k1 {
			t.Fatalf("the key: %+v", heldK1)
		}
		inTx(t, s, func(tx *store.Tx) error {
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: released.ID, Name: "geo", Source: src, PackageVersion: "1.2",
				Platform: "linux_amd64", Slot: released.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		purge := func(key string) ([]string, []store.KeptEntry) {
			var ids []string
			var kept []store.KeptEntry
			inTx(t, s, func(tx *store.Tx) error {
				bs, ks, err := tx.PurgeHeld(ctx, tn.ID, src, key)
				for _, b := range bs {
					ids = append(ids, b.ID)
				}
				kept = ks
				return err
			})
			return ids, kept
		}
		// the released one is kept, revoked, with the channels holding it; the available one goes too
		ids, kept := purge(k1)
		if len(ids) != 2 || ids[0] != available.ID || ids[1] != heldK1.ID || len(kept) != 1 || kept[0].ID != released.ID ||
			kept[0].Channels != 1 || !kept[0].RevokedAt.Equal(clock) {
			t.Fatalf("the revoked key's entries: %v %+v", ids, kept)
		}
		clock = clock.Add(time.Minute)
		if ids, kept := purge(""); len(ids) != 2 || ids[0] != availableK2.ID || ids[1] != heldK2.ID || len(kept) != 1 ||
			!kept[0].RevokedAt.Equal(clock.Add(-time.Minute)) {
			t.Fatalf("the publisher's entries: %v %+v", ids, kept)
		}
		read := func(id string) (b store.Build) {
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				b, err = tx.GetBuild(ctx, id)
				if err != nil {
					t.Errorf("%s: %v", id, err)
				}
				return nil
			})
			return b
		}
		inTx(t, s, func(tx *store.Tx) error {
			if _, err := tx.GetBuild(ctx, available.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the revoked key's available entry: %v", err)
			}
			return nil
		})
		if b := read(released.ID); !b.Revoked() {
			t.Fatalf("the kept entry: %+v", b)
		}
		if rv, err := s.RevokedVersions(ctx, tn.ID, "duckdb_extension"); err != nil || len(rv[[2]string{src, "geo"}]) != 1 {
			t.Fatalf("revoked versions: %v %v", rv, err)
		}
		// a release insert under the channel lock refuses the revoked entry
		inTx(t, s, func(tx *store.Tx) error {
			_, revoked, err := tx.BuildAvailability(ctx, released.ID)
			if err == nil && revoked.IsZero() {
				t.Error("the revoked marker not read")
			}
			return err
		})
	})
}

// Spec 0033 phase A2: an arrival from a removed source fails closed (a removed upstream or
// publisher brings nothing), and a publication signed with a key removed meanwhile is refused.
func TestSourceGone(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		p := store.Publisher{TenantID: tn.ID, Name: "ci"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
		src := store.PublisherSource(p.ID)
		gone := func(source string) {
			t.Helper()
			b := cppBuild(tn, "geo", "1.0", "a")
			b.Source = source
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) }); !errors.Is(err, store.ErrSourceGone) {
				t.Fatalf("a build of %s: %v", source, err)
			}
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.SourceLive(ctx, source) }); !errors.Is(err, store.ErrSourceGone) {
				t.Fatalf("%s live: %v", source, err)
			}
		}
		gone(store.PublisherSource("00000000-0000-0000-0000-000000000000"))
		gone(store.UpstreamSource("00000000-0000-0000-0000-000000000000"))
		live := func(keyID string) error {
			return s.InTx(ctx, store.PublisherAuthLock(tn.ID), func(tx *store.Tx) error { return tx.PublicationLive(ctx, src, keyID) })
		}
		if err := live(""); err != nil {
			t.Fatalf("a live publisher: %v", err)
		}
		if err := live("k1000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("a removed key: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.PublicationLive(ctx, store.SourceTenant, "x") }); err != nil {
			t.Fatalf("the tenant's own source: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.DeletePublisher(ctx, tn.ID, "ci") })
		if err := live(""); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("a removed publisher: %v", err)
		}
		gone(src)
	})
}

// Spec 0033 phase A2: a successor's copy of a removed upstream's released build keeps the original's
// arrival (a channel's delay counts from it) and revoked marker.
func TestSuccessorCopy(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		mirror := func(name string) store.Upstream {
			u := store.Upstream{TenantID: tn.ID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://r.example",
				Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
			return u
		}
		a := mirror("a")
		b := cppBuild(tn, "geo", "1.0", "a")
		b.Source = store.UpstreamSource(a.ID)
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.FindOrInsertBuild(ctx, &b); err != nil {
				return err
			}
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: b.Source, PackageVersion: "1.0",
				Platform: "linux_amd64", Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginUpstream}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		if err := store.ExecRaw(ctx, s, "UPDATE builds SET revoked_at = created_at WHERE id = ?", b.ID); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteUpstream(ctx, a, 0) })
		clock = clock.Add(10 * time.Minute)
		succ := mirror("b")
		inTx(t, s, func(tx *store.Tx) error {
			n, err := tx.TakeReleases(ctx, ch.ID, "geo", b.Source, store.UpstreamSource(succ.ID))
			if err == nil && n != 1 {
				t.Errorf("moved %d", n)
			}
			return err
		})
		bs, err := s.SourceBuilds(ctx, tn.ID, "duckdb_extension", store.UpstreamSource(succ.ID), "geo")
		if err != nil || len(bs) != 1 || !bs[0].CreatedAt.Equal(b.CreatedAt) || !bs[0].RevokedAt.Equal(b.CreatedAt) {
			t.Fatalf("the successor's copy: %+v %v (the original %+v)", bs, err, b)
		}
	})
}
