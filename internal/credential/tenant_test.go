package credential_test

import (
	"bytes"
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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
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
	osAdmin     = authz.Actor{Kind: authz.ActorOS, ID: "1:test"}
	tenantAdmin = authz.Actor{Kind: authz.ActorPrincipal, ID: "admin"}
	auditor     = authz.Actor{Kind: authz.ActorPrincipal, ID: "auditor"}
	stranger    = authz.Actor{Kind: authz.ActorPrincipal, ID: "stranger"}
)

// idp is a fake token endpoint behind the tenants' poster: it records each request and answers as
// answer says (a 200 with a token by default).
type idp struct {
	mu     sync.Mutex
	urls   []string
	forms  []url.Values
	answer func(n int) (status int, body string, date time.Time, err error)
}

func (i *idp) PostFormDate(_ context.Context, raw string, form url.Values) (int, []byte, time.Time, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.urls, i.forms = append(i.urls, raw), append(i.forms, form)
	if i.answer == nil {
		return 200, []byte(fmt.Sprintf(`{"access_token":"tok-%d","expires_in":600}`, len(i.forms))), time.Time{}, nil
	}
	st, body, date, err := i.answer(len(i.forms))
	return st, []byte(body), date, err
}

func (i *idp) requests() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.forms)
}

func (i *idp) last() (string, url.Values) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.urls[len(i.urls)-1], i.forms[len(i.forms)-1]
}

type tenv struct {
	st          *store.Store
	ks          *keys.Service
	svc         *credential.Service
	tc          *credential.Tenants
	res         *credential.Resolver
	idp         *idp
	mu          sync.Mutex
	clock       time.Time
	acme, other store.Tenant
	channel     store.Channel
	key         store.ClientKey // acme's
	otherKey    store.ClientKey
	dir         string
	logs        *bytes.Buffer
}

func (en *tenv) now() time.Time {
	en.mu.Lock()
	defer en.mu.Unlock()
	return en.clock
}

func (en *tenv) advance(d time.Duration) {
	en.mu.Lock()
	defer en.mu.Unlock()
	en.clock = en.clock.Add(d)
}

func (en *tenv) addKey(t *testing.T, tenant, file string) store.ClientKey {
	t.Helper()
	if err := signer.GenerateKeyFile(filepath.Join(en.dir, file)); err != nil {
		t.Fatal(err)
	}
	k, err := en.ks.AddClient(ctx, osAdmin, tenant, "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newTenv(t *testing.T, e storetest.Engine) *tenv {
	t.Helper()
	en := &tenv{st: e.Open(t), idp: &idp{}, clock: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), dir: t.TempDir(), logs: &bytes.Buffer{}}
	en.st.Now = en.now
	en.acme, en.other = store.Tenant{Name: "acme", DisplayName: "Acme"}, store.Tenant{Name: "other", DisplayName: "Other"}
	en.channel = store.Channel{Name: "prod", Kind: store.ChannelSigned}
	if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.CreateTenant(ctx, &en.acme); err != nil {
			return err
		}
		if err := tx.CreateTenant(ctx, &en.other); err != nil {
			return err
		}
		en.channel.TenantID = en.acme.ID
		return tx.CreateChannel(ctx, &en.channel)
	}); err != nil {
		t.Fatal(err)
	}
	en.ks = &keys.Service{Store: en.st, Signers: keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true}), Authz: roles{}}
	en.key, en.otherKey = en.addKey(t, "acme", "acme.pem"), en.addKey(t, "other", "other.pem")
	log := slog.New(slog.NewTextHandler(en.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	en.tc = &credential.Tenants{Store: en.st, Post: en.idp, Keys: en.ks, Now: en.now, Log: log}
	en.res = &credential.Resolver{Tenants: en.tc}
	en.svc = &credential.Service{Store: en.st, Authz: roles{}, Tenants: en.tc, Log: log}
	return en
}

func tenants(t *testing.T, f func(t *testing.T, en *tenv)) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) { f(t, newTenv(t, e)) })
	}
}

const (
	tokenURL = "https://idp.example/oauth2/token"
	prefix   = "https://source.example/acme"
)

func spec(name string) credential.Spec {
	return credential.Spec{Name: name, TokenURL: tokenURL, ClientID: "client-1", Prefix: prefix}
}

func (en *tenv) add(t *testing.T, sp credential.Spec) credential.View {
	t.Helper()
	v, err := en.svc.Add(ctx, tenantAdmin, "acme", sp)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// upstream records an upstream of acme naming a credential.
func (en *tenv) upstream(t *testing.T, name, cred string) {
	t.Helper()
	u := store.Upstream{TenantID: en.acme.ID, Name: name, Kind: store.UpstreamRepo, Prefix: prefix + "/" + name, ChannelID: en.channel.ID,
		Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: cred,
		Keys: []string{"sha256:" + strings.Repeat("a", 64)}, Platforms: []string{"linux_amd64"}}
	if err := en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) }); err != nil {
		t.Fatal(err)
	}
}

