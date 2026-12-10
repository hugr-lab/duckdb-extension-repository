package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-1: a release keeps its build landed; a build no release holds is purged, a
// once-released one included, into a tombstone: its slot stays taken (another body of the version is
// refused), it is offered, released, counted and collected nowhere, its body is the collector's, and
// the same body arriving again revives it (its id kept, a new arrival).
func TestPurgeTombstone(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		src := store.TenantSource(tn.ID)
		const typ = "duckdb_extension"
		land := func(b *store.Build) {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), b); err != nil {
					return err
				}
				return tx.SetLanded(ctx, b.ID)
			})
		}
		b := cppBuild(tn, "geo", "1.0", "a")
		land(&b)
		bl := blobRec("a", "1", 3<<20)
		noErr(t, putBlob(t, s, &bl))
		var rel store.Release
		inTx(t, s, func(tx *store.Tx) error {
			rel = store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseYanked, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &rel, "os:1:t")
		})
		// a release no longer unlands its build
		if n, _ := store.CountRaw(ctx, s, "builds", "id = ? AND landed = ?", b.ID, true); n != 1 {
			t.Fatal("the released build was unlanded")
		}
		purge := func(tenantID, id string) (store.Build, error) {
			var out store.Build
			err := s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				out, err = tx.PurgeBuild(ctx, tenantID, id)
				return err
			})
			return out, err
		}
		if _, err := purge(tn.ID, b.ID); !errors.Is(err, store.ErrReleased) {
			t.Fatalf("a released build purged: %v", err)
		}
		if n, _ := store.CountRaw(ctx, s, "builds", "id = ? AND purged_at IS NULL", b.ID); n != 1 {
			t.Fatal("the refused purge left a mark")
		}
		// its release purged (its slot kept), the once-released build is purged
		inTx(t, s, func(tx *store.Tx) error {
			c, err := tx.GetCandidate(ctx, ch.ID, rel.ID)
			if err != nil {
				return err
			}
			return tx.PurgeRelease(ctx, c)
		})
		if used, err := s.SourceUsage(ctx, src); err != nil || used != 3<<20 {
			t.Fatalf("the stored body counted: %d %v", used, err)
		}
		got, err := purge(tn.ID, b.ID)
		if err != nil || !got.Purged() || got.Landed || !got.PurgedAt.Equal(clock) {
			t.Fatalf("purged: %+v %v", got, err)
		}
		if _, err := purge(tn.ID, b.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a tombstone purged again: %v", err)
		}
		// listed, offered and counted nowhere; its body no build's, its row never collected
		if _, ok, err := s.BuildOf(ctx, typ, src, "geo", b.BodyHash); err != nil || ok {
			t.Fatalf("a tombstone read as a build: %v %v", ok, err)
		}
		if vs, err := s.SourceVersions(ctx, typ, nil, nil); err != nil || len(vs) != 0 {
			t.Fatalf("a tombstone's version listed: %v %v", vs, err)
		}
		if ok, err := s.EntryExists(ctx, typ, src, "geo"); err != nil || ok {
			t.Fatalf("an entry of tombstones only: %v %v", ok, err)
		}
		if used, err := s.SourceUsage(ctx, src); err != nil || used != 0 {
			t.Fatalf("a tombstone counted: %d %v", used, err)
		}
		later := clock.Add(48 * time.Hour)
		if dead, err := s.DeadBuilds(ctx, later, "", 100); err != nil || len(dead) != 0 {
			t.Fatalf("a tombstone among the dead builds: %v %v", dead, err)
		}
		if ok, err := s.DeleteBuild(ctx, b.ID, later); err != nil || ok {
			t.Fatalf("a tombstone collected: %v %v", ok, err)
		}
		if ok, err := s.EvictBuild(ctx, b.ID); err != nil || ok {
			t.Fatalf("a tombstone evicted: %v %v", ok, err)
		}
		bodies, err := s.DeadBodies(ctx, "default", later, "", 100)
		if err != nil || !slices.ContainsFunc(bodies, func(d store.DeadBody) bool { return d.BodyHash == b.BodyHash }) {
			t.Fatalf("a tombstone's body kept: %+v %v", bodies, err)
		}
		// never released again
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: "1.0",
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		}); !errors.Is(err, store.ErrBuildGone) {
			t.Fatalf("a tombstone released: %v", err)
		}
		// its slot stays taken: another body of the version is refused
		other := cppBuild(tn, "geo", "1.0", "b")
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(other.Source), &other) }); !errors.Is(err, store.ErrCatalogueSlot) {
			t.Fatalf("another body in a tombstone's slot: %v", err)
		}
		if err := s.SlotTaken(ctx, tn.ID, other); !errors.Is(err, store.ErrCatalogueSlot) {
			t.Fatalf("the slot read before a body is stored: %v", err)
		}
		// the same body revives it: its id, a new arrival
		clock = clock.Add(time.Hour)
		again := cppBuild(tn, "geo", "1.0", "a")
		again.Origin, again.CreatedBy, again.Visibility = store.OriginPublication, "publisher:acme", store.Public
		land(&again)
		if again.ID != b.ID || !again.Inserted || again.Purged() || !again.CreatedAt.Equal(clock) {
			t.Fatalf("revived: %+v", again)
		}
		cur, ok, err := s.BuildOf(ctx, typ, src, "geo", b.BodyHash)
		if err != nil || !ok || cur.ID != b.ID || !cur.Landed || cur.Origin != store.OriginPublication || cur.CreatedBy != "publisher:acme" ||
			cur.Visibility != store.Public || cur.Purged() {
			t.Fatalf("the revived build: %+v %v %v", cur, ok, err)
		}
		// the revived build answered is the row as stored (it starts from the tombstone's): its slot,
		// footer and length the row's, the arrival's facts the update's
		if again.Slot() != cur.Slot() || again.ABI != cur.ABI || again.DuckDBVersion != cur.DuckDBVersion || again.BodyLen != cur.BodyLen ||
			again.PackageVersion != cur.PackageVersion || again.Platform != cur.Platform || again.Source != cur.Source ||
			again.CreatedBy != cur.CreatedBy || !again.CreatedAt.Equal(cur.CreatedAt) || again.Checked != cur.Checked {
			t.Fatalf("the revived build answered %+v, stored %+v", again, cur)
		}
		// an arrival naming another version with the body revives the row as it is (as a build found
		// by its body answers the build): the answer never claims a version the row does not have
		if _, err := purge(tn.ID, b.ID); err != nil {
			t.Fatal(err)
		}
		other = cppBuild(tn, "geo", "9.9", "a")
		land(&other)
		if other.ID != b.ID || other.PackageVersion != "1.0" || other.Slot() != b.Slot() {
			t.Fatalf("revived under another version: %+v", other)
		}
		if used, err := s.SourceUsage(ctx, src); err != nil || used != 3<<20 {
			t.Fatalf("the revived body counted: %d %v", used, err)
		}
	})
}

