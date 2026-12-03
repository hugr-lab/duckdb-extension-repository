package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0049: a tenant's client keys on every dialect: the migration's reader level, one fingerprint
// registry across channel, attestation and client keys and across tenants, a key live or retired,
// retiring compare-and-set.
func TestClientKeys(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		// an older replica's start of a deletion would not list the client keys to retire
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 57 AND min_reader = 57"); err != nil || n != 1 {
			t.Fatalf("migration 57 raises min_reader: %d %v", n, err)
		}
		clock := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		other := store.Tenant{Name: "other"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		fp := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
		add := func(tenantID, fingerprint string) (store.ClientKey, error) {
			k := store.ClientKey{TenantID: tenantID, Fingerprint: fingerprint, SignerRef: "file:" + fingerprint, PublicKey: []byte{1, 2, 3}}
			err := s.InTenantTx(ctx, tenantID, []string{store.TenantUpstreamLock(tenantID)}, func(tx *store.Tx) error {
				return tx.InsertClientKey(ctx, &k, "os:1:t")
			})
			return k, err
		}

		// one registry: a channel key and an attestation key are no client key, nor is a key twice
		addKey(t, s, ch, fp("c"), store.KeyActive)
		att := store.Key{TenantID: tn.ID, Fingerprint: fp("a"), SignerRef: "file:att", PublicKey: []byte{1}, State: store.KeyActive}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttestationKey(ctx, &att, "os:1:t") })
		for name, f := range map[string]string{"a channel key": fp("c"), "an attestation key": fp("a")} {
			if _, err := add(tn.ID, f); !errors.Is(err, store.ErrExists) {
				t.Fatalf("%s as a client key: %v", name, err)
			}
		}
		k1, err := add(tn.ID, fp("1"))
		if err != nil {
			t.Fatal(err)
		}
		if k1.ID == "" || k1.Version != 1 || k1.Retired() || !k1.CreatedAt.Equal(clock) || k1.CreatedBy != "os:1:t" {
			t.Fatalf("inserted: %+v", k1)
		}
		for name, tenantID := range map[string]string{"the same tenant": tn.ID, "another tenant": other.ID} {
			if _, err := add(tenantID, fp("1")); !errors.Is(err, store.ErrExists) {
				t.Fatalf("the same key twice, for %s: %v", name, err)
			}
		}
		// a client key is no channel key and no attestation key either
		chKey := store.Key{TenantID: tn.ID, ChannelID: ch.ID, Fingerprint: fp("1"), SignerRef: "file:x", PublicKey: []byte{1}, State: store.KeyTrusted}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertKey(ctx, &chKey, "os:1:t", false) }); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a client key as a channel key: %v", err)
		}
		attKey := store.Key{TenantID: tn.ID, Fingerprint: fp("1"), SignerRef: "file:x", PublicKey: []byte{1}, State: store.KeyTrusted}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttestationKey(ctx, &attKey, "os:1:t") }); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a client key as an attestation key: %v", err)
		}

		clock = clock.Add(time.Minute)
		k2, err := add(tn.ID, fp("2"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := add(other.ID, fp("3")); err != nil {
			t.Fatal(err)
		}

		// retiring: compare-and-set, once
		stale := k1
		clock = clock.Add(time.Minute)
		inTx(t, s, func(tx *store.Tx) error { return tx.RetireClientKey(ctx, &k1, "token:alice") })
		if !k1.Retired() || k1.Version != 2 || k1.RetiredBy != "token:alice" || !k1.RetiredAt.Equal(clock) {
			t.Fatalf("retired: %+v", k1)
		}
		for name, k := range map[string]*store.ClientKey{"a stale version": &stale, "a retired key": &k1} {
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.RetireClientKey(ctx, k, "token:alice") }); !errors.Is(err, store.ErrConflict) {
				t.Fatalf("retiring %s: %v", name, err)
			}
		}

		ks, err := s.ClientKeys(ctx, tn.ID)
		if err != nil || len(ks) != 2 || ks[0].ID != k1.ID || ks[1].ID != k2.ID {
			t.Fatalf("the tenant's keys, oldest first: %+v %v", ks, err)
		}
		if got := ks[0]; !got.Retired() || !got.RetiredAt.Equal(k1.RetiredAt) || got.RetiredBy != "token:alice" || got.Version != 2 ||
			got.Fingerprint != fp("1") || got.SignerRef != "file:"+fp("1") || string(got.PublicKey) != "\x01\x02\x03" {
			t.Fatalf("read back: %+v", got)
		}
		if got := ks[1]; got.Retired() || got.RetiredBy != "" {
			t.Fatalf("a live key: %+v", got)
		}
		var inside []store.ClientKey
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			inside, err = tx.ClientKeys(ctx, other.ID)
			return err
		})
		if len(inside) != 1 || inside[0].Fingerprint != fp("3") {
			t.Fatalf("another tenant's keys: %+v", inside)
		}
		// a retired key's fingerprint is never reused
		if _, err := add(tn.ID, fp("1")); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a retired key added again: %v", err)
		}
	})
}