// Spec 0049: how an upstream names a tenant's credential: exactly "tenant:" and a name of the
// grammar; anything else is not one.
func TestTenantName(t *testing.T) {
	for in, want := range map[string]string{
		"tenant:enterest":                     "enterest",
		"tenant:a":                            "a",
		"tenant:a-1":                          "a-1",
		"tenant:" + strings.Repeat("a", 32):   strings.Repeat("a", 32),
		"tenant:" + strings.Repeat("a", 33):   "",
		"tenant:":                             "",
		"tenant":                              "",
		"enterest":                            "",
		"Tenant:enterest":                     "",
		"TENANT:enterest":                     "",
		"tenant:Enterest":                     "",
		"tenant:1abc":                         "",
		"tenant:-abc":                         "",
		"tenant:a:b":                          "",
		"tenant:tenant:a":                     "",
		"tenant: a":                           "",
		" tenant:a":                           "",
		"tenant:a ":                           "",
		"tenant:a\n":                          "",
		"tenant:a_b":                          "",
		"bundle:https://source.example":       "",
		"bundle:tenant:a":                     "",
		"":                                    "",
		"tenant:a/b":                          "",
		"tenant:\u0430":                       "", // a Cyrillic letter
		"tenant:a\x00":                        "",
		"tenant:" + strings.Repeat("a", 1000): "",
	} {
		got, ok := credential.TenantName(in)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}

// Spec 0049: the one resolver: a bare name is a configured credential and tenant:<name> the
// tenant's row, also when both have the same name; another tenant's row, a prefix the row does not
// cover and a name that is no tenant credential are today's answers; a failed read is itself.
func TestResolver(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		reg, err := credential.New([]config.Credential{{Name: "enterest", Tenants: []string{"acme"}, Prefixes: []string{prefix},
			Kind: "token_file", TokenFile: write(t, "token", "configured-token")}}, credential.Deps{})
		if err != nil {
			t.Fatal(err)
		}
		en.res.Configured = reg
		en.add(t, spec("enterest"))
		// a row of another tenant, under the same prefix
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
			c := store.TenantCredential{TenantID: en.other.ID, Name: "theirs", TokenURL: tokenURL, ClientID: "c", Prefix: prefix, KeyID: en.otherKey.ID}
			return tx.InsertTenantCredential(ctx, &c, "os:1:t")
		}); err != nil {
			t.Fatal(err)
		}

		// the same name, two credentials: the form of the name alone decides
		c, err := en.res.For(ctx, "enterest", "acme", prefix+"/prod")
		if err != nil {
			t.Fatal(err)
		}
		if tok, err := c.Token(ctx); err != nil || tok != "configured-token" || en.idp.requests() != 0 {
			t.Fatalf("a bare name is the configured credential: %q %v", tok, err)
		}
		c, err = en.res.For(ctx, "tenant:enterest", "acme", prefix+"/prod")
		if err != nil || c.Name != "tenant:enterest" {
			t.Fatalf("tenant:enterest: %+v %v", c, err)
		}
		if tok, err := c.Token(ctx); err != nil || tok != "tok-1" || en.idp.requests() != 1 {
			t.Fatalf("tenant:<name> is the tenant's row: %q %v", tok, err)
		}

		// unknown: a row of another tenant, no row, and every name that is no tenant credential
		for _, name := range []string{"tenant:theirs", "tenant:nosuch", "bundle:" + prefix, "Tenant:enterest", "tenant:", "tenant:Enterest",
			"tenant:enterest:x", "tenant:" + strings.Repeat("a", 33), "nosuch", ""} {
			_, err := en.res.For(ctx, name, "acme", prefix)
			if !errors.Is(err, credential.ErrUnknown) || !credential.NotConfigured(err) {
				t.Errorf("%q: %v, want unknown", name, err)
			}
		}
		if _, err := en.res.For(ctx, "tenant:theirs", "other", prefix); err != nil {
			t.Fatalf("its own tenant resolves it: %v", err)
		}
		if _, err := en.res.For(ctx, "tenant:enterest", "other", prefix); !errors.Is(err, credential.ErrUnknown) {
			t.Fatalf("tenant:<name> carries no tenant: another tenant's upstream does not reach it: %v", err)
		}
		// a prefix the row does not cover: on a segment boundary, the same host and port, https
		for p, covered := range map[string]bool{prefix: true, prefix + "/prod": true, prefix + "corp/prod": false,
			"https://source.example/beta": false, "https://source.example": false, "https://source.example:8443/acme": false,
			"http://source.example/acme": false, "https://other.example/acme": false, "https://source.example/acme/../beta": false} {
			_, err := en.res.For(ctx, "tenant:enterest", "acme", p)
			if covered != (err == nil) || !covered && (!errors.Is(err, credential.ErrNotAllowed) || !credential.NotConfigured(err)) {
				t.Errorf("prefix %s: %v, covered %v", p, err, covered)
			}
		}

		// a failed read is itself, never "not configured"
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := en.res.For(gone, "tenant:enterest", "acme", prefix); err == nil || credential.NotConfigured(err) {
			t.Fatalf("a failed read: %v", err)
		}
		// a configured name needs no read: it resolves whatever the context
		if _, err := en.res.For(gone, "enterest", "acme", prefix); err != nil {
			t.Fatalf("a configured name with a cancelled context: %v", err)
		}

		// inside a transaction the row read is the transaction's
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
			if _, err := en.res.ForTx(ctx, tx, "tenant:enterest", "acme", prefix); err != nil {
				t.Errorf("in a transaction: %v", err)
			}
			if _, err := en.res.ForTx(ctx, tx, "enterest", "acme", prefix); err != nil {
				t.Errorf("a configured name in a transaction: %v", err)
			}
			row, err := tx.GetTenantCredential(ctx, en.acme.ID, "enterest")
			if err != nil {
				return err
			}
			if err := tx.DeleteTenantCredential(ctx, row); err != nil {
				return err
			}
			if _, err := en.res.ForTx(ctx, tx, "tenant:enterest", "acme", prefix); !errors.Is(err, credential.ErrUnknown) {
				t.Errorf("a row removed in this transaction: %v", err)
			}
			return errors.New("rolled back")
		}); err == nil {
			t.Fatal("the transaction was to roll back")
		}

		// no resolver, and one without tenant credentials: nothing is known
		var none *credential.Resolver
		if _, err := none.For(ctx, "tenant:enterest", "acme", prefix); !errors.Is(err, credential.ErrUnknown) {
			t.Fatalf("a nil resolver: %v", err)
		}
		if none.MayPublish("acme", "tenant:enterest") || none.Infos() != nil {
			t.Fatal("a nil resolver allows nothing")
		}
		if _, err := credential.Configured(reg).For(ctx, "tenant:enterest", "acme", prefix); !errors.Is(err, credential.ErrUnknown) {
			t.Fatalf("a resolver of configured credentials only: %v", err)
		}
	})
}

