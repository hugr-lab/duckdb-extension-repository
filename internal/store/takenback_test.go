package store_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-1: taking back a version writes a row for each of its builds and the version's
// row, marks the builds and bumps every channel holding a release of them; serving leaves those
// releases out, listings show them taken back with the row's reason; no build of the version
// arrives again (any platform, any body) and a taken-back body never does; taking back again with the
// same reason by the same actor changes nothing, by another actor the rows take it and its time (not
// told again), with a new reason the rows take it and its time (told again, fanned_at cleared, due
// from then on; LastTold the last telling; a telling of the old reason marks nothing) and the
// holding channels are bumped; a tenant's route (held) takes back only a
// version the source has a build of, a tombstone included; a tenant source's taken-back build is
// never collected, but is purged (a tombstone, its rows surviving), and the source's backlog counts
// the stored bodies no release holds only.
func TestTakeBack(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		other := store.Channel{TenantID: tn.ID, Name: "dev", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &other) })
		src := store.TenantSource(tn.ID)
		build := func(ver, hash, platform string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Platform, b.Origin = src, platform, store.OriginPublication
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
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
		takeBackBy := func(ver, reason, actor string, held bool) (res store.TakeBackResult, err error) {
			err = s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", ver, reason, actor, held)
				return err
			})
			return res, err
		}
		takeBack := func(ver, reason string) (store.TakeBackResult, error) {
			return takeBackBy(ver, reason, "principal:acme/dev", false)
		}
		for _, reason := range []string{"", strings.Repeat("x", store.MaxTakeBackReason+1), "a\x00b"} {
			if _, err := takeBack("1.0", reason); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("reason %q: %v", reason, err)
			}
		}
		for _, ver := range []string{"", "a b", "1.0\x00", "../1", strings.Repeat("1", 65)} {
			if _, err := takeBack(ver, "CVE"); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("version %q: %v", ver, err)
			}
		}
		// a tenant's route takes back a version only when the source has a build of it
		if _, err := takeBackBy("9.9", "CVE", "principal:acme/dev", true); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("held, without a build: %v", err)
		}
		// a version the source does not have (yet): its row alone, and none of it arrives
		if res, err := takeBack("9.9", "CVE"); err != nil || res.Already || len(res.Builds) != 0 || len(res.Rows) != 1 ||
			!res.Rows[0].VersionRow() {
			t.Fatalf("a version the source does not have: %+v %v", res, err)
		}
		if res, err := takeBack("9.9", "CVE"); err != nil || !res.Already || len(res.Rows) != 0 {
			t.Fatalf("again: %+v %v", res, err)
		}
		late := cppBuild(tn, "geo", "9.9", "f")
		late.Source, late.Origin = src, store.OriginPublication
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(late.Source), &late) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a build of a version taken back before it arrived: %v", err)
		}
		res, err := takeBackBy("1.0", "CVE-2026-0001", "principal:acme/dev", true)
		if err != nil || res.Already || len(res.Builds) != 2 || len(res.Rows) != 3 || res.Channels != 1 || len(res.Holding) != 1 ||
			res.Holding[0].ChannelID != ch.ID || res.Holding[0].BuildID != amd.ID || !res.Builds[0].WithdrawnAt.Equal(clock) {
			t.Fatalf("taken back: %+v %v", res, err)
		}
		for _, r := range res.Rows {
			if r.By != "principal:acme/dev" || r.Reason != "CVE-2026-0001" || !r.At.Equal(clock) ||
				!r.FannedAt.IsZero() || r.Source != src || r.Version != "1.0" {
				t.Errorf("a row: %+v", r)
			}
		}
		if version(ch) <= prodBefore || version(other) != devBefore {
			t.Fatalf("bumped: prod %d→%d, dev %d→%d", prodBefore, version(ch), devBefore, version(other))
		}
		ids := map[string]bool{}
		for _, r := range res.Rows {
			ids[r.ID] = true
		}
		noErr(t, s.MarkTakeBacksFanned(ctx, []string{res.Rows[0].ID, res.Rows[1].ID, res.Rows[2].ID}, "CVE-2026-0001"))
		// the same reason by the same actor: nothing changes
		prodAt := version(ch)
		if res, err := takeBack("1.0", "CVE-2026-0001"); err != nil || !res.Already || len(res.Rows) != 0 || res.Channels != 0 || version(ch) != prodAt {
			t.Fatalf("again: %+v %v", res, err)
		}
		// the same reason by another actor: the rows are its (actor and time), told already, so not
		// told again (post-PR review of 5b-1)
		clock = clock.Add(time.Minute)
		res, err = takeBackBy("1.0", "CVE-2026-0001", "principal:acme/ops", false)
		if err != nil || !res.Already || len(res.Rows) != 3 || !res.LastTold.IsZero() {
			t.Fatalf("another actor: %+v %v", res, err)
		}
		for _, r := range res.Rows {
			if r.By != "principal:acme/ops" || !r.At.Equal(clock) || !r.FannedAt.Equal(clock.Add(-time.Minute)) {
				t.Errorf("a row taken by another actor: %+v", r)
			}
		}
		if unfanned, err := s.UnfannedTakeBacks(ctx, clock.Add(time.Hour), 10); err != nil ||
			slices.ContainsFunc(unfanned, func(r store.TakenBack) bool { return ids[r.ID] }) {
			t.Fatalf("told again for another actor: %+v %v", unfanned, err)
		}
		prodAt = version(ch)
		// taken back again with a new reason (the server's): the rows take it, its actor and its time
		// (the sweep's grace counts from it), are told again (fanned_at cleared; LastTold the last
		// telling), and the channel holding a build is bumped
		clock = clock.Add(time.Minute)
		res, err = takeBackBy("1.0", "CVE-2026-0002", "server:ops|root", false)
		if err != nil || !res.Already || len(res.Rows) != 3 || len(res.Builds) != 0 || res.Channels != 1 || version(ch) <= prodAt ||
			!res.LastTold.Equal(clock.Add(-2*time.Minute)) {
			t.Fatalf("a new reason: %+v %v", res, err)
		}
		for _, r := range res.Rows {
			if !ids[r.ID] || r.Reason != "CVE-2026-0002" || r.By != "server:ops|root" || !r.FannedAt.IsZero() || !r.At.Equal(clock) {
				t.Errorf("a row given the new reason: %+v", r)
			}
		}
		if within, err := s.UnfannedTakeBacks(ctx, clock, 10); err != nil || slices.ContainsFunc(within, func(r store.TakenBack) bool { return ids[r.ID] }) {
			t.Fatalf("the sweep takes a second take-back's rows within its grace: %+v %v", within, err)
		}
		// told the old reason meanwhile (a fan-out that read the rows before): not marked told
		noErr(t, s.MarkTakeBacksFanned(ctx, []string{res.Rows[0].ID}, "CVE-2026-0001"))
		// taken back again before it was told: due from the second's time
		clock = clock.Add(time.Second)
		if again, err := takeBackBy("1.0", "CVE-2026-0003", "server:ops|root", false); err != nil || !again.LastTold.Equal(clock.Add(-time.Second)) {
			t.Fatalf("a third reason before the second was told: %+v %v", again, err)
		}
		clock = clock.Add(time.Minute)
		res, err = takeBackBy("1.0", "CVE-2026-0002", "server:ops|root", false)
		if err != nil || len(res.Rows) != 3 {
			t.Fatalf("back to the second reason: %+v %v", res, err)
		}
		unfanned, err := s.UnfannedTakeBacks(ctx, clock.Add(time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(slices.DeleteFunc(unfanned, func(r store.TakenBack) bool { return !ids[r.ID] })); n != 3 {
			t.Fatalf("told again: %d of %+v", n, unfanned)
		}
		// rows are unique on their six members
		if err := store.ExecRaw(ctx, s, "INSERT INTO taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by, "+
			"reason, taken_at) VALUES ('x', ?, 'duckdb_extension', 'geo', '1.0', '', '', 'os:1:t', 'x', ?)", src,
			store.TimeArg(s, clock)); err == nil {
			t.Error("a second row of a version stored")
		}
		// serving leaves the release out; listings show it taken back, the revoked read with its reason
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
		for _, r := range all { // every read of a release reads the reason (spec 0053 phase 5b-1)
			if r.Withdrawn && r.WithdrawnReason != "CVE-2026-0002" || !r.Withdrawn && r.WithdrawnReason != "" {
				t.Errorf("listed %s's reason: %q", r.PackageVersion, r.WithdrawnReason)
			}
		}
		if rv, err := s.RevokedReleases(ctx, ch.ID); err != nil || len(rv) != 1 || !rv[0].Withdrawn || rv[0].WithdrawnReason != "CVE-2026-0002" {
			t.Fatalf("revoked: %+v %v", rv, err)
		}
		// so does the catalogue's read of a source's builds
		if bs, err := s.SourceBuilds(ctx, "duckdb_extension", src, "geo"); err != nil || len(bs) != 3 {
			t.Fatalf("the source's builds: %+v %v", bs, err)
		} else {
			for _, b := range bs {
				if b.Withdrawn() != (b.WithdrawnReason == "CVE-2026-0002") || !b.Withdrawn() && b.WithdrawnReason != "" {
					t.Errorf("the build %s %s's reason: %q", b.PackageVersion, b.Platform, b.WithdrawnReason)
				}
			}
		}
		if wv, err := s.WithdrawnVersions(ctx, "duckdb_extension", nil, nil); err != nil || len(wv[[2]string{src, "geo"}]) != 1 {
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
		// the body never arrives again; the build no release holds is purged (spec 0053 phase 5b-1: a
		// tombstone, the take-back's rows surviving it)
		again := cppBuild(tn, "geo", "1.0", "b")
		again.Source, again.Platform, again.Origin = src, "linux_arm64", store.OriginPublication
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(again.Source), &again) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("the body again: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, tn.ID, arm.ID); return err })
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(again.Source), &again) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("the purged body again: %v", err)
		}
		// a tombstone is a build of its version: a tenant's route takes its version back
		gone := build("3.0", "g", "linux_amd64")
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, tn.ID, gone.ID); return err })
		if res, err := takeBackBy("3.0", "CVE", "principal:acme/dev", true); err != nil || len(res.Rows) != 2 {
			t.Fatalf("a tombstone's version: %+v %v", res, err)
		}
		// no build of the version arrives again: another body, another platform
		for _, platform := range []string{"linux_arm64", "osx_arm64"} {
			other := cppBuild(tn, "geo", "1.0", "d")
			other.Source, other.Platform = src, platform
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(other.Source), &other) }); !errors.Is(err, store.ErrWithdrawn) {
				t.Fatalf("another build of the version (%s): %v", platform, err)
			}
		}
		// never collected; counted in the source's caps, released or not
		if dead, err := s.DeadBuilds(ctx, clock.Add(time.Hour), "", 100); err != nil || len(dead) != 0 {
			t.Fatalf("dead builds: %v %v", dead, err)
		}
		// the backlog: a released body counts nothing, taken back (a) or not (c), nor a tombstone's (b)
		for i, h := range []string{"a", "b", "c"} {
			bl := blobRec(h, strconv.Itoa(i+1), 3<<20)
			if err := putBlob(t, s, &bl); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := s.SourceUsage(ctx, src); err != nil || n != 0 {
			t.Fatalf("the source's usage: %d %v", n, err)
		}
	})
}

