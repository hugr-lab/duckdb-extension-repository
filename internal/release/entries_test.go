package release_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// catalogueOnly publishes into the tenant's catalogue with the tenant's key.
func (p placing) catalogueOnly(t *testing.T, m extfile.Metadata, exports ...string) (store.Build, bool, error) {
	t.Helper()
	if len(exports) == 0 {
		exports = []string{"tresor_duckdb_cpp_init"}
	}
	return p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, m, exports...)), publish("tresor", m.ExtensionVersion, m.Platform))
}

// Spec 0033: a version is immutable within its source in the whole tenant: another body of a version
// the source published is refused in the catalogue.
func TestCatalogueSlot(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		p.publish(t, cpp("1.0"))
		other := built(t, cpp("1.0"), "tresor_duckdb_cpp_init", "other")
		if _, _, err := p.catalogueOnly(t, cpp("1.0"), "tresor_duckdb_cpp_init", "other"); !errors.Is(err, release.ErrSlot) {
			t.Fatalf("another body of 1.0 in the catalogue: %v", err)
		}
		// spec 0053 phase 5a-3: an administrator's upload is the same source as the key's publication: its
		// other body of 1.0 is refused too, before anything is stored
		if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(other), release.AddOptions{Name: "tresor"}); !errors.Is(err, release.ErrSlot) {
			t.Fatalf("the tenant's other 1.0: %v", err)
		}
		// a version once released stays the source's after its release is purged and its build
		// collected: the purged slot is its tombstone, and its entry is not purged
		p.publish(t, cpp("2.0"))
		ch, _ := p.st.GetChannel(ctx, "acme", "staging")
		rs, _ := p.st.ListReleases(ctx, ch.ID, "tresor")
		var r2 store.Candidate
		for _, r := range rs {
			if r.PackageVersion == "2.0" {
				r2 = r
			}
		}
		if _, err := p.rel.Apply(ctx, admin, "acme", "staging", "tresor", r2.ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.rel.Purge(ctx, admin, "acme", "staging", "tresor", r2.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.rel.PurgeEntry(ctx, admin, "acme", r2.BuildID); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("the entry of a version once released, purged: %v", err)
		}
		if gone, err := p.st.DeleteBuild(ctx, r2.BuildID, time.Now().Add(48*time.Hour)); err != nil || !gone {
			t.Fatalf("collected: %v %v", gone, err)
		}
		if _, _, err := p.catalogueOnly(t, cpp("2.0"), "tresor_duckdb_cpp_init", "again"); !errors.Is(err, release.ErrSlot) {
			t.Fatalf("another body of a version once released: %v", err)
		}
	})
}

