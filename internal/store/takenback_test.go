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

// Spec 0053 phase 5b-1: taking back a version writes a row for each of its builds and the version's
// row, marks the builds and bumps every channel holding a release of them; serving leaves those
// releases out, listings show them taken back with the row's reason; no build of the version
// arrives again (any platform, any body) and a taken-back body never does; taking back again
// changes nothing; the entry is never purged nor collected, a key's purge leaves it, and the
// source's backlog counts it.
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
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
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
		takeBack := func(ver, reason, by string) (res store.TakeBackResult, err error) {
			err = s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", ver, reason, "principal:acme/dev", by)
				return err
			})
			return res, err
		}
		for _, reason := range []string{"", strings.Repeat("x", store.MaxTakeBackReason+1), "a\x00b"} {
			if _, err := takeBack("1.0", reason, store.WrittenBySource); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("reason %q: %v", reason, err)
			}
		}
		for _, ver := range []string{"", "a b", "1.0\x00", "../1", strings.Repeat("1", 65)} {
			if _, err := takeBack(ver, "CVE", store.WrittenBySource); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("version %q: %v", ver, err)
			}
		}
		if _, err := takeBack("1.0", "CVE", "tenant"); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("an unknown writer: %v", err)
		}
		// a version the source does not have (yet): its row alone, and none of it arrives
		if res, err := takeBack("9.9", "CVE", store.WrittenBySource); err != nil || res.Already || len(res.Builds) != 0 || len(res.Rows) != 1 ||
			!res.Rows[0].VersionRow() {
			t.Fatalf("a version the source does not have: %+v %v", res, err)
		}
		if res, err := takeBack("9.9", "again", store.WrittenBySource); err != nil || !res.Already {
			t.Fatalf("again: %+v %v", res, err)
		}
		late := cppBuild(tn, "geo", "9.9", "f")
		late.Source, late.Origin = src, store.OriginPublication
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &late) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a build of a version taken back before it arrived: %v", err)
		}
		res, err := takeBack("1.0", "CVE-2026-0001", store.WrittenBySource)
		if err != nil || res.Already || len(res.Builds) != 2 || len(res.Rows) != 3 || res.Channels != 1 || len(res.Holding) != 1 ||
			res.Holding[0].ChannelID != ch.ID || res.Holding[0].BuildID != amd.ID || !res.Builds[0].WithdrawnAt.Equal(clock) {
			t.Fatalf("taken back: %+v %v", res, err)
		}
		for _, r := range res.Rows {
			if r.By != "principal:acme/dev" || r.WrittenBy != store.WrittenBySource || r.Reason != "CVE-2026-0001" || !r.At.Equal(clock) ||
				!r.FannedAt.IsZero() || r.Source != src || r.Version != "1.0" {
				t.Errorf("a row: %+v", r)
			}
		}
		if version(ch) <= prodBefore || version(other) != devBefore {
			t.Fatalf("bumped: prod %d→%d, dev %d→%d", prodBefore, version(ch), devBefore, version(other))
		}
		if res, err := takeBack("1.0", "again", store.WrittenBySource); err != nil || !res.Already {
			t.Fatalf("again: %+v %v", res, err)
		}
		// rows are unique on their six members
		if err := store.ExecRaw(ctx, s, "INSERT INTO taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by, "+
			"written_by, reason, taken_at) VALUES ('x', ?, 'duckdb_extension', 'geo', '1.0', '', '', 'os:1:t', 'server', 'x', ?)", src,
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
		if rv, err := s.RevokedReleases(ctx, ch.ID); err != nil || len(rv) != 1 || !rv[0].Withdrawn || rv[0].WithdrawnReason != "CVE-2026-0001" {
			t.Fatalf("revoked: %+v %v", rv, err)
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
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &again) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("the body again: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.DeleteEntry(ctx, tn.ID, arm.ID); return err }); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("purged: %v", err)
		}
		// no build of the version arrives again: another body, another platform
		for _, platform := range []string{"linux_arm64", "osx_arm64"} {
			other := cppBuild(tn, "geo", "1.0", "d")
			other.Source, other.Platform = src, platform
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &other) }); !errors.Is(err, store.ErrWithdrawn) {
				t.Fatalf("another build of the version (%s): %v", platform, err)
			}
		}
		// never collected; counted in the source's caps, released or not
		if dead, err := s.DeadBuilds(ctx, clock.Add(time.Hour), "", 100); err != nil || len(dead) != 0 {
			t.Fatalf("dead builds: %v %v", dead, err)
		}
		// the taken-back bodies count, released (a) or not (b); a released one not taken back (c) does not
		for i, h := range []string{"a", "b", "c"} {
			bl := blobRec(h, strconv.Itoa(i+1), 3<<20)
			if err := putBlob(t, s, &bl); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := s.SourceUsage(ctx, tn.ID, src); err != nil || n != 2*(3<<20) {
			t.Fatalf("the source's usage: %d %v", n, err)
		}
		// a key's purge (spec 0053: every entry it published that no release holds) leaves a
		// taken-back one, and keeps a released one
		const key = "k1000000-0000-0000-0000-000000000000"
		held := cppBuild(tn, "geo", "1.2", "e")
		held.Source, held.Origin, held.PublisherKeyID = src, store.OriginPublication, key
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &held) })
		if _, err := takeBack("1.2", "bad", store.WrittenBySource); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			bs, kept, err := tx.PurgeHeld(ctx, tn.ID, key)
			if err == nil && len(bs) != 0 {
				t.Errorf("purged %+v", bs)
			}
			for _, k := range kept {
				if k.ID == held.ID || k.Withdrawn() {
					t.Errorf("kept a taken-back entry: %+v", k)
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

// Spec 0053 phase 5b-1: a build's own row refuses that build only (a mirror's revocation of one
// build): another platform's build of the version arrives; a row outlives its build, so the body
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &a) })
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by, "+
			"written_by, reason, taken_at) VALUES (?, ?, 'duckdb_extension', 'geo', '1.0', 'linux_amd64', ?, 'system:upstream', 'source', "+
			"'revoked', ?)", store.NewID(), src, a.BodyHash, store.TimeArg(s, time.Now())))
		for _, b := range []store.Build{build("a", "linux_amd64")} {
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) }); !errors.Is(err, store.ErrWithdrawn) {
				t.Errorf("the build's own row: %v", err)
			}
			if taken, err := s.TakenBack(ctx, b); err != nil || !taken {
				t.Errorf("taken back: %v %v", taken, err)
			}
		}
		arm := build("b", "linux_arm64")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &arm) })
		// the build gone, its row stays, and so does the refusal
		noErr(t, store.ExecRaw(ctx, s, "DELETE FROM builds WHERE id = ?", a.ID))
		gone := build("a", "linux_amd64")
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &gone) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Errorf("a taken-back body after its build went: %v", err)
		}
		if n, _ := store.CountRaw(ctx, s, "taken_back", "source = ?", src); n != 1 {
			t.Errorf("the row after its build went: %d", n)
		}
	})
}

