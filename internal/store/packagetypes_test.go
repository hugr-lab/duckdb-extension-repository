package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// testType is a second package type, registered by the tests that need one (spec 0034: two names
// of one spelling in two types never collide).
const testType = "test_package"

// A second package type (spec 0034): the same name in two types never collides in the catalogue,
// its slots, the licences or the groups, and grants and channels keep to their
// type. Once the type is not registered any more (a downgrade), its rows are read as nothing.
func TestPackageTypes(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		unregister := pkgtype.RegisterForTest(testType)
		defer func() { unregister() }()
		s := e.Fresh(t, 1)[0]
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		tn, ch := fixture(t, s)
		drivers := store.Channel{TenantID: tn.ID, Name: "drivers", Kind: store.ChannelSigned, PackageType: testType}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &drivers) })
		for name, bad := range map[string]store.Channel{
			"passthrough of another type": {TenantID: tn.ID, Name: "core2", Kind: store.ChannelPassthrough, PackageType: testType},
			"an unknown type":             {TenantID: tn.ID, Name: "x", Kind: store.ChannelSigned, PackageType: "nope"},
			"any type":                    {TenantID: tn.ID, Name: "y", Kind: store.ChannelSigned, PackageType: pkgtype.Any},
		} {
			c := bad
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateChannel(ctx, &c) }); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if ct, err := s.ChannelType(ctx, tn.ID, "drivers"); err != nil || ct != testType {
			t.Fatalf("the channel's type: %q %v", ct, err)
		}

		// the catalogue: one source's build of one name and body in each type, and their slots
		psrc := store.TenantSource(tn.ID)
		build := func(typ, body string) store.Build {
			b := cppBuild(tn, "snowflake", "1.0.0", body)
			b.PackageType, b.Source, b.Origin = typ, psrc, store.OriginPublication
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &b) })
			return b
		}
		x, y := build(pkgtype.DuckDBExtension, "1"), build(testType, "1")
		if x.ID == y.ID || !x.Inserted || !y.Inserted || y.PackageType != testType {
			t.Fatalf("one body in two types: %+v %+v", x, y)
		}
		// another body in the other type's slot is that type's own matter
		taken := cppBuild(tn, "snowflake", "1.0.0", "2")
		taken.PackageType, taken.Source = testType, psrc
		if err := s.SlotTaken(ctx, tn.ID, taken); !errors.Is(err, store.ErrCatalogueSlot) {
			t.Fatalf("the slot within a type: %v", err)
		}
		other := cppBuild(tn, "snowflake", "1.0.0", "3")
		other.PackageType, other.Source, other.Origin = "", store.UpstreamSource(testUpstream(t, s, tn, "q").ID), store.OriginUpstream
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tn.ID, &other) })
		for typ, want := range map[string]string{pkgtype.DuckDBExtension: x.ID, testType: y.ID} {
			bs, err := s.SourceBuilds(ctx, tn.ID, typ, psrc, "snowflake")
			if err != nil || len(bs) != 1 || bs[0].ID != want {
				t.Fatalf("%s's builds: %+v %v", typ, bs, err)
			}
			vs, err := s.SourceVersions(ctx, tn.ID, typ)
			if err != nil || len(vs[[2]string{psrc, "snowflake"}]) != 1 {
				t.Fatalf("%s's catalogue: %v %v", typ, vs, err)
			}
			if b, ok, err := s.BuildOf(ctx, tn.ID, typ, psrc, "snowflake", strings.Repeat("1", 64)); err != nil || !ok || b.ID != want {
				t.Fatalf("%s's build of the body: %+v %v %v", typ, b, ok, err)
			}
		}

		// the licences: one per (type, name)
		for _, typ := range []string{pkgtype.DuckDBExtension, testType} {
			l := testLicense(tn.ID, "snowflake", "acme")
			l.PackageType, l.LicenseID = typ, "lic-"+typ
			if err := putLicense(s, l); err != nil {
				t.Fatalf("%s: %v", typ, err)
			}
		}
		for _, typ := range []string{pkgtype.DuckDBExtension, testType} {
			if l, err := nameLicense(ctx, s, tn.ID, typ, "snowflake"); err != nil || l.LicenseID != "lic-"+typ {
				t.Fatalf("%s's licence: %+v %v", typ, l, err)
			}
			if ls, err := s.ListLicenses(ctx, tn.ID, typ); err != nil || len(ls) != 1 || ls[0].PackageType != typ {
				t.Fatalf("%s's licences: %+v %v", typ, ls, err)
			}
		}

		// a group holds the name in each type; the grants keep to their type
		g := store.PackageGroup{TenantID: tn.ID, Name: "warehouse", CreatedBy: "os:1:t"}
		is := store.Issuer{TenantID: tn.ID, Name: "corp", URL: "https://idp.example", CreatedBy: "os:1:t"}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.InsertIssuer(ctx, &is); err != nil {
				return err
			}
			if err := tx.InsertPackageGroup(ctx, &g); err != nil {
				return err
			}
			added, _, err := tx.ChangeGroupMembers(ctx, g, []pkgtype.Key{pkgtype.Of("snowflake"), {Type: testType, Name: "snowflake"}}, nil, "os:1:t")
			if err == nil && len(added) != 2 {
				t.Errorf("added %v", added)
			}
			return err
		})
		if gs, err := s.ListPackageGroups(ctx, tn.ID, testType, "snowflake"); err != nil || len(gs) != 1 {
			t.Fatalf("the groups holding the other type's name: %+v %v", gs, err)
		}
		grant := func(gr store.Grant) error {
			gr.TenantID, gr.IssuerID, gr.Kind, gr.CreatedBy = tn.ID, is.ID, store.PrincipalRole, "os:1:t"
			if gr.Value == "" {
				gr.Value = "team"
			}
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertGrant(ctx, &gr) })
		}
		for name, bad := range map[string]store.Grant{
			`"*" with a name`:            {Package: "snowflake", PackageType: pkgtype.Any, Verbs: []string{"install"}},
			"an unknown type":            {PackageType: "nope", Verbs: []string{"install"}},
			"a channel of another type":  {ChannelID: ch.ID, PackageType: testType, Verbs: []string{"install"}},
			"a group grant with a type":  {PackageGroupID: g.ID, PackageType: testType, Verbs: []string{"install"}},
			"a named one of another one": {ChannelID: drivers.ID, Package: "snowflake", PackageType: pkgtype.DuckDBExtension, Verbs: []string{"install"}},
			"audit of one type":          {PackageType: testType, Verbs: []string{"audit"}},
			"audit of DuckDB's":          {PackageType: pkgtype.DuckDBExtension, Verbs: []string{"admin", "audit"}},
		} {
			if err := grant(bad); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		for _, ok := range []store.Grant{
			{Value: "drivers", PackageType: testType, Verbs: []string{"admin"}},
			{Value: "drivers", ChannelID: drivers.ID, PackageType: testType, Verbs: []string{"install"}},
			{Value: "drivers", Package: "snowflake", PackageType: testType, Verbs: []string{"install"}},
			{Value: "all", Verbs: []string{"admin"}}, // "*": the tenant
		} {
			if err := grant(ok); err != nil {
				t.Fatalf("%+v: %v", ok, err)
			}
		}
		// a grant on a channel of the channel's type is "*" on it: stored so, and the same grant
		if err := grant(store.Grant{Value: "drivers", ChannelID: drivers.ID, Verbs: []string{"install"}}); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same grant on the channel of any type: %v", err)
		}
		if err := grant(store.Grant{Value: "prod", ChannelID: ch.ID, Verbs: []string{"install"}}); err != nil {
			t.Fatal(err)
		}
		if err := grant(store.Grant{Value: "prod", ChannelID: ch.ID, PackageType: pkgtype.DuckDBExtension, Verbs: []string{"install"}}); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same grant on the channel of its type: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			if n, err := tx.TenantAdminGrants(ctx, tn.ID); err != nil || n != 1 { // a typed grant administers no tenant
				t.Errorf("tenant admin grants %d %v", n, err)
			}
			return nil
		})
		a, err := s.GetTenantAuth(ctx, tn.ID)
		if err != nil || len(a.Grants) != 5 || len(a.Groups[g.ID].Members) != 2 {
			t.Fatalf("auth %+v %v", a, err)
		}
		for _, gr := range a.Grants {
			if gr.ChannelID != "" && (gr.PackageType != pkgtype.Any || gr.ChannelType != map[string]string{drivers.ID: testType, ch.ID: pkgtype.DuckDBExtension}[gr.ChannelID]) {
				t.Fatalf("a channel's grant: %+v", gr)
			}
		}

		// landed builds of the other type: a crowded name (two versions) and a mirror's stale cell
		more := cppBuild(tn, "snowflake", "1.1.0", "5")
		more.PackageType, more.Source, more.Origin = testType, psrc, store.OriginPublication
		mirrored := cppBuild(tn, "snowflake", "1.0.0", "6")
		gone := store.Upstream{TenantID: tn.ID, Name: "gone", Kind: store.UpstreamRepo, Prefix: "https://r.example",
			Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &gone) })
		mirrored.PackageType, mirrored.Source, mirrored.Origin = testType, store.UpstreamSource(gone.ID), store.OriginUpstream
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.FindOrInsertBuild(ctx, tn.ID, &more); err != nil {
				return err
			}
			if err := tx.FindOrInsertBuild(ctx, tn.ID, &mirrored); err != nil {
				return err
			}
			return tx.DeleteUpstream(ctx, gone, 0) // its builds stay, of a removed upstream
		})
		if err := store.ExecRaw(ctx, s, "UPDATE builds SET landed = ? WHERE package_type = ?", true, testType); err != nil {
			t.Fatal(err)
		}
		landedOf := func(f func(context.Context) ([]store.LandedBuild, error)) int {
			t.Helper()
			bs, err := f(ctx)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, b := range bs {
				if b.PackageType == testType {
					n++
				}
			}
			return n
		}
		crowded := func(ctx context.Context) ([]store.LandedBuild, error) { return s.CrowdedLanded(ctx, 1) }
		if c, m := landedOf(crowded), landedOf(s.StaleMirrorLanded); c != 2 || m != 1 {
			t.Fatalf("the other type's landed builds: %d crowded, %d stale", c, m)
		}

		// a downgrade: the type is not known here any more, and its rows are read as nothing
		unregister()
		unregister = func() {}
		if _, err := s.GetServeChannel(ctx, "acme", "drivers"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a channel of an unknown type is served: %v", err)
		}
		if chs, err := s.ListChannels(ctx, "acme"); err != nil || len(chs) != 2 || len(store.KnownChannels(chs)) != 1 ||
			store.KnownChannels(chs)[0].Name != "prod" {
			t.Fatalf("the known channels: %+v %v", chs, err)
		}
		a, err = s.GetTenantAuth(ctx, tn.ID)
		if err != nil || len(a.Grants) != 2 || a.Grants[0].Value != "all" || a.Grants[1].Value != "prod" || len(a.Groups[g.ID].Members) != 1 {
			t.Fatalf("auth with an unknown type's rows: %+v %v", a, err)
		}
		if ms, err := s.GroupMembers(ctx, g.ID); err != nil || len(ms) != 1 || ms[0].PackageType != pkgtype.DuckDBExtension {
			t.Fatalf("members: %+v %v", ms, err)
		}
		if gr, err := s.GetPackageGroup(ctx, tn.ID, "warehouse"); err != nil || gr.Members != 1 {
			t.Fatalf("the group's member count: %+v %v", gr, err)
		}
		if ls, err := s.ExpiredLicenses(ctx, 1<<40); err != nil || len(ls) != 1 || ls[0].PackageType != pkgtype.DuckDBExtension {
			t.Fatalf("expired licences of the types known: %+v %v", ls, err)
		}
		// nor are its landed builds unlanded here
		if c, m := landedOf(crowded), landedOf(s.StaleMirrorLanded); c != 0 || m != 0 {
			t.Fatalf("an unknown type's landed builds: %d crowded, %d stale", c, m)
		}
	})
}
