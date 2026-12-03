package keys_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
		en.svc.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true}) // opens for a purpose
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
			ev.Data != `{"fingerprint":"`+k.Fingerprint+`","key":"`+k.ID+`","protection":"file","scheme":"file"}` {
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
		other, err := st.GetTenant(ctx, "other")
		if err != nil {
			t.Fatal(err)
		}
		opened, err := en.svc.OpenClientSigner(ctx, k.TenantID, k.ID)
		if err != nil {
			t.Fatal(err)
		}
		d := sha256.Sum256([]byte("header.claims"))
		sig, err := opened.Sign(ctx, extfile.BodyHash(d))
		if err != nil || rsa.VerifyPKCS1v15(sg.Public(), crypto.SHA256, d[:], sig) != nil {
			t.Fatalf("the assertion's signature: %v", err)
		}
		// the row is read by the service: a key is opened for its own tenant only, by its id
		for name, c := range map[string][2]string{"another tenant": {other.ID, k.ID}, "an unknown key": {k.TenantID, "nosuch"},
			"a fingerprint": {k.TenantID, k.Fingerprint}} {
			if _, err := en.svc.OpenClientSigner(ctx, c[0], c[1]); !errors.Is(err, store.ErrNotFound) {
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
		if _, err := en.svc.OpenClientSigner(ctx, retired.TenantID, retired.ID); !errors.Is(err, keys.ErrState) {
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
		if _, err := en.svc.OpenClientSigner(ctx, third.TenantID, third.ID); !errors.Is(err, keys.ErrMismatch) {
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
		en.svc.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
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
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 3 live client keys") {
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
		if _, err := en.svc.OpenClientSigner(ctx, k.TenantID, k.ID); err != nil {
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

// A client key is never opened without its purpose: an opener that cannot take one would open it
// as a channel key, so it is refused, at registration and at use.
func TestClientKeyNeedsPurposeOpener(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		ref := en.keyFile(t, "client.pem")
		if _, err := en.svc.AddClient(ctx, admin, "acme", ref); !errors.Is(err, keys.ErrPurpose) || !errors.Is(err, keys.ErrSigner) {
			t.Fatalf("registered through an opener without purposes: %v", err)
		}
		withPurposes := *en.svc
		withPurposes.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		k, err := withPurposes.AddClient(ctx, admin, "acme", ref)
		if err != nil {
			t.Fatal(err)
		}
		_, err = en.svc.OpenClientSigner(ctx, k.TenantID, k.ID)
		var se *keys.SignerError
		if !errors.As(err, &se) || !errors.Is(se.Cause, keys.ErrPurpose) {
			t.Fatalf("opened through an opener without purposes: %v", err)
		}
	})
}

// failingOpener answers what a key source would: the file resolver's key, or err.
type failingOpener struct {
	signer.Resolver
	err *error
}

func (f failingOpener) OpenPurpose(ctx context.Context, ref, _ string) (signer.Signer, error) {
	if *f.err != nil {
		return nil, *f.err
	}
	_, name, _ := strings.Cut(ref, ":")
	return f.Open(ctx, "file:"+name)
}

// A failure at registration is the reference's or the key's (ErrSigner: the API's 400), or the key
// source's (ErrSource: its 503). At use, a signer that cannot be opened is an ErrSigner whose text
// never carries the backend's words.
func TestClientKeySourceFailures(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		var fail error
		en.svc.Signers = failingOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, err: &fail}
		en.keyFile(t, "client.pem")
		const ref = "kms:client.pem" // a source with a backend
		for name, c := range map[string]struct {
			err  error
			want error
		}{
			"a reference not allowed":  {fmt.Errorf("%w: not in the allow list", keysource.ErrReference), keys.ErrSigner},
			"a key the source refuses": {fmt.Errorf("%w: the key lacks the tag", keysource.ErrKey), keys.ErrSigner},
			"a throttled backend":      {errors.New("awskms: KMS answered ThrottlingException"), keys.ErrSource},
			"a timeout":                {context.DeadlineExceeded, keys.ErrSource},
		} {
			fail = c.err
			_, err := en.svc.AddClient(ctx, admin, "acme", ref)
			if !errors.Is(err, c.want) || (c.want == keys.ErrSource) == errors.Is(err, keys.ErrSigner) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// a file key has no backend: its failures are the reference's
		fail = errors.New("signer: open: no such file")
		if _, err := en.svc.AddClient(ctx, admin, "acme", "file:client.pem"); !errors.Is(err, keys.ErrSigner) || errors.Is(err, keys.ErrSource) {
			t.Errorf("a file key: %v", err)
		}
		fail = nil
		k, err := en.svc.AddClient(ctx, admin, "acme", ref)
		if err != nil {
			t.Fatal(err)
		}
		fail = errors.New("awskms: key arn:aws:kms:eu-central-1:123456789012:key/abc is disabled")
		_, err = en.svc.OpenClientSigner(ctx, k.TenantID, k.ID)
		var se *keys.SignerError
		if !errors.As(err, &se) || !errors.Is(err, keys.ErrSigner) || se.Cause != fail || strings.Contains(err.Error(), "arn:") ||
			strings.Contains(fmt.Sprintf("%v %+v", err, err), "disabled") {
			t.Fatalf("a signer that cannot be opened: %v", err)
		}
	})
}

// Two registrations at once never pass the ceiling together: the count and the insert are one
// transaction under the tenant's upstream lock. (On SQLite every transaction is exclusive; on
// PostgreSQL and SQL Server it is the lock that holds this.)
func TestClientKeyCeilingConcurrent(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		was := store.CurrentCeilings()
		c := was
		c.SigningKeys = 1
		store.SetCeilings(c)
		t.Cleanup(func() { store.SetCeilings(was) })
		en.svc.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		const n = 12
		refs := make([]string, n)
		for i := range refs {
			refs[i] = en.keyFile(t, "c"+strconv.Itoa(i)+".pem")
		}
		for round := range 3 {
			start := make(chan struct{})
			errs := make([]error, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, errs[i] = en.svc.AddClient(ctx, admin, "acme", refs[i])
				}()
			}
			close(start)
			wg.Wait()
			added := -1
			for i, err := range errs {
				switch {
				case err == nil && added < 0:
					added = i
				case err == nil:
					t.Fatalf("round %d: two keys registered over a ceiling of 1", round)
				case !errors.Is(err, store.ErrInvalid) && !errors.Is(err, store.ErrExists):
					t.Fatalf("round %d: %v", round, err)
				}
			}
			ks, err := en.svc.ListClient(ctx, admin, "acme")
			if err != nil || added < 0 {
				t.Fatalf("round %d: none registered: %v %v", round, errs, err)
			}
			live := 0
			for _, k := range ks {
				if !k.Retired() {
					live++
				}
			}
			if live != 1 {
				t.Fatalf("round %d: %d live keys over a ceiling of 1", round, live)
			}
			// make room for the next round, with fresh keys
			for _, k := range ks {
				if !k.Retired() {
					if _, err := en.svc.RetireClient(ctx, admin, "acme", k.ID, 0); err != nil {
						t.Fatal(err)
					}
				}
			}
			for i := range refs {
				refs[i] = en.keyFile(t, "r"+strconv.Itoa(round)+"c"+strconv.Itoa(i)+".pem")
			}
		}
	})
}

