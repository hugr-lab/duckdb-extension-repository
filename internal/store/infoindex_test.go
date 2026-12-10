package store_test

import (
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0060 (spec 0050 phase 2) on a level-59 database: a channel made before counts from 0,
// the table arrives empty, and the level an older replica needs does not move.
func TestMigrationInfoVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 59); err != nil {
			t.Fatal(err)
		}
		tn := store.Tenant{ID: store.NewID()}
		if err := store.ExecRaw(ctx, s, "INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)",
			tn.ID, store.TimeArg(s, time.Now())); err != nil {
			t.Fatal(err)
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO channels (id, tenant_id, name, kind, created_at, version, package_type) "+
			"VALUES ('c1', ?, 'prod', 'signed', ?, 1, 'duckdb_extension')", tn.ID, store.TimeArg(s, time.Now())); err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 60 AND min_reader = 58"); err != nil || n != 1 {
			t.Fatalf("migration 0060 needs no newer reader: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "channel_info_names", "1 = 1"); err != nil || n != 0 {
			t.Fatalf("channel_info_names: %d %v", n, err)
		}
		if c, err := s.GetChannel(ctx, "acme", "prod"); err != nil || c.InfoVersion != 0 {
			t.Fatalf("a channel from before: %+v %v", c, err)
		}
	})
}

// Spec 0050: what moves a channel's index without a release moves channels.info_version and marks
// the name, in every signed channel of the package's type whose rule of the name or release of it
// names the entry's source (spec 0053 phase 5b-5: of any tenant; a follow alone is no clause), and
// moves no other counter: an entry's metadata.
func TestInfoVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		beta := store.Channel{TenantID: tn.ID, Name: "beta", Kind: store.ChannelSigned}
		mirror := store.Channel{TenantID: tn.ID, Name: "mirror", Kind: store.ChannelPassthrough}
		own := store.TenantSource(tn.ID)
		// another tenant's channels: one rules tresor from acme's source (no release), one holds a
		// release of it (no rule), one takes nothing of it
		globex := store.Tenant{Name: "globex", DisplayName: "Globex"}
		gx, gy, gz := store.Channel{Name: "gx", Kind: store.ChannelSigned}, store.Channel{Name: "gy", Kind: store.ChannelSigned},
			store.Channel{Name: "gz", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.CreateChannel(ctx, &beta); err != nil {
				return err
			}
			if err := tx.CreateChannel(ctx, &mirror); err != nil {
				return err
			}
			if err := tx.CreateTenant(ctx, &globex); err != nil {
				return err
			}
			gx.TenantID, gy.TenantID, gz.TenantID = globex.ID, globex.ID, globex.ID
			for _, c := range []*store.Channel{&gx, &gy, &gz} {
				if err := tx.CreateChannel(ctx, c); err != nil {
					return err
				}
			}
			b := cppBuild(tn, "tresor", "1.0", "7")
			if err := tx.FindOrInsertBuild(ctx, tn.ID, &b); err != nil {
				return err
			}
			r := store.Release{TenantID: globex.ID, ChannelID: gz.ID, BuildID: b.ID, Name: b.Name, Source: b.Source, PackageVersion: b.PackageVersion,
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Private}
			return tx.InsertRelease(ctx, &r, "os:1:t")
		})
		rule := func(c store.Channel, name string) {
			t.Helper()
			noErr(t, store.ExecRaw(ctx, s, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, ?, ?, 'manual', 'os:1:t', ?)",
				c.ID, name, own, store.TimeArg(s, time.Now())))
		}
		for _, c := range []store.Channel{ch, beta, mirror} {
			rule(c, "tresor")
			rule(c, "acl")
		}
		rule(gx, "tresor")
		at := func(name string) store.Channel {
			t.Helper()
			c, err := s.GetChannel(ctx, "acme", name)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		// since reads the names marked in a channel after a count, and checks that the channel's
		// other counters stand
		since := func(name string, after int64) []string {
			t.Helper()
			c := at(name)
			if c.Version != ch.Version && name == "prod" || c.ReleaseVersion != 0 {
				t.Fatalf("%s: a counter of the snapshot moved: %+v", name, c)
			}
			names, err := s.InfoNamesSince(ctx, c.ID, after)
			if err != nil {
				t.Fatal(err)
			}
			return names
		}
		step := func(what string, want []string, fn func(tx *store.Tx) error) {
			t.Helper()
			before := at("prod").InfoVersion
			inTx(t, s, fn)
			after := at("prod").InfoVersion
			if (after > before) != (len(want) > 0) {
				t.Fatalf("%s: info_version %d -> %d", what, before, after)
			}
			for _, name := range []string{"prod", "beta"} {
				// the names marked at the channel's last count: one statement marks them all at one
				if got := since(name, at(name).InfoVersion-1); len(want) > 0 && !slices.Equal(got, want) {
					t.Fatalf("%s: %s marks %v, want %v", what, name, got, want)
				}
			}
			if a, b := at("prod").InfoVersion, at("beta").InfoVersion; a != b {
				t.Fatalf("%s: prod counts %d, beta %d", what, a, b)
			}
			if c := at("mirror"); c.InfoVersion != 0 { // a passthrough channel serves no index
				t.Fatalf("%s: the passthrough channel: %+v", what, c)
			}
		}

		meta := store.EntryMeta{PackageType: pkgtype.DuckDBExtension, Source: store.TenantSource(tn.ID), Name: "tresor",
			Summary: "A vault", SetBy: "os:1:t", SetAt: time.Now().UTC().Truncate(time.Microsecond)}
		step("an entry's metadata", []string{"tresor"}, func(tx *store.Tx) error { return tx.PutEntryMeta(ctx, tn.ID, meta) })
		// another tenant's channels that rule the name from the source, or hold a release of it, are
		// marked; one that takes nothing of it is not
		marked := func(name string, want int64, names ...string) {
			t.Helper()
			c, err := s.GetChannel(ctx, "globex", name)
			if err != nil || c.InfoVersion != want {
				t.Fatalf("another tenant's %s: %+v %v", name, c, err)
			}
			if got, err := s.InfoNamesSince(ctx, c.ID, 0); err != nil || !slices.Equal(got, names) {
				t.Fatalf("%s's marks: %v %v", name, got, err)
			}
		}
		marked("gx", 1, "tresor")
		marked("gz", 1, "tresor")
		marked("gy", 0)
		step("a name marked alone", []string{"acl"}, func(tx *store.Tx) error {
			return tx.TouchInfoName(ctx, pkgtype.DuckDBExtension, own, "acl")
		})
		marked("gx", 1, "tresor") // no rule, no release of acl there
		marked("gz", 1, "tresor")
		// another source's name: no channel takes it
		step("another source's name", nil, func(tx *store.Tx) error {
			return tx.TouchInfoName(ctx, pkgtype.DuckDBExtension, store.UpstreamSource(store.NewID()), "acl")
		})
		for _, name := range []string{"prod", "beta"} {
			if got := since(name, 0); !slices.Equal(got, []string{"acl", "tresor"}) {
				t.Fatalf("every name marked in %s: %v", name, got)
			}
		}
		// a channel made after a change has no mark, and counts from the next one
		late := store.Channel{TenantID: tn.ID, Name: "late", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &late) })
		if got := since("late", -1); len(got) != 0 || at("late").InfoVersion != 0 {
			t.Fatalf("a new channel: %v", got)
		}
		step("a name of a type no channel serves", nil, func(tx *store.Tx) error {
			return tx.TouchInfoName(ctx, "other_type", own, "tresor")
		})

		// a release does not move it, and a metadata write moves no counter of the snapshot (since)
		inTx(t, s, func(tx *store.Tx) error { return tx.BumpReleaseVersion(ctx, beta.ID) })
		if c := at("beta"); c.ReleaseVersion != 1 || c.InfoVersion != at("prod").InfoVersion {
			t.Fatalf("a release moved the index's count: %+v", c)
		}
	})
}

