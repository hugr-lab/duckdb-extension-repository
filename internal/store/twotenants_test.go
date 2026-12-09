package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5a-4: the catalogue is the server's, so two tenants whose sources hold one body each
// have a build of it; every statement touching builds keeps them apart, by class. A read by hash or
// id reads the builds of the reading tenant's sources only; a build's tenant in a predicate is the
// reading tenant's (a rule, a follow, a block, a purged slot, a live key); a write names its tenant (a
// build's arrival, a release, an entry's metadata); the collector and the trim are server-wide. A removed upstream's builds stay its tenant's (the tenant still reads and purges
// them; nothing arrives from it), and an upstream's name is unique among its tenant's live upstreams
// (until 5b).
func TestTwoTenantsOneBody(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return now }
		a, aProd := fixture(t, s)
		b := store.Tenant{Name: "beta", DisplayName: "Beta"}
		bProd := store.Channel{Name: "prod", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.CreateTenant(ctx, &b); err != nil {
				return err
			}
			bProd.TenantID = b.ID
			return tx.CreateChannel(ctx, &bProd)
		})
		ua, ub := testUpstream(t, s, a, "ua"), testUpstream(t, s, b, "ub")
		srcA, srcB, srcUA, srcUB := store.TenantSource(a.ID), store.TenantSource(b.ID), store.UpstreamSource(ua.ID), store.UpstreamSource(ub.ID)
		const typ = "duckdb_extension"
		x, y := strings.Repeat("x", 64), strings.Repeat("e", 64)
		build := func(tn store.Tenant, src, name, ver, body, by string) store.Build {
			t.Helper()
			bd := store.Build{Source: src, Name: name, PackageVersion: ver, Platform: "linux_amd64", ABI: store.ABICPP, DuckDBVersion: "v2.0.0",
				BodyHash: body, Origin: store.OriginPublication, CreatedBy: by, Checked: true}
			if strings.HasPrefix(src, store.SourceUpstreamPrefix) {
				bd.Origin = store.OriginUpstream
			}
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &bd) })
			return bd
		}
		ga, gb := build(a, srcA, "geo", "1.0", x, "publisher:acme"), build(b, srcB, "geo", "1.0", x, "publisher:beta")
		gua, gub := build(a, srcUA, "geo", "1.0", x, "upstream"), build(b, srcUB, "geo", "1.0", x, "upstream")
		build(a, srcA, "tile", "1.0", y, "publisher:acme")
		build(b, srcB, "tile", "1.0", y, "publisher:beta")
		if n, _ := store.CountRaw(ctx, s, "builds", "body_hash = ?", x); n != 4 {
			t.Fatalf("one body, four builds: %d", n)
		}

		// a read by hash or id: the reading tenant's sources only
		if _, ok, err := s.BuildOf(ctx, a.ID, typ, srcB, "geo", x); err != nil || ok {
			t.Errorf("another tenant's build by its source: %v %v", ok, err)
		}
		if got, ok, err := s.BuildOf(ctx, a.ID, typ, srcA, "geo", x); err != nil || !ok || got.ID != ga.ID {
			t.Errorf("the tenant's own: %+v %v %v", got, ok, err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.DeleteEntry(ctx, a.ID, gb.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another tenant's entry purged: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			// the body's other sources are another tenant's: the tenant's publication documents its own
			if ok, err := tx.PublishedBy(ctx, a.ID, typ, "tile", y, "publisher:acme"); err != nil || !ok {
				t.Errorf("published by the tenant, beside another tenant's build of the body: %v %v", ok, err)
			}
			if ok, err := tx.PublishedBy(ctx, a.ID, typ, "tile", y, "publisher:beta"); err != nil || ok {
				t.Errorf("another tenant's publication: %v %v", ok, err)
			}
			return nil
		})
		if bs, err := s.UpstreamBuilds(ctx, a.ID, ub.ID); err != nil || len(bs) != 0 {
			t.Errorf("another tenant's upstream's builds: %v %v", bs, err)
		}
		if bs, err := s.UpstreamBuilds(ctx, a.ID, ua.ID); err != nil || len(bs) != 1 {
			t.Errorf("the tenant's upstream's builds: %v %v", bs, err)
		}
		old := now.Add(-time.Hour)
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET used_at = ? WHERE id = ?", store.TimeArg(s, old), gb.ID))
		inTx(t, s, func(tx *store.Tx) error {
			ok, err := tx.TouchBuild(ctx, a.ID, typ, "geo", x)
			if err == nil && !ok {
				err = errors.New("nothing touched")
			}
			return err
		})
		if n, _ := store.CountRaw(ctx, s, "builds", "id = ? AND used_at = ?", gb.ID, store.TimeArg(s, old)); n != 1 {
			t.Error("a touch reached another tenant's build")
		}
		if ok, err := s.EntryExists(ctx, a.ID, typ, srcB, "geo"); err != nil || ok {
			t.Errorf("another tenant's entry exists: %v %v", ok, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, b.ID, store.EntryMeta{PackageType: typ, Source: srcB, Name: "geo", Summary: "B's", SetBy: "os:1:t", SetAt: now})
		})
		if _, ok, err := s.EntryMeta(ctx, a.ID, typ, srcB, "geo"); err != nil || ok {
			t.Errorf("another tenant's entry's metadata: %v %v", ok, err)
		}
		if ms, err := s.EntryMetas(ctx, a.ID, typ); err != nil || len(ms) != 0 {
			t.Errorf("the tenant's entries' metadata: %v %v", ms, err)
		}
		if vs, err := s.SourceVersions(ctx, a.ID, typ); err != nil || len(vs) != 3 || vs[[2]string{srcB, "geo"}] != nil {
			t.Errorf("the tenant's catalogue: %v %v", vs, err)
		}
		// spec 0053 phase 5b-1: a take-back marks its source's builds only, never another source's build
		// of the body (the service resolves the source the caller may take back)
		inTx(t, s, func(tx *store.Tx) error {
			res, err := tx.TakeBack(ctx, srcA, typ, "geo", "1.0", "CVE", "server:ops|root", store.WrittenByServer)
			if err == nil && (len(res.Builds) != 1 || res.Builds[0].ID != ga.ID || len(res.Rows) != 2) {
				t.Errorf("taken back: %+v", res)
			}
			return err
		})
		if n, _ := store.CountRaw(ctx, s, "builds", "withdrawn_at IS NOT NULL"); n != 1 {
			t.Errorf("taken-back builds: %d", n)
		}
		// another source's build of the body still arrives; the taken-back source's does not
		other := store.Build{Source: srcB, Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: x, Origin: store.OriginPublication, CreatedBy: "publisher:beta", Checked: true}
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, b.ID, &other) })
		other.Source, other.ID = srcA, ""
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, a.ID, &other) }); !errors.Is(err, store.ErrWithdrawn) {
			t.Errorf("the taken-back source's body again: %v", err)
		}

		// a build's tenant in a predicate is the reading tenant: a live licence key, a block
		kid := "sha256:" + strings.Repeat("9", 64)
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.RecordLicenseKeys(ctx, gub.ID, store.KeySourceUpstream, ub.ID, []store.LicenseKey{{Kid: kid, PEM: "pem"}})
			return err
		})
		live := func(tenant, source string) int {
			t.Helper()
			var n int
			inTx(t, s, func(tx *store.Tx) error {
				ks, err := tx.LiveLicenseKeys(ctx, tenant, typ, "geo", source)
				n = len(ks)
				return err
			})
			return n
		}
		if live(b.ID, srcUB) != 1 || live(a.ID, srcUB) != 0 {
			t.Errorf("a live key: in its tenant %d, in another %d", live(b.ID, srcUB), live(a.ID, srcUB))
		}
		if ks, err := s.TenantLicenseKeys(ctx, a.ID, typ, "", ""); err != nil || len(ks) != 0 {
			t.Errorf("another tenant's keys: %+v %v", ks, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertBlock(ctx, &store.Block{TenantID: a.ID, BodyHash: x, Reason: "CVE", CreatedAt: now, CreatedBy: "os:1:t"})
		})
		blocked, err := s.BlockedBuilds(ctx, a.ID, "")
		if err != nil || len(blocked[x]) != 2 {
			t.Errorf("the tenant's blocked builds: %+v %v", blocked, err)
		}
		for _, bb := range blocked[x] {
			if bb.Source != srcA && bb.Source != srcUA {
				t.Errorf("another tenant's build listed as blocked: %+v", bb)
			}
		}
		// a rule or a follow naming another tenant's source is never due for its builds, nor offers them
		for _, q := range [][]any{
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'geo', ?, 'auto', 'os:1:t', ?)",
				bProd.ID, srcA, store.TimeArg(s, now)},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'tile', ?, 'auto', 'os:1:t', ?)",
				bProd.ID, srcB, store.TimeArg(s, now)},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)",
				bProd.ID, srcUA, store.TimeArg(s, now)},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)",
				aProd.ID, srcUA, store.TimeArg(s, now)},
		} {
			noErr(t, store.ExecRaw(ctx, s, q[0].(string), q[1:]...))
		}
		rules, err := s.DueRules(ctx, false)
		if err != nil || len(rules) != 1 || rules[0].Source != srcB {
			t.Errorf("due rules: %+v %v", rules, err)
		}
		follows, err := s.DueFollows(ctx, false)
		if err != nil || len(follows) != 1 || follows[0].ChannelID != aProd.ID {
			t.Errorf("due follows: %+v %v", follows, err)
		}
		if offers, err := s.FollowOffers(ctx, b.ID, typ, bProd.ID, nil); err != nil || len(offers) != 0 {
			t.Errorf("another tenant's upstream's builds offered: %+v %v", offers, err)
		}
		// the block is the reading tenant's: its own upstream's build is blocked in it, not elsewhere
		if offers, err := s.FollowOffers(ctx, a.ID, typ, aProd.ID, nil); err != nil || len(offers) != 0 {
			t.Errorf("a body the tenant blocked offered: %+v %v", offers, err)
		}

		// a write names the tenant it is made in: a build arriving in another tenant than its source's, a
		// release in a channel of another tenant than its build's source's, and an entry's metadata of
		// another tenant's source are refused (the store's checks, a build naming no tenant)
		stray := store.Build{Source: srcB, Name: "geo", PackageVersion: "1.1", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("7", 64), Origin: store.OriginPublication, CreatedBy: "publisher:acme"}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, a.ID, &stray) }); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("a build of another tenant's source arriving in the tenant: %v", err)
		}
		release := func(ch store.Channel, bd store.Build) error {
			r := store.Release{TenantID: ch.TenantID, ChannelID: ch.ID, BuildID: bd.ID, Name: bd.Name, Source: bd.Source,
				PackageVersion: bd.PackageVersion, Platform: bd.Platform, Slot: bd.Slot(), State: store.ReleaseActive, Visibility: store.Public}
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertRelease(ctx, &r, "os:1:t") })
		}
		if err := release(bProd, gua); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("a release in a channel of B of A's upstream's build: %v", err)
		}
		if err := release(bProd, gub); err != nil {
			t.Errorf("a release in B's channel of B's upstream's build: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, a.ID, store.EntryMeta{PackageType: typ, Source: srcB, Name: "geo", Summary: "A wrote", SetBy: "os:1:t", SetAt: now})
		}); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("an entry's metadata of another tenant's source written: %v", err)
		}
		if m, ok, err := s.EntryMeta(ctx, b.ID, typ, srcB, "geo"); err != nil || !ok || m.Summary != "B's" {
			t.Errorf("B's entry's metadata after A's write: %+v %v %v", m, ok, err)
		}

		// the collector is server-wide: every tenant's dead builds
		if ids, err := s.DeadBuilds(ctx, now.Add(time.Hour), "", 100); err != nil || len(ids) != 4 || slices.Contains(ids, ga.ID) || slices.Contains(ids, gub.ID) {
			t.Errorf("dead builds, the withdrawn one kept: %v %v", ids, err)
		}

		// a removed upstream: its row stays its tenant's, so the tenant reads and purges its builds,
		// and nothing arrives from it; its name is free for a new upstream of the tenant; another
		// tenant's upstreams have names of their own (until 5b)
		addUpstream := func(tn store.Tenant, name string) error {
			u := store.Upstream{TenantID: tn.ID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://" + name + ".example",
				Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager,
				Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "*"}}}
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		}
		if err := addUpstream(a, "ua"); !errors.Is(err, store.ErrExists) {
			t.Errorf("a second live upstream of one name in the tenant: %v", err)
		}
		if err := addUpstream(b, "ua"); err != nil {
			t.Errorf("an upstream named as another tenant's: %v", err)
		}
		removeUpstream(t, s, ua)
		if n, err := store.CountRaw(ctx, s, "sources", "kind = 'upstream' AND id = ? AND tenant_id = ? AND removed_at IS NOT NULL", ua.ID, a.ID); err != nil || n != 1 {
			t.Errorf("a removed upstream's source: %d %v", n, err)
		}
		if _, ok, err := s.BuildOf(ctx, a.ID, typ, srcUA, "geo", x); err != nil || !ok {
			t.Errorf("a removed upstream's build, read by its tenant: %v %v", ok, err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.DeleteEntry(ctx, b.ID, gua.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another tenant purged a removed upstream's build: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.DeleteEntry(ctx, a.ID, gua.ID); return err })
		again := store.Build{Source: srcUA, Name: "geo", PackageVersion: "2.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("2", 64), Origin: store.OriginUpstream, CreatedBy: "upstream"}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, a.ID, &again) }); !errors.Is(err, store.ErrSourceGone) {
			t.Errorf("an arrival from a removed upstream: %v", err)
		}
		if err := addUpstream(a, "ua"); err != nil {
			t.Errorf("a removed upstream's name taken again: %v", err)
		}
	})
}
