package release_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-1: the trim takes upstream sources only. A tenant source's landed builds stay
// (until purged), however many versions. An upstream's landed build is unlanded when no cell of it
// holds the body, no channel's delay keeps it (only a channel that would place it by itself: an
// automatic rule naming the upstream, not a manual one) and it is not of the catalogue.keep_landed
// newest versions of its (type, name, platform, slot) in the upstream's order (by arrival, not by
// the versions' strings; a held body's version is newer); per source, so two tenants' upstreams
// sharing a name each keep their own; a taken-back one is unlanded whatever; a release keeps its
// build landed.
func TestTrimLanded(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		clock := t0
		en.st.Now = func() time.Time { return clock }
		var a, b store.Tenant
		for _, tn := range []*store.Tenant{&a, &b} {
			tn.Name = map[*store.Tenant]string{&a: "alpha", &b: "beta"}[tn]
			must(t, func() error { return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateTenant(ctx, tn) }) })
		}
		upstream := func(tn store.Tenant) string {
			u := store.Upstream{TenantID: tn.ID, Name: "core", Kind: store.UpstreamRepo, Prefix: "https://core.example/" + tn.Name,
				Mode: store.ModeMirror, FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
			})
			return store.UpstreamSource(u.ID)
		}
		ua, ub := upstream(a), upstream(b)
		landed := func(tn store.Tenant, source, name, ver, body string) store.Build {
			t.Helper()
			clock = clock.Add(time.Second) // arrivals in order
			bd := store.Build{Source: source, Name: name, PackageVersion: ver, Platform: "linux_amd64", ABI: store.ABICPP, DuckDBVersion: "v2.0.0",
				BodyHash: strings.Repeat(body, 64), Origin: store.OriginUpstream, CreatedBy: "os:1:t", Checked: true}
			if !strings.HasPrefix(source, store.SourceUpstreamPrefix) {
				bd.Origin = store.OriginPublication
			}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					if err := tx.FindOrInsertBuild(ctx, tn.ID, &bd); err != nil {
						return err
					}
					return tx.SetLanded(ctx, bd.ID)
				})
			})
			return bd
		}
		// the tenant's own: three versions, every one stays
		for i, v := range []string{"1.0", "2.0", "3.0"} {
			landed(a, store.TenantSource(a.ID), "geo", v, string(rune('1'+i)))
		}
		// geo: by arrival 3.0, 1.0, 2.0 (no cell): 2.0 is the newest; 1.0 released stays landed
		g3, g1, g2 := landed(a, ua, "geo", "3.0", "a"), landed(a, ua, "geo", "1.0", "b"), landed(a, ua, "geo", "2.0", "c")
		// tile: 0.1's body its cell's, 0.2 arrived later
		t1, t2 := landed(a, ua, "tile", "0.1", "d"), landed(a, ua, "tile", "0.2", "e")
		// json: 1.0 within the delay of a channel whose automatic rule names the upstream
		j1, j2 := landed(a, ua, "json", "1.0", "f"), landed(a, ua, "json", "2.0", "g")
		// pg: taken back, unlanded though the newest
		p1 := landed(a, ua, "pg", "1.0", "h")
		// beta's upstream: its own geo, its own newest
		b1, b2 := landed(b, ub, "geo", "1.0", "b"), landed(b, ub, "geo", "2.0", "c")
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "INSERT INTO upstream_cells (upstream_id, duckdb_version, platform, name, outcome, fetched_at, body_hash) "+
				"VALUES (?, 'v2.0.0', 'linux_amd64', 'tile', 'landed', ?, ?)", strings.TrimPrefix(ua, store.SourceUpstreamPrefix), store.TimeArg(en.st, t0),
				t1.BodyHash)
		})
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE builds SET withdrawn_at = ? WHERE id = ?", store.TimeArg(en.st, t0), p1.ID)
		})
		channel := func(name string, hold time.Duration) store.Channel {
			c := store.Channel{TenantID: a.ID, Name: name, Kind: store.ChannelSigned}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateChannel(ctx, &c) })
			})
			must(t, func() error {
				return store.ExecRaw(ctx, en.st, "UPDATE channels SET hold_seconds = ? WHERE id = ?", int64(hold/time.Second), c.ID)
			})
			return c
		}
		rule := func(c store.Channel, name, mode string) {
			must(t, func() error {
				return store.ExecRaw(ctx, en.st, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, ?, ?, ?, 'os:1:t', ?)",
					c.ID, name, ua, mode, store.TimeArg(en.st, t0))
			})
		}
		prod, staging := channel("prod", time.Hour), channel("staging", 10*time.Hour)
		rule(prod, "json", store.RuleAuto)
		rule(staging, "geo", store.RuleManual) // a manual rule's delay keeps nothing
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				r := store.Release{TenantID: a.ID, ChannelID: prod.ID, BuildID: g1.ID, Name: "geo", Source: ua, PackageVersion: "1.0",
					Platform: g1.Platform, Slot: g1.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
				return tx.InsertRelease(ctx, &r, "os:1:t")
			})
		})
		isLanded := func(bd store.Build) bool {
			t.Helper()
			n, err := store.CountRaw(ctx, en.st, "builds", "id = ? AND landed = ?", bd.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			return n == 1
		}
		en.rel.KeepLanded = 1
		clock = t0.Add(30 * time.Minute)
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 4 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		for bd, want := range map[*store.Build]bool{&g3: false, &g1: true, &g2: true, &t1: true, &t2: false, &j1: true, &j2: true, &p1: false,
			&b1: false, &b2: true} {
			if got := isLanded(*bd); got != want {
				t.Errorf("%s %s %s landed %v, want %v", bd.Source, bd.Name, bd.PackageVersion, got, want)
			}
		}
		if n, _ := store.CountRaw(ctx, en.st, "builds", "source = ? AND landed = ?", store.TenantSource(a.ID), true); n != 3 {
			t.Errorf("the tenant's own landed: %d", n)
		}
		// the delay over, json 1.0 goes; the released geo 1.0 stays landed
		clock = t0.Add(2 * time.Hour)
		if n, err := en.rel.TrimLanded(ctx); err != nil || n != 1 || isLanded(j1) || !isLanded(g1) {
			t.Fatalf("trimmed after the delay: %d %v", n, err)
		}
	})
}