// Spec 0053 phase 5b-1: a build's own row (a version's take-back writes one for each of its builds)
// refuses that build only: another platform's build of the version arrives; a row outlives its build, so the body
// still never arrives again once the build is gone.
func TestTakenBackBuildRow(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		src := store.UpstreamSource(u.ID)
		build := func(hash, platform string) store.Build {
			b := cppBuild(tn, "geo", "1.0", hash)
			b.Source, b.Platform, b.Origin = src, platform, store.OriginUpstream
			return b
		}
		a := build("a", "linux_amd64")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(a.Source), &a) })
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by, "+
			"reason, taken_at) VALUES (?, ?, 'duckdb_extension', 'geo', '1.0', 'linux_amd64', ?, 'system:upstream', "+
			"'revoked', ?)", store.NewID(), src, a.BodyHash, store.TimeArg(s, time.Now())))
		for _, b := range []store.Build{build("a", "linux_amd64")} {
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) }); !errors.Is(err, store.ErrWithdrawn) {
				t.Errorf("the build's own row: %v", err)
			}
			if taken, err := s.TakenBack(ctx, b); err != nil || !taken {
				t.Errorf("taken back: %v %v", taken, err)
			}
		}
		arm := build("b", "linux_arm64")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(arm.Source), &arm) })
		// the build gone, its row stays, and so does the refusal
		noErr(t, store.ExecRaw(ctx, s, "DELETE FROM builds WHERE id = ?", a.ID))
		gone := build("a", "linux_amd64")
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(gone.Source), &gone) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Errorf("a taken-back body after its build went: %v", err)
		}
		if n, _ := store.CountRaw(ctx, s, "taken_back", "source = ?", src); n != 1 {
			t.Errorf("the row after its build went: %d", n)
		}
	})
}