// Spec 0049: the assertion a tenant's credential sends: RS256 by the tenant's client key, verified
// here with the stored public key; aud the token endpoint and nothing else, iss and sub the client
// id, kid the 64 hex digits of the fingerprint, a minute's life, a jti never twice. A retired key,
// another tenant's and a key that changed in its source sign nothing.
func TestSignAssertion(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.svc.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		if _, err := en.ten.CreateTenant(ctx, admin, "other", "Other", "", ""); err != nil {
			t.Fatal(err)
		}
		k, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "client.pem"))
		if err != nil {
			t.Fatal(err)
		}
		ko, err := en.svc.AddClient(ctx, admin, "other", en.keyFile(t, "other.pem"))
		if err != nil {
			t.Fatal(err)
		}
		pubAny, err := x509.ParsePKIXPublicKey(k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		pub := pubAny.(*rsa.PublicKey)
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		const tokenURL = "https://idp.example/oauth2/token"
		seen := map[string]bool{}
		for range 20 {
			a, err := en.svc.SignAssertion(ctx, k.TenantID, k.ID, "client-1", tokenURL, now)
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(a, ".")
			if len(parts) != 3 {
				t.Fatalf("not a compact JWS: %q", a)
			}
			sig, err := base64.RawURLEncoding.DecodeString(parts[2])
			if err != nil {
				t.Fatal(err)
			}
			d := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, d[:], sig); err != nil {
				t.Fatalf("the assertion does not verify with the stored public key: %v", err)
			}
			var h map[string]string
			var cl map[string]any
			hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
			cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
			if json.Unmarshal(hb, &h) != nil || json.Unmarshal(cb, &cl) != nil {
				t.Fatalf("header or claims: %s %s", hb, cb)
			}
			if len(h) != 3 || h["alg"] != "RS256" || h["typ"] != "JWT" || h["kid"] != strings.TrimPrefix(k.Fingerprint, "sha256:") || len(h["kid"]) != 64 {
				t.Fatalf("header: %v", h)
			}
			if len(cl) != 6 || cl["iss"] != "client-1" || cl["sub"] != "client-1" || cl["aud"] != tokenURL ||
				cl["iat"] != float64(now.Unix()) || cl["exp"] != float64(now.Add(time.Minute).Unix()) {
				t.Fatalf("claims: %v", cl)
			}
			jti, _ := cl["jti"].(string)
			if len(jti) != 32 || seen[jti] {
				t.Fatalf("jti %q: empty, short or used twice", jti)
			}
			seen[jti] = true
		}

		// a key of another tenant is no key of this one: a credential signs with its own tenant's key
		if _, err := en.svc.SignAssertion(ctx, k.TenantID, ko.ID, "client-1", tokenURL, now); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("another tenant's key: %v", err)
		}
		// a key that changed in its source, then a retired one
		if err := os.Remove(filepath.Join(en.dir, "client.pem")); err != nil {
			t.Fatal(err)
		}
		en.keyFile(t, "client.pem")
		if _, err := en.svc.SignAssertion(ctx, k.TenantID, k.ID, "client-1", tokenURL, now); !errors.Is(err, keys.ErrMismatch) {
			t.Fatalf("a changed key: %v", err)
		}
		if err := os.Remove(filepath.Join(en.dir, "client.pem")); err != nil {
			t.Fatal(err)
		}
		var se *keys.SignerError
		if _, err := en.svc.SignAssertion(ctx, k.TenantID, k.ID, "client-1", tokenURL, now); !errors.As(err, &se) || strings.Contains(err.Error(), "client.pem") {
			t.Fatalf("a key gone from its source: %v", err)
		}
		if _, err := en.svc.RetireClient(ctx, admin, "acme", k.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.SignAssertion(ctx, k.TenantID, k.ID, "client-1", tokenURL, now); !errors.Is(err, keys.ErrState) {
			t.Fatalf("a retired key: %v", err)
		}
	})
}

