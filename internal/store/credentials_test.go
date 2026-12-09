package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0073 (spec 0053 phase 5b-4) on a level-72 store: a tenant's credential is refused, with
// nothing applied ("start from a fresh store"); a tenant's client key is not (its row goes, its
// fingerprint stays registered). After it: credentials with a name unique server-wide,
// allow_public, tenant_credentials and client_keys gone, min_reader 73.
func TestMigrationServerCredentials(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		level72 := func() (*store.Store, any, func(string) string) {
			s, at, id := level67(t, e)
			if err := store.MigrateTo(ctx, s, 72); err != nil {
				t.Fatal(err)
			}
			// a tenant's client key, as a bootstrap with client_key registered it
			for _, q := range [][]any{
				{"INSERT INTO key_fingerprints (fingerprint, key_id) VALUES (?, ?)", "sha256:" + strings.Repeat("c", 64), id("k")},
				{"INSERT INTO client_keys (id, tenant_id, fingerprint, signer_ref, public_key, created_at, created_by, version) " +
					"VALUES (?, ?, ?, 'file:client.pem', ?, ?, 'os:1:t', 1)", id("k"), id("t"), "sha256:" + strings.Repeat("c", 64), []byte{1}, at},
			} {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			return s, at, id
		}
		s, at, id := level72()
		if err := store.ExecRaw(ctx, s, "INSERT INTO tenant_credentials (id, tenant_id, name, token_url, client_id, prefix, key_id, version, "+
			"created_at, created_by, changed_at, changed_by) VALUES (?, ?, 'enterest', 'https://idp.example/token', 'c', 'https://src.example', ?, 1, ?, "+
			"'os:1:t', ?, 'os:1:t')", id("c"), id("t"), id("k"), at, at); err != nil {
			t.Fatal(err)
		}
		err := s.Migrate(ctx)
		if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0073_server_credentials") ||
			!strings.Contains(err.Error(), "holds a tenant's credential,") {
			t.Fatalf("a level-72 store holding a tenant's credential: %v", err)
		}
		if err := store.CheckAs(ctx, s, 72); err != nil {
			t.Fatalf("applied: %v", err)
		}

		s, _, _ = level72()
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("a store holding a tenant's client key: %v", err)
		}
		if err := store.CheckAs(ctx, s, 72); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-72 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 73 AND min_reader = 73"); err != nil || n != 1 {
			t.Fatalf("migration 0073 needs a reader at 73: %d %v", n, err)
		}
		for _, gone := range []string{"tenant_credentials", "client_keys"} {
			if _, err := store.CountRaw(ctx, s, gone, "1 = 1"); err == nil {
				t.Errorf("%s stays", gone)
			}
		}
		// the fingerprint stays registered, marked a client key's: it may become the server's client key,
		// never a channel key
		if owner, err := s.FingerprintKey(ctx, "sha256:"+strings.Repeat("c", 64)); err != nil || owner != store.ClientKeyMark {
			t.Errorf("the client key's fingerprint: %q %v", owner, err)
		}
		if err := s.ClaimClientKey(ctx, "sha256:"+strings.Repeat("c", 64)); err != nil {
			t.Errorf("a tenant's former client key as the server's: %v", err)
		}
		row := func(name string, public bool) error {
			c := store.Credential{Name: name, TokenURL: "https://idp.example/token", ClientID: "c", Prefix: "https://src.example", AllowPublic: public}
			return s.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error { return tx.InsertCredential(ctx, &c, "os:1:t") })
		}
		noErr(t, row("enterest", true))
		if err := row("enterest", false); !errors.Is(err, store.ErrExists) {
			t.Errorf("a name twice: %v", err)
		}
		if c, err := s.GetCredential(ctx, "enterest"); err != nil || !c.AllowPublic {
			t.Errorf("read through today's code: %+v %v", c, err)
		}
	})
}