// Spec 0053 phase 5b-1: a lift (the server's alone) deletes every row of the version, clears the
// marks, bumps the channels holding the builds and makes the source's rules and follows due, whether
// or not a build was marked; the version arrives again. An upstream's cells of the name that refused
// it (taken_back; not a refusal of a body of another version's build) or name a lifted row's body
// lose their ETags, so its next run fetches it again. The lists filter and page.
func TestLiftTakeBack(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		src := store.TenantSource(tn.ID)
		b := cppBuild(tn, "geo", "1.0", "a")
		b.Source = src
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		inTx(t, s, func(tx *store.Tx) error {
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at, checked_at) "+
			"VALUES (?, 'geo', ?, 'auto', 'os:1:t', ?, ?)", ch.ID, src, store.TimeArg(s, clock), store.TimeArg(s, clock)))
		take := func(source, ver, reason, actor string) store.TakeBackResult {
			t.Helper()
			var res store.TakeBackResult
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				res, err = tx.TakeBack(ctx, source, "duckdb_extension", "geo", ver, reason, actor, false)
				return err
			})
			return res
		}
		lift := func(source, ver string) (res store.LiftResult, err error) {
			err = s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				res, err = tx.LiftTakeBack(ctx, source, "duckdb_extension", "geo", ver)
				return err
			})
			return res, err
		}
		take(src, "1.0", "CVE", "principal:acme/dev")
		take(src, "2.0", "pulled", "server:ops|root")
		// a version no build arrived of: its row deleted, the rule due all the same
		if res, err := lift(src, "2.0"); err != nil || len(res.Rows) != 1 || len(res.Builds) != 0 {
			t.Fatalf("a lift of a version not arrived: %+v %v", res, err)
		}
		if n, _ := store.CountRaw(ctx, s, "channel_sources", "checked_at IS NULL AND due_at = ?", store.TimeArg(s, clock)); n != 1 {
			t.Errorf("the rule is not due after a lift that unmarked nothing: %d", n)
		}
		if _, err := lift(src, "2.0"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a version taken back by none: %v", err)
		}
		rows, err := s.TakeBacks(ctx, store.TakeBackFilter{Source: src})
		if err != nil || len(rows) != 2 {
			t.Fatalf("listed: %+v %v", rows, err)
		}
		// filters and pages
		for _, c := range []struct {
			f    store.TakeBackFilter
			want int
		}{{store.TakeBackFilter{Name: "geo", Version: "1.0"}, 2}, {store.TakeBackFilter{Name: "tile"}, 0},
			{store.TakeBackFilter{PackageType: "duckdb_extension"}, 2},
			{store.TakeBackFilter{Source: store.TenantSource("other")}, 0}, {store.TakeBackFilter{Limit: 1}, 1},
			{store.TakeBackFilter{After: rows[0].ID}, 1}, {store.TakeBackFilter{After: rows[1].ID}, 0}} {
			if got, err := s.TakeBacks(ctx, c.f); err != nil || len(got) != c.want {
				t.Errorf("%+v: %+v %v", c.f, got, err)
			}
		}
		before, err := s.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Minute)
		res, err := lift(src, "1.0")
		if err != nil || len(res.Rows) != 2 || len(res.Builds) != 1 || res.Builds[0].ID != b.ID || res.Channels != 1 {
			t.Fatalf("the server's lift: %+v %v", res, err)
		}
		after, err := s.GetChannel(ctx, "acme", "prod")
		if err != nil || after.ReleaseVersion <= before.ReleaseVersion {
			t.Fatalf("bumped: %d → %d %v", before.ReleaseVersion, after.ReleaseVersion, err)
		}
		if n, _ := store.CountRaw(ctx, s, "taken_back", "1 = 1"); n != 0 {
			t.Errorf("rows left: %d", n)
		}
		if n, _ := store.CountRaw(ctx, s, "builds", "withdrawn_at IS NOT NULL"); n != 0 {
			t.Errorf("marks left: %d", n)
		}
		if n, _ := store.CountRaw(ctx, s, "channel_sources", "checked_at IS NULL AND due_at = ?", store.TimeArg(s, clock)); n != 1 {
			t.Errorf("the rule is not due: %d", n)
		}
		if rs, err := s.ChannelReleases(ctx, ch.ID); err != nil || len(rs) != 1 {
			t.Fatalf("served again: %+v %v", rs, err)
		}
		late := cppBuild(tn, "geo", "1.0", "d")
		late.Source, late.Platform = src, "linux_arm64"
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(late.Source), &late) })

		// an upstream's: its cells of the name that refused the version, or name a lifted row's body,
		// fetch it again (no ETag); another name's keep theirs, and so does a refusal of a body the
		// source has a build of another version of (post-PR review)
		u := testUpstream(t, s, tn, "core")
		up := store.UpstreamSource(u.ID)
		ub, ob := cppBuild(tn, "geo", "1.0", "e"), cppBuild(tn, "geo", "0.9", "c")
		ub.Source, ub.Origin, ob.Source, ob.Origin = up, store.OriginUpstream, up, store.OriginUpstream
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(ub.Source), &ub) })
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(ob.Source), &ob) })
		cell := func(version, platform, name, body, outcome string) {
			inTx(t, s, func(tx *store.Tx) error {
				return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: version, Platform: platform, Name: name, ETag: `"e"`,
					BodyHash: body, Outcome: outcome, FetchedAt: clock})
			})
		}
		cell("v2.0.0", "linux_amd64", "geo", ub.BodyHash, store.CellLanded)
		cell("v2.0.0", "linux_arm64", "geo", strings.Repeat("f", 64), store.CellTakenBack)
		cell("v2.0.0", "osx_arm64", "geo", strings.Repeat("9", 64), store.CellLanded)
		cell("v2.0.0", "linux_amd64", "tile", strings.Repeat("8", 64), store.CellTakenBack)
		cell("v2.0.0", "windows_amd64", "geo", ob.BodyHash, store.CellTakenBack)
		take(up, "1.0", "CVE", "server:ops|root")
		if _, err := lift(up, "1.0"); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			platform, name string
			etag           bool
		}{{"linux_amd64", "geo", false}, {"linux_arm64", "geo", false}, {"osx_arm64", "geo", true}, {"linux_amd64", "tile", true},
			{"windows_amd64", "geo", true}} {
			if n, err := store.CountRaw(ctx, s, "upstream_cells", "upstream_id = ? AND platform = ? AND name = ? AND etag IS NOT NULL", u.ID,
				c.platform, c.name); err != nil || (n == 1) != c.etag {
				t.Errorf("the cell %s %s keeps its ETag: %d, want %v (%v)", c.platform, c.name, n, c.etag, err)
			}
		}
	})
}