// Spec 0049: one rule for public, by the name's form: a tenant's credential by the one setting (no
// row is read), a bundle source by upstreams.bundle_sources, a configured name by its allow_public.
func TestMayPublish(t *testing.T) {
	reg, err := credential.New([]config.Credential{
		{Name: "open", Tenants: []string{"*"}, Prefixes: []string{prefix}, Kind: "token_file", TokenFile: "/x", AllowPublic: true},
		{Name: "closed", Tenants: []string{"*"}, Prefixes: []string{prefix}, Kind: "token_file", TokenFile: "/x"}}, credential.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	bundles, err := credential.NewBundleSources([]config.BundleSource{{Prefixes: []string{"https://b.example/"}, Tenants: []string{"acme"}, AllowPublic: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, public := range []bool{false, true} {
		r := &credential.Resolver{Configured: reg, Bundles: bundles, TenantPublic: public} // no Tenants: no row can be read
		for name, want := range map[string]bool{
			"tenant:enterest": public, "tenant:removed-long-ago": public,
			"tenant:Bad": false, "tenant:": false, "tenant:a:b": false, // no tenant credential, and no configured name
			"open": true, "closed": false, "nosuch": false, "": false,
			"bundle:https://b.example/x": true, "bundle:https://c.example/x": false,
		} {
			if got := r.MayPublish("acme", name); got != want {
				t.Errorf("tenant_credentials_public %v, %q: %v, want %v", public, name, got, want)
			}
		}
		if r.MayPublish("beta", "bundle:https://b.example/x") {
			t.Error("a bundle source of another tenant")
		}
		if got := r.MayPublish("beta", "tenant:enterest"); got != public {
			t.Errorf("the setting is the server's, for every tenant: %v", got)
		}
	}
}

// verifyAssertion checks a client assertion against the key's stored public key and returns its header and
// claims.
func verifyAssertion(t *testing.T, k store.ClientKey, assertion string) (map[string]string, map[string]any) {
	t.Helper()
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatalf("not a compact JWS: %q", assertion)
	}
	pub, err := x509.ParsePKIXPublicKey(k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	d := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub.(*rsa.PublicKey), crypto.SHA256, d[:], sig); err != nil {
		t.Fatalf("the assertion does not verify with the stored public key: %v", err)
	}
	var h map[string]string
	var cl map[string]any
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if json.Unmarshal(hb, &h) != nil || json.Unmarshal(cb, &cl) != nil {
		t.Fatalf("header or claims: %s %s", hb, cb)
	}
	return h, cl
}

func (en *tenv) resolve(t *testing.T, name string) *credential.Credential {
	t.Helper()
	c, err := en.res.For(ctx, "tenant:"+name, "acme", prefix)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Spec 0049: a token request, against a fake endpoint: the form, the assertion verified with the
// stored public key, its aud always the token URL; the token cached; the answer's bounds.
func TestTenantToken(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		sp := spec("enterest")
		sp.Scope, sp.Audience = "install read", "https://source.example"
		en.add(t, sp)
		c := en.resolve(t, "enterest")
		tok, err := c.Token(ctx)
		if err != nil || tok != "tok-1" {
			t.Fatalf("a token: %q %v", tok, err)
		}
		raw, form := en.idp.last()
		if raw != tokenURL || len(form) != 6 || form.Get("grant_type") != "client_credentials" || form.Get("client_id") != "client-1" ||
			form.Get("scope") != "install read" || form.Get("audience") != "https://source.example" ||
			form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			t.Fatalf("the request: %s %v", raw, form)
		}
		h, cl := verifyAssertion(t, en.key, form.Get("client_assertion"))
		if h["alg"] != "RS256" || h["kid"] != strings.TrimPrefix(en.key.Fingerprint, "sha256:") {
			t.Fatalf("header: %v", h)
		}
		if cl["aud"] != tokenURL || cl["iss"] != "client-1" || cl["sub"] != "client-1" || cl["iat"] != float64(en.now().Unix()) ||
			cl["exp"] != float64(en.now().Add(time.Minute).Unix()) {
			t.Fatalf("claims: %v", cl)
		}
		// cached: the next resolve of the same version asks nothing; a jti is never sent twice
		jtis := map[any]bool{cl["jti"]: true}
		if tok, _ := en.resolve(t, "enterest").Token(ctx); tok != "tok-1" || en.idp.requests() != 1 {
			t.Fatalf("cached: %q after %d requests", tok, en.idp.requests())
		}
		// until a minute before its end (expires_in 600)
		en.advance(9*time.Minute + time.Second)
		if tok, _ := en.resolve(t, "enterest").Token(ctx); tok != "tok-2" || en.idp.requests() != 2 {
			t.Fatalf("after its life: %q after %d requests", tok, en.idp.requests())
		}
		_, form = en.idp.last()
		if _, cl := verifyAssertion(t, en.key, form.Get("client_assertion")); jtis[cl["jti"]] || cl["aud"] != tokenURL {
			t.Fatalf("a second assertion: %v", cl)
		}

		// a row without scope and audience sends neither
		en.add(t, credential.Spec{Name: "plain", TokenURL: "https://idp.example/other", ClientID: "client-2", Prefix: prefix})
		if _, err := en.resolve(t, "plain").Token(ctx); err != nil {
			t.Fatal(err)
		}
		raw, form = en.idp.last()
		if _, has := form["scope"]; has || form.Has("audience") || len(form) != 4 || raw != "https://idp.example/other" {
			t.Fatalf("a plain row's request: %s %v", raw, form)
		}
		// aud is the row's own token URL: an endpoint that receives an assertion cannot use it at another
		if _, cl := verifyAssertion(t, en.key, form.Get("client_assertion")); cl["aud"] != "https://idp.example/other" || cl["iss"] != "client-2" {
			t.Fatalf("claims of the second row: %v", cl)
		}
	})
}

// Spec 0049: the token endpoint is untrusted: a token over upstreams.tenant_token_max_size is no
// token, a token is cached no longer than tenant_token_max_life whatever expires_in says, and an
// error code is kept only when it is one, of at most 64 bytes.
func TestTenantTokenBounds(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.tc.MaxSize, en.tc.MaxLife = 100, 10*time.Minute
		en.add(t, spec("enterest"))
		var body string
		status := 200
		en.idp.answer = func(int) (int, string, time.Time, error) { return status, body, time.Time{}, nil }
		check := func() credential.CheckResult {
			t.Helper()
			en.advance(time.Minute) // past the back-off, and past a young token
			res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		// the size: exactly the bound is a token, a byte more is none
		body = `{"access_token":"` + strings.Repeat("a", 100) + `","expires_in":60}`
		if res := check(); res.Outcome != credential.OutcomeOK {
			t.Fatalf("a token of the size: %+v", res)
		}
		body = `{"access_token":"` + strings.Repeat("a", 101) + `","expires_in":60}`
		if res := check(); res.Outcome != credential.OutcomeNoToken || res.Status != 200 || res.Error != "" {
			t.Fatalf("a token over the size: %+v", res)
		}
		if _, err := en.resolve(t, "enterest").Token(ctx); !errors.Is(err, credential.ErrToken) || strings.Contains(err.Error(), "aaaa") {
			t.Fatalf("no token in use either, and nothing of the answer in the error: %v", err)
		}
		// a token that is no Bearer value
		for _, bad := range []string{`{"access_token":"a b"}`, `{"access_token":"a\nb"}`, `{"access_token":"\u00e9"}`, `{"access_token":""}`, `{}`, `not json`, ``} {
			body = bad
			if res := check(); res.Outcome != credential.OutcomeNoToken {
				t.Errorf("%s: %+v", bad, res)
			}
		}

		// the life: expires_in far over the bound is cached for the bound, less the minute before its end
		body = `{"access_token":"long","expires_in":9000000000000}`
		if res := check(); res.Outcome != credential.OutcomeOK {
			t.Fatalf("%+v", res)
		}
		n := en.idp.requests()
		en.advance(8 * time.Minute)
		if tok, err := en.resolve(t, "enterest").Token(ctx); err != nil || tok != "long" || en.idp.requests() != n {
			t.Fatalf("within the bound: %q %v, %d requests", tok, err, en.idp.requests()-n)
		}
		en.advance(time.Minute + time.Second) // 9m1s: a minute before 10m has passed
		body = `{"access_token":"next","expires_in":0}`
		if tok, err := en.resolve(t, "enterest").Token(ctx); err != nil || tok != "next" || en.idp.requests() != n+1 {
			t.Fatalf("past tenant_token_max_life: %q %v, %d requests", tok, err, en.idp.requests()-n)
		}
		// without expires_in (or a negative one): five minutes, used until a minute before
		en.advance(4*time.Minute - time.Second)
		if tok, _ := en.resolve(t, "enterest").Token(ctx); tok != "next" || en.idp.requests() != n+1 {
			t.Fatalf("an answer without a life is cached: %q", tok)
		}

		// the error code: lowercase letters and underscores, at most 64 bytes; anything else is not kept
		status = 400
		for code, kept := range map[string]bool{
			"invalid_scope":           true,
			strings.Repeat("a", 64):   true,
			strings.Repeat("a", 65):   false,
			"Invalid_Scope":           false,
			"invalid scope":           false,
			"<script>":                false,
			"invalid_request\r\nX: y": false,
		} {
			b, _ := json.Marshal(map[string]string{"error": code, "error_description": "the secret words of the endpoint"})
			body = string(b)
			res := check()
			if res.Outcome != credential.OutcomeNoToken || res.Status != 400 || (res.Error == code) != kept || !kept && res.Error != "" {
				t.Errorf("code %q: %+v, kept %v", code, res, kept)
			}
		}
		// a code over the bound is not a refused client either, whatever it starts with
		body = `{"error":"` + strings.Repeat("invalid_client", 6) + `"}`
		if res := check(); res.Outcome != credential.OutcomeNoToken || res.Error != "" {
			t.Fatalf("a long code: %+v", res)
		}
		if strings.Contains(en.logs.String(), "secret words") {
			t.Fatal("the endpoint's description reached the log")
		}
	})
}