// Spec 0049: a client key a credential names is not retired; the refusal names the credentials, and
// it goes once they are moved to another key or removed.
func TestRetireClientNamed(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.svc.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		st := en.svc.Store
		k1, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "c1.pem"))
		if err != nil {
			t.Fatal(err)
		}
		k2, err := en.svc.AddClient(ctx, admin, "acme", en.keyFile(t, "c2.pem"))
		if err != nil {
			t.Fatal(err)
		}
		cred := func(name, keyID string) store.TenantCredential {
			c := store.TenantCredential{TenantID: k1.TenantID, Name: name, TokenURL: "https://idp.example/token", ClientID: "c",
				Prefix: "https://source.example", KeyID: keyID}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertTenantCredential(ctx, &c, "os:1:t") }); err != nil {
				t.Fatal(err)
			}
			return c
		}
		b, a := cred("beta", k1.ID), cred("alpha", k1.ID)
		_, err = en.svc.RetireClient(ctx, admin, "acme", k1.ID, 0)
		if !errors.Is(err, keys.ErrState) || !strings.Contains(err.Error(), "the credentials alpha, beta") {
			t.Fatalf("retiring a key two credentials name: %v", err)
		}
		if ks, _ := en.svc.ListClient(ctx, admin, "acme"); len(ks) != 2 || ks[0].Retired() {
			t.Fatalf("the refused retire changed the key: %+v", ks)
		}
		if n, err := store.CountRaw(ctx, st, "events", "kind = 'client_key.retire'"); err != nil || n != 0 {
			t.Fatalf("a refused retire wrote an event: %d %v", n, err)
		}
		// a key no credential names goes; then one credential moved and one removed frees the other
		if _, err := en.svc.RetireClient(ctx, admin, "acme", k2.ID, 0); err != nil {
			t.Fatalf("a key no credential names: %v", err)
		}
		if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteTenantCredential(ctx, a) }); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.RetireClient(ctx, admin, "acme", k1.ID, 0); !errors.Is(err, keys.ErrState) || !strings.Contains(err.Error(), "the credentials beta") {
			t.Fatalf("one credential still names it: %v", err)
		}
		if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteTenantCredential(ctx, b) }); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.RetireClient(ctx, admin, "acme", k1.ID, 0); err != nil {
			t.Fatalf("no credential names it now: %v", err)
		}
	})
}