// Spec 0053 phase 5b-4: the server's credential rows on every dialect: a name unique server-wide,
// allow_public, compare-and-set, the ceiling (limits.ceilings.credentials, the server's), the "in
// use" reads across tenants (a tenant in deletion left out), and the channel keys' fingerprints.
func TestCredentials(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, ch := fixture(t, s)
		other := store.Tenant{Name: "other"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		add := func(name string) (store.Credential, error) {
			c := store.Credential{Name: name, TokenURL: "https://idp.example/oauth2/token", ClientID: "client", Scope: "install",
				Prefix: "https://source.example/" + name}
			err := s.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error { return tx.InsertCredential(ctx, &c, "token:alice") })
			return c, err
		}
		c1, err := add("enterest")
		if err != nil {
			t.Fatal(err)
		}
		if c1.ID == "" || c1.Version != 1 || c1.AllowPublic || !c1.CreatedAt.Equal(clock) || c1.CreatedBy != "token:alice" || !c1.ChangedAt.Equal(clock) {
			t.Fatalf("inserted: %+v", c1)
		}
		if _, err := add("enterest"); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same name twice: %v", err)
		}
		if _, err := add("second"); err != nil {
			t.Fatal(err)
		}

		// read back, inside a transaction and outside
		if got, err := s.GetCredential(ctx, "enterest"); err != nil || got != c1 {
			t.Fatalf("read back: %+v %v, want %+v", got, err, c1)
		}
		inTx(t, s, func(tx *store.Tx) error {
			if in, err := tx.GetCredential(ctx, "enterest"); err != nil || in != c1 {
				t.Errorf("read in a transaction: %+v %v", in, err)
			}
			return nil
		})
		if _, err := s.GetCredential(ctx, "nosuch"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no row: %v", err)
		}
		if cs, err := s.Credentials(ctx); err != nil || len(cs) != 2 || cs[0].Name != "enterest" || cs[1].Name != "second" {
			t.Fatalf("the rows, by name: %+v %v", cs, err)
		}

		// a change: compare-and-set, the scope cleared, the audience and allow_public set
		clock = clock.Add(time.Minute)
		upd := c1
		upd.TokenURL, upd.ClientID, upd.Scope, upd.Audience, upd.AllowPublic = "https://idp.example/t2", "client-2", "", "aud", true
		inTx(t, s, func(tx *store.Tx) error { return tx.UpdateCredential(ctx, &upd, c1.Version, "token:bob") })
		got, _ := s.GetCredential(ctx, "enterest")
		if got != upd || got.Version != 2 || got.Scope != "" || got.Audience != "aud" || !got.AllowPublic || got.ChangedBy != "token:bob" ||
			!got.ChangedAt.Equal(clock) || !got.CreatedAt.Equal(c1.CreatedAt) || got.Prefix != c1.Prefix {
			t.Fatalf("changed: %+v", got)
		}
		stale := c1
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.UpdateCredential(ctx, &stale, c1.Version, "token:bob") }); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale change: %v", err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteCredential(ctx, c1) }); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale removal: %v", err)
		}

		// the upstreams that name a row, across tenants, by tenant and name; a file entry's name and an
		// upstream of none are no row's
		up := func(tenantID, name, cred string) {
			u := store.Upstream{TenantID: tenantID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://source.example/" + name,
				Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: cred,
				Keys: []string{"sha256:" + strings.Repeat("a", 64)}, Platforms: []string{"linux_amd64"}}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		}
		up(tn.ID, "b-up", "enterest")
		up(tn.ID, "a-up", "enterest")
		up(other.ID, "theirs", "enterest")
		up(tn.ID, "file", "configured")
		up(tn.ID, "open", "")
		inTx(t, s, func(tx *store.Tx) error {
			by, err := tx.UpstreamsNaming(ctx, "enterest")
			if err != nil || !slices.Equal(by, []store.CredentialUse{{TenantID: tn.ID, Tenant: "acme", Upstream: "a-up"},
				{TenantID: tn.ID, Tenant: "acme", Upstream: "b-up"}, {TenantID: other.ID, Tenant: "other", Upstream: "theirs"}}) {
				t.Errorf("the upstreams naming a row: %v %v", by, err)
			}
			if by, err := tx.UpstreamsNaming(ctx, "second"); err != nil || len(by) != 0 {
				t.Errorf("a row no upstream names: %v %v", by, err)
			}
			return nil
		})
		uses, err := s.CredentialUses(ctx)
		if err != nil || len(uses) != 1 || len(uses["enterest"]) != 3 || uses["configured"] != nil {
			t.Fatalf("uses by row: %v %v", uses, err)
		}
		// the upstreams that name no row (a start warns about those no file entry has either)
		if none, err := s.UpstreamsNamingNone(ctx); err != nil || len(none) != 1 || strings.Join(none["configured"], ",") != "acme/file" {
			t.Fatalf("upstreams naming no row: %v %v", none, err)
		}
		// a tenant whose deletion started is left out
		if err := store.ExecRaw(ctx, s, "UPDATE tenants SET deleting_at = created_at WHERE name = 'other'"); err != nil {
			t.Fatal(err)
		}
		if uses, err := s.CredentialUses(ctx); err != nil || len(uses["enterest"]) != 2 {
			t.Fatalf("with a tenant in deletion: %v %v", uses, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			if by, err := tx.UpstreamsNaming(ctx, "enterest"); err != nil || len(by) != 2 {
				t.Errorf("in use, with a tenant in deletion: %v %v", by, err)
			}
			return nil
		})

		// removal: compare-and-set
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteCredential(ctx, got) })
		if _, err := s.GetCredential(ctx, "enterest"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("removed: %v", err)
		}

		// the ceiling: limits.ceilings.credentials counts the server's rows
		defer func(c store.Ceilings) { store.SetCeilings(c) }(store.CurrentCeilings())
		ceil := store.CurrentCeilings()
		ceil.Credentials = 2
		store.SetCeilings(ceil)
		if _, err := add("third"); err != nil {
			t.Fatal(err)
		}
		if _, err := add("fourth"); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 2 credential rows") {
			t.Fatalf("over the ceiling: %v", err)
		}

		// the server's client key's claim: a fingerprint of none is taken, again and from a second claim
		// (another replica's), a channel key's refused, and a claimed one no channel key (the registry)
		fp := "sha256:" + strings.Repeat("e", 64)
		if err := s.ClaimClientKey(ctx, fp); err != nil {
			t.Fatal(err)
		}
		if err := s.ClaimClientKey(ctx, fp); err != nil {
			t.Fatalf("claimed again: %v", err)
		}
		if owner, err := s.FingerprintKey(ctx, fp); err != nil || owner != store.ClientKeyMark {
			t.Fatalf("the claim: %q %v", owner, err)
		}
		chKey := store.Key{TenantID: tn.ID, ChannelID: ch.ID, Fingerprint: fp, SignerRef: "file:x", PublicKey: []byte{1}, State: store.KeyTrusted}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertKey(ctx, &chKey, "os:1:t", false) }); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the client key as a channel key: %v", err)
		}
		chFP := "sha256:" + strings.Repeat("d", 64)
		addKey(t, s, ch, chFP, store.KeyActive)
		if err := s.ClaimClientKey(ctx, chFP); !errors.Is(err, store.ErrKeyTaken) {
			t.Fatalf("a channel key as the client key: %v", err)
		}
	})
}