// Spec 0049: one source per row id. A failure is given back for 30 seconds whatever is written to
// the row meanwhile: a row rewritten N times costs one token request per back-off window. A new
// version replaces the settings and the token; a row that is gone drops its source.
func TestTenantTokenSources(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		v := en.add(t, spec("enterest"))
		fail := true
		en.idp.answer = func(n int) (int, string, time.Time, error) {
			if fail {
				return 400, `{"error":"invalid_scope"}`, time.Time{}, nil
			}
			return 200, fmt.Sprintf(`{"access_token":"tok-%d","expires_in":600}`, n), time.Time{}, nil
		}
		rewrite := func(i int) {
			t.Helper()
			sp := spec("enterest")
			sp.ClientID = fmt.Sprintf("client-%d", i)
			var err error
			if v, err = en.svc.Put(ctx, tenantAdmin, "acme", sp, v.Version); err != nil {
				t.Fatal(err)
			}
		}
		// rewritten 20 times, used and checked after each write: one request
		for i := range 20 {
			rewrite(100 + i)
			if _, err := en.resolve(t, "enterest").Token(ctx); !errors.Is(err, credential.ErrToken) {
				t.Fatalf("write %d: %v", i, err)
			}
			if res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest"); err != nil || res.Outcome != credential.OutcomeNoToken || res.Error != "invalid_scope" {
				t.Fatalf("a check within the back-off: %+v %v", res, err)
			}
			en.advance(time.Second)
		}
		if n := en.idp.requests(); n != 1 {
			t.Fatalf("20 writes within one back-off window made %d token requests", n)
		}
		if en.tc.Sources() != 1 {
			t.Fatalf("one row, %d sources", en.tc.Sources())
		}
		// the next window: one more, with the settings of the newest version
		en.advance(11 * time.Second)
		if _, err := en.resolve(t, "enterest").Token(ctx); err == nil {
			t.Fatal("still failing")
		}
		if _, form := en.idp.last(); en.idp.requests() != 2 || form.Get("client_id") != "client-119" {
			t.Fatalf("the second window: %d requests, client %s", en.idp.requests(), form.Get("client_id"))
		}

		// a token, then a new version: the token of the old settings is not used again
		fail = false
		en.advance(31 * time.Second)
		old := en.resolve(t, "enterest")
		if tok, err := old.Token(ctx); err != nil || tok != "tok-3" {
			t.Fatalf("a token: %q %v", tok, err)
		}
		rewrite(7)
		cur := en.resolve(t, "enterest")
		if tok, err := cur.Token(ctx); err != nil || tok != "tok-4" {
			t.Fatalf("a new version asks again: %q %v", tok, err)
		}
		if _, form := en.idp.last(); form.Get("client_id") != "client-7" {
			t.Fatalf("with the new settings: %v", form.Get("client_id"))
		}
		// a holder of the old version gets the source's current token: no request with settings that are gone
		if tok, err := old.Token(ctx); err != nil || tok != "tok-4" || en.idp.requests() != 4 {
			t.Fatalf("the old version's holder: %q %v, %d requests", tok, err, en.idp.requests())
		}
		// a Put that changes nothing is no new version, and asks nothing
		same := spec("enterest")
		same.ClientID = "client-7"
		if w, err := en.svc.Put(ctx, tenantAdmin, "acme", same, v.Version); err != nil || w.Version != v.Version {
			t.Fatalf("an unchanged Put: %+v %v", w, err)
		}
		if tok, _ := en.resolve(t, "enterest").Token(ctx); tok != "tok-4" || en.idp.requests() != 4 {
			t.Fatalf("an unchanged row keeps its token: %q", tok)
		}

		// a refused token is forgotten once it is older than 30 seconds, not before
		cur.Invalidate("tok-4")
		if tok, _ := cur.Token(ctx); tok != "tok-4" {
			t.Fatalf("a young token is kept: %q", tok)
		}
		en.advance(31 * time.Second)
		cur.Invalidate("another")
		if tok, _ := cur.Token(ctx); tok != "tok-4" {
			t.Fatalf("only the refused token is forgotten: %q", tok)
		}
		cur.Invalidate("tok-4")
		if tok, _ := cur.Token(ctx); tok != "tok-5" {
			t.Fatalf("a refused token is forgotten: %q", tok)
		}

		// a second replica keeps its own source, and drops it when it finds no row
		second := &credential.Tenants{Store: en.st, Post: en.idp, Keys: en.ks, Now: en.now}
		res2 := &credential.Resolver{Tenants: second}
		c2, err := res2.For(ctx, "tenant:enterest", "acme", prefix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c2.Token(ctx); err != nil || second.Sources() != 1 {
			t.Fatalf("the second replica: %v, %d sources", err, second.Sources())
		}
		if err := en.svc.Remove(ctx, tenantAdmin, "acme", "enterest", 0); err != nil {
			t.Fatal(err)
		}
		if en.tc.Sources() != 0 {
			t.Fatalf("the replica that removed the row keeps %d sources", en.tc.Sources())
		}
		if _, err := res2.For(ctx, "tenant:enterest", "acme", prefix); !errors.Is(err, credential.ErrUnknown) || second.Sources() != 0 {
			t.Fatalf("the other replica, at its next resolve: %v, %d sources", err, second.Sources())
		}
		// a row of the same name added again is another row: another source, nothing of the old one
		before := en.idp.requests()
		en.add(t, spec("enterest"))
		if tok, err := en.resolve(t, "enterest").Token(ctx); err != nil || en.idp.requests() != before+1 || en.tc.Sources() != 1 {
			t.Fatalf("a new row of the name: %q %v", tok, err)
		}

		// a source not used since its token ended is dropped when another row is resolved
		en.add(t, credential.Spec{Name: "second", TokenURL: tokenURL, ClientID: "c", Prefix: prefix})
		en.advance(time.Hour)
		if _, err := en.resolve(t, "second").Token(ctx); err != nil {
			t.Fatal(err)
		}
		if en.tc.Sources() != 1 {
			t.Fatalf("an idle source was kept: %d sources", en.tc.Sources())
		}
	})
}