// Spec 0033: publishing into the catalogue only lands the build, placed nowhere and kept from the
// collector; the same body again is the build; a DuckDB version the server does not know is refused;
// a purge frees the slot; the catalogue keeps a source's catalogue.keep_landed newest landed versions
// of a name (3 by default).
func TestCatalogueOnly(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		b, existed, err := p.catalogueOnly(t, cpp("1.0"))
		if err != nil || existed || b.Source != p.own || b.Visibility != store.Public {
			t.Fatalf("published: %+v %v %v", b, existed, err)
		}
		if _, existed, err := p.catalogueOnly(t, cpp("1.0")); err != nil || !existed {
			t.Fatalf("again: %v %v", existed, err)
		}
		unknown := cpp("1.1")
		unknown.DuckDBVersion = "v9.9.9"
		if _, _, err := p.catalogueOnly(t, unknown); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("an unknown DuckDB version: %v", err)
		}
		ch, _ := p.st.GetChannel(ctx, "acme", "prod")
		if rs, _ := p.st.ListReleases(ctx, ch.ID, "tresor"); len(rs) != 0 {
			t.Fatalf("placed: %+v", rs)
		}
		if dead, err := p.st.DeadBuilds(ctx, time.Now().Add(time.Hour), "", 100); err != nil || len(dead) != 0 {
			t.Fatalf("a landed build collectable: %v %v", dead, err)
		}
		// purged: its slot is free, another body of 1.0 is taken
		if _, err := p.rel.PurgeEntry(ctx, admin, "acme", b.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.catalogueOnly(t, cpp("1.0"), "tresor_duckdb_cpp_init", "fixed"); err != nil {
			t.Fatalf("1.0 again after the purge: %v", err)
		}
		// a released build is not purged
		p.publish(t, cpp("2.0"))
		bs, _ := p.st.SourceBuilds(ctx, ch.TenantID, pkgtype.DuckDBExtension, p.own, "tresor")
		for _, x := range bs {
			if x.PackageVersion == "2.0" {
				if _, err := p.rel.PurgeEntry(ctx, admin, "acme", x.ID); !errors.Is(err, store.ErrConflict) {
					t.Fatalf("a released build purged: %v", err)
				}
			}
		}
		// the newest keep_landed landed versions of a (name, platform, slot) stay; older ones are left to
		// the collector; another slot's are counted apart
		must(t, func() error {
			_, err := p.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		for _, v := range []string{"1.1", "1.2", "1.3"} {
			if _, _, err := p.catalogueOnly(t, cpp(v)); err != nil {
				t.Fatal(err)
			}
		}
		on21 := cpp("0.1")
		on21.DuckDBVersion = "v2.1.0"
		if _, _, err := p.catalogueOnly(t, on21); err != nil {
			t.Fatal(err)
		}
		n, err := p.rel.TrimLanded(ctx)
		if err != nil || n != 1 {
			t.Fatalf("trimmed: %d %v", n, err)
		}
		dead, err := p.st.DeadBuilds(ctx, time.Now().Add(48*time.Hour), "", 100)
		if err != nil || len(dead) != 1 {
			t.Fatalf("collectable after the trim: %v %v", dead, err)
		}
		bs, _ = p.st.SourceBuilds(ctx, ch.TenantID, pkgtype.DuckDBExtension, p.own, "tresor")
		for _, x := range bs {
			if x.ID == dead[0] && x.PackageVersion != "1.0" {
				t.Fatalf("trimmed %s, not the oldest", x.PackageVersion)
			}
		}
		if gone, err := p.st.DeleteBuild(ctx, dead[0], time.Now().Add(48*time.Hour)); err != nil || !gone {
			t.Fatalf("collected: %v %v", gone, err)
		}
		// spec 0053 phase 5a: catalogue.keep_landed is a setting; at 2 the next oldest, 1.1, goes too
		p.rel.KeepLanded = 2
		if n, err := p.rel.TrimLanded(ctx); err != nil || n != 1 {
			t.Fatalf("trimmed at keep_landed 2: %d %v", n, err)
		}
		dead, err = p.st.DeadBuilds(ctx, time.Now().Add(48*time.Hour), "", 100)
		if err != nil || len(dead) != 1 {
			t.Fatalf("collectable at keep_landed 2: %v %v", dead, err)
		}
		bs, _ = p.st.SourceBuilds(ctx, ch.TenantID, pkgtype.DuckDBExtension, p.own, "tresor")
		for _, x := range bs {
			if x.ID == dead[0] && x.PackageVersion != "1.1" {
				t.Fatalf("trimmed %s at keep_landed 2, not 1.1", x.PackageVersion)
			}
		}
	})
}

