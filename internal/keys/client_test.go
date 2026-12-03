package keys_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// roles is an authorizer with three callers: the OS actor (a server administrator), "admin" (the
// administrator of tenant acme) and "auditor" (its auditor).
type roles struct{}

func (roles) Allow(_ context.Context, a authz.Actor, verb authz.Verb, r authz.Resource) error {
	switch {
	case a.Kind == authz.ActorOS:
		return nil
	case r == authz.Server || r.Tenant != "acme":
	case a.ID == "admin" && (verb == authz.VerbAdmin || verb == authz.VerbAudit):
		return nil
	case a.ID == "auditor" && verb == authz.VerbAudit:
		return nil
	}
	return authz.ErrDenied
}

var (
	tenantAdmin = authz.Actor{Kind: authz.ActorPrincipal, ID: "admin"}
	auditor     = authz.Actor{Kind: authz.ActorPrincipal, ID: "auditor"}
	stranger    = authz.Actor{Kind: authz.ActorPrincipal, ID: "stranger"}
)

// Spec 0049: who registers, reads and retires a client key; one key, one role and one tenant; a key
// live or retired; the events' members.
func TestClientKeys(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.svc.Authz = roles{}
		st := en.svc.Store
		if _, err := en.ten.CreateTenant(ctx, admin, "other", "Other", "", ""); err != nil {
			t.Fatal(err)
		}
		ref := en.keyFile(t, "client.pem")

		// pointing kista at a key is a server administrator's act
		for name, a := range map[string]authz.Actor{"a tenant's administrator": tenantAdmin, "an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.AddClient(ctx, a, "acme", ref); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s registered a key: %v", name, err)
			}
		}
		if _, err := en.svc.AddClient(ctx, admin, "nobody", ref); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown tenant: %v", err)
		}
		for _, bad := range []string{"", "file:", "file:../x.pem", "file:missing.pem", "nosuch:key"} {
			if _, err := en.svc.AddClient(ctx, admin, "acme", bad); !errors.Is(err, keys.ErrSigner) {
				t.Errorf("reference %q: %v", bad, err)
			}
		}
		k, err := en.svc.AddClient(ctx, admin, "acme", ref)
		if err != nil {
			t.Fatal(err)
		}
		sg, err := signer.Resolver{FileDir: en.dir, AllowFile: true}.Open(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKIXPublicKey(sg.Public())
		if k.Fingerprint != extfile.Fingerprint(sg.Public()) || string(k.PublicKey) != string(der) || k.Retired() || k.SignerRef != ref || k.Version != 1 {
			t.Fatalf("registered: %+v", k)
		}
		ev, err := st.LastEvent(ctx, k.TenantID, "client_key.add")
		if err != nil || ev.Subject != "client-key:"+k.ID || ev.Actor != admin.String() ||
			ev.Data != `{"fingerprint":"`+k.Fingerprint+`","key":"`+k.ID+`","scheme":"file"}` {
			t.Fatalf("client_key.add: %+v %v", ev, err)
		}

		// one key, one role, one tenant
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same key twice: %v", err)
		}
		if _, err := en.svc.AddClient(ctx, admin, "other", ref); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same key for another tenant: %v", err)
		}
		if _, err := en.svc.Add(ctx, admin, "acme", "prod", ref, false); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a client key as a channel key: %v", err)
		}
		if _, err := en.svc.AddAttestation(ctx, admin, "acme", ref, false); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a client key as an attestation key: %v", err)
		}
		ch, err := en.svc.Add(ctx, admin, "acme", "prod", en.keyFile(t, "channel.pem"), true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.AddClient(ctx, admin, "acme", "file:channel.pem"); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a channel key (%s) as a client key: %v", ch.ID, err)
		}

		// reads: the tenant's administrators and auditors
		for name, a := range map[string]authz.Actor{"the server administrator": admin, "the tenant's administrator": tenantAdmin, "its auditor": auditor} {
			if ks, err := en.svc.ListClient(ctx, a, "acme"); err != nil || len(ks) != 1 || ks[0].ID != k.ID {
				t.Fatalf("%s lists: %+v %v", name, ks, err)
			}
		}
		if _, err := en.svc.ListClient(ctx, stranger, "acme"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("a stranger lists: %v", err)
		}
		if _, err := en.svc.ListClient(ctx, tenantAdmin, "other"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("another tenant's keys: %v", err)
		}

		// the signer: the registered key, signing an assertion's digest as RS256
		opened, err := en.svc.OpenClientSigner(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		d := sha256.Sum256([]byte("header.claims"))
		sig, err := opened.Sign(ctx, extfile.BodyHash(d))
		if err != nil || rsa.VerifyPKCS1v15(sg.Public(), crypto.SHA256, d[:], sig) != nil {
			t.Fatalf("the assertion's signature: %v", err)
		}
		for name, mutate := range map[string]func(*store.ClientKey){
			"empty fingerprint": func(k *store.ClientKey) { k.Fingerprint = "" },
			"other public key":  func(k *store.ClientKey) { k.PublicKey = append([]byte{}, k.PublicKey[:len(k.PublicKey)-1]...) },
			"no public key":     func(k *store.ClientKey) { k.PublicKey = nil },
		} {
			bad := k
			mutate(&bad)
			if _, err := en.svc.OpenClientSigner(ctx, bad); !errors.Is(err, keys.ErrMismatch) {
				t.Errorf("%s: %v", name, err)
			}
		}

		// retiring: the tenant's administrator, with the key's version; once
		second, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "client2.pem"))
		if err != nil {
			t.Fatal(err)
		}
		for name, a := range map[string]authz.Actor{"an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.RetireClient(ctx, a, "acme", k.ID, 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s retired a key: %v", name, err)
			}
		}
		if _, err := en.svc.RetireClient(ctx, tenantAdmin, "acme", k.ID, k.Version+1); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale version: %v", err)
		}
		if _, err := en.svc.RetireClient(ctx, tenantAdmin, "acme", "nosuch", 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown key: %v", err)
		}
		if _, err := en.svc.RetireClient(ctx, admin, "other", k.ID, 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a key through another tenant: %v", err)
		}
		retired, err := en.svc.RetireClient(ctx, tenantAdmin, "acme", k.ID, k.Version)
		if err != nil || !retired.Retired() || retired.RetiredBy != tenantAdmin.String() || retired.Version != k.Version+1 {
			t.Fatalf("retired: %+v %v", retired, err)
		}
		ev, err = st.LastEvent(ctx, k.TenantID, "client_key.retire")
		if err != nil || ev.Subject != "client-key:"+k.ID || ev.Actor != tenantAdmin.String() ||
			ev.Data != `{"fingerprint":"`+k.Fingerprint+`","key":"`+k.ID+`"}` {
			t.Fatalf("client_key.retire: %+v %v", ev, err)
		}
		if _, err := en.svc.RetireClient(ctx, tenantAdmin, "acme", k.Fingerprint, 0); !errors.Is(err, keys.ErrState) {
			t.Fatalf("retiring twice: %v", err)
		}
		// a retired key signs nothing, and is never registered again
		if _, err := en.svc.OpenClientSigner(ctx, retired); !errors.Is(err, keys.ErrState) {
			t.Fatalf("a retired key's signer: %v", err)
		}
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); !errors.Is(err, store.ErrExists) {
			t.Fatalf("a retired key registered again: %v", err)
		}
		// by fingerprint too
		if got, err := en.svc.RetireClient(ctx, admin, "acme", second.Fingerprint, 0); err != nil || got.ID != second.ID {
			t.Fatalf("retired by fingerprint: %+v %v", got, err)
		}
		if ks, err := en.svc.ListClient(ctx, auditor, "acme"); err != nil || len(ks) != 2 || !ks[0].Retired() || !ks[1].Retired() {
			t.Fatalf("retired keys stay listed: %+v %v", ks, err)
		}

		// the key file changes under the reference: the signer fails closed
		third, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "client3.pem"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(en.dir, "client3.pem")); err != nil {
			t.Fatal(err)
		}
		en.keyFile(t, "client3.pem")
		if _, err := en.svc.OpenClientSigner(ctx, third); !errors.Is(err, keys.ErrMismatch) {
			t.Fatalf("a changed key file: %v", err)
		}
	})
}

