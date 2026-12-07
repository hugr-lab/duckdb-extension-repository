package api_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0037, narrowed by spec 0053 phase 2: a licence older (by iat) than one its entry holds from
// the same issuer for the same holder is refused (rule older), on an import and a replacement alike,
// before the stored one is compared (no 409 without If-Match). An equal iat is not older; a later
// licence in another entry, one past its grace, and one under a refused key do not block.
func TestLicenceOlder(t *testing.T) {
	m := newMgmt(t)
	tom := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	const CI = T + "/licenses?source=publisher:ci"
	const L = T + "/licenses/tresor?source=publisher:ci"
	tid := m.tenantID(t)
	now := time.Now().Unix()
	lic := func(plan string, iat int64) string {
		return vectors.Sign(m.licKey, vectors.Header(m.licKey), fmt.Sprintf(
			`{"v":1,"iss":"https://issuer.example","jti":"lic-%s-%d","sub":"acme","ext":"tresor","plan":%q,"iat":%d,"exp":%d}`,
			plan, iat, plan, iat, now+86400))
	}
	call := func(want int, method, path, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tom, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	older := func(r resp, in string) {
		t.Helper()
		if d := fmt.Sprint(r.json(t)["detail"]); r.status != 400 || !strings.Contains(d, "the licence is refused (older)") || !strings.Contains(d, in) {
			t.Fatalf("not refused as older (from %s): %d %s", in, r.status, r.body)
		}
	}
	// put stores a licence of tresor from the issuer for the holder as is, in place of the entry's
	put := func(entry, plan, key string, iat, graceUntil int64) {
		t.Helper()
		l := store.License{TenantID: tid, PackageType: pkgtype.Default, Name: "tresor", Entry: entry, LicenseID: "lic-" + plan,
			Issuer: "https://issuer.example", HolderID: "acme", Plan: plan, Token: lic(plan, iat), Key: key, IssuedAt: iat,
			ExpiresAt: graceUntil - 1, GraceUntil: graceUntil, Source: store.LicenseImport, Visibility: store.Private, Actor: "os:1:t"}
		if err := m.st.InTenantTx(ctx, tid, []string{store.LicenseLock(tid)}, func(tx *store.Tx) error {
			stored, err := tx.GetLicense(ctx, tid, pkgtype.Default, "tresor", entry)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			return tx.PutLicense(ctx, &l, stored.Version)
		}); err != nil {
			t.Fatal(err)
		}
	}
	kid, err := storetest.LicenseKey(ctx, m.st, tid, "tresor", store.KeySourcePublisher, "ci", &m.licKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var twin store.Publisher
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		twin = store.Publisher{TenantID: tid, Name: "twin", CreatedBy: "os:1:t"}
		return tx.InsertPublisher(ctx, &twin)
	}); err != nil {
		t.Fatal(err)
	}

	// refused on an import and on a replacement, before the stored licence is compared
	etag := call(201, "POST", CI, lic("pro", now-60)).header.Get("ETag")
	older(m.call(t, "POST", CI, tom, lic("old", now-120)), "publisher:ci")
	older(m.call(t, "POST", CI, tom, lic("old", now-120), "If-Match", etag), "publisher:ci")
	// an equal iat is not older
	etag = call(200, "POST", CI, lic("pro", now-60), "If-Match", etag).header.Get("ETag")
	// a later licence in another entry is not compared
	put(store.PublisherSource(twin.ID), "twin", kid, now-10, now+86400)
	call(200, "POST", CI, lic("pro2", now-50), "If-Match", etag)
	// a later licence in the entry past its grace counts no more
	put(store.PublisherSource(m.ciID(t)), "past", kid, now-30, now-1)
	call(200, "POST", CI, lic("after-past", now-40), "If-Match", "*")
	// a later licence in the entry under a refused key counts no more
	put(store.PublisherSource(m.ciID(t)), "refused-key", "kid-refused", now-20, now+86400)
	older(m.call(t, "POST", CI, tom, lic("under-refused", now-25), "If-Match", "*"), "publisher:ci")
	m.lic.Refuse = map[string]bool{"kid-refused": true}
	t.Cleanup(func() { m.lic.Refuse = nil })
	if r := call(200, "POST", CI, lic("under-refused", now-25), "If-Match", "*"); r.json(t)["plan"] != "under-refused" {
		t.Fatalf("the import over a licence under a refused key: %s", r.body)
	}
	if r := call(200, "GET", L, ""); r.json(t)["plan"] != "under-refused" {
		t.Fatalf("the entry's licence: %s", r.body)
	}
}

// ciID is the publisher ci's id in acme.
func (m *mgmt) ciID(t *testing.T) string {
	t.Helper()
	var id string
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		p, err := tx.GetPublisher(ctx, m.tenantID(t), "ci")
		id = p.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}