// Spec 0053 phase 5b-1: a take-back reaches every tenant's channels holding its builds (bumped in its
// transaction; a tenant being deleted skipped); its rows are told to the other tenants after the
// commit (TakeBackHolders, MarkTakeBacksFanned), the placement pass finding the rows not fanned
// after their grace.
func TestTakeBackHolders(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		a, aProd := fixture(t, s)
		holder := func(name string) (store.Tenant, store.Channel) {
			tn := store.Tenant{Name: name}
			ch := store.Channel{Name: "prod", Kind: store.ChannelSigned}
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.CreateTenant(ctx, &tn); err != nil {
					return err
				}
				ch.TenantID = tn.ID
				return tx.CreateChannel(ctx, &ch)
			})
			return tn, ch
		}
		b, bProd := holder("beta")
		c, cProd := holder("gamma")
		src := store.TenantSource(a.ID)
		g := cppBuild(a, "geo", "1.0", "a")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(g.Source), &g) })
		// a's own release, and (as 5b-5 makes possible) b's and c's of a's build, written raw
		for i, ch := range []store.Channel{aProd, bProd, cProd} {
			noErr(t, store.ExecRaw(ctx, s, "INSERT INTO releases (id, tenant_id, channel_id, build_id, source, name, package_version, platform, slot, "+
				"state, visibility, seq, created_at, created_by, state_changed_at, state_changed_by, version, origin) VALUES (?, ?, ?, ?, ?, 'geo', "+
				"'1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', ?, ?, 'os:1:t', ?, 'os:1:t', 1, 'placement')", store.NewID(), ch.TenantID,
				ch.ID, g.ID, src, i+1, store.TimeArg(s, clock), store.TimeArg(s, clock)))
		}
		version := func(tenant string) int64 {
			got, err := s.GetChannel(ctx, tenant, "prod")
			if err != nil {
				t.Fatal(err)
			}
			return got.ReleaseVersion
		}
		aBefore, bBefore, cBefore := version("acme"), version("beta"), version("gamma")
		noErr(t, store.ExecRaw(ctx, s, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(s, clock), c.ID))
		var res store.TakeBackResult
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", "1.0", "CVE", "server:ops|root", false)
			return err
		})
		if res.Channels != 2 || len(res.Holding) != 2 {
			t.Fatalf("held: %+v", res)
		}
		if version("acme") != aBefore+1 || version("beta") != bBefore+1 {
			t.Fatalf("bumped: acme %d → %d, beta %d → %d", aBefore, version("acme"), bBefore, version("beta"))
		}
		if n, _ := store.CountRaw(ctx, s, "channels", "id = ? AND release_version = ?", cProd.ID, cBefore); n != 1 {
			t.Fatal("a deleting tenant's channel bumped")
		}
		holding, err := s.TakeBackHolders(ctx, res.Rows)
		if err != nil || len(holding) != 2 {
			t.Fatalf("holders: %+v %v", holding, err)
		}
		for _, h := range holding {
			if h.BuildID != g.ID || h.TenantID != a.ID && h.TenantID != b.ID {
				t.Errorf("a holder: %+v", h)
			}
		}
		if rows, err := s.UnfannedTakeBacks(ctx, clock, 10); err != nil || len(rows) != 0 {
			t.Fatalf("within the grace: %+v %v", rows, err)
		}
		rows, err := s.UnfannedTakeBacks(ctx, clock.Add(time.Second), 10)
		if err != nil || len(rows) != 2 {
			t.Fatalf("not fanned: %+v %v", rows, err)
		}
		noErr(t, s.MarkTakeBacksFanned(ctx, []string{rows[0].ID, rows[1].ID}, "CVE"))
		if rows, err := s.UnfannedTakeBacks(ctx, clock.Add(time.Second), 10); err != nil || len(rows) != 0 {
			t.Fatalf("fanned: %+v %v", rows, err)
		}
		if owner := store.SourceTenant(src); owner != a.ID {
			t.Fatalf("the source's tenant: %q", owner)
		}
	})
}

