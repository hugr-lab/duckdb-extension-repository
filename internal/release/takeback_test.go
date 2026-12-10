package release_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// publisherPlacing is newPlacing with a land that publishes a name's version (for a platform) into
// the catalogue with the tenant's key (spec 0053 phase 5a-3: its own source, any name), optionally a
// given file.
func publisherPlacing(t *testing.T, en *env) (placing, func(name, version, platform string, file ...[]byte) error) {
	t.Helper()
	en.rel.Authz = allowAll{}
	p := newPlacing(t, en)
	return p, func(name, version, platform string, file ...[]byte) error {
		m := cpp(version)
		m.Platform = platform
		f := built(t, m, name+"_duckdb_cpp_init")
		if len(file) > 0 {
			f = file[0]
		}
		_, _, err := p.rel.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(f), publish(name, version, platform))
		return err
	}
}

// Spec 0033 phase B (review; spec 0053 phase 5b-1: a take-back): a take-back is the version's, for
// good: a build of it for another platform is refused afterwards (a manual rule completing the
// version would have placed it), a version taken back before it arrived never arrives, and a
// taken-back release holds its version for no one.
func TestTakenBackVersionFinal(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "geo", "tenant:acme", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE"); err != nil {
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
		if w, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE"); err != nil || !w.Already {
			t.Fatalf("taken back again: %+v %v", w, err)
		}
		rels, err := p.st.ListReleases(ctx, prod.ID, "geo")
		if err != nil || len(rels) != 1 || !rels[0].Withdrawn {
			t.Fatalf("the withdrawn release: %+v %v", rels, err)
		}
		if held := release.ServedHeld(rels, map[string][]store.CAPI{"v2.0.0": nil}); held["1.0"] {
			t.Fatal("a withdrawn release holds its version")
		}
		// taken back before it arrived: no entry, the version's row, and it never arrives
		w, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "4.0", "pulled before release")
		if err != nil || w.Already || len(w.Builds) != 0 || len(w.Rows) != 1 || !w.Rows[0].VersionRow() {
			t.Fatalf("a version not arrived: %+v %v", w, err)
		}
		if err := land("geo", "4.0", "linux_amd64"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a version withdrawn before it arrived: %v", err)
		}
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:nope", "", "geo", "4.0", "x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown source: %v", err)
		}
	})
}

// Spec 0033 phase B (review; the owner's decision, 2026-10-24): after a take-back an auto rule or a
// follow never goes back down to an older version by itself; a newer one is placed as usual.
func TestTakeBackNoDowngrade(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		must(t, func() error { return land("geo", "2.0", "linux_amd64") })
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "tenant:acme", ""); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.names(t); got != "geo@2.0" {
			t.Fatalf("followed: %q", got)
		}
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "2.0", "bad"); err != nil {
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
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "tile", "2.0", "bad"); err != nil {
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

// Spec 0033 phase B (review): a placement of a taken-back entry into a channel holding the same build
// already is refused, not answered as made (spec 0053 phase 4d: promotion is a placement).
func TestTakenBackPromotion(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		for _, ch := range []string{"staging", "prod"} {
			if _, _, err := p.rel.Place(ctx, admin, "acme", ch, "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, existed, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); err != nil || !existed {
			t.Fatalf("before the withdrawal: %v %v", existed, err)
		}
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a withdrawn release placed again: %v", err)
		}
	})
}