// Spec 0053 phase 5b-1: a source's backlog (catalogue.max_bytes) counts its stored bodies no release
// holds, landed or not, taken back or not (a released build's and a tombstone's count nothing); the
// builds the intake may evict for room are an upstream's the trim let go (not landed), neither taken
// back nor released, least recently used first (EvictableBytes their bodies' sum, what a dry run
// counts); a tenant source's build is never evicted. A deleted upstream build's cells lose their
// ETags (a cell never claims a body without a build).
func TestEvictableBuilds(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		src := store.UpstreamSource(u.ID)
		build := func(source, ver, hash string) store.Build {
			b := cppBuild(tn, "geo", ver, hash)
			b.Source, b.Origin = source, store.OriginUpstream
			if source != src {
				b.Origin = store.OriginAdmin
			}
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
			bl := blobRec(hash, hash, 3<<20)
			noErr(t, putBlob(t, s, &bl))
			return b
		}
		landed, old, released, taken, recent := build(src, "1.0", "1"), build(src, "2.0", "2"), build(src, "3.0", "3"), build(src, "4.0", "4"),
			build(src, "5.0", "5")
		own, purged := build(store.TenantSource(tn.ID), "1.0", "6"), build(src, "6.0", "7")
		inTx(t, s, func(tx *store.Tx) error { return tx.SetLanded(ctx, landed.ID) })
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, "", purged.ID); return err })
		inTx(t, s, func(tx *store.Tx) error {
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: released.ID, Name: "geo", Source: src, PackageVersion: "3.0",
				Platform: released.Platform, Slot: released.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		for id, at := range map[string]time.Time{old.ID: clock.Add(-3 * time.Hour), taken.ID: clock.Add(-2 * time.Hour), recent.ID: clock.Add(-time.Hour)} {
			noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET used_at = ? WHERE id = ?", store.TimeArg(s, at), id))
		}
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET withdrawn_at = ? WHERE id IN (?, ?)", store.TimeArg(s, clock), taken.ID, own.ID))
		// a cell holding the old body (the trim let it go: its cell moved on and back, say)
		inTx(t, s, func(tx *store.Tx) error {
			return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: "v2.0.0", Platform: old.Platform, Name: "geo", ETag: `"o"`,
				BodyHash: old.BodyHash, Outcome: store.CellLanded, FetchedAt: clock})
		})
		// landed, old, taken and recent: no release holds them; released and the tombstone count nothing
		if used, err := s.SourceUsage(ctx, src); err != nil || used != 4*(3<<20) {
			t.Fatalf("the upstream's backlog: %d %v", used, err)
		}
		if used, err := s.SourceUsage(ctx, store.TenantSource(tn.ID)); err != nil || used != 3<<20 {
			t.Fatalf("the tenant's backlog, its taken-back build no release holds: %d %v", used, err)
		}
		es, err := s.EvictableBuilds(ctx, src, 10)
		if err != nil || len(es) != 2 || es[0].ID != old.ID || es[1].ID != recent.ID || es[0].Len != 3<<20 {
			t.Fatalf("evictable: %+v %v", es, err)
		}
		if n, err := s.EvictableBytes(ctx, src); err != nil || n != 2*(3<<20) {
			t.Fatalf("evictable bytes: %d %v", n, err)
		}
		if es, err := s.EvictableBuilds(ctx, store.TenantSource(tn.ID), 10); err != nil || len(es) != 0 {
			t.Fatalf("a tenant source's build evictable: %+v %v", es, err)
		}
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET landed = ? WHERE id = ?", false, own.ID))
		if ok, err := s.EvictBuild(ctx, own.ID); err != nil || ok {
			t.Fatalf("a tenant source's build evicted: %v %v", ok, err)
		}
		if ok, err := s.EvictBuild(ctx, old.ID); err != nil || !ok {
			t.Fatalf("evicted: %v %v", ok, err)
		}
		if n, err := store.CountRaw(ctx, s, "upstream_cells", "upstream_id = ? AND etag IS NULL AND body_hash = ?", u.ID, old.BodyHash); err != nil || n != 1 {
			t.Fatalf("the evicted body's cell keeps its ETag: %d %v", n, err)
		}
		for _, id := range []string{landed.ID, released.ID, taken.ID, purged.ID} {
			if ok, err := s.EvictBuild(ctx, id); err != nil || ok {
				t.Fatalf("a kept build evicted %s: %v %v", id, ok, err)
			}
		}
		if used, err := s.SourceUsage(ctx, src); err != nil || used != 3*(3<<20) {
			t.Fatalf("the backlog after the eviction: %d %v", used, err)
		}
		// an upstream's taken-back build no release holds is the collector's (after its grace)
		want := []string{taken.ID, recent.ID}
		slices.Sort(want)
		if dead, err := s.DeadBuilds(ctx, clock.Add(time.Hour), "", 100); err != nil || !slices.Equal(dead, want) {
			t.Fatalf("dead: %v %v", dead, err)
		}
	})
}

