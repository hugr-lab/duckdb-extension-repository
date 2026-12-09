package store_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// testUpstream adds a tenant's upstream (a source tests can remove, as the tenant's own cannot be).
func testUpstream(t *testing.T, s *store.Store, tn store.Tenant, name string) store.Upstream {
	t.Helper()
	u := store.Upstream{TenantID: tn.ID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://" + name + ".example",
		Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager,
		Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "*"}}}
	inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
	return u
}

// removeUpstream removes an upstream (its source with it).
func removeUpstream(t *testing.T, s *store.Store, u store.Upstream) {
	t.Helper()
	inTx(t, s, func(tx *store.Tx) error { return tx.DeleteUpstream(ctx, u, 0) })
}

// testKey is a key record with a fingerprint of its own (the store does not parse keys).
func testKey(tenantID string, i int) store.PublisherKey {
	fp := fmt.Sprintf("SHA256:%043d", i)
	return store.PublisherKey{TenantID: tenantID, Type: "ssh-ed25519", PublicKey: fmt.Sprintf("ssh-ed25519 AAAA%d", i), Fingerprint: fp,
		Title: "ci", CreatedBy: "os:1:t"}
}

// Spec 0053 phase 5a-3: a tenant's publisher keys, no publisher's: read back by fingerprint within
// the tenant, a fingerprint unique in the tenant (not across tenants), at most MaxPublisherKeys a
// tenant (limits.ceilings.publisher_keys), expired ones not counted, and at most twice it expired ones
// included; a key is removed by the tenant that holds it only.
func TestTenantKeyRecords(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		k := testKey(tn.ID, 1)
		k.ExpiresAt = time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &k) })
		got, err := s.PublisherKeyByFingerprint(ctx, tn.ID, k.Fingerprint)
		if err != nil || got.ID != k.ID || got.TenantID != tn.ID || !got.LastUsedAt.IsZero() ||
			!got.ExpiresAt.Equal(k.ExpiresAt) || got.PublicKey != k.PublicKey || got.Title != "ci" || got.Type != "ssh-ed25519" {
			t.Fatalf("by fingerprint: %+v %v", got, err)
		}
		if err := s.TouchPublisherKey(ctx, k.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.PublisherKeyByFingerprint(ctx, tn.ID, k.Fingerprint); got.LastUsedAt.IsZero() {
			t.Fatal("last used not recorded")
		}
		if _, err := s.PublisherKeyByFingerprint(ctx, tn.ID, testKey("", 2).Fingerprint); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown fingerprint: %v", err)
		}
		// a fingerprint is unique in the tenant
		same := testKey(tn.ID, 1)
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &same) }); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same key twice: %v", err)
		}
		// but not across tenants
		other := store.Tenant{Name: "other", DisplayName: "Other"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		elsewhere := testKey(other.ID, 1)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &elsewhere) })
		if got, err := s.PublisherKeyByFingerprint(ctx, tn.ID, k.Fingerprint); err != nil || got.ID != k.ID {
			t.Fatalf("the lookup crossed tenants: %+v %v", got, err)
		}
		// another tenant's key id is not found under this one
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.DeletePublisherKey(ctx, other.ID, k.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a key under another tenant: %v", err)
		}
		for name, bad := range map[string]store.PublisherKey{
			"fingerprint": {TenantID: tn.ID, Type: "ssh-ed25519", PublicKey: "x", Fingerprint: "MD5:aa"},
			"no key":      {TenantID: tn.ID, Type: "ssh-ed25519", Fingerprint: testKey("", 3).Fingerprint},
		} {
			b := bad
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &b) }); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// at most MaxPublisherKeys unexpired keys a tenant (the first one counts); an expired key does
		// not count, so a tenant at the ceiling rotates
		defer func(n int) { store.MaxPublisherKeys = n }(store.MaxPublisherKeys)
		store.MaxPublisherKeys = 4
		expired := testKey(tn.ID, 99)
		expired.ExpiresAt = s.Now().Add(-time.Hour)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &expired) })
		for i := range store.MaxPublisherKeys - 1 {
			n := testKey(tn.ID, 100+i)
			if i == 0 {
				n.ExpiresAt = s.Now().Add(time.Hour) // not yet expired: it counts
			}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &n) })
		}
		over := testKey(tn.ID, 200)
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &over) }); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a key past the ceiling: %v", err)
		}
		if ks, err := s.PublisherKeys(ctx, tn.ID); err != nil || len(ks) != store.MaxPublisherKeys+1 || ks[0].ID != k.ID {
			t.Fatalf("keys: %d %v", len(ks), err)
		}
		// every key a tenant holds, expired ones included, is at most twice the ceiling: past it an add
		// is refused, naming the expired keys to remove (nothing removes them by itself)
		var stale []store.PublisherKey
		for i := range 2*store.MaxPublisherKeys - 1 { // "other" holds one unexpired key already
			x := testKey(other.ID, 300+i)
			x.ExpiresAt = s.Now().Add(-time.Hour)
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &x) })
			stale = append(stale, x)
		}
		fresh := testKey(other.ID, 400)
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &fresh) }); !errors.Is(err, store.ErrInvalid) ||
			!strings.Contains(err.Error(), "remove its expired keys") {
			t.Fatalf("a key past twice the ceiling, expired ones counted: %v", err)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.DeletePublisherKey(ctx, other.ID, stale[0].ID); return err })
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &fresh) })
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.DeletePublisherKey(ctx, tn.ID, k.ID); return err })
		if _, err := s.PublisherKeyByFingerprint(ctx, tn.ID, k.Fingerprint); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a removed key: %v", err)
		}
	})
}

// Spec 0053 phase 5a-3: a grant names an issuer's principal; the kind publisher, and a grant without
// an issuer, are refused; phase 5b-1: so is the verb publish.
func TestGrantsIssuerOnly(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		for name, bad := range map[string]store.Grant{
			"publisher": {TenantID: tn.ID, Kind: "publisher", Value: "p", Verbs: []string{"install"}},
			"no issuer": {TenantID: tn.ID, Kind: store.PrincipalSubject, Value: "x", Verbs: []string{"install"}},
			"publish":   {TenantID: tn.ID, IssuerID: "i", Kind: store.PrincipalSubject, Value: "x", Verbs: []string{"publish"}},
		} {
			b := bad
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertGrant(ctx, &b) }); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}