// takeBackEvents reads a tenant's events of a kind ("" for the server's).
func takeBackEvents(t *testing.T, en *env, tenant, kind string) []store.Event {
	t.Helper()
	tid := audit.ServerTenant
	if tenant != "" {
		tn, err := en.st.GetTenantAny(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		tid = tn.ID
	}
	evs, err := en.st.ListEvents(ctx, tid, store.EventFilter{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// Spec 0053 phase 5b-1: a take-back is its source's tenant's administrators' (admin on the tenant, its
// own source only, a version it holds a build of, a tombstone included) and a server administrator's
// (any source, named tenant:<name>, upstream:<name> or upstream-id:<id>, a version not arrived too); a lift is a server
// administrator's alone; a publisher key, a principal without admin and another tenant's
// administrator are refused; a tenant's route names no source.
func TestTakeBackAccess(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, "beta", ""); return err })
		u := upstreamOf(t, en, "core")
		en.rel.Authz = metaRoles{}
		for name, a := range map[string]authz.Actor{"its publisher key": p.pub, "a principal": {Kind: authz.ActorPrincipal, ID: "acme/dev", Tenant: "acme"},
			"another tenant's administrator": {Kind: authz.ActorPrincipal, ID: "beta/admin", Tenant: "beta"}} {
			if _, err := p.rel.TakeBack(ctx, a, "acme", "", "", "geo", "1.0", "CVE"); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s takes back: %v", name, err)
			}
			if _, err := p.rel.TakeBack(ctx, a, "", "tenant:acme", "", "geo", "1.0", "CVE"); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s takes back on the server's route: %v", name, err)
			}
			if _, err := p.rel.LiftTakeBack(ctx, a, "tenant:acme", "", "geo", "1.0"); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s lifts: %v", name, err)
			}
			if _, err := p.rel.TakeBacks(ctx, a, "acme", store.TakeBackFilter{}); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s lists: %v", name, err)
			}
		}
		if _, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "upstream:"+u.ID, "", "geo", "1.0", "CVE"); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("a tenant's route naming a source: %v", err)
		}
		for _, src := range []string{"tenant", "publisher:ci", "upstream:core!", ""} {
			if _, err := p.rel.TakeBack(ctx, admin, "", src, "", "geo", "1.0", "CVE"); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("the server's route from %q: %v", src, err)
			}
		}
		for _, src := range []string{"tenant:nope", "upstream:u0000000-0000-0000-0000-000000000000"} {
			if _, err := p.rel.TakeBack(ctx, admin, "", src, "", "geo", "1.0", "CVE"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the server's route from %s: %v", src, err)
			}
		}
		for _, c := range []struct{ name, version, typ string }{{"Geo!", "1.0", ""}, {"geo", "1 0", ""}, {"geo", "1.0", "nope"}} {
			if _, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", c.typ, c.name, c.version, "CVE"); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%+v: %v", c, err)
			}
		}
		// the tenant's administrator takes back its own, a version it holds a build of; the server any
		// source's, one that has not arrived too
		if _, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "9.9", "CVE"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the tenant takes back a version it has no build of: %v", err)
		}
		tb, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "1.0", "CVE-2026-0001")
		if err != nil || tb.Source != "tenant:acme" || len(tb.Rows) != 2 || len(tb.Builds) != 1 {
			t.Fatalf("the tenant's take-back: %+v %v", tb, err)
		}
		for _, r := range tb.Rows {
			if r.By != tenantAdmin.String() {
				t.Errorf("a row: %+v", r)
			}
		}
		if tb, err := p.rel.TakeBack(ctx, admin, "", "upstream:"+u.Name, "", "json", "1.0", "pulled"); err != nil || tb.Source != "upstream:"+u.Name ||
			len(tb.Rows) != 1 {
			t.Fatalf("the server's take-back of an upstream's version: %+v %v", tb, err)
		}
		// a purged build's tombstone is a build of its version: the tenant takes it back
		must(t, func() error { return land("geo", "1.1", "linux_amd64") })
		bs, err := p.st.SourceBuilds(ctx, "duckdb_extension", p.own, "geo")
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if b.PackageVersion == "1.1" {
				if _, err := p.rel.PurgeEntry(ctx, admin, "acme", b.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		if tb, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "1.1", "CVE"); err != nil || len(tb.Rows) != 2 {
			t.Fatalf("a tombstone's version: %+v %v", tb, err)
		}
		// a lift is the server's alone: the tenant's administrator is refused
		if _, err := p.rel.LiftTakeBack(ctx, tenantAdmin, "tenant:acme", "", "geo", "1.1"); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("the tenant's administrator lifts: %v", err)
		}
		// the tenant lists its own source's only
		if rows, err := p.rel.TakeBacks(ctx, tenantAdmin, "acme", store.TakeBackFilter{}); err != nil || len(rows) != 4 || rows[0].Label != "tenant:acme" {
			t.Errorf("the tenant's list: %+v %v", rows, err)
		}
		if rows, err := p.rel.TakeBacks(ctx, admin, "", store.TakeBackFilter{}); err != nil || len(rows) != 5 {
			t.Errorf("the server's list: %+v %v", rows, err)
		}
		// spec 0053 phase 5b-5: the server names an upstream by its name, or by its id (upstream-id:<id>)
		for _, src := range []string{"upstream:" + u.Name, "upstream-id:" + u.ID} {
			if rows, err := p.rel.TakeBacks(ctx, admin, "", store.TakeBackFilter{Source: src}); err != nil || len(rows) != 1 ||
				rows[0].Label != "upstream:"+u.Name {
				t.Errorf("the server's list of the upstream by %s: %+v %v", src, rows, err)
			}
		}
	})
}