// Spec 0049: one request at a time per row: callers that arrive during a request wait for it.
func TestTenantTokenSingleFlight(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		release := make(chan struct{})
		en.idp.answer = func(n int) (int, string, time.Time, error) {
			return 200, `{"access_token":"one","expires_in":600}`, time.Time{}, nil
		}
		slow := &slowPoster{idp: en.idp, entered: make(chan struct{}, 16), release: release}
		en.tc.Post = slow
		var wg sync.WaitGroup
		toks := make([]string, 8)
		for i := range toks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := en.res.For(ctx, "tenant:enterest", "acme", prefix)
				if err == nil {
					toks[i], _ = c.Token(ctx)
				}
			}()
		}
		<-slow.entered
		// a caller that gives up while waiting is not the endpoint's failure
		gone, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		if _, err := en.resolve(t, "enterest").Token(gone); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a caller that gave up: %v", err)
		}
		close(release)
		wg.Wait()
		for i, tok := range toks {
			if tok != "one" {
				t.Errorf("caller %d: %q", i, tok)
			}
		}
		if n := en.idp.requests(); n != 1 {
			t.Fatalf("8 callers made %d token requests", n)
		}
	})
}

type slowPoster struct {
	idp     *idp
	entered chan struct{}
	release chan struct{}
}

