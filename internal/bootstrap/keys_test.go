package bootstrap_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// sshKeyLine is a new Ed25519 public key's OpenSSH line, as ssh-keygen writes it in the .pub file.
func sshKeyLine(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk))) + " " + comment
}

// fingerprint is a key line's SHA256 fingerprint, as the plan names the key.
func fingerprint(t *testing.T, line string) string {
	t.Helper()
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return ssh.FingerprintSHA256(pk)
}

// keysOf are a tenant's publisher keys by fingerprint.
func (en *env) keysOf(t *testing.T, tenant string) map[string]store.PublisherKey {
	t.Helper()
	tn, err := en.st.GetTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	ks, err := en.st.PublisherKeys(ctx, tn.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.PublisherKey{}
	for _, k := range ks {
		out[k.Fingerprint] = k
	}
	return out
}

// Spec 0053 phase 5c-6 (P41): the tenant's publisher keys are made by tenant publisher-key add after
// the tenant, as system:bootstrap, with publishers.tenant_keys off too (the bootstrap is the server's
// act), an expiry counted from the apply; re-armed, a key the tenant holds unexpired is the same; one
// an administrator removed since is added again by -rearm then -adopt, as a revoked grant is; one the
// tenant holds expired is refused, nothing written.
func TestBootstrapPublisherKeys(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			en.d.Auth.TenantKeysOff = true
			k1, k2 := sshKeyLine(t, "acl-ci"), sshKeyLine(t, "tresor-ci")
			fp1, fp2 := fingerprint(t, k1), fingerprint(t, k2)
			b := section()
			b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Expires: "8760h"}, {PublicKey: k2}}
			before := time.Now()
			res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			after := time.Now()
			if err != nil || !res.Applied || planned(res.Plan, "publisher-key", fp1) != bootstrap.Create ||
				planned(res.Plan, "publisher-key", fp2) != bootstrap.Create {
				t.Fatalf("apply: %+v %v", res.Plan.Items, err)
			}
			ks := en.keysOf(t, "acme")
			if k := ks[fp1]; k.Title != "acl-ci" || k.CreatedBy != "system:bootstrap" || k.ExpiresAt.Before(before.Add(8760*time.Hour).Add(-time.Second)) ||
				k.ExpiresAt.After(after.Add(8760*time.Hour)) {
				t.Fatalf("the first key: %+v", k)
			}
			if k := ks[fp2]; k.Title != "tresor-ci" || !k.ExpiresAt.IsZero() {
				t.Fatalf("the second key: %+v", k)
			}
			if evs := en.events(t, "publisher.key.add"); len(evs) != 2 || evs[0].Subject != "tenant:acme" || evs[0].Actor != "system:bootstrap" {
				t.Fatalf("publisher.key.add: %+v", evs)
			}

			// re-armed: both the same
			cli := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			if res, err := bootstrap.Run(ctx, en.d, b, cli); err != nil || !res.Applied || res.Plan.Changes() ||
				planned(res.Plan, "publisher-key", fp1) != bootstrap.Same || planned(res.Plan, "publisher-key", fp2) != bootstrap.Same {
				t.Fatalf("the same: %+v %v", res.Plan.Items, err)
			}
			// removed by an administrator: -rearm then -adopt adds it again (serve alone does not)
			must(t, func() error {
				_, err := en.d.Auth.RemovePublisherKey(ctx, authz.OSActor(), "acme", en.keysOf(t, "acme")[fp2].ID, time.Time{})
				return err
			})
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) {
				t.Fatalf("serve added a key in a tenant it did not make: %v", err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, cli)
			if err != nil || !res.Applied || planned(res.Plan, "publisher-key", fp2) != bootstrap.Create || planned(res.Plan, "publisher-key", fp1) != bootstrap.Same {
				t.Fatalf("-rearm then -adopt: %+v %v", res.Plan.Items, err)
			}
			if ks := en.keysOf(t, "acme"); len(ks) != 2 || ks[fp2].Title != "tresor-ci" {
				t.Fatalf("the keys: %+v", ks)
			}
			// a year later the first key expired: refused, not renewed in place, nothing written
			n := len(en.events(t, ""))
			en.st.Now = func() time.Time { return time.Now().Add(8761 * time.Hour) }
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			res, err = bootstrap.Run(ctx, en.d, b, cli)
			if it, ok := refusal(res.Plan, "publisher-key", fp1); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
				!strings.Contains(it.Detail, "the tenant holds it expired") {
				t.Fatalf("an expired key: %v %+v", err, res.Plan.Items)
			}
			if got := len(en.events(t, "")); got != n+1 { // the rearm's
				t.Fatalf("a refusal wrote %d events", got-n-1)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (P41): the ceilings in force, at plan time, so the apply never meets a key
// AddPublisherKey refuses: an expiry past limits.ceilings.publisher_key_lifetime, and more unexpired
// keys than limits.ceilings.publisher_keys with the tenant's.
func TestBootstrapPublisherKeyCeilings(t *testing.T) {
	en := sqliteEnv(t)
	prev := store.CurrentCeilings()
	t.Cleanup(func() { store.SetCeilings(prev) })
	c := store.DefaultCeilings()
	c.PublisherKeyLifetime, c.PublisherKeys = 720*time.Hour, 1
	store.SetCeilings(c)
	k1, k2 := sshKeyLine(t, "a"), sshKeyLine(t, "b")
	b := section()
	b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Expires: "8760h"}}
	res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
	if it, ok := refusal(res.Plan, "publisher-key", fingerprint(t, k1)); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
		!strings.Contains(it.Detail, "a key expires within 720h0m0s") {
		t.Fatalf("past the lifetime: %v %+v", err, res.Plan.Items)
	}
	b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Expires: "720h"}, {PublicKey: k2}}
	res, err = bootstrap.Run(ctx, en.d, b, serveOpts)
	if it, ok := refusal(res.Plan, "publisher-key", "*"); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
		it.Detail != "the tenant would hold 2 unexpired publisher keys (at most 1)" {
		t.Fatalf("past the count: %v %+v", err, res.Plan.Items)
	}
	if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("written before the refusal: %v", err)
	}
	b.PublisherKeys = b.PublisherKeys[:1]
	if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
		t.Fatalf("under the ceilings: %+v %v", res.Plan.Items, err)
	}
}
