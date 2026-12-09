package store_test

import (
	"errors"
	"fmt"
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, lazy.TenantID, &b) })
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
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
// spec 0053 phase 5a-3: of the tenant's own source, an administrator's entry (no key) stays.
func TestPurgeHeld(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		addKey(t, s, ch, "sha256:"+strings.Repeat("a", 64), store.KeyActive)
		src := store.TenantSource(tn.ID)
		build := func(ver, hash, key string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.PublisherKeyID = src, key
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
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
		purge := func(key string) ([]string, []store.KeptEntry) {
			var ids []string
			var kept []store.KeptEntry
			inTx(t, s, func(tx *store.Tx) error {
				bs, ks, err := tx.PurgeHeld(ctx, tn.ID, key)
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
		if ids, kept := purge(k2); len(ids) != 2 || ids[0] != availableK2.ID || ids[1] != heldK2.ID || len(kept) != 0 {
			t.Fatalf("the other key's entries: %v %+v", ids, kept)
		}
		// an administrator's entry (no key) is never a key's to purge
		admin := build("2.0", "f", "")
		if ids, kept := purge(k1); len(ids) != 0 || len(kept) != 1 || kept[0].ID != released.ID || read(admin.ID).ID != admin.ID {
			t.Fatalf("again: %v %+v", ids, kept)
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
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) }); !errors.Is(err, store.ErrSourceGone) {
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