// Spec 0053 phase 5b-1: the server's take-back of a version the source took back makes its rows the
// server's (its by and reason), so the source's lift no longer finds them; the server's lift deletes
// every row of the version, clears the marks, bumps the channels holding the builds and makes the
// source's rules and follows due; the version arrives again. The lists filter and page.
func TestLiftTakeBack(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		src := store.TenantSource(tn.ID)
		b := cppBuild(tn, "geo", "1.0", "a")
		b.Source = src
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
		inTx(t, s, func(tx *store.Tx) error {
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at, checked_at) "+
			"VALUES (?, 'geo', ?, 'auto', 'os:1:t', ?, ?)", ch.ID, src, store.TimeArg(s, clock), store.TimeArg(s, clock)))
		take := func(ver, reason, actor, by string) store.TakeBackResult {
			t.Helper()
			var res store.TakeBackResult
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", ver, reason, actor, by)
				return err
			})
			return res
		}
		lift := func(ver, by string) (res store.LiftResult, err error) {
			err = s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				res, err = tx.LiftTakeBack(ctx, src, "duckdb_extension", "geo", ver, by)
				return err
			})
			return res, err
		}
		take("1.0", "CVE", "principal:acme/dev", store.WrittenBySource)
		take("2.0", "pulled", "principal:acme/dev", store.WrittenBySource)
		// the source lifts what it took back
		if res, err := lift("2.0", store.WrittenBySource); err != nil || len(res.Rows) != 1 || len(res.Builds) != 0 {
			t.Fatalf("the source's lift: %+v %v", res, err)
		}
		if _, err := lift("2.0", ""); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a version taken back by none: %v", err)
		}
		// the server's take-back of the source's rows: the server's from then on
		if res := take("1.0", "CVE-2026-0002", "server:ops|root", store.WrittenByServer); res.Already || len(res.Rows) != 2 || len(res.Builds) != 0 {
			t.Fatalf("the server's take-back: %+v", res)
		}
		if res := take("1.0", "again", "server:ops|root", store.WrittenByServer); !res.Already {
			t.Fatalf("again: %+v", res)
		}
		if res := take("1.0", "again", "principal:acme/dev", store.WrittenBySource); !res.Already {
			t.Fatalf("the source again: %+v", res)
		}
		rows, err := s.TakeBacks(ctx, store.TakeBackFilter{Source: src})
		if err != nil || len(rows) != 2 {
			t.Fatalf("listed: %+v %v", rows, err)
		}
		for _, r := range rows {
			if r.WrittenBy != store.WrittenByServer || r.By != "server:ops|root" || r.Reason != "CVE-2026-0002" {
				t.Errorf("a row made the server's: %+v", r)
			}
		}
		if _, err := lift("1.0", store.WrittenBySource); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the source lifts the server's rows: %v", err)
		}
		// filters and pages
		for _, c := range []struct {
			f    store.TakeBackFilter
			want int
		}{{store.TakeBackFilter{Name: "geo", Version: "1.0"}, 2}, {store.TakeBackFilter{Name: "tile"}, 0},
			{store.TakeBackFilter{PackageType: "duckdb_extension", WrittenBy: store.WrittenByServer}, 2},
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
		res, err := lift("1.0", "")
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &late) })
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
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, a.ID, &g) })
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
			res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", "1.0", "CVE", "server:ops|root", store.WrittenByServer)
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
		noErr(t, s.MarkTakeBacksFanned(ctx, []string{rows[0].ID, rows[1].ID}))
		if rows, err := s.UnfannedTakeBacks(ctx, clock.Add(time.Second), 10); err != nil || len(rows) != 0 {
			t.Fatalf("fanned: %+v %v", rows, err)
		}
		if owner, err := s.SourceOwner(ctx, src); err != nil || owner != a.ID {
			t.Fatalf("the source's tenant: %q %v", owner, err)
		}
	})
}

