package bootstrap_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// itemDetail is the plan's detail of an item, "" when it has none.
func itemDetail(p bootstrap.Plan, kind, name string) string {
	if i := itemIndex(p, kind, name); i >= 0 {
		return p.Items[i].Detail
	}
	return ""
}

// Spec 0053 phase 5c-6 (P41): the tenant's publisher keys are made by tenant publisher-key add after
// the tenant, as the bootstrap's actor, with publishers.tenant_keys off too (the bootstrap is the
// server's act), a lifetime counted from the apply; re-armed, a key the tenant holds is the same; one
// an administrator removed since is added again by -rearm then -adopt, as a revoked grant is, the
// plan saying who removed it; one the tenant holds expired is the same, not renewed, and blocks no
// apply (the coordinator's review).
func TestBootstrapPublisherKeys(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			en.d.Auth.TenantKeysOff = true
			k1, k2 := sshKeyLine(t, "acl-ci"), sshKeyLine(t, "tresor-ci")
			fp1, fp2 := fingerprint(t, k1), fingerprint(t, k2)
			b := section()
			b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Lifetime: "8760h"}, {PublicKey: k2}}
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
			var data struct{ Created map[string][]string }
			_ = json.Unmarshal([]byte(en.events(t, "bootstrap.apply")[0].Data), &data)
			if got := data.Created["publisher-key"]; len(got) != 2 || !slices.Contains(got, fp1) || !slices.Contains(got, fp2) {
				t.Fatalf("bootstrap.apply's created: %v", data.Created)
			}

			// re-armed: both the same
			cli := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			if res, err := bootstrap.Run(ctx, en.d, b, cli); err != nil || !res.Applied || res.Plan.Changes() ||
				planned(res.Plan, "publisher-key", fp1) != bootstrap.Same || planned(res.Plan, "publisher-key", fp2) != bootstrap.Same {
				t.Fatalf("the same: %+v %v", res.Plan.Items, err)
			}
			// removed by an administrator (no take_back_since): -rearm then -adopt adds it again, the plan
			// saying when and by whom it was removed (serve alone does not add it)
			must(t, func() error {
				_, err := en.d.Auth.RemovePublisherKey(ctx, authz.OSActor(), "acme", en.keysOf(t, "acme")[fp2].ID, time.Time{})
				return err
			})
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) {
				t.Fatalf("serve added a key in a tenant it did not make: %v", err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, cli)
			if err != nil || !res.Applied || planned(res.Plan, "publisher-key", fp2) != bootstrap.Create || planned(res.Plan, "publisher-key", fp1) != bootstrap.Same ||
				!strings.HasPrefix(itemDetail(res.Plan, "publisher-key", fp2), "removed ") ||
				!strings.HasSuffix(itemDetail(res.Plan, "publisher-key", fp2), " by "+authz.OSActor().String()+"; added again, never expires") {
				t.Fatalf("-rearm then -adopt: %+v %v", res.Plan.Items, err)
			}
			if ks := en.keysOf(t, "acme"); len(ks) != 2 || ks[fp2].Title != "tresor-ci" {
				t.Fatalf("the keys: %+v", ks)
			}
			// a year later the first key expired: the same, not renewed, and the apply goes on
			en.st.Now = func() time.Time { return time.Now().Add(8761 * time.Hour) }
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			res, err = bootstrap.Run(ctx, en.d, b, cli)
			if err != nil || !res.Applied || planned(res.Plan, "publisher-key", fp1) != bootstrap.Same ||
				!strings.HasPrefix(itemDetail(res.Plan, "publisher-key", fp1), "expired ") ||
				!strings.HasSuffix(itemDetail(res.Plan, "publisher-key", fp1), ": not renewed; rotate it (a new key in the section)") {
				t.Fatalf("an expired key: %v %+v", err, res.Plan.Items)
			}
			if ks := en.keysOf(t, "acme"); len(ks) != 2 || ks[fp1].ExpiresAt.After(after.Add(8760*time.Hour)) {
				t.Fatalf("the expired key was renewed: %+v", ks)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (the coordinator's review): a key the tenant removed as stolen (with
// take_back_since) is never added again: -rearm then -adopt refuses the section, nothing written,
// until the key is taken out of it; serve after -rearm too; the tenant's overflow prune keeps the
// removal's event (the coordinator's post-PR review).
func TestBootstrapStolenKey(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			k1, k2 := sshKeyLine(t, "acl-ci"), sshKeyLine(t, "tresor-ci")
			fp1 := fingerprint(t, k1)
			b := section()
			b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1}, {PublicKey: k2}}
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res, err)
			}
			must(t, func() error {
				_, err := en.d.Auth.RemovePublisherKey(ctx, authz.OSActor(), "acme", en.keysOf(t, "acme")[fp1].ID, time.Now().Add(-time.Hour))
				return err
			})
			// more removals since than a page of the events read: the stolen key's is found past the first
			tn, err := en.st.GetTenant(ctx, "acme")
			if err != nil {
				t.Fatal(err)
			}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					for i := range 500 {
						if err := tx.Event(ctx, tn.ID, "os:1:test", "publisher.key.remove", "tenant:acme",
							map[string]any{"key": store.NewID(), "fingerprint": fmt.Sprintf("SHA256:other-%d", i)}); err != nil {
							return err
						}
					}
					return nil
				})
			})
			// later events of the tenant, and its overflow pruned: the removals stay
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					for range 20 {
						if err := tx.Event(ctx, tn.ID, "os:1:test", "tenant.resume", "tenant:acme", map[string]any{}); err != nil {
							return err
						}
					}
					return nil
				})
			})
			if _, _, err := en.st.PruneTenantOverflow(ctx, 505, 100); err != nil {
				t.Fatal(err)
			}
			if evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "tenant.resume", Limit: 100}); err != nil || len(evs) == 20 {
				t.Fatalf("the overflow pruned nothing: %d %v", len(evs), err)
			}
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			n := len(en.events(t, ""))
			for _, o := range []bootstrap.Options{{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}, serveOpts} {
				res, err := bootstrap.Run(ctx, en.d, b, o)
				if it, ok := refusal(res.Plan, "publisher-key", fp1); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
					!strings.HasPrefix(it.Detail, "removed as stolen at ") || !strings.HasSuffix(it.Detail, ": take it out of the section") {
					t.Fatalf("a stolen key: %v %+v", err, res.Plan.Items)
				}
			}
			if _, ok := en.keysOf(t, "acme")[fp1]; ok || len(en.events(t, "")) != n {
				t.Fatal("the stolen key was added again, or the refusal wrote")
			}
			// taken out of the section: applied
			b.PublisherKeys = b.PublisherKeys[1:]
			if res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}); err != nil || !res.Applied {
				t.Fatalf("without it: %+v %v", res.Plan.Items, err)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (the coordinator's post-PR review): a key added again by an administrator
// after its removal as stolen is no longer marked stolen; its later plain removal plans the key made
// again, naming the newest removal's time and actor, not the stolen one's.
func TestBootstrapKeyReadded(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			k1 := sshKeyLine(t, "acl-ci")
			fp1 := fingerprint(t, k1)
			b := section()
			b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1}}
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res, err)
			}
			at := func(h int) time.Time { return time.Date(2027, 1, 1, h, 0, 0, 0, time.UTC) }
			alice, bob := authz.Actor{Kind: authz.ActorOS, ID: "1:alice"}, authz.Actor{Kind: authz.ActorOS, ID: "2:bob"}
			en.st.Now = func() time.Time { return at(1) }
			must(t, func() error {
				_, err := en.d.Auth.RemovePublisherKey(ctx, alice, "acme", en.keysOf(t, "acme")[fp1].ID, at(1).Add(-time.Hour))
				return err
			})
			en.st.Now = func() time.Time { return at(2) }
			must(t, func() error { _, err := en.d.Auth.AddPublisherKey(ctx, alice, "acme", k1, time.Time{}); return err })
			en.st.Now = func() time.Time { return at(3) }
			must(t, func() error {
				_, err := en.d.Auth.RemovePublisherKey(ctx, bob, "acme", en.keysOf(t, "acme")[fp1].ID, time.Time{})
				return err
			})
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			p, err := bootstrap.Check(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Adopt: true})
			if err != nil || planned(p, "publisher-key", fp1) != bootstrap.Create ||
				itemDetail(p, "publisher-key", fp1) != "removed 2027-01-01T03:00:00Z by os:2:bob; added again, never expires" {
				t.Fatalf("a re-added key removed again: %+v %v", p.Items, err)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (P41): the ceilings in force, at plan time, so the apply never meets a key
// AddPublisherKey refuses: a lifetime past limits.ceilings.publisher_key_lifetime, more unexpired
// keys than limits.ceilings.publisher_keys with the tenant's, and more keys than twice it with the
// tenant's expired ones (the coordinator's review), each counted as InsertPublisherKey counts them.
func TestBootstrapPublisherKeyCeilings(t *testing.T) {
	en := sqliteEnv(t)
	prev := store.CurrentCeilings()
	t.Cleanup(func() { store.SetCeilings(prev) })
	c := store.DefaultCeilings()
	c.PublisherKeyLifetime, c.PublisherKeys = 720*time.Hour, 1
	store.SetCeilings(c)
	k1, k2 := sshKeyLine(t, "a"), sshKeyLine(t, "b")
	b := section()
	b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Lifetime: "8760h"}}
	res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
	if it, ok := refusal(res.Plan, "publisher-key", fingerprint(t, k1)); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
		!strings.Contains(it.Detail, "a key expires within 720h0m0s") {
		t.Fatalf("past the lifetime: %v %+v", err, res.Plan.Items)
	}
	// under a minute (the configuration refuses it too): the key would expire before it is added
	b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Lifetime: "30s"}}
	res, err = bootstrap.Run(ctx, en.d, b, serveOpts)
	if it, ok := refusal(res.Plan, "publisher-key", fingerprint(t, k1)); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
		!strings.Contains(it.Detail, `lifetime "30s" is under 1m0s`) {
		t.Fatalf("under a minute: %v %+v", err, res.Plan.Items)
	}
	b.PublisherKeys = []config.BootstrapPublisherKey{{PublicKey: k1, Lifetime: "720h"}, {PublicKey: k2}}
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

	// a tenant holding expired keys: they count against twice the ceiling, not against it
	en2 := sqliteEnv(t)
	c.PublisherKeys = 2
	store.SetCeilings(c)
	cli := authz.OSActor()
	must(t, func() error { _, err := en2.d.Tenants.CreateTenant(ctx, cli, "acme", "Acme"); return err })
	add := func(exp time.Time) {
		t.Helper()
		must(t, func() error {
			_, err := en2.d.Auth.AddPublisherKey(ctx, cli, "acme", sshKeyLine(t, "held"), exp)
			return err
		})
	}
	add(time.Now().Add(time.Hour))
	add(time.Now().Add(time.Hour))
	en2.st.Now = func() time.Time { return time.Now().Add(2 * time.Hour) } // both expired
	add(time.Time{})                                                       // and one that never expires
	plan := func(keys ...string) bootstrap.Plan {
		t.Helper()
		s := section()
		s.Channels, s.Issuer, s.Grants, s.Tenant.Audiences = nil, nil, nil, nil
		for _, k := range keys {
			s.PublisherKeys = append(s.PublisherKeys, config.BootstrapPublisherKey{PublicKey: k})
		}
		p, err := bootstrap.Check(ctx, en2.d, s, bootstrap.Options{Actor: cli, Adopt: true})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// one unexpired held and one added: 2, the ceiling; 3 held and one added: 4, twice it
	if p := plan(sshKeyLine(t, "d")); len(p.Refusals()) != 0 {
		t.Fatalf("at the ceilings: %+v", p.Items)
	}
	if p := plan(sshKeyLine(t, "d"), sshKeyLine(t, "e")); planned(p, "publisher-key", "*") != bootstrap.Refused ||
		itemDetail(p, "publisher-key", "*") != "the tenant would hold 3 unexpired publisher keys (at most 2)" {
		t.Fatalf("past the unexpired count: %+v", p.Items)
	}
	add(time.Now().Add(3 * time.Hour)) // a third key expiring (the store's clock is 2h ahead)
	en2.st.Now = func() time.Time { return time.Now().Add(4 * time.Hour) }
	if p := plan(sshKeyLine(t, "d")); planned(p, "publisher-key", "*") != bootstrap.Refused ||
		itemDetail(p, "publisher-key", "*") != "the tenant would hold 5 publisher keys, expired ones included (at most 4)" {
		t.Fatalf("past twice the count: %+v", p.Items)
	}
}