// Spec 0033: a source's builds placed nowhere hold at most catalogue.max_bytes, the backlog counted:
// a new build beyond it is refused (though alone it would fit), the same body again is not new, an
// administrator's add on the bounded service is not bounded, and a purge makes room (spec 0053 phase
// 5a: catalogue.max_entries is gone).
func TestCatalogueFull(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		var held []store.Build
		for _, v := range []string{"1.0", "1.1"} {
			b, _, err := p.catalogueOnly(t, cpp(v))
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, b)
		}
		tn, _ := p.st.GetTenant(ctx, "acme")
		used, err := p.st.SourceUsage(ctx, tn.ID, p.own)
		if err != nil || used == 0 {
			t.Fatalf("the backlog: %d %v", used, err)
		}
		p.pubs.MaxBytes = used // the two bodies placed nowhere fill it
		if _, _, err := p.catalogueOnly(t, cpp("1.2")); !errors.Is(err, store.ErrCatalogueFull) {
			t.Fatalf("beyond the bound: %v", err)
		}
		if _, existed, err := p.catalogueOnly(t, cpp("1.1")); err != nil || !existed {
			t.Fatalf("a build it holds: %v %v", existed, err)
		}
		// an administrator's add, on the bounded service, is not bounded (spec 0053 phase 5a-3: of the
		// same source, so its body counts toward the backlog too)
		added, _, err := p.pubs.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(built(t, cpp("1.2"), "tresor_duckdb_cpp_init")),
			release.AddOptions{Name: "tresor"})
		if err != nil {
			t.Fatalf("an administrator's add: %v", err)
		}
		// purges leave the backlog: room again for a body of the same size
		for _, id := range []string{held[0].ID, added.ID} {
			if _, err := p.rel.PurgeEntry(ctx, admin, "acme", id); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := p.catalogueOnly(t, cpp("1.3")); err != nil {
			t.Fatalf("after a purge: %v", err)
		}
	})
}

// Spec 0053 phase 5a-3: the tenant's own source is licensable. A build of it records its key block
// for the tenant (source kind tenant), a key's publication and an administrator's upload alike; a
// malformed block is refused for both; a recorded key counts once its build is released.
func TestTenantKeysRecorded(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		pemKey, err := extfile.MarshalPublicKeyPEM(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		block, err := extfile.EncodeLicenseKeys(pemKey)
		if err != nil {
			t.Fatal(err)
		}
		keyed := func(version string, keyBlock []byte) *bytes.Reader {
			meta, err := extfile.EncodeMetadata(cpp(version))
			if err != nil {
				t.Fatal(err)
			}
			b := append(symtest.ELF("geo_duckdb_cpp_init"), keyBlock...)
			b = append(b, extfile.MetadataPrefix...)
			b = append(b, meta[:]...)
			return bytes.NewReader(append(b, make([]byte, extfile.SignatureSize)...))
		}
		malformed := append(append([]byte{}, block...), append([]byte("x"), block[:len(block)-12]...)...)
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", keyed("1.0", malformed), publish("geo", "1.0", "linux_amd64")); !errors.Is(err, release.ErrLicenseKeys) {
			t.Fatalf("a key's publication, a malformed block: %v", err)
		}
		if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", keyed("1.0", malformed), release.AddOptions{Name: "geo"}); !errors.Is(err, release.ErrLicenseKeys) {
			t.Fatalf("an administrator's upload, a malformed block: %v", err)
		}
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", keyed("1.0", block), publish("geo", "1.0", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", keyed("1.1", block), release.AddOptions{Name: "geo"}); err != nil {
			t.Fatal(err)
		}
		live := func() []store.KeySource {
			t.Helper()
			ks, err := en.st.TenantLicenseKeys(ctx, p.tenantID, pkgtype.DuckDBExtension, "geo", p.own)
			if err != nil {
				t.Fatal(err)
			}
			if len(ks) == 0 {
				return nil
			}
			if len(ks) != 1 || ks[0].Kid != extfile.Fingerprint(&k.PublicKey) {
				t.Fatalf("the keys: %+v", ks)
			}
			return ks[0].Sources
		}
		if srcs := live(); len(srcs) != 0 {
			t.Fatalf("live before a release: %+v", srcs)
		}
		for i, v := range []string{"1.1", "1.0"} {
			if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: v}); err != nil {
				t.Fatal(err)
			}
			if srcs := live(); len(srcs) != 1 || srcs[0].Kind != store.KeySourceTenant || srcs[0].Name != "acme" || srcs[0].Builds != i+1 {
				t.Fatalf("live once %s is released: %+v", v, srcs)
			}
		}
	})
}
