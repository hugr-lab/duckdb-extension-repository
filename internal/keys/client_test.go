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
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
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

// Spec 0053 phase 5b-4: the server's client key is opened at start for its own purpose, checked and
// probed; a reference that cannot be opened, an opener without purposes and a channel key are
// refused; a channel key's add refuses the client key (one key, one role).
func TestOpenClientKey(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		var purposes []string
		en.svc.Signers = purposeOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, purposes: &purposes}
		ref := en.keyFile(t, "client.pem")
		for _, bad := range []string{"", "file:", "file:../x.pem", "file:missing.pem", "nosuch:key"} {
			if _, err := en.svc.OpenClientKey(ctx, bad); !errors.Is(err, keys.ErrSigner) {
				t.Errorf("reference %q: %v", bad, err)
			}
		}
		purposes = nil
		k, err := en.svc.OpenClientKey(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		sg, err := signer.Resolver{FileDir: en.dir, AllowFile: true}.Open(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKIXPublicKey(sg.Public())
		if !k.Configured() || k.Ref != ref || k.Fingerprint != extfile.Fingerprint(sg.Public()) || string(k.PublicKey) != string(der) {
			t.Fatalf("opened: %+v", k)
		}
		if len(purposes) != 1 || purposes[0] != keysource.PurposeClientAssertion {
			t.Fatalf("opened for %v", purposes)
		}
		if (keys.ClientKey{}).Configured() {
			t.Fatal("no reference is a client key")
		}

		// an opener that cannot take a purpose would open it as a channel key
		plain := *en.svc
		plain.Signers = signer.Resolver{FileDir: en.dir, AllowFile: true}
		if _, err := plain.OpenClientKey(ctx, ref); !errors.Is(err, keys.ErrPurpose) || !errors.Is(err, keys.ErrSigner) {
			t.Fatalf("opened through an opener without purposes: %v", err)
		}

		// one key, one role: the client key is no channel key, a channel key no client key
		withClient := *en.svc
		withClient.Signers = keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true})
		withClient.Client = k
		if _, err := withClient.Add(ctx, admin, "acme", "prod", ref, true); !errors.Is(err, keys.ErrSigner) ||
			!strings.Contains(err.Error(), "upstreams.client_key") {
			t.Fatalf("the client key as a channel key: %v", err)
		}
		chRef := en.keyFile(t, "channel.pem")
		if _, err := withClient.Add(ctx, admin, "acme", "prod", chRef, true); err != nil {
			t.Fatal(err)
		}
		if _, err := withClient.OpenClientKey(ctx, chRef); !errors.Is(err, keys.ErrSigner) || !strings.Contains(err.Error(), "is a channel key") {
			t.Fatalf("a channel key as the client key: %v", err)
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
// client key, verified here with the public key opened at start; aud the token endpoint and nothing
// else, iss and sub the client id, kid the 64 hex digits of the fingerprint, a minute's life, a jti
// never twice. No client key, a key that changed in its source and a key gone from it sign nothing,
// and the backend's words stay out of the error's text.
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
		k, err := en.svc.OpenClientKey(ctx, "kms:client.pem") // a source with a backend
		if err != nil {
			t.Fatal(err)
		}
		en.svc.Client = k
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
		var se *keys.SignerError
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