// Spec 0053 phase 5b-1: a server administrator names a source tenant:<a tenant's name> (a deleted
// tenant's too); phase 5b-5: a live upstream upstream:<name>, any upstream upstream-id:<id> (a
// removed one's too: its name is free for another).
func TestServerSource(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		for label, want := range map[string]string{"tenant:acme": store.TenantSource(tn.ID), "upstream:core": store.UpstreamSource(u.ID),
			"upstream-id:" + u.ID: store.UpstreamSource(u.ID)} {
			// the source's tenant: a tenant's own source's; an upstream's none, the server's (spec 0053
			// phase 5b-6)
			if src, owner, err := s.ServerSource(ctx, label); err != nil || src != want || owner != store.SourceTenant(want) {
				t.Errorf("%s: %q %q %v", label, src, owner, err)
			}
		}
		for _, label := range []string{"tenant:nope", "upstream:nope", "upstream:" + u.ID, "upstream-id:u0000000-0000-0000-0000-000000000000"} {
			if _, _, err := s.ServerSource(ctx, label); !errors.Is(err, store.ErrNoSource) {
				t.Errorf("%s: %v", label, err)
			}
		}
		for _, label := range []string{"", "tenant", "tenant:", "upstream:core!", "upstream-id:", "upstream-id:x!", "publisher:ci"} {
			if _, _, err := s.ServerSource(ctx, label); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%q: %v", label, err)
			}
		}
		// removed: reached by its id only, named so by the server (upstream-id:<id>) and as removed by a
		// tenant; its name is free for a new upstream
		removeUpstream(t, s, u)
		if src, _, err := s.ServerSource(ctx, "upstream-id:"+u.ID); err != nil || src != store.UpstreamSource(u.ID) {
			t.Errorf("a removed upstream by its id: %q %v", src, err)
		}
		if _, _, err := s.ServerSource(ctx, "upstream:core"); !errors.Is(err, store.ErrNoSource) {
			t.Errorf("a removed upstream by its name: %v", err)
		}
		if l, err := s.ServerLabel(ctx, store.UpstreamSource(u.ID)); err != nil || l != "upstream-id:"+u.ID {
			t.Errorf("the server's label of a removed upstream: %q %v", l, err)
		}
		if l, err := s.SourceLabel(ctx, store.UpstreamSource(u.ID)); err != nil || l != "upstream:(removed)" {
			t.Errorf("a tenant's label of a removed upstream: %q %v", l, err)
		}
		again := testUpstream(t, s, tn, "core")
		if src, _, err := s.ServerSource(ctx, "upstream:core"); err != nil || src != store.UpstreamSource(again.ID) {
			t.Errorf("the name taken again: %q %v", src, err)
		}
	})
}