// Spec 0053 phase 5b-1: a channel's delay keeps an upstream's landed build only when the channel would
// place it by itself: an automatic rule of the name naming the upstream, or an automatic follow of it
// with no rule of the name (a named rule wins, but one naming a removed source counts as none); a
// manual rule or follow, another live source's rule, or a channel of another type keeps nothing.
func TestPlacingDelays(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		src, own := store.UpstreamSource(u.ID), store.TenantSource(tn.ID)
		now := store.TimeArg(s, time.Now())
		channel := func(name string, hold time.Duration) store.Channel {
			c := store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned}
			inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &c) })
			noErr(t, store.ExecRaw(ctx, s, "UPDATE channels SET hold_seconds = ? WHERE id = ?", int64(hold/time.Second), c.ID))
			return c
		}
		follow := func(c store.Channel, mode string) {
			inTx(t, s, func(tx *store.Tx) error { _, _, err := tx.SetFollow(ctx, c.ID, src, mode, "os:1:t"); return err })
		}
		rule := func(c store.Channel, name, source, mode string) {
			noErr(t, store.ExecRaw(ctx, s, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, ?, ?, ?, 'os:1:t', ?)",
				c.ID, name, source, mode, now))
		}
		follow(channel("follows", time.Hour), store.RuleAuto)
		rule(channel("names", 2*time.Hour), "geo", src, store.RuleAuto)
		rule(channel("manual", 3*time.Hour), "geo", src, store.RuleManual)
		follow(channel("follows-manually", 4*time.Hour), store.RuleManual)
		other := channel("other-rule", 5*time.Hour)
		follow(other, store.RuleAuto)
		rule(other, "geo", own, store.RuleAuto)
		byFollow := channel("by-follow", 6*time.Hour)
		follow(byFollow, store.RuleAuto)
		rule(byFollow, "tile", src, store.RuleFollow)
		channel("none", 7*time.Hour)
		d, err := s.PlacingDelays(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]time.Duration{"geo": 6 * time.Hour, "tile": 6 * time.Hour, "json": 6 * time.Hour} {
			if got := d.Of("duckdb_extension", name); got != want {
				t.Errorf("%s: %s, want %s", name, got, want)
			}
		}
		noErr(t, store.ExecRaw(ctx, s, "UPDATE channels SET hold_seconds = 0 WHERE id = ?", byFollow.ID))
		if d, err = s.PlacingDelays(ctx, src); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]time.Duration{"geo": 2 * time.Hour, "tile": 5 * time.Hour, "json": 5 * time.Hour} {
			if got := d.Of("duckdb_extension", name); got != want {
				t.Errorf("%s: %s, want %s", name, got, want)
			}
		}
		if got := d.Of("other_type", "geo"); got != 0 {
			t.Errorf("another type's: %s", got)
		}
		// a rule naming a removed source counts as none (spec 0053 phase 4d): the channel's follow
		// takes the name, so its delay keeps the build; a live source's rule keeps nothing
		gone := testUpstream(t, s, tn, "gone")
		replaced := channel("replaced", 8*time.Hour)
		follow(replaced, store.RuleAuto)
		rule(replaced, "geo", store.UpstreamSource(gone.ID), store.RuleAuto)
		if d, err = s.PlacingDelays(ctx, src); err != nil || d.Of("duckdb_extension", "geo") != 2*time.Hour {
			t.Fatalf("a live source's rule: %v %v", d.Of("duckdb_extension", "geo"), err)
		}
		noErr(t, store.ExecRaw(ctx, s, "UPDATE sources SET removed_at = ? WHERE kind = 'upstream' AND id = ?", now, gone.ID))
		if d, err = s.PlacingDelays(ctx, src); err != nil || d.Of("duckdb_extension", "geo") != 8*time.Hour {
			t.Fatalf("a removed source's rule: %v %v", d.Of("duckdb_extension", "geo"), err)
		}
		if d, err := s.PlacingDelays(ctx, own); err != nil || d.Of("duckdb_extension", "geo") != 5*time.Hour ||
			d.Of("duckdb_extension", "tile") != 0 {
			t.Errorf("the tenant's own source: %v %v", d.Of("duckdb_extension", "geo"), err)
		}
	})
}