// Spec 0053 phase 5b-1: a take-back marks the version's builds, so its release is served and placed
// nowhere; the act is told in the source's tenant and at the server, with who took it back and why.
// The same reason by the same actor again changes nothing; a new reason (the server's, or the
// tenant's over its own) is taken back again: the rows take it, the holding channels are bumped
// (their snapshots serve it) and it is told again (already); the tenant does not take back again
// over the server's (already, the server's reason). Who acted is masked in the source's tenant's
// events, the server's copy keeping it. Only the server lifts: served again, placed by the rules
// that never placed it.
func TestTakeBack(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "geo", "tenant:acme", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.names(t); got != "geo@1.0" {
			t.Fatalf("placed: %q", got)
		}
		en.rel.Authz = metaRoles{}
		snaps := &release.Snapshots{Store: p.st}
		snapshot := func() *release.Snapshot {
			t.Helper()
			prod, err := p.st.GetChannel(ctx, "acme", "prod")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := snaps.Get(ctx, prod)
			if err != nil {
				t.Fatal(err)
			}
			return snap
		}
		served := func() int { return len(snapshot().Releases) }
		reason := func() string {
			t.Helper()
			rows := snapshot().RevokedRows(release.Everything)
			if len(rows) != 1 {
				t.Fatalf("the revoked rows: %+v", rows)
			}
			return rows[0].Reason
		}
		tb, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "1.0", "CVE-2026-0001")
		if err != nil || tb.Already || len(tb.Rows) != 2 || len(tb.Builds) != 1 {
			t.Fatalf("taken back: %+v %v", tb, err)
		}
		if served() != 0 || reason() != "CVE-2026-0001" {
			t.Fatal("a taken-back release served")
		}
		for _, tenant := range []string{"acme", ""} {
			evs := takeBackEvents(t, en, tenant, "catalogue.withdrawn")
			if len(evs) != 1 || evs[0].Actor != tenantAdmin.String() || evs[0].Subject != "ext:geo" ||
				!strings.Contains(evs[0].Data, `"by":"`+tenantAdmin.String()+`"`) || !strings.Contains(evs[0].Data, `"reason":"CVE-2026-0001"`) ||
				!strings.Contains(evs[0].Data, `"source":"tenant:acme"`) || !strings.Contains(evs[0].Data, `"channels":1`) ||
				strings.Contains(evs[0].Data, `"already"`) {
				t.Fatalf("%q's event: %+v", tenant, evs)
			}
		}
		if rows, err := p.st.TakeBacks(ctx, store.TakeBackFilter{Name: "geo"}); err != nil || len(rows) != 2 || rows[0].FannedAt.IsZero() {
			t.Fatalf("the rows, fanned out (no other tenant holds them): %+v %v", rows, err)
		}
		// the same reason by the same actor: nothing changes, nothing is told
		if again, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "1.0", "CVE-2026-0001"); err != nil || !again.Already ||
			len(again.Rows) != 0 {
			t.Fatalf("again: %+v %v", again, err)
		}
		if n := len(takeBackEvents(t, en, "", "catalogue.withdrawn")); n != 1 {
			t.Fatalf("taking back again told: %d", n)
		}
		p.pass(t, true)
		if served() != 0 {
			t.Fatal("placed again")
		}
		// the tenant's administrator lifts nothing: a lift is the server's
		if _, err := p.rel.LiftTakeBack(ctx, tenantAdmin, "tenant:acme", "", "geo", "1.0"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("the tenant lifts: %v", err)
		}
		// the server takes back what the tenant took back: its reason served from then on (the
		// channel bumped in the take-back's transaction), told again
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		tb, err = p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE-2026-0002")
		if err != nil || !tb.Already || len(tb.Rows) != 2 || tb.Rows[0].By != admin.String() || tb.Rows[0].Reason != "CVE-2026-0002" ||
			len(tb.Builds) != 0 {
			t.Fatalf("the server's take-back: %+v %v", tb, err)
		}
		if after, err := p.st.GetChannel(ctx, "acme", "prod"); err != nil || after.ReleaseVersion <= prod.ReleaseVersion {
			t.Fatalf("not bumped: %d -> %d %v", prod.ReleaseVersion, after.ReleaseVersion, err)
		}
		if got := reason(); got != "CVE-2026-0002" {
			t.Fatalf("the served reason: %q", got)
		}
		// told with who took it back at the server, masked in the source's tenant (post-PR review)
		for tenant, by := range map[string]string{"": admin.String(), "acme": audit.MaskedActor} {
			if evs := takeBackEvents(t, en, tenant, "catalogue.withdrawn"); len(evs) != 2 || !strings.Contains(evs[0].Data, `"already":true`) ||
				!strings.Contains(evs[0].Data, `"reason":"CVE-2026-0002"`) || !strings.Contains(evs[0].Data, `"by":"`+by+`"`) {
				t.Fatalf("%q told the server's take-back: %+v", tenant, evs)
			}
		}
		// a take-back the server wrote stays the server's: the tenant's again is already, with the
		// server's reason, changing and telling nothing (post-PR review)
		prod, err = p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		if again, err := p.rel.TakeBack(ctx, tenantAdmin, "acme", "", "", "geo", "1.0", "superseded by 1.1"); err != nil || !again.Already ||
			len(again.Rows) != 0 || again.Reason != "CVE-2026-0002" {
			t.Fatalf("the tenant over the server's take-back: %+v %v", again, err)
		}
		if rows, err := p.st.TakeBacks(ctx, store.TakeBackFilter{Name: "geo"}); err != nil || len(rows) != 2 || rows[0].By != admin.String() ||
			rows[1].Reason != "CVE-2026-0002" {
			t.Fatalf("the server's rows: %+v %v", rows, err)
		}
		if after, err := p.st.GetChannel(ctx, "acme", "prod"); err != nil || after.ReleaseVersion != prod.ReleaseVersion || reason() != "CVE-2026-0002" {
			t.Fatalf("bumped or served another reason: %d -> %d %v", prod.ReleaseVersion, after.ReleaseVersion, err)
		}
		if n := len(takeBackEvents(t, en, "acme", "catalogue.withdrawn")); n != 2 {
			t.Fatalf("the tenant's again told: %d", n)
		}
		if _, err := p.rel.LiftTakeBack(ctx, admin, "tenant:acme", "", "geo", "1.0"); err != nil {
			t.Fatal(err)
		}
		if served() != 1 {
			t.Fatal("not served after the server's lift")
		}
		for tenant, by := range map[string]string{"": admin.String(), "acme": audit.MaskedActor} {
			if evs := takeBackEvents(t, en, tenant, "catalogue.lift"); len(evs) != 1 || !strings.Contains(evs[0].Data, `"by":"`+by+`"`) {
				t.Fatalf("%q's lift event: %+v", tenant, evs)
			}
		}
		// a version the rule never placed: placed once lifted
		must(t, func() error {
			_, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "2.0", "pulled before release")
			return err
		})
		if err := land("geo", "2.0", "linux_amd64"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a taken-back version arrived: %v", err)
		}
		must(t, func() error {
			_, err := p.rel.LiftTakeBack(ctx, admin, "tenant:acme", "", "geo", "2.0")
			return err
		})
		must(t, func() error { return land("geo", "2.0", "linux_amd64") })
		p.pass(t, false)
		if got := p.names(t); got != "geo@1.0 geo@2.0" {
			t.Fatalf("placed after the lift: %q", got)
		}
	})
}

