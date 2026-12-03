package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0049: a tenant's credentials on every dialect: the migrations' reader levels, a name unique
// per tenant, the key a row names, compare-and-set, the ceiling, the "in use" reads, the widened
// upstream column, and the operator's view.
func TestTenantCredentials(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		// a replica at level 57 retires a client key without reading tenant_credentials
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 58 AND min_reader = 58"); err != nil || n != 1 {
			t.Fatalf("migration 58 raises min_reader: %d %v", n, err)
		}
		// the widened column is additive: the level stays
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 59 AND min_reader = 58"); err != nil || n != 1 {
			t.Fatalf("migration 59 keeps min_reader: %d %v", n, err)
		}
		clock := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		other := store.Tenant{Name: "other"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		key := func(tenantID, c string) store.ClientKey {
			k := store.ClientKey{TenantID: tenantID, Fingerprint: "sha256:" + strings.Repeat(c, 64), SignerRef: "file:" + c, PublicKey: []byte{1}}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertClientKey(ctx, &k, "os:1:t") })
			return k
		}
		k1, k2, ko := key(tn.ID, "1"), key(tn.ID, "2"), key(other.ID, "3")
		add := func(tenantID, name, keyID string) (store.TenantCredential, error) {
			c := store.TenantCredential{TenantID: tenantID, Name: name, TokenURL: "https://idp.example/oauth2/token", ClientID: "client",
				Scope: "install", Prefix: "https://source.example/" + name, KeyID: keyID}
			err := s.InTenantTx(ctx, tenantID, []string{store.TenantUpstreamLock(tenantID)}, func(tx *store.Tx) error {
				return tx.InsertTenantCredential(ctx, &c, "token:alice")
			})
			return c, err
		}
		c1, err := add(tn.ID, "enterest", k1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if c1.ID == "" || c1.Version != 1 || !c1.CreatedAt.Equal(clock) || c1.CreatedBy != "token:alice" || !c1.ChangedAt.Equal(clock) {
			t.Fatalf("inserted: %+v", c1)
		}
		// a name is unique per tenant, not across tenants; a row names a key that exists
		if _, err := add(tn.ID, "enterest", k2.ID); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same name twice: %v", err)
		}
		if _, err := add(other.ID, "enterest", ko.ID); err != nil {
			t.Fatalf("the same name in another tenant: %v", err)
		}
		if _, err := add(tn.ID, "nokey", "00000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a key that does not exist: %v", err)
		}
		if _, err := add(tn.ID, "second", k1.ID); err != nil {
			t.Fatal(err)
		}

		// read back, by the tenant's id and by its name, inside a transaction and outside
		got, err := s.TenantCredentialOf(ctx, "acme", "enterest")
		if err != nil || got != c1 {
			t.Fatalf("read back: %+v %v, want %+v", got, err, c1)
		}
		inTx(t, s, func(tx *store.Tx) error {
			in, err := tx.TenantCredentialOf(ctx, "acme", "enterest")
			if err != nil || in != c1 {
				t.Errorf("read in a transaction: %+v %v", in, err)
			}
			byID, err := tx.GetTenantCredential(ctx, tn.ID, "enterest")
			if err != nil || byID != c1 {
				t.Errorf("read by the tenant's id: %+v %v", byID, err)
			}
			return nil
		})
		if o, err := s.TenantCredentialOf(ctx, "other", "enterest"); err != nil || o.TenantID != other.ID || o.KeyID != ko.ID {
			t.Fatalf("another tenant's row of the same name: %+v %v", o, err)
		}
		for _, miss := range [][2]string{{"acme", "nosuch"}, {"nobody", "enterest"}, {"other", "second"}} {
			if _, err := s.TenantCredentialOf(ctx, miss[0], miss[1]); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("%v: %v", miss, err)
			}
		}
		if cs, err := s.TenantCredentials(ctx, tn.ID); err != nil || len(cs) != 2 || cs[0].Name != "enterest" || cs[1].Name != "second" {
			t.Fatalf("the tenant's credentials, by name: %+v %v", cs, err)
		}

		// a change: compare-and-set, the scope and audience cleared and set
		clock = clock.Add(time.Minute)
		upd := c1
		upd.TokenURL, upd.ClientID, upd.Scope, upd.Audience, upd.KeyID = "https://idp.example/t2", "client-2", "", "aud", k2.ID
		inTx(t, s, func(tx *store.Tx) error { return tx.UpdateTenantCredential(ctx, &upd, c1.Version, "token:bob") })
		got, _ = s.TenantCredentialOf(ctx, "acme", "enterest")
		if got != upd || got.Version != 2 || got.Scope != "" || got.Audience != "aud" || got.KeyID != k2.ID || got.ChangedBy != "token:bob" ||
			!got.ChangedAt.Equal(clock) || !got.CreatedAt.Equal(c1.CreatedAt) || got.Prefix != c1.Prefix {
			t.Fatalf("changed: %+v", got)
		}
		stale := c1
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.UpdateTenantCredential(ctx, &stale, c1.Version, "token:bob") }); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale change: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteTenantCredential(ctx, c1) }); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale removal: %v", err)
		}

		// which credentials name which key
		named, err := s.CredentialsNaming(ctx, tn.ID)
		if err != nil || len(named) != 2 || strings.Join(named[k1.ID], ",") != "second" || strings.Join(named[k2.ID], ",") != "enterest" {
			t.Fatalf("credentials by key: %v %v", named, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			in, err := tx.CredentialsNaming(ctx, other.ID)
			if err != nil || len(in) != 1 || strings.Join(in[ko.ID], ",") != "enterest" {
				t.Errorf("another tenant's: %v %v", in, err)
			}
			return nil
		})

		// the widened column: an upstream names the longest tenant credential, 39 characters
		long := strings.Repeat("a", 32)
		if _, err := add(tn.ID, long, k1.ID); err != nil {
			t.Fatal(err)
		}
		up := func(tenantID, channelID, name, cred, usage, mode string) {
			u := store.Upstream{TenantID: tenantID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://source.example/" + name, ChannelID: channelID,
				Mode: mode, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: cred, Usage: usage,
				Keys: []string{"sha256:" + strings.Repeat("a", 64)}, Platforms: []string{"linux_amd64"}}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		}
		up(tn.ID, ch.ID, "wide", store.TenantCredentialRef(long), store.UsageOff, store.ModeMirror)
		up(tn.ID, ch.ID, "b-up", "tenant:enterest", store.UsageForward, store.ModeMirror)
		up(tn.ID, ch.ID, "a-up", "tenant:enterest", store.UsageOff, store.ModePullThrough)
		up(tn.ID, ch.ID, "server", "enterest", store.UsageForward, store.ModeMirror) // a configured credential of the same name
		up(tn.ID, ch.ID, "open", "", store.UsageOff, store.ModeMirror)
		inTx(t, s, func(tx *store.Tx) error {
			u, err := tx.GetUpstream(ctx, tn.ID, "wide")
			if err != nil || u.Credential != "tenant:"+long || len(u.Credential) != 39 {
				t.Errorf("a 39-character credential: %q %v", u.Credential, err)
			}
			by, err := tx.UpstreamsNaming(ctx, tn.ID, "tenant:enterest")
			if err != nil || strings.Join(by, ",") != "a-up,b-up" {
				t.Errorf("the upstreams naming a credential, by name: %v %v", by, err)
			}
			if by, err := tx.UpstreamsNaming(ctx, tn.ID, "tenant:second"); err != nil || len(by) != 0 {
				t.Errorf("a credential no upstream names: %v %v", by, err)
			}
			if by, err := tx.UpstreamsNaming(ctx, other.ID, "tenant:enterest"); err != nil || len(by) != 0 {
				t.Errorf("another tenant's credential of the same name: %v %v", by, err)
			}
			return nil
		})
		uses, err := s.CredentialUses(ctx, tn.ID)
		if err != nil || len(uses) != 2 || strings.Join(uses["enterest"], ",") != "a-up,b-up" || strings.Join(uses[long], ",") != "wide" {
			t.Fatalf("uses by credential: %v %v", uses, err)
		}

		// the operator's view: the credentials in use, each upstream with its usage and relay
		view, err := s.TenantCredentialUses(ctx)
		if err != nil || len(view) != 3 {
			t.Fatalf("the operator's view: %+v %v", view, err)
		}
		want := []store.TenantCredentialUse{
			{Tenant: "acme", Credential: long, Prefix: "https://source.example/" + long, TokenURL: "https://idp.example/oauth2/token", Upstream: "wide", Relays: true},
			{Tenant: "acme", Credential: "enterest", Prefix: c1.Prefix, TokenURL: "https://idp.example/t2", Upstream: "a-up", Relays: true},
			{Tenant: "acme", Credential: "enterest", Prefix: c1.Prefix, TokenURL: "https://idp.example/t2", Upstream: "b-up", ForwardsUsage: true, Relays: true},
		}
		for i, w := range want {
			if view[i] != w {
				t.Errorf("the operator's view [%d]: %+v, want %+v", i, view[i], w)
			}
		}

		// removal: compare-and-set; the key's foreign key holds while a row names it
		if err := store.ExecRaw(ctx, s, "DELETE FROM client_keys WHERE id = ?", k2.ID); err == nil {
			t.Fatal("a client key a credential names was deleted")
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteTenantCredential(ctx, got) })
		if _, err := s.TenantCredentialOf(ctx, "acme", "enterest"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("removed: %v", err)
		}

		// the ceiling: limits.ceilings.credentials
		defer func(c store.Ceilings) { store.SetCeilings(c) }(store.CurrentCeilings())
		ceil := store.CurrentCeilings()
		ceil.Credentials = 2 // "second" and the long one are two
		store.SetCeilings(ceil)
		if _, err := add(tn.ID, "third", k1.ID); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 2 credentials") {
			t.Fatalf("over the ceiling: %v", err)
		}
		if _, err := add(other.ID, "more", ko.ID); err != nil {
			t.Fatalf("another tenant below its ceiling: %v", err)
		}
	})
}