// Spec 0053 phase 5b-1 (review): a build's purge racing a placement of it: the release's insert reads
// its build with a shared row lock the purge's update waits for, so exactly one wins in either order
// (the purge refused, the build released; or the tombstone made, the release refused as gone), never
// both, on every engine (a deadlock's victim is retried by the store).
func TestPurgePlacementRace(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		src := store.TenantSource(tn.ID)
		for i := range 6 {
			ver := "1." + string(rune('0'+i))
			b := cppBuild(tn, "geo", ver, string(rune('a'+i)))
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b); err != nil {
					return err
				}
				return tx.SetLanded(ctx, b.ID)
			})
			start := make(chan struct{})
			var purgeErr, placeErr error
			done := make(chan struct{}, 2)
			go func() {
				defer func() { done <- struct{}{} }()
				<-start
				purgeErr = s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, tn.ID, b.ID); return err })
			}()
			go func() {
				defer func() { done <- struct{}{} }()
				<-start
				placeErr = s.InTx(ctx, "", func(tx *store.Tx) error {
					r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "geo", Source: src, PackageVersion: ver,
						Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
					return tx.InsertRelease(ctx, &r, "os:1:t")
				})
			}()
			close(start)
			<-done
			<-done
			released, _ := store.CountRaw(ctx, s, "releases", "build_id = ?", b.ID)
			purged, _ := store.CountRaw(ctx, s, "builds", "id = ? AND purged_at IS NOT NULL", b.ID)
			switch {
			case purgeErr == nil && errors.Is(placeErr, store.ErrBuildGone) && released == 0 && purged == 1:
			case placeErr == nil && errors.Is(purgeErr, store.ErrReleased) && released == 1 && purged == 0:
			default:
				t.Fatalf("%s: purge %v, placement %v: %d releases, purged %d", ver, purgeErr, placeErr, released, purged)
			}
		}
	})
}
