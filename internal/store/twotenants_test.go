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

// Spec 0053 phase 5b-5: one catalogue read by two tenants. Two tenants whose own sources and upstreams
// hold one body: every read class sees both tenants' sources, whichever tenant reads (the reading
// tenant's channels, blocks and releases its parameter: a rule, a follow, a block, a purged slot, a
// live key); every write class keeps to the writing tenant's own source (phase 5b-6: a build's
// arrival, an entry's metadata, a purge; an upstream's are the server's, tenantID ""), and a release
// takes any source's build, an upstream's of no tenant's; sources resolve and are named server-wide,
// an upstream's name unique among live upstreams; the collector and the trim are server-wide.
// Mutation-checked per filter (phase 5b-5): each read's assertion fails with the tenant's filter put
// back, each write's without it.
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
		serveVersion(t, s, aProd.ID, "v2.0.0") // the builds' (spec 0053 phase 5b-6: a due look's servable builds)
		serveVersion(t, s, bProd.ID, "v2.0.0")
		ua, ub := testUpstream(t, s, a, "ua"), testUpstream(t, s, b, "ub")
		srcA, srcB, srcUA, srcUB := store.TenantSource(a.ID), store.TenantSource(b.ID), store.UpstreamSource(ua.ID), store.UpstreamSource(ub.ID)
		const typ = "duckdb_extension"
		x, y := strings.Repeat("x", 64), strings.Repeat("e", 64)
		build := func(tn store.Tenant, src, name, ver, body, by string) store.Build {
			t.Helper()
			bd := store.Build{Source: src, Name: name, PackageVersion: ver, Platform: "linux_amd64", ABI: store.ABICPP, DuckDBVersion: "v2.0.0",
				BodyHash: body, Origin: store.OriginPublication, CreatedBy: by, Checked: true, Visibility: store.Public}
			writer := tn.ID
			if strings.HasPrefix(src, store.SourceUpstreamPrefix) {
				bd.Origin, writer = store.OriginUpstream, "" // an upstream's intake names no tenant (spec 0053 phase 5b-6)
			}
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, writer, &bd) })
			return bd
		}
		ga, gb := build(a, srcA, "geo", "1.0", x, "publisher:acme"), build(b, srcB, "geo", "1.0", x, "publisher:beta")
		gua, gub := build(a, srcUA, "geo", "1.0", x, "upstream"), build(b, srcUB, "geo", "1.0", x, "upstream")
		ta, tb := build(a, srcA, "tile", "1.0", y, "publisher:acme"), build(b, srcB, "tile", "1.0", y, "publisher:beta")
		if n, _ := store.CountRaw(ctx, s, "builds", "body_hash = ?", x); n != 4 {
			t.Fatalf("one body, four builds: %d", n)
		}

		// resolution and labels: server-wide
		for label, want := range map[string]string{"tenant:acme": srcA, "tenant:beta": srcB, "upstream:ua": srcUA, "upstream:ub": srcUB,
			"upstream-id:" + ub.ID: srcUB} {
			if got, err := s.ResolveSource(ctx, label); err != nil || got != want {
				t.Errorf("resolve %s: %q %v", label, got, err)
			}
		}
		if labels, err := s.SourceLabelsOf(ctx, srcA, srcB, srcUA, srcUB); err != nil || len(labels) != 4 || store.Label(labels, srcB) != "tenant:beta" ||
			store.Label(labels, srcUB) != "upstream:ub" {
			t.Errorf("labels: %v %v", labels, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			for _, src := range []string{srcB, srcUB} {
				if live, err := tx.LiveSource(ctx, src); err != nil || !live {
					t.Errorf("%s live: %v %v", src, live, err)
				}
				if live, _, err := tx.LicenseEntrySource(ctx, src); err != nil || !live {
					t.Errorf("%s a licence's entry: %v %v", src, live, err)
				}
			}
			return nil
		})

		// reads: any source's builds, whoever reads
		for _, src := range []string{srcA, srcB, srcUA, srcUB} {
			if got, ok, err := s.BuildOf(ctx, typ, src, "geo", x); err != nil || !ok || got.Source != src {
				t.Errorf("BuildOf %s: %+v %v %v", src, got, ok, err)
			}
			if bs, err := s.SourceBuilds(ctx, typ, src, "geo"); err != nil || len(bs) != 1 {
				t.Errorf("SourceBuilds %s: %+v %v", src, bs, err)
			}
			if ok, err := s.EntryExists(ctx, typ, src, "geo"); err != nil || !ok {
				t.Errorf("EntryExists %s: %v %v", src, ok, err)
			}
			if ns, err := s.SourceNamesSince(ctx, typ, src, time.Time{}); err != nil || !ns["geo"] {
				t.Errorf("SourceNamesSince %s: %v %v", src, ns, err)
			}
			inTx(t, s, func(tx *store.Tx) error {
				vs, err := tx.EntryVersions(ctx, typ, src, "geo")
				if err == nil && !slices.Equal(vs, []string{"1.0"}) {
					t.Errorf("EntryVersions %s: %v", src, vs)
				}
				return err
			})
		}
		if vs, err := s.SourceVersions(ctx, typ, nil, nil); err != nil || len(vs) != 6 || vs[[2]string{srcB, "geo"}] == nil || vs[[2]string{srcA, "tile"}] == nil {
			t.Errorf("the catalogue: %v %v", vs, err)
		}
		if vs, err := s.SourceVersions(ctx, typ, []string{srcB}, nil); err != nil || len(vs) != 2 || vs[[2]string{srcB, "tile"}] == nil {
			t.Errorf("one source's catalogue: %v %v", vs, err)
		}
		if vs, err := s.SourceVersions(ctx, typ, nil, []string{"tile"}); err != nil || len(vs) != 2 {
			t.Errorf("one name's catalogue: %v %v", vs, err)
		}
		// purged for good in the reading tenant: a body a purge took out of its channel, released nowhere
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO purged_slots (channel_id, source, name, package_version, platform, slot, abi, body_hash, seq, "+
			"release_id, purged_at) VALUES (?, ?, 'tile', '1.0', 'linux_amd64', 'v2.0.0', 'cpp', ?, 1, ?, ?)", aProd.ID, srcB, y, store.NewID(),
			store.TimeArg(s, now)))
		if never, err := s.NeverPlaced(ctx, a.ID, typ, srcB, "tile"); err != nil || !never[tb.ID] || len(never) != 1 {
			t.Errorf("NeverPlaced in the tenant that purged it: %v %v", never, err)
		}
		if never, err := s.NeverPlaced(ctx, b.ID, typ, srcB, "tile"); err != nil || len(never) != 0 {
			t.Errorf("NeverPlaced in another tenant: %v %v", never, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, b.ID, store.EntryMeta{PackageType: typ, Source: srcB, Name: "geo", Summary: "B's", SetBy: "os:1:t", SetAt: now})
		})
		if m, ok, err := s.EntryMeta(ctx, typ, srcB, "geo"); err != nil || !ok || m.Summary != "B's" {
			t.Errorf("another tenant's entry's metadata: %+v %v %v", m, ok, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			m, ok, err := tx.EntryMeta(ctx, typ, srcB, "geo")
			if err == nil && (!ok || m.Summary != "B's") {
				t.Errorf("another tenant's entry's metadata, in a transaction: %+v %v", m, ok)
			}
			return err
		})
		if ms, err := s.EntryMetas(ctx, typ, nil, nil); err != nil || ms[[2]string{srcB, "geo"}].Summary != "B's" {
			t.Errorf("the entries' metadata: %v %v", ms, err)
		}

		// the licence keys: an upstream's in the catalogue count in every tenant; a tenant source's once
		// the reading tenant releases its build (releasedBuild: the reading tenant's)
		kid := "sha256:" + strings.Repeat("9", 64)
		inTx(t, s, func(tx *store.Tx) error {
			if _, err := tx.RecordLicenseKeys(ctx, gub.ID, store.KeySourceUpstream, ub.ID, []store.LicenseKey{{Kid: kid, PEM: "pem"}}); err != nil {
				return err
			}
			_, err := tx.RecordLicenseKeys(ctx, gb.ID, store.KeySourceTenant, b.ID, []store.LicenseKey{{Kid: kid, PEM: "pem"}})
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
		if live(a.ID, srcUB) != 1 || live(b.ID, srcUB) != 1 {
			t.Errorf("an upstream's live key: in another tenant %d, in its own %d", live(a.ID, srcUB), live(b.ID, srcUB))
		}
		if ks, err := s.TenantLicenseKeys(ctx, a.ID, typ, "", srcUB); err != nil || len(ks) != 1 || ks[0].Kid != kid {
			t.Errorf("another tenant's upstream's keys: %+v %v", ks, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			ok, err := tx.SuppliedBy(ctx, ub, typ, "geo")
			if err == nil && !ok {
				t.Error("SuppliedBy: the upstream's build")
			}
			return err
		})
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'geo', ?, 'manual', 'os:1:t', ?)",
			aProd.ID, srcB, store.TimeArg(s, now)))
		release := func(ch store.Channel, bd store.Build) error {
			r := store.Release{TenantID: ch.TenantID, ChannelID: ch.ID, BuildID: bd.ID, Name: bd.Name, Source: bd.Source,
				PackageVersion: bd.PackageVersion, Platform: bd.Platform, Slot: bd.Slot(), State: store.ReleaseActive, Visibility: store.Public}
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertRelease(ctx, &r, "os:1:t") })
		}
		if live(a.ID, srcB) != 0 {
			t.Error("another tenant's source's key live before the tenant releases its build")
		}
		noErr(t, release(aProd, gb)) // a release of another tenant's own source's build
		if live(a.ID, srcB) != 1 || live(b.ID, srcB) != 0 {
			t.Errorf("a tenant source's live key: where released %d, in its own tenant %d", live(a.ID, srcB), live(b.ID, srcB))
		}

		// a rule, a follow and an offer of another tenant's source: due, read and offered by its builds
		for _, q := range [][]any{
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'tile', ?, 'auto', 'os:1:t', ?)",
				bProd.ID, srcA, store.TimeArg(s, now)},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)",
				bProd.ID, srcA, store.TimeArg(s, now)},
		} {
			noErr(t, store.ExecRaw(ctx, s, q[0].(string), q[1:]...))
		}
		// (spec 0053 phase 5b-6, the coordinator's review: a rule whose builds the channel released is
		// not due for them: aProd's geo)
		rules, err := s.DueRules(ctx, false)
		if err != nil || !slices.ContainsFunc(rules, func(r store.DueRule) bool { return r.ChannelID == bProd.ID && r.Source == srcA && r.Name == "tile" }) ||
			slices.ContainsFunc(rules, func(r store.DueRule) bool { return r.ChannelID == aProd.ID && r.Source == srcB && r.Name == "geo" }) {
			t.Errorf("due rules: %+v %v", rules, err)
		}
		follows, err := s.DueFollows(ctx, false)
		if err != nil || len(follows) != 1 || follows[0].ChannelID != bProd.ID || follows[0].Source != srcA {
			t.Errorf("due follows: %+v %v", follows, err)
		}
		if offers, err := s.FollowOffers(ctx, b.ID, typ, bProd.ID); err != nil || len(offers) != 2 ||
			slices.ContainsFunc(offers, func(o store.Build) bool { return o.Source != srcA }) {
			t.Errorf("another tenant's source's builds offered: %+v %v", offers, err)
		}
		bProdCh, err := s.GetChannel(ctx, "beta", "prod")
		noErr(t, err)
		if rr, err := s.ChannelRuleReads(ctx, bProdCh, ""); err != nil || len(rr.Builds[[2]string{srcA, "tile"}]) != 1 {
			t.Errorf("a channel's rule reads of another tenant's source: %+v %v", rr.Builds, err)
		}

		// a body's uses: the reading tenant's releases, and a landed build of any source (another
		// tenant's here)
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET landed = ?", false))
		inTx(t, s, func(tx *store.Tx) error { return tx.SetLanded(ctx, gb.ID) })
		if uses, err := s.BodyUses(ctx, a.ID, []string{x}); err != nil || !uses[x].Landed || len(uses[x].Holders) != 1 {
			t.Errorf("a body's uses where it is released, landed by another tenant's source: %+v %v", uses, err)
		}
		if uses, err := s.BodyUses(ctx, b.ID, []string{x}); err != nil || !uses[x].Landed || len(uses[x].Holders) != 0 {
			t.Errorf("a body's uses in the source's tenant: %+v %v", uses, err)
		}

		// a take-back marks its source's builds only, never another source's of the body; the versions
		// taken back are read for every source
		inTx(t, s, func(tx *store.Tx) error {
			res, err := tx.TakeBack(ctx, srcA, typ, "geo", "1.0", "CVE", "server:ops|root", false)
			if err == nil && (len(res.Builds) != 1 || res.Builds[0].ID != ga.ID || len(res.Rows) != 2) {
				t.Errorf("taken back: %+v", res)
			}
			return err
		})
		if n, _ := store.CountRaw(ctx, s, "builds", "withdrawn_at IS NOT NULL"); n != 1 {
			t.Errorf("taken-back builds: %d", n)
		}
		if wv, err := s.WithdrawnVersions(ctx, typ, nil, nil); err != nil || len(wv) != 1 || len(wv[[2]string{srcA, "geo"}]) != 1 {
			t.Errorf("the versions taken back: %v %v", wv, err)
		}
		if offers, err := s.FollowOffers(ctx, b.ID, typ, bProd.ID); err != nil || len(offers) != 1 || offers[0].Name != "tile" {
			t.Errorf("a taken-back build offered: %+v %v", offers, err)
		}

		// a block is the reading tenant's: every source's builds of its body listed, offered nowhere there
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertBlock(ctx, &store.Block{TenantID: b.ID, BodyHash: y, Reason: "CVE", CreatedAt: now, CreatedBy: "os:1:t"})
		})
		if blocked, err := s.BlockedBuilds(ctx, b.ID, ""); err != nil || len(blocked[y]) != 2 {
			t.Errorf("the tenant's blocked builds: %+v %v", blocked, err)
		}
		if blocked, err := s.BlockedBuilds(ctx, a.ID, ""); err != nil || len(blocked) != 0 {
			t.Errorf("another tenant's blocks: %+v %v", blocked, err)
		}
		if offers, err := s.FollowOffers(ctx, b.ID, typ, bProd.ID); err != nil || len(offers) != 0 {
			t.Errorf("a body the tenant blocked offered: %+v %v", offers, err)
		}

		// writes: the writing tenant's own source only, an upstream's the server's (spec 0053 phase 5b-6)
		stray := store.Build{Source: srcB, Name: "geo", PackageVersion: "1.1", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("7", 64), Origin: store.OriginPublication, CreatedBy: "publisher:acme"}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, a.ID, &stray) }); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("a build of another tenant's source arriving in the tenant: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, a.ID, store.EntryMeta{PackageType: typ, Source: srcB, Name: "geo", Summary: "A wrote", SetBy: "os:1:t", SetAt: now})
		}); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("an entry's metadata of another tenant's source written: %v", err)
		}
		for _, tn := range []store.Tenant{a, b} {
			if err := s.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.PutEntryMeta(ctx, tn.ID, store.EntryMeta{PackageType: typ, Source: srcUB, Name: "geo", Summary: "a tenant wrote", SetBy: "os:1:t", SetAt: now})
			}); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("an upstream's entry's metadata written by tenant %s: %v", tn.Name, err)
			}
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.PutEntryMeta(ctx, "", store.EntryMeta{PackageType: typ, Source: srcUB, Name: "geo", Summary: "the server wrote", SetBy: "os:1:t", SetAt: now})
		})
		if m, ok, err := s.EntryMeta(ctx, typ, srcB, "geo"); err != nil || !ok || m.Summary != "B's" {
			t.Errorf("B's entry's metadata after A's write: %+v %v %v", m, ok, err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, a.ID, tb.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another tenant's build purged: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, b.ID, gub.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("an upstream's build purged by a tenant: %v", err)
		}
		noErr(t, store.ExecRaw(ctx, s, "INSERT INTO blobs (domain, body_hash, stream_hash, body_len, body_crc32, stream_len, stream_chunks, created_at, committed_at) "+
			"VALUES (?, ?, ?, 4096, 1, 4096, ?, ?, ?)", store.DefaultDomain, y, y, make([]byte, 32), store.TimeArg(s, now), store.TimeArg(s, now)))
		if used, err := s.SourceUsage(ctx, srcB); err != nil || used != 4096 {
			t.Errorf("the source's backlog: %d %v", used, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			// a document is its source's (spec 0053 phase 5b-2): the tenant's publication documents its
			// own source's build, beside another tenant's build of the body
			if ok, err := tx.PublishedBy(ctx, srcA, typ, "tile", y, "publisher:acme"); err != nil || !ok {
				t.Errorf("published by the tenant, beside another tenant's build of the body: %v %v", ok, err)
			}
			if ok, err := tx.PublishedBy(ctx, srcA, typ, "tile", y, "publisher:beta"); err != nil || ok {
				t.Errorf("another tenant's publication: %v %v", ok, err)
			}
			return nil
		})
		old := now.Add(-time.Hour)
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET used_at = ? WHERE id = ?", store.TimeArg(s, old), tb.ID))
		inTx(t, s, func(tx *store.Tx) error {
			ok, err := tx.TouchBuild(ctx, srcA, typ, "tile", y)
			if err == nil && !ok {
				err = errors.New("nothing touched")
			}
			return err
		})
		if n, _ := store.CountRaw(ctx, s, "builds", "id = ? AND used_at = ?", tb.ID, store.TimeArg(s, old)); n != 1 {
			t.Error("a touch reached another tenant's build")
		}
		// a release takes any source's build: another tenant's own source's, any upstream's (spec 0053
		// phase 5b-6: the server's)
		if err := release(bProd, gua); err != nil {
			t.Errorf("a release in B's channel of the upstream ua's build: %v", err)
		}
		if err := release(bProd, ta); err != nil {
			t.Errorf("a release in B's channel of A's own source's build: %v", err)
		}

		// the collector is server-wide: every tenant's dead builds
		if ids, err := s.DeadBuilds(ctx, now.Add(time.Hour), "", 100); err != nil || slices.Contains(ids, ga.ID) || slices.Contains(ids, gb.ID) ||
			slices.Contains(ids, ta.ID) || slices.Contains(ids, gua.ID) || !slices.Contains(ids, gub.ID) {
			t.Errorf("dead builds, the withdrawn, landed and released ones kept: %v %v", ids, err)
		}

		// an upstream's name is unique among the server's upstreams; a removed one's source row stays
		// (its builds the server's to purge, nothing arrives from it) and frees its name
		addUpstream := func(name string) error {
			u := store.Upstream{Name: name, Kind: store.UpstreamRepo, Prefix: "https://" + name + ".example",
				Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager,
				Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "*"}}}
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		}
		if err := addUpstream("ua"); !errors.Is(err, store.ErrExists) {
			t.Errorf("a second live upstream named ua: %v", err)
		}
		removeUpstream(t, s, ua)
		if n, err := store.CountRaw(ctx, s, "sources", "kind = 'upstream' AND id = ? AND removed_at IS NOT NULL", ua.ID); err != nil || n != 1 {
			t.Errorf("a removed upstream's source: %d %v", n, err)
		}
		if _, err := s.ResolveSource(ctx, "upstream:ua"); !errors.Is(err, store.ErrNoSource) {
			t.Errorf("a removed upstream by its name: %v", err)
		}
		if got, err := s.ResolveSource(ctx, "upstream-id:"+ua.ID); err != nil || got != srcUA {
			t.Errorf("a removed upstream by its id: %q %v", got, err)
		}
		for _, tn := range []store.Tenant{a, b} {
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, tn.ID, gub.ID); return err }); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("tenant %s purged an upstream's build: %v", tn.Name, err)
			}
		}
		noErr(t, store.ExecRaw(ctx, s, "DELETE FROM releases WHERE build_id = ?", gua.ID))
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, "", gua.ID); return err })
		again := store.Build{Source: srcUA, Name: "geo", PackageVersion: "2.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("2", 64), Origin: store.OriginUpstream, CreatedBy: "upstream"}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, "", &again) }); !errors.Is(err, store.ErrSourceGone) {
			t.Errorf("an arrival from a removed upstream: %v", err)
		}
		if err := addUpstream("ua"); err != nil {
			t.Errorf("a removed upstream's name taken again: %v", err)
		}
		if err := addUpstream("ua"); !errors.Is(err, store.ErrExists) {
			t.Errorf("the name taken twice: %v", err)
		}
	})
}