// A tenant's live client keys are a set under limits.ceilings.signing_keys, apart from its
// channels' keys and its attestation keys; a retired key leaves the count.
func TestClientKeyCeiling(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		was := store.CurrentCeilings()
		c := was
		c.SigningKeys = 3
		store.SetCeilings(c)
		t.Cleanup(func() { store.SetCeilings(was) })
		// the other sets do not count
		if _, err := en.svc.Add(ctx, admin, "acme", "prod", en.keyFile(t, "channel.pem"), true); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.AddAttestation(ctx, admin, "acme", en.keyFile(t, "att.pem"), true); err != nil {
			t.Fatal(err)
		}
		var first store.ClientKey
		for i := range 3 {
			k, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "c"+strconv.Itoa(i)+".pem"))
			if err != nil {
				t.Fatalf("key %d: %v", i, err)
			}
			if i == 0 {
				first = k
			}
		}
		ref := en.keyFile(t, "over.pem")
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); !errors.Is(err, keys.ErrState) || !strings.Contains(err.Error(), "at most 3 live client keys") {
			t.Fatalf("over the ceiling: %v", err)
		}
		if _, err := en.svc.RetireClient(ctx, admin, "acme", first.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); err != nil {
			t.Fatalf("after a key was retired: %v", err)
		}
	})
}

// purposeOpener records the purpose a key is opened for and answers a protection tier.
type purposeOpener struct {
	signer.Resolver
	purposes *[]string
}

func (p purposeOpener) OpenPurpose(ctx context.Context, ref, purpose string) (signer.Signer, error) {
	*p.purposes = append(*p.purposes, purpose)
	if purpose != keysource.PurposeClientAssertion {
		return nil, keysource.ErrKey
	}
	return p.Open(ctx, ref)
}

func (purposeOpener) Protection(string) string { return keysource.ProtectionKubeSecret }

// A client key is opened for its own purpose, at registration and at every later open; its event
// carries the source's protection tier.
func TestClientKeyPurpose(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		var purposes []string
		en.svc.Signers = purposeOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, purposes: &purposes}
		k, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "client.pem"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.OpenClientSigner(ctx, k); err != nil {
			t.Fatal(err)
		}
		if len(purposes) != 2 || purposes[0] != keysource.PurposeClientAssertion || purposes[1] != keysource.PurposeClientAssertion {
			t.Fatalf("opened for %v", purposes)
		}
		ev, err := en.svc.Store.LastEvent(ctx, k.TenantID, "client_key.add")
		if err != nil || !strings.Contains(ev.Data, `"protection":"kubesecret","scheme":"file"`) {
			t.Fatalf("the event's protection: %+v %v", ev, err)
		}
		// a key its source marks for another purpose is refused as the caller's reference
		if _, err := en.svc.AddAttestation(ctx, admin, "acme", en.keyFile(t, "att.pem"), false); !errors.Is(err, keys.ErrSigner) {
			t.Fatalf("another purpose: %v", err)
		}
	})
}
