package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// nameLicense is a tenant's one licence of a package, whatever its entry (spec 0035: a licence per
// catalogue entry); ErrNotFound for none.
func nameLicense(ctx context.Context, s *store.Store, tenantID, packageType, name string) (store.License, error) {
	ls, err := s.ListLicenses(ctx, tenantID, packageType)
	if err != nil {
		return store.License{}, err
	}
	var out []store.License
	for _, l := range ls {
		if l.Name == name {
			out = append(out, l)
		}
	}
	switch len(out) {
	case 0:
		return store.License{}, store.ErrNotFound
	case 1:
		return out[0], nil
	}
	return store.License{}, fmt.Errorf("%d licences of %s", len(out), name)
}

// Migration 0043 (spec 0035 phase 1), on a populated database at level 42: a relayed licence in its
// relayer's entry stays relayed; one in another relaying upstream's entry goes (that upstream's
// relay fills it again); one in any other entry (0042's owner, an administrator's act) or of a
// removed relayer stays in that entry as an import, visibility kept; one of no entry ('unknown')
// moves into its live relayer's entry unless a row is there; the remaining 'unknown' licences go;
// every relaying upstream (a paused one too) is asked for a run; the owners' table and its index
// go, and a level-42 binary is refused.
func TestMigrationLicenseEntries(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 42); err != nil {
			t.Fatal(err)
		}
		at := store.TimeArg(s, time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC))
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		const tid = "t0000000-0000-0000-0000-000000000000"
		cid := id("c")
		exec := func(qs ...[]any) {
			t.Helper()
			for _, q := range qs {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
		}
		upstream := func(k, mode, state string, credential any) []any {
			return []any{"INSERT INTO upstreams (id, tenant_id, name, kind, channel_id, mode, visibility, state, version, request_dry_run, created_at, " +
				"created_by, credential) VALUES (?, ?, ?, 'repository', ?, ?, 'public', ?, 1, ?, ?, 'os:1:t', ?)", id(k), tid, "u-" + k, cid, mode,
				state, false, at, credential}
		}
		exec(
			[]any{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", tid, at},
			[]any{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", cid, tid, at},
			upstream("a", "mirror", "active", "enterest"), upstream("b", "mirror", "active", "enterest"), upstream("d", "bundle", "active", nil),
			upstream("e", "mirror", "active", nil), upstream("f", "mirror", "paused", "enterest"),
			[]any{"INSERT INTO license_syncs (upstream_id, tenant_id, last_run_at, last_result) VALUES (?, ?, ?, '{}')", id("a"), tid, at},
		)
		ua, ub, ud, ue, uf := "upstream:"+id("a"), "upstream:"+id("b"), "upstream:"+id("d"), "upstream:"+id("e"), "upstream:"+id("f")
		const pub = "publisher:p"
		// (name, licence id, entry, how it arrived, its relaying upstream, visibility)
		lic := func(name, lid, entry, source string, upstreamID any, visibility string) []any {
			return []any{"INSERT INTO licenses (tenant_id, name, owner_source, license_id, issuer, holder_id, holder, plan_name, token, key_fp, " +
				"issued_at, expires_at, grace_until, source, upstream_id, visibility, actor, updated_at, version) VALUES (?, ?, ?, ?, 'i', 'acme', '', " +
				"'pro', ?, 'kid', 1, 10, 4102444800, ?, ?, ?, 'os:1:t', ?, 1)", tid, name, entry, lid, "t." + lid, source, upstreamID, visibility, at}
		}
		exec(
			// A: an administrator gave the key to the publisher, the licence a relayed moving along; a
			// relayed its own copy since: both stay, the publisher's as an import
			lic("geo", "l1", ua, "upstream", id("a"), "private"),
			lic("geo", "l2", pub, "upstream", id("a"), "public"),
			// B: 0042's owner a non-relaying upstream e, the licence b relayed: it stays in e's entry
			lic("tools", "l3", ue, "upstream", id("b"), "public"),
			// in another relaying upstream's own entry (a paused one's too), whatever its relayer: goes,
			// that upstream's relay governs its entry
			lic("dup", "ld", ub, "upstream", id("a"), "public"),
			lic("dup2", "le", ub, "upstream", id("z"), "private"),
			lic("dup3", "lg", uf, "upstream", id("a"), "private"),
			// in a bundle-mode upstream's entry (it relays nothing): stays, as an import
			lic("bunent", "lf", ud, "upstream", id("a"), "private"),
			// C: its relayer removed: it stays in the publisher's entry
			lic("gone", "l4", "publisher:q", "upstream", id("z"), "private"),
			// a relayed one without a relayer (none is written so): stays, as an import
			lic("nul", "l5", pub, "upstream", nil, "private"),
			// of no entry: into its live relayer's entry, kept public
			lic("moves", "l6", "unknown", "upstream", id("b"), "public"),
			// of no entry, its relayer's entry holding an import: goes, the import stays
			lic("keep", "l7", ua, "import", nil, "private"),
			lic("keep", "l8", "unknown", "upstream", id("a"), "private"),
			// of no entry, its relayer removed: goes
			lic("lost", "l9", "unknown", "upstream", id("z"), "private"),
			// a bundle's licence of no entry: into its bundle-mode upstream's entry
			lic("bun", "la", "unknown", "upstream", id("d"), "public"),
			// imports: of no entry they go, of one they stay
			lic("imp", "lb", "unknown", "import", nil, "private"),
			lic("imp2", "lc", pub, "import", nil, "public"),
		)
		if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
			t.Fatal(err)
		}
		ls, err := s.ListLicenses(ctx, tid, pkgtype.DuckDBExtension)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range ls {
			got = append(got, fmt.Sprintf("%s/%s@%s:%s:%s:%s", l.Name, l.LicenseID, strings.TrimSuffix(l.Entry, "0000000-0000-0000-0000-000000000000"),
				l.Source, strings.TrimSuffix(l.UpstreamID, "0000000-0000-0000-0000-000000000000"), l.Visibility))
		}
		want := "bun/la@upstream:d:upstream:d:public bunent/lf@upstream:d:import::private geo/l2@publisher:p:import::public geo/l1@upstream:a:upstream:a:private " +
			"gone/l4@publisher:q:import::private imp2/lc@publisher:p:import::public keep/l7@upstream:a:import::private " +
			"moves/l6@upstream:b:upstream:b:public nul/l5@publisher:p:import::private tools/l3@upstream:e:import::public"
		if strings.Join(got, " ") != want {
			t.Fatalf("the licences:\n%s\nwant\n%s", strings.Join(got, " "), want)
		}
		// every relaying upstream is asked for a run: a's row requested, b's and the paused f's inserted;
		// the bundle-mode and credential-less upstreams relay nothing
		if n, err := store.CountRaw(ctx, s, "license_syncs", "requested_at IS NOT NULL AND upstream_id IN (?, ?, ?)", id("a"), id("b"), id("f")); err != nil || n != 3 {
			t.Fatalf("relay runs requested: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "license_syncs", "upstream_id IN (?, ?)", id("d"), id("e")); err != nil || n != 0 {
			t.Fatalf("relay rows of upstreams that do not relay: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 43 AND min_reader = 43"); err != nil || n != 1 {
			t.Fatalf("0043's min_reader: %d %v", n, err)
		}
		if _, err := store.CountRaw(ctx, s, "license_key_owners", "1 = 1"); err == nil {
			t.Fatal("the owners' table is still there")
		}
		idx := map[string][2]string{"sqlite": {"sqlite_master", "type = 'index' AND name = ?"}, "postgres": {"pg_indexes", "indexname = ?"},
			"sqlserver": {"sys.indexes", "name = ?"}}[e.Name]
		if n, err := store.CountRaw(ctx, s, idx[0], idx[1], "ix_build_license_keys_kid"); err != nil || n != 0 {
			t.Fatalf("the kid index: %d %v", n, err)
		}
		// a binary of level 42 refuses the database
		if err := store.MigrateTo(ctx, s, 42); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-42 binary: %v", err)
		}
	})
}

