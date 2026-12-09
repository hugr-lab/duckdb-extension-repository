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
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// purposeOpener records the purpose a key is opened for.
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

// Spec 0053 phase 5b-4: the server's client key is opened for its own purpose, checked and probed,
// and its fingerprint claimed as the client key's; a reference that cannot be opened and an opener
// without purposes are definitive (ErrSigner); a channel key is refused, and once claimed the
// client key is refused as a channel key (one key, one role), by its fingerprint whatever process
// adds it. A tenant's client key of spec 0049 (the mark migration 0073 leaves) may become it.
func TestOpenClientKey(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		var purposes []string
		en.svc.Signers = purposeOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, purposes: &purposes}
		ref := en.keyFile(t, "client.pem")
		if en.svc.ClientKeyConfigured() || keys.NewServerClientKey("") != nil {
			t.Fatal("no reference is a client key")
		}
		if _, err := en.svc.OpenClientKey(ctx); !errors.Is(err, keys.ErrNoClientKey) {
			t.Fatalf("no client key: %v", err)
		}
		for _, bad := range []string{"file:", "file:../x.pem", "file:missing.pem", "nosuch:key"} {
			en.svc.Client = keys.NewServerClientKey(bad)
			if _, err := en.svc.OpenClientKey(ctx); !errors.Is(err, keys.ErrSigner) || errors.Is(err, keys.ErrSource) {
				t.Errorf("reference %q: %v", bad, err)
			}
		}
		purposes = nil
		en.svc.Client = keys.NewServerClientKey(ref)
		k, err := en.svc.OpenClientKey(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sg, err := signer.Resolver{FileDir: en.dir, AllowFile: true}.Open(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKIXPublicKey(sg.Public())
		if !en.svc.ClientKeyConfigured() || k.Ref != ref || k.Fingerprint != extfile.Fingerprint(sg.Public()) || string(k.PublicKey) != string(der) {
			t.Fatalf("opened: %+v", k)
		}
		if len(purposes) != 1 || purposes[0] != keysource.PurposeClientAssertion {
			t.Fatalf("opened for %v", purposes)
		}
		// opened once: the next ask answers it without opening again
		if again, err := en.svc.OpenClientKey(ctx); err != nil || again.Fingerprint != k.Fingerprint || len(purposes) != 1 {
			t.Fatalf("opened again: %+v %v %v", again, err, purposes)
		}
		if got, ok := en.svc.Client.Opened(); !ok || got.Fingerprint != k.Fingerprint {
			t.Fatalf("Opened: %+v %v", got, ok)
		}
		if owner, err := en.svc.Store.FingerprintKey(ctx, k.Fingerprint); err != nil || owner != store.ClientKeyMark {
			t.Fatalf("the client key's claim: %q %v", owner, err)
		}

		// an opener that cannot take a purpose would open it as a channel key
		plain := *en.svc
		plain.Signers = signer.Resolver{FileDir: en.dir, AllowFile: true}
		plain.Client = keys.NewServerClientKey(ref)
		if _, err := plain.OpenClientKey(ctx); !errors.Is(err, keys.ErrPurpose) || !errors.Is(err, keys.ErrSigner) {
			t.Fatalf("opened through an opener without purposes: %v", err)
		}

		// one key, one role: the client key is no channel key, from any service (the registry's), and a
		// channel key no client key
		other := *en.svc
		other.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		other.Client = nil // a process that never opened the client key (kista admin)
		if _, err := other.Add(ctx, admin, "acme", "prod", ref, true); !errors.Is(err, keys.ErrSigner) ||
			!strings.Contains(err.Error(), "is a client key") {
			t.Fatalf("the client key as a channel key: %v", err)
		}
		chRef := en.keyFile(t, "channel.pem")
		if _, err := other.Add(ctx, admin, "acme", "prod", chRef, true); err != nil {
			t.Fatal(err)
		}
		other.Client = keys.NewServerClientKey(chRef)
		if _, err := other.OpenClientKey(ctx); !errors.Is(err, keys.ErrSigner) || !strings.Contains(err.Error(), "is registered to another key") {
			t.Fatalf("a channel key as the client key: %v", err)
		}
		// a fingerprint a former key held (an attestation key's, before spec 0053) is refused too; a
		// tenant's client key's (migration 0073's mark) is taken
		for name, c := range map[string]struct {
			owner string
			ok    bool
		}{"attestation.pem": {"00000000-0000-0000-0000-00000000000a", false}, "former-client.pem": {store.ClientKeyMark, true}} {
			r := en.keyFile(t, name)
			sg, err := signer.Resolver{FileDir: en.dir, AllowFile: true}.Open(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.ExecRaw(ctx, en.svc.Store, "INSERT INTO key_fingerprints (fingerprint, key_id) VALUES (?, ?)",
				extfile.Fingerprint(sg.Public()), c.owner); err != nil {
				t.Fatal(err)
			}
			other.Client = keys.NewServerClientKey(r)
			if _, err := other.OpenClientKey(ctx); (err == nil) != c.ok || err != nil && !errors.Is(err, keys.ErrSigner) {
				t.Errorf("%s: %v", name, err)
			}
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

// Spec 0049 and spec 0053 phase 5b-4: the assertion a credential row sends: RS256 by the server's
// client key, verified here with the public key opened; aud the token endpoint and nothing else, iss
// and sub the client id, kid the 64 hex digits of the fingerprint, a minute's life, a jti never
// twice. A key source that fails when the key is first opened (a start in a KMS outage) is tried
// again at the next use (ErrSource, never ErrSigner's definitive class); no client key, a key that
// changed in its source and a key gone from it sign nothing, and the backend's words stay out of the
// error's text.
func TestSignAssertion(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		var fail error
		en.svc.Signers = failingOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, err: &fail}
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		const tokenURL = "https://idp.example/oauth2/token"
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); !errors.Is(err, keys.ErrNoClientKey) {
			t.Fatalf("no client key: %v", err)
		}
		en.keyFile(t, "client.pem")
		en.svc.Client = keys.NewServerClientKey("kms:client.pem") // a source with a backend
		// the key source fails at the first open: a transient failure, not opened, tried again
		fail = errors.New("awskms: KMS answered ThrottlingException")
		if _, err := en.svc.OpenClientKey(ctx); !errors.Is(err, keys.ErrSource) || errors.Is(err, keys.ErrSigner) {
			t.Fatalf("a throttled key source: %v", err)
		}
		var se *keys.SignerError
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); !errors.As(err, &se) || strings.Contains(err.Error(), "Throttling") {
			t.Fatalf("an assertion before the key opens: %v", err)
		}
		if _, ok := en.svc.Client.Opened(); ok {
			t.Fatal("opened through a failing source")
		}
		fail = nil
		k, err := en.svc.OpenClientKey(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pubAny, err := x509.ParsePKIXPublicKey(k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		pub := pubAny.(*rsa.PublicKey)
		seen := map[string]bool{}
		for range 20 {
			a, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now)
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
				t.Fatalf("the assertion does not verify with the client key's public key: %v", err)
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

		// the backend fails: an ErrSigner whose text never carries its words
		fail = errors.New("awskms: key arn:aws:kms:eu-central-1:123456789012:key/abc is disabled")
		_, err = en.svc.SignAssertion(ctx, "client-1", tokenURL, now)
		if !errors.As(err, &se) || !errors.Is(err, keys.ErrSigner) || se.Cause != fail || strings.Contains(err.Error(), "arn:") ||
			strings.Contains(fmt.Sprintf("%v %+v", err, err), "disabled") {
			t.Fatalf("a signer that cannot be opened: %v", err)
		}
		fail = nil
		// a key that changed in its source, then one gone from it
		if err := os.Remove(filepath.Join(en.dir, "client.pem")); err != nil {
			t.Fatal(err)
		}
		en.keyFile(t, "client.pem")
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); !errors.Is(err, keys.ErrMismatch) {
			t.Fatalf("a changed key: %v", err)
		}
		if err := os.Remove(filepath.Join(en.dir, "client.pem")); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); !errors.As(err, &se) || strings.Contains(err.Error(), "client.pem") {
			t.Fatalf("a key gone from its source: %v", err)
		}
	})
}

