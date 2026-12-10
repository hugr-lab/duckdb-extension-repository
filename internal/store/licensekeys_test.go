package store_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0021: the licence keys recorded per build and source, which builds are live, and removal;
// spec 0033 phase B: a source's live keys are those it recorded on its own live builds, or on its
// newest available version in the catalogue.
func TestLicenseKeys(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, prod := fixture(t, s)
		mirror := store.Channel{TenantID: tn.ID, Name: "mirror", Kind: store.ChannelPassthrough}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &mirror) })
		// the sources: the tenant itself (spec 0053 phase 5a-3) and an upstream
		u1 := store.NewID()
		if err := store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, name, kind, mode, visibility, state, version, "+
			"request_dry_run, created_at, created_by) VALUES (?, 'u1', 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
			u1, false, store.TimeArg(s, s.Now())); err != nil {
			t.Fatal(err)
		}
		rawSource(t, s, u1, "u1")
		ps, us := store.TenantSource(tn.ID), store.UpstreamSource(u1)
		k1 := store.LicenseKey{Kid: "sha256:" + strings.Repeat("1", 64), PEM: "pem-1"}
		k2 := store.LicenseKey{Kid: "sha256:" + strings.Repeat("2", 64), PEM: "pem-2"}
		release := func(ch store.Channel, src, ver, hash string) (store.Build, store.Release) {
			t.Helper()
			b := cppBuild(tn, "tresor", ver, hash)
			b.Source = src
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
			r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: b.Name, Source: src, PackageVersion: b.PackageVersion,
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public}
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.InsertRelease(ctx, &r, "os:1:t"); err != nil {
					return err
				}
				_, err := tx.SetChannelRule(ctx, ch.ID, b.Name, src, store.RuleManual, "os:1:t") // the channel serves it (spec 0031)
				return err
			})
			return b, r
		}
		b1, r1 := release(prod, ps, "1.0", "a")
		b2, _ := release(mirror, us, "1.1", "b") // a passthrough channel: never live for licences
		version := func() int64 {
			t.Helper()
			c, err := s.GetChannel(ctx, "acme", "prod")
			if err != nil {
				t.Fatal(err)
			}
			return c.ReleaseVersion
		}
		record := func(b store.Build, kind, src string, keys ...store.LicenseKey) bool {
			t.Helper()
			var added bool
			inTx(t, s, func(tx *store.Tx) (err error) {
				added, err = tx.RecordLicenseKeys(ctx, b.ID, kind, src, keys)
				return err
			})
			return added
		}
		live := func(src string) string {
			t.Helper()
			var ks []store.LicenseKey
			inTx(t, s, func(tx *store.Tx) (err error) {
				ks, err = tx.LiveLicenseKeys(ctx, tn.ID, pkgtype.DuckDBExtension, "tresor", src)
				return err
			})
			var out []string
			for _, k := range ks {
				out = append(out, k.Kid[7:8]+":"+k.PEM)
			}
			return strings.Join(out, ",")
		}

		// recorded once per (build, kid, source); a new record bumps the channels holding the build
		v := version()
		if !record(b1, store.KeySourceTenant, tn.ID, k1, k2) || version() != v+1 {
			t.Fatal("the first record")
		}
		if record(b1, store.KeySourceTenant, tn.ID, k1) || version() != v+1 {
			t.Fatal("a record again")
		}
		if !record(b1, store.KeySourceUpstream, u1, k1) || !record(b2, store.KeySourceUpstream, u1, k2) {
			t.Fatal("another source's record")
		}
		if record(b1, store.KeySourceUpstream, u1) {
			t.Fatal("no keys recorded something")
		}

		// live: the tenant's own build released in a signed channel, an upstream's in the catalogue (spec
		// 0053 phase 4d, post-PR review: its bytes are the source's); u1's k1 is on the tenant's build,
		// and its own build is in a passthrough channel only
		if got := live(ps); got != "1:pem-1,2:pem-2" {
			t.Fatalf("the tenant's live keys: %q", got)
		}
		if got := live(us); got != "2:pem-2" {
			t.Fatalf("u1's live keys: %q", got)
		}
		// a channel that serves the name from another source does not make the build live, nor does a
		// newer version in the catalogue
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetChannelRule(ctx, prod.ID, "tresor", us, store.RuleManual, "os:1:t")
			return err
		})
		b3 := cppBuild(tn, "tresor", "2.0", "c") // the tenant's newer version, without keys
		b3.Source = ps
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b3.Source), &b3) })
		if got := live(ps); got != "" {
			t.Fatalf("live keys of a source the channel does not serve, its newest version declaring none: %q", got)
		}
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetChannelRule(ctx, prod.ID, "tresor", ps, store.RuleManual, "os:1:t")
			return err
		})
		// spec 0035: the listing is LiveLicenseKeys of every entry, each with its builds; u1's record of
		// k1 on the tenant's build counts for neither
		keys := func(name, source string) string {
			t.Helper()
			ks, err := s.TenantLicenseKeys(ctx, tn.ID, pkgtype.DuckDBExtension, name, source)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, k := range ks {
				var srcs []string
				for _, src := range k.Sources {
					srcs = append(srcs, fmt.Sprintf("%s:%s=%d", src.Kind, src.Name, src.Builds))
					if src.Source != ps && src.Source != us {
						t.Errorf("an entry's source: %+v", src)
					}
				}
				out = append(out, k.Name+"/"+k.Kid[7:8]+" "+strings.Join(srcs, ","))
			}
			return strings.Join(out, "; ")
		}
		if got := keys("", ""); got != "tresor/1 tenant:acme=1; tresor/2 tenant:acme=1,upstream:u1=1" {
			t.Fatalf("tenant keys: %q", got)
		}
		if got := keys("", us); got != "tresor/2 upstream:u1=1" {
			t.Fatalf("u1's keys: %q", got)
		}
		if got := keys("other", ""); got != "" {
			t.Fatalf("another name's keys: %q", got)
		}
		kids, err := s.BuildKids(ctx, prod.ID)
		if err != nil || len(kids) != 1 || fmt.Sprint(kids[b1.ID]) != "["+k1.Kid+" "+k2.Kid+"]" {
			t.Fatalf("the channel's kids: %v %v", kids, err)
		}

		// a yanked release, then a blocked body, is not live
		inTx(t, s, func(tx *store.Tx) error { return tx.SetReleaseState(ctx, &r1, store.ReleaseYanked, "os:1:t") })
		if got := live(ps); got != "" {
			t.Fatalf("a yanked release's keys: %q", got)
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.SetReleaseState(ctx, &r1, store.ReleaseDeprecated, "os:1:t") })
		if got := live(ps); got == "" {
			t.Fatal("a deprecated release is live")
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertBlock(ctx, &store.Block{TenantID: tn.ID, BodyHash: b1.BodyHash, Reason: "CVE", CreatedBy: "os:1:t"})
		})
		if got := live(ps); got != "" {
			t.Fatalf("a blocked body's keys: %q", got)
		}

		// a source that is gone records nothing, and its keys count for nothing
		if record(b1, store.KeySourceUpstream, "gone", k2) || record(b1, store.KeySourceTenant, "gone", k2) {
			t.Fatal("a missing source recorded keys")
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at) "+
			"VALUES (?, ?, 'pem-3', 'upstream', 'gone', ?)", b1.ID, "sha256:"+strings.Repeat("3", 64), store.TimeArg(s, s.Now())); err != nil {
			t.Fatal(err)
		}
		if kids, _ := s.BuildKids(ctx, prod.ID); len(kids[b1.ID]) != 2 {
			t.Fatalf("an orphan key counts: %v", kids)
		}

		// dropping a source's records (a tenant's: its deletion) drops what it brought, and bumps the
		// channels; u1's record of k1 on the tenant's build is not the build's own source's, so the
		// channel carries none (spec 0035)
		v = version()
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteLicenseKeysOf(ctx, store.KeySourceTenant, tn.ID) })
		if kids, _ := s.BuildKids(ctx, prod.ID); len(kids[b1.ID]) != 0 || version() != v+1 {
			t.Fatalf("after dropping the tenant's: %v", kids)
		}
		if n, err := store.CountRaw(ctx, s, "build_license_keys", "build_id = ? AND source_id = ?", b1.ID, u1); err != nil || n != 1 {
			t.Fatalf("u1's record stays: %d %v", n, err)
		}
	})
}
