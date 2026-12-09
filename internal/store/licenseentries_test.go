package store_test

import (
	"context"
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

// Spec 0035: the live keys of an entry are those its source recorded on its own builds of the name
// that count (spec 0053 phase 4d, post-PR review): the tenant's own released in a channel (spec 0053
// phase 5a-3: the tenant's source records them), an upstream's in the catalogue; never a taken-back
// or blocked build's, another source's build's, or a removed source's (a tenant being deleted is
// one).
func TestLiveKeysPerEntry(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return clock }
		tn, prod := fixture(t, s)
		uid := store.NewID()
		if err := store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, "+
			"request_dry_run, created_at, created_by) VALUES (?, ?, 'u', 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
			uid, tn.ID, false, store.TimeArg(s, clock)); err != nil {
			t.Fatal(err)
		}
		rawSource(t, s, uid, "u", tn.ID)
		ps, us := store.TenantSource(tn.ID), store.UpstreamSource(uid)
		n := 0
		build := func(src, name string) store.Build {
			t.Helper()
			n++
			b := cppBuild(tn, name, fmt.Sprintf("1.%d", n), fmt.Sprintf("%x", n%16))
			b.Source, b.BodyHash = src, fmt.Sprintf("%064x", n)
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
			return b
		}
		key := func(k string) store.LicenseKey {
			return store.LicenseKey{Kid: "sha256:" + strings.Repeat(k, 64), PEM: "pem-" + k}
		}
		record := func(b store.Build, src, k string) {
			t.Helper()
			kind, id, _ := strings.Cut(src, ":")
			inTx(t, s, func(tx *store.Tx) error {
				_, err := tx.RecordLicenseKeys(ctx, b.ID, kind, id, []store.LicenseKey{key(k)})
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

		// own builds only: the upstream's record on the tenant's build counts for neither
		geo := build(ps, "geo")
		record(geo, us, "1")
		if live("geo", ps)+live("geo", us)+listed("geo") != "" {
			t.Fatalf("a record on another source's build: %q %q %q", live("geo", ps), live("geo", us), listed("geo"))
		}
		record(geo, ps, "2")
		if live("geo", ps)+listed("geo") != "" {
			t.Fatalf("the tenant's own, in the catalogue only: %q %q", live("geo", ps), listed("geo"))
		}
		place(geo)
		if live("geo", ps) != "2" || listed("geo") != "2@tenant" {
			t.Fatalf("the tenant's own: %q %q", live("geo", ps), listed("geo"))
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

		// spec 0053 phase 4d (post-PR review): an upstream's build taken back (spec 0053 phase 5b-1: its
		// mark) or whose body the tenant blocked counts for nothing, nor supplies the name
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
		takenBack := build(us, "takenback")
		record(takenBack, us, "a")
		ublocked := build(us, "ublocked")
		record(ublocked, us, "b")
		for _, b := range []store.Build{takenBack, ublocked} {
			if live(b.Name, us) == "" || !supplied(b.Name) {
				t.Fatalf("%s before: %q %v", b.Name, live(b.Name, us), supplied(b.Name))
			}
		}
		if err := store.ExecRaw(ctx, s, "UPDATE builds SET withdrawn_at = ? WHERE id = ?", store.TimeArg(s, clock), takenBack.ID); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertBlock(ctx, &store.Block{TenantID: tn.ID, BodyHash: ublocked.BodyHash, Reason: "bad", CreatedBy: "os:1:t"})
		})
		for _, b := range []store.Build{takenBack, ublocked} {
			if live(b.Name, us) != "" || listed(b.Name) != "" || supplied(b.Name) {
				t.Fatalf("%s after: %q %q %v", b.Name, live(b.Name, us), listed(b.Name), supplied(b.Name))
			}
		}

		// taken back, blocked: none
		for i, c := range []struct{ name, set string }{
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
			if live(c.name, ps) != "" {
				t.Fatalf("%s: %q", c.name, live(c.name, ps))
			}
		}

		// a removed source: its keys count for nothing, recorded or not
		for _, q := range []string{"DELETE FROM upstreams WHERE id = ?", "UPDATE sources SET removed_at = '2026-12-09T00:00:00Z' WHERE kind = 'upstream' AND id = ?"} {
			if err := store.ExecRaw(ctx, s, q, uid); err != nil {
				t.Fatal(err)
			}
		}
		if live("json", us)+listed("json") != "" {
			t.Fatalf("a removed source's: %q %q", live("json", us), listed("json"))
		}
		// the tenant's own source, once its deletion started (as StartDeletion does: its sources removed)
		for _, q := range []string{"UPDATE tenants SET deleting_at = ? WHERE id = ?", "UPDATE sources SET removed_at = ? WHERE tenant_id = ?"} {
			if err := store.ExecRaw(ctx, s, q, store.TimeArg(s, clock), tn.ID); err != nil {
				t.Fatal(err)
			}
		}
		if live("geo", ps)+listed("geo") != "" {
			t.Fatalf("a deleting tenant's own: %q %q", live("geo", ps), listed("geo"))
		}
	})
}