func (s *slowPoster) PostFormDate(ctx context.Context, raw string, form url.Values) (int, []byte, time.Time, error) {
	s.entered <- struct{}{}
	<-s.release
	return s.idp.PostFormDate(ctx, raw, form)
}

func mustRename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// hostList refuses the hosts it does not hold (egress.hosts).
type hostList map[string]bool

func (h hostList) HostAllowed(raw string) error {
	u, _ := url.Parse(raw)
	if u == nil || !h[u.Hostname()] {
		host := ""
		if u != nil {
			host = u.Hostname()
		}
		return &egress.HostError{Host: host}
	}
	return nil
}

// Spec 0049: "check now": each outcome by its cause, with the status and the code and nothing else
// of the answer; the same failures in use, as the classes their callers branch on and in spec
// 0009's words.
func TestCheckOutcomes(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.tc.MaxSize = 64
		k2 := en.addKey(t, "acme", "second.pem")
		sp := spec("enterest")
		sp.KeyID = k2.ID
		en.add(t, sp)
		type ans struct {
			status int
			body   string
			date   time.Duration // the answer's Date, from this server's clock; 0: none
			err    error
		}
		var a ans
		en.idp.answer = func(int) (int, string, time.Time, error) {
			var date time.Time
			if a.date != 0 {
				date = en.now().Add(a.date)
			}
			return a.status, a.body, date, a.err
		}
		skew := func(n int) *int { return &n }
		for name, c := range map[string]struct {
			ans   ans
			want  credential.CheckResult
			class error
			words string
		}{
			"a token":                        {ans{200, `{"access_token":"t","expires_in":60}`, 0, nil}, credential.CheckResult{Outcome: "ok"}, nil, ""},
			"invalid_client":                 {ans{401, `{"error":"invalid_client"}`, 0, nil}, credential.CheckResult{Outcome: "client", Status: 401, Error: "invalid_client"}, credential.ErrClient, "upstream.auth: the client is refused (client)"},
			"unauthorized_client":            {ans{400, `{"error":"unauthorized_client"}`, time.Second, nil}, credential.CheckResult{Outcome: "client", Status: 400, Error: "unauthorized_client"}, credential.ErrClient, "upstream.auth: the client is refused (client)"},
			"refused, the clock within half": {ans{401, `{"error":"invalid_client"}`, -30 * time.Second, nil}, credential.CheckResult{Outcome: "client", Status: 401, Error: "invalid_client"}, credential.ErrClient, "upstream.auth: the client is refused (client)"},
			"refused, this clock ahead":      {ans{401, `{"error":"invalid_client"}`, -31 * time.Second, nil}, credential.CheckResult{Outcome: "clock", Status: 401, Error: "invalid_client", Skew: skew(31)}, credential.ErrClient, "upstream.auth: the client is refused (clock)"},
			"refused, this clock behind":     {ans{401, `{"error":"invalid_client"}`, 2 * time.Hour, nil}, credential.CheckResult{Outcome: "clock", Status: 401, Error: "invalid_client", Skew: skew(-7200)}, credential.ErrClient, "upstream.auth: the client is refused (clock)"},
			"a clock off, but a token":       {ans{200, `{"access_token":"t","expires_in":60}`, 2 * time.Hour, nil}, credential.CheckResult{Outcome: "ok"}, nil, ""},
			"access_denied":                  {ans{400, `{"error":"access_denied"}`, 0, nil}, credential.CheckResult{Outcome: "denied", Status: 400, Error: "access_denied"}, credential.ErrClient, "upstream.auth: the client is refused (denied)"},
			"a 403":                          {ans{403, `forbidden`, 0, nil}, credential.CheckResult{Outcome: "denied", Status: 403}, credential.ErrClient, "upstream.auth: the client is refused (denied)"},
			"a 403 with another code":        {ans{403, `{"error":"invalid_scope"}`, 0, nil}, credential.CheckResult{Outcome: "denied", Status: 403, Error: "invalid_scope"}, credential.ErrClient, "upstream.auth: the client is refused (denied)"},
			"a 500":                          {ans{500, `oops`, 0, nil}, credential.CheckResult{Outcome: "no-token", Status: 500}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"a redirect":                     {ans{302, ``, 0, nil}, credential.CheckResult{Outcome: "no-token", Status: 302}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"another code":                   {ans{400, `{"error":"invalid_scope","error_description":"x"}`, 0, nil}, credential.CheckResult{Outcome: "no-token", Status: 400, Error: "invalid_scope"}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"a 200 without a token":          {ans{200, `{"token_type":"Bearer"}`, 0, nil}, credential.CheckResult{Outcome: "no-token", Status: 200}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"a token over the size":          {ans{200, `{"access_token":"` + strings.Repeat("a", 65) + `"}`, 0, nil}, credential.CheckResult{Outcome: "no-token", Status: 200}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"an answer over egress's limit":  {ans{200, ``, 0, fmt.Errorf("%w: idp.example", egress.ErrTooLarge)}, credential.CheckResult{Outcome: "no-token", Status: 200}, credential.ErrToken, "upstream.auth: no token (no-token)"},
			"no connection":                  {ans{0, ``, 0, fmt.Errorf("%w: idp.example", egress.ErrConnect)}, credential.CheckResult{Outcome: "unreachable"}, credential.ErrToken, "upstream.auth: no token (unreachable)"},
			"an address egress refuses":      {ans{0, ``, 0, fmt.Errorf("%w: idp.example", egress.ErrRefused)}, credential.CheckResult{Outcome: "unreachable"}, credential.ErrToken, "upstream.auth: no token (unreachable)"},
			"a host the dial refuses":        {ans{0, ``, 0, &egress.HostError{Host: "idp.example"}}, credential.CheckResult{Outcome: "egress-host", Host: "idp.example"}, egress.ErrHostNotAllowed, "egress-host: idp.example"},
		} {
			a = c.ans
			en.advance(time.Minute) // past the back-off and a young token
			res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			// asked now: the answer says when, and gives no time to wait
			if at, err := time.Parse(time.RFC3339, res.CheckedAt); err != nil || !at.Equal(en.now().Truncate(time.Second)) || res.RetryAfter != nil {
				t.Errorf("%s: checked_at %q, retry_after %v", name, res.CheckedAt, res.RetryAfter)
			}
			res.CheckedAt = ""
			got, _ := json.Marshal(res)
			want, _ := json.Marshal(c.want)
			if string(got) != string(want) {
				t.Errorf("%s: %s, want %s", name, got, want)
			}
			// the same in use: within the back-off the failure is given back as it was
			_, err = en.resolve(t, "enterest").Token(ctx)
			if c.class == nil {
				if err != nil {
					t.Errorf("%s: in use: %v", name, err)
				}
				continue
			}
			var f *credential.Failure
			if !errors.Is(err, c.class) || !errors.As(err, &f) || err.Error() != c.words {
				t.Errorf("%s: in use: %v, want %q of class %v", name, err, c.words, c.class)
			}
			for _, other := range []error{credential.ErrClient, credential.ErrToken, egress.ErrHostNotAllowed, credential.ErrUnknown} {
				if other != c.class && errors.Is(err, other) {
					t.Errorf("%s: in use: %v is also %v", name, err, other)
				}
			}
			var he *egress.HostError
			if errors.As(err, &he) != (c.class == egress.ErrHostNotAllowed) || he != nil && he.Host != "idp.example" {
				t.Errorf("%s: as a refused host: %+v", name, he)
			}
		}

		// the wire form of a check's answer
		a = ans{401, `{"error":"invalid_client"}`, -2 * time.Minute, nil}
		en.advance(time.Minute)
		res, _ := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
		if b, _ := json.Marshal(res); string(b) != `{"outcome":"clock","status":401,"error":"invalid_client","clock_skew_seconds":120,"checked_at":"`+
			en.now().UTC().Format(time.RFC3339)+`"}` {
			t.Fatalf("the answer: %s", b)
		}

		// egress-host before a request: the host is off egress.hosts, and nothing is signed or posted
		en.tc.Hosts = hostList{"other.example": true}
		n := en.idp.requests()
		en.advance(time.Minute)
		res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
		if err != nil || res.Outcome != "egress-host" || res.Host != "idp.example" || en.idp.requests() != n {
			t.Fatalf("a host off egress.hosts: %+v %v, %d requests", res, err, en.idp.requests()-n)
		}
		en.tc.Hosts = nil

		// key: the key changed in its source, is gone from it, is retired
		a = ans{200, `{"access_token":"t"}`, 0, nil}
		keyOutcome := func(want string) {
			t.Helper()
			n := en.idp.requests()
			en.advance(time.Minute)
			res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
			if err != nil || res.Outcome != "key" || res.KeyState != want || en.idp.requests() != n {
				t.Fatalf("key %s: %+v %v", want, res, err)
			}
			if _, err := en.resolve(t, "enterest").Token(ctx); !errors.Is(err, credential.ErrToken) || err.Error() != "upstream.auth: no token (key)" {
				t.Fatalf("key %s in use: %v", want, err)
			}
		}
		if err := signer.GenerateKeyFile(filepath.Join(en.dir, "tmp.pem")); err != nil {
			t.Fatal(err)
		}
		mustRename(t, filepath.Join(en.dir, "tmp.pem"), filepath.Join(en.dir, "second.pem"))
		keyOutcome("changed")
		mustRename(t, filepath.Join(en.dir, "second.pem"), filepath.Join(en.dir, "elsewhere.pem"))
		keyOutcome("missing")
		if strings.Contains(en.logs.String(), "level=ERROR") {
			t.Fatalf("a tenant's failure was logged as an error:\n%s", en.logs)
		}
		// a retired key: retiring is refused while the credential names it, so the row is written past the service
		if err := store.ExecRaw(ctx, en.st, "UPDATE client_keys SET retired_at = created_at WHERE id = ?", k2.ID); err != nil {
			t.Fatal(err)
		}
		keyOutcome("retired")

		// a failed read is no outcome
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := en.svc.Check(gone, tenantAdmin, "acme", "enterest"); err == nil {
			t.Fatal("a failed read answered an outcome")
		}
		// who checks: the tenant's administrators
		for name, actor := range map[string]authz.Actor{"an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Check(ctx, actor, "acme", "enterest"); !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s checked: %v", name, err)
			}
		}
		if _, err := en.svc.Check(ctx, tenantAdmin, "acme", "nosuch"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no such credential: %v", err)
		}
		if n, err := store.CountRaw(ctx, en.st, "events", "kind NOT IN ('credential.add', 'client_key.add')"); err != nil || n != 0 {
			t.Fatalf("a check or a token request wrote an event: %d %v", n, err)
		}
	})
}
