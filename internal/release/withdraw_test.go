package release_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// publisherPlacing is newPlacing with a fresh publisher, enterest-ci, that may publish any name, and
// a function publishing a name's version for a platform into the catalogue as it.
func publisherPlacing(t *testing.T, en *env) (placing, func(name, version, platform string, file ...[]byte) error) {
	t.Helper()
	en.rel.Authz = allowAll{}
	p := newPlacing(t, en)
	pb := store.Publisher{TenantID: p.ci.TenantID, Name: "enterest-ci", CreatedBy: "os:1:t"}
	must(t, func() error {
		return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &pb) })
	})
	pub := authzOf(pb)
	return p, func(name, version, platform string, file ...[]byte) error {
		m := cpp(version)
		m.Platform = platform
		f := built(t, m, name+"_duckdb_cpp_init")
		if len(file) > 0 {
			f = file[0]
		}
		_, _, err := p.rel.AddToCatalogue(ctx, pub, "acme", bytes.NewReader(f), publish(name, version, platform))
		return err
	}
}

// Spec 0033 phase B (review): a withdrawal is the version's, for good: a build of it for another
// platform is refused afterwards (a manual rule completing the version would have placed it), a
// version withdrawn before it arrived never arrives, and a withdrawn release holds its version for no
// one.
func TestWithdrawnVersionFinal(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "geo", "publisher:enterest-ci", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "publisher:enterest-ci", Version: "1.0"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		if err := land("geo", "1.0", "linux_amd64_musl"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("another platform of a withdrawn version: %v", err)
		}
		p.pass(t, true)
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		snap, err := (&release.Snapshots{Store: p.st}).Get(ctx, prod)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range snap.Releases {
			if r.Name == "geo" {
				t.Fatalf("a withdrawn version served again: %+v", r)
			}
		}
		// spec 0039: kept apart, for the routes that show it, and served or live nowhere
		if len(snap.Withdrawn) != 1 || snap.Withdrawn[0].WithdrawnReason != "CVE" || snap.Flat("v2.0.0", "linux_amd64", "geo", release.Everything) != nil ||
			snap.Versioned("v2.0.0", "linux_amd64", "geo", "1.0", release.Everything) != nil || snap.Live("geo", release.Everything) {
			t.Fatalf("the withdrawn release in the snapshot: %+v", snap.Withdrawn)
		}
		if rows := snap.RevokedRows(release.Everything); len(rows) != 1 || rows[0].State != store.RevokeWithdrawn || rows[0].Reason != "CVE" {
			t.Fatalf("the revoked rows: %+v", rows)
		}
		if w, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE"); err != nil || !w.Already {
			t.Fatalf("withdrawn again: %+v %v", w, err)
		}
		rels, err := p.st.ListReleases(ctx, prod.ID, "geo")
		if err != nil || len(rels) != 1 || !rels[0].Withdrawn {
			t.Fatalf("the withdrawn release: %+v %v", rels, err)
		}
		if held := release.ServedHeld(rels, map[string][]store.CAPI{"v2.0.0": nil}); held["1.0"] {
			t.Fatal("a withdrawn release holds its version")
		}
		// withdrawn before it arrived: no entry, the answer says so, and it never arrives
		w, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "4.0", "pulled before release")
		if err != nil || w.Already || len(w.Builds) != 0 {
			t.Fatalf("a version not arrived: %+v %v", w, err)
		}
		if err := land("geo", "4.0", "linux_amd64"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a version withdrawn before it arrived: %v", err)
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:nope", "geo", "4.0", "x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown source: %v", err)
		}
	})
}