// Spec 0033 phase B: a placement reads its entry with a row lock the take-back's update waits for.
// A placement that read the entry first commits its release, and the take-back then bumps that
// channel too; a take-back that updated first makes the placement read it taken back.
func TestTakeBackRace(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		src := store.TenantSource(tn.ID)
		build := func(ver, hash string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Origin = src, store.OriginPublication
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
			return b
		}
		takeBack := func(ver string) <-chan store.TakeBackResult {
			done := make(chan store.TakeBackResult, 1)
			go func() {
				var res store.TakeBackResult
				err := s.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", ver, "CVE", "os:1:t", false)
					return err
				})
				if err != nil {
					t.Error(err)
				}
				done <- res
			}()
			return done
		}
		// the placement first: its release is committed before the take-back reads the channels. The
		// placement's locked reads of its build (BuildWithdrawn, InsertRelease's shared row lock) and the
		// take-back's update of it may deadlock on SQL Server; the victim's transaction is retried, so
		// when the placement is the victim the take-back went first and the placement, retried, reads
		// the build taken back: either order is consistent
		first := build("1.0", "a")
		var done <-chan store.TakeBackResult
		attempts, placed := 0, false
		inTx(t, s, func(tx *store.Tx) error {
			attempts++
			if w, err := tx.BuildWithdrawn(ctx, first.ID); err != nil {
				return err
			} else if w {
				if attempts == 1 {
					return errors.New("taken back before the take-back")
				}
				placed = false
				return nil // retried after a deadlock: the take-back went first
			}
			if done == nil {
				done = takeBack("1.0")
				time.Sleep(300 * time.Millisecond) // the take-back reaches its update meanwhile
			}
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: first.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: "linux_amd64", Slot: first.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			placed = true
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		if res := <-done; placed && (res.Channels != 1 || len(res.Holding) != 1 || res.Holding[0].ChannelID != ch.ID) ||
			!placed && (res.Channels != 0 || len(res.Builds) != 1) {
			t.Fatalf("the take-back racing the placement (placed first: %v): %+v", placed, res)
		}
		// the take-back first: the placement's locked read waits for it, and sees the entry taken back
		second := build("2.0", "b")
		seen := make(chan bool, 1)
		inTx(t, s, func(tx *store.Tx) error {
			res, err := tx.TakeBack(ctx, src, "duckdb_extension", "geo", "2.0", "CVE", "os:1:t", false)
			if err != nil || len(res.Builds) != 1 {
				return errors.Join(err, errors.New("not taken back"))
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
			t.Fatal("a placement racing a take-back read the entry available")
		}
	})
}