// Spec 0053 phase 5b-1: a server administrator names a source tenant:<a tenant's name> (a deleted
// tenant's too) or upstream:<id>.
func TestServerSource(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		for label, want := range map[string]string{"tenant:acme": store.TenantSource(tn.ID), "upstream:" + u.ID: store.UpstreamSource(u.ID)} {
			if src, owner, err := s.ServerSource(ctx, label); err != nil || src != want || owner != tn.ID {
				t.Errorf("%s: %q %q %v", label, src, owner, err)
			}
		}
		for _, label := range []string{"tenant:nope", "upstream:u0000000-0000-0000-0000-000000000000"} {
			if _, _, err := s.ServerSource(ctx, label); !errors.Is(err, store.ErrNoSource) {
				t.Errorf("%s: %v", label, err)
			}
		}
		for _, label := range []string{"", "tenant", "tenant:", "upstream:core!", "publisher:ci"} {
			if _, _, err := s.ServerSource(ctx, label); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%q: %v", label, err)
			}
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
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
			return b
		}
		takeBack := func(ver string) <-chan store.TakeBackResult {
			done := make(chan store.TakeBackResult, 1)
			go func() {
				var res store.TakeBackResult
				err := s.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					res, err = tx.TakeBack(ctx, src, "duckdb_extension", "geo", ver, "CVE", "os:1:t", store.WrittenByServer)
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
		// placement's update of its build (InsertRelease: landed) and the take-back's may deadlock (SQL
		// Server: the take-back's update lock waits for the placement's shared lock); the victim's
		// transaction is retried, so when the placement is the victim the take-back went first and the
		// placement, retried, reads the build taken back: either order is consistent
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
			res, err := tx.TakeBack(ctx, src, "duckdb_extension", "geo", "2.0", "CVE", "os:1:t", store.WrittenByServer)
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