// Spec 0033 phase B (review; the owner's decision, 2026-10-24): after a withdrawal an auto rule or a
// follow never goes back down to an older version by itself; a newer one is placed as usual.
func TestWithdrawNoDowngrade(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		must(t, func() error { return land("geo", "2.0", "linux_amd64") })
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:enterest-ci", ""); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.names(t); got != "geo@2.0" {
			t.Fatalf("followed: %q", got)
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "2.0", "bad"); err != nil {
			t.Fatal(err)
		}
		must(t, func() error { return land("geo", "1.5", "linux_amd64") })
		p.pass(t, true)
		if got := p.names(t); got != "geo@2.0" {
			t.Fatalf("an older version placed after the withdrawal: %q", got)
		}
		must(t, func() error { return land("geo", "3.0", "linux_amd64") })
		p.pass(t, true)
		if got := p.names(t); got != "geo@2.0 geo@3.0" {
			t.Fatalf("a newer version: %q", got)
		}

		// nor by completing an older version it holds: tile 1.0 (amd64) is held, 2.0 (amd64 and arm64)
		// withdrawn; a late arm64 build of 1.0 is completed, but not current where 2.0 was
		arm := func(version string) []byte {
			m := cpp(version)
			m.Platform = "linux_arm64"
			f := built(t, m, "tile_duckdb_cpp_init")
			f[18], f[19] = 183, 0 // an arm64 ELF
			return f
		}
		landArm := func(version string) error { return land("tile", version, "linux_arm64", arm(version)) }
		must(t, func() error { return land("tile", "1.0", "linux_amd64") })
		p.pass(t, true)
		must(t, func() error { return land("tile", "2.0", "linux_amd64") })
		must(t, func() error { return landArm("2.0") })
		p.pass(t, true)
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "tile", "2.0", "bad"); err != nil {
			t.Fatal(err)
		}
		must(t, func() error { return landArm("1.0") })
		p.pass(t, true)
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		rels, err := p.st.ListReleases(ctx, prod.ID, "tile")
		if err != nil {
			t.Fatal(err)
		}
		completed := false
		for _, r := range rels {
			if r.PackageVersion == "1.0" && r.Platform == "linux_arm64" {
				completed = true
				if r.Seq != 0 {
					t.Fatalf("an older version completed as current where a withdrawn one was: %+v", r.Release)
				}
			}
		}
		if !completed {
			t.Fatalf("1.0 not completed for arm64: %+v", rels)
		}
	})
}

// Spec 0033 phase B (review): a placement of a withdrawn entry into a channel holding the same build
// already is refused, not answered as made (spec 0053 phase 4d: promotion is a placement).
func TestWithdrawnPromotion(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		for _, ch := range []string{"staging", "prod"} {
			if _, _, err := p.rel.Place(ctx, admin, "acme", ch, "geo", release.PlaceOptions{Source: "publisher:enterest-ci", Version: "1.0"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, existed, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "publisher:enterest-ci", Version: "1.0"}); err != nil || !existed {
			t.Fatalf("before the withdrawal: %v %v", existed, err)
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "publisher:enterest-ci", Version: "1.0"}); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a withdrawn release placed again: %v", err)
		}
	})
}

// Spec 0053 phase 2: until a source's take-back (phase 5b), withdrawing is a server administrator's
// act for any live publisher of the tenant, named publisher:<name>; a tenant's administrator, a
// publisher and a principal are refused; the tenant's own source, an upstream, a publisher-id: form
// and an unknown publisher are no publisher to withdraw from.
func TestWithdrawAccess(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		en.rel.Authz = metaRoles{}
		for name, a := range map[string]authz.Actor{"a tenant administrator": tenantAdmin, "its publisher": p.pub,
			"a principal": {Kind: authz.ActorPrincipal, ID: "acme/dev", Tenant: "acme"}} {
			if _, err := p.rel.Withdraw(ctx, a, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE"); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s withdraws: %v", name, err)
			}
		}
		for _, src := range []string{"tenant", "upstream:core", "publisher-id:" + p.ci.ID} {
			if _, err := p.rel.Withdraw(ctx, admin, "acme", "", src, "geo", "1.0", "CVE"); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("from %s: %v", src, err)
			}
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:nope", "geo", "1.0", "CVE"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("an unknown publisher: %v", err)
		}
		// the tenant's own publisher and another: both a server administrator's to withdraw from
		for _, src := range []string{"publisher:ci", "publisher:enterest-ci"} {
			if w, err := p.rel.Withdraw(ctx, admin, "acme", "", src, "geo", "1.0", "CVE-2026-0001"); err != nil || w.Tenant != "acme" {
				t.Errorf("from %s: %+v %v", src, w, err)
			}
		}
	})
}