// Spec 0053 phase 5b-1: a take-back bumps every tenant's channels holding its builds in its
// transaction (a tenant being deleted skipped) and tells each other tenant after the commit, with
// the reason but never who took it back; a failed fan-out is finished by the placement pass's sweep
// after its grace; a tenant holding nothing is told nothing. A second take-back tells a new reason
// again at most once per grace (within it the sweep's, past the grace from the second take-back), and
// the same reason by another actor not again.
func TestTakeBackFanOut(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		bs, err := p.st.SourceBuilds(ctx, "duckdb_extension", p.own, "geo")
		if err != nil || len(bs) != 1 {
			t.Fatalf("the build: %+v %v", bs, err)
		}
		g := bs[0]
		clock := time.Now().UTC().Truncate(time.Second)
		en.st.Now = func() time.Time { return clock }
		channels := map[string]store.Channel{}
		for _, name := range []string{"beta", "gamma", "delta"} {
			must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, name, ""); return err })
			must(t, func() error {
				_, err := en.ten.CreateChannel(ctx, admin, name, "prod", store.ChannelSigned, "")
				return err
			})
			ch, err := en.st.GetChannel(ctx, name, "prod")
			if err != nil {
				t.Fatal(err)
			}
			channels[name] = ch
		}
		// beta's and gamma's channels hold acme's build (as 5b-5 makes possible), written raw
		for _, name := range []string{"beta", "gamma"} {
			ch := channels[name]
			must(t, func() error {
				return store.ExecRaw(ctx, en.st, "INSERT INTO releases (id, tenant_id, channel_id, build_id, source, name, package_version, platform, "+
					"slot, state, visibility, seq, created_at, created_by, state_changed_at, state_changed_by, version, origin) VALUES (?, ?, ?, ?, ?, "+
					"'geo', '1.0', 'linux_amd64', ?, 'active', 'public', 1, ?, 'os:1:t', ?, 'os:1:t', 1, 'placement')", store.NewID(), ch.TenantID,
					ch.ID, g.ID, p.own, g.Slot(), store.TimeArg(en.st, clock), store.TimeArg(en.st, clock))
			})
		}
		gamma := channels["gamma"]
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(en.st, clock), gamma.TenantID)
		})
		version := func(name string) int64 {
			n, err := store.CountRaw(ctx, en.st, "channels", "id = ? AND release_version = ?", channels[name].ID, channels[name].ReleaseVersion)
			if err != nil {
				t.Fatal(err)
			}
			return n // 1: not bumped
		}
		failed := false
		release.SetBeforeFanOut(en.rel, func() error {
			if !failed {
				failed = true
				return errors.New("a crash between the commit and the fan-out")
			}
			return nil
		})
		tb, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE-2026-0003")
		if err != nil || len(tb.Builds) != 1 || !failed {
			t.Fatalf("taken back: %+v %v", tb, err)
		}
		// bumped in the take-back's transaction, the deleting tenant's skipped
		if version("beta") != 0 || version("gamma") != 1 || version("delta") != 1 {
			t.Fatalf("bumped: beta %d gamma %d delta %d (1: not bumped)", version("beta"), version("gamma"), version("delta"))
		}
		if evs := takeBackEvents(t, en, "beta", "catalogue.withdrawn"); len(evs) != 0 {
			t.Fatalf("told before the fan-out: %+v", evs)
		}
		if rows, err := p.st.UnfannedTakeBacks(ctx, clock.Add(time.Second), 10); err != nil || len(rows) != 2 {
			t.Fatalf("not fanned out: %+v %v", rows, err)
		}
		// the pass within the grace leaves it; after it, tells beta once
		p.pass(t, true)
		if evs := takeBackEvents(t, en, "beta", "catalogue.withdrawn"); len(evs) != 0 {
			t.Fatalf("told within the grace: %+v", evs)
		}
		clock = clock.Add(release.FanOutGrace + time.Second)
		p.pass(t, true)
		p.pass(t, true)
		evs := takeBackEvents(t, en, "beta", "catalogue.withdrawn")
		if len(evs) != 1 || evs[0].Actor != "system:take-back" || strings.Contains(evs[0].Data, `"by"`) ||
			!strings.Contains(evs[0].Data, `"reason":"CVE-2026-0003"`) || !strings.Contains(evs[0].Data, `"source":"tenant:acme"`) ||
			!strings.Contains(evs[0].Data, g.ID) {
			t.Fatalf("beta's event: %+v", evs)
		}
		for _, name := range []string{"gamma", "delta"} {
			if evs := takeBackEvents(t, en, name, "catalogue.withdrawn"); len(evs) != 0 {
				t.Errorf("%s told: %+v", name, evs)
			}
		}
		if evs := takeBackEvents(t, en, "acme", "catalogue.withdrawn"); len(evs) != 1 || !strings.Contains(evs[0].Data, `"by"`) {
			t.Errorf("the source's tenant: %+v", evs)
		}
		if rows, err := p.st.UnfannedTakeBacks(ctx, clock, 10); err != nil || len(rows) != 0 {
			t.Fatalf("fanned out: %+v %v", rows, err)
		}
		// taken back again with a new reason within the grace of beta's telling: beta's channel bumped
		// again, and beta told the new reason once, by the sweep past the grace from the second
		// take-back (at most once per grace; post-PR review)
		before, err := en.st.GetChannel(ctx, "beta", "prod")
		if err != nil {
			t.Fatal(err)
		}
		if tb, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE-2026-0004"); err != nil || !tb.Already || len(tb.Rows) != 2 {
			t.Fatalf("taken back again: %+v %v", tb, err)
		}
		if after, err := en.st.GetChannel(ctx, "beta", "prod"); err != nil || after.ReleaseVersion <= before.ReleaseVersion {
			t.Fatalf("beta's channel not bumped again: %d -> %d %v", before.ReleaseVersion, after.ReleaseVersion, err)
		}
		told := func(n int, reason string) {
			t.Helper()
			if evs := takeBackEvents(t, en, "beta", "catalogue.withdrawn"); len(evs) != n || !strings.Contains(evs[0].Data, `"reason":"`+reason+`"`) {
				t.Fatalf("beta told %d times, the last %s: %+v", n, reason, evs)
			}
		}
		p.pass(t, true)
		told(1, "CVE-2026-0003")
		clock = clock.Add(release.FanOutGrace + time.Second)
		p.pass(t, true)
		p.pass(t, true)
		told(2, "CVE-2026-0004")
		// the same reason by another server actor: the rows are its, beta is not told again
		ops := authz.Actor{Kind: authz.ActorOS, ID: "2:ops"}
		if tb, err := p.rel.TakeBack(ctx, ops, "", "tenant:acme", "", "geo", "1.0", "CVE-2026-0004"); err != nil || !tb.Already || len(tb.Rows) != 2 ||
			tb.Rows[0].By != ops.String() {
			t.Fatalf("taken back again by another actor: %+v %v", tb, err)
		}
		clock = clock.Add(release.FanOutGrace + time.Second)
		p.pass(t, true)
		told(2, "CVE-2026-0004")
		// a new reason past the grace: told at once
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE-2026-0005"); err != nil {
			t.Fatal(err)
		}
		told(3, "CVE-2026-0005")
		// the lift reaches beta too, without who lifted it
		if _, err := p.rel.LiftTakeBack(ctx, admin, "tenant:acme", "", "geo", "1.0"); err != nil {
			t.Fatal(err)
		}
		if evs := takeBackEvents(t, en, "beta", "catalogue.lift"); len(evs) != 1 || evs[0].Actor != "system:take-back" ||
			strings.Contains(evs[0].Data, `"by"`) {
			t.Fatalf("beta's lift event: %+v", evs)
		}
		if version("beta") != 0 {
			t.Fatal("beta's channel not bumped")
		}
	})
}
