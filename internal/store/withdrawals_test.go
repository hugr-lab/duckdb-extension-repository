package store_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0033 phase B: withdrawing a version marks its entries withdrawn and bumps every channel
// holding a release of them; serving leaves those releases out, listings show them withdrawn; the
// body never arrives again in the source, the entry is never purged nor collected, its key records
// count for nothing, a publisher's purge leaves it, and the catalogue's backlog does not count it.
func TestWithdraw(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		other := store.Channel{TenantID: tn.ID, Name: "dev", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &other) })
		p := store.Publisher{TenantID: tn.ID, Name: "enterest-ci"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
		src := store.PublisherSource(p.ID)
		build := func(ver, hash, platform string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Platform, b.Origin = src, platform, store.OriginPublication
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
			return b
		}
		amd, arm, keep := build("1.0", "a", "linux_amd64"), build("1.0", "b", "linux_arm64"), build("1.1", "c", "linux_amd64")
		release := func(c store.Channel, b store.Build) {
			inTx(t, s, func(tx *store.Tx) error {
				r := store.Release{TenantID: tn.ID, ChannelID: c.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: b.PackageVersion,
					Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
				return tx.InsertRelease(ctx, &r, "os:1:t")
			})
		}
		release(ch, amd)
		release(ch, keep)
		version := func(c store.Channel) int64 {
			got, err := s.GetChannel(ctx, "acme", c.Name)
			if err != nil {
				t.Fatal(err)
			}
			return got.ReleaseVersion
		}
		prodBefore, devBefore := version(ch), version(other)
		withdraw := func(ver, reason string) (w store.Withdrawn, already bool, err error) {
			err = s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				w, already, err = tx.Withdraw(ctx, tn.ID, "duckdb_extension", src, "geo", ver, reason, "os:1:t")
				return err
			})
			return w, already, err
		}
		for _, reason := range []string{"", strings.Repeat("x", store.MaxWithdrawReason+1), "a\x00b"} {
			if _, _, err := withdraw("1.0", reason); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("reason %q: %v", reason, err)
			}
		}
		for _, ver := range []string{"", "a b", "1.0\x00", "../1", strings.Repeat("1", 65)} {
			if _, _, err := withdraw(ver, "CVE"); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("version %q: %v", ver, err)
			}
		}
		// a version the source does not have (yet): withdrawn all the same, and none of it arrives
		if w, already, err := withdraw("9.9", "CVE"); err != nil || already || len(w.Builds) != 0 {
			t.Fatalf("a version the source does not have: %+v %v %v", w, already, err)
		}
		if _, already, err := withdraw("9.9", "again"); err != nil || !already {
			t.Fatalf("again: %v %v", already, err)
		}
		late := cppBuild(tn, "geo", "9.9", "f")
		late.Source, late.Origin = src, store.OriginPublication
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &late) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a build of a version withdrawn before it arrived: %v", err)
		}
		w, already, err := withdraw("1.0", "CVE-2026-0001")
		if err != nil || already || len(w.Builds) != 2 || len(w.Channels) != 1 || w.Channels[0] != ch.ID ||
			!w.Builds[0].WithdrawnAt.Equal(clock) || w.Builds[0].WithdrawnReason != "CVE-2026-0001" {
			t.Fatalf("withdrawn: %+v %v %v", w, already, err)
		}
		if version(ch) <= prodBefore || version(other) != devBefore {
			t.Fatalf("bumped: prod %d→%d, dev %d→%d", prodBefore, version(ch), devBefore, version(other))
		}
		if _, already, err := withdraw("1.0", "again"); err != nil || !already {
			t.Fatalf("again: %v %v", already, err)
		}
		// serving leaves the release out; listings show it withdrawn
		rs, err := s.ChannelReleases(ctx, ch.ID)
		if err != nil || len(rs) != 1 || rs[0].BuildID != keep.ID {
			t.Fatalf("served: %+v %v", rs, err)
		}
		all, err := s.ListReleases(ctx, ch.ID, "geo")
		if err != nil || len(all) != 2 {
			t.Fatalf("listed: %+v %v", all, err)
		}
		for _, r := range all {
			if r.Withdrawn != (r.BuildID == amd.ID) {
				t.Errorf("listed %s %s withdrawn %v", r.PackageVersion, r.Platform, r.Withdrawn)
			}
		}
		if wv, err := s.WithdrawnVersions(ctx, tn.ID, "duckdb_extension"); err != nil || len(wv[[2]string{src, "geo"}]) != 1 {
			t.Fatalf("withdrawn versions: %v %v", wv, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			if w, err := tx.BuildWithdrawn(ctx, amd.ID); err != nil || !w {
				t.Errorf("the locked read: %v %v", w, err)
			}
			if w, err := tx.BuildWithdrawn(ctx, keep.ID); err != nil || w {
				t.Errorf("the locked read of another: %v %v", w, err)
			}
			return nil
		})
		// the body never arrives again, the entry is never purged
		again := cppBuild(tn, "geo", "1.0", "b")
		again.Source, again.Platform, again.Origin = src, "linux_arm64", store.OriginPublication
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &again) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("the body again: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.DeleteEntry(ctx, tn.ID, arm.ID); return err }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("purged: %v", err)
		}
		// no build of the version arrives again: another body, another platform
		for _, platform := range []string{"linux_arm64", "osx_arm64"} {
			other := cppBuild(tn, "geo", "1.0", "d")
			other.Source, other.Platform = src, platform
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &other) }); !errors.Is(err, store.ErrWithdrawn) {
				t.Fatalf("another build of the version (%s): %v", platform, err)
			}
		}
		// never collected; counted in the source's caps, released or not
		if dead, err := s.DeadBuilds(ctx, "default", clock.Add(time.Hour), "", 100); err != nil || len(dead) != 0 {
			t.Fatalf("dead builds: %v %v", dead, err)
		}
		// the withdrawn bodies count, released (a) or not (b); a released one not withdrawn (c) does not
		for i, h := range []string{"a", "b", "c"} {
			bl := blobRec(h, strconv.Itoa(i+1), 3<<20)
			if err := putBlob(t, s, &bl); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := s.SourceUsage(ctx, tn.ID, src); err != nil || n != 2*(3<<20) {
			t.Fatalf("the source's usage: %d %v", n, err)
		}
		// a publisher's purge (spec 0053: every entry no release holds) leaves a withdrawn one, and keeps
		// a released one
		held := build("1.2", "e", "linux_amd64")
		if _, _, err := withdraw("1.2", "bad"); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			bs, kept, err := tx.PurgeHeld(ctx, tn.ID, src, "")
			if err == nil && len(bs) != 0 {
				t.Errorf("purged %+v", bs)
			}
			for _, k := range kept {
				if k.ID == held.ID || k.Withdrawn() {
					t.Errorf("kept a withdrawn entry: %+v", k)
				}
			}
			return err
		})
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.GetBuild(ctx, held.ID)
			return err
		})
	})
}