// Spec 0050: two replicas marking at once lose no mark. Each change counts every signed channel of
// the type once, under the channels' row locks, so the counts are strictly increasing and a name's
// mark is the count of the last change that touched it.
func TestInfoVersionConcurrent(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		stores := e.Fresh(t, 2)
		if err := stores[0].Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		tn, ch := fixture(t, stores[0])
		const rounds = 21
		// spec 0053 phase 5b-5: the channel rules each name marked from the source
		ruled := map[string]bool{}
		for w := range stores {
			for i := range rounds {
				ruled[[]string{"shared", "own" + strconv.Itoa(w), "n" + strconv.Itoa(w) + "x" + strconv.Itoa(i)}[i%3]] = true
			}
		}
		for name := range ruled {
			noErr(t, store.ExecRaw(ctx, stores[0], "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, ?, ?, 'manual', 'os:1:t', ?)",
				ch.ID, name, store.TenantSource(tn.ID), store.TimeArg(stores[0], time.Now())))
		}
		type seen struct {
			version int64
			names   []string
		}
		var mu sync.Mutex
		var all []seen
		var wg sync.WaitGroup
		for w, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range rounds {
					// a name both replicas mark, the replica's own, and one of this change alone, in turn
					names := []string{[]string{"shared", "own" + strconv.Itoa(w), "n" + strconv.Itoa(w) + "x" + strconv.Itoa(i)}[i%3]}
					var at int64
					err := s.InTx(ctx, "", func(tx *store.Tx) error {
						if err := tx.TouchInfoName(ctx, pkgtype.DuckDBExtension, store.TenantSource(tn.ID), names[0]); err != nil {
							return err
						}
						c, err := tx.GetChannel(ctx, "acme", "prod")
						at = c.InfoVersion
						return err
					})
					if err != nil {
						t.Errorf("replica %d, change %d: %v", w, i, err)
						return
					}
					mu.Lock()
					all = append(all, seen{at, names})
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		want := map[string]int64{}
		counts := map[int64]bool{}
		for _, x := range all {
			if counts[x.version] || x.version < 1 || x.version > 2*rounds {
				t.Fatalf("two changes at the count %d, or one outside 1..%d", x.version, 2*rounds)
			}
			counts[x.version] = true
			for _, n := range x.names {
				want[n] = max(want[n], x.version)
			}
		}
		c, err := stores[0].GetChannel(ctx, "acme", "prod")
		if err != nil || c.InfoVersion != 2*rounds {
			t.Fatalf("the channel after %d changes: %+v %v", 2*rounds, c, err)
		}
		for name, v := range want {
			at, err := stores[1].InfoNamesSince(ctx, ch.ID, v-1)
			before, err2 := stores[1].InfoNamesSince(ctx, ch.ID, v)
			if err != nil || err2 != nil || !slices.Contains(at, name) || slices.Contains(before, name) {
				t.Fatalf("%s is not marked at %d: %v %v", name, v, err, err2)
			}
		}
	})
}
