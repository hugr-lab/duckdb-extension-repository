package store_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// testLicense is a licence row of a holder, as a verified import would store it.
func testLicense(tenantID, name, holder string) store.License {
	return store.License{TenantID: tenantID, Name: name, Entry: store.PublisherSource("ci"), LicenseID: "lic-" + name, Issuer: "https://issuer.example", HolderID: holder,
		Holder: "Holder", Plan: "pro", Token: "t." + name, Key: "kid", IssuedAt: 1, ExpiresAt: 4102444800, GraceUntil: 4103049600,
		Source: store.LicenseImport, Visibility: store.Private, Actor: "os:1:test"}
}

func putLicense(s *store.Store, l store.License) error {
	return s.InTenantTx(ctx, l.TenantID, []string{store.LicenseLock(l.TenantID)}, func(tx *store.Tx) error {
		return tx.PutLicense(ctx, &l, 0)
	})
}

// Spec 0037, narrowed by spec 0053: the licence that may make a licence older is in its own entry. A
// later iat from the same issuer for the same holder, whatever its key; an equal iat does not, nor
// another entry, another issuer, a holder that differs only by a trailing space (compared byte for
// byte: SQL Server ignores trailing spaces), another package type, name or tenant. Whether a later
// licence counts (its grace, a refused key) is the service's.
func TestLaterLicenses(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		unregister := pkgtype.RegisterForTest(testType)
		defer func() { unregister() }()
		s := e.Open(t)
		acme, other := store.Tenant{Name: "acme"}, store.Tenant{Name: "other"}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			if err := tx.CreateTenant(ctx, &acme); err != nil {
				return err
			}
			return tx.CreateTenant(ctx, &other)
		}); err != nil {
			t.Fatal(err)
		}
		const iss, holder, key = "https://issuer.example", "org-1", "kid"
		put := func(tenantID, packageType, entry, name, issuer, holderID, kid string, iat int64) {
			t.Helper()
			l := testLicense(tenantID, name, holderID)
			l.PackageType, l.Entry, l.Issuer, l.Key, l.IssuedAt, l.LicenseID = packageType, store.PublisherSource(entry), issuer, kid, iat, entry
			if err := putLicense(s, l); err != nil {
				t.Fatal(err)
			}
		}
		put(acme.ID, pkgtype.Default, "ci", "tresor", iss, holder, key, 10)
		put(acme.ID, pkgtype.Default, "enterest", "tresor", iss, holder, key, 20)
		put(acme.ID, pkgtype.Default, "other-issuer", "tresor", "https://other.example", holder, key, 30)
		put(acme.ID, pkgtype.Default, "spaced", "tresor", iss, holder+" ", key, 40)
		put(acme.ID, pkgtype.Default, "other-key", "tresor", iss, holder, "other-kid", 45)
		put(acme.ID, pkgtype.Default, "ci", "acl", iss, holder, key, 50)
		put(acme.ID, testType, "ci", "tresor", iss, holder, key, 55)
		put(other.ID, pkgtype.Default, "ci", "tresor", iss, holder, key, 60)
		later := func(entry, issuer, holderID string, iat int64) []string {
			t.Helper()
			var out []string
			if err := s.InTx(ctx, "", func(tx *store.Tx) error {
				ls, err := tx.LaterLicenses(ctx, acme.ID, pkgtype.Default, "tresor", store.PublisherSource(entry), issuer, holderID, iat)
				for _, l := range ls {
					out = append(out, l.LicenseID)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return out
		}
		for _, c := range []struct {
			entry, issuer, holder string
			iat                   int64
			want                  string
		}{
			{"ci", iss, holder, 5, "ci"}, // the entry's own, later
			{"ci", iss, holder, 10, ""},  // an equal iat
			{"enterest", iss, holder, 15, "enterest"},
			{"enterest", iss, holder, 1, "enterest"},
			{"other-key", iss, holder, 40, "other-key"},    // whatever its key
			{"other-issuer", iss, holder, 1, ""},           // another issuer
			{"spaced", iss, holder, 1, ""},                 // another holder, by a trailing space
			{"nobody", iss, holder, 1, ""},                 // an entry holding nothing: the later ones elsewhere do not count
			{"ci", "https://other.example", holder, 1, ""}, // the entry's, another issuer
			{"ci", iss, "org-2", 1, ""},                    // the entry's, another holder
		} {
			got := later(c.entry, c.issuer, c.holder, c.iat)
			if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || got[0] != c.want) {
				t.Errorf("%s from %s for %q after %d: %v, want %q", c.entry, c.issuer, c.holder, c.iat, got, c.want)
			}
		}
	})
}