// Spec 0033 phase B: a placement reads its entry with a row lock the withdrawal's update waits for.
// A placement that read the entry first commits its release, and the withdrawal then bumps that
// channel too; a withdrawal that updated first makes the placement read it withdrawn.
func TestWithdrawRace(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		p := store.Publisher{TenantID: tn.ID, Name: "enterest-ci"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &p) })
		src := store.PublisherSource(p.ID)
		build := func(ver, hash string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Origin = src, store.OriginPublication
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
			return b
		}
		withdraw := func(ver string) <-chan store.Withdrawn {
			done := make(chan store.Withdrawn, 1)
			go func() {
				var w store.Withdrawn
				err := s.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					w, _, err = tx.Withdraw(ctx, tn.ID, "duckdb_extension", src, "geo", ver, "CVE", "os:1:t")
					return err
				})
				if err != nil {
					t.Error(err)
				}
				done <- w
			}()
			return done
		}
		// the placement first: its release is committed before the withdrawal reads the channels
		first := build("1.0", "a")
		var done <-chan store.Withdrawn
		inTx(t, s, func(tx *store.Tx) error {
			if w, err := tx.BuildWithdrawn(ctx, first.ID); err != nil || w {
				return errors.Join(err, errors.New("withdrawn before the withdrawal"))
			}
			done = withdraw("1.0")
			time.Sleep(300 * time.Millisecond) // the withdrawal reaches its update meanwhile
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: first.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: "linux_amd64", Slot: first.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		if w := <-done; len(w.Channels) != 1 || w.Channels[0] != ch.ID {
			t.Fatalf("the withdrawal after the placement: %+v", w)
		}
		// the withdrawal first: the placement's locked read waits for it, and sees the entry withdrawn
		second := build("2.0", "b")
		seen := make(chan bool, 1)
		inTx(t, s, func(tx *store.Tx) error {
			w, _, err := tx.Withdraw(ctx, tn.ID, "duckdb_extension", src, "geo", "2.0", "CVE", "os:1:t")
			if err != nil || len(w.Builds) != 1 {
				return errors.Join(err, errors.New("not withdrawn"))
			}
			go func() {
				var w bool
				if err := s.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					w, err = tx.BuildWithdrawn(ctx, second.ID)
					return err
				}); err != nil {
					t.Error(err)
				}
				seen <- w
			}()
			time.Sleep(300 * time.Millisecond) // the placement reaches its read meanwhile
			return nil
		})
		if !<-seen {
			t.Fatal("a placement racing a withdrawal read the entry available")
		}
	})
}