// Spec 0035: the live keys of an entry are those its source recorded on its own builds of the name
// that count (spec 0053 phase 4d, post-PR review): a publisher's released in a channel, an upstream's
// in the catalogue; never a withdrawn or blocked build's, another source's build's, or a removed
// source's. A publisher's revoked build still released (served until its body is blocked) still
// counts.
func TestLiveKeysPerEntry(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, prod := fixture(t, s)
		p := store.Publisher{TenantID: tn.ID, Name: "p", CreatedBy: "os:1:t"}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertPublisher(ctx, &p)
		})
		uid := store.NewID()
		if err := store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, "+
			"request_dry_run, created_at, created_by) VALUES (?, ?, 'u', 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
			uid, tn.ID, false, store.TimeArg(s, clock)); err != nil {
			t.Fatal(err)
		}
		ps, us := store.PublisherSource(p.ID), store.UpstreamSource(uid)
		n := 0
		build := func(src, name string) store.Build {
			t.Helper()
			n++
			b := cppBuild(tn, name, fmt.Sprintf("1.%d", n), fmt.Sprintf("%x", n%16))
			b.Source, b.BodyHash = src, fmt.Sprintf("%064x", n)
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, &b) })
			return b
		}
		key := func(k string) store.LicenseKey {
			return store.LicenseKey{Kid: "sha256:" + strings.Repeat(k, 64), PEM: "pem-" + k}
		}
		record := func(b store.Build, src, k string) {
			t.Helper()
			kind, id, _ := strings.Cut(src, ":")
			inTx(t, s, func(tx *store.Tx) error {
				_, err := tx.RecordLicenseKeys(ctx, tn.ID, b.ID, kind, id, []store.LicenseKey{key(k)})
				return err
			})
		}
		place := func(b store.Build) {
			t.Helper()
			r := store.Release{TenantID: tn.ID, ChannelID: prod.ID, BuildID: b.ID, Name: b.Name, Source: b.Source, PackageVersion: b.PackageVersion,
				Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Private}
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.InsertRelease(ctx, &r, "os:1:t"); err != nil {
					return err
				}
				_, err := tx.SetChannelRule(ctx, prod.ID, b.Name, b.Source, store.RuleManual, "os:1:t")
				return err
			})
		}
		live := func(name, src string) string {
			t.Helper()
			var ks []store.LicenseKey
			inTx(t, s, func(tx *store.Tx) (err error) {
				ks, err = tx.LiveLicenseKeys(ctx, tn.ID, pkgtype.DuckDBExtension, name, src)
				return err
			})
			var out []string
			for _, k := range ks {
				out = append(out, k.Kid[7:8])
			}
			return strings.Join(out, ",")
		}
		listed := func(name string) string {
			t.Helper()
			ks, err := s.TenantLicenseKeys(ctx, tn.ID, pkgtype.DuckDBExtension, name, "")
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, k := range ks {
				for _, src := range k.Sources {
					out = append(out, k.Kid[7:8]+"@"+src.Kind)
				}
			}
			return strings.Join(out, ",")
		}

		// own builds only: the upstream's record on the publisher's build counts for neither
		geo := build(ps, "geo")
		record(geo, us, "1")
		if live("geo", ps)+live("geo", us)+listed("geo") != "" {
			t.Fatalf("a record on another source's build: %q %q %q", live("geo", ps), live("geo", us), listed("geo"))
		}
		record(geo, ps, "2")
		if live("geo", ps)+listed("geo") != "" {
			t.Fatalf("the publisher's own, in the catalogue only: %q %q", live("geo", ps), listed("geo"))
		}
		place(geo)
		if live("geo", ps) != "2" || listed("geo") != "2@publisher" {
			t.Fatalf("the publisher's own: %q %q", live("geo", ps), listed("geo"))
		}

		// an upstream's own build: in the catalogue, placed or not
		mirrored := build(us, "json")
		record(mirrored, us, "3")
		if live("json", us) != "3" || listed("json") != "3@upstream" {
			t.Fatalf("an upstream's build in the catalogue: %q %q", live("json", us), listed("json"))
		}
		place(mirrored)
		if live("json", us) != "3" || listed("json") != "3@upstream" {
			t.Fatalf("placed: %q %q", live("json", us), listed("json"))
		}

		// spec 0053 phase 4d (post-PR review): an upstream's build its upstream yanked (an applied
		// revocation) or whose body it blocked counts for nothing, nor supplies the name
		supplied := func(name string) bool {
			t.Helper()
			var ok bool
			inTx(t, s, func(tx *store.Tx) (err error) {
				u, err := tx.GetUpstreamByID(ctx, uid)
				if err != nil {
					return err
				}
				ok, err = tx.SuppliedBy(ctx, u, pkgtype.DuckDBExtension, name)
				return err
			})
			return ok
		}
		yanked := build(us, "yanked")
		record(yanked, us, "a")
		ublocked := build(us, "ublocked")
		record(ublocked, us, "b")
		for _, b := range []store.Build{yanked, ublocked} {
			if live(b.Name, us) == "" || !supplied(b.Name) {
				t.Fatalf("%s before: %q %v", b.Name, live(b.Name, us), supplied(b.Name))
			}
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO upstream_revocations (upstream_id, build_id, tenant_id, body_hash, name, package_version, "+
			"platform, state, reason, seen_at, applied_state, applied_at) VALUES (?, ?, ?, ?, ?, ?, ?, 'yanked', 'compromised', ?, 'yanked', ?)",
			uid, yanked.ID, tn.ID, yanked.BodyHash, yanked.Name, yanked.PackageVersion, yanked.Platform, store.TimeArg(s, clock),
			store.TimeArg(s, clock)); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.PutUpstreamBlock(ctx, store.UpstreamBlock{UpstreamID: uid, BodyHash: ublocked.BodyHash, TenantID: tn.ID,
				State: store.RevokeBlocked, Reason: "bad"})
			return err
		})
		for _, b := range []store.Build{yanked, ublocked} {
			if live(b.Name, us) != "" || listed(b.Name) != "" || supplied(b.Name) {
				t.Fatalf("%s after its upstream's revocation: %q %q %v", b.Name, live(b.Name, us), listed(b.Name), supplied(b.Name))
			}
		}

		// withdrawn, blocked: none; revoked and still released: still live
		for i, c := range []struct{ name, set string }{
			{"revoked", "UPDATE builds SET revoked_at = ? WHERE id = ?"},
			{"withdrawn", "UPDATE builds SET withdrawn_at = ? WHERE id = ?"},
			{"blocked", ""},
		} {
			k := fmt.Sprintf("%d", 4+i)
			b := build(ps, c.name)
			record(b, ps, k)
			place(b)
			if live(c.name, ps) != k {
				t.Fatalf("%s before: %q", c.name, live(c.name, ps))
			}
			if c.set != "" {
				if err := store.ExecRaw(ctx, s, c.set, store.TimeArg(s, clock), b.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				inTx(t, s, func(tx *store.Tx) error {
					return tx.InsertBlock(ctx, &store.Block{TenantID: tn.ID, BodyHash: b.BodyHash, Reason: "CVE", CreatedBy: "os:1:t"})
				})
			}
			if want := map[bool]string{true: k, false: ""}[c.name == "revoked"]; live(c.name, ps) != want {
				t.Fatalf("%s: %q, want %q", c.name, live(c.name, ps), want)
			}
		}

		// a removed source: its keys count for nothing, recorded or not (its revocations and blocks go
		// with it, as an upstream's removal deletes them)
		for _, q := range []string{"DELETE FROM upstream_revocations WHERE upstream_id = ?", "DELETE FROM upstream_blocks WHERE upstream_id = ?",
			"DELETE FROM upstreams WHERE id = ?"} {
			if err := store.ExecRaw(ctx, s, q, uid); err != nil {
				t.Fatal(err)
			}
		}
		if live("json", us)+listed("json") != "" {
			t.Fatalf("a removed source's: %q %q", live("json", us), listed("json"))
		}
	})
}