// countingOpener is failingOpener counting its opens; with a gate, an open says it entered and waits
// for the gate.
type countingOpener struct {
	failingOpener
	n       *atomic.Int32
	entered chan struct{}
	gate    chan struct{}
}

func (c countingOpener) OpenPurpose(ctx context.Context, ref, purpose string) (signer.Signer, error) {
	c.n.Add(1)
	if c.gate != nil {
		c.entered <- struct{}{}
		<-c.gate
	}
	return c.failingOpener.OpenPurpose(ctx, ref, purpose)
}

// Spec 0053 phase 5b-4 (coordinator's post-PR review): a late open, the start's having failed. A key
// its source refuses then (ErrKey, a key that does not exist among them) is the key's: SignAssertion
// answers a *SignerError, so a row says key/missing, and the failure is given back for FailFor before
// the source is asked again; a database error stays itself. A caller waits for another's open with
// its own context. The open that succeeds logs the fingerprint at INFO.
func TestClientKeyLateOpen(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		const tokenURL = "https://idp.example/oauth2/token"
		en.keyFile(t, "client.pem")
		var fail error
		var opens atomic.Int32
		files := failingOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, err: &fail}
		en.svc.Signers = countingOpener{failingOpener: files, n: &opens}
		var logs strings.Builder
		at := now
		en.svc.Client = keys.NewServerClientKey("kms:client.pem")
		en.svc.Client.Log, en.svc.Client.Now = slog.New(slog.NewTextHandler(&logs, nil)), func() time.Time { return at }

		fail = errors.New("awskms: KMS could not be reached") // the start's
		if _, err := en.svc.OpenClientKey(ctx); !errors.Is(err, keys.ErrSource) {
			t.Fatalf("the start's open: %v", err)
		}
		fail = fmt.Errorf("%w: awskms: KMS answered NotFoundException", keysource.ErrKey)
		var se *keys.SignerError
		for i := range 3 {
			if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); !errors.As(err, &se) || !errors.Is(err, keys.ErrSigner) ||
				strings.Contains(err.Error(), "NotFound") {
				t.Fatalf("use %d, the key not in its source: %v", i, err)
			}
		}
		if n := opens.Load(); n != 2 {
			t.Fatalf("%d opens: a definitive failure is given back, not asked for again", n)
		}
		fail = nil
		at = at.Add(keys.FailFor - time.Second)
		if _, err := en.svc.OpenClientKey(ctx); !errors.Is(err, keys.ErrSigner) || opens.Load() != 2 {
			t.Fatalf("within FailFor: %v, %d opens", err, opens.Load())
		}
		at = at.Add(time.Second)

		// a database error is itself
		real := en.svc.Store
		closed := storetest.SQLite(t)
		closed.Close()
		en.svc.Store = closed
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); err == nil || errors.As(err, &se) || errors.Is(err, keys.ErrSource) {
			t.Fatalf("a database error: %v", err)
		}
		en.svc.Store = real

		// a second caller waits for the first's open, with its own context
		entered, gate := make(chan struct{}, 1), make(chan struct{})
		en.svc.Signers = countingOpener{failingOpener: files, n: &opens, entered: entered, gate: gate}
		first := make(chan error, 1)
		go func() { _, err := en.svc.OpenClientKey(ctx); first <- err }()
		<-entered
		before := opens.Load()
		wctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err := en.svc.OpenClientKey(wctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || opens.Load() != before {
			t.Fatalf("a second caller while the first opens: %v, %d opens", err, opens.Load()-before)
		}
		close(gate)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		k, ok := en.svc.Client.Opened()
		if !ok || !strings.Contains(logs.String(), "level=INFO") || !strings.Contains(logs.String(), "opened at its first use") ||
			!strings.Contains(logs.String(), "fingerprint="+k.Fingerprint) {
			t.Fatalf("the late open's log:\n%s", logs.String())
		}
		if _, err := en.svc.SignAssertion(ctx, "client-1", tokenURL, now); err != nil {
			t.Fatal(err)
		}
	})
}
